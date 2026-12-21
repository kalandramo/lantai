//go:build integration

package platform

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/kalandramo/lantai/internal/execctx"
	"github.com/kalandramo/lantai/internal/workflow/engine"
	"github.com/kalandramo/lantai/internal/workflow/port"
)

func TestRunBackendBindingRoundTripAndTenantIsolation(t *testing.T) {
	pool := integrationPool(t)
	tenant, workspace, runID := integrationUUID(t), integrationUUID(t), integrationUUID(t)
	ctx := execctx.MustInject(t.Context(), execctx.ExecContext{
		TenantID: tenant, WorkspaceID: workspace, RunID: runID,
		Principal: execctx.Principal{ID: integrationUUID(t), Kind: execctx.PrincipalService},
		TraceID:   "backend-router-it", PolicyVer: "policy-1",
		DataClass: execctx.DataClassInternal, Deadline: time.Now().Add(time.Minute),
	})
	if err := engine.EnsureRunBackend(ctx, pool, runID, "temporal"); err != nil {
		t.Fatal(err)
	}
	backend, err := engine.LookupRunBackend(ctx, pool, runID)
	if err != nil || backend != "temporal" {
		t.Fatalf("LookupRunBackend() = %q, %v", backend, err)
	}
	otherTenant := integrationUUID(t)
	otherCtx := execctx.MustInject(t.Context(), execctx.ExecContext{
		TenantID: otherTenant, WorkspaceID: workspace, RunID: runID,
		Principal: execctx.Principal{ID: integrationUUID(t), Kind: execctx.PrincipalService},
		TraceID:   "backend-router-cross-tenant", PolicyVer: "policy-1",
		DataClass: execctx.DataClassInternal, Deadline: time.Now().Add(time.Minute),
	})
	if _, err := engine.LookupRunBackend(otherCtx, pool, runID); !errors.Is(err, engine.ErrRunBackendNotFound) {
		t.Fatalf("cross-tenant backend lookup error = %v", err)
	}
}

