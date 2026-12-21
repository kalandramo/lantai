package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/kalandramo/lantai/internal/capability/broker"
	"github.com/kalandramo/lantai/internal/execctx"
)

type scriptedModel struct {
	responses []Response
	requests  []Request
}

func (m *scriptedModel) Complete(_ context.Context, req Request) (Response, error) {
	m.requests = append(m.requests, req)
	if len(m.responses) == 0 {
		return Response{}, errors.New(`no scripted response`)
	}
	response := m.responses[0]
	m.responses = m.responses[1:]
	return response, nil
}

type acceptSchema struct{ failures int }

func (v *acceptSchema) Validate(_ context.Context, _, output json.RawMessage) error {
	if v.failures > 0 {
		v.failures--
		return errors.New(`invalid output`)
	}
	if !json.Valid(output) {
		return errors.New(`invalid json`)
	}
	return nil
}

type brokerSpy struct {
	calls int
	keys  []string
}

func (b *brokerSpy) Invoke(_ context.Context, _ broker.CapabilityRef, _ json.RawMessage, key string) (broker.Result, error) {
	b.calls++
	b.keys = append(b.keys, key)
	return broker.Result{Output: json.RawMessage(`{"found":true}`), AuditRef: `audit-ref`}, nil
}
func (*brokerSpy) Compensate(context.Context, broker.CapabilityRef, broker.Result) error { return nil }
func runtimeContext(t *testing.T) context.Context {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	ec := execctx.ExecContext{TenantID: `11111111-1111-4111-8111-111111111111`, WorkspaceID: `22222222-2222-4222-8222-222222222222`,
		RunID: `33333333-3333-4333-8333-333333333333`, NodeID: `review`, Attempt: 1,
		Principal: execctx.Principal{ID: `agent-test`, Kind: execctx.PrincipalAgent}, TraceID: `agent-test-trace`,
		Budget:    execctx.BudgetLease{RemainingTokens: 100, RemainingCostMicroCNY: 1000, RemainingCalls: 3, RemainingMS: 30_000},
		PolicyVer: `policy@1`, DataClass: execctx.DataClassInternal, Deadline: deadline}
	return execctx.MustInject(t.Context(), ec)
}
func validDefinition() Definition {
	return Definition{ID: `reviewer`, Version: 2, Model: `reasoning`,
		Tools:        []Tool{{Capability: broker.CapabilityRef{Name: `kb.search`, Version: 1}, SideEffect: broker.SideEffectQuery}},
		OutputSchema: json.RawMessage(`{"type":"object"}`), Limits: Limits{MaxSteps: 4, MaxToolCalls: 2, MaxTokens: 80, MaxCostMicroCNY: 800, Timeout: time.Second, SchemaRetries: 1}}
}

func TestRuntimeExecutesWhitelistedToolThenValidatedOutput(t *testing.T) {
	model := &scriptedModel{responses: []Response{
		{ToolCalls: []ToolCall{{Capability: `kb.search@1`, Input: json.RawMessage(`{"query":"terms"}`)}}, TokensIn: 10, TokensOut: 2, CostMicroCNY: 30},
		{Output: json.RawMessage(`{"confidence":0.9}`), TokensIn: 12, TokensOut: 8, CostMicroCNY: 50, ProviderModelID: `model-x`},
	}}
	brokerPort := &brokerSpy{}
	result, err := (&Runtime{Model: model, Broker: brokerPort, Validator: &acceptSchema{}}).Execute(runtimeContext(t), validDefinition(), json.RawMessage(`{"document":"private text"}`))
	if err != nil {
		t.Fatal(err)
	}
	if string(result.Output) != `{"confidence":0.9}` || result.ToolCalls != 1 || result.TokensIn != 22 || result.TokensOut != 10 || result.CostMicroCNY != 80 || brokerPort.calls != 1 || len(result.Events) != 2 {
		t.Fatalf(`unexpected result: %+v broker_calls=%d events=%+v`, result, brokerPort.calls, result.Events)
	}
	if brokerPort.keys[0] == `` || result.Events[0].ToolCalls[0].AuditRef != `audit-ref` {
		t.Fatalf(`tool call was not keyed/audited: keys=%v events=%+v`, brokerPort.keys, result.Events)
	}
	serialized, err := json.Marshal(result.Events)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(serialized), `private text`) || strings.Contains(string(serialized), `terms`) {
		t.Fatalf(`step events leaked raw input: %s`, serialized)
	}
}

