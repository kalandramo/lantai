package interpreter

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// maxInstantChain 限制瞬时节点（switch）的连续跳转深度。
// 正常流程不会触及；触及说明发布期静态检查漏掉了环。
const maxInstantChain = 32

// maxBackoff 是指数退避的上限。
const maxBackoff = time.Hour

// Scope 是表达式求值的可见变量集合，对应 C5 §3。
type Scope struct {
	Inputs json.RawMessage            `json:"inputs,omitempty"`
	Nodes  map[string]json.RawMessage `json:"nodes,omitempty"`
	Run    RunMeta                    `json:"run"`
}

// RunMeta 是表达式里 run.* 可见的运行元信息。
type RunMeta struct {
	ID          string `json:"id"`
	FlowName    string `json:"flow_name"`
	FlowVersion int64  `json:"flow_version"`
	TenantID    string `json:"tenant_id"`
	WorkspaceID string `json:"workspace_id"`
	Attempt     int    `json:"attempt"`
}

// Evaluator 求值布尔表达式。
//
// 实现必须是确定性的纯函数：同样的 expr 与 scope 永远返回同样的结果，
// 不读时钟、不访问网络、不依赖 map 迭代顺序。违反这一点会直接破坏重放。
// 批次 3 由 pkg/cel 的 cel-go 实现提供；在此之前测试使用桩实现。
type Evaluator interface {
	EvalBool(expr string, sc Scope) (bool, error)
}

// Interpreter 是无状态的。并发调用安全的前提是 Evaluator 实现本身安全。
type Interpreter struct {
	eval Evaluator
}

// New 构造解释器。eval 为 nil 时，遇到带 cases 的 switch 节点返回 ErrNoEvaluator。
func New(eval Evaluator) *Interpreter { return &Interpreter{eval: eval} }

var (
	ErrStaleEvent      = errors.New("interpreter: 事件序号落后于状态，应幂等丢弃")
	ErrEventGap        = errors.New("interpreter: 事件序号跳跃，需先重放缺失事件")
	ErrUnexpectedEvent = errors.New("interpreter: 当前状态不接受该事件")
	ErrUnknownNode     = errors.New("interpreter: 流程中不存在该节点")
	ErrNoSuccessor     = errors.New("interpreter: 非终止节点缺少后继")
	ErrFlowMismatch    = errors.New("interpreter: 事件所属流程版本与状态不一致")
	ErrChainTooLong    = errors.New("interpreter: 瞬时节点链超过上限")
	ErrNoEvaluator     = errors.New("interpreter: 未注入表达式求值器")
	ErrNilFlow         = errors.New("interpreter: flow 为 nil")
)

// Next 是状态机的唯一入口。它不修改入参 s。
//
// 返回 ErrStaleEvent 时引擎应当幂等丢弃该事件（重复投递）；
// 返回 ErrEventGap 时引擎应当先从 wf.run_events 重放缺失事件；
// 返回其它错误一律视为缺陷，运行实例进入人工干预，不得吞掉。
func (it *Interpreter) Next(s State, ev Event, f *Flow) (Transition, error) {
	if f == nil {
		return Transition{}, ErrNilFlow
	}
	if f.Name != s.FlowName || f.Version != s.FlowVersion {
		return Transition{}, fmt.Errorf("%w: state=%s@%d flow=%s",
			ErrFlowMismatch, s.FlowName, s.FlowVersion, f.Ref())
	}
	switch {
	case ev.Seq <= s.Seq:
		return Transition{}, fmt.Errorf("%w: event_seq=%d state_seq=%d", ErrStaleEvent, ev.Seq, s.Seq)
	case ev.Seq > s.Seq+1:
		return Transition{}, fmt.Errorf("%w: event_seq=%d state_seq=%d", ErrEventGap, ev.Seq, s.Seq)
	}

	ns := s.Clone()
	ns.Seq = ev.Seq

	b := &builder{}
	b.add(&AppendRunEvent{
		Seq:        ev.Seq,
		EventKind:  ev.Kind,
		NodeID:     ev.NodeID,
		Attempt:    ev.Attempt,
		OccurredAt: ev.OccurredAt,
		Payload:    eventPayload(ev),
	})

	var err error
	switch ev.Kind {
	case EvRunStarted:
		err = it.onRunStarted(&ns, ev, f, b)
	case EvNodeSucceeded:
		err = it.onNodeSucceeded(&ns, ev, f, b)
	case EvNodeFailed:
		err = it.onNodeFailed(&ns, ev, f, b)
	case EvTimerFired:
		err = it.onTimerFired(&ns, ev, f, b)
	case EvRunCancelled:
		err = it.onRunCancelled(&ns, ev, b)
	default:
		err = fmt.Errorf("%w: 未知事件类型 %q", ErrUnexpectedEvent, ev.Kind)
	}
	if err != nil {
		return Transition{}, err
	}
	return Transition{State: ns, Commands: b.cmds}, nil
}

