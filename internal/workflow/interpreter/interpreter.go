package interpreter

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// maxInstantChain 限制瞬时节点（switch / on_result 分派）的连续跳转深度。
// 正常流程不会触及；触及说明发布期静态检查漏掉了环。
const maxInstantChain = 32

// maxBackoff 是指数退避的上限。
const maxBackoff = time.Hour

// 定时器语义，对应 State.PendingTimerKind。
const (
	timerRetry       = "retry"
	timerWait        = "wait"
	timerSLADue      = "sla_due"
	timerSLAEscalate = "sla_escalate"
)

// Scope 是表达式求值的可见变量集合，对应 C5 §3。
type Scope struct {
	Inputs json.RawMessage            `json:"inputs,omitempty"`
	Nodes  map[string]json.RawMessage `json:"nodes,omitempty"`
	Run    RunMeta                    `json:"run"`
	Node   NodeMeta                   `json:"node"`
}

type NodeMeta struct {
	ID      string `json:"id"`
	Attempt int    `json:"attempt"`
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

// ValueEvaluator resolves the C5 value-expression forms without IO.
type ValueEvaluator interface {
	EvalValue(expression string, sc Scope) (any, error)
}

// Interpreter 是无状态的。并发调用安全的前提是 Evaluator 实现本身安全。
type Interpreter struct {
	eval Evaluator
}

// New 构造解释器。eval 为 nil 时，遇到带 cases 的 switch / on_result 节点返回 ErrNoEvaluator。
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
		Seq:           ev.Seq,
		EventKind:     ev.Kind,
		EventType:     persistedEventType(ev.Kind),
		SchemaVersion: 1,
		NodeID:        ev.NodeID,
		Attempt:       ev.Attempt,
		OccurredAt:    ev.OccurredAt,
		Payload:       eventPayload(ev, s),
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
	case EvTaskCompleted:
		err = it.onTaskCompleted(&ns, ev, f, b)
	case EvSignalReceived:
		err = it.onSignalReceived(&ns, ev, f, b)
	case EvRunCancelled:
		err = it.onRunCancelled(&ns, ev, b)
	case EvAgentStep:
		err = it.onAgentStep(s, ev)
	default:
		err = fmt.Errorf("%w: 未知事件类型 %q", ErrUnexpectedEvent, ev.Kind)
	}
	if err != nil {
		return Transition{}, err
	}
	return Transition{State: ns, Commands: b.cmds}, nil
}

func (it *Interpreter) onAgentStep(state State, ev Event) error {
	if state.Status != StatusRunning || ev.NodeID != state.NodeID || ev.Attempt != state.Attempt || !json.Valid(ev.AgentStep) {
		return fmt.Errorf("%w: invalid agent.step for active node", ErrUnexpectedEvent)
	}
	var payload struct {
		NodeID        string `json:"node_id"`
		Attempt       int    `json:"attempt"`
		Step          int    `json:"step"`
		SchemaVersion int    `json:"schema_version"`
	}
	if err := json.Unmarshal(ev.AgentStep, &payload); err != nil || payload.NodeID != ev.NodeID || payload.Attempt != ev.Attempt || payload.Step < 1 || payload.SchemaVersion != 1 {
		return fmt.Errorf("%w: malformed agent.step payload", ErrUnexpectedEvent)
	}
	return nil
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

// ReplayPersisted decodes versioned C10 rows and folds them through the pure
// interpreter. Commands are intentionally discarded: replay reconstructs state
// from the immutable event chain and must not repeat database or external effects.
func (it *Interpreter) ReplayPersisted(s State, rows []PersistedEvent, f *Flow) (State, error) {
	cur := s
	for i, row := range rows {
		ev, err := DecodeRunEvent(row.Type, row.SchemaVersion, row.Seq, row.OccurredAt, row.Payload, cur)
		if err != nil {
			return cur, fmt.Errorf("decode persisted event %d (seq=%d): %w", i, row.Seq, err)
		}
		tr, err := it.Next(cur, ev, f)
		if err != nil {
			return cur, fmt.Errorf("replay persisted event %d (seq=%d): %w", i, row.Seq, err)
		}
		cur = tr.State
	}
	return cur, nil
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
	setOutput(ns, n.ID, ev.Output)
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
		ns.PendingTimerKind = timerRetry
		b.add(&ScheduleTimer{
			TimerID: timerID,
			FireAt:  ev.OccurredAt.Add(backoffFor(n.Retry, ev.Attempt)),
			NodeID:  n.ID,
			Attempt: next,
			Purpose: timerRetry,
		})
		b.add(&SetRunStatus{Status: StatusWaiting, At: ev.OccurredAt})
		return nil
	}
	return it.failNode(ns, f, n, ne, ev, b, 0)
}