func TestRuntimeToolIdempotencyKeyIsStableAcrossActivityRedelivery(t *testing.T) {
	definition := validDefinition()
	model := func() *scriptedModel {
		return &scriptedModel{responses: []Response{{ToolCalls: []ToolCall{{Capability: "kb.search@1", Input: json.RawMessage(`{"query":"same"}`)}}, TokensIn: 1, CostMicroCNY: 1}, {Output: json.RawMessage(`{}`), TokensIn: 1, CostMicroCNY: 1}}}
	}
	one, two := &brokerSpy{}, &brokerSpy{}
	for _, port := range []*brokerSpy{one, two} {
		if _, err := (&Runtime{Model: model(), Broker: port, Validator: &acceptSchema{}}).Execute(runtimeContext(t), definition, json.RawMessage(`{}`)); err != nil {
			t.Fatal(err)
		}
	}
	if len(one.keys) != 1 || len(two.keys) != 1 || one.keys[0] != two.keys[0] {
		t.Fatalf("redelivery changed deterministic Broker key: first=%v second=%v", one.keys, two.keys)
	}
}

func TestRuntimeRejectsUnlistedAndCommandToolsBeforeBroker(t *testing.T) {
	for _, test := range []struct {
		name       string
		definition Definition
	}{
		{name: `unlisted`, definition: validDefinition()},
		{name: `command definition`, definition: func() Definition {
			d := validDefinition()
			d.Tools = []Tool{{Capability: broker.CapabilityRef{Name: `crm.update`, Version: 1}, SideEffect: broker.SideEffectCommand}}
			return d
		}()},
	} {
		t.Run(test.name, func(t *testing.T) {
			model := &scriptedModel{responses: []Response{{ToolCalls: []ToolCall{{Capability: `crm.update@1`, Input: json.RawMessage(`{}`)}}}}}
			brokerPort := &brokerSpy{}
			_, err := (&Runtime{Model: model, Broker: brokerPort, Validator: &acceptSchema{}}).Execute(runtimeContext(t), test.definition, json.RawMessage(`{}`))
			want := ErrToolNotAllowed
			if test.name == "command definition" {
				want = ErrInvalidDefinition
			}
			if !errors.Is(err, want) || brokerPort.calls != 0 {
				t.Fatalf(`tool crossed allowlist: err=%v broker_calls=%d`, err, brokerPort.calls)
			}
		})
	}
}

func TestRuntimeEnforcesUsageAndFiniteSchemaRetry(t *testing.T) {
	t.Run(`usage over budget`, func(t *testing.T) {
		model := &scriptedModel{responses: []Response{{Output: json.RawMessage(`{}`), TokensIn: 1000}}}
		_, err := (&Runtime{Model: model, Broker: &brokerSpy{}, Validator: &acceptSchema{}}).Execute(runtimeContext(t), validDefinition(), json.RawMessage(`{}`))
		if !errors.Is(err, ErrBudgetExceeded) {
			t.Fatalf(`usage was not capped: %v`, err)
		}
	})
	t.Run(`finite schema retry`, func(t *testing.T) {
		model := &scriptedModel{responses: []Response{{Output: json.RawMessage(`{"bad":true}`), TokensIn: 5, TokensOut: 4, CostMicroCNY: 10}, {Output: json.RawMessage(`{"ok":true}`), TokensIn: 5, TokensOut: 4, CostMicroCNY: 10}}}
		result, err := (&Runtime{Model: model, Broker: &brokerSpy{}, Validator: &acceptSchema{failures: 1}}).Execute(runtimeContext(t), validDefinition(), json.RawMessage(`{}`))
		if err != nil || len(model.requests) != 2 || result.Events[0].Outcome != `output_schema_invalid` {
			t.Fatalf(`schema retry failed: result=%+v requests=%d err=%v`, result, len(model.requests), err)
		}
	})
}

func TestRuntimeClampsActivityLimitsToRunBudgetSnapshot(t *testing.T) {
	model := &scriptedModel{responses: []Response{{Output: json.RawMessage("{}"), TokensIn: 11}}}
	ctx := runtimeContext(t)
	ec, err := execctx.FromContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ec.Budget.RemainingTokens = 10
	ctx = execctx.MustInject(t.Context(), ec)
	_, err = (&Runtime{Model: model, Broker: &brokerSpy{}, Validator: &acceptSchema{}}).Execute(ctx, validDefinition(), json.RawMessage("{}"))
	if !errors.Is(err, ErrBudgetExceeded) || len(model.requests) != 1 || model.requests[0].RemainingTokens != 10 {
		t.Fatalf("Run snapshot did not cap Agent activity: request=%+v err=%v", model.requests, err)
	}
}

