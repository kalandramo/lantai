package platform

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/kalandramo/lantai/internal/execctx"
	"github.com/kalandramo/lantai/internal/workflow/port"
	temporalclient "go.temporal.io/sdk/client"
	"go.temporal.io/sdk/converter"
)

type temporalClientStub struct {
	temporalclient.Client
	executeCalls int
	lastStart    temporalclient.StartWorkflowOptions
	lastWorkflow any
	lastArgs     []any
	signalCalls  []temporalSignalCall
	queryValue   temporalEncodedValue
}

type temporalSignalCall struct {
	workflowID string
	signalName string
	arg        any
}

func (s *temporalClientStub) ExecuteWorkflow(_ context.Context, options temporalclient.StartWorkflowOptions, workflow any, args ...any) (temporalclient.WorkflowRun, error) {
	s.executeCalls++
	s.lastStart = options
	s.lastWorkflow = workflow
	s.lastArgs = args
	return nil, nil
}

func (s *temporalClientStub) SignalWorkflow(_ context.Context, workflowID, _ string, signalName string, arg any) error {
	s.signalCalls = append(s.signalCalls, temporalSignalCall{workflowID: workflowID, signalName: signalName, arg: arg})
	return nil
}

func (s *temporalClientStub) QueryWorkflow(context.Context, string, string, string, ...any) (converter.EncodedValue, error) {
	return s.queryValue, nil
}

type temporalEncodedValue struct {
	value any
}

func (v temporalEncodedValue) HasValue() bool { return v.value != nil }

func (v temporalEncodedValue) Get(dst any) error {
	payload, err := json.Marshal(v.value)
	if err != nil {
		return err
	}
	return json.Unmarshal(payload, dst)
}

func temporalBackendContext(t *testing.T, runID string) context.Context {
	t.Helper()
	deadline := time.Now().UTC().Add(time.Minute)
	ctx, err := execctx.Inject(context.Background(), execctx.ExecContext{
		TenantID:    "11111111-1111-4111-8111-111111111111",
		WorkspaceID: "22222222-2222-4222-8222-222222222222",
		RunID:       runID,
		Principal:   execctx.Principal{ID: "33333333-3333-4333-8333-333333333333", Kind: execctx.PrincipalUser},
		TraceID:     "temporal-backend-test",
		Budget:      execctx.BudgetLease{RemainingCalls: 5, RemainingMS: 60000},
		PolicyVer:   "policy-v1", DataClass: execctx.DataClassInternal, Deadline: deadline,
	})
	if err != nil {
		t.Fatal(err)
	}
	return ctx
}

func temporalStartRequest(t *testing.T, runID string) port.StartRequest {
	t.Helper()
	ctx := temporalBackendContext(t, runID)
	snapshot, err := execctx.MarshalRunSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return port.StartRequest{
		RunID: port.RunID(runID), FlowID: "44444444-4444-4444-8444-444444444444",
		FlowName: "demo", FlowVersion: 1, TriggerID: "trigger-1",
		Definition: json.RawMessage([]byte("{\"apiVersion\":\"lantai/v1\",\"kind\":\"Flow\",\"metadata\":{\"name\":\"demo\"},\"nodes\":[{\"id\":\"end\",\"type\":\"end\"}]}")),
		Inputs:     json.RawMessage([]byte("{}")), ExecutionContext: snapshot, OccurredAt: time.Unix(1700000000, 0).UTC(),
	}
}

func TestTemporalWorkflowBackendControlSurface(t *testing.T) {
	client := &temporalClientStub{queryValue: temporalEncodedValue{value: port.RunView{RunID: "55555555-5555-4555-8555-555555555555", FlowName: "demo", FlowVersion: 1, Status: "Running", LastEventSeq: 2}}}
	backend, err := NewTemporalWorkflowBackend(client, "lantai-test")
	if err != nil {
		t.Fatal(err)
	}
	runID := "55555555-5555-4555-8555-555555555555"
	ctx := temporalBackendContext(t, runID)
	request := temporalStartRequest(t, runID)
	started, err := backend.Start(ctx, request)
	if err != nil || started != port.RunID(runID) {
		t.Fatalf("Start() = %q, %v", started, err)
	}
	if client.executeCalls != 1 || client.lastStart.ID != temporalWorkflowID("11111111-1111-4111-8111-111111111111", port.RunID(runID)) || client.lastStart.TaskQueue != "lantai-test" || client.lastWorkflow != lantaiRunWorkflowType || len(client.lastArgs) != 1 {
		t.Fatalf("unexpected ExecuteWorkflow call: %+v", client)
	}
	startedRequest, ok := client.lastArgs[0].(port.StartRequest)
	if !ok || !startedRequest.OccurredAt.Equal(time.Unix(1700000000, 0).UTC()) {
		t.Fatalf("Temporal StartRequest timestamp was not preserved: %#v", client.lastArgs[0])
	}

	occurredAt := time.Now().UTC()
	if err := backend.Signal(ctx, port.RunID(runID), port.Signal{SignalID: "signal-1", Name: "approval", DedupKey: "dedupe-1", Payload: json.RawMessage([]byte("{\"ok\":true}")), OccurredAt: occurredAt}); err != nil {
		t.Fatal(err)
	}
	if err := backend.Cancel(ctx, port.RunID(runID), "operator requested"); err != nil {
		t.Fatal(err)
	}
	if len(client.signalCalls) != 2 || client.signalCalls[0].signalName != lantaiRunSignalName || client.signalCalls[1].signalName != lantaiRunCancelName {
		t.Fatalf("unexpected signal calls: %+v", client.signalCalls)
	}
	if cancel, ok := client.signalCalls[1].arg.(temporalCancelRequest); !ok || cancel.Reason != "operator requested" {
		t.Fatalf("cancel reason was not propagated: %#v", client.signalCalls[1].arg)
	}

	view, err := backend.Query(ctx, port.RunID(runID))
	if err != nil || view.RunID != port.RunID(runID) || view.Status != "Running" {
		t.Fatalf("Query() = %+v, %v", view, err)
	}
}

func TestTemporalWorkflowBackendRejectsCrossRunAndInvalidScope(t *testing.T) {
	client := &temporalClientStub{}
	backend, err := NewTemporalWorkflowBackend(client, "lantai-test")
	if err != nil {
		t.Fatal(err)
	}
	ctx := temporalBackendContext(t, "55555555-5555-4555-8555-555555555555")
	if _, err := backend.Start(ctx, temporalStartRequest(t, "66666666-6666-4666-8666-666666666666")); !errors.Is(err, execctx.ErrIncompleteContext) {
		t.Fatalf("cross-Run start error = %v", err)
	}
	if err := backend.Signal(ctx, port.RunID("66666666-6666-4666-8666-666666666666"), port.Signal{}); !errors.Is(err, execctx.ErrIncompleteContext) {
		t.Fatalf("cross-Run signal error = %v", err)
	}
}
