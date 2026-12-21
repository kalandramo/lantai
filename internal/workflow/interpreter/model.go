// Package interpreter 实现工作流状态机的纯函数核心（C15 F1）。
//
// 本包的唯一入口是 Interpreter.Next：给定当前状态、一条事件和流程 IR，
// 返回新状态与一组待执行命令。它不做任何 IO：不读时钟、不访问数据库、
// 不发网络请求、不生成随机数。所有时间来自 Event.OccurredAt，所有标识符
// 由确定性规则推导。这保证了同一事件序列重放两次得到逐字节相同的结果。
//
// 命令由 internal/workflow/engine 在单个数据库事务中执行（C15 F3）。
// 引擎是命令的哑执行者：不得在执行命令时做任何额外的状态判断。
package interpreter

import (
	"encoding/json"
	"fmt"
	"time"
)

// Status 是运行实例的状态，对应 C4 wf.runs.state（大写首字母为数据库约定，小写为解释器内部）。
type Status string

const (
	StatusPending   Status = "pending"   // 已创建，尚未收到 run.started
	StatusRunning   Status = "running"   // 某个节点调用在途
	StatusWaiting   Status = "waiting"   // 等待定时器/信号/人工
	StatusSucceeded Status = "succeeded" // 终态
	StatusFailed    Status = "failed"    // 终态
	StatusCancelled Status = "cancelled" // 终态
)

// Terminal 报告该状态是否为终态。终态不再接受任何事件。
func (s Status) Terminal() bool {
	switch s {
	case StatusSucceeded, StatusFailed, StatusCancelled:
		return true
	}
	return false
}

// ErrorClass 对应 proto/plugin/v1 的 ErrorClass 枚举。
type ErrorClass string

const (
	ClassRetryable      ErrorClass = "retryable"
	ClassFatal          ErrorClass = "fatal"
	ClassPolicyDenied   ErrorClass = "policy_denied"
	ClassOutcomeUnknown ErrorClass = "outcome_unknown"
)

// NodeError 是节点失败的结构化原因。
type NodeError struct {
	Class   ErrorClass `json:"class"`
	Code    string     `json:"code"`
	Message string     `json:"message"`
	NodeID  string     `json:"node_id"`
}

// State 是运行实例的完整状态。它必须可以被 JSON 序列化后完整还原：
// 引擎崩溃恢复时，从 wf.runs 读回 State，再从 wf.run_events 重放缺失事件。
type State struct {
	RunID       string `json:"run_id"`
	TenantID    string `json:"tenant_id"`
	WorkspaceID string `json:"workspace_id"`
	FlowName    string `json:"flow_name"`
	FlowVersion int64  `json:"flow_version"`

	Status Status `json:"status"`
	// Seq 是已应用的最后一条事件序号。事件必须严格连续递增，
	// 这是去重（重复投递）与补洞（缺事件）的唯一依据。
	Seq int64 `json:"seq"`

	// NodeID/Attempt 是当前节点游标。Attempt 从 1 起。
	NodeID  string `json:"node_id,omitempty"`
	Attempt int    `json:"attempt,omitempty"`

	// PendingTimer 非空表示正在等待该定时器；收到其它定时器一律拒绝。
	PendingTimer string `json:"pending_timer,omitempty"`
	// PendingAttempt 是重试定时器触发后应进入的目标 attempt（仅 PendingTimerKind=="retry" 有意义）。
	PendingAttempt int `json:"pending_attempt,omitempty"`
	// PendingTimerKind 区分定时器语义，供 onTimerFired 分派。
	// 取值："retry" | "wait" | "sla_due" | "sla_escalate"
	PendingTimerKind string `json:"pending_timer_kind,omitempty"`

	// PendingHumanTaskID 是当前等待的人工任务的确定性键字符串（CR-14）。
	// 非空表示运行正在等待该任务完成；task.completed 事件必须携带相同的键。
	PendingHumanTaskID          string `json:"pending_human_task_id,omitempty"`
	PendingTimeoutActionApplied bool   `json:"pending_timeout_action_applied,omitempty"`

	// PendingSignal 是当前等待的信号名。非空时 signal.received 必须匹配才能消费。
	PendingSignal string `json:"pending_signal,omitempty"`

	Inputs  json.RawMessage            `json:"inputs,omitempty"`
	Outputs map[string]json.RawMessage `json:"outputs,omitempty"`

	Failure *NodeError `json:"failure,omitempty"`
}

