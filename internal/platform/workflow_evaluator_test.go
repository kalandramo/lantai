package platform

import (
	"encoding/json"
	"testing"

	"github.com/kalandramo/lantai/internal/workflow/interpreter"
	"github.com/kalandramo/lantai/pkg/cel"
)

func TestWorkflowEvaluatorBuildsDeterministicActivation(t *testing.T) {
	runtime, err := cel.NewRuntime()
	if err != nil {
		t.Fatal(err)
	}
	eval := workflowEvaluator{runtime: runtime}
	got, err := eval.EvalBool("inputs.amount > run.attempt", interpreter.Scope{
		Inputs: json.RawMessage(`{"amount":7}`),
		Run:    interpreter.RunMeta{Attempt: 2},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !got {
		t.Fatal("expected amount > attempt to evaluate true")
	}
	nodeRaw := json.RawMessage(`{"text":"fresh contract"}`)
	got, err = eval.EvalBool("nodes.parse.output.text == 'fresh contract'", interpreter.Scope{Nodes: map[string]json.RawMessage{"parse": nodeRaw}})
	if err != nil || !got {
		t.Fatalf("node output scope mismatch: got=%v err=%v", got, err)
	}
	value, err := eval.EvalValue("$"+"{nodes.parse.output.text}", interpreter.Scope{Nodes: map[string]json.RawMessage{"parse": nodeRaw}})
	if err != nil || value != "fresh contract" {
		t.Fatalf("node output value=%v err=%v", value, err)
	}
	value, err = eval.EvalValue("contract $"+"{inputs.contract_id}", interpreter.Scope{Inputs: json.RawMessage(`{"contract_id":"c-7"}`)})
	if err != nil || value != "contract c-7" {
		t.Fatalf("embedded value=%v err=%v", value, err)
	}
}

func TestWorkflowEvaluatorReadsDurableChannelTriggerEnvelope(t *testing.T) {
	runtime, err := cel.NewRuntime()
	if err != nil {
		t.Fatal(err)
	}
	eval := workflowEvaluator{runtime: runtime}
	inputs := map[string]any{"$lantai_trigger": map[string]any{"message": map[string]any{"has_file": true}}, "inputs": map[string]any{"enabled": true}}
	raw, err := json.Marshal(inputs)
	if err != nil {
		t.Fatal(err)
	}
	got, err := eval.EvalBool("trigger.message.has_file && inputs.enabled", interpreter.Scope{Inputs: raw})
	if err != nil {
		t.Fatal(err)
	}
	if !got {
		t.Fatal("channel trigger activation did not expose trigger and inputs")
	}
}

func TestWorkflowInterpreterResolvesNodeInputsAndIdempotencyExpressions(t *testing.T) {
	it, err := NewWorkflowInterpreter()
	if err != nil {
		t.Fatal(err)
	}
	flow, err := interpreter.NewFlow("scenario-dataflow", 1, "parse", []interpreter.Node{
		{ID: "parse", Type: interpreter.NodeCapability, Capability: "doc.parse@1", Input: json.RawMessage(`{"file_id":"file-1"}`), Next: "review"},
		{ID: "review", Type: interpreter.NodeAgent, Agent: "reviewer@1", Input: json.RawMessage(`{"text":"${nodes.parse.output.text}","contract_id":"${inputs.contract_id}"}`), Next: "update"},
		{ID: "update", Type: interpreter.NodeCapability, Capability: "contract.update_status@3", Input: json.RawMessage(`{"contract_id":"${inputs.contract_id}"}`), IdempotencyKey: "${run.id}:${node.id}", SideEffect: true, Next: "done"},
		{ID: "done", Type: interpreter.NodeEnd},
	})
	if err != nil {
		t.Fatal(err)
	}
	state := interpreter.State{RunID: "run-7", TenantID: "tenant-1", WorkspaceID: "workspace-1", FlowName: flow.Name, FlowVersion: flow.Version, Status: interpreter.StatusPending}
	transition, err := it.Next(state, interpreter.Event{Seq: 1, Kind: interpreter.EvRunStarted, Inputs: json.RawMessage(`{"contract_id":"contract-7"}`)}, flow)
	if err != nil {
		t.Fatal(err)
	}
	state = transition.State
	transition, err = it.Next(state, interpreter.Event{Seq: 2, Kind: interpreter.EvNodeSucceeded, NodeID: "parse", Attempt: 1, Output: json.RawMessage(`{"text":"fresh contract"}`)}, flow)
	if err != nil {
		t.Fatal(err)
	}
	invokeAgent, ok := findInterpreterCommand[*interpreter.InvokeAgent](transition.Commands)
	if !ok || string(invokeAgent.Input) != `{"contract_id":"contract-7","text":"fresh contract"}` {
		t.Fatalf("Agent input did not resolve prior node and Run outputs: cmd=%+v", invokeAgent)
	}
	state = transition.State
	transition, err = it.Next(state, interpreter.Event{Seq: 3, Kind: interpreter.EvNodeSucceeded, NodeID: "review", Attempt: 1, Output: json.RawMessage(`{"risk":"high"}`)}, flow)
	if err != nil {
		t.Fatal(err)
	}
	invokeCapability, ok := findInterpreterCommand[*interpreter.InvokeCapability](transition.Commands)
	if !ok || string(invokeCapability.Input) != `{"contract_id":"contract-7"}` || invokeCapability.IdempotencyKey != "run-7:update" {
		t.Fatalf("Capability input/key did not resolve from deterministic scope: cmd=%+v state=%+v", invokeCapability, transition.State)
	}
}

func findInterpreterCommand[T interpreter.Command](commands []interpreter.Command) (T, bool) {
	var zero T
	for _, command := range commands {
		if value, ok := command.(T); ok {
			return value, true
		}
	}
	return zero, false
}
