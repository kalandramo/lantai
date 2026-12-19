package interpreter

import (
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func approvalFlow(t *testing.T, escalate bool, action TimeoutAction) *Flow {
	t.Helper()
	n := Node{
		ID: "approve", Type: NodeHumanTask,
		Assignee:      json.RawMessage(`{"role":"manager"}`),
		FormRef:       "forms/leave@1",
		SLADue:        time.Hour,
		TimeoutAction: action,
		OnResult: []Case{
			{When: "nodes.approve.approved", Goto: "done"},
			{When: "!nodes.approve.approved", Goto: "rejected"},
		},
	}
	if escalate {
		n.SLAEscalateTo = json.RawMessage(`{"role":"director"}`)
	}
	f, err := NewFlow("leave", 1, "approve", []Node{
		n,
		{ID: "done", Type: NodeEnd},
		{ID: "rejected", Type: NodeFail, Reason: "审批拒绝"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func approvalState() State {
	return State{RunID: "run-1", TenantID: "t-1", WorkspaceID: "ws-1",
		FlowName: "leave", FlowVersion: 1, Status: StatusPending}
}

type approvalOutputEvaluator struct{}

func (approvalOutputEvaluator) EvalBool(expr string, scope Scope) (bool, error) {
	var output struct {
		Approved bool `json:"approved"`
	}
	if err := json.Unmarshal(scope.Nodes["approve"], &output); err != nil {
		return false, err
	}
	switch expr {
	case "nodes.approve.approved":
		return output.Approved, nil
	case "!nodes.approve.approved":
		return !output.Approved, nil
	default:
		return false, errors.New("unexpected expression: " + expr)
	}
}

func TestHumanTaskCreatesTaskAndDueTimer(t *testing.T) {
	f := approvalFlow(t, false, TimeoutFail)
	it := New(stubEval{})
	tr, err := it.Next(approvalState(), started(1, t0, `{}`), f)
	if err != nil {
		t.Fatal(err)
	}
	if tr.State.Status != StatusWaiting || tr.State.PendingHumanTaskID != "ht:run-1:approve:1" {
		t.Fatalf("应等待人工任务: %+v", tr.State)
	}
	if tr.State.PendingTimerKind != "sla_due" {
		t.Fatalf("无 escalate_to 时应直接等 sla_due，实际 %s", tr.State.PendingTimerKind)
	}
	ct, ok := findCmd[*CreateHumanTask](tr.Commands)
	if !ok {
		t.Fatal("缺少 CreateHumanTask")
	}
	if !ct.DueAt.Equal(t0.Add(time.Hour)) || ct.FormRef != "forms/leave@1" {
		t.Fatalf("CreateHumanTask 字段错误: %+v", ct)
	}
	tm, ok := findCmd[*ScheduleTimer](tr.Commands)
	if !ok || tm.Purpose != "sla_due" || !tm.FireAt.Equal(t0.Add(time.Hour)) {
		t.Fatalf("sla_due 定时器错误: %+v", tm)
	}
}

func TestHumanTaskApprovedRoutesByOnResult(t *testing.T) {
	f := approvalFlow(t, false, TimeoutFail)
	it := New(stubEval{truthy: map[string]bool{"nodes.approve.approved": true}})
	waiting, _ := it.Next(approvalState(), started(1, t0, `{}`), f)

	tr, err := it.Next(waiting.State, Event{
		Seq: 2, Kind: EvTaskCompleted, OccurredAt: t0.Add(10 * time.Minute),
		NodeID: "approve", HumanTaskID: "ht:run-1:approve:1",
		TaskStatus: "completed", TaskResult: json.RawMessage(`{"comment":"ok"}`), DecidedBy: "u-1",
	}, f)
	if err != nil {
		t.Fatal(err)
	}
	if tr.State.Status != StatusSucceeded || tr.State.NodeID != "done" {
		t.Fatalf("通过后应到 done: %+v", tr.State)
	}
	if tr.State.PendingHumanTaskID != "" || tr.State.PendingTimer != "" {
		t.Fatalf("等待态未清空: %+v", tr.State)
	}
	cl, ok := findCmd[*CloseHumanTask](tr.Commands)
	if !ok || cl.Status != "completed" || cl.DecidedBy != "u-1" {
		t.Fatalf("CloseHumanTask 错误: %+v", cl)
	}
	if _, ok := findCmd[*CancelTimer](tr.Commands); !ok {
		t.Fatal("完成后必须取消 SLA 定时器")
	}
	var out map[string]any
	_ = json.Unmarshal(tr.State.Outputs["approve"], &out)
	if out["approved"] != true || out["comment"] != "ok" || out["decided_by"] != "u-1" {
		t.Fatalf("输出合并错误: %s", tr.State.Outputs["approve"])
	}
}

func TestHumanTaskRejectedRoutesToReject(t *testing.T) {
	f := approvalFlow(t, false, TimeoutFail)
	it := New(stubEval{truthy: map[string]bool{"!nodes.approve.approved": true}})
	waiting, _ := it.Next(approvalState(), started(1, t0, `{}`), f)
	tr, err := it.Next(waiting.State, Event{
		Seq: 2, Kind: EvTaskCompleted, OccurredAt: t0.Add(time.Minute),
		NodeID: "approve", HumanTaskID: "ht:run-1:approve:1", TaskStatus: "rejected",
	}, f)
	if err != nil {
		t.Fatal(err)
	}
	if tr.State.Status != StatusFailed || tr.State.NodeID != "rejected" {
		t.Fatalf("拒绝后应到 rejected 失败节点: %+v", tr.State)
	}
}

func TestHumanTaskEscalatesThenTimesOut(t *testing.T) {
	f := approvalFlow(t, true, TimeoutFail)
	it := New(stubEval{})
	waiting, _ := it.Next(approvalState(), started(1, t0, `{}`), f)
	if waiting.State.PendingTimerKind != "sla_escalate" {
		t.Fatalf("有 escalate_to 时应先等 sla_escalate，实际 %s", waiting.State.PendingTimerKind)
	}

	esc, err := it.Next(waiting.State, Event{
		Seq: 2, Kind: EvTimerFired, OccurredAt: t0.Add(time.Hour),
		NodeID: "approve", TimerID: waiting.State.PendingTimer,
	}, f)
	if err != nil {
		t.Fatal(err)
	}
	if esc.State.Status != StatusWaiting || esc.State.PendingTimerKind != "sla_due" {
		t.Fatalf("升级后应继续等 sla_due: %+v", esc.State)
	}
	e, ok := findCmd[*EscalateHumanTask](esc.Commands)
	if !ok || string(e.EscalatedTo) != `{"role":"director"}` {
		t.Fatalf("EscalateHumanTask 错误: %+v", e)
	}
	tm, _ := findCmd[*ScheduleTimer](esc.Commands)
	if !tm.FireAt.Equal(t0.Add(2 * time.Hour)) {
		t.Fatalf("升级后再等一个 SLADue，应 t0+2h，实际 %v", tm.FireAt)
	}

	final, err := it.Next(esc.State, Event{
		Seq: 3, Kind: EvTimerFired, OccurredAt: t0.Add(2 * time.Hour),
		NodeID: "approve", TimerID: esc.State.PendingTimer,
	}, f)
	if err != nil {
		t.Fatal(err)
	}
	if final.State.Status != StatusFailed || final.State.Failure == nil || final.State.Failure.Code != "human_task.timeout" {
		t.Fatalf("on_timeout.action=fail 应运行失败: %+v", final.State)
	}
	cl, ok := findCmd[*CloseHumanTask](final.Commands)
	if !ok || cl.Status != "timed_out" {
		t.Fatalf("超时应 close 为 timed_out: %+v", cl)
	}
}

func TestHumanTaskEscalateActionWaitsOneAdditionalWindow(t *testing.T) {
	f := approvalFlow(t, true, TimeoutEscalate)
	it := New(stubEval{})
	startedTransition, err := it.Next(approvalState(), started(1, t0, `{}`), f)
	if err != nil {
		t.Fatal(err)
	}
	first := startedTransition.State
	escalation, err := it.Next(first, Event{
		Seq: 2, Kind: EvTimerFired, OccurredAt: t0.Add(time.Hour),
		NodeID: "approve", Attempt: 1, TimerID: first.PendingTimer,
	}, f)
	if err != nil {
		t.Fatal(err)
	}
	second, err := it.Next(escalation.State, Event{
		Seq: 3, Kind: EvTimerFired, OccurredAt: t0.Add(2 * time.Hour),
		NodeID: "approve", Attempt: 1, TimerID: escalation.State.PendingTimer,
	}, f)
	if err != nil {
		t.Fatal(err)
	}
	if second.State.Status != StatusWaiting || second.State.PendingHumanTaskID == "" || second.State.PendingTimerKind != timerSLADue {
		t.Fatalf("escalate 后应保留人工等待并设置一次额外窗口: %+v", second.State)
	}
	if second.State.PendingTimer == escalation.State.PendingTimer {
		t.Fatal("续期 timer 必须使用新 ID，已触发的 timer 行会保留")
	}
	if tm, ok := findCmd[*ScheduleTimer](second.Commands); !ok || !tm.FireAt.Equal(t0.Add(3*time.Hour)) {
		t.Fatalf("应再等待一个完整 SLA 窗口: %+v, found=%v", tm, ok)
	}
	if _, ok := findCmd[*EscalateHumanTask](second.Commands); !ok {
		t.Fatal("escalate 动作必须转交任务")
	}
	third, err := it.Next(second.State, Event{
		Seq: 4, Kind: EvTimerFired, OccurredAt: t0.Add(3 * time.Hour),
		NodeID: "approve", Attempt: 1, TimerID: second.State.PendingTimer,
	}, f)
	if err != nil {
		t.Fatal(err)
	}
	if third.State.Status != StatusWaiting || third.State.PendingHumanTaskID == "" || third.State.PendingTimer != "" {
		t.Fatalf("额外窗口到期后应保留人工等待并停止定时器: %+v", third.State)
	}
	if _, ok := findCmd[*ScheduleTimer](third.Commands); ok {
		t.Fatal("额外窗口到期后不能无限续期")
	}
	if _, ok := findCmd[*EscalateHumanTask](third.Commands); ok {
		t.Fatal("额外窗口到期后不能重复升级")
	}
}

func TestHumanTaskTimeoutReject(t *testing.T) {
	f := approvalFlow(t, false, TimeoutReject)
	it := New(approvalOutputEvaluator{})
	waiting, _ := it.Next(approvalState(), started(1, t0, `{}`), f)
	tr, err := it.Next(waiting.State, Event{
		Seq: 2, Kind: EvTimerFired, OccurredAt: t0.Add(time.Hour),
		NodeID: "approve", TimerID: waiting.State.PendingTimer,
	}, f)
	if err != nil {
		t.Fatal(err)
	}
	if tr.State.Status != StatusFailed || tr.State.NodeID != "rejected" {
		t.Fatalf("action=reject 超时应走拒绝分支: %+v", tr.State)
	}
	var out map[string]any
	_ = json.Unmarshal(tr.State.Outputs["approve"], &out)
	if out["approved"] != false || out["by"] != "timeout" {
		t.Fatalf("超时拒绝的输出错误: %s", tr.State.Outputs["approve"])
	}
}

func TestHumanTaskTimeoutManualKeepsTaskWaiting(t *testing.T) {
	f := approvalFlow(t, false, TimeoutManual)
	it := New(approvalOutputEvaluator{})
	waiting, err := it.Next(approvalState(), started(1, t0, `{}`), f)
	if err != nil {
		t.Fatal(err)
	}
	taskID, timerID := waiting.State.PendingHumanTaskID, waiting.State.PendingTimer

	manual, err := it.Next(waiting.State, Event{
		Seq: 2, Kind: EvTimerFired, OccurredAt: t0.Add(time.Hour),
		NodeID: "approve", TimerID: timerID,
	}, f)
	if err != nil {
		t.Fatal(err)
	}
	if manual.State.Status != StatusWaiting || manual.State.PendingHumanTaskID != taskID {
		t.Fatalf("manual 到期后应保留等待中的人工任务: %+v", manual.State)
	}
	if manual.State.PendingTimer != "" || manual.State.PendingTimerKind != "" || manual.State.PendingAttempt != 0 {
		t.Fatalf("manual 到期后不应保留已触发的 timer: %+v", manual.State)
	}
	if _, ok := findCmd[*CancelTimer](manual.Commands); !ok {
		t.Fatal("manual 到期后必须清理 SLA timer")
	}
	if _, ok := findCmd[*CloseHumanTask](manual.Commands); ok {
		t.Fatal("manual 到期不能关闭人工任务")
	}
	if _, ok := findCmd[*FinishNodeExecution](manual.Commands); ok {
		t.Fatal("manual 到期不能结束 human_task 节点")
	}

	completed, err := it.Next(manual.State, Event{
		Seq: 3, Kind: EvTaskCompleted, OccurredAt: t0.Add(2 * time.Hour),
		NodeID: "approve", HumanTaskID: taskID, TaskStatus: "completed",
		TaskResult: json.RawMessage(`{}`), DecidedBy: "u-1",
	}, f)
	if err != nil {
		t.Fatalf("manual 到期后仍应接受人工决定: %v", err)
	}
	if completed.State.Status != StatusSucceeded || completed.State.NodeID != "done" {
		t.Fatalf("人工决定后应正常推进: %+v", completed.State)
	}
}

func TestHumanTaskRejectsWrongTaskID(t *testing.T) {
	f := approvalFlow(t, false, TimeoutFail)
	it := New(stubEval{})
	waiting, _ := it.Next(approvalState(), started(1, t0, `{}`), f)
	_, err := it.Next(waiting.State, Event{
		Seq: 2, Kind: EvTaskCompleted, OccurredAt: t0, NodeID: "approve",
		HumanTaskID: "ht:run-1:approve:99", TaskStatus: "completed",
	}, f)
	if !errors.Is(err, ErrUnexpectedEvent) {
		t.Fatalf("错误任务 id 应拒绝，实际 %v", err)
	}
	_, err = it.Next(waiting.State, Event{
		Seq: 2, Kind: EvTaskCompleted, OccurredAt: t0, NodeID: "approve",
		HumanTaskID: "ht:run-1:approve:1", TaskStatus: "whatever",
	}, f)
	if !errors.Is(err, ErrUnexpectedEvent) {
		t.Fatalf("非法 task_status 应拒绝，实际 %v", err)
	}
}

func TestCancelWhileHumanTaskClosesIt(t *testing.T) {
	f := approvalFlow(t, false, TimeoutFail)
	it := New(stubEval{})
	waiting, _ := it.Next(approvalState(), started(1, t0, `{}`), f)
	tr, err := it.Next(waiting.State, Event{Seq: 2, Kind: EvRunCancelled, OccurredAt: t0, Reason: "x"}, f)
	if err != nil {
		t.Fatal(err)
	}
	cl, ok := findCmd[*CloseHumanTask](tr.Commands)
	if !ok || cl.Status != "timed_out" {
		t.Fatalf("取消时应关闭人工任务: %+v", cl)
	}
	if tr.State.Status != StatusCancelled || tr.State.PendingHumanTaskID != "" {
		t.Fatalf("取消后状态错误: %+v", tr.State)
	}
}

// ---------- wait ----------

func waitFlow(t *testing.T, n Node) *Flow {
	t.Helper()
	n.ID = "w"
	n.Type = NodeWait
	if n.Next == "" {
		n.Next = "done"
	}
	f, err := NewFlow("w", 1, "w", []Node{n, {ID: "done", Type: NodeEnd}, {ID: "late", Type: NodeFail, Reason: "late"}})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func waitState() State {
	return State{RunID: "run-1", TenantID: "t-1", WorkspaceID: "ws-1", FlowName: "w", FlowVersion: 1, Status: StatusPending}
}

func TestWaitForDelaysThenContinues(t *testing.T) {
	f := waitFlow(t, Node{WaitFor: 5 * time.Minute})
	it := New(stubEval{})
	tr, _ := it.Next(waitState(), started(1, t0, `{}`), f)
	if tr.State.Status != StatusWaiting || tr.State.PendingTimerKind != "wait" || tr.State.PendingSignal != "" {
		t.Fatalf("纯延时应只等定时器: %+v", tr.State)
	}
	tm, _ := findCmd[*ScheduleTimer](tr.Commands)
	if tm.TimerID != "run-1:w:wait:1" || !tm.FireAt.Equal(t0.Add(5*time.Minute)) {
		t.Fatalf("wait 定时器错误: %+v", tm)
	}
	done, err := it.Next(tr.State, Event{Seq: 2, Kind: EvTimerFired, OccurredAt: tm.FireAt, NodeID: "w", TimerID: tm.TimerID}, f)
	if err != nil {
		t.Fatal(err)
	}
	if done.State.Status != StatusSucceeded {
		t.Fatalf("延时到期应走 next 并结束: %+v", done.State)
	}
}

func TestWaitSignalConsumesAndContinues(t *testing.T) {
	f := waitFlow(t, Node{Signal: "payment.confirmed", WaitFor: time.Hour})
	it := New(stubEval{})
	tr, _ := it.Next(waitState(), started(1, t0, `{}`), f)
	if tr.State.PendingSignal != "payment.confirmed" || tr.State.PendingTimerKind != "wait" {
		t.Fatalf("应同时等信号与超时: %+v", tr.State)
	}
	got, err := it.Next(tr.State, Event{
		Seq: 2, Kind: EvSignalReceived, OccurredAt: t0.Add(time.Minute),
		SignalName: "payment.confirmed", SignalID: "sig-1", DedupKey: "order-9",
		SignalPayload: json.RawMessage(`{"amount":100}`),
	}, f)
	if err != nil {
		t.Fatal(err)
	}
	if got.State.Status != StatusSucceeded {
		t.Fatalf("收到信号后应继续并结束: %+v", got.State)
	}
	if _, ok := findCmd[*CancelTimer](got.Commands); !ok {
		t.Fatal("收到信号应取消超时定时器")
	}
	cs, ok := findCmd[*ConsumeSignal](got.Commands)
	if !ok || cs.SignalID != "sig-1" {
		t.Fatalf("应消费信号: %+v", cs)
	}
	if string(got.State.Outputs["w"]) != `{"amount":100}` {
		t.Fatalf("信号 payload 应进 Outputs: %s", got.State.Outputs["w"])
	}
}

func TestWaitSignalTimeoutGoto(t *testing.T) {
	f := waitFlow(t, Node{Signal: "s", WaitFor: time.Hour, OnTimeoutGoto: "late"})
	it := New(stubEval{})
	tr, _ := it.Next(waitState(), started(1, t0, `{}`), f)
	got, err := it.Next(tr.State, Event{Seq: 2, Kind: EvTimerFired, OccurredAt: t0.Add(time.Hour), NodeID: "w", TimerID: tr.State.PendingTimer}, f)
	if err != nil {
		t.Fatal(err)
	}
	if got.State.NodeID != "late" || got.State.Status != StatusFailed {
		t.Fatalf("超时应走 on_timeout.goto=late: %+v", got.State)
	}
}

func TestWaitSignalTimeoutWithoutGotoFails(t *testing.T) {
	f := waitFlow(t, Node{Signal: "s", WaitFor: time.Hour})
	it := New(stubEval{})
	tr, _ := it.Next(waitState(), started(1, t0, `{}`), f)
	got, err := it.Next(tr.State, Event{Seq: 2, Kind: EvTimerFired, OccurredAt: t0.Add(time.Hour), NodeID: "w", TimerID: tr.State.PendingTimer}, f)
	if err != nil {
		t.Fatal(err)
	}
	if got.State.Status != StatusFailed || got.State.Failure == nil || got.State.Failure.Code != "wait.timeout" {
		t.Fatalf("无 goto 超时应运行失败: %+v", got.State)
	}
}

func TestWaitRejectsWrongSignal(t *testing.T) {
	f := waitFlow(t, Node{Signal: "s"})
	it := New(stubEval{})
	tr, _ := it.Next(waitState(), started(1, t0, `{}`), f)
	if tr.State.PendingTimer != "" {
		t.Fatal("无 for 的 wait 不应有定时器")
	}
	_, err := it.Next(tr.State, Event{Seq: 2, Kind: EvSignalReceived, OccurredAt: t0, SignalName: "other"}, f)
	if !errors.Is(err, ErrUnexpectedEvent) {
		t.Fatalf("错误信号名应拒绝，实际 %v", err)
	}
}

func TestNewFlowValidatesHumanTaskAndWait(t *testing.T) {
	_, err := NewFlow("x", 1, "h", []Node{{ID: "h", Type: NodeHumanTask}})
	if !errors.Is(err, ErrBadNode) {
		t.Fatalf("human_task 缺 SLADue 应报 ErrBadNode，实际 %v", err)
	}
	_, err = NewFlow("x", 1, "w", []Node{{ID: "w", Type: NodeWait}})
	if !errors.Is(err, ErrBadNode) {
		t.Fatalf("wait 无 for/signal 应报 ErrBadNode，实际 %v", err)
	}
}

func TestHumanTaskReplayDeterministic(t *testing.T) {
	f := approvalFlow(t, true, TimeoutReject)
	it := New(approvalOutputEvaluator{})
	evs := []Event{
		started(1, t0, `{}`),
		{Seq: 2, Kind: EvTimerFired, OccurredAt: t0.Add(time.Hour), NodeID: "approve", TimerID: "run-1:approve:sla_escalate:1"},
		{Seq: 3, Kind: EvTimerFired, OccurredAt: t0.Add(2 * time.Hour), NodeID: "approve", TimerID: "run-1:approve:sla_due:1"},
	}
	s1, c1, err := it.Fold(approvalState(), evs, f)
	if err != nil {
		t.Fatal(err)
	}
	s2, c2, _ := it.Fold(approvalState(), evs, f)
	j1, _ := json.Marshal(s1)
	j2, _ := json.Marshal(s2)
	m1, _ := MarshalCommands(c1)
	m2, _ := MarshalCommands(c2)
	if string(j1) != string(j2) || string(m1) != string(m2) {
		t.Fatal("human_task 重放不一致")
	}
	if s1.Status != StatusFailed {
		t.Fatalf("升级后超时 reject 应拒绝结束: %+v", s1)
	}
}
