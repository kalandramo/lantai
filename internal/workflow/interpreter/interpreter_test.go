package interpreter

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

// t0 是所有测试的基准时刻。测试里不读系统时钟：
// 解释器的"当前时间"只能来自事件，测试必须遵守同一约束。
var t0 = time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)

type stubEval struct {
	truthy map[string]bool
	fail   map[string]error
}

func (s stubEval) EvalBool(expr string, _ Scope) (bool, error) {
	if err, ok := s.fail[expr]; ok {
		return false, err
	}
	return s.truthy[expr], nil
}

func demoFlow(t *testing.T) *Flow {
	t.Helper()
	f, err := NewFlow("demo", 1, "fetch", []Node{
		{
			ID: "fetch", Type: NodeCapability, Capability: "http.get@1",
			Next: "route", Timeout: 30 * time.Second,
			Retry: Retry{Max: 3, Backoff: BackoffExponential, Initial: time.Second},
		},
		{
			ID: "route", Type: NodeSwitch,
			Cases:   []Case{{When: "inputs.vip", Goto: "notify"}},
			Default: "done",
		},
		{
			ID: "notify", Type: NodeCapability, Capability: "feishu.send@1",
			SideEffect: true, Next: "done",
			Retry: Retry{Max: 2, Backoff: BackoffFixed, Initial: 2 * time.Second},
		},
		{ID: "done", Type: NodeEnd},
	})
	if err != nil {
		t.Fatalf("构造流程失败: %v", err)
	}
	return f
}

func newState() State {
	return State{
		RunID: "run-1", TenantID: "t-1", WorkspaceID: "ws-1",
		FlowName: "demo", FlowVersion: 1, Status: StatusPending,
	}
}

func started(seq int64, at time.Time, inputs string) Event {
	return Event{Seq: seq, Kind: EvRunStarted, OccurredAt: at, Inputs: json.RawMessage(inputs)}
}

func succeeded(seq int64, at time.Time, node string, attempt int, out string) Event {
	return Event{Seq: seq, Kind: EvNodeSucceeded, OccurredAt: at, NodeID: node, Attempt: attempt, Output: json.RawMessage(out)}
}

func failed(seq int64, at time.Time, node string, attempt int, class ErrorClass) Event {
	return Event{
		Seq: seq, Kind: EvNodeFailed, OccurredAt: at, NodeID: node, Attempt: attempt,
		Error: &NodeError{Class: class, Code: "e.test", Message: "测试失败"},
	}
}

func findCmd[T Command](cmds []Command) (T, bool) {
	var zero T
	for _, c := range cmds {
		if v, ok := c.(T); ok {
			return v, true
		}
	}
	return zero, false
}

func TestRunStartedEntersStartNode(t *testing.T) {
	it := New(stubEval{})
	tr, err := it.Next(newState(), started(1, t0, `{"vip":true}`), demoFlow(t))
	if err != nil {
		t.Fatalf("意外错误: %v", err)
	}
	if tr.State.Status != StatusRunning || tr.State.NodeID != "fetch" || tr.State.Attempt != 1 {
		t.Fatalf("状态不对: %+v", tr.State)
	}
	inv, ok := findCmd[*InvokeCapability](tr.Commands)
	if !ok {
		t.Fatal("缺少 InvokeCapability 命令")
	}
	if inv.Capability != "http.get@1" {
		t.Errorf("能力名不对: %s", inv.Capability)
	}
	if want := t0.Add(30 * time.Second); !inv.Deadline.Equal(want) {
		t.Errorf("deadline 应由事件时间推导: got %v want %v", inv.Deadline, want)
	}
	if tr.Commands[0].Kind() != "append_run_event" {
		t.Errorf("首条命令必须是 append_run_event，实际 %s", tr.Commands[0].Kind())
	}
}

func TestInputStateNotMutated(t *testing.T) {
	it := New(stubEval{})
	s := newState()
	if _, err := it.Next(s, started(1, t0, `{}`), demoFlow(t)); err != nil {
		t.Fatal(err)
	}
	if s.Status != StatusPending || s.Seq != 0 || s.NodeID != "" {
		t.Fatalf("Next 修改了入参 State: %+v", s)
	}
}

