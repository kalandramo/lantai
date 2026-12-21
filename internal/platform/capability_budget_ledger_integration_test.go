//go:build integration

package platform

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/kalandramo/lantai/internal/capability/broker"
	"github.com/kalandramo/lantai/internal/execctx"
)

func TestPostgresBudgetLedgerDeduplicatesConcurrentCharges(t *testing.T) {
	pool := integrationPool(t)
	ctx := t.Context()
	tenant, run, workspace, flow, principal := integrationUUID(t), integrationUUID(t), integrationUUID(t), integrationUUID(t), integrationUUID(t)
	deadline := time.Now().UTC().Add(time.Minute).Truncate(time.Microsecond)
	executionContext := fmt.Sprintf(`{"tenant_id":%q,"workspace_id":%q,"principal":{"id":%q,"kind":"service"},"run_id":%q,"trace_id":"budget-it","budget":{"remaining_tokens":0,"remaining_cost_micro_cny":0,"remaining_calls":3,"remaining_ms":30000},"policy_ver":"budget-v1","data_class":"internal","deadline":%q}`, tenant, workspace, principal, run, deadline.Format(time.RFC3339Nano))
	if _, err := pool.Exec(ctx, "INSERT INTO cp.tenants (tenant_id,name,status,scheduler_weight,created_at) VALUES ($1,'budget-test','active',1,clock_timestamp())", tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "INSERT INTO cp.workspaces (tenant_id,workspace_id,name,created_at) VALUES ($1,$2,'budget-test',clock_timestamp())", tenant, workspace); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "INSERT INTO cp.flows (tenant_id,flow_id,workspace_id,name,created_at) VALUES ($1,$2,$3,'budget-test',clock_timestamp())", tenant, flow, workspace); err != nil {
		t.Fatal(err)
	}
	principalJSON := fmt.Sprintf(`{"id":%q,"kind":"service"}`, principal)
	if _, err := pool.Exec(ctx, "INSERT INTO wf.runs (tenant_id,run_id,workspace_id,flow_id,flow_version,policy_ver,state,context,trigger_id,principal,execution_context,created_at,updated_at) VALUES ($1,$2,$3,$4,1,'budget-v1','Running','{}','budget-test',$5::jsonb,$6::jsonb,clock_timestamp(),clock_timestamp())", tenant, run, workspace, flow, principalJSON, executionContext); err != nil {
		t.Fatal(err)
	}
	foreignTenant := integrationUUID(t)
	_, err := pool.Exec(ctx, "INSERT INTO wf.run_budget_balances (tenant_id,run_id,remaining_tokens,remaining_cost_micro_cny,remaining_calls,remaining_ms,created_at,updated_at) VALUES ($1,$2,0,0,1,1000,clock_timestamp(),clock_timestamp())", foreignTenant, run)
	assertBudgetForeignKeyRejectsTenantMismatch(t, err, "run budget balance")
	_, err = pool.Exec(ctx, "INSERT INTO wf.capability_budget_charges (tenant_id,run_id,capability,idempotency_key,input_hash,principal_id,policy_ver,reserved_ms,lease_until,fencing_token,created_at) VALUES ($1,$2,'demo.write@1','foreign/run',decode(repeat('00',32),'hex'),'foreign','budget-v1',1000,$3,1,clock_timestamp())", foreignTenant, run, deadline)
	assertBudgetForeignKeyRejectsTenantMismatch(t, err, "budget charge")
	ledger, err := NewPostgresBudgetLedger(pool)
	if err != nil {
		t.Fatal(err)
	}
	ec := execctx.ExecContext{TenantID: tenant, WorkspaceID: workspace, RunID: run, NodeID: "write", Attempt: 1, Principal: execctx.Principal{ID: principal, Kind: execctx.PrincipalService}, TraceID: "budget-it", PolicyVer: "budget-v1", DataClass: execctx.DataClassInternal, Budget: execctx.BudgetLease{RemainingCalls: 3, RemainingMS: 30000}, Deadline: deadline}
	charge := broker.BudgetCharge{Capability: broker.CapabilityRef{Name: "demo.write", Version: 1}, IdempotencyKey: "run/write", InputHash: sha256.Sum256([]byte("{\"ok\":true}")), Reserved: 5 * time.Second}
	callCtx := execctx.MustInject(ctx, ec)
	var group sync.WaitGroup
	errs := make(chan error, 2)
	for range 2 {
		group.Go(func() { errs <- ledger.Consume(callCtx, charge) })
	}
	group.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent duplicate charge: %v", err)
		}
	}
	var calls, milliseconds, rows int64
	if err := pool.QueryRow(ctx, "SELECT remaining_calls,remaining_ms FROM wf.run_budget_balances WHERE tenant_id=$1::uuid AND run_id=$2::uuid", tenant, run).Scan(&calls, &milliseconds); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM wf.capability_budget_charges WHERE tenant_id=$1::uuid AND run_id=$2::uuid", tenant, run).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if calls != 2 || milliseconds != 25000 || rows != 1 {
		t.Fatalf("duplicate charge changed balance more than once: calls=%d ms=%d rows=%d", calls, milliseconds, rows)
	}
	// A fresh ledger instance represents a process restart. It must read the
	// durable charge and leave the persisted balance unchanged.
	restartedLedger, err := NewPostgresBudgetLedger(pool)
	if err != nil {
		t.Fatal(err)
	}
	if err := restartedLedger.Consume(callCtx, charge); err != nil {
		t.Fatalf("recovered duplicate charge after restart: %v", err)
	}
	var callsAfterRestart, millisecondsAfterRestart int64
	if err := pool.QueryRow(ctx, "SELECT remaining_calls,remaining_ms FROM wf.run_budget_balances WHERE tenant_id=$1::uuid AND run_id=$2::uuid", tenant, run).Scan(&callsAfterRestart, &millisecondsAfterRestart); err != nil {
		t.Fatal(err)
	}
	if callsAfterRestart != calls || millisecondsAfterRestart != milliseconds {
		t.Fatalf("restart replenished or recharged budget: before=(%d,%d) after=(%d,%d)", calls, milliseconds, callsAfterRestart, millisecondsAfterRestart)
	}
	changed := charge
	changed.InputHash = sha256.Sum256([]byte("{\"ok\":false}"))
	if err := ledger.Consume(callCtx, changed); !errors.Is(err, broker.ErrBudgetChargeConflict) {
		t.Fatalf("changed input reused charge: %v", err)
	}
	otherIdentity := ec
	otherIdentity.PolicyVer = "budget-v2"
	if err := ledger.Consume(execctx.MustInject(ctx, otherIdentity), charge); !errors.Is(err, broker.ErrBudgetChargeConflict) {
		t.Fatalf("changed policy reused charge: %v", err)
	}
	otherKey := charge
	otherKey.IdempotencyKey = "run/other"
	otherKey.Reserved = 30 * time.Second
	if err := ledger.Consume(callCtx, otherKey); !errors.Is(err, broker.ErrBudgetExhausted) {
		t.Fatalf("budget exhaustion did not reject charge: %v", err)
	}

	role := "budget_it_" + strings.ReplaceAll(integrationUUID(t), "-", "")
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
	if _, err := pool.Exec(ctx, "GRANT SELECT ON wf.runs TO "+role); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "GRANT SELECT, INSERT, UPDATE ON wf.run_budget_balances, wf.capability_budget_charges TO "+role); err != nil {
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
	var visible int
	err = connection.QueryRow(ctx, "SELECT count(*) FROM wf.capability_budget_charges WHERE tenant_id=$1::uuid AND run_id=$2::uuid", tenant, run).Scan(&visible)
	if err != nil {
		t.Fatal(err)
	}
	if visible != 0 {
		t.Fatalf("non-BYPASSRLS role saw %d foreign tenant budget charges", visible)
	}
	updated, err := connection.Exec(ctx, "UPDATE wf.run_budget_balances SET remaining_calls=0 WHERE tenant_id=$1::uuid AND run_id=$2::uuid", tenant, run)
	if err != nil {
		t.Fatal(err)
	}
	if updated.RowsAffected() != 0 {
		t.Fatalf("non-BYPASSRLS role updated %d foreign tenant budget balances", updated.RowsAffected())
	}
}

func assertBudgetForeignKeyRejectsTenantMismatch(t *testing.T, err error, record string) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23503" {
		t.Fatalf("%s accepted a Run owned by another tenant: %v", record, err)
	}
}
