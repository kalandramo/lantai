package platform

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/kalandramo/lantai/internal/capability/broker"
	"github.com/kalandramo/lantai/internal/execctx"
	"github.com/kalandramo/lantai/internal/workflow/engine"
)

// PostgresBudgetLedger reserves one call and its timeout from the Run's
// persisted initial lease. A duplicate stable key returns after binding checks
// without touching the balance.
type PostgresBudgetLedger struct {
	db engine.TransactionSource
}

func NewPostgresBudgetLedger(db engine.TransactionSource) (*PostgresBudgetLedger, error) {
	if db == nil {
		return nil, errors.New("platform: budget ledger requires database")
	}
	return &PostgresBudgetLedger{db: db}, nil
}

func (l *PostgresBudgetLedger) Consume(ctx context.Context, charge broker.BudgetCharge) error {
	ec, err := execctx.NodeFromContext(ctx)
	if err != nil {
		return err
	}
	if charge.IdempotencyKey == "" || charge.Reserved <= 0 || ec.Principal.ID == "" || ec.PolicyVer == "" {
		return fmt.Errorf("platform: incomplete budget charge identity")
	}
	tenantID, err := uuid.Parse(ec.TenantID)
	if err != nil {
		return fmt.Errorf("platform: invalid budget tenant: %w", err)
	}
	runID, err := uuid.Parse(ec.RunID)
	if err != nil {
		return fmt.Errorf("platform: invalid budget run: %w", err)
	}
	reservedMS := charge.Reserved.Milliseconds()
	if reservedMS <= 0 {
		return fmt.Errorf("platform: budget reservation is below one millisecond")
	}
	capability := fmt.Sprintf("%s@%d", charge.Capability.Name, charge.Capability.Version)
	if charge.Capability.Name == "" || charge.Capability.Version < 1 {
		return fmt.Errorf("platform: invalid budget capability reference")
	}
	return pgx.BeginTxFunc(ctx, l.db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('lantai.tenant_id', $1, true)`, ec.TenantID); err != nil {
			return err
		}
		var existingHash []byte
		var existingPrincipal, existingPolicy string
		var existingMS int64
		var existingLease time.Time
		err := tx.QueryRow(ctx, `
SELECT input_hash, principal_id, policy_ver, reserved_ms, lease_until
  FROM wf.capability_budget_charges
 WHERE tenant_id = $1 AND run_id = $2 AND capability = $3 AND idempotency_key = $4
 FOR UPDATE`, tenantID, runID, capability, charge.IdempotencyKey).Scan(&existingHash, &existingPrincipal, &existingPolicy, &existingMS, &existingLease)
		if err == nil {
			if string(existingHash) != string(charge.InputHash[:]) || existingPrincipal != ec.Principal.ID || existingPolicy != ec.PolicyVer || existingMS != reservedMS || !existingLease.Equal(ec.Deadline.UTC().Truncate(time.Microsecond)) {
				return broker.ErrBudgetChargeConflict
			}
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if _, err := tx.Exec(ctx, `
INSERT INTO wf.run_budget_balances (tenant_id, run_id, remaining_tokens, remaining_cost_micro_cny, remaining_calls, remaining_ms, created_at, updated_at)
SELECT tenant_id, run_id,
       COALESCE((execution_context->'budget'->>'remaining_tokens')::bigint, 0),
       COALESCE((execution_context->'budget'->>'remaining_cost_micro_cny')::bigint, 0),
       COALESCE((execution_context->'budget'->>'remaining_calls')::bigint, 0),
       COALESCE((execution_context->'budget'->>'remaining_ms')::bigint, 0),
       clock_timestamp(), clock_timestamp()
  FROM wf.runs
 WHERE tenant_id = $1 AND run_id = $2 AND execution_context IS NOT NULL
ON CONFLICT (tenant_id, run_id) DO NOTHING`, tenantID, runID); err != nil {
			return err
		}
		var calls, milliseconds, version int64
		err = tx.QueryRow(ctx, `
SELECT remaining_calls, remaining_ms, version
  FROM wf.run_budget_balances
 WHERE tenant_id = $1 AND run_id = $2
 FOR UPDATE`, tenantID, runID).Scan(&calls, &milliseconds, &version)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("platform: run budget snapshot not found")
		}
		if err != nil {
			return err
		}
		// The balance row serializes first-time charges for this Run. Recheck
		// the key after acquiring it so concurrent retries converge on one charge.
		err = tx.QueryRow(ctx, `
SELECT input_hash, principal_id, policy_ver, reserved_ms, lease_until
  FROM wf.capability_budget_charges
 WHERE tenant_id = $1 AND run_id = $2 AND capability = $3 AND idempotency_key = $4
 FOR UPDATE`, tenantID, runID, capability, charge.IdempotencyKey).Scan(&existingHash, &existingPrincipal, &existingPolicy, &existingMS, &existingLease)
		if err == nil {
			if string(existingHash) != string(charge.InputHash[:]) || existingPrincipal != ec.Principal.ID || existingPolicy != ec.PolicyVer || existingMS != reservedMS || !existingLease.Equal(ec.Deadline.UTC().Truncate(time.Microsecond)) {
				return broker.ErrBudgetChargeConflict
			}
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if calls < 1 || milliseconds < reservedMS {
			return broker.ErrBudgetExhausted
		}
		if _, err := tx.Exec(ctx, `
UPDATE wf.run_budget_balances
   SET remaining_calls = remaining_calls - 1, remaining_ms = remaining_ms - $3, version = version + 1, updated_at = clock_timestamp()
 WHERE tenant_id = $1 AND run_id = $2 AND version = $4`, tenantID, runID, reservedMS, version); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
INSERT INTO wf.capability_budget_charges (tenant_id, run_id, capability, idempotency_key, input_hash, principal_id, policy_ver, reserved_ms, lease_until, fencing_token, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, clock_timestamp())`, tenantID, runID, capability, charge.IdempotencyKey, charge.InputHash[:], ec.Principal.ID, ec.PolicyVer, reservedMS, ec.Deadline.UTC().Truncate(time.Microsecond), version+1)
		return err
	})
}
