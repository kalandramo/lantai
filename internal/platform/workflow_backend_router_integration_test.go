//go:build integration

package platform

import (
	"errors"
	"testing"
	"time"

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
