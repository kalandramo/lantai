//go:build integration

package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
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
	"github.com/santhosh-tekuri/jsonschema/v6"
)

type scenarioAAgentModel struct{}

func (scenarioAAgentModel) Complete(_ context.Context, request agentruntime.Request) (agentruntime.Response, error) {
	var input struct {
		Text       string `json:"text"`
		ContractID string `json:"contract_id"`
	}
	if err := json.Unmarshal(request.Input, &input); err != nil || input.Text == "" || input.ContractID == "" {
		return agentruntime.Response{}, fmt.Errorf("scenario A model received incomplete parsed contract: %s", request.Input)
	}
	risk := "medium"
	if bytes.Contains([]byte(input.Text), []byte("unlimited liability")) {
		risk = "high"
	}
	output, err := json.Marshal(map[string]string{"risk": risk, "summary": "reviewed " + input.ContractID})
	if err != nil {
		return agentruntime.Response{}, err
	}
	return agentruntime.Response{Output: output, TokensIn: 8, TokensOut: 4, CostMicroCNY: 3}, nil
}

type scenarioAAgentValidator struct{}

func (scenarioAAgentValidator) Validate(_ context.Context, schema, output json.RawMessage) error {
	document, err := jsonschema.UnmarshalJSON(bytes.NewReader(schema))
	if err != nil {
		return fmt.Errorf("decode scenario A Agent schema: %w", err)
	}
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	if err := compiler.AddResource("urn:lantai:test:contract-review", document); err != nil {
		return err
	}
	compiled, err := compiler.Compile("urn:lantai:test:contract-review")
	if err != nil {
		return err
	}
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(output))
	if err != nil {
		return err
	}
	return compiled.Validate(value)
}

type scenarioABroker struct {
	calls          []string
	keys           []string
	inputs         []string
	updates        int
	status         string
	seen           map[string]broker.Result
	failNextUpdate bool
}

func (b *scenarioABroker) Invoke(_ context.Context, ref broker.CapabilityRef, input json.RawMessage, key string) (broker.Result, error) {
	if key == "" {
		return broker.Result{}, fmt.Errorf("scenario A capability call missing idempotency key")
	}
	if result, ok := b.seen[key]; ok {
		return result, nil
	}
	b.calls = append(b.calls, ref.Name+"@"+fmt.Sprint(ref.Version))
	b.keys = append(b.keys, key)
	b.inputs = append(b.inputs, string(input))
	switch ref.Name {
	case "doc.parse":
		var args struct {
			FileID string `json:"file_id"`
		}
		if err := json.Unmarshal(input, &args); err != nil || args.FileID == "" {
			return broker.Result{}, fmt.Errorf("scenario A parser received invalid file input: %s", input)
		}
		output, _ := json.Marshal(map[string]string{"text": "contract " + args.FileID + " with unlimited liability", "contract_id": "contract-1"})
		result := broker.Result{Output: output, SideEffect: broker.SideEffectQuery, IdempotencyKey: key}
		b.seen[key] = result
		return result, nil
	case "contract.update_status":
		var args struct {
			ContractID string `json:"contract_id"`
			Risk       string `json:"risk"`
		}
		if err := json.Unmarshal(input, &args); err != nil || args.ContractID != "contract-1" || args.Risk != "high" {
			return broker.Result{}, fmt.Errorf("scenario A status input mismatch: %s", input)
		}
		if b.failNextUpdate {
			b.failNextUpdate = false
			return broker.Result{}, &broker.InvocationError{Class: broker.ErrorRetryable, Code: "scenario_transient", Message: "transient deterministic test failure"}
		}
		b.updates++
		b.status = "reviewed"
		result := broker.Result{Output: json.RawMessage(`{"ok":true,"contract_id":"contract-1","previous_status":"draft"}`), SideEffect: broker.SideEffectCommand, IdempotencyKey: key}
		b.seen[key] = result
		return result, nil
	default:
		return broker.Result{}, fmt.Errorf("unexpected scenario A capability %s@%d", ref.Name, ref.Version)
	}
}