func TestTemporalTransactionalStartOutboxRecoversAfterCommit(t *testing.T) {
	pool := integrationPool(t)
	isolateSchedulerTenants(t, pool)
	tenant, workspace, runID := integrationUUID(t), integrationUUID(t), integrationUUID(t)
	ctx := t.Context()
	if _, err := pool.Exec(ctx, "INSERT INTO cp.tenants (tenant_id,name,status,scheduler_weight,created_at) VALUES ($1,'temporal-start-outbox','active',1,now())", tenant); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := pool.Exec(cleanup, "UPDATE cp.tenants SET status='suspended' WHERE tenant_id=$1::uuid", tenant); err != nil {
			t.Errorf("suspend temporal scheduler fixture: %v", err)
		}
	})
	scope := execctx.MustInject(ctx, execctx.ExecContext{
		TenantID: tenant, WorkspaceID: workspace, RunID: runID,
		Principal: execctx.Principal{ID: integrationUUID(t), Kind: execctx.PrincipalService},
		TraceID:   "temporal-start-outbox", PolicyVer: "policy-1",
		DataClass: execctx.DataClassInternal, Budget: execctx.BudgetLease{RemainingCalls: 1}, Deadline: time.Now().Add(time.Minute),
	})
	snapshot, err := execctx.MarshalRunSnapshot(scope)
	if err != nil {
		t.Fatal(err)
	}
	request := port.StartRequest{
		RunID: port.RunID(runID), FlowID: integrationUUID(t), FlowName: "temporal-outbox", FlowVersion: 1,
		StartNode: "end", TriggerID: "temporal-outbox", Definition: json.RawMessage("{\"apiVersion\":\"lantai/v1\",\"kind\":\"Flow\",\"metadata\":{\"name\":\"temporal-outbox\"},\"nodes\":[{\"id\":\"end\",\"type\":\"end\"}]}"),
		Inputs: json.RawMessage("{}"), ExecutionContext: snapshot, ExecutionBackend: string(port.ExecutionBackendTemporal), OccurredAt: time.Now().UTC(),
	}
	client := &temporalClientStub{}
	backend, err := NewTemporalWorkflowBackend(client, "temporal-start-outbox", pool)
	if err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginTxFunc(scope, pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(scope, "SELECT set_config('lantai.tenant_id', $1, true)", tenant); err != nil {
			return err
		}
		_, err := backend.startTx(scope, tx, request)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if client.executeCalls != 0 {
		t.Fatalf("transactional start called Temporal before commit: %d", client.executeCalls)
	}
	if persisted, err := engine.LookupRunBackend(scope, pool, runID); err != nil || persisted != string(port.ExecutionBackendTemporal) {
		t.Fatalf("persisted backend = %q, %v", persisted, err)
	}
	worker, err := NewTemporalStartOutboxWorker(temporalStartOutboxConfig{
		db: pool, backend: backend, workerID: "temporal-start-outbox-test", pollInterval: time.Millisecond, deadline: time.Second, batch: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	worked, err := worker.(*temporalStartOutboxWorker).runCycle(context.Background())
	if err != nil || !worked {
		t.Fatalf("runCycle() = worked=%v, err=%v", worked, err)
	}
	if client.executeCalls != 1 {
		t.Fatalf("worker executed Temporal %d times, want 1", client.executeCalls)
	}
	var started bool
	if err := pgx.BeginTxFunc(scope, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(scope, "SELECT set_config('lantai.tenant_id', $1, true)", tenant); err != nil {
			return err
		}
		return tx.QueryRow(scope, "SELECT started_at IS NOT NULL FROM wf.temporal_start_outbox WHERE tenant_id=$1::uuid AND run_id=$2::uuid", tenant, runID).Scan(&started)
	}); err != nil {
		t.Fatal(err)
	}
	if !started {
		t.Fatal("Temporal start outbox row was not marked started")
	}
	worked, err = worker.(*temporalStartOutboxWorker).runCycle(context.Background())
	if err != nil || worked {
		t.Fatalf("second runCycle() = worked=%v, err=%v; start should be idempotently drained", worked, err)
	}
}

func TestWorkflowBackendRouterRoutesControlOperations(t *testing.T) {
	pool := integrationPool(t)
	tenant, workspace, runID := integrationUUID(t), integrationUUID(t), integrationUUID(t)
	ctx := execctx.MustInject(t.Context(), execctx.ExecContext{
		TenantID: tenant, WorkspaceID: workspace, RunID: runID,
		Principal: execctx.Principal{ID: integrationUUID(t), Kind: execctx.PrincipalService},
		TraceID:   "backend-router-controls", PolicyVer: "policy-1",
		DataClass: execctx.DataClassInternal, Deadline: time.Now().Add(time.Minute),
	})
	if err := engine.EnsureRunBackend(ctx, pool, runID, "temporal"); err != nil {
		t.Fatal(err)
	}
	postgres := &recordingWorkflowBackend{}
	temporal := &recordingWorkflowBackend{queryView: port.RunView{RunID: port.RunID(runID), Status: "Running"}}
	router, err := NewWorkflowBackendRouter(pool, postgres, temporal, port.ExecutionBackendPostgres)
	if err != nil {
		t.Fatal(err)
	}
	if err := router.Signal(ctx, port.RunID(runID), port.Signal{SignalID: "signal-1", Name: "approval", DedupKey: "dedupe-1"}); err != nil {
		t.Fatal(err)
	}
	if err := router.Cancel(ctx, port.RunID(runID), "operator requested"); err != nil {
		t.Fatal(err)
	}
	view, err := router.Query(ctx, port.RunID(runID))
	if err != nil {
		t.Fatal(err)
	}
	if view.RunID != port.RunID(runID) || view.Status != "Running" {
		t.Fatalf("Query() = %+v", view)
	}
	if len(temporal.signals) != 1 || len(temporal.cancels) != 1 || len(temporal.queries) != 1 {
		t.Fatalf("control operations were not routed to Temporal: signals=%d cancels=%d queries=%d", len(temporal.signals), len(temporal.cancels), len(temporal.queries))
	}
	if len(postgres.signals) != 0 || len(postgres.cancels) != 0 || len(postgres.queries) != 0 {
		t.Fatalf("control operations incorrectly reached PostgreSQL: signals=%d cancels=%d queries=%d", len(postgres.signals), len(postgres.cancels), len(postgres.queries))
	}
}