// Fold 依次应用一串事件，返回最终状态与全部命令。
// 供崩溃恢复重放与测试使用。
func (it *Interpreter) Fold(s State, evs []Event, f *Flow) (State, []Command, error) {
	all := make([]Command, 0, len(evs)*4)
	cur := s
	for i, ev := range evs {
		tr, err := it.Next(cur, ev, f)
		if err != nil {
			return cur, all, fmt.Errorf("第 %d 条事件(seq=%d): %w", i, ev.Seq, err)
		}
		cur = tr.State
		all = append(all, tr.Commands...)
	}
	return cur, all, nil
}

// ---------- 事件处理 ----------

func (it *Interpreter) onRunStarted(ns *State, ev Event, f *Flow, b *builder) error {
	if ns.Status != StatusPending {
		return fmt.Errorf("%w: run.started 要求 pending，实际 %s", ErrUnexpectedEvent, ns.Status)
	}
	ns.Inputs = cloneRaw(ev.Inputs)
	b.add(&SetRunStatus{Status: StatusRunning, At: ev.OccurredAt})
	return it.enter(ns, f, f.Start, 1, ev, b, 0)
}

func (it *Interpreter) onNodeSucceeded(ns *State, ev Event, f *Flow, b *builder) error {
	n, err := expectRunning(ns, ev, f)
	if err != nil {
		return err
	}
	if ns.Outputs == nil {
		ns.Outputs = make(map[string]json.RawMessage, 4)
	}
	ns.Outputs[n.ID] = cloneRaw(ev.Output)
	b.add(&FinishNodeExecution{
		NodeID: n.ID, Attempt: ev.Attempt, Status: "succeeded",
		FinishedAt: ev.OccurredAt, Output: ev.Output,
	})
	if n.Next == "" {
		// 发布期 E003 应已拦截；运行期再遇到视为缺陷。
		return fmt.Errorf("%w: %s", ErrNoSuccessor, n.ID)
	}
	return it.enter(ns, f, n.Next, 1, ev, b, 0)
}

func (it *Interpreter) onNodeFailed(ns *State, ev Event, f *Flow, b *builder) error {
	n, err := expectRunning(ns, ev, f)
	if err != nil {
		return err
	}
	ne := NodeError{Class: ClassFatal, Code: "unknown", Message: "事件缺少 error 字段"}
	if ev.Error != nil {
		ne = *ev.Error
	}
	ne.NodeID = n.ID
	b.add(&FinishNodeExecution{
		NodeID: n.ID, Attempt: ev.Attempt, Status: "failed",
		FinishedAt: ev.OccurredAt, Error: &ne,
	})

	if canRetry(n, ne) && ev.Attempt < n.Retry.Max {
		next := ev.Attempt + 1
		timerID := retryTimerID(ns.RunID, n.ID, next)
		ns.Status = StatusWaiting
		ns.NodeID = n.ID
		ns.Attempt = ev.Attempt
		ns.PendingTimer = timerID
		ns.PendingAttempt = next
		b.add(&ScheduleTimer{
			TimerID: timerID,
			FireAt:  ev.OccurredAt.Add(backoffFor(n.Retry, ev.Attempt)),
			NodeID:  n.ID,
			Attempt: next,
			Purpose: "retry",
		})
		b.add(&SetRunStatus{Status: StatusWaiting, At: ev.OccurredAt})
		return nil
	}
	return it.failNode(ns, f, n, ne, ev, b, 0)
}

