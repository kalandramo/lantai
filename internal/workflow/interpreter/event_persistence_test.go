package interpreter

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"
)

func TestMarshalCommandsRoundTripForDurableBackend(t *testing.T) {
	commands := []Command{
		&AppendRunEvent{Seq: 2, EventKind: EvNodeSucceeded, OccurredAt: time.Unix(200, 0), Payload: json.RawMessage(`{"ok":true}`)},
		&InvokeCapability{NodeID: "step", Attempt: 1, Capability: "echo@1", IdempotencyKey: "run/step", Input: json.RawMessage(`{"value":1}`)},
		&InvokeAgent{NodeID: "review", Attempt: 1, Agent: "reviewer@3", Input: json.RawMessage(`{}`), OutputSchema: "review-v1", Budget: AgentBudget{MaxSteps: 4, MaxTokens: 500}},
		&ScheduleTimer{TimerID: "timer-1", FireAt: time.Unix(300, 0), NodeID: "step", Attempt: 1, Purpose: "retry"},
	}
	encoded, err := MarshalCommands(commands)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := UnmarshalCommands(encoded)
	if err != nil {
		t.Fatal(err)
	}
	roundTrip, err := MarshalCommands(decoded)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(encoded, roundTrip) {
		t.Fatal("command encoding changed after round trip")
	}
}

func TestUnmarshalCommandsRejectsUnknownKind(t *testing.T) {
	if _, err := UnmarshalCommands([]byte(`[{"kind":"go_to","cmd":{}}]`)); err == nil {
		t.Fatal("unknown command kind was accepted")
	}
}

func TestVersionedNodeEventUsesC10FieldsAndDecodes(t *testing.T) {
	state := State{NodeID: "review", Attempt: 2, FlowVersion: 7}
	event := Event{Seq: 9, Kind: EvNodeSucceeded, OccurredAt: time.Unix(100, 0), Output: json.RawMessage("{\"ok\":true}")}
	payload := eventPayload(event, state)
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"schema_version": "1", "node_id": "\"review\"", "iteration_key": "\"\"", "attempt": "2"} {
		if string(fields[key]) != want {
			t.Fatalf("payload[%s]=%s, want %s: %s", key, fields[key], want, payload)
		}
	}
	decoded, err := DecodeRunEvent("node.succeeded", 1, event.Seq, event.OccurredAt, payload, state)
	if err != nil {
		t.Fatal(err)
	}
	if decoded.Kind != event.Kind || decoded.NodeID != "review" || decoded.Attempt != 2 || string(decoded.Output) != string(event.Output) {
		t.Fatalf("decoded event mismatch: %+v", decoded)
	}
}

func TestAgentStepPersistsAndReplaysAsNoopEvent(t *testing.T) {
	flow, err := NewFlow("agent", 1, "review", []Node{{ID: "review", Type: NodeAgent, Agent: "reviewer@1", OutputSchema: "result-v1", Next: "done"}, {ID: "done", Type: NodeEnd}})
	if err != nil {
		t.Fatal(err)
	}
	it := New(nil)
	state := State{RunID: "run", TenantID: "tenant", WorkspaceID: "workspace", FlowName: "agent", FlowVersion: 1, Status: StatusRunning, NodeID: "review", Attempt: 1}
	raw := json.RawMessage(`{"schema_version":1,"node_id":"review","attempt":1,"step":1,"model":"fake","blob_ref":"","tokens_in":1,"tokens_out":1,"cost_micro_cny":1,"outcome":"succeeded"}`)
	tr, err := it.Next(state, Event{Seq: 1, Kind: EvAgentStep, OccurredAt: time.Unix(1, 0), NodeID: "review", Attempt: 1, AgentStep: raw}, flow)
	if err != nil {
		t.Fatal(err)
	}
	if tr.State.Seq != 1 || len(tr.Commands) != 1 {
		t.Fatalf("unexpected transition: %+v", tr)
	}
	decoded, err := DecodeRunEvent("agent.step", 1, 1, time.Unix(1, 0), raw, state)
	if err != nil {
		t.Fatal(err)
	}
	if decoded.Kind != EvAgentStep || string(decoded.AgentStep) != string(raw) {
		t.Fatalf("unexpected decoded event: %+v", decoded)
	}
}

func TestDecodeLegacyNodeOutputPreservesUserOutputShape(t *testing.T) {
	state := State{NodeID: "review", Attempt: 1}
	legacy := json.RawMessage("{\"output\":{\"business\":true}}")
	decoded, err := DecodeRunEvent("node.succeeded", 0, 2, time.Unix(200, 0), legacy, state)
	if err != nil {
		t.Fatal(err)
	}
	if decoded.NodeID != "review" || decoded.Attempt != 1 || string(decoded.Output) != string(legacy) {
		t.Fatalf("legacy payload was not preserved: %+v", decoded)
	}
}

func TestDecodeVersionedTimerEvent(t *testing.T) {
	state := State{NodeID: "delay", Attempt: 1, PendingTimerKind: "wait"}
	payload := json.RawMessage("{\"schema_version\":1,\"node_id\":\"delay\",\"iteration_key\":\"\",\"attempt\":1,\"kind\":\"wait\",\"timer_id\":\"timer-1\"}")
	decoded, err := DecodeRunEvent("timer.fired", 1, 3, time.Unix(300, 0), payload, state)
	if err != nil {
		t.Fatal(err)
	}
	if decoded.Kind != EvTimerFired || decoded.TimerKind != "wait" || decoded.TimerID != "timer-1" {
		t.Fatalf("decoded timer mismatch: %+v", decoded)
	}
}

func TestReplayPersistedVersionedEvents(t *testing.T) {
	flow, err := NewFlow("replay", 1, "step", []Node{
		{ID: "step", Type: NodeCapability, Capability: "review@1", Next: "done"},
		{ID: "done", Type: NodeEnd},
	})
	if err != nil {
		t.Fatal(err)
	}
	initial := State{RunID: "run-1", TenantID: "tenant-1", WorkspaceID: "workspace-1", FlowName: "replay", FlowVersion: 1, Status: StatusPending}
	started := Event{Seq: 1, Kind: EvRunStarted, OccurredAt: time.Unix(100, 0), Inputs: json.RawMessage("{}")}
	first, err := New(nil).Next(initial, started, flow)
	if err != nil {
		t.Fatal(err)
	}
	completed := Event{Seq: 2, Kind: EvNodeSucceeded, OccurredAt: time.Unix(110, 0), NodeID: "step", Attempt: 1, Output: json.RawMessage("{\"ok\":true}")}
	second, err := New(nil).Next(first.State, completed, flow)
	if err != nil {
		t.Fatal(err)
	}
	rows := []PersistedEvent{
		{Seq: 1, Type: "run.state_changed", SchemaVersion: 1, OccurredAt: started.OccurredAt, Payload: eventPayload(started, initial)},
		{Seq: 2, Type: "node.succeeded", SchemaVersion: 1, OccurredAt: completed.OccurredAt, Payload: eventPayload(completed, first.State)},
	}
	replayed, err := New(nil).ReplayPersisted(initial, rows, flow)
	if err != nil {
		t.Fatal(err)
	}
	if replayed.Status != second.State.Status || replayed.Seq != second.State.Seq || replayed.NodeID != second.State.NodeID || string(replayed.Outputs["step"]) != string(second.State.Outputs["step"]) {
		t.Fatalf("replayed state differs: got=%+v want=%+v", replayed, second.State)
	}
}
