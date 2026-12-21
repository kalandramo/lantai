//go:build integration

package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	agentruntime "github.com/kalandramo/lantai/internal/agent/runtime"
	"github.com/kalandramo/lantai/internal/capability/broker"
	"github.com/kalandramo/lantai/internal/execctx"
	"github.com/kalandramo/lantai/internal/workflow/interpreter"
)

type integrationAgentModel struct {
	calls    int
	requests []agentruntime.Request
}

func (m *integrationAgentModel) Complete(_ context.Context, request agentruntime.Request) (agentruntime.Response, error) {
	m.calls++
	m.requests = append(m.requests, request)
	if m.calls == 1 {
		return agentruntime.Response{ToolCalls: []agentruntime.ToolCall{{Capability: "kb.search@1", Input: json.RawMessage(`{"q":"private"}`)}}, TokensIn: 3, TokensOut: 1, CostMicroCNY: 2}, nil
	}
	return agentruntime.Response{Output: json.RawMessage(`{"decision":"ok"}`), TokensIn: 3, TokensOut: 2, CostMicroCNY: 2}, nil
}

type integrationAgentBroker struct {
	calls, providerCalls int
	keys                 []string
	results              map[string]broker.Result
}

func (b *integrationAgentBroker) Invoke(ctx context.Context, ref broker.CapabilityRef, _ json.RawMessage, key string) (broker.Result, error) {
	b.calls++
	b.keys = append(b.keys, key)
	if result, ok := b.results[key]; ok {
		return result, nil
	}
	ec, err := execctx.NodeFromContext(ctx)
	if err != nil {
		return broker.Result{}, err
	}
	if ec.NodeID != "review" || ref.Name != "kb.search" || ref.Version != 1 || key == "" {
		return broker.Result{}, context.Canceled
	}
	b.providerCalls++
	result := broker.Result{Output: json.RawMessage(`{"found":true}`), SideEffect: broker.SideEffectQuery, AuditRef: "audit-it"}
	if b.results == nil {
		b.results = make(map[string]broker.Result)
	}
	b.results[key] = result
	return result, nil
}
func (*integrationAgentBroker) Compensate(context.Context, broker.CapabilityRef, broker.Result) error {
	return nil
}

type integrationAgentValidator struct{}

func (integrationAgentValidator) Validate(context.Context, json.RawMessage, json.RawMessage) error {
	return nil
}

