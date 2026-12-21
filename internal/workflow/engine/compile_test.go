package engine

import (
	"encoding/json"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/kalandramo/lantai/internal/workflow/dsl"
	"github.com/kalandramo/lantai/internal/workflow/interpreter"
)

// 一个覆盖全部四种已实现节点的 DSL 源，用于端到端编译。
const sample = `
apiVersion: flow/v1
kind: Flow
metadata: {name: demo, version: 7}
triggers:
  - {id: t1, type: manual, start: fetch}
nodes:
  - id: fetch
    type: capability
    capability: http.get@1
    input: {url: "https://x", retries: 3}
    timeout: 30s
    retry: {max: 3, backoff: exponential, initial: 1s}
    next: route
  - id: route
    type: switch
    cases: [{when: "inputs.vip", goto: boom}]
    default: done
  - id: boom
    type: fail
    reason: "vip not allowed"
  - id: done
    type: end
`

func parseFlow(t *testing.T, src string) *dsl.Flow {
	t.Helper()
	f, err := dsl.Parse([]byte(src))
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	return f
}

func TestCompileResolvesTriggerStart(t *testing.T) {
	f := parseFlow(t, sample)
	// 传入的发布版本必须优先于 metadata.version=7。
	ir, err := Compile(f, 42)
	if err != nil {
		t.Fatalf("编译失败: %v", err)
	}
	if ir.Ref() != "demo@42" {
		t.Fatalf("version 应取发布版本 42，实际 %s", ir.Ref())
	}
	if ir.Start != "fetch" {
		t.Fatalf("入口应为 trigger.start=fetch，实际 %s", ir.Start)
	}
}

func TestCompileCapabilityFields(t *testing.T) {
	ir, err := Compile(parseFlow(t, sample), 1)
	if err != nil {
		t.Fatal(err)
	}
	n, ok := ir.Node("fetch")
	if !ok {
		t.Fatal("缺少 fetch 节点")
	}
	if n.Type != interpreter.NodeCapability || n.Capability != "http.get@1" {
		t.Fatalf("capability 字段错误: %+v", n)
	}
	if n.Timeout != 30*time.Second {
		t.Fatalf("timeout 应 30s，实际 %v", n.Timeout)
	}
	if n.Retry.Max != 3 || n.Retry.Backoff != interpreter.BackoffExponential || n.Retry.Initial != time.Second {
		t.Fatalf("retry 映射错误: %+v", n.Retry)
	}
	if n.Next != "route" {
		t.Fatalf("next 错误: %s", n.Next)
	}
	// input 应是稳定排序的 JSON。
	var got map[string]any
	if err := json.Unmarshal(n.Input, &got); err != nil {
		t.Fatalf("input 不是合法 JSON: %v", err)
	}
	if got["url"] != "https://x" {
		t.Fatalf("input 内容错误: %s", n.Input)
	}
}

func TestCompileAgentNodeBudgetAndSchema(t *testing.T) {
	src := `
apiVersion: flow/v1
kind: Flow
metadata: {name: agent-demo, version: 1}
triggers: [{id: manual, type: manual, start: review}]
nodes:
  - id: review
    type: agent
    agent: reviewer@3
    input: {document: "{{ inputs.document }}"}
    output_schema: review-result-v1
    timeout: 2m
    budget: {max_steps: 8, max_tokens: 12000, max_cost_cny: 2.5, timeout: 90s}
    on_failure: {goto: done}
    next: route
  - id: route
    type: switch
    default: done
  - id: done
    type: end
`
	ir, err := Compile(parseFlow(t, src), 5)
	if err != nil {
		t.Fatal(err)
	}
	node, ok := ir.Node("review")
	if !ok || node.Type != interpreter.NodeAgent || node.Agent != "reviewer@3" || node.OutputSchema != "review-result-v1" {
		t.Fatalf("Agent node fields were not compiled: %+v", node)
	}
	if node.AgentBudget.MaxSteps != 8 || node.AgentBudget.MaxTokens != 12000 || node.AgentBudget.MaxCostMicroCNY != 2_500_000 || node.AgentBudget.Timeout != 90*time.Second {
		t.Fatalf("Agent budget was not compiled: %+v", node.AgentBudget)
	}
}

