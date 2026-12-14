package engine

import (
	"errors"
	"testing"
	"time"

	"github.com/kalandramo/lantai/internal/execctx"
	"github.com/kalandramo/lantai/internal/workflow/interpreter"
)

func TestApplyTransitionRejectsMismatchedIdentityBeforeOpeningTransaction(t *testing.T) {
	ec := execctx.ExecContext{
		TenantID: "tenant-a", WorkspaceID: "workspace-a", RunID: "run-a",
		Principal: execctx.Principal{ID: "worker", Kind: execctx.PrincipalService},
		TraceID:   "trace", PolicyVer: "policy-1", DataClass: execctx.DataClassInternal,
		Deadline: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	ctx := execctx.MustInject(t.Context(), ec)
	for _, state := range []interpreter.State{
		{TenantID: "tenant-b", WorkspaceID: ec.WorkspaceID, RunID: ec.RunID},
		{TenantID: ec.TenantID, WorkspaceID: "workspace-b", RunID: ec.RunID},
		{TenantID: ec.TenantID, WorkspaceID: ec.WorkspaceID, RunID: "run-b"},
	} {
		err := ApplyTransition(ctx, nil, interpreter.Transition{State: state}, 0, time.Time{})
		if !errors.Is(err, execctx.ErrIncompleteContext) {
			t.Fatalf("mismatched identity must fail before touching nil DB: %v", err)
		}
		if err := NewApplier(nil).Apply(ctx, interpreter.Transition{State: state}, 0, time.Time{}); !errors.Is(err, execctx.ErrIncompleteContext) {
			t.Fatalf("caller-owned transaction must enforce the same identity boundary: %v", err)
		}
	}
	if err := ApplyTransition(t.Context(), nil, interpreter.Transition{}, 0, time.Time{}); !errors.Is(err, execctx.ErrIncompleteContext) {
		t.Fatalf("missing identity must fail before database access: %v", err)
	}
}