func TestRuntimeCapsTokensCostAndToolCalls(t *testing.T) {
	t.Run("cost", func(t *testing.T) {
		model := &scriptedModel{responses: []Response{{Output: json.RawMessage("{}"), CostMicroCNY: 801}}}
		_, err := (&Runtime{Model: model, Broker: &brokerSpy{}, Validator: &acceptSchema{}}).Execute(runtimeContext(t), validDefinition(), json.RawMessage("{}"))
		if !errors.Is(err, ErrBudgetExceeded) {
			t.Fatalf("cost overrun accepted: %v", err)
		}
	})
	t.Run("token counter overflow", func(t *testing.T) {
		model := &scriptedModel{responses: []Response{{Output: json.RawMessage("{}"), TokensIn: math.MaxInt64, TokensOut: math.MaxInt64}}}
		_, err := (&Runtime{Model: model, Broker: &brokerSpy{}, Validator: &acceptSchema{}}).Execute(runtimeContext(t), validDefinition(), json.RawMessage("{}"))
		if !errors.Is(err, ErrBudgetExceeded) {
			t.Fatalf("overflowing token usage accepted: %v", err)
		}
	})
	t.Run("tool calls", func(t *testing.T) {
		model := &scriptedModel{responses: []Response{{ToolCalls: []ToolCall{
			{Capability: "kb.search@1", Input: json.RawMessage("{}")},
			{Capability: "kb.search@1", Input: json.RawMessage("{}")},
			{Capability: "kb.search@1", Input: json.RawMessage("{}")},
		}}}}
		brokerPort := &brokerSpy{}
		_, err := (&Runtime{Model: model, Broker: brokerPort, Validator: &acceptSchema{}}).Execute(runtimeContext(t), validDefinition(), json.RawMessage("{}"))
		if !errors.Is(err, ErrToolLimit) || brokerPort.calls != 0 {
			t.Fatalf("tool batch crossed call cap: err=%v broker_calls=%d", err, brokerPort.calls)
		}
	})
	t.Run("run call snapshot", func(t *testing.T) {
		model := &scriptedModel{responses: []Response{{ToolCalls: []ToolCall{{Capability: "kb.search@1", Input: json.RawMessage("{}")}}}}}
		ctx := runtimeContext(t)
		ec, err := execctx.FromContext(ctx)
		if err != nil {
			t.Fatal(err)
		}
		ec.Budget.RemainingCalls = 0
		ctx = execctx.MustInject(t.Context(), ec)
		brokerPort := &brokerSpy{}
		_, err = (&Runtime{Model: model, Broker: brokerPort, Validator: &acceptSchema{}}).Execute(ctx, validDefinition(), json.RawMessage("{}"))
		if !errors.Is(err, ErrToolLimit) || brokerPort.calls != 0 {
			t.Fatalf("Run call snapshot did not cap tools: err=%v broker_calls=%d", err, brokerPort.calls)
		}
	})
}

func TestRuntimeCapsStepsAndDeadline(t *testing.T) {
	t.Run("steps", func(t *testing.T) {
		definition := validDefinition()
		definition.Limits.MaxSteps = 1
		definition.Limits.SchemaRetries = 0
		model := &scriptedModel{responses: []Response{{ToolCalls: []ToolCall{{Capability: "kb.search@1", Input: json.RawMessage("{}")}}}}}
		_, err := (&Runtime{Model: model, Broker: &brokerSpy{}, Validator: &acceptSchema{}}).Execute(runtimeContext(t), definition, json.RawMessage("{}"))
		if !errors.Is(err, ErrStepLimit) {
			t.Fatalf("step limit was not enforced: %v", err)
		}
	})
	t.Run("deadline", func(t *testing.T) {
		ctx := runtimeContext(t)
		ec, err := execctx.FromContext(ctx)
		if err != nil {
			t.Fatal(err)
		}
		ec.Deadline = time.Now().Add(-time.Second)
		ctx = execctx.MustInject(t.Context(), ec)
		model := &scriptedModel{responses: []Response{{Output: json.RawMessage("{}")}}}
		_, err = (&Runtime{Model: model, Broker: &brokerSpy{}, Validator: &acceptSchema{}}).Execute(ctx, validDefinition(), json.RawMessage("{}"))
		if !errors.Is(err, context.DeadlineExceeded) || len(model.requests) != 0 {
			t.Fatalf("expired deadline reached Provider: requests=%d err=%v", len(model.requests), err)
		}
	})
	t.Run("Run time budget exhausted", func(t *testing.T) {
		ctx := runtimeContext(t)
		ec, err := execctx.FromContext(ctx)
		if err != nil {
			t.Fatal(err)
		}
		ec.Budget.RemainingMS = 0
		ctx = execctx.MustInject(t.Context(), ec)
		model := &scriptedModel{responses: []Response{{Output: json.RawMessage("{}")}}}
		_, err = (&Runtime{Model: model, Broker: &brokerSpy{}, Validator: &acceptSchema{}}).Execute(ctx, validDefinition(), json.RawMessage("{}"))
		if !errors.Is(err, ErrBudgetExceeded) || len(model.requests) != 0 {
			t.Fatalf("exhausted Run time budget reached Provider: requests=%d err=%v", len(model.requests), err)
		}
	})
}
