package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/kalandramo/lantai/internal/workflow/interpreter"
	"github.com/kalandramo/lantai/pkg/cel"
)

// NewWorkflowInterpreter creates an interpreter with the platform's bounded
// deterministic CEL evaluator.
func NewWorkflowInterpreter() (*interpreter.Interpreter, error) {
	runtime, err := cel.NewRuntime()
	if err != nil {
		return nil, err
	}
	return interpreter.New(workflowEvaluator{runtime: runtime}), nil
}

type workflowEvaluator struct{ runtime *cel.Runtime }

func (e workflowEvaluator) EvalBool(expr string, scope interpreter.Scope) (bool, error) {
	inputs, err := decodeExpressionValue(scope.Inputs)
	if err != nil {
		return false, fmt.Errorf("decode CEL inputs: %w", err)
	}
	trigger := map[string]any{}
	if envelope, ok := inputs.(map[string]any); ok {
		if rawTrigger, exists := envelope["$lantai_trigger"]; exists {
			trigger, ok = rawTrigger.(map[string]any)
			if !ok {
				return false, fmt.Errorf("decode CEL trigger: expected object, got %T", rawTrigger)
			}
			inputs = envelope["inputs"]
		}
	}
	nodes := make(map[string]any, len(scope.Nodes))
	for name, raw := range scope.Nodes {
		value, err := decodeExpressionValue(raw)
		if err != nil {
			return false, fmt.Errorf("decode CEL node %s: %w", name, err)
		}
		nodes[name] = value
	}
	activation := map[string]any{
		"inputs":  inputs,
		"trigger": trigger,
		"nodes":   nodes,
		"run": map[string]any{
			"id": scope.Run.ID, "flow_name": scope.Run.FlowName,
			"flow_version": scope.Run.FlowVersion, "tenant_id": scope.Run.TenantID,
			"workspace_id": scope.Run.WorkspaceID, "attempt": scope.Run.Attempt,
		},
		"item": nil,
		"loop": map[string]any{},
		"env":  map[string]any{},
	}
	value, err := e.runtime.Eval(context.Background(), expr, activation)
	if err != nil {
		return false, err
	}
	result, ok := value.(bool)
	if !ok {
		return false, fmt.Errorf("CEL expression returned %T, want bool", value)
	}
	return result, nil
}

func decodeExpressionValue(raw json.RawMessage) (any, error) {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return map[string]any{}, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	return normalizeExpressionValue(value)
}

func normalizeExpressionValue(value any) (any, error) {
	switch value := value.(type) {
	case json.Number:
		if integer, err := strconv.ParseInt(value.String(), 10, 64); err == nil {
			return integer, nil
		}
		floating, err := strconv.ParseFloat(value.String(), 64)
		if err != nil {
			return nil, err
		}
		return floating, nil
	case []any:
		out := make([]any, len(value))
		for i := range value {
			normalized, err := normalizeExpressionValue(value[i])
			if err != nil {
				return nil, err
			}
			out[i] = normalized
		}
		return out, nil
	case map[string]any:
		out := make(map[string]any, len(value))
		for key, item := range value {
			normalized, err := normalizeExpressionValue(item)
			if err != nil {
				return nil, err
			}
			out[key] = normalized
		}
		return out, nil
	default:
		return value, nil
	}
}
