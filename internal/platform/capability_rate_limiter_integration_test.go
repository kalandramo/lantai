//go:build integration

package platform

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kalandramo/lantai/internal/capability/catalog"
	"github.com/kalandramo/lantai/internal/execctx"
)

func TestPostgresCapabilityLimiterSharesAndAtomicallyEnforcesLimits(t *testing.T) {
	pool := integrationPool(t)
	ctx := t.Context()
	tenant, run, workspace, flow, principal := integrationUUID(t), integrationUUID(t), integrationUUID(t), integrationUUID(t), integrationUUID(t)
	deadline := time.Now().UTC().Add(time.Minute).Truncate(time.Microsecond)
	if _, err := pool.Exec(ctx, `INSERT INTO cp.tenants (tenant_id,name,status,scheduler_weight,created_at) VALUES ($1,'limiter-test','suspended',1,clock_timestamp())`, tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO cp.workspaces (tenant_id,workspace_id,name,created_at) VALUES ($1,$2,'limiter-test',clock_timestamp())`, tenant, workspace); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO cp.flows (tenant_id,flow_id,workspace_id,name,created_at) VALUES ($1,$2,$3,'limiter-test',clock_timestamp())`, tenant, flow, workspace); err != nil {
		t.Fatal(err)
	}
	principalJSON := fmt.Sprintf(`{"id":%q,"kind":"service"}`, principal)
	executionContext := fmt.Sprintf(`{"tenant_id":%q,"workspace_id":%q,"principal":%s,"run_id":%q,"trace_id":"limiter-it","budget":{"remaining_calls":10,"remaining_ms":30000},"policy_ver":"limiter-v1","data_class":"internal","deadline":%q}`, tenant, workspace, principalJSON, run, deadline.Format(time.RFC3339Nano))
	if _, err := pool.Exec(ctx, `INSERT INTO wf.runs (tenant_id,run_id,workspace_id,flow_id,flow_version,policy_ver,state,context,trigger_id,principal,execution_context,created_at,updated_at) VALUES ($1,$2,$3,$4,1,'limiter-v1','Running','{}','limiter-test',$5::jsonb,$6::jsonb,clock_timestamp(),clock_timestamp())`, tenant, run, workspace, flow, principalJSON, executionContext); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := pool.Exec(cleanup, "DELETE FROM wf.capability_run_call_counts WHERE tenant_id=$1::uuid", tenant); err != nil {
			t.Errorf("cleanup limiter counts: %v", err)
			return
		}
		if _, err := pool.Exec(cleanup, "DELETE FROM wf.capability_tenant_rate_buckets WHERE tenant_id=$1::uuid", tenant); err != nil {
			t.Errorf("cleanup limiter buckets: %v", err)
			return
		}
		if _, err := pool.Exec(cleanup, "DELETE FROM wf.runs WHERE tenant_id=$1::uuid AND run_id=$2::uuid", tenant, run); err != nil {
			t.Errorf("cleanup limiter Run: %v", err)
			return
		}
		if _, err := pool.Exec(cleanup, "DELETE FROM cp.flows WHERE tenant_id=$1::uuid AND flow_id=$2::uuid", tenant, flow); err != nil {
			t.Errorf("cleanup limiter flow: %v", err)
			return
		}
		if _, err := pool.Exec(cleanup, "DELETE FROM cp.workspaces WHERE tenant_id=$1::uuid AND workspace_id=$2::uuid", tenant, workspace); err != nil {
			t.Errorf("cleanup limiter workspace: %v", err)
			return
		}
		if _, err := pool.Exec(cleanup, "DELETE FROM cp.tenants WHERE tenant_id=$1::uuid", tenant); err != nil {
			t.Errorf("cleanup limiter tenant: %v", err)
		}
	})
	limiterA, err := NewPostgresCapabilityLimiter(pool)
	if err != nil {
		t.Fatal(err)
	}
	limiterB, err := NewPostgresCapabilityLimiter(pool)
	if err != nil {
		t.Fatal(err)
	}
	ec := execctx.ExecContext{TenantID: tenant, WorkspaceID: workspace, Principal: execctx.Principal{ID: principal, Kind: execctx.PrincipalService}, TraceID: "limiter-it", PolicyVer: "limiter-v1", DataClass: execctx.DataClassInternal, Deadline: deadline}
	baseCtx := execctx.MustInject(ctx, ec)
	callCtx, err := execctx.WithNode(baseCtx, run, "limiter", 1)
	if err != nil {
		t.Fatal(err)
	}
	manifest := catalog.Manifest{Name: "demo.limited", Version: 1, RateLimit: catalog.RateLimit{PerTenantRPS: 2, PerRunCalls: 1}}
	if err := limiterA.Allow(callCtx, manifest); err != nil {
		t.Fatal(err)
	}
	if err := limiterB.Allow(callCtx, manifest); !errors.Is(err, ErrCapabilityRateLimited) {
		t.Fatalf("Run cap did not reject second call: %v", err)
	}
	var tokens float64
	var calls int64
	if err := pool.QueryRow(ctx, `SELECT available_tokens::float8 FROM wf.capability_tenant_rate_buckets WHERE tenant_id=$1 AND capability='demo.limited@1'`, tenant).Scan(&tokens); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT call_count FROM wf.capability_run_call_counts WHERE tenant_id=$1 AND run_id=$2 AND capability='demo.limited@1'`, tenant, run).Scan(&calls); err != nil {
		t.Fatal(err)
	}
	if tokens != 1 || calls != 1 {
		t.Fatalf("rejected Run call was not rolled back atomically: tokens=%v calls=%d", tokens, calls)
	}
	if _, err := pool.Exec(ctx, `UPDATE wf.capability_tenant_rate_buckets SET refilled_at=clock_timestamp()-interval '10 seconds' WHERE tenant_id=$1 AND capability='demo.limited@1'`, tenant); err != nil {
		t.Fatal(err)
	}
	if err := limiterB.Allow(callCtx, manifest); !errors.Is(err, ErrCapabilityRateLimited) {
		t.Fatalf("Run cap did not remain enforced after bucket refill: %v", err)
	}
	withoutRunLimit := manifest
	withoutRunLimit.RateLimit.PerRunCalls = 0
	if err := limiterB.Allow(callCtx, withoutRunLimit); err != nil {
		t.Fatalf("refilled tenant token was unavailable after Run cap rejection: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT available_tokens::float8 FROM wf.capability_tenant_rate_buckets WHERE tenant_id=$1 AND capability='demo.limited@1'`, tenant).Scan(&tokens); err != nil {
		t.Fatal(err)
	}
	if tokens != 1 {
		t.Fatalf("unexpected token balance after rolled-back Run cap rejection: %v", tokens)
	}

	concurrent := manifest
	concurrent.Name = "demo.concurrent"
	concurrent.RateLimit = catalog.RateLimit{PerTenantRPS: 100, PerRunCalls: 5}
	var group sync.WaitGroup
	var mu sync.Mutex
	rpsOnly := catalog.Manifest{Name: "demo.rps", Version: 1, RateLimit: catalog.RateLimit{PerTenantRPS: 3}}
	rpsAllowed := 0
	for range 10 {
		group.Go(func() {
			if err := limiterA.Allow(callCtx, rpsOnly); err == nil {
				mu.Lock()
				rpsAllowed++
				mu.Unlock()
			} else if !errors.Is(err, ErrCapabilityRateLimited) {
				t.Errorf("RPS Allow: %v", err)
			}
		})
	}
	group.Wait()
	if rpsAllowed != 3 {
		t.Fatalf("tenant token bucket allowed %d simultaneous calls, want 3", rpsAllowed)
	}

	allowed := 0
	for range 20 {
		group.Go(func() {
			if err := limiterA.Allow(callCtx, concurrent); err == nil {
				mu.Lock()
				allowed++
				mu.Unlock()
			} else if !errors.Is(err, ErrCapabilityRateLimited) {
				t.Errorf("Allow: %v", err)
			}
		})
	}
	group.Wait()
	if allowed != 5 {
		t.Fatalf("concurrent adapters allowed %d calls, want 5", allowed)
	}
	if err := pool.QueryRow(ctx, `SELECT call_count FROM wf.capability_run_call_counts WHERE tenant_id=$1 AND run_id=$2 AND capability='demo.concurrent@1'`, tenant, run).Scan(&calls); err != nil {
		t.Fatal(err)
	}
	if calls != 5 {
		t.Fatalf("persisted concurrent Run count=%d, want 5", calls)
	}

	zero := catalog.Manifest{Name: "demo.unlimited", Version: 1}
	if err := limiterA.Allow(callCtx, zero); err != nil {
		t.Fatalf("zero limits should allow without DB state: %v", err)
	}
	var rows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM wf.capability_tenant_rate_buckets WHERE tenant_id=$1 AND capability='demo.unlimited@1'`, tenant).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("zero limits created bucket state: rows=%d err=%v", rows, err)
	}

	role := "limiter_it_" + strings.ReplaceAll(integrationUUID(t), "-", "")
	if _, err := pool.Exec(ctx, "CREATE ROLE "+role+" NOSUPERUSER NOBYPASSRLS"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := pool.Exec(cleanup, "DROP OWNED BY "+role); err != nil {
			t.Error(err)
		}
		if _, err := pool.Exec(cleanup, "DROP ROLE "+role); err != nil {
			t.Error(err)
		}
	})
	if _, err := pool.Exec(ctx, "GRANT USAGE ON SCHEMA wf TO "+role); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "GRANT SELECT, INSERT, UPDATE ON wf.capability_tenant_rate_buckets, wf.capability_run_call_counts TO "+role); err != nil {
		t.Fatal(err)
	}
	cfg, err := pgxpool.ParseConfig(os.Getenv("LANTAI_TEST_DB_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["role"] = role
	cfg.MaxConns = 1
	reader, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reader.Close)
	connection, err := reader.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(connection.Release)
	if _, err := connection.Exec(ctx, "SELECT set_config('lantai.tenant_id',$1,false)", integrationUUID(t)); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"capability_tenant_rate_buckets", "capability_run_call_counts"} {
		if err := connection.QueryRow(ctx, "SELECT count(*) FROM wf."+table+" WHERE tenant_id=$1::uuid", tenant).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		if rows != 0 {
			t.Fatalf("non-BYPASSRLS role saw %d foreign rows in %s", rows, table)
		}
		column := "available_tokens = 0"
		if table == "capability_run_call_counts" {
			column = "call_count = call_count + 1"
		}
		updated, err := connection.Exec(ctx, "UPDATE wf."+table+" SET "+column+" WHERE tenant_id=$1::uuid", tenant)
		if err != nil {
			t.Fatal(err)
		}
		if updated.RowsAffected() != 0 {
			t.Fatalf("non-BYPASSRLS role updated %d foreign rows in %s", updated.RowsAffected(), table)
		}
	}
}