func TestSwitchTakesFirstMatchingCase(t *testing.T) {
	f := demoFlow(t)
	it := New(stubEval{truthy: map[string]bool{"inputs.vip": true}})
	s, _, err := it.Fold(newState(), []Event{
		started(1, t0, `{"vip":true}`),
		succeeded(2, t0.Add(time.Second), "fetch", 1, `{"ok":true}`),
	}, f)
	if err != nil {
		t.Fatalf("意外错误: %v", err)
	}
	if s.NodeID != "notify" {
		t.Fatalf("命中分支应进入 notify，实际 %s", s.NodeID)
	}
}

func TestSwitchFallsBackToDefault(t *testing.T) {
	f := demoFlow(t)
	it := New(stubEval{truthy: map[string]bool{"inputs.vip": false}})
	s, _, err := it.Fold(newState(), []Event{
		started(1, t0, `{"vip":false}`),
		succeeded(2, t0.Add(time.Second), "fetch", 1, `{"ok":true}`),
	}, f)
	if err != nil {
		t.Fatalf("意外错误: %v", err)
	}
	if s.Status != StatusSucceeded || s.NodeID != "done" {
		t.Fatalf("未命中应走 default 到 done 并成功，实际 %+v", s)
	}
}

func TestRetryableFailureSchedulesExponentialTimer(t *testing.T) {
	f := demoFlow(t)
	it := New(stubEval{})
	s, _, err := it.Fold(newState(), []Event{
		started(1, t0, `{}`),
	}, f)
	if err != nil {
		t.Fatalf("启动失败: %v", err)
	}

	tr, err := it.Next(s, failed(2, t0.Add(time.Second), "fetch", 1, ClassRetryable), f)
	if err != nil {
		t.Fatalf("失败事件处理错误: %v", err)
	}
	if tr.State.Status != StatusWaiting {
		t.Fatalf("可重试失败后应 waiting，实际 %s", tr.State.Status)
	}

	timer, ok := findCmd[*ScheduleTimer](tr.Commands)
	if !ok {
		t.Fatal("缺少 ScheduleTimer 命令")
	}
	if timer.Attempt != 2 {
		t.Errorf("目标 attempt 应为 2，实际 %d", timer.Attempt)
	}
	if want := t0.Add(2 * time.Second); !timer.FireAt.Equal(want) {
		t.Errorf("第一次失败应等待 initial=1s：got %v want %v", timer.FireAt, want)
	}
	if timer.TimerID != "run-1:fetch:retry:2" {
		t.Errorf("timer id 不确定: %s", timer.TimerID)
	}

	retry, err := it.Next(tr.State, Event{
		Seq:        3,
		Kind:       EvTimerFired,
		OccurredAt: timer.FireAt,
		NodeID:     "fetch",
		Attempt:    2,
		TimerID:    timer.TimerID,
	}, f)
	if err != nil {
		t.Fatalf("重试定时器处理错误: %v", err)
	}

	inv, ok := findCmd[*InvokeCapability](retry.Commands)
	if !ok {
		t.Fatal("定时器触发后缺少 InvokeCapability")
	}
	if inv.Attempt != 2 {
		t.Errorf("重试调用 attempt 应为 2，实际 %d", inv.Attempt)
	}
	if inv.IdempotencyKey != "run-1/fetch" {
		t.Errorf("幂等键错误: %s", inv.IdempotencyKey)
	}
}

func TestIdempotencyKeyStableAcrossAttempts(t *testing.T) {
	f := demoFlow(t)
	it := New(stubEval{})

	first, err := it.Next(newState(), started(1, t0, `{}`), f)
	if err != nil {
		t.Fatal(err)
	}
	inv1, ok := findCmd[*InvokeCapability](first.Commands)
	if !ok {
		t.Fatal("首次调用缺少 InvokeCapability")
	}

	waiting, err := it.Next(first.State, failed(
		2,
		t0.Add(time.Second),
		"fetch",
		1,
		ClassRetryable,
	), f)
	if err != nil {
		t.Fatal(err)
	}
	timer, ok := findCmd[*ScheduleTimer](waiting.Commands)
	if !ok {
		t.Fatal("缺少重试定时器")
	}

	second, err := it.Next(waiting.State, Event{
		Seq:        3,
		Kind:       EvTimerFired,
		OccurredAt: timer.FireAt,
		NodeID:     "fetch",
		Attempt:    2,
		TimerID:    timer.TimerID,
	}, f)
	if err != nil {
		t.Fatal(err)
	}
	inv2, ok := findCmd[*InvokeCapability](second.Commands)
	if !ok {
		t.Fatal("重试调用缺少 InvokeCapability")
	}

	if inv1.IdempotencyKey != inv2.IdempotencyKey {
		t.Fatalf(
			"重试改变了幂等键: first=%q second=%q",
			inv1.IdempotencyKey,
			inv2.IdempotencyKey,
		)
	}
}

