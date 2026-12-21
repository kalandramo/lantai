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

func TestApplyTaskTransitionRejectsUnrelatedEvent(t *testing.T) {
	ec := execctx.ExecContext{
		TenantID: "a2000000-0000-4000-8000-000000000001", WorkspaceID: "b3000000-0000-4000-8000-000000000002",
		RunID: "c4000000-0000-4000-8000-000000000003", NodeID: "review", Attempt: 1,
		Principal: execctx.Principal{ID: "worker", Kind: execctx.PrincipalService},
		TraceID:   "trace", PolicyVer: "policy-1", DataClass: execctx.DataClassInternal,
		Deadline: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	ctx := execctx.MustInject(t.Context(), ec)
	state := interpreter.State{TenantID: ec.TenantID, WorkspaceID: ec.WorkspaceID, RunID: ec.RunID}
	for _, event := range []*interpreter.AppendRunEvent{
		{EventKind: interpreter.EvRunCancelled, NodeID: ec.NodeID, Attempt: ec.Attempt},
		{EventKind: interpreter.EvNodeSucceeded, NodeID: "other", Attempt: ec.Attempt},
		{EventKind: interpreter.EvNodeFailed, NodeID: ec.NodeID, Attempt: 2},
	} {
		tr := interpreter.Transition{State: state, Commands: []interpreter.Command{event}}
		if err := ApplyTaskTransition(ctx, nil, TaskLease{}, tr, 0, time.Time{}); !errors.Is(err, ErrTaskTransitionMismatch) {
			t.Fatalf("unrelated event must be rejected before opening a transaction: %v", err)
		}
	}
	validCompletion := &interpreter.AppendRunEvent{EventKind: interpreter.EvNodeSucceeded, NodeID: ec.NodeID, Attempt: ec.Attempt}
	for _, extra := range []*interpreter.AppendRunEvent{
		{EventKind: interpreter.EvNodeFailed, NodeID: "other", Attempt: ec.Attempt},
		{EventKind: interpreter.EvRunCancelled, NodeID: ec.NodeID, Attempt: ec.Attempt},
	} {
		tr := interpreter.Transition{State: state, Commands: []interpreter.Command{validCompletion, extra}}
		if err := ApplyTaskTransition(ctx, nil, TaskLease{}, tr, 0, time.Time{}); !errors.Is(err, ErrTaskTransitionMismatch) {
			t.Fatalf("additional event command must be rejected before opening a transaction: %v", err)
		}
	}
	if err := ApplyTaskTransition(ctx, nil, TaskLease{}, interpreter.Transition{State: state}, 0, time.Time{}); !errors.Is(err, ErrTaskTransitionMismatch) {
		t.Fatalf("empty transition must not consume task: %v", err)
	}
}

func TestApplyTaskTransitionAcceptsAgentStepPrefix(t *testing.T) {
	ec := execctx.ExecContext{TenantID: "a2000000-0000-4000-8000-000000000001", WorkspaceID: "b3000000-0000-4000-8000-000000000002", RunID: "c4000000-0000-4000-8000-000000000003", NodeID: "review", Attempt: 1, Principal: execctx.Principal{ID: "worker", Kind: execctx.PrincipalService}, TraceID: "trace", PolicyVer: "policy-1", DataClass: execctx.DataClassInternal, Deadline: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)}
	ctx := execctx.MustInject(t.Context(), ec)
	state := interpreter.State{TenantID: ec.TenantID, WorkspaceID: ec.WorkspaceID, RunID: ec.RunID}
	tr := interpreter.Transition{State: state, Commands: []interpreter.Command{
		&interpreter.AppendRunEvent{EventKind: interpreter.EvAgentStep, NodeID: ec.NodeID, Attempt: ec.Attempt},
		&interpreter.AppendRunEvent{EventKind: interpreter.EvNodeSucceeded, NodeID: ec.NodeID, Attempt: ec.Attempt},
	}}
	if _, err := firstTransitionEvent(tr); err != nil {
		t.Fatal(err)
	}
	_ = ctx
}

func TestReceiveSignalRejectsMissingIdentityAndInvalidInput(t *testing.T) {
	for _, tc := range []struct {
		name, dedup, payload string
	}{
		{"", "event", "{}"}, {"approval", "", "{}"}, {"approval", "event", "invalid-json"},
	} {
		if _, err := ReceiveSignal(t.Context(), nil, tc.name, tc.dedup, []byte(tc.payload), time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)); !errors.Is(err, ErrInvalidSignal) {
			t.Fatalf("invalid signal must fail without database access: %v", err)
		}
	}
	if _, err := ReceiveSignal(t.Context(), nil, "approval", "event", []byte("{}"), time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)); !errors.Is(err, execctx.ErrIncompleteContext) {
		t.Fatalf("signal without ExecContext must fail without database access: %v", err)
	}
}
