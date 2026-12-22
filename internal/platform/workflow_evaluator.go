package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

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

var valueExpression = regexp.MustCompile(`\$\{([^{}]+)\}`)

func (e workflowEvaluator) activation(scope interpreter.Scope) (map[string]any, error) {
	inputs, err := decodeExpressionValue(scope.Inputs)
	if err != nil {
		return nil, err
	}
	trigger := map[string]any{}
	if envelope, ok := inputs.(map[string]any); ok {
		if raw, exists := envelope["$lantai_trigger"]; exists {
			trigger, ok = raw.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("decode CEL trigger: expected object")
			}
			inputs = envelope["inputs"]
		}
	}
	nodes := make(map[string]any, len(scope.Nodes))
	for name, raw := range scope.Nodes {
		value, err := decodeExpressionValue(raw)
		if err != nil {
			return nil, err
		}
		nodes[name] = map[string]any{"output": value}
	}
	return map[string]any{"inputs": inputs, "trigger": trigger, "nodes": nodes,
		"run":  map[string]any{"id": scope.Run.ID, "flow_name": scope.Run.FlowName, "flow_version": scope.Run.FlowVersion, "tenant_id": scope.Run.TenantID, "workspace_id": scope.Run.WorkspaceID, "attempt": scope.Run.Attempt},
		"node": map[string]any{"id": scope.Node.ID, "attempt": scope.Node.Attempt}, "item": nil, "loop": map[string]any{}, "env": map[string]any{}}, nil
}

func (e workflowEvaluator) EvalBool(expr string, scope interpreter.Scope) (bool, error) {
	activation, err := e.activation(scope)
	if err != nil {
		return false, fmt.Errorf("decode CEL activation: %w", err)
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

func (e workflowEvaluator) EvalValue(expr string, scope interpreter.Scope) (any, error) {
	activation, err := e.activation(scope)
	if err != nil {
		return nil, err
	}
	exact := strings.TrimSpace(expr)
	match := valueExpression.FindStringIndex(exact)
	if match != nil && match[0] == 0 && match[1] == len(exact) {
		return e.runtime.Eval(context.Background(), exact[2:len(exact)-1], activation)
	}
	var first error
	result := valueExpression.ReplaceAllStringFunc(expr, func(token string) string {
		if first != nil {
			return token
		}
		value, err := e.runtime.Eval(context.Background(), token[2:len(token)-1], activation)
		if err != nil {
			first = err
			return token
		}
		return fmt.Sprint(value)
	})
	if first != nil {
		return nil, first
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
