//go:build integration

package platform

import (
	"errors"
	"testing"
	"time"

	"github.com/kalandramo/lantai/internal/execctx"
	"github.com/kalandramo/lantai/internal/workflow/engine"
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