func TestOutcomeUnknownSideEffectIsNotRetried(t *testing.T) {
	f, err := NewFlow("demo", 1, "notify", []Node{
		{
			ID:         "notify",
			Type:       NodeCapability,
			Capability: "feishu.send@1",
			SideEffect: true,
			Next:       "done",
			Retry: Retry{
				Max:     3,
				Backoff: BackoffFixed,
				Initial: time.Second,
			},
		},
		{ID: "done", Type: NodeEnd},
	})
	if err != nil {
		t.Fatal(err)
	}

	it := New(stubEval{})
	running, err := it.Next(newState(), started(1, t0, `{}`), f)
	if err != nil {
		t.Fatal(err)
	}

	tr, err := it.Next(
		running.State,
		failed(2, t0.Add(time.Second), "notify", 1, ClassOutcomeUnknown),
		f,
	)
	if err != nil {
		t.Fatal(err)
	}
	if tr.State.Status != StatusFailed {
		t.Fatalf("有副作用的 outcome_unknown 必须失败，实际 %s", tr.State.Status)
	}
	if _, ok := findCmd[*ScheduleTimer](tr.Commands); ok {
		t.Fatal("有副作用的 outcome_unknown 不得自动重试")
	}
}

func TestFatalFailureTakesOnFailureGoto(t *testing.T) {
	f, err := NewFlow("demo", 1, "work", []Node{
		{
			ID:            "work",
			Type:          NodeCapability,
			Capability:    "example.work@1",
			OnFailureGoto: "fallback",
			Retry:         Retry{Max: 1},
		},
		{ID: "fallback", Type: NodeEnd},
	})
	if err != nil {
		t.Fatal(err)
	}

	it := New(stubEval{})
	running, err := it.Next(newState(), started(1, t0, `{}`), f)
	if err != nil {
		t.Fatal(err)
	}
	tr, err := it.Next(
		running.State,
		failed(2, t0.Add(time.Second), "work", 1, ClassFatal),
		f,
	)
	if err != nil {
		t.Fatal(err)
	}

	if tr.State.Status != StatusSucceeded || tr.State.NodeID != "fallback" {
		t.Fatalf("应转入 fallback 并成功，实际 %+v", tr.State)
	}
	if tr.State.Failure != nil {
		t.Fatalf("已由 on_failure 处理的错误不应保留为运行失败: %+v", tr.State.Failure)
	}
}

func TestSwitchEvaluationFailureFailsRun(t *testing.T) {
	f := demoFlow(t)
	it := New(stubEval{
		fail: map[string]error{
			"inputs.vip": errors.New("bad expression"),
		},
	})

	tr1, err := it.Next(newState(), started(1, t0, `{}`), f)
	if err != nil {
		t.Fatal(err)
	}
	tr2, err := it.Next(
		tr1.State,
		succeeded(2, t0.Add(time.Second), "fetch", 1, `{}`),
		f,
	)
	if err != nil {
		t.Fatal(err)
	}

	if tr2.State.Status != StatusFailed {
		t.Fatalf("表达式求值失败应使运行失败，实际 %s", tr2.State.Status)
	}
	if tr2.State.Failure == nil || tr2.State.Failure.Code != "expr.eval" {
		t.Fatalf("缺少 expr.eval 失败信息: %+v", tr2.State.Failure)
	}
}

