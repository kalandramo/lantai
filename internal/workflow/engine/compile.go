package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/kalandramo/lantai/internal/workflow/dsl"
	"github.com/kalandramo/lantai/internal/workflow/interpreter"
)

// 本文件是 DSL 到解释器 IR 的唯一转换点（CR-11）。
//
// 职责边界：
//   - interpreter 不认识 dsl，只认识自己的规范化 Flow IR；
//   - dsl 不认识 interpreter，只做发布前静态检查；
//   - 两者的粘合只在 engine，且只有本文件。
//
// 本段只转换 interpreter 已实现的四种节点（capability/switch/end/fail）。
// 其余 DSL 节点类型会在 Compile 时返回 ErrUnsupportedNodeType，而不是被
// 静默丢弃——宁可发布失败，也不要运行期遇到不认识的节点。
//
// 前置假设：传入的 *dsl.Flow 已通过 dsl.Check 且无 LevelError。Compile 不
// 重复图可达性、表达式等检查，只做「IR 构造必须成立」的最小防御（类型已实现、
// duration 可解析）。

var (
	// ErrUnsupportedNodeType 表示该 DSL 节点类型本批次尚未在 interpreter 实现。
	ErrUnsupportedNodeType = errors.New("engine: 节点类型尚未在解释器实现")
	// ErrNoEntry 表示无法确定入口节点（既无 trigger.start 也无节点）。
	ErrNoEntry = errors.New("engine: 无法确定入口节点")
	// ErrBadDuration 表示 duration 字符串不符合 DSL 文法。
	ErrBadDuration = errors.New("engine: duration 格式非法")
	// ErrBadNodeSpec 表示节点缺少该类型必需的字段（发布期 E 规则应已拦截，这里是最后防线）。
	ErrBadNodeSpec = errors.New("engine: 节点缺少必需字段")
)

// Compile 把一个已通过发布检查的 DSL 流程编译成解释器 IR。
//
// version 是发布计数（cp.flow_versions.version），不是 metadata.version：
// 运行期一切以发布版本为准。入口节点按 DSL 语义解析：优先第一个声明了
// start 的 trigger，否则回退 nodes[0]（与 dsl 的 W005 回退一致）。
//
// 多 trigger 且各自 start 不同的流程，应改用 CompileWithStart 显式指定，
// 因为一个 IR 只承载一个入口。
func Compile(f *dsl.Flow, version int64) (*interpreter.Flow, error) {
	start, err := resolveStart(f)
	if err != nil {
		return nil, err
	}
	return CompileWithStart(f, version, start)
}

// CompileWithStart 与 Compile 相同，但显式指定入口节点。
func CompileWithStart(f *dsl.Flow, version int64, start string) (*interpreter.Flow, error) {
	if f == nil {
		return nil, fmt.Errorf("engine: flow 为 nil")
	}
	nodes := make([]interpreter.Node, 0, len(f.Nodes))
	for i := range f.Nodes {
		n, err := compileNode(&f.Nodes[i])
		if err != nil {
			return nil, err
		}
		nodes = append(nodes, n)
	}
	return interpreter.NewFlow(f.Metadata.Name, version, start, nodes)
}

// resolveStart 复刻 DSL 的入口解析：首个带 start 的 trigger 胜出，否则 nodes[0]。
func resolveStart(f *dsl.Flow) (string, error) {
	if f == nil {
		return "", ErrNoEntry
	}
	for _, t := range f.Triggers {
		if t.Start != "" {
			return t.Start, nil
		}
	}
	if len(f.Nodes) > 0 {
		return f.Nodes[0].ID, nil
	}
	return "", ErrNoEntry
}