func (*scenarioABroker) Compensate(context.Context, broker.CapabilityRef, broker.Result) error {
	return fmt.Errorf("unexpected compensation in forward scenario")
}

type scenarioAApprovalEvaluator struct{}

func TestScenarioAValueMappingUsesAgentOutput(t *testing.T) {
	evaluator := scenarioAApprovalEvaluator{}
	scope := interpreter.Scope{
		Inputs: json.RawMessage(`{"contract_id":"contract-1"}`),
		Nodes:  map[string]json.RawMessage{"review": json.RawMessage(`{"risk":"low","summary":"routine"}`)},
	}
	value, err := evaluator.EvalValue("${nodes.review.output.risk}", scope)
	if err != nil || value != "low" {
		t.Fatalf("Agent output mapping = %v, %v; want low", value, err)
	}
	contractID, err := evaluator.EvalValue("${inputs.contract_id}", scope)
	if err != nil || contractID != "contract-1" {
		t.Fatalf("Run input mapping = %v, %v; want contract-1", contractID, err)
	}
}

func (scenarioAApprovalEvaluator) EvalBool(expr string, scope interpreter.Scope) (bool, error) {
	var result struct {
		Approved bool `json:"approved"`
	}
	if err := json.Unmarshal(scope.Nodes["approve"], &result); err != nil {
		return false, err
	}
	switch expr {
	case "nodes.approve.approved":
		return result.Approved, nil
	case "!nodes.approve.approved":
		return !result.Approved, nil
	default:
		return false, fmt.Errorf("unexpected scenario A expression %q", expr)
	}
}

func (scenarioAApprovalEvaluator) EvalValue(expr string, scope interpreter.Scope) (any, error) {
	if len(expr) >= 3 && strings.HasPrefix(expr, "${") && strings.HasSuffix(expr, "}") {
		expr = expr[2 : len(expr)-1]
	}
	switch expr {
	case "nodes.parse.output.text":
		var value map[string]any
		if err := json.Unmarshal(scope.Nodes["parse"], &value); err != nil {
			return nil, err
		}
		return value["text"], nil
	case "inputs.contract_id":
		var value map[string]any
		if err := json.Unmarshal(scope.Inputs, &value); err != nil {
			return nil, err
		}
		return value["contract_id"], nil
	default:
		parts := strings.Split(expr, ".")
		if len(parts) == 4 && parts[0] == "nodes" && parts[2] == "output" {
			var value map[string]any
			if err := json.Unmarshal(scope.Nodes[parts[1]], &value); err != nil {
				return nil, err
			}
			resolved, ok := value[parts[3]]
			if !ok {
				return nil, fmt.Errorf("node %q output has no field %q", parts[1], parts[3])
			}
			return resolved, nil
		}
		return nil, fmt.Errorf("unexpected scenario A value expression %q", expr)
	}
}