func (it *Interpreter) onTimerFired(ns *State, ev Event, f *Flow, b *builder) error {
	if ns.Status != StatusWaiting {
		return fmt.Errorf("%w: timer.fired 要求 waiting，实际 %s", ErrUnexpectedEvent, ns.Status)
	}
	if ns.PendingTimer == "" || ev.TimerID != ns.PendingTimer {
		return fmt.Errorf("%w: 定时器 %q 不是当前等待的 %q",
			ErrUnexpectedEvent, ev.TimerID, ns.PendingTimer)
	}
	if ev.NodeID != ns.NodeID {
		return fmt.Errorf("%w: 定时器指向 %q，当前节点 %q",
			ErrUnexpectedEvent, ev.NodeID, ns.NodeID)
	}
	if ns.PendingAttempt < 1 || ev.Attempt != ns.PendingAttempt {
		return fmt.Errorf("%w: 定时器 attempt=%d，期望 %d",
			ErrUnexpectedEvent, ev.Attempt, ns.PendingAttempt)
	}

	timerID := ns.PendingTimer
	targetAttempt := ns.PendingAttempt
	ns.PendingTimer = ""
	ns.PendingAttempt = 0

	b.add(&CancelTimer{TimerID: timerID})
	return it.enter(ns, f, ev.NodeID, targetAttempt, ev, b, 0)
}

func (it *Interpreter) onRunCancelled(ns *State, ev Event, b *builder) error {
	if ns.Status.Terminal() {
		return fmt.Errorf("%w: 运行已处于终态 %s", ErrUnexpectedEvent, ns.Status)
	}
	if ns.PendingTimer != "" {
		b.add(&CancelTimer{TimerID: ns.PendingTimer})
		ns.PendingTimer = ""
		ns.PendingAttempt = 0
	}
	ns.Status = StatusCancelled
	b.add(&SetRunStatus{Status: StatusCancelled, Reason: ev.Reason, At: ev.OccurredAt})
	b.add(&PublishOutbox{
		Topic:   "workflow.run.cancelled",
		Key:     ns.RunID,
		Payload: jsonOf(map[string]string{"run_id": ns.RunID, "reason": ev.Reason}),
	})
	return nil
}

// ---------- 节点进入 ----------