func compileNode(n *dsl.Node) (interpreter.Node, error) {
	timeout, err := parseDuration(n.Timeout)
	if err != nil {
		return interpreter.Node{}, fmt.Errorf("节点 %s 的 timeout: %w", n.ID, err)
	}
	retry, err := compileRetry(n.Retry)
	if err != nil {
		return interpreter.Node{}, fmt.Errorf("节点 %s 的 retry: %w", n.ID, err)
	}

	out := interpreter.Node{
		ID:            n.ID,
		Next:          n.Next,
		OnFailureGoto: gotoTarget(n.OnFailure),
		Retry:         retry,
		Timeout:       timeout,
	}

	switch n.Type {
	case "capability":
		input, err := compileInput(n.Input)
		if err != nil {
			return interpreter.Node{}, fmt.Errorf("节点 %s 的 input: %w", n.ID, err)
		}
		out.Type = interpreter.NodeCapability
		out.Capability = n.Capability
		out.Input = input
		out.SideEffect = n.SideEffect == "command"
		out.IdempotencyKey = n.IdempotencyKey

	case "agent":
		if _, _, err := parseAgentReference(n.Agent); err != nil {
			return interpreter.Node{}, fmt.Errorf("%w: agent %s 的引用非法", ErrBadNodeSpec, n.ID)
		}
		input, err := compileInput(n.Input)
		if err != nil {
			return interpreter.Node{}, fmt.Errorf("节点 %s 的 input: %w", n.ID, err)
		}
		if n.Agent == "" || n.Budget == nil || n.Budget.MaxSteps < 1 || n.Budget.MaxSteps > 100 || n.Budget.MaxTokens < 1 || n.Budget.MaxCostCNY <= 0 {
			return interpreter.Node{}, fmt.Errorf("%w: agent %s 缺少引用或有效预算", ErrBadNodeSpec, n.ID)
		}
		budgetTimeout, err := parseDuration(n.Budget.Timeout)
		if err != nil || budgetTimeout <= 0 {
			return interpreter.Node{}, fmt.Errorf("节点 %s 的 budget.timeout: %w", n.ID, errOr(err, ErrBadDuration))
		}
		maxCostMicroCNY, err := costCNYToMicro(n.Budget.MaxCostCNY)
		if err != nil {
			return interpreter.Node{}, fmt.Errorf("节点 %s 的 budget.max_cost_cny: %w", n.ID, err)
		}
		out.Type = interpreter.NodeAgent
		out.Agent = n.Agent
		out.Input = input
		out.OutputSchema = n.OutputSchema
		out.AgentBudget = interpreter.AgentBudget{MaxSteps: n.Budget.MaxSteps, MaxTokens: int64(n.Budget.MaxTokens), MaxCostMicroCNY: maxCostMicroCNY, Timeout: budgetTimeout}

	case "switch":
		out.Type = interpreter.NodeSwitch
		out.Default = n.Default
		out.Cases = make([]interpreter.Case, 0, len(n.Cases))
		for _, c := range n.Cases {
			out.Cases = append(out.Cases, interpreter.Case{When: c.When, Goto: c.Goto})
		}

	case "end":
		out.Type = interpreter.NodeEnd

	case "fail":
		out.Type = interpreter.NodeFail
		out.Reason = n.Reason

	case "human_task":
		assignee, err := compileInput(n.Assignee)
		if err != nil {
			return interpreter.Node{}, fmt.Errorf("节点 %s 的 assignee: %w", n.ID, err)
		}
		if n.SLA == nil {
			return interpreter.Node{}, fmt.Errorf("%w: human_task %s 缺少 sla", ErrBadNodeSpec, n.ID)
		}
		due, err := parseDuration(n.SLA.Due)
		if err != nil || due <= 0 {
			return interpreter.Node{}, fmt.Errorf("节点 %s 的 sla.due: %w", n.ID, errOr(err, ErrBadDuration))
		}
		escalateTo, err := compileInput(n.SLA.EscalateTo)
		if err != nil {
			return interpreter.Node{}, fmt.Errorf("节点 %s 的 sla.escalate_to: %w", n.ID, err)
		}
		action, err := compileTimeoutAction(n.OnTimeout)
		if err != nil {
			return interpreter.Node{}, fmt.Errorf("节点 %s 的 on_timeout: %w", n.ID, err)
		}
		out.Type = interpreter.NodeHumanTask
		out.Assignee = assignee
		out.FormRef = n.Form
		out.SLADue = due
		out.SLAEscalateTo = escalateTo
		out.TimeoutAction = action
		out.OnResult = make([]interpreter.Case, 0, len(n.OnResult))
		for _, c := range n.OnResult {
			out.OnResult = append(out.OnResult, interpreter.Case{When: c.When, Goto: c.Goto})
		}

	case "wait":
		if n.Until != "" {
			// until 需要信号到达后复评 CEL 条件，批次 3 接 cel-go 后实现（CR-15）。
			return interpreter.Node{}, fmt.Errorf("%w: wait %s 的 until 尚未实现", ErrUnsupportedNodeType, n.ID)
		}
		waitFor, err := parseDuration(n.For)
		if err != nil {
			return interpreter.Node{}, fmt.Errorf("节点 %s 的 for: %w", n.ID, err)
		}
		out.Type = interpreter.NodeWait
		out.WaitFor = waitFor
		out.Signal = n.Signal
		if n.OnTimeout != nil {
			out.OnTimeoutGoto = n.OnTimeout.Goto
		}

	default:
		return interpreter.Node{}, fmt.Errorf("%w: 节点 %s 类型 %q", ErrUnsupportedNodeType, n.ID, n.Type)
	}
	return out, nil
}