func TestScenarioAContractReviewApprovalRejectionAndTimeout(t *testing.T) {
	dsn := os.Getenv("LANTAI_TEST_DB_DSN")
	if dsn == "" {
		t.Fatal("LANTAI_TEST_DB_DSN is required; scenario acceptance must not silently skip")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tenant, workspace, flowID := uuid.NewString(), uuid.NewString(), uuid.NewString()
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if _, err := db.Exec(cleanup, "DELETE FROM wf.card_action_uses WHERE tenant_id=$1", tenant); err != nil {
			t.Error(err)
		}
		for _, table := range workflowTenantTables {
			if _, err := db.Exec(cleanup, "DELETE FROM wf."+table+" WHERE tenant_id=$1", tenant); err != nil {
				t.Error(err)
			}
		}
	}()

	flow, err := interpreter.NewFlow("scenario-a-contract-review", 1, "parse", []interpreter.Node{
		{ID: "parse", Type: interpreter.NodeCapability, Capability: "doc.parse@1", Input: json.RawMessage(`{"file_id":"file-1"}`), Next: "review", Timeout: 30 * time.Second},
		{ID: "review", Type: interpreter.NodeAgent, Agent: "contract-reviewer@3", Input: json.RawMessage(`{"text":"${nodes.parse.output.text}","contract_id":"${inputs.contract_id}"}`), OutputSchema: "contract-review-v1", AgentBudget: interpreter.AgentBudget{MaxSteps: 4, MaxTokens: 100, MaxCostMicroCNY: 100, Timeout: time.Minute}, Next: "approve"},
		{ID: "approve", Type: interpreter.NodeHumanTask, Assignee: json.RawMessage(`{"role":"legal"}`), FormRef: "forms/contract-review@1", SLADue: time.Minute, TimeoutAction: interpreter.TimeoutReject, OnResult: []interpreter.Case{{When: "nodes.approve.approved", Goto: "update"}, {When: "!nodes.approve.approved", Goto: "rejected"}}},
		{ID: "update", Type: interpreter.NodeCapability, Capability: "contract.update_status@3", Input: json.RawMessage(`{"contract_id":"${inputs.contract_id}","status":"reviewed","risk":"${nodes.review.output.risk}"}`), SideEffect: true, Retry: interpreter.Retry{Max: 2, Backoff: interpreter.BackoffFixed, Initial: time.Second}, Next: "done", Timeout: 10 * time.Second},
		{ID: "done", Type: interpreter.NodeEnd},
		{ID: "rejected", Type: interpreter.NodeFail, Reason: "contract review rejected or timed out"},
	})
	if err != nil {
		t.Fatal(err)
	}
	resolveFlow := func(_ context.Context, name string, version int64) (*interpreter.Flow, error) {
		if name != flow.Name || version != flow.Version {
			return nil, fmt.Errorf("unexpected pinned flow %s@%d", name, version)
		}
		return flow, nil
	}
	it := interpreter.New(scenarioAApprovalEvaluator{})
	model := scenarioAAgentModel{}
	definition := agentruntime.Definition{
		ID: uuid.NewString(), Version: 3, Model: "deterministic-integration", SchemaRef: "contract-review-v1",
		OutputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["risk","summary"],"properties":{"risk":{"type":"string"},"summary":{"type":"string"}}}`),
		Limits:       agentruntime.Limits{MaxSteps: 4, MaxToolCalls: 2, MaxTokens: 100, MaxCostMicroCNY: 100, Timeout: time.Minute},
	}
	resolveAgent := func(_ context.Context, name string, version int64) (agentruntime.Definition, error) {
		if name != "contract-reviewer" || version != 3 {
			return agentruntime.Definition{}, fmt.Errorf("unexpected pinned Agent %s@%d", name, version)
		}
		return definition, nil
	}
	workerID := uuid.NewString()

	for _, tc := range []struct {
		name       string
		decision   string
		wantStatus interpreter.Status
		wantUpdate int
	}{
		{name: "approved", decision: "approve", wantStatus: interpreter.StatusSucceeded, wantUpdate: 1},
		{name: "approved_retry", decision: "approve", wantStatus: interpreter.StatusSucceeded, wantUpdate: 1},
		{name: "rejected", decision: "reject", wantStatus: interpreter.StatusFailed},
		{name: "timeout", decision: "timeout", wantStatus: interpreter.StatusFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runID, principalID := uuid.NewString(), uuid.NewString()
			at := time.Now().UTC().Truncate(time.Microsecond)
			runEC := execctx.ExecContext{TenantID: tenant, WorkspaceID: workspace, RunID: runID, Principal: execctx.Principal{ID: principalID, Kind: execctx.PrincipalUser}, TraceID: "scenario-a-it-" + tc.name, PolicyVer: "scenario-policy@1", DataClass: execctx.DataClassConfidential, Budget: execctx.BudgetLease{RemainingTokens: 1000, RemainingCostMicroCNY: 1000, RemainingCalls: 20, RemainingMS: 60000}, Deadline: at.Add(5 * time.Minute)}
			runCtx := execctx.MustInject(ctx, runEC)
			if err := StartRun(runCtx, db, it, flowID, "scenario-a-"+tc.name, flow, json.RawMessage(`{"contract_id":"contract-1","file_id":"file-1"}`), at); err != nil {
				t.Fatal(err)
			}
			workerCtx := execctx.MustInject(ctx, execctx.ExecContext{TenantID: tenant, WorkspaceID: workspace, Principal: execctx.Principal{ID: workerID, Kind: execctx.PrincipalService}, TraceID: "scenario-a-worker", PolicyVer: "worker-policy", DataClass: execctx.DataClassInternal, Deadline: time.Now().Add(5 * time.Minute)})
			callBroker := &scenarioABroker{seen: make(map[string]broker.Result), failNextUpdate: tc.name == "approved_retry"}
			if err := executeScenarioCapability(t, workerCtx, db, it, resolveFlow, callBroker); err != nil {
				t.Fatal(err)
			}
			if err := executeScenarioAgent(t, workerCtx, db, it, resolveFlow, resolveAgent, &agentruntime.Runtime{Model: model, Broker: callBroker, Validator: scenarioAAgentValidator{}}, flow); err != nil {
				var snapshot []byte
				var status string
				_ = db.QueryRow(ctx, "SELECT state,context FROM wf.runs WHERE tenant_id=$1 AND run_id=$2", tenant, runID).Scan(&status, &snapshot)
				t.Fatalf("%v; Run status=%s snapshot=%s", err, status, snapshot)
			}

			var state interpreter.State
			if err := db.QueryRow(ctx, "SELECT context FROM wf.runs WHERE tenant_id=$1 AND run_id=$2", tenant, runID).Scan(&state); err != nil {
				t.Fatal(err)
			}
			if state.Status != interpreter.StatusWaiting || state.PendingHumanTaskID == "" {
				t.Fatalf("review did not enter human approval: %+v", state)
			}
			if tc.decision == "timeout" {
				if _, err := db.Exec(ctx, "UPDATE wf.timers SET fire_at=clock_timestamp()-interval '1 second' WHERE tenant_id=$1 AND run_id=$2 AND fired_at IS NULL", tenant, runID); err != nil {
					t.Fatal(err)
				}
				if count, err := ProcessDueTimerTransitions(workerCtx, db, it, resolveFlow, 10); err != nil || count != 1 {
					t.Fatalf("process approval timeout: count=%d err=%v", count, err)
				}
			} else {
				taskStatus, action := "completed", "approve"
				if tc.decision == "reject" {
					taskStatus, action = "rejected", "reject"
				}
				payload, err := json.Marshal(map[string]any{
					"schema_version": 1, "kind": "human_task_action", "human_task_id": HumanTaskDBID(state.PendingHumanTaskID),
					"human_task_key": state.PendingHumanTaskID, "task_status": taskStatus, "action_key": action, "decided_by": principalID,
				})
				if err != nil {
					t.Fatal(err)
				}
				tokenHash := sha256.Sum256([]byte("scenario-a-card-token-" + tc.name))
				if _, err := db.Exec(ctx, `INSERT INTO wf.card_action_uses (tenant_id,human_task_id,token_hash,event_id,principal_id,consumed_at) VALUES ($1,$2,$3,$4,$5,$6)`, tenant, HumanTaskDBID(state.PendingHumanTaskID), tokenHash[:], uuid.NewString(), principalID, time.Now().UTC()); err != nil {
					t.Fatal(err)
				}
				if _, err := db.Exec(ctx, `INSERT INTO wf.signals (signal_id,tenant_id,run_id,name,dedup_key,payload,received_at) VALUES ($1,$2,$3,$4,$5,$6::jsonb,$7)`, uuid.NewString(), tenant, runID, humanTaskActionSignalName, "scenario-action-"+tc.name, payload, time.Now().UTC()); err != nil {
					t.Fatal(err)
				}
				if count, err := ProcessPendingSignals(workerCtx, db, it, resolveFlow, 10); err != nil || count != 1 {
					t.Fatalf("process human decision: count=%d err=%v", count, err)
				}
			}

			if state, err := loadScenarioRunState(runCtx, db, runID); err != nil {
				t.Fatal(err)
			} else if state.Status == interpreter.StatusRunning && state.NodeID == "update" {
				if err := executeScenarioCapability(t, workerCtx, db, it, resolveFlow, callBroker); err != nil {
					t.Fatal(err)
				}
			}
			if tc.name == "approved_retry" {
				if _, err := db.Exec(ctx, "UPDATE wf.timers SET fire_at=clock_timestamp()-interval '1 second' WHERE tenant_id=$1 AND run_id=$2 AND fired_at IS NULL", tenant, runID); err != nil {
					t.Fatal(err)
				}
				if count, err := ProcessDueTimerTransitions(workerCtx, db, it, resolveFlow, 10); err != nil || count != 1 {
					t.Fatalf("process capability retry timer: count=%d err=%v", count, err)
				}
				if err := executeScenarioCapability(t, workerCtx, db, it, resolveFlow, callBroker); err != nil {
					t.Fatalf("retry capability task: %v", err)
				}
			}
			final, err := loadScenarioRunState(runCtx, db, runID)
			if err != nil {
				t.Fatal(err)
			}
			if final.Status != tc.wantStatus || callBroker.updates != tc.wantUpdate {
				t.Fatalf("scenario outcome mismatch: state=%s node=%s failure=%+v provider_updates=%d calls=%v inputs=%v want=%s/%d", final.Status, final.NodeID, final.Failure, callBroker.updates, callBroker.calls, callBroker.inputs, tc.wantStatus, tc.wantUpdate)
			}
			if tc.wantUpdate == 1 {
				key := runID + "/update"
				if _, err := callBroker.Invoke(workerCtx, broker.CapabilityRef{Name: "contract.update_status", Version: 3}, json.RawMessage("{\"contract_id\":\"contract-1\",\"risk\":\"high\",\"status\":\"reviewed\"}"), key); err != nil {
					t.Fatalf("duplicate Broker delivery: %v", err)
				}
				if callBroker.updates != 1 {
					t.Fatalf("duplicate delivery repeated business effect: updates=%d", callBroker.updates)
				}
				if tc.name == "approved_retry" && (len(callBroker.keys) != 3 || callBroker.keys[1] != callBroker.keys[2]) {
					t.Fatalf("retry did not preserve idempotency key: %v", callBroker.keys)
				}
			}
			wantCalls := []string{"doc.parse@1"}
			if tc.wantUpdate == 1 {
				wantCalls = append(wantCalls, "contract.update_status@3")
				if tc.name == "approved_retry" {
					wantCalls = append(wantCalls, "contract.update_status@3")
				}
			}
			if fmt.Sprint(callBroker.calls) != fmt.Sprint(wantCalls) {
				t.Fatalf("wrong Broker path: got=%v want=%v", callBroker.calls, wantCalls)
			}
			var humanStatus string
			if err := db.QueryRow(ctx, "SELECT status FROM wf.human_tasks WHERE tenant_id=$1 AND run_id=$2", tenant, runID).Scan(&humanStatus); err != nil {
				t.Fatal(err)
			}
			wantHumanStatus := "completed"
			if tc.decision == "reject" {
				wantHumanStatus = "rejected"
			} else if tc.decision == "timeout" {
				wantHumanStatus = "timed_out"
			}
			if humanStatus != wantHumanStatus {
				t.Fatalf("human task status=%s want=%s", humanStatus, wantHumanStatus)
			}
			var eventCount int
			if err := db.QueryRow(ctx, "SELECT count(*) FROM wf.run_events WHERE tenant_id=$1 AND run_id=$2", tenant, runID).Scan(&eventCount); err != nil || eventCount < 5 {
				t.Fatalf("missing durable scenario events: count=%d err=%v", eventCount, err)
			}
			eventCtx := execctx.MustInject(ctx, runEC)
			events, err := ReadRunEvents(eventCtx, db)
			if err != nil {
				t.Fatalf("verify scenario Run event chain: %v", err)
			}
			initial := interpreter.State{RunID: runID, TenantID: tenant, WorkspaceID: workspace, FlowName: flow.Name, FlowVersion: flow.Version, Status: interpreter.StatusPending}
			replayed, err := it.ReplayPersisted(initial, events, flow)
			if err != nil || replayed.Status != final.Status || replayed.Seq != final.Seq || replayed.NodeID != final.NodeID {
				t.Fatalf("scenario event replay mismatch: replay=%+v final=%+v err=%v", replayed, final, err)
			}
		})
	}
}

func executeScenarioCapability(t *testing.T, workerCtx context.Context, db *pgxpool.Pool, it *interpreter.Interpreter, resolve FlowResolver, callBroker broker.Broker) error {
	t.Helper()
	tasks, err := ClaimTenantTasks(workerCtx, db, "capability", "scenario-worker", 1, time.Minute)
	if err != nil || len(tasks) != 1 {
		return fmt.Errorf("claim scenario capability task: count=%d err=%w", len(tasks), err)
	}
	state, stateErr := loadScenarioRunState(workerCtx, db, tasks[0].RunID)
	var lastEventSeq int64
	seqErr := db.QueryRow(workerCtx, "SELECT last_event_seq FROM wf.runs WHERE tenant_id=$1 AND run_id=$2", tasks[0].TenantID, tasks[0].RunID).Scan(&lastEventSeq)
	if stateErr != nil || seqErr != nil || state.NodeID != tasks[0].NodeID || state.Attempt != int(tasks[0].Attempt) || state.Seq != lastEventSeq {
		return fmt.Errorf("scenario claimed task does not match state: task=%+v state=%+v last_event_seq=%d state_err=%v seq_err=%v", tasks[0], state, lastEventSeq, stateErr, seqErr)
	}
	if err := ExecuteCapabilityTask(workerCtx, db, it, resolve, callBroker, tasks[0], time.Now().UTC()); err != nil {
		var dbState string
		var flowVersion int64
		var dbWorkspace string
		_ = db.QueryRow(workerCtx, "SELECT state,flow_version,workspace_id::text FROM wf.runs WHERE tenant_id=$1 AND run_id=$2", tasks[0].TenantID, tasks[0].RunID).Scan(&dbState, &flowVersion, &dbWorkspace)
		return fmt.Errorf("execute claimed capability task node=%s attempt=%d payload=%s state=%+v db_state=%s db_flow=%d db_workspace=%s: %w", tasks[0].NodeID, tasks[0].Attempt, tasks[0].Payload, state, dbState, flowVersion, dbWorkspace, err)
	}
	return nil
}

func executeScenarioAgent(t *testing.T, workerCtx context.Context, db *pgxpool.Pool, it *interpreter.Interpreter, resolve FlowResolver, resolveAgent AgentDefinitionResolver, executor AgentExecutor, flow *interpreter.Flow) error {
	t.Helper()
	tasks, err := ClaimTenantTasks(workerCtx, db, "agent", "scenario-agent-worker", 1, time.Minute)
	if err != nil || len(tasks) != 1 {
		return fmt.Errorf("claim scenario Agent task: count=%d err=%v", len(tasks), err)
	}
	return ExecuteAgentTask(workerCtx, db, it, resolve, resolveAgent, executor, tasks[0], time.Now().UTC())
}

func loadScenarioRunState(ctx context.Context, db *pgxpool.Pool, run string) (interpreter.State, error) {
	var state interpreter.State
	var raw []byte
	ec, err := execctx.FromContext(ctx)
	if err != nil {
		return state, err
	}
	if err := db.QueryRow(ctx, "SELECT context FROM wf.runs WHERE tenant_id=$1 AND run_id=$2", ec.TenantID, run).Scan(&raw); err != nil {
		return state, err
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		return state, err
	}
	return state, nil
}