func TestCancelWaitingRunCancelsTimer(t *testing.T) {
	f := demoFlow(t)
	it := New(stubEval{})

	running, err := it.Next(newState(), started(1, t0, `{}`), f)
	if err != nil {
		t.Fatal(err)
	}
	waiting, err := it.Next(
		running.State,
		failed(2, t0.Add(time.Second), "fetch", 1, ClassRetryable),
		f,
	)
	if err != nil {
		t.Fatal(err)
	}
	timerID := waiting.State.PendingTimer

	cancelled, err := it.Next(waiting.State, Event{
		Seq:        3,
		Kind:       EvRunCancelled,
		OccurredAt: t0.Add(2 * time.Second),
		Reason:     "user_request",
	}, f)
	if err != nil {
		t.Fatal(err)
	}

	if cancelled.State.Status != StatusCancelled {
		t.Fatalf("取消后状态错误: %s", cancelled.State.Status)
	}
	cmd, ok := findCmd[*CancelTimer](cancelled.Commands)
	if !ok || cmd.TimerID != timerID {
		t.Fatalf("未取消当前定时器: %+v", cancelled.Commands)
	}
}

func TestRejectsStaleAndGapEvents(t *testing.T) {
	f := demoFlow(t)
	it := New(stubEval{})

	tr, err := it.Next(newState(), started(1, t0, `{}`), f)
	if err != nil {
		t.Fatal(err)
	}

	_, err = it.Next(
		tr.State,
		succeeded(1, t0.Add(time.Second), "fetch", 1, `{}`),
		f,
	)
	if !errors.Is(err, ErrStaleEvent) {
		t.Fatalf("重复 seq 应返回 ErrStaleEvent，实际 %v", err)
	}

	_, err = it.Next(
		tr.State,
		succeeded(3, t0.Add(time.Second), "fetch", 1, `{}`),
		f,
	)
	if !errors.Is(err, ErrEventGap) {
		t.Fatalf("跳号 seq 应返回 ErrEventGap，实际 %v", err)
	}
}

func TestRejectsWrongNodeOrAttempt(t *testing.T) {
	f := demoFlow(t)
	it := New(stubEval{})

	tr, err := it.Next(newState(), started(1, t0, `{}`), f)
	if err != nil {
		t.Fatal(err)
	}

	_, err = it.Next(
		tr.State,
		succeeded(2, t0.Add(time.Second), "other", 1, `{}`),
		f,
	)
	if !errors.Is(err, ErrUnexpectedEvent) {
		t.Fatalf("错误 node_id 应拒绝，实际 %v", err)
	}

	_, err = it.Next(
		tr.State,
		succeeded(2, t0.Add(time.Second), "fetch", 2, `{}`),
		f,
	)
	if !errors.Is(err, ErrUnexpectedEvent) {
		t.Fatalf("错误 attempt 应拒绝，实际 %v", err)
	}
}

func TestTerminalRunRejectsFurtherEvents(t *testing.T) {
	f, err := NewFlow("demo", 1, "done", []Node{
		{ID: "done", Type: NodeEnd},
	})
	if err != nil {
		t.Fatal(err)
	}
	it := New(stubEval{})

	done, err := it.Next(newState(), started(1, t0, `{}`), f)
	if err != nil {
		t.Fatal(err)
	}
	if done.State.Status != StatusSucceeded {
		t.Fatalf("应成功结束，实际 %s", done.State.Status)
	}

	_, err = it.Next(done.State, Event{
		Seq:        2,
		Kind:       EvRunCancelled,
		OccurredAt: t0.Add(time.Second),
	}, f)
	if !errors.Is(err, ErrUnexpectedEvent) {
		t.Fatalf("终态应拒绝后续事件，实际 %v", err)
	}
}

func TestReplayIsByteDeterministic(t *testing.T) {
	f := demoFlow(t)
	it := New(stubEval{truthy: map[string]bool{"inputs.vip": false}})
	events := []Event{
		started(1, t0, `{"vip":false}`),
		succeeded(2, t0.Add(time.Second), "fetch", 1, `{"ok":true}`),
	}

	state1, commands1, err := it.Fold(newState(), events, f)
	if err != nil {
		t.Fatal(err)
	}
	state2, commands2, err := it.Fold(newState(), events, f)
	if err != nil {
		t.Fatal(err)
	}

	stateJSON1, err := json.Marshal(state1)
	if err != nil {
		t.Fatal(err)
	}
	stateJSON2, err := json.Marshal(state2)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(stateJSON1, stateJSON2) {
		t.Fatalf("重放状态不一致:\n%s\n%s", stateJSON1, stateJSON2)
	}

	commandJSON1, err := MarshalCommands(commands1)
	if err != nil {
		t.Fatal(err)
	}
	commandJSON2, err := MarshalCommands(commands2)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(commandJSON1, commandJSON2) {
		t.Fatalf("重放命令不一致:\n%s\n%s", commandJSON1, commandJSON2)
	}
}