func costCNYToMicro(costCNY float64) (int64, error) {
	if costCNY <= 0 || math.IsNaN(costCNY) || math.IsInf(costCNY, 0) || costCNY >= float64(math.MaxInt64)/1_000_000 {
		return 0, ErrBadNodeSpec
	}
	micro := math.Ceil(costCNY * 1_000_000)
	if micro < 1 || micro >= float64(math.MaxInt64) {
		return 0, ErrBadNodeSpec
	}
	return int64(micro), nil
}

func parseAgentReference(ref string) (string, int64, error) {
	name, versionText, ok := strings.Cut(ref, "@")
	if !ok || strings.TrimSpace(name) != name || name == "" || versionText == "" || strings.Contains(versionText, "@") {
		return "", 0, ErrBadNodeSpec
	}
	version, err := strconv.ParseInt(versionText, 10, 64)
	if err != nil || version < 1 {
		return "", 0, ErrBadNodeSpec
	}
	return name, version, nil
}

func compileRetry(r *dsl.Retry) (interpreter.Retry, error) {
	if r == nil {
		return interpreter.Retry{}, nil
	}

	initial, err := parseDuration(r.Initial)
	if err != nil {
		return interpreter.Retry{}, fmt.Errorf("initial: %w", err)
	}

	backoff := interpreter.BackoffFixed
	switch r.Backoff {
	case "", "fixed":
		// 默认使用 fixed，无需重新赋值。
	case "exponential":
		backoff = interpreter.BackoffExponential
	default:
		return interpreter.Retry{}, fmt.Errorf("未知 backoff %q", r.Backoff)
	}

	return interpreter.Retry{
		Max:     r.Max,
		Backoff: backoff,
		Initial: initial,
	}, nil
}

// compileInput 把 DSL 的 map[string]any 序列化为稳定 JSON 字节。
// json.Marshal 对 map 按键排序，保证同一输入编译结果一致。
func compileInput(in map[string]any) ([]byte, error) {
	if len(in) == 0 {
		return nil, nil
	}
	return json.Marshal(in)
}

func gotoTarget(g *dsl.Goto) string {
	if g == nil {
		return ""
	}
	return g.Goto
}

// parseDuration 解析 DSL duration 文法 ^[0-9]+(ms|s|m|h|d)$。
// Go 的 time.ParseDuration 不支持 d（天），这里单独处理；其余单位交给标准库。
// 空串返回 0（表示未声明），由调用方按「无 timeout / 无退避」处理。
func parseDuration(s string) (time.Duration, error) {
	if s == "" {
		return 0, nil
	}
	if num, ok := strings.CutSuffix(s, "d"); ok {
		days, err := strconv.Atoi(num)
		if err != nil || days < 0 {
			return 0, fmt.Errorf("%w: %q", ErrBadDuration, s)
		}
		return time.Duration(days) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("%w: %q", ErrBadDuration, s)
	}
	return d, nil
}

func compileTimeoutAction(ot *dsl.OnTimeout) (interpreter.TimeoutAction, error) {
	if ot == nil || ot.Action == "" {
		return interpreter.TimeoutFail, nil
	}
	switch ot.Action {
	case "fail":
		return interpreter.TimeoutFail, nil
	case "reject":
		return interpreter.TimeoutReject, nil
	case "manual":
		return interpreter.TimeoutManual, nil
	case "escalate":
		return interpreter.TimeoutEscalate, nil
	default:
		return "", fmt.Errorf("未知 action %q", ot.Action)
	}
}

func errOr(err, fallback error) error {
	if err != nil {
		return err
	}
	return fallback
}
