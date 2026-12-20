package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/kalandramo/lantai/internal/execctx"
	store "github.com/kalandramo/lantai/internal/workflow/store/gen"
)

var ErrRunBackendNotFound = errors.New("engine: Run execution backend not found")

// EnsureRunBackend records the immutable backend binding before an external
// Temporal workflow is submitted. PostgreSQL starts record the same binding in
// their Run transaction through startRunTx.
func EnsureRunBackend(ctx context.Context, db TransactionSource, runID, backend string) error {
	ec, err := execctx.FromContext(ctx)
	if db == nil || err != nil || ec.TenantID == "" {
		return ErrInvalidRunStart
	}
	return pgx.BeginTxFunc(ctx, db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if err := store.New(tx).SetLocalTenant(ctx, ec.TenantID); err != nil {
			return err
		}
		return EnsureRunBackendTx(ctx, tx, runID, backend)
	})
}

// EnsureRunBackendTx records the immutable backend binding in a caller-owned
// transaction. It is used when receipt creation and backend selection must
// commit together.
func EnsureRunBackendTx(ctx context.Context, tx pgx.Tx, runID, backend string) error {
	return ensureRunBackendTx(ctx, tx, runID, backend)
}

// LookupRunBackend returns the persisted owner of a Run. Callers may map a
// missing binding to the legacy PostgreSQL default for pre-routing Runs.
func LookupRunBackend(ctx context.Context, db TransactionSource, runID string) (string, error) {
	ec, err := execctx.FromContext(ctx)
	if db == nil || err != nil || ec.TenantID == "" || runID == "" {
		return "", ErrInvalidRunStart
	}
	var backend string
	err = pgx.BeginTxFunc(ctx, db, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if err := store.New(tx).SetLocalTenant(ctx, ec.TenantID); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `SELECT execution_backend FROM wf.run_backends WHERE tenant_id = $1::uuid AND run_id = $2::uuid`, ec.TenantID, runID).Scan(&backend)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrRunBackendNotFound
		}
		return err
	})
	if err != nil {
		return "", fmt.Errorf("lookup Run execution backend: %w", err)
	}
	return backend, nil
}