func FuzzReplayIsByteDeterministic(f *testing.F) {
	f.Add(false, int64(0))
	f.Add(true, int64(3600))
	f.Fuzz(func(t *testing.T, vip bool, offsetSeconds int64) {
		const yearSeconds = int64(365 * 24 * 60 * 60)
		seconds := offsetSeconds % yearSeconds
		base := t0.Add(time.Duration(seconds) * time.Second)
		flow := demoFlow(t)
		interpreter := New(stubEval{truthy: map[string]bool{"inputs.vip": vip}})
		inputs := "{\"vip\":false}"
		if vip {
			inputs = "{\"vip\":true}"
		}
		events := []Event{
			started(1, base, inputs),
			succeeded(2, base.Add(time.Second), "fetch", 1, "{\"ok\":true}"),
		}
		if vip {
			events = append(events, succeeded(3, base.Add(2*time.Second), "notify", 1, "{\"sent\":true}"))
		}

		initial := newState()
		initialJSON, err := json.Marshal(initial)
		if err != nil {
			t.Fatal(err)
		}
		state1, commands1, err := interpreter.Fold(initial, events, flow)
		if err != nil {
			t.Fatal(err)
		}
		state2, commands2, err := interpreter.Fold(initial, events, flow)
		if err != nil {
			t.Fatal(err)
		}

		stateJSON1, err := json.Marshal(state1)
		if err != nil {
			t.Fatal(err)
		}
		stateJSON2, err := json.Marshal(state2)
		if err != nil {
			t.Fatal(err)
		}
		commandJSON1, err := MarshalCommands(commands1)
		if err != nil {
			t.Fatal(err)
		}
		commandJSON2, err := MarshalCommands(commands2)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(stateJSON1, stateJSON2) || !bytes.Equal(commandJSON1, commandJSON2) {
			t.Fatal("同一事件序列重放产生了不同状态或命令")
		}
		afterJSON, err := json.Marshal(initial)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(initialJSON, afterJSON) {
			t.Fatal("Fold 修改了输入状态")
		}
		if state1.Status != StatusSucceeded {
			t.Fatalf("合法完成序列应终结 Run，got %s", state1.Status)
		}
	})
}

func TestNewFlowRejectsInvalidIR(t *testing.T) {
	_, err := NewFlow("demo", 1, "start", nil)
	if !errors.Is(err, ErrEmptyFlow) {
		t.Fatalf("空流程应返回 ErrEmptyFlow，实际 %v", err)
	}

	_, err = NewFlow("demo", 1, "start", []Node{
		{ID: "start", Type: NodeEnd},
		{ID: "start", Type: NodeFail},
	})
	if !errors.Is(err, ErrDuplicateNode) {
		t.Fatalf("重复节点应返回 ErrDuplicateNode，实际 %v", err)
	}

	_, err = NewFlow("demo", 1, "missing", []Node{
		{ID: "done", Type: NodeEnd},
	})
	if !errors.Is(err, ErrBadStart) {
		t.Fatalf("无效入口应返回 ErrBadStart，实际 %v", err)
	}
}

func TestRetryTimerRejectsWrongAttempt(t *testing.T) {
	f := demoFlow(t)
	it := New(stubEval{})

	running, err := it.Next(newState(), started(1, t0, `{}`), f)
	if err != nil {
		t.Fatal(err)
	}
	waiting, err := it.Next(
		running.State,
		failed(2, t0.Add(time.Second), "fetch", 1, ClassRetryable),
		f,
	)
	if err != nil {
		t.Fatal(err)
	}

	_, err = it.Next(waiting.State, Event{
		Seq:        3,
		Kind:       EvTimerFired,
		OccurredAt: t0.Add(2 * time.Second),
		NodeID:     "fetch",
		Attempt:    99,
		TimerID:    waiting.State.PendingTimer,
	}, f)
	if !errors.Is(err, ErrUnexpectedEvent) {
		t.Fatalf("错误 attempt 应被拒绝，实际 %v", err)
	}
}
