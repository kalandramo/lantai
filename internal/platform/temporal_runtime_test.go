package platform

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/kalandramo/lantai/internal/execctx"
	"github.com/kalandramo/lantai/internal/workflow/interpreter"
	"github.com/kalandramo/lantai/internal/workflow/port"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/testsuite"
)

func TestTemporalRunWorkflowExecutesCapabilityAndProjectionActivities(t *testing.T) {
	initial := interpreter.State{RunID: "run-1", TenantID: "tenant-1", WorkspaceID: "workspace-1", FlowName: "demo", FlowVersion: 1, Status: interpreter.StatusRunning, Seq: 1, NodeID: "step", Attempt: 1}
	commands, err := interpreter.MarshalCommands([]interpreter.Command{&interpreter.InvokeCapability{NodeID: "step", Attempt: 1, Capability: "load.echo@1", Input: json.RawMessage("{\"value\":1}"), IdempotencyKey: "run-1/step"}})
	if err != nil {
		t.Fatal(err)
	}
	started := TemporalProjectionResult{State: initial, Version: 1, Commands: commands}
	completed := initial
	completed.Status = interpreter.StatusSucceeded
	completed.NodeID = "done"
	completed.Seq = 2
	completedCommands, err := interpreter.MarshalCommands(nil)
	if err != nil {
		t.Fatal(err)
	}
	var calls []string
	outboxCalls := 0

	suite := testsuite.WorkflowTestSuite{}
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterActivityWithOptions(func(TemporalStartInput) (TemporalProjectionResult, error) {
		calls = append(calls, temporalStartProjectionActivity)
		return started, nil
	}, activity.RegisterOptions{Name: temporalStartProjectionActivity})
	env.RegisterActivityWithOptions(func(TemporalCapabilityInput) (TemporalCapabilityResult, error) {
		calls = append(calls, temporalInvokeCapabilityActivity)
		return TemporalCapabilityResult{Output: json.RawMessage("{\"ok\":true}")}, nil
	}, activity.RegisterOptions{Name: temporalInvokeCapabilityActivity})
	env.RegisterActivityWithOptions(func(TemporalEventInput) (TemporalProjectionResult, error) {
		calls = append(calls, temporalApplyEventActivity)
		return TemporalProjectionResult{State: completed, Version: 2, Commands: completedCommands}, nil
	}, activity.RegisterOptions{Name: temporalApplyEventActivity})
	env.RegisterActivityWithOptions(func(TemporalOutboxInput) (int, error) {
		calls = append(calls, temporalPublishOutboxActivity)
		outboxCalls++
		if outboxCalls == 1 {
			return 50, nil
		}
		return 0, nil
	}, activity.RegisterOptions{Name: temporalPublishOutboxActivity})

	env.ExecuteWorkflow(TemporalRunWorkflow, port.StartRequest{RunID: "run-1", ExecutionContext: json.RawMessage("{\"tenant_id\":\"tenant-1\"}")})
	if err := env.GetWorkflowError(); err != nil {
		t.Fatal(err)
	}
	want := []string{temporalStartProjectionActivity, temporalPublishOutboxActivity, temporalPublishOutboxActivity, temporalInvokeCapabilityActivity, temporalApplyEventActivity, temporalPublishOutboxActivity}
	if len(calls) != len(want) {
		t.Fatalf("activity calls = %v, want %v", calls, want)
	}
	for i := range want {
		if calls[i] != want[i] {
			t.Fatalf("activity call %d = %q, want %q", i, calls[i], want[i])
		}
	}
}

func TestCapabilityEventClassifiesBrokerFailure(t *testing.T) {
	state := interpreter.State{Seq: 4, NodeID: "step", Attempt: 2}
	event := capabilityEvent(state, TemporalCapabilityResult{ErrorClass: interpreter.ClassRetryable, ErrorCode: "timeout", ErrorMessage: "provider timeout"}, time.Unix(10, 0).UTC())
	if event.Kind != interpreter.EvNodeFailed || event.Seq != 5 || event.Error == nil || event.Error.Class != interpreter.ClassRetryable {
		t.Fatalf("unexpected event: %+v", event)
	}
}

func TestParseTemporalCapability(t *testing.T) {
	got, err := parseTemporalCapability("http.request@2")
	if err != nil || got.Name != "http.request" || got.Version != 2 {
		t.Fatalf("parse result = %+v, err=%v", got, err)
	}
	if _, err := parseTemporalCapability("http.request"); err == nil {
		t.Fatal("missing capability version accepted")
	}
}

func TestMarkTemporalSignalDeduplicatesSignalIDAndDedupKey(t *testing.T) {
	ids := map[string]struct{}{}
	keys := map[string]struct{}{}
	if !markTemporalSignal(port.Signal{SignalID: "signal-1", DedupKey: "key-1"}, ids, keys) {
		t.Fatal("first signal was rejected")
	}
	if markTemporalSignal(port.Signal{SignalID: "signal-1", DedupKey: "key-2"}, ids, keys) {
		t.Fatal("duplicate SignalID was accepted")
	}
	if markTemporalSignal(port.Signal{SignalID: "signal-2", DedupKey: "key-1"}, ids, keys) {
		t.Fatal("duplicate DedupKey was accepted")
	}
	if !markTemporalSignal(port.Signal{SignalID: "signal-2", DedupKey: "key-2"}, ids, keys) {
		t.Fatal("new signal was rejected")
	}
}

func TestRestoreTemporalRunContextInheritsActivityCancellation(t *testing.T) {
	runCtx, err := execctx.Inject(context.Background(), execctx.ExecContext{
		TenantID: "tenant-1", WorkspaceID: "workspace-1", RunID: "run-1",
		Principal: execctx.Principal{ID: "principal-1", Kind: execctx.PrincipalUser},
		TraceID:   "trace-1", Budget: execctx.BudgetLease{RemainingCalls: 1, RemainingMS: 1000},
		PolicyVer: "policy-v1", DataClass: execctx.DataClassInternal, Deadline: time.Now().UTC().Add(time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := execctx.MarshalRunSnapshot(runCtx)
	if err != nil {
		t.Fatal(err)
	}
	parent, cancel := context.WithCancel(context.Background())
	restored, err := restoreTemporalRunContext(parent, raw)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case <-restored.Done():
	case <-time.After(time.Second):
		t.Fatal("restored Temporal activity context did not observe cancellation")
	}
}
