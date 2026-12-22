package cel

import (
	"context"
	"fmt"
	"sync"

	celgo "cel.dev/cel-go/cel"
)

const (
	maxCachedPrograms = 256
	maxEvalCost       = uint64(10000)
)

// Runtime is the CEL compiler and bounded evaluator used by published flows.
// Expressions are deterministic CEL programs over an explicit activation.
type Runtime struct {
	env *celgo.Env

	mu       sync.Mutex
	programs map[string]celgo.Program
	order    []string
}

func NewRuntime() (*Runtime, error) {
	env, err := celgo.NewEnv(
		celgo.Variable("inputs", celgo.MapType(celgo.StringType, celgo.DynType)),
		celgo.Variable("trigger", celgo.MapType(celgo.StringType, celgo.DynType)),
		celgo.Variable("nodes", celgo.MapType(celgo.StringType, celgo.DynType)),
		celgo.Variable("run", celgo.MapType(celgo.StringType, celgo.DynType)),
		celgo.Variable("node", celgo.MapType(celgo.StringType, celgo.DynType)),
		celgo.Variable("item", celgo.DynType),
		celgo.Variable("loop", celgo.MapType(celgo.StringType, celgo.DynType)),
		celgo.Variable("env", celgo.MapType(celgo.StringType, celgo.DynType)),
	)
	if err != nil {
		return nil, fmt.Errorf("cel: create environment: %w", err)
	}
	return &Runtime{env: env, programs: make(map[string]celgo.Program)}, nil
}

// Check parses, type-checks, and enforces the DSL's deterministic expression
// roots. CEL's standard library has no ambient clock, random, or environment IO.
func (r *Runtime) Check(expr string, wantBool bool) error {
	if err := NewLite().Check(expr, wantBool); err != nil {
		return err
	}
	ast, issues := r.env.Compile(expr)
	if err := issues.Err(); err != nil {
		return fmt.Errorf("CEL compile: %w", err)
	}
	if wantBool && !ast.OutputType().IsExactType(celgo.BoolType) {
		return fmt.Errorf("期望 CEL 布尔表达式，实际类型为 %s", ast.OutputType())
	}
	return nil
}

// Eval evaluates a checked expression against a caller-provided activation.
// CEL comprehension work is interrupted by a fixed cost limit.
func (r *Runtime) Eval(ctx context.Context, expr string, activation map[string]any) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := NewLite().Check(expr, false); err != nil {
		return nil, err
	}
	program, err := r.program(expr)
	if err != nil {
		return nil, err
	}
	value, _, err := program.ContextEval(ctx, activation)
	if err != nil {
		return nil, fmt.Errorf("CEL evaluation: %w", err)
	}
	return value.Value(), nil
}

func (r *Runtime) program(expr string) (celgo.Program, error) {
	r.mu.Lock()
	if program, ok := r.programs[expr]; ok {
		r.mu.Unlock()
		return program, nil
	}
	r.mu.Unlock()

	ast, issues := r.env.Compile(expr)
	if err := issues.Err(); err != nil {
		return nil, fmt.Errorf("CEL compile: %w", err)
	}
	program, err := r.env.Program(ast,
		celgo.InterruptCheckFrequency(100),
		celgo.CostLimit(maxEvalCost),
	)
	if err != nil {
		return nil, fmt.Errorf("CEL program: %w", err)
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if cached, ok := r.programs[expr]; ok {
		return cached, nil
	}
	if len(r.order) >= maxCachedPrograms {
		delete(r.programs, r.order[0])
		r.order = r.order[1:]
	}
	r.programs[expr] = program
	r.order = append(r.order, expr)
	return program, nil
}
