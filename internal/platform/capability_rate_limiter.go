package platform

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/kalandramo/lantai/internal/capability/broker"
	"github.com/kalandramo/lantai/internal/capability/catalog"
	"github.com/kalandramo/lantai/internal/execctx"
	"github.com/kalandramo/lantai/internal/workflow/engine"
)

var ErrCapabilityRateLimited = errors.New("platform: capability rate limit exceeded")

// PostgresCapabilityLimiter shares a tenant token bucket and cumulative Run
// call cap across process replicas. PostgreSQL's clock is authoritative.
type PostgresCapabilityLimiter struct {
	db engine.TransactionSource
}

func NewPostgresCapabilityLimiter(db engine.TransactionSource) (*PostgresCapabilityLimiter, error) {
	if db == nil {
		return nil, errors.New("platform: capability limiter requires database")
	}
	return &PostgresCapabilityLimiter{db: db}, nil
}

func (l *PostgresCapabilityLimiter) Allow(ctx context.Context, manifest catalog.Manifest) error {
	rate := manifest.RateLimit.PerTenantRPS
	runLimit := manifest.RateLimit.PerRunCalls
	if rate == 0 && runLimit == 0 {
		return nil
	}
	ec, err := execctx.NodeFromContext(ctx)
	if err != nil {
		return err
	}
	tenantID, err := uuid.Parse(ec.TenantID)
	if err != nil {
		return fmt.Errorf("platform: invalid limiter tenant: %w", err)
	}
	capability := fmt.Sprintf("%s@%d", manifest.Name, manifest.Version)
	if manifest.Name == "" || manifest.Version < 1 || rate < 0 || runLimit < 0 {
		return fmt.Errorf("platform: invalid capability rate limit")
	}
	var runID uuid.UUID
	if runLimit > 0 {
		runID, err = uuid.Parse(ec.RunID)
		if err != nil {
			return fmt.Errorf("platform: invalid limiter run: %w", err)
		}
	}
	return pgx.BeginTxFunc(ctx, l.db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('lantai.tenant_id', $1, true)`, ec.TenantID); err != nil {
			return err
		}
		if rate > 0 {
			var token int
			err := tx.QueryRow(ctx, `
INSERT INTO wf.capability_tenant_rate_buckets (tenant_id, capability, available_tokens, refilled_at)
VALUES ($1, $2, $3 - 1, clock_timestamp())
ON CONFLICT (tenant_id, capability) DO UPDATE
   SET available_tokens = LEAST($3::numeric,
         wf.capability_tenant_rate_buckets.available_tokens
         + GREATEST(0, EXTRACT(EPOCH FROM (clock_timestamp() - wf.capability_tenant_rate_buckets.refilled_at)) * $3)) - 1,
       refilled_at = clock_timestamp()
 WHERE LEAST($3::numeric,
         wf.capability_tenant_rate_buckets.available_tokens
         + GREATEST(0, EXTRACT(EPOCH FROM (clock_timestamp() - wf.capability_tenant_rate_buckets.refilled_at)) * $3)) >= 1
RETURNING 1`, tenantID, capability, rate).Scan(&token)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrCapabilityRateLimited
			}
			if err != nil {
				return err
			}
		}
		if runLimit > 0 {
			var count int64
			err := tx.QueryRow(ctx, `
INSERT INTO wf.capability_run_call_counts (tenant_id, run_id, capability, call_count)
VALUES ($1, $2, $3, 1)
ON CONFLICT (tenant_id, run_id, capability) DO UPDATE
   SET call_count = wf.capability_run_call_counts.call_count + 1
 WHERE wf.capability_run_call_counts.call_count < $4
RETURNING call_count`, tenantID, runID, capability, runLimit).Scan(&count)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrCapabilityRateLimited
			}
			return err
		}
		return nil
	})
}

var _ broker.Limiter = (*PostgresCapabilityLimiter)(nil)