// onTimerFired 按 PendingTimerKind 分派。所有分支共享同一套防御：
// 必须 waiting、timer id 匹配、node id 匹配。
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
	n, ok := f.Node(ns.NodeID)
	if !ok {
		return fmt.Errorf("%w: %s", ErrUnknownNode, ns.NodeID)
	}

	switch ns.PendingTimerKind {
	case timerRetry:
		if ns.PendingAttempt < 1 || ev.Attempt != ns.PendingAttempt {
			return fmt.Errorf("%w: 定时器 attempt=%d，期望 %d",
				ErrUnexpectedEvent, ev.Attempt, ns.PendingAttempt)
		}
		timerID := ns.PendingTimer
		targetAttempt := ns.PendingAttempt
		clearPending(ns)
		b.add(&CancelTimer{TimerID: timerID})
		b.add(&SetRunStatus{Status: StatusRunning, At: ev.OccurredAt})
		return it.enter(ns, f, ev.NodeID, targetAttempt, ev, b, 0)

	case timerWait:
		return it.onWaitTimeout(ns, n, ev, f, b)

	case timerSLAEscalate:
		return it.onSLAEscalate(ns, n, ev, f, b)

	case timerSLADue:
		return it.onSLADue(ns, n, ev, f, b)

	default:
		return fmt.Errorf("%w: 未知定时器语义 %q", ErrUnexpectedEvent, ns.PendingTimerKind)
	}
}

func (it *Interpreter) onRunCancelled(ns *State, ev Event, b *builder) error {
	if ns.Status.Terminal() {
		return fmt.Errorf("%w: 运行已处于终态 %s", ErrUnexpectedEvent, ns.Status)
	}
	if ns.PendingTimer != "" {
		b.add(&CancelTimer{TimerID: ns.PendingTimer})
	}
	if ns.PendingHumanTaskID != "" {
		b.add(&CloseHumanTask{HumanTaskID: ns.PendingHumanTaskID, Status: "timed_out", CompletedAt: ev.OccurredAt})
	}
	clearPending(ns)
	ns.Status = StatusCancelled
	b.add(&SetRunStatus{Status: StatusCancelled, Reason: ev.Reason, At: ev.OccurredAt})
	b.add(&PublishOutbox{
		Topic:   "workflow.run.cancelled",
		Key:     ns.RunID,
		Payload: jsonOf(map[string]string{"run_id": ns.RunID, "reason": ev.Reason}),
	})
	return nil
}

// ---------- human_task ----------

func (it *Interpreter) enterHumanTask(ns *State, _ *Flow, n Node, attempt int, ev Event, b *builder) error {
	taskID := humanTaskID(ns.RunID, n.ID, attempt)
	dueAt := ev.OccurredAt.Add(n.SLADue)

	ns.Status = StatusWaiting
	ns.PendingHumanTaskID = taskID
	b.add(&CreateHumanTask{
		HumanTaskID: taskID,
		NodeID:      n.ID,
		Attempt:     attempt,
		Assignee:    n.Assignee,
		FormRef:     n.FormRef,
		DueAt:       dueAt,
		CreatedAt:   ev.OccurredAt,
	})

	// 有 escalate_to 时先等升级定时器（设在 due 时刻），升级后再等最终超时（再一个 SLADue）。
	// 没有 escalate_to 时直接等 due 定时器。
	// 升级点与到期点都用 SLADue 作为间隔：C5 只声明了 due，没有单独的 escalate_at。
	if len(n.SLAEscalateTo) > 0 {
		timerID := slaTimerID(ns.RunID, n.ID, attempt, timerSLAEscalate)
		ns.PendingTimer = timerID
		ns.PendingTimerKind = timerSLAEscalate
		b.add(&ScheduleTimer{TimerID: timerID, FireAt: dueAt, NodeID: n.ID, Attempt: attempt, Purpose: timerSLAEscalate})
	} else {
		timerID := slaTimerID(ns.RunID, n.ID, attempt, timerSLADue)
		ns.PendingTimer = timerID
		ns.PendingTimerKind = timerSLADue
		b.add(&ScheduleTimer{TimerID: timerID, FireAt: dueAt, NodeID: n.ID, Attempt: attempt, Purpose: timerSLADue})
	}
	b.add(&SetRunStatus{Status: StatusWaiting, At: ev.OccurredAt})
	b.add(&PublishOutbox{
		Topic: "workflow.human_task.created",
		Key:   taskID,
		Payload: jsonOf(map[string]any{
			"run_id": ns.RunID, "node_id": n.ID, "human_task_id": taskID,
			"form_ref": n.FormRef, "due_at": dueAt,
		}),
	})
	return nil
}

