package engine

import (
	"testing"
	"time"

	"github.com/kalandramo/lantai/internal/execctx"
)

func TestWithRunWorkspaceReplacesTenantSchedulerPlaceholder(t *testing.T) {
	ctx := execctx.MustInject(t.Context(), execctx.ExecContext{
		TenantID: "tenant-1", WorkspaceID: "tenant-worker-placeholder", RunID: "run-1",
		Principal: execctx.Principal{ID: "worker", Kind: execctx.PrincipalService},
		TraceID:   "trace", PolicyVer: "policy-1", DataClass: execctx.DataClassInternal,
		Deadline: time.Now().Add(time.Minute),
	})
	gotCtx, err := withRunWorkspace(ctx, "workspace-1")
	if err != nil {
		t.Fatal(err)
	}
	got, err := execctx.FromContext(gotCtx)
	if err != nil {
		t.Fatal(err)
	}
	if got.WorkspaceID != "workspace-1" {
		t.Fatalf("workspace = %q, want workspace-1", got.WorkspaceID)
	}
	if got.TenantID != "tenant-1" || got.RunID != "run-1" {
		t.Fatalf("run identity changed while installing workspace: %+v", got)
	}
}