// Clone 返回深拷贝。Next 绝不修改入参 State。
func (s State) Clone() State {
	c := s
	c.Inputs = cloneRaw(s.Inputs)
	if s.Outputs != nil {
		c.Outputs = make(map[string]json.RawMessage, len(s.Outputs))
		for k, v := range s.Outputs {
			c.Outputs[k] = cloneRaw(v)
		}
	}
	if s.Failure != nil {
		f := *s.Failure
		c.Failure = &f
	}
	return c
}

func cloneRaw(src json.RawMessage) json.RawMessage {
	if src == nil {
		return nil
	}
	dst := make(json.RawMessage, len(src))
	copy(dst, src)
	return dst
}

// EventKind 是事件类型。新增类型必须同时在 C5 与 C4 wf.run_events 的
// CHECK 约束中登记（A5 L2）。
type EventKind string

const (
	EvRunStarted     EventKind = "run.started"
	EvNodeSucceeded  EventKind = "node.succeeded"
	EvNodeFailed     EventKind = "node.failed"
	EvTimerFired     EventKind = "timer.fired"
	EvRunCancelled   EventKind = "run.cancelled"
	EvTaskCompleted  EventKind = "task.completed"  // 人工任务审批完成
	EvSignalReceived EventKind = "signal.received" // 外部信号到达
	EvAgentStep      EventKind = "agent.step"
)

// Event 是驱动状态机的唯一输入。OccurredAt 由引擎在落库时盖戳，
// 解释器把它当作本次转换的"当前时间"，这是本包不读时钟的前提。
type Event struct {
	Seq        int64     `json:"seq"`
	Kind       EventKind `json:"kind"`
	OccurredAt time.Time `json:"occurred_at"`

	NodeID  string `json:"node_id,omitempty"`
	Attempt int    `json:"attempt,omitempty"`

	// capability / retry
	Inputs json.RawMessage `json:"inputs,omitempty"` // run.started
	Output json.RawMessage `json:"output,omitempty"` // node.succeeded
	Error  *NodeError      `json:"error,omitempty"`  // node.failed

	// timer
	TimerID   string `json:"timer_id,omitempty"`   // timer.fired
	TimerKind string `json:"timer_kind,omitempty"` // 持久事件中的 C10 timer kind

	// cancellation
	Reason string `json:"reason,omitempty"` // run.cancelled

	// human_task
	HumanTaskID string          `json:"human_task_id,omitempty"` // task.completed：确定性键字符串（CR-14）
	TaskStatus  string          `json:"task_status,omitempty"`   // task.completed: "completed"|"rejected"
	TaskResult  json.RawMessage `json:"task_result,omitempty"`   // task.completed
	DecidedBy   string          `json:"decided_by,omitempty"`    // task.completed：审批人 ID 字符串

	// signal
	SignalName    string          `json:"signal_name,omitempty"`    // signal.received
	SignalID      string          `json:"signal_id,omitempty"`      // signal.received：wf.signals.signal_id 字符串
	DedupKey      string          `json:"dedup_key,omitempty"`      // signal.received
	SignalPayload json.RawMessage `json:"signal_payload,omitempty"` // signal.received
	AgentStep     json.RawMessage `json:"agent_step,omitempty"`
}

// PersistedEvent is the immutable event row projection consumed by replay.
type PersistedEvent struct {
	Seq           int64
	Type          string
	SchemaVersion int
	OccurredAt    time.Time
	Payload       json.RawMessage
}

// Command 是解释器对引擎的指令。所有命令在同一事务内按返回顺序执行。
type Command interface {
	Kind() string
}

// AppendRunEvent 把本次输入事件写入 wf.run_events。
// 每次转换的第一条命令恒为它：事件落库与状态推进必须同一事务（F3）。
type AppendRunEvent struct {
	Seq           int64           `json:"seq"`
	EventKind     EventKind       `json:"event_kind"`
	EventType     string          `json:"event_type,omitempty"` // C10 持久化事件名；空值表示旧格式
	SchemaVersion int             `json:"schema_version,omitempty"`
	NodeID        string          `json:"node_id,omitempty"`
	Attempt       int             `json:"attempt,omitempty"`
	OccurredAt    time.Time       `json:"occurred_at"`
	Payload       json.RawMessage `json:"payload,omitempty"`
}