func (it *Interpreter) onSLAEscalate(ns *State, n Node, ev Event, _ *Flow, b *builder) error {
	if n.Type != NodeHumanTask || ns.PendingHumanTaskID == "" {
		return fmt.Errorf("%w: sla_escalate 定时器落在非 human_task 节点 %s", ErrUnexpectedEvent, n.ID)
	}
	oldTimer := ns.PendingTimer
	b.add(&CancelTimer{TimerID: oldTimer})
	b.add(&EscalateHumanTask{HumanTaskID: ns.PendingHumanTaskID, EscalatedTo: n.SLAEscalateTo, At: ev.OccurredAt})

	// 升级后再给一个 SLADue 窗口，到期走 on_timeout.action。
	timerID := slaTimerID(ns.RunID, n.ID, ns.Attempt, timerSLADue)
	ns.PendingTimer = timerID
	ns.PendingTimerKind = timerSLADue
	b.add(&ScheduleTimer{
		TimerID: timerID, FireAt: ev.OccurredAt.Add(n.SLADue),
		NodeID: n.ID, Attempt: ns.Attempt, Purpose: timerSLADue,
	})
	b.add(&PublishOutbox{
		Topic: "workflow.human_task.escalated",
		Key:   ns.PendingHumanTaskID,
		Payload: jsonOf(map[string]any{
			"run_id": ns.RunID, "node_id": n.ID, "human_task_id": ns.PendingHumanTaskID,
		}),
	})
	return nil
}

func (it *Interpreter) onSLADue(ns *State, n Node, ev Event, f *Flow, b *builder) error {
	if n.Type != NodeHumanTask || ns.PendingHumanTaskID == "" {
		return fmt.Errorf("%w: sla_due 定时器落在非 human_task 节点 %s", ErrUnexpectedEvent, n.ID)
	}
	taskID := ns.PendingHumanTaskID
	attempt := ns.Attempt
	b.add(&CancelTimer{TimerID: ns.PendingTimer})

	switch n.TimeoutAction {
	case TimeoutEscalate:
		if len(n.SLAEscalateTo) == 0 {
			return fmt.Errorf("%w: escalate 缺少 sla.escalate_to", ErrUnexpectedEvent)
		}
		if ns.PendingTimeoutActionApplied {
			// The escalation action has already run and received one full SLA window.
			ns.PendingTimer = ""
			ns.PendingAttempt = 0
			ns.PendingTimerKind = ""
			return nil
		}
		b.add(&EscalateHumanTask{HumanTaskID: taskID, EscalatedTo: n.SLAEscalateTo, At: ev.OccurredAt})
		// Fired timer rows remain in storage; use the event sequence for a stable new key.
		timerID := fmt.Sprintf("%s:%d", slaTimerID(ns.RunID, n.ID, attempt, timerSLADue), ev.Seq)
		ns.PendingTimer = timerID
		ns.PendingTimerKind = timerSLADue
		ns.PendingTimeoutActionApplied = true
		b.add(&ScheduleTimer{TimerID: timerID, FireAt: ev.OccurredAt.Add(n.SLADue), NodeID: n.ID, Attempt: attempt, Purpose: timerSLADue})
		b.add(&PublishOutbox{Topic: "workflow.human_task.escalated", Key: taskID, Payload: jsonOf(map[string]any{"run_id": ns.RunID, "node_id": n.ID, "human_task_id": taskID})})
		return nil
	case TimeoutManual:
		// C5: manual 到期只结束 SLA 计时，人工任务保持开放且 Run 继续等待。
		// 清除已触发的 timer 元数据，但保留 PendingHumanTaskID 以接收后续决定。
		ns.PendingTimer = ""
		ns.PendingAttempt = 0
		ns.PendingTimerKind = ""
		return nil
	case TimeoutReject:
		b.add(&CloseHumanTask{HumanTaskID: taskID, Status: "timed_out", CompletedAt: ev.OccurredAt})
		clearPending(ns)
		result := jsonOf(map[string]any{"approved": false, "by": "timeout"})
		setOutput(ns, n.ID, result)
		b.add(&FinishNodeExecution{NodeID: n.ID, Attempt: attempt, Status: "succeeded", FinishedAt: ev.OccurredAt, Output: result})
		return it.routeHumanResult(ns, f, n, attempt, ev, b)
	default: // TimeoutFail
		b.add(&CloseHumanTask{HumanTaskID: taskID, Status: "timed_out", CompletedAt: ev.OccurredAt})
		clearPending(ns)
		ne := NodeError{Class: ClassFatal, Code: "human_task.timeout", Message: "人工任务超过 SLA 未处理", NodeID: n.ID}
		b.add(&FinishNodeExecution{NodeID: n.ID, Attempt: attempt, Status: "failed", FinishedAt: ev.OccurredAt, Error: &ne})
		return it.failNode(ns, f, n, ne, ev, b, 0)
	}
}