func (it *Interpreter) enter(ns *State, f *Flow, nodeID string, attempt int, ev Event, b *builder, depth int) error {
	if depth > maxInstantChain {
		return fmt.Errorf("%w: 深度 %d，起点 %s", ErrChainTooLong, depth, nodeID)
	}
	n, ok := f.Node(nodeID)
	if !ok {
		return fmt.Errorf("%w: %s", ErrUnknownNode, nodeID)
	}
	ns.NodeID = n.ID
	ns.Attempt = attempt
	ns.PendingTimer = ""
	ns.PendingAttempt = 0

	var deadline time.Time
	if n.Timeout > 0 {
		deadline = ev.OccurredAt.Add(n.Timeout)
	}
	b.add(&StartNodeExecution{
		NodeID: n.ID, NodeType: n.Type, Attempt: attempt,
		StartedAt: ev.OccurredAt, Deadline: deadline,
	})

	switch n.Type {
	case NodeCapability:
		ns.Status = StatusRunning
		b.add(&InvokeCapability{
			NodeID:         n.ID,
			Attempt:        attempt,
			Capability:     n.Capability,
			Input:          n.Input,
			IdempotencyKey: idempotencyKey(ns.RunID, n),
			Deadline:       deadline,
			SideEffect:     n.SideEffect,
		})
		return nil

	case NodeSwitch:
		return it.enterSwitch(ns, f, n, attempt, ev, b, depth)

	case NodeEnd:
		ns.Status = StatusSucceeded
		b.add(&FinishNodeExecution{NodeID: n.ID, Attempt: attempt, Status: "succeeded", FinishedAt: ev.OccurredAt})
		b.add(&SetRunStatus{Status: StatusSucceeded, At: ev.OccurredAt})
		b.add(&PublishOutbox{
			Topic:   "workflow.run.succeeded",
			Key:     ns.RunID,
			Payload: jsonOf(map[string]string{"run_id": ns.RunID, "flow": f.Ref()}),
		})
		return nil

	case NodeFail:
		ne := NodeError{Class: ClassFatal, Code: "flow.fail", Message: n.Reason, NodeID: n.ID}
		b.add(&FinishNodeExecution{NodeID: n.ID, Attempt: attempt, Status: "failed", FinishedAt: ev.OccurredAt, Error: &ne})
		ns.Status = StatusFailed
		ns.Failure = &ne
		b.add(&SetRunStatus{Status: StatusFailed, Reason: ne.Code, At: ev.OccurredAt})
		b.add(&PublishOutbox{Topic: "workflow.run.failed", Key: ns.RunID, Payload: jsonOf(ne)})
		return nil

	default:
		return fmt.Errorf("%w: 节点 %s 的类型 %q 在本批次尚未实现", ErrUnexpectedEvent, n.ID, n.Type)
	}
}

func (it *Interpreter) enterSwitch(ns *State, f *Flow, n Node, attempt int, ev Event, b *builder, depth int) error {
	if it.eval == nil && len(n.Cases) > 0 {
		return fmt.Errorf("%w: 节点 %s 需要求值分支条件", ErrNoEvaluator, n.ID)
	}
	sc := Scope{
		Inputs: ns.Inputs,
		Nodes:  ns.Outputs,
		Run: RunMeta{
			ID: ns.RunID, FlowName: f.Name, FlowVersion: f.Version,
			TenantID: ns.TenantID, WorkspaceID: ns.WorkspaceID, Attempt: attempt,
		},
	}
	target := n.Default
	for _, c := range n.Cases {
		ok, err := it.eval.EvalBool(c.When, sc)
		if err != nil {
			ne := NodeError{
				Class:   ClassFatal,
				Code:    "expr.eval",
				Message: fmt.Sprintf("分支条件 %q 求值失败: %v", c.When, err),
				NodeID:  n.ID,
			}
			b.add(&FinishNodeExecution{NodeID: n.ID, Attempt: attempt, Status: "failed", FinishedAt: ev.OccurredAt, Error: &ne})
			return it.failNode(ns, f, n, ne, ev, b, depth)
		}
		if ok {
			target = c.Goto
			break
		}
	}
	b.add(&FinishNodeExecution{NodeID: n.ID, Attempt: attempt, Status: "succeeded", FinishedAt: ev.OccurredAt})
	if target == "" {
		return fmt.Errorf("%w: switch 节点 %s 无命中分支且无 default", ErrNoSuccessor, n.ID)
	}
	return it.enter(ns, f, target, 1, ev, b, depth+1)
}

// failNode 处理节点最终失败：有 on_failure.goto 则转向，否则整个运行失败。
func (it *Interpreter) failNode(ns *State, f *Flow, n Node, ne NodeError, ev Event, b *builder, depth int) error {
	if n.OnFailureGoto != "" {
		ns.Failure = nil
		return it.enter(ns, f, n.OnFailureGoto, 1, ev, b, depth+1)
	}
	ns.Status = StatusFailed
	ns.Failure = &ne
	ns.PendingTimer = ""
	ns.PendingAttempt = 0
	b.add(&SetRunStatus{Status: StatusFailed, Reason: ne.Code, At: ev.OccurredAt})
	b.add(&PublishOutbox{Topic: "workflow.run.failed", Key: ns.RunID, Payload: jsonOf(ne)})
	return nil
}