func (AppendRunEvent) Kind() string { return "append_run_event" }

// SetRunStatus 更新 wf.runs.state。
type SetRunStatus struct {
	Status Status    `json:"status"`
	Reason string    `json:"reason,omitempty"`
	At     time.Time `json:"at"`
}

func (SetRunStatus) Kind() string { return "set_run_status" }

// StartNodeExecution 在 wf.node_executions 插入一行（node_id, attempt 唯一）。
type StartNodeExecution struct {
	NodeID    string    `json:"node_id"`
	NodeType  NodeType  `json:"node_type"`
	Attempt   int       `json:"attempt"`
	StartedAt time.Time `json:"started_at"`
	// Deadline 为零值表示节点未声明 timeout。
	Deadline time.Time `json:"deadline,omitempty"`
}

func (StartNodeExecution) Kind() string { return "start_node_execution" }

// FinishNodeExecution 收尾同一行。Status 取 succeeded / failed。
type FinishNodeExecution struct {
	NodeID     string          `json:"node_id"`
	Attempt    int             `json:"attempt"`
	Status     string          `json:"status"`
	FinishedAt time.Time       `json:"finished_at"`
	Output     json.RawMessage `json:"output,omitempty"`
	Error      *NodeError      `json:"error,omitempty"`
}

func (FinishNodeExecution) Kind() string { return "finish_node_execution" }

// InvokeCapability 写 wf.capability_invocations 并经 wf.outbox 派发给能力网关。
//
// IdempotencyKey 在同一节点的所有重试之间保持不变，这是"重试不产生第二次
// 副作用"的唯一保证，绝不可把 attempt 拼进去。
type InvokeCapability struct {
	NodeID         string          `json:"node_id"`
	Attempt        int             `json:"attempt"`
	Capability     string          `json:"capability"`
	Input          json.RawMessage `json:"input,omitempty"`
	IdempotencyKey string          `json:"idempotency_key"`
	Deadline       time.Time       `json:"deadline,omitempty"`
	SideEffect     bool            `json:"side_effect"`
}

func (InvokeCapability) Kind() string { return "invoke_capability" }

// InvokeAgent schedules a bounded Agent activity. The Agent reference is
// resolved against the immutable version map captured by the Run.
type InvokeAgent struct {
	NodeID       string          `json:"node_id"`
	Attempt      int             `json:"attempt"`
	Agent        string          `json:"agent"`
	Input        json.RawMessage `json:"input,omitempty"`
	OutputSchema string          `json:"output_schema"`
	Budget       AgentBudget     `json:"budget"`
	Deadline     time.Time       `json:"deadline,omitempty"`
}

func (InvokeAgent) Kind() string { return "invoke_agent" }

// ScheduleTimer 写 wf.timers。TimerID 由确定性规则推导，重放不会产生新行。
// Purpose 对应 wf.timers.kind 的取值（retry 由引擎映射到 node_timeout 之外的内部用途，
// wait / sla_due / sla_escalate 与 C4 CHECK 约束同名）。
type ScheduleTimer struct {
	TimerID string    `json:"timer_id"`
	FireAt  time.Time `json:"fire_at"`
	NodeID  string    `json:"node_id"`
	Attempt int       `json:"attempt"`
	Purpose string    `json:"purpose"`
}

func (ScheduleTimer) Kind() string { return "schedule_timer" }

// CancelTimer 删除 wf.timers 中的一行。对不存在的行是无操作。
type CancelTimer struct {
	TimerID string `json:"timer_id"`
}

func (CancelTimer) Kind() string { return "cancel_timer" }