func (it *Interpreter) onTaskCompleted(ns *State, ev Event, f *Flow, b *builder) error {
	if ns.Status != StatusWaiting || ns.PendingHumanTaskID == "" {
		return fmt.Errorf("%w: task.completed 要求正在等待人工任务，实际 status=%s", ErrUnexpectedEvent, ns.Status)
	}
	if ev.HumanTaskID != ns.PendingHumanTaskID {
		return fmt.Errorf("%w: 任务 %q 不是当前等待的 %q", ErrUnexpectedEvent, ev.HumanTaskID, ns.PendingHumanTaskID)
	}
	if ev.NodeID != ns.NodeID {
		return fmt.Errorf("%w: 任务指向 %q，当前节点 %q", ErrUnexpectedEvent, ev.NodeID, ns.NodeID)
	}
	n, ok := f.Node(ns.NodeID)
	if !ok {
		return fmt.Errorf("%w: %s", ErrUnknownNode, ns.NodeID)
	}
	status := ev.TaskStatus
	if status != "completed" && status != "rejected" {
		return fmt.Errorf("%w: task_status 只能是 completed/rejected，实际 %q", ErrUnexpectedEvent, status)
	}

	attempt := ns.Attempt
	if ns.PendingTimer != "" {
		b.add(&CancelTimer{TimerID: ns.PendingTimer})
	}
	b.add(&CloseHumanTask{
		HumanTaskID: ns.PendingHumanTaskID, Status: status,
		Result: ev.TaskResult, DecidedBy: ev.DecidedBy, CompletedAt: ev.OccurredAt,
	})
	clearPending(ns)

	// 审批结果统一进 Outputs：result 原样 + 补 approved 字段供 on_result 表达式使用。
	result := mergeApproved(ev.TaskResult, status == "completed", ev.DecidedBy)
	setOutput(ns, n.ID, result)
	b.add(&FinishNodeExecution{NodeID: n.ID, Attempt: attempt, Status: "succeeded", FinishedAt: ev.OccurredAt, Output: result})
	return it.routeHumanResult(ns, f, n, attempt, ev, b)
}

// routeHumanResult 按 on_result 分支选择后继；无命中走 next；都没有则 ErrNoSuccessor。
func (it *Interpreter) routeHumanResult(ns *State, f *Flow, n Node, attempt int, ev Event, b *builder) error {
	if len(n.OnResult) > 0 && it.eval == nil {
		return fmt.Errorf("%w: 节点 %s 需要求值 on_result", ErrNoEvaluator, n.ID)
	}
	target := n.Next
	sc := scopeOf(ns, f, attempt)
	for _, c := range n.OnResult {
		ok, err := it.eval.EvalBool(c.When, sc)
		if err != nil {
			ne := NodeError{
				Class: ClassFatal, Code: "expr.eval",
				Message: fmt.Sprintf("on_result 条件 %q 求值失败: %v", c.When, err), NodeID: n.ID,
			}
			return it.failNode(ns, f, n, ne, ev, b, 0)
		}
		if ok {
			target = c.Goto
			break
		}
	}
	if target == "" {
		return fmt.Errorf("%w: human_task %s 无命中 on_result 且无 next", ErrNoSuccessor, n.ID)
	}
	// A human decision resumes the Run. Persist the status before entering the
	// next node so queued capability/Agent workers observe the same snapshot.
	ns.Status = StatusRunning
	b.add(&SetRunStatus{Status: StatusRunning, At: ev.OccurredAt})
	return it.enter(ns, f, target, 1, ev, b, 1)
}

// ---------- wait ----------

func (it *Interpreter) enterWait(ns *State, _ *Flow, n Node, attempt int, ev Event, b *builder) error {
	ns.Status = StatusWaiting
	if n.Signal != "" {
		ns.PendingSignal = n.Signal
	}
	if n.WaitFor > 0 {
		timerID := waitTimerID(ns.RunID, n.ID, attempt)
		ns.PendingTimer = timerID
		ns.PendingTimerKind = timerWait
		b.add(&ScheduleTimer{
			TimerID: timerID, FireAt: ev.OccurredAt.Add(n.WaitFor),
			NodeID: n.ID, Attempt: attempt, Purpose: timerWait,
		})
	}
	b.add(&SetRunStatus{Status: StatusWaiting, At: ev.OccurredAt})
	return nil
}