func TestAgentTaskPersistsPinnedStepAndCompletionAtomically(t *testing.T) {
	dsn := os.Getenv("LANTAI_TEST_DB_DSN")
	if dsn == "" {
		t.Fatal("LANTAI_TEST_DB_DSN is required")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tenant, workspace, runID, flowID := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		for _, table := range workflowTenantTables {
			if _, err := db.Exec(cleanup, "DELETE FROM wf."+table+" WHERE tenant_id=$1", tenant); err != nil {
				t.Error(err)
			}
		}
	}()
	flow, err := interpreter.NewFlow("agent-task-it", 1, "review", []interpreter.Node{{ID: "review", Type: interpreter.NodeAgent, Agent: "reviewer@3", Input: json.RawMessage(`{}`), OutputSchema: "review-v1", AgentBudget: interpreter.AgentBudget{MaxSteps: 5, MaxTokens: 50, MaxCostMicroCNY: 100, Timeout: time.Minute}, Next: "done"}, {ID: "done", Type: interpreter.NodeEnd}})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	ec := execctx.ExecContext{TenantID: tenant, WorkspaceID: workspace, RunID: runID, Principal: execctx.Principal{ID: uuid.NewString(), Kind: execctx.PrincipalUser}, TraceID: "agent-task-it", Budget: execctx.BudgetLease{RemainingTokens: 1000, RemainingCostMicroCNY: 1000, RemainingCalls: 20, RemainingMS: 60000}, PolicyVer: "policy-1", DataClass: execctx.DataClassConfidential, Deadline: at.Add(time.Minute)}
	runCtx, err := execctx.Inject(ctx, ec)
	if err != nil {
		t.Fatal(err)
	}
	if err := StartRun(runCtx, db, interpreter.New(nil), flowID, "integration", flow, json.RawMessage(`{}`), at); err != nil {
		t.Fatal(err)
	}
	workerCtx := execctx.MustInject(ctx, execctx.ExecContext{TenantID: tenant, WorkspaceID: workspace, Principal: execctx.Principal{ID: "worker", Kind: execctx.PrincipalService}, TraceID: "agent-worker-it", PolicyVer: "worker-policy", DataClass: execctx.DataClassInternal, Deadline: time.Now().Add(time.Minute)})
	tasks, err := ClaimTenantTasks(workerCtx, db, "agent", "worker", 1, time.Minute)
	if err != nil || len(tasks) != 1 {
		t.Fatalf("claim: %d %v", len(tasks), err)
	}
	definition := agentruntime.Definition{ID: uuid.NewString(), Version: 3, Model: "fake", SchemaRef: "review-v1", Tools: []agentruntime.Tool{{Capability: broker.CapabilityRef{Name: "kb.search", Version: 1}, SideEffect: broker.SideEffectQuery}}, OutputSchema: json.RawMessage(`{"type":"object"}`), Limits: agentruntime.Limits{MaxSteps: 10, MaxToolCalls: 2, MaxTokens: 500, MaxCostMicroCNY: 500, Timeout: time.Minute}}
	model, brokerPort := &integrationAgentModel{}, &integrationAgentBroker{}
	executor := &agentruntime.Runtime{Model: model, Broker: brokerPort, Validator: integrationAgentValidator{}}
	resolveFlow := func(context.Context, string, int64) (*interpreter.Flow, error) { return flow, nil }
	resolveAgent := func(context.Context, string, int64) (agentruntime.Definition, error) { return definition, nil }
	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")
	functionName, triggerName := "fail_agent_step_"+suffix, "fail_agent_step_trigger_"+suffix
	if _, err := db.Exec(ctx, fmt.Sprintf(`CREATE FUNCTION public.%s() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.type='agent.step' THEN RAISE EXCEPTION 'injected agent event failure'; END IF; RETURN NEW; END $$`, functionName)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, fmt.Sprintf(`CREATE TRIGGER %s BEFORE INSERT ON wf.run_events FOR EACH ROW EXECUTE FUNCTION public.%s()`, triggerName, functionName)); err != nil {
		t.Fatal(err)
	}
	if err := ExecuteAgentTask(workerCtx, db, interpreter.New(nil), resolveFlow, resolveAgent, executor, tasks[0], time.Now()); err == nil {
		t.Fatal("injected event write failure was ignored")
	}
	var beforeSeq int64
	var beforeEvents, beforeTasks int
	if err := db.QueryRow(ctx, "SELECT last_event_seq FROM wf.runs WHERE tenant_id=$1 AND run_id=$2", tenant, runID).Scan(&beforeSeq); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(ctx, "SELECT count(*) FROM wf.run_events WHERE tenant_id=$1 AND run_id=$2", tenant, runID).Scan(&beforeEvents); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(ctx, "SELECT count(*) FROM wf.tasks WHERE tenant_id=$1 AND run_id=$2", tenant, runID).Scan(&beforeTasks); err != nil {
		t.Fatal(err)
	}
	if beforeSeq != 1 || beforeEvents != 1 || beforeTasks != 1 || brokerPort.providerCalls != 1 {
		t.Fatalf("failed transition was partial: seq=%d events=%d tasks=%d provider_calls=%d", beforeSeq, beforeEvents, beforeTasks, brokerPort.providerCalls)
	}
	if _, err := db.Exec(ctx, fmt.Sprintf("DROP TRIGGER %s ON wf.run_events", triggerName)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, fmt.Sprintf("DROP FUNCTION public.%s()", functionName)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, "UPDATE wf.tasks SET lease_until=clock_timestamp()-interval '1 second' WHERE tenant_id=$1 AND run_id=$2", tenant, runID); err != nil {
		t.Fatal(err)
	}
	retried, err := ClaimTenantTasks(workerCtx, db, "agent", "worker-retry", 1, time.Minute)
	if err != nil || len(retried) != 1 {
		t.Fatalf("reclaim: %d %v", len(retried), err)
	}
	model.calls, model.requests = 0, nil
	if err := ExecuteAgentTask(workerCtx, db, interpreter.New(nil), resolveFlow, resolveAgent, executor, retried[0], time.Now()); err != nil {
		t.Fatal(err)
	}
	if len(brokerPort.keys) != 2 || brokerPort.keys[0] != brokerPort.keys[1] || brokerPort.providerCalls != 1 {
		t.Fatalf("redelivery repeated external tool effect: keys=%v provider_calls=%d", brokerPort.keys, brokerPort.providerCalls)
	}
	var state string
	var seq int64
	var taskCount, stepCount, completionCount int
	if err := db.QueryRow(ctx, "SELECT state,last_event_seq FROM wf.runs WHERE tenant_id=$1 AND run_id=$2", tenant, runID).Scan(&state, &seq); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(ctx, "SELECT count(*) FROM wf.tasks WHERE tenant_id=$1 AND run_id=$2", tenant, runID).Scan(&taskCount); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(ctx, "SELECT count(*) FILTER (WHERE type='agent.step'), count(*) FILTER (WHERE type='node.succeeded') FROM wf.run_events WHERE tenant_id=$1 AND run_id=$2", tenant, runID).Scan(&stepCount, &completionCount); err != nil {
		t.Fatal(err)
	}
	if state != "Succeeded" || seq != 4 || taskCount != 0 || stepCount != 2 || completionCount != 1 || model.calls != 2 || brokerPort.calls != 2 {
		t.Fatalf("atomic completion mismatch: state=%s seq=%d tasks=%d step=%d completion=%d", state, seq, taskCount, stepCount, completionCount)
	}
	if len(model.requests) != 2 || model.requests[0].RemainingTokens > 50 || model.requests[0].RemainingCostMicroCNY > 100 {
		t.Fatalf("DSL budgets escaped Runtime request: %+v", model.requests)
	}
	var stepPayload []byte
	if err := db.QueryRow(ctx, "SELECT payload FROM wf.run_events WHERE tenant_id=$1 AND run_id=$2 AND type='agent.step'", tenant, runID).Scan(&stepPayload); err != nil {
		t.Fatal(err)
	}
	if string(stepPayload) == "" || strings.Contains(string(stepPayload), "decision") || strings.Contains(string(stepPayload), "private") || strings.Contains(string(stepPayload), "confidential") {
		t.Fatalf("step event contains output or sensitive input: %s", stepPayload)
	}
}