// PublishOutbox 写 wf.outbox，由投递器异步发出。
type PublishOutbox struct {
	Topic   string          `json:"topic"`
	Key     string          `json:"key"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

func (PublishOutbox) Kind() string { return "publish_outbox" }

// CreateHumanTask 在 wf.human_tasks 插入一行（status=open）。
// HumanTaskID 是确定性键字符串（CR-14），引擎负责映射为数据库主键。
type CreateHumanTask struct {
	HumanTaskID string          `json:"human_task_id"`
	NodeID      string          `json:"node_id"`
	Attempt     int             `json:"attempt"`
	Assignee    json.RawMessage `json:"assignee"`
	FormRef     string          `json:"form_ref"`
	DueAt       time.Time       `json:"due_at"`
	CreatedAt   time.Time       `json:"created_at"`
}

func (CreateHumanTask) Kind() string { return "create_human_task" }

// EscalateHumanTask 把 wf.human_tasks 的 status 置为 escalated 并写入 escalated_to。
type EscalateHumanTask struct {
	HumanTaskID string          `json:"human_task_id"`
	EscalatedTo json.RawMessage `json:"escalated_to"`
	At          time.Time       `json:"at"`
}

func (EscalateHumanTask) Kind() string { return "escalate_human_task" }

// CloseHumanTask 收尾 wf.human_tasks：Status 取 completed / rejected / timed_out。
type CloseHumanTask struct {
	HumanTaskID string          `json:"human_task_id"`
	Status      string          `json:"status"`
	Result      json.RawMessage `json:"result,omitempty"`
	DecidedBy   string          `json:"decided_by,omitempty"`
	CompletedAt time.Time       `json:"completed_at"`
}

func (CloseHumanTask) Kind() string { return "close_human_task" }

// ConsumeSignal 把 wf.signals.consumed_at 置为 At。信号只能被消费一次。
type ConsumeSignal struct {
	SignalID string    `json:"signal_id"`
	At       time.Time `json:"at"`
}

func (ConsumeSignal) Kind() string { return "consume_signal" }

// Transition 是一次状态转换的结果。
type Transition struct {
	State    State     `json:"state"`
	Commands []Command `json:"commands"`
}

// MarshalCommands 把命令序列化为稳定形式，供重放一致性测试与审计比对。
func MarshalCommands(cmds []Command) ([]byte, error) {
	type wrapped struct {
		Kind string  `json:"kind"`
		Cmd  Command `json:"cmd"`
	}
	out := make([]wrapped, 0, len(cmds))
	for _, c := range cmds {
		out = append(out, wrapped{Kind: c.Kind(), Cmd: c})
	}
	return json.Marshal(out)
}

// UnmarshalCommands decodes the stable command envelope used by durable
// backends to pass interpreter output to a transactional projection activity.
func UnmarshalCommands(encoded []byte) ([]Command, error) {
	type wrapped struct {
		Kind string          `json:"kind"`
		Cmd  json.RawMessage `json:"cmd"`
	}
	var items []wrapped
	if err := json.Unmarshal(encoded, &items); err != nil {
		return nil, fmt.Errorf("decode interpreter commands: %w", err)
	}
	commands := make([]Command, 0, len(items))
	for index, item := range items {
		var command Command
		switch item.Kind {
		case "append_run_event":
			command = &AppendRunEvent{}
		case "set_run_status":
			command = &SetRunStatus{}
		case "start_node_execution":
			command = &StartNodeExecution{}
		case "finish_node_execution":
			command = &FinishNodeExecution{}
		case "invoke_capability":
			command = &InvokeCapability{}
		case "invoke_agent":
			command = &InvokeAgent{}
		case "schedule_timer":
			command = &ScheduleTimer{}
		case "cancel_timer":
			command = &CancelTimer{}
		case "publish_outbox":
			command = &PublishOutbox{}
		case "create_human_task":
			command = &CreateHumanTask{}
		case "escalate_human_task":
			command = &EscalateHumanTask{}
		case "close_human_task":
			command = &CloseHumanTask{}
		case "consume_signal":
			command = &ConsumeSignal{}
		default:
			return nil, fmt.Errorf("decode interpreter command %d: unknown kind %q", index, item.Kind)
		}
		if err := json.Unmarshal(item.Cmd, command); err != nil {
			return nil, fmt.Errorf("decode interpreter command %d (%s): %w", index, item.Kind, err)
		}
		commands = append(commands, command)
	}
	return commands, nil
}