// onWaitTimeout 处理 wait 定时器到期：
//   - 纯延时（无 signal）：正常完成，走 next；
//   - 等信号超时：有 on_timeout.goto 走它，否则按节点失败处理。
func (it *Interpreter) onWaitTimeout(ns *State, n Node, ev Event, f *Flow, b *builder) error {
	if n.Type != NodeWait {
		return fmt.Errorf("%w: wait 定时器落在非 wait 节点 %s", ErrUnexpectedEvent, n.ID)
	}
	attempt := ns.Attempt
	b.add(&CancelTimer{TimerID: ns.PendingTimer})
	waitingSignal := ns.PendingSignal != ""
	clearPending(ns)

	if !waitingSignal {
		b.add(&FinishNodeExecution{NodeID: n.ID, Attempt: attempt, Status: "succeeded", FinishedAt: ev.OccurredAt})
		if n.Next == "" {
			return fmt.Errorf("%w: %s", ErrNoSuccessor, n.ID)
		}
		return it.enter(ns, f, n.Next, 1, ev, b, 0)
	}

	if n.OnTimeoutGoto != "" {
		b.add(&FinishNodeExecution{NodeID: n.ID, Attempt: attempt, Status: "succeeded", FinishedAt: ev.OccurredAt,
			Output: jsonOf(map[string]string{"outcome": "timeout"})})
		return it.enter(ns, f, n.OnTimeoutGoto, 1, ev, b, 0)
	}
	ne := NodeError{Class: ClassFatal, Code: "wait.timeout", Message: "等待信号超时", NodeID: n.ID}
	b.add(&FinishNodeExecution{NodeID: n.ID, Attempt: attempt, Status: "failed", FinishedAt: ev.OccurredAt, Error: &ne})
	return it.failNode(ns, f, n, ne, ev, b, 0)
}

func (it *Interpreter) onSignalReceived(ns *State, ev Event, f *Flow, b *builder) error {
	if ns.Status != StatusWaiting || ns.PendingSignal == "" {
		return fmt.Errorf("%w: signal.received 要求正在等待信号，实际 status=%s", ErrUnexpectedEvent, ns.Status)
	}
	if ev.SignalName != ns.PendingSignal {
		return fmt.Errorf("%w: 信号 %q 不是当前等待的 %q", ErrUnexpectedEvent, ev.SignalName, ns.PendingSignal)
	}
	if ev.NodeID != "" && ev.NodeID != ns.NodeID {
		return fmt.Errorf("%w: 信号指向 %q，当前节点 %q", ErrUnexpectedEvent, ev.NodeID, ns.NodeID)
	}
	n, ok := f.Node(ns.NodeID)
	if !ok {
		return fmt.Errorf("%w: %s", ErrUnknownNode, ns.NodeID)
	}
	attempt := ns.Attempt
	if ns.PendingTimer != "" {
		b.add(&CancelTimer{TimerID: ns.PendingTimer})
	}
	if ev.SignalID != "" {
		b.add(&ConsumeSignal{SignalID: ev.SignalID, At: ev.OccurredAt})
	}
	clearPending(ns)

	setOutput(ns, n.ID, ev.SignalPayload)
	b.add(&FinishNodeExecution{NodeID: n.ID, Attempt: attempt, Status: "succeeded", FinishedAt: ev.OccurredAt, Output: ev.SignalPayload})
	if n.Next == "" {
		return fmt.Errorf("%w: %s", ErrNoSuccessor, n.ID)
	}
	return it.enter(ns, f, n.Next, 1, ev, b, 0)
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
	clearPending(ns)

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
		scope := scopeOf(ns, f, attempt)
		input, err := it.resolveInput(n.Input, scope)
		if err != nil {
			return it.failNode(ns, f, n, NodeError{Class: ClassFatal, Code: "expr.eval", Message: "capability input expression failed", NodeID: n.ID}, ev, b, depth)
		}
		key, err := it.resolveIdempotencyKey(n.IdempotencyKey, scope, ns.RunID, n)
		if err != nil {
			return it.failNode(ns, f, n, NodeError{Class: ClassFatal, Code: "expr.eval", Message: "capability idempotency key expression failed", NodeID: n.ID}, ev, b, depth)
		}
		b.add(&InvokeCapability{
			NodeID:         n.ID,
			Attempt:        attempt,
			Capability:     n.Capability,
			Input:          input,
			IdempotencyKey: key,
			Deadline:       deadline,
			SideEffect:     n.SideEffect,
		})
		return nil

	case NodeAgent:
		ns.Status = StatusRunning
		input, err := it.resolveInput(n.Input, scopeOf(ns, f, attempt))
		if err != nil {
			return it.failNode(ns, f, n, NodeError{Class: ClassFatal, Code: "expr.eval", Message: "Agent input expression failed", NodeID: n.ID}, ev, b, depth)
		}
		b.add(&InvokeAgent{
			NodeID: n.ID, Attempt: attempt, Agent: n.Agent, Input: input,
			OutputSchema: n.OutputSchema, Budget: n.AgentBudget, Deadline: deadline,
		})
		return nil

	case NodeSwitch:
		return it.enterSwitch(ns, f, n, attempt, ev, b, depth)

	case NodeHumanTask:
		return it.enterHumanTask(ns, f, n, attempt, ev, b)

	case NodeWait:
		return it.enterWait(ns, f, n, attempt, ev, b)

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
	sc := scopeOf(ns, f, attempt)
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
	clearPending(ns)
	b.add(&SetRunStatus{Status: StatusFailed, Reason: ne.Code, At: ev.OccurredAt})
	b.add(&PublishOutbox{Topic: "workflow.run.failed", Key: ns.RunID, Payload: jsonOf(ne)})
	return nil
}