// ---------- 纯函数工具 ----------

type builder struct{ cmds []Command }

func (b *builder) add(c Command) { b.cmds = append(b.cmds, c) }

func expectRunning(ns *State, ev Event, f *Flow) (Node, error) {
	if ns.Status != StatusRunning {
		return Node{}, fmt.Errorf("%w: %s 要求 running，实际 %s", ErrUnexpectedEvent, ev.Kind, ns.Status)
	}
	if ev.NodeID != ns.NodeID || ev.Attempt != ns.Attempt {
		return Node{}, fmt.Errorf("%w: 事件针对 %s#%d，当前 %s#%d",
			ErrUnexpectedEvent, ev.NodeID, ev.Attempt, ns.NodeID, ns.Attempt)
	}
	n, ok := f.Node(ns.NodeID)
	if !ok {
		return Node{}, fmt.Errorf("%w: %s", ErrUnknownNode, ns.NodeID)
	}
	return n, nil
}

// canRetry 判定一次失败是否允许自动重试。
//
// outcome_unknown 且节点声明了副作用时**不重试**：此时下游是否已经执行过
// 无法判断，自动重试有二次执行的风险。代价是可用性下降（本可成功的调用被
// 判死），换来的是正确性。将来能力清单声明 idempotent=true 后可放宽，
// 届时由 IR 的 Node 增加字段承载，属 A5 L2 变更。
func canRetry(n Node, e NodeError) bool {
	switch e.Class {
	case ClassRetryable:
		return true
	case ClassOutcomeUnknown:
		return !n.SideEffect
	default:
		return false
	}
}

// backoffFor 计算第 attempt 次失败之后的等待时长。不含抖动：
// 抖动是非确定性的，必须由引擎的定时器派发层添加，不能进入解释器。
func backoffFor(r Retry, attempt int) time.Duration {
	initial := r.Initial
	if initial <= 0 {
		initial = time.Second
	}
	if r.Backoff != BackoffExponential {
		return initial
	}
	d := initial
	for i := 1; i < attempt; i++ {
		if d >= maxBackoff {
			return maxBackoff
		}
		d *= 2
	}
	if d > maxBackoff {
		d = maxBackoff
	}
	return d
}

// retryTimerID 必须只由 runID、nodeID 与目标 attempt 决定，
// 这样重放同一事件不会产生第二个定时器行。
func retryTimerID(runID, nodeID string, attempt int) string {
	return fmt.Sprintf("%s:%s:retry:%d", runID, nodeID, attempt)
}

// idempotencyKey 在同一节点的所有尝试之间保持不变。
// 把 attempt 拼进 key 会让每次重试都变成一次全新的副作用，是严重缺陷。
func idempotencyKey(runID string, n Node) string {
	if n.IdempotencyKey != "" {
		return n.IdempotencyKey
	}
	return runID + "/" + n.ID
}

func eventPayload(ev Event) json.RawMessage {
	switch ev.Kind {
	case EvRunStarted:
		return ev.Inputs
	case EvNodeSucceeded:
		return ev.Output
	case EvNodeFailed:
		if ev.Error != nil {
			return jsonOf(*ev.Error)
		}
	case EvTimerFired:
		return jsonOf(map[string]string{"timer_id": ev.TimerID})
	case EvRunCancelled:
		return jsonOf(map[string]string{"reason": ev.Reason})
	}
	return nil
}

// jsonOf 永不失败：入参都是本包自有的可序列化类型。
func jsonOf(v any) json.RawMessage {
	raw, err := json.Marshal(v)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return raw
}
