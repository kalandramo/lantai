package platform

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/kalandramo/lantai/internal/workflow/engine"
)

//go:embed scheduler.sql
var schedulerSQL embed.FS

var ErrNoActiveSchedulerTenants = errors.New("platform: no active workflow scheduler tenants")

type schedulerTenant struct {
	ID            string
	Weight        int64
	CurrentWeight int64
}

// NextSchedulerTenant atomically advances shared smooth weighted round-robin
// state and returns one active tenant. The row lock covers selection only.
func NextSchedulerTenant(ctx context.Context, db engine.TransactionSource) (string, error) {
	selected, err := NextSchedulerTenants(ctx, db, 1)
	if err != nil {
		return "", err
	}
	return selected[0], nil
}

// NextSchedulerTenants atomically reserves a contiguous sequence of weighted
// tenant turns. Persisting the final weights once amortizes the shared row lock
// while preserving the exact smooth weighted round-robin sequence.
func NextSchedulerTenants(ctx context.Context, db engine.TransactionSource, count int) ([]string, error) {
	if db == nil {
		return nil, errors.New("platform: nil scheduler database")
	}
	if count < 1 || count > 1024 {
		return nil, fmt.Errorf("platform: invalid scheduler reservation size %d", count)
	}
	selected := make([]string, 0, count)
	err := pgx.BeginTxFunc(ctx, db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, schedulerQuery("ListActiveSchedulerTenants"))
		if err != nil {
			return err
		}
		var tenants []schedulerTenant
		for rows.Next() {
			var tenant schedulerTenant
			if err := rows.Scan(&tenant.ID, &tenant.Weight, &tenant.CurrentWeight); err != nil {
				rows.Close()
				return err
			}
			tenants = append(tenants, tenant)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for range count {
			next, updated, err := chooseSmoothWeightedTenant(tenants)
			if err != nil {
				return err
			}
			selected = append(selected, next)
			tenants = updated
		}
		return saveSchedulerWeights(ctx, tx, tenants)
	})
	if err != nil {
		return nil, err
	}
	return selected, nil
}

// Pipeline the per-tenant updates without changing transaction or lock order.
func saveSchedulerWeights(ctx context.Context, tx pgx.Tx, tenants []schedulerTenant) (err error) {
	batch := &pgx.Batch{}
	query := schedulerQuery("SaveTenantSchedulerWeight")
	for _, tenant := range tenants {
		batch.Queue(query, tenant.CurrentWeight, tenant.ID)
	}
	results := tx.SendBatch(ctx, batch)
	defer func() { err = errors.Join(err, results.Close()) }()
	for _, tenant := range tenants {
		tag, execErr := results.Exec()
		if execErr != nil {
			return execErr
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("platform: scheduler tenant %s became inactive during selection", tenant.ID)
		}
	}
	return nil
}

func chooseSmoothWeightedTenant(tenants []schedulerTenant) (string, []schedulerTenant, error) {
	if len(tenants) == 0 {
		return "", nil, ErrNoActiveSchedulerTenants
	}
	var total int64
	var selected string
	var highest int64
	for i := range tenants {
		tenant := &tenants[i]
		if tenant.ID == "" || tenant.Weight < 1 || tenant.Weight > 1000 {
			return "", nil, fmt.Errorf("platform: invalid scheduler tenant %q weight %d", tenant.ID, tenant.Weight)
		}
		total += tenant.Weight
		tenant.CurrentWeight += tenant.Weight
		if i == 0 || tenant.CurrentWeight > highest {
			selected, highest = tenant.ID, tenant.CurrentWeight
		}
	}
	for i := range tenants {
		if tenants[i].ID == selected {
			tenants[i].CurrentWeight -= total
			break
		}
	}
	return selected, tenants, nil
}

func schedulerQuery(name string) string {
	raw, err := schedulerSQL.ReadFile("scheduler.sql")
	if err != nil {
		panic(err)
	}
	contents := string(raw)
	marker := "-- name: " + name + " "
	start := strings.Index(contents, marker)
	if start < 0 {
		panic("missing embedded scheduler query: " + name)
	}
	start = strings.Index(contents[start:], "\n") + start + 1
	end := strings.Index(contents[start:], "-- name: ")
	if end < 0 {
		end = len(contents) - start
	}
	return strings.TrimSpace(contents[start : start+end])
}