// ---------- 纯函数工具 ----------

type builder struct{ cmds []Command }

func (b *builder) add(c Command) { b.cmds = append(b.cmds, c) }

// clearPending 清空所有等待态字段。进入新节点、节点结束、运行终止都要调用。
func clearPending(ns *State) {
	ns.PendingTimer = ""
	ns.PendingAttempt = 0
	ns.PendingTimerKind = ""
	ns.PendingHumanTaskID = ""
	ns.PendingTimeoutActionApplied = false
	ns.PendingSignal = ""
}

func setOutput(ns *State, nodeID string, out json.RawMessage) {
	if ns.Outputs == nil {
		ns.Outputs = make(map[string]json.RawMessage, 4)
	}
	ns.Outputs[nodeID] = cloneRaw(out)
}

func scopeOf(ns *State, f *Flow, attempt int) Scope {
	return Scope{
		Inputs: ns.Inputs,
		Nodes:  ns.Outputs,
		Run: RunMeta{
			ID: ns.RunID, FlowName: f.Name, FlowVersion: f.Version,
			TenantID: ns.TenantID, WorkspaceID: ns.WorkspaceID, Attempt: attempt,
		},
		Node: NodeMeta{ID: ns.NodeID, Attempt: attempt},
	}
}

func (it *Interpreter) resolveInput(raw json.RawMessage, scope Scope) (json.RawMessage, error) {
	evaluator, ok := it.eval.(ValueEvaluator)
	if !ok {
		if strings.Contains(string(raw), "${") {
			return nil, ErrNoEvaluator
		}
		return cloneRaw(raw), nil
	}
	var resolve func(any) (any, error)
	resolve = func(value any) (any, error) {
		switch value := value.(type) {
		case string:
			if strings.Contains(value, "${") {
				return evaluator.EvalValue(value, scope)
			}
			return value, nil
		case []any:
			out := make([]any, len(value))
			for i := range value {
				item, err := resolve(value[i])
				if err != nil {
					return nil, err
				}
				out[i] = item
			}
			return out, nil
		case map[string]any:
			out := make(map[string]any, len(value))
			for key, item := range value {
				resolved, err := resolve(item)
				if err != nil {
					return nil, err
				}
				out[key] = resolved
			}
			return out, nil
		default:
			return value, nil
		}
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil, err
	}
	resolved, err := resolve(decoded)
	if err != nil {
		return nil, err
	}
	result, err := json.Marshal(resolved)
	return result, err
}

func (it *Interpreter) resolveIdempotencyKey(raw string, scope Scope, runID string, node Node) (string, error) {
	if !strings.Contains(raw, "${") {
		return idempotencyKey(runID, node), nil
	}
	evaluator, ok := it.eval.(ValueEvaluator)
	if !ok {
		return "", ErrNoEvaluator
	}
	value, err := evaluator.EvalValue(raw, scope)
	if err != nil {
		return "", err
	}
	key, ok := value.(string)
	if !ok || key == "" {
		return "", fmt.Errorf("idempotency key expression must return a non-empty string")
	}
	return key, nil
}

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

// 以下 ID 推导规则必须只由 runID、nodeID、attempt 与语义决定，
// 这样重放同一事件不会产生第二行（CR-10 / CR-14）。

func retryTimerID(runID, nodeID string, attempt int) string {
	return fmt.Sprintf("%s:%s:retry:%d", runID, nodeID, attempt)
}

func waitTimerID(runID, nodeID string, attempt int) string {
	return fmt.Sprintf("%s:%s:wait:%d", runID, nodeID, attempt)
}

func slaTimerID(runID, nodeID string, attempt int, kind string) string {
	return fmt.Sprintf("%s:%s:%s:%d", runID, nodeID, kind, attempt)
}

func humanTaskID(runID, nodeID string, attempt int) string {
	return fmt.Sprintf("ht:%s:%s:%d", runID, nodeID, attempt)
}

