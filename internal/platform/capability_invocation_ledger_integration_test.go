//go:build integration

package platform

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kalandramo/lantai/internal/capability/broker"
	"github.com/kalandramo/lantai/internal/execctx"
)

func TestPostgresInvocationLedgerFencesRetriesAndScopesByRun(t *testing.T) {
	pool := integrationPool(t)
	ctx := t.Context()
	tenant, run, workspace, flow, principal := integrationUUID(t), integrationUUID(t), integrationUUID(t), integrationUUID(t), integrationUUID(t)
	deadline := time.Now().UTC().Add(time.Minute).Truncate(time.Microsecond)
	if _, err := pool.Exec(ctx, "INSERT INTO cp.workspaces (tenant_id,workspace_id,name,created_at) VALUES ($1,$2,'invocation-test',clock_timestamp())", tenant, workspace); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "INSERT INTO cp.flows (tenant_id,flow_id,workspace_id,name,created_at) VALUES ($1,$2,$3,'invocation-test',clock_timestamp())", tenant, flow, workspace); err != nil {
		t.Fatal(err)
	}
	principalJSON := fmt.Sprintf("{\"id\":%q,\"kind\":\"service\"}", principal)
	if _, err := pool.Exec(ctx, "INSERT INTO wf.runs (tenant_id,run_id,workspace_id,flow_id,flow_version,policy_ver,state,context,trigger_id,principal,created_at,updated_at) VALUES ($1,$2,$3,$4,1,'invocation-v1','Running','{}','invocation-test',$5::jsonb,clock_timestamp(),clock_timestamp())", tenant, run, workspace, flow, principalJSON); err != nil {
		t.Fatal(err)
	}
	ledger, err := NewPostgresInvocationLedger(pool)
	if err != nil {
		t.Fatal(err)
	}
	ec := execctx.ExecContext{TenantID: tenant, WorkspaceID: workspace, RunID: run, NodeID: "write", Attempt: 1, Principal: execctx.Principal{ID: principal, Kind: execctx.PrincipalService}, TraceID: "invocation-ledger-it", PolicyVer: "invocation-v1", DataClass: execctx.DataClassInternal, Deadline: deadline}
	callCtx := execctx.MustInject(ctx, ec)
	ref := broker.CapabilityRef{Name: "demo.write", Version: 1}
	hash := sha256.Sum256([]byte("{\"ok\":true}"))
	first, err := ledger.Acquire(callCtx, ref, "stable-key", hash)
	if err != nil || !first.Acquired {
		t.Fatalf("first acquire: %+v, %v", first, err)
	}
	blocked, err := ledger.Acquire(callCtx, ref, "stable-key", hash)
	if err != nil || blocked.Acquired || blocked.Status != "in_flight" {
		t.Fatalf("concurrent acquire was not fenced: %+v, %v", blocked, err)
	}
	if _, err := ledger.Acquire(callCtx, ref, "stable-key", sha256.Sum256([]byte("different"))); !errors.Is(err, broker.ErrIdempotencyConflict) {
		t.Fatalf("input conflict accepted: %v", err)
	}
	otherPrincipal := ec
	otherPrincipal.Principal.ID = integrationUUID(t)
	if _, err := ledger.Acquire(execctx.MustInject(ctx, otherPrincipal), ref, "stable-key", hash); !errors.Is(err, broker.ErrIdempotencyConflict) {
		t.Fatalf("principal conflict accepted: %v", err)
	}
	otherPolicy := ec
	otherPolicy.PolicyVer = "invocation-v2"
	if _, err := ledger.Acquire(execctx.MustInject(ctx, otherPolicy), ref, "stable-key", hash); !errors.Is(err, broker.ErrIdempotencyConflict) {
		t.Fatalf("policy conflict accepted: %v", err)
	}
	if err := ledger.Fail(callCtx, ref, "stable-key", first.Token, broker.ErrorOutcomeUnknown); err != nil {
		t.Fatal(err)
	}
	second, err := ledger.Acquire(callCtx, ref, "stable-key", hash)
	if err != nil || !second.Acquired || second.Token == first.Token {
		t.Fatalf("retry did not acquire a new fence: %+v, %v", second, err)
	}
	if err := ledger.Succeed(callCtx, ref, "stable-key", second.Token, broker.Result{Output: []byte("{\"ok\":true}"), SideEffect: broker.SideEffectCommand}); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Fail(callCtx, ref, "stable-key", first.Token, broker.ErrorRetryable); err == nil {
		t.Fatal("stale fencing token updated completed result")
	}
	replayed, err := ledger.Acquire(callCtx, ref, "stable-key", hash)
	if err != nil || replayed.Acquired || replayed.Status != "succeeded" || !strings.Contains(string(replayed.Result.Output), "\"ok\": true") {
		t.Fatalf("successful result was not replayed: %+v, %v", replayed, err)
	}
	otherRun := ec
	otherRun.RunID = integrationUUID(t)
	if _, err := ledger.Acquire(execctx.MustInject(ctx, otherRun), ref, "stable-key", hash); err == nil {
		t.Fatal("invocation for missing Run was accepted")
	}

	role := "invocation_it_" + strings.ReplaceAll(integrationUUID(t), "-", "")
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
	if _, err := pool.Exec(ctx, "GRANT SELECT ON wf.capability_invocation_ledger TO "+role); err != nil {
		t.Fatal(err)
	}
	cfg, err := pgxpool.ParseConfig(os.Getenv("LANTAI_TEST_DB_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["role"] = role
	reader, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reader.Close)
	var visible int
	if err := reader.QueryRow(ctx, "SELECT count(*) FROM wf.capability_invocation_ledger WHERE tenant_id=$1", tenant).Scan(&visible); err == nil && visible != 0 {
		t.Fatalf("RLS exposed %d invocation rows without tenant setting", visible)
	}
}
