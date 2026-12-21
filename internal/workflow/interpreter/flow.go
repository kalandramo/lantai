package interpreter

import (
	"errors"
	"fmt"
	"time"
)

// NodeType 是解释器 IR 的节点类型。它与 C5 DSL 的 type 取值同名，
// 但二者是两套类型：DSL 可以演进字段，IR 只在语义变化时才改（A5 L3）。
type NodeType string

const (
	NodeCapability NodeType = "capability"
	NodeAgent      NodeType = "agent"
	NodeSwitch     NodeType = "switch"
	NodeEnd        NodeType = "end"
	NodeFail       NodeType = "fail"
	NodeHumanTask  NodeType = "human_task"
	NodeWait       NodeType = "wait"
)

// BackoffKind 是重试退避策略。
type BackoffKind string

const (
	BackoffFixed       BackoffKind = "fixed"
	BackoffExponential BackoffKind = "exponential"
)

// Retry 是节点重试策略。
//
// Max 是**总尝试次数**（含首次），不是额外重试次数。Max=1 等于不重试，
// Max=0 按 1 处理。C5 §5 的 retry.max 必须按同一口径描述。
type Retry struct {
	Max     int
	Backoff BackoffKind
	Initial time.Duration
}

// Case 是 switch / on_result 的一个分支。按声明顺序求值，首个为真者胜出。
type Case struct {
	When string
	Goto string
}

// TimeoutAction 是 human_task 到期后的处置（C5 on_timeout.action）。
type TimeoutAction string

const (
	TimeoutFail     TimeoutAction = "fail"     // 节点失败，走 on_failure / 运行失败
	TimeoutReject   TimeoutAction = "reject"   // 视为拒绝，result={"approved":false,"by":"timeout"}
	TimeoutManual   TimeoutAction = "manual"   // 保留人工任务并继续等待，不自动处置
	TimeoutEscalate TimeoutAction = "escalate" // 升级给 SLA 目标，再等待一个 SLA 窗口
)

// Node 是规范化后的节点。所有表达式在此仍是字符串，由 Evaluator 求值。
type Node struct {
	ID            string
	Type          NodeType
	Next          string
	OnFailureGoto string
	Retry         Retry
	Timeout       time.Duration

	// capability
	Capability     string
	Input          []byte
	SideEffect     bool // 对应 DSL side_effect: command
	IdempotencyKey string

	// agent
	Agent        string
	OutputSchema string
	AgentBudget  AgentBudget

	// switch
	Cases   []Case
	Default string

	// fail
	Reason string

	// human_task
	Assignee      []byte        // 稳定 JSON
	FormRef       string        // DSL form
	SLADue        time.Duration // 必填：到期时长
	SLAEscalateTo []byte        // 稳定 JSON；为空表示不升级
	TimeoutAction TimeoutAction // 缺省 fail
	OnResult      []Case        // 审批结果分支，Scope.Nodes[n.ID] 可见

	// wait
	WaitFor       time.Duration // for：纯延时；与 Signal 互斥则为纯延时，否则为信号超时
	Signal        string        // signal：等待的信号名
	OnTimeoutGoto string        // wait.on_timeout.goto；为空时超时走 on_failure / 运行失败
}

// AgentBudget caps one bounded Agent activity. Values are validated at DSL
// publication and checked again by the Agent runtime against the pinned version.
type AgentBudget struct {
	MaxSteps        int
	MaxTokens       int64
	MaxCostMicroCNY int64
	Timeout         time.Duration
}

// Flow 是规范化后的流程版本，构造后只读。
type Flow struct {
	Name    string
	Version int64
	Start   string
	nodes   map[string]Node
	order   []string
}

var (
	ErrEmptyFlow     = errors.New("interpreter: 流程没有节点")
	ErrDuplicateNode = errors.New("interpreter: 节点 id 重复")
	ErrBadStart      = errors.New("interpreter: 入口节点不存在")
	ErrBadNode       = errors.New("interpreter: 节点 IR 不完整")
)

// NewFlow 构造流程 IR。它只做 IR 自身的完整性检查（id 唯一、入口存在、
// human_task 有 SLADue、wait 至少有 for 或 signal 之一），不重复 C5 的静态检查。
func NewFlow(name string, version int64, start string, nodes []Node) (*Flow, error) {
	if len(nodes) == 0 {
		return nil, ErrEmptyFlow
	}
	f := &Flow{
		Name:    name,
		Version: version,
		Start:   start,
		nodes:   make(map[string]Node, len(nodes)),
		order:   make([]string, 0, len(nodes)),
	}
	for _, n := range nodes {
		if _, dup := f.nodes[n.ID]; dup {
			return nil, fmt.Errorf("%w: %s", ErrDuplicateNode, n.ID)
		}
		if n.Retry.Max < 1 {
			n.Retry.Max = 1
		}
		switch n.Type {
		case NodeHumanTask:
			if n.SLADue <= 0 {
				return nil, fmt.Errorf("%w: human_task %s 缺少 sla.due", ErrBadNode, n.ID)
			}
			if n.TimeoutAction == "" {
				n.TimeoutAction = TimeoutFail
			}
		case NodeWait:
			if n.WaitFor <= 0 && n.Signal == "" {
				return nil, fmt.Errorf("%w: wait %s 需要 for 或 signal 之一", ErrBadNode, n.ID)
			}
		}
		f.nodes[n.ID] = n
		f.order = append(f.order, n.ID)
	}
	if _, ok := f.nodes[start]; !ok {
		return nil, fmt.Errorf("%w: %s", ErrBadStart, start)
	}
	return f, nil
}

// Node 按 id 取节点。
func (f *Flow) Node(id string) (Node, bool) {
	n, ok := f.nodes[id]
	return n, ok
}

// NodeIDs 按声明顺序返回节点 id，供调试与快照使用。
func (f *Flow) NodeIDs() []string {
	out := make([]string, len(f.order))
	copy(out, f.order)
	return out
}

// Ref 返回 "name@version" 形式的引用。
func (f *Flow) Ref() string { return fmt.Sprintf("%s@%d", f.Name, f.Version) }