// idempotencyKey 在同一节点的所有尝试之间保持不变。
// 把 attempt 拼进 key 会让每次重试都变成一次全新的副作用，是严重缺陷。
func idempotencyKey(runID string, n Node) string {
	if n.IdempotencyKey != "" {
		return n.IdempotencyKey
	}
	return runID + "/" + n.ID
}

// mergeApproved 把审批结果与 approved/decided_by 合并成稳定 JSON。
// result 不是 JSON 对象时，原样放进 "raw" 字段，不丢数据。
func mergeApproved(result json.RawMessage, approved bool, decidedBy string) json.RawMessage {
	merged := map[string]any{}
	if len(result) > 0 {
		var obj map[string]any
		if err := json.Unmarshal(result, &obj); err == nil && obj != nil {
			merged = obj
		} else {
			merged["raw"] = json.RawMessage(result)
		}
	}
	merged["approved"] = approved
	if decidedBy != "" {
		merged["decided_by"] = decidedBy
	}
	return jsonOf(merged)
}

func persistedEventType(kind EventKind) string {
	switch kind {
	case EvRunStarted, EvRunCancelled:
		return "run.state_changed"
	case EvTaskCompleted:
		return "human_task.completed"
	default:
		return string(kind)
	}
}

// eventPayload emits the versioned C10 representation. Readers still accept the
// pre-C10 payloads already present in wf.run_events; those rows are never rewritten.
func eventPayload(ev Event, state State) json.RawMessage {
	if ev.Kind == EvAgentStep {
		return cloneRaw(ev.AgentStep)
	}
	nodeID := ev.NodeID
	if nodeID == "" {
		nodeID = state.NodeID
	}
	attempt := ev.Attempt
	if attempt == 0 {
		attempt = state.Attempt
	}
	base := map[string]any{"schema_version": 1}
	switch ev.Kind {
	case EvRunStarted:
		base["from"] = string(state.Status)
		base["to"] = string(StatusRunning)
		base["reason"] = "triggered"
		base["flow_version"] = state.FlowVersion
		base["inputs"] = ev.Inputs
	case EvNodeSucceeded:
		base["node_id"] = nodeID
		base["iteration_key"] = ""
		base["attempt"] = attempt
		base["output"] = ev.Output
	case EvNodeFailed:
		base["node_id"] = nodeID
		base["iteration_key"] = ""
		base["attempt"] = attempt
		if ev.Error == nil {
			base["error"] = NodeError{Class: ClassFatal, Code: "unknown", Message: "事件缺少 error 字段", NodeID: nodeID}
		} else {
			base["error"] = ev.Error
		}
	case EvTimerFired:
		kind := ev.TimerKind
		if kind == "" {
			kind = state.PendingTimerKind
		}
		base["node_id"] = nodeID
		base["iteration_key"] = ""
		base["attempt"] = attempt
		base["kind"] = kind
		base["timer_id"] = ev.TimerID
	case EvRunCancelled:
		base["from"] = string(state.Status)
		base["to"] = string(StatusCancelled)
		base["reason"] = ev.Reason
	case EvTaskCompleted:
		base["human_task_id"] = ev.HumanTaskID
		base["node_id"] = nodeID
		base["decision"] = ev.TaskStatus
		base["decided_by"] = ev.DecidedBy
		base["result"] = ev.TaskResult
	case EvSignalReceived:
		base["name"] = ev.SignalName
		base["dedup_key"] = ev.DedupKey
		base["signal_id"] = ev.SignalID
		base["payload"] = ev.SignalPayload
	}
	return jsonOf(base)
}

