package cel

import (
	"context"
	"testing"
)

func TestRuntimeChecksAndEvaluatesBooleanCEL(t *testing.T) {
	runtime, err := NewRuntime()
	if err != nil {
		t.Fatal(err)
	}
	if err := runtime.Check(`inputs.amount >= 100 && run.attempt < 3`, true); err != nil {
		t.Fatalf("valid boolean expression rejected: %v", err)
	}
	if err := runtime.Check(`inputs.amount + 1`, true); err == nil {
		t.Fatal("non-boolean expression passed boolean check")
	}
	got, err := runtime.Eval(context.Background(), `inputs.amount >= 100 && run.attempt < 3`, map[string]any{
		"inputs": map[string]any{"amount": int64(125)},
		"nodes":  map[string]any{},
		"run":    map[string]any{"attempt": int64(2)},
		"item":   nil,
		"loop":   map[string]any{},
		"env":    map[string]any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got != true {
		t.Fatalf("Eval result = %#v, want true", got)
	}
}

func TestRuntimeRejectsNondeterministicOrUnknownRoots(t *testing.T) {
	runtime, err := NewRuntime()
	if err != nil {
		t.Fatal(err)
	}
	for _, expr := range []string{`now() > 0`, `secret.value == 1`} {
		if err := runtime.Check(expr, true); err == nil {
			t.Errorf("Check(%q) succeeded, want error", expr)
		}
	}
}

func TestRuntimeStopsOnCanceledEvaluationContext(t *testing.T) {
	runtime, err := NewRuntime()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = runtime.Eval(ctx, `inputs.value > 0`, map[string]any{
		"inputs": map[string]any{"value": int64(1)},
		"nodes":  map[string]any{},
		"run":    map[string]any{},
		"item":   nil,
		"loop":   map[string]any{},
		"env":    map[string]any{},
	})
	if err == nil {
		t.Fatal("Eval with canceled context succeeded")
	}
}

func TestRuntimeEnforcesEvaluationCostLimit(t *testing.T) {
	runtime, err := NewRuntime()
	if err != nil {
		t.Fatal(err)
	}
	values := make([]any, 20000)
	for i := range values {
		values[i] = int64(i)
	}
	_, err = runtime.Eval(context.Background(), `inputs.values.all(value, value >= 0)`, map[string]any{
		"inputs": map[string]any{"values": values},
		"nodes":  map[string]any{},
		"run":    map[string]any{},
		"item":   nil,
		"loop":   map[string]any{},
		"env":    map[string]any{},
	})
	if err == nil {
		t.Fatal("large CEL comprehension succeeded despite the configured cost limit")
	}
}