func TestPinnedAgentVersionsSnapshot(t *testing.T) {
	flow, err := interpreter.NewFlow("agents", 1, "a", []interpreter.Node{
		{ID: "a", Type: interpreter.NodeAgent, Agent: "reviewer@3"},
		{ID: "b", Type: interpreter.NodeAgent, Agent: "classifier@7"},
		{ID: "done", Type: interpreter.NodeEnd},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := pinnedAgentVersions(flow)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "{\"classifier\":7,\"reviewer\":3}" {
		t.Fatalf("unexpected Run version snapshot: %s", got)
	}
}

func TestCostCNYToMicroRoundsUpAndRejectsInvalid(t *testing.T) {
	for _, tc := range []struct {
		cny  float64
		want int64
	}{{1, 1_000_000}, {0.0000001, 1}, {1.25, 1_250_000}} {
		got, err := costCNYToMicro(tc.cny)
		if err != nil || got != tc.want {
			t.Fatalf("costCNYToMicro(%v)=%d,%v want %d", tc.cny, got, err, tc.want)
		}
	}
	for _, bad := range []float64{0, -1, math.Inf(1), math.NaN()} {
		if _, err := costCNYToMicro(bad); err == nil {
			t.Fatalf("invalid cost %v accepted", bad)
		}
	}
}

func TestCompileSwitchAndTerminals(t *testing.T) {
	ir, err := Compile(parseFlow(t, sample), 1)
	if err != nil {
		t.Fatal(err)
	}

	sw, _ := ir.Node("route")
	if sw.Type != interpreter.NodeSwitch || sw.Default != "done" {
		t.Fatalf("switch 映射错误: %+v", sw)
	}
	if len(sw.Cases) != 1 || sw.Cases[0].When != "inputs.vip" || sw.Cases[0].Goto != "boom" {
		t.Fatalf("switch cases 错误: %+v", sw.Cases)
	}

	fail, _ := ir.Node("boom")
	if fail.Type != interpreter.NodeFail || fail.Reason != "vip not allowed" {
		t.Fatalf("fail 映射错误: %+v", fail)
	}

	end, _ := ir.Node("done")
	if end.Type != interpreter.NodeEnd {
		t.Fatalf("end 映射错误: %+v", end)
	}
}

// 编译结果必须能被解释器直接驱动，这是 DSL→IR 真正闭环的证明。
func TestCompiledFlowRunsThroughInterpreter(t *testing.T) {
	ir, err := Compile(parseFlow(t, sample), 1)
	if err != nil {
		t.Fatal(err)
	}
	it := interpreter.New(stubEval{"inputs.vip": false})
	s := interpreter.State{
		RunID: "r1", TenantID: "t1", WorkspaceID: "w1",
		FlowName: "demo", FlowVersion: 1, Status: interpreter.StatusPending,
	}
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	tr, err := it.Next(s, interpreter.Event{
		Seq: 1, Kind: interpreter.EvRunStarted, OccurredAt: t0,
		Inputs: json.RawMessage(`{"vip":false}`),
	}, ir)
	if err != nil {
		t.Fatalf("run.started 失败: %v", err)
	}
	if tr.State.NodeID != "fetch" || tr.State.Status != interpreter.StatusRunning {
		t.Fatalf("应进入 fetch: %+v", tr.State)
	}

	// fetch 成功 → route(switch, vip=false→default done) → end 成功。
	tr, err = it.Next(tr.State, interpreter.Event{
		Seq: 2, Kind: interpreter.EvNodeSucceeded, OccurredAt: t0.Add(time.Second),
		NodeID: "fetch", Attempt: 1, Output: json.RawMessage(`{"ok":true}`),
	}, ir)
	if err != nil {
		t.Fatalf("node.succeeded 失败: %v", err)
	}
	if tr.State.Status != interpreter.StatusSucceeded || tr.State.NodeID != "done" {
		t.Fatalf("应走 default 到 done 并成功: %+v", tr.State)
	}
}

func TestCompileParsesDayDuration(t *testing.T) {
	src := `
apiVersion: flow/v1
kind: Flow
metadata: {name: demo}
triggers: [{id: t1, type: manual, start: work}]
nodes:
  - {id: work, type: capability, capability: c@1, timeout: 2d, next: done}
  - {id: done, type: end}
`
	ir, err := Compile(parseFlow(t, src), 1)
	if err != nil {
		t.Fatal(err)
	}
	n, _ := ir.Node("work")
	if n.Timeout != 48*time.Hour {
		t.Fatalf("2d 应解析为 48h，实际 %v", n.Timeout)
	}
}

func TestCompileRejectsUnsupportedType(t *testing.T) {
	src := `
apiVersion: flow/v1
kind: Flow
metadata: {name: demo}
triggers: [{id: t1, type: manual, start: t}]
nodes:
  - {id: t, type: transform, expr: "inputs.x", output_key: y, next: done}
  - {id: done, type: end}
`
	_, err := Compile(parseFlow(t, src), 1)
	if !errors.Is(err, ErrUnsupportedNodeType) {
		t.Fatalf("transform 本批次应报 ErrUnsupportedNodeType，实际 %v", err)
	}
}

func TestResolveStartFallsBackToFirstNode(t *testing.T) {
	src := `
apiVersion: flow/v1
kind: Flow
metadata: {name: demo}
triggers: [{id: t1, type: manual}]
nodes:
  - {id: only, type: end}
`
	ir, err := Compile(parseFlow(t, src), 1)
	if err != nil {
		t.Fatal(err)
	}
	if ir.Start != "only" {
		t.Fatalf("无 trigger.start 应回退 nodes[0]=only，实际 %s", ir.Start)
	}
}

// stubEval 复刻 interpreter 测试里的桩求值器，供端到端用例使用。
type stubEval map[string]bool

func (s stubEval) EvalBool(expr string, _ interpreter.Scope) (bool, error) {
	return s[expr], nil
}

func TestCompileHumanTask(t *testing.T) {
	src := `
apiVersion: flow/v1
kind: Flow
metadata: {name: leave}
triggers: [{id: t1, type: manual, start: approve}]
nodes:
  - id: approve
    type: human_task
    assignee: {role: manager}
    form: forms/leave@1
    sla: {due: 2d, escalate_to: {role: director}}
    on_timeout: {action: reject}
    on_result:
      - {when: "nodes.approve.approved", goto: done}
      - {when: "!nodes.approve.approved", goto: no}
  - {id: done, type: end}
  - {id: no, type: fail, reason: rejected}
`
	ir, err := Compile(parseFlow(t, src), 1)
	if err != nil {
		t.Fatalf("编译失败: %v", err)
	}
	n, _ := ir.Node("approve")
	if n.Type != interpreter.NodeHumanTask || n.FormRef != "forms/leave@1" {
		t.Fatalf("human_task 映射错误: %+v", n)
	}
	if n.SLADue != 48*time.Hour || string(n.SLAEscalateTo) != `{"role":"director"}` {
		t.Fatalf("sla 映射错误: due=%v escalate=%s", n.SLADue, n.SLAEscalateTo)
	}
	if n.TimeoutAction != interpreter.TimeoutReject || len(n.OnResult) != 2 {
		t.Fatalf("on_timeout/on_result 映射错误: %+v", n)
	}
}

func TestCompileHumanTaskManualTimeout(t *testing.T) {
	src := `
apiVersion: flow/v1
kind: Flow
metadata: {name: manual_timeout}
triggers: [{id: t1, type: manual, start: approve}]
nodes:
  - id: approve
    type: human_task
    assignee: {role: manager}
    form: forms/leave@1
    sla: {due: 1h, escalate_to: {role: director}}
    on_timeout: {action: manual}
    next: done
  - {id: done, type: end}
`
	ir, err := Compile(parseFlow(t, src), 1)
	if err != nil {
		t.Fatalf("静态合法的 manual 超时动作应可编译: %v", err)
	}
	n, ok := ir.Node("approve")
	if !ok || n.TimeoutAction != interpreter.TimeoutManual {
		t.Fatalf("manual 超时动作未映射到 IR: %+v", n)
	}
}

func TestCompileWaitVariants(t *testing.T) {
	src := `
apiVersion: flow/v1
kind: Flow
metadata: {name: w}
triggers: [{id: t1, type: manual, start: delay}]
nodes:
  - {id: delay, type: wait, for: 10m, next: sig}
  - {id: sig, type: wait, signal: payment.confirmed, for: 1h, on_timeout: {goto: late}, next: done}
  - {id: done, type: end}
  - {id: late, type: fail, reason: late}
`
	ir, err := Compile(parseFlow(t, src), 1)
	if err != nil {
		t.Fatalf("编译失败: %v", err)
	}
	d, _ := ir.Node("delay")
	if d.Type != interpreter.NodeWait || d.WaitFor != 10*time.Minute || d.Signal != "" {
		t.Fatalf("纯延时 wait 映射错误: %+v", d)
	}
	s, _ := ir.Node("sig")
	if s.Signal != "payment.confirmed" || s.WaitFor != time.Hour || s.OnTimeoutGoto != "late" {
		t.Fatalf("信号 wait 映射错误: %+v", s)
	}
}

func TestCompileWaitUntilUnsupported(t *testing.T) {
	src := `
apiVersion: flow/v1
kind: Flow
metadata: {name: w}
triggers: [{id: t1, type: manual, start: w}]
nodes:
  - {id: w, type: wait, signal: s, until: "nodes.w.ok", next: done}
  - {id: done, type: end}
`
	_, err := Compile(parseFlow(t, src), 1)
	if !errors.Is(err, ErrUnsupportedNodeType) {
		t.Fatalf("until 本批次应报 ErrUnsupportedNodeType，实际 %v", err)
	}
}