// DecodeRunEvent reads both versioned C10 rows and the original interpreter payloads.
// state supplies node/attempt fields that the original payload format omitted.
func DecodeRunEvent(kind string, schemaVersion int, seq int64, occurredAt time.Time, payload json.RawMessage, state State) (Event, error) {
	if schemaVersion < 0 || schemaVersion > 1 {
		return Event{}, fmt.Errorf("interpreter: unsupported event schema version %d for %s", schemaVersion, kind)
	}
	if !json.Valid(payload) {
		return Event{}, fmt.Errorf("interpreter: invalid run event JSON")
	}
	// Legacy node.succeeded payloads were the capability output itself and could
	// be any JSON value, not necessarily an object. Preserve those bytes as-is.
	if schemaVersion == 0 && kind == string(EvNodeSucceeded) {
		return Event{Seq: seq, Kind: EvNodeSucceeded, OccurredAt: occurredAt, NodeID: state.NodeID, Attempt: state.Attempt, Output: cloneRaw(payload)}, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil {
		return Event{}, fmt.Errorf("interpreter: invalid run event payload: %w", err)
	}
	ev := Event{Seq: seq, OccurredAt: occurredAt, NodeID: state.NodeID, Attempt: state.Attempt}
	get := func(key string, dst any) error {
		raw, ok := fields[key]
		if !ok || string(raw) == "null" {
			return nil
		}
		return json.Unmarshal(raw, dst)
	}
	legacy := schemaVersion == 0
	if !legacy {
		var version int
		if err := get("schema_version", &version); err != nil {
			return Event{}, err
		}
		if version != 1 {
			return Event{}, fmt.Errorf("interpreter: unsupported event schema version %d for %s", version, kind)
		}
	}
	switch kind {
	case "run.started": // legacy pre-C10 type
		ev.Kind = EvRunStarted
		ev.Inputs = cloneRaw(payload)
	case "run.state_changed":
		var to string
		if err := get("to", &to); err != nil {
			return Event{}, err
		}
		switch to {
		case string(StatusCancelled):
			ev.Kind = EvRunCancelled
			if err := get("reason", &ev.Reason); err != nil {
				return Event{}, err
			}
		case string(StatusRunning):
			ev.Kind = EvRunStarted
			if legacy {
				ev.Inputs = cloneRaw(payload)
			} else if err := get("inputs", &ev.Inputs); err != nil {
				return Event{}, err
			}
		default:
			return Event{}, fmt.Errorf("interpreter: unsupported run.state_changed target %q", to)
		}
	case string(EvNodeSucceeded):
		ev.Kind = EvNodeSucceeded
		if err := get("node_id", &ev.NodeID); err != nil {
			return Event{}, err
		}
		if err := get("attempt", &ev.Attempt); err != nil {
			return Event{}, err
		}
		if legacy {
			ev.Output = cloneRaw(payload)
		} else if raw, ok := fields["output"]; ok {
			ev.Output = cloneRaw(raw)
		}
	case string(EvNodeFailed):
		ev.Kind = EvNodeFailed
		if err := get("node_id", &ev.NodeID); err != nil {
			return Event{}, err
		}
		if err := get("attempt", &ev.Attempt); err != nil {
			return Event{}, err
		}
		if legacy {
			var ne NodeError
			if err := json.Unmarshal(payload, &ne); err == nil {
				ev.Error = &ne
			}
		} else if err := get("error", &ev.Error); err != nil {
			return Event{}, err
		}
	case string(EvTimerFired):
		ev.Kind = EvTimerFired
		if err := get("node_id", &ev.NodeID); err != nil {
			return Event{}, err
		}
		if err := get("attempt", &ev.Attempt); err != nil {
			return Event{}, err
		}
		if err := get("timer_id", &ev.TimerID); err != nil {
			return Event{}, err
		}
		if legacy {
			ev.TimerKind = state.PendingTimerKind
		} else if err := get("kind", &ev.TimerKind); err != nil {
			return Event{}, err
		}
	case "task.completed", "human_task.completed":
		ev.Kind = EvTaskCompleted
		if err := get("human_task_id", &ev.HumanTaskID); err != nil {
			return Event{}, err
		}
		if err := get("node_id", &ev.NodeID); err != nil {
			return Event{}, err
		}
		decision := "decision"
		result := "result"
		if legacy {
			decision, result = "task_status", "result"
		}
		if err := get(decision, &ev.TaskStatus); err != nil {
			return Event{}, err
		}
		if err := get("decided_by", &ev.DecidedBy); err != nil {
			return Event{}, err
		}
		if raw, ok := fields[result]; ok {
			ev.TaskResult = cloneRaw(raw)
		}
	case string(EvSignalReceived):
		ev.Kind = EvSignalReceived
		name := "name"
		data := "payload"
		if legacy {
			name, data = "signal_name", "payload"
		}
		if err := get(name, &ev.SignalName); err != nil {
			return Event{}, err
		}
		if err := get("signal_id", &ev.SignalID); err != nil {
			return Event{}, err
		}
		if err := get("dedup_key", &ev.DedupKey); err != nil {
			return Event{}, err
		}
		if raw, ok := fields[data]; ok {
			ev.SignalPayload = cloneRaw(raw)
		}
	case string(EvAgentStep):
		ev.Kind = EvAgentStep
		if err := get("node_id", &ev.NodeID); err != nil {
			return Event{}, err
		}
		if err := get("attempt", &ev.Attempt); err != nil {
			return Event{}, err
		}
		ev.AgentStep = cloneRaw(payload)
	case "run.cancelled":
		ev.Kind = EvRunCancelled
		if err := get("reason", &ev.Reason); err != nil {
			return Event{}, err
		}
	default:
		return Event{}, fmt.Errorf("interpreter: unsupported persisted event type %q", kind)
	}
	return ev, nil
}

// jsonOf 永不失败：入参都是本包自有的可序列化类型。
func jsonOf(v any) json.RawMessage {
	raw, err := json.Marshal(v)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return raw
}
