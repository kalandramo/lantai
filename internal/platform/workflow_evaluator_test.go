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
