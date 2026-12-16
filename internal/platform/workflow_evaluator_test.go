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
