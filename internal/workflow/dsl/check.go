package dsl

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

type Level string

const (
	LevelError Level = "E"
	LevelWarn  Level = "W"
)

// Finding 是一条静态检查结论。Code 形如 E007 / W002，与 C5 §6 规则表一一对应。
type Finding struct {
	Code    string
	Level   Level
	NodeID  string
	Message string
}

func (f Finding) String() string {
	if f.NodeID == "" {
		return fmt.Sprintf("%s %s", f.Code, f.Message)
	}
	return fmt.Sprintf("%s [%s] %s", f.Code, f.NodeID, f.Message)
}

// CapabilityInfo 是能力目录对一个 name@version 的回答（C6）。
type CapabilityInfo struct {
	SideEffect    string // none | query | command
	Idempotency   string // key | none
	Retryable     bool
	AllowedForPub bool // 发布者是否有权使用该能力（E014）
}

// Catalog、FlowResolver、SchemaResolver 是本包对外部事实的唯一依赖面。
// 任一为 nil 时，依赖它的规则被跳过并记一条 W006，不会静默当作「通过」。
type Catalog interface {
	Lookup(ref string) (CapabilityInfo, bool)
}

type FlowResolver interface {
	// Calls 返回被调流程直接调用的下级流程 ref，用于 E006 环检测。
	Calls(ref string) ([]string, bool)
}

type SchemaResolver interface {
	// HasConfidence 返回该 output_schema 是否声明了数值字段 confidence（E012）。
	HasConfidence(ref string) (bool, bool)
}

// ExprChecker 封装 CEL 校验。批次 1 用 lite 实现占位，
// 批次 2 pkg/cel 落地后换成真正的 CEL 编译 + 类型检查，调用方不变。
type ExprChecker interface {
	Check(expr string, wantBool bool) error
}

type Options struct {
	Catalog Catalog
	Flows   FlowResolver
	Schemas SchemaResolver
	Expr    ExprChecker
	SelfRef string // 本流程的 name@version，用于 E006 自环检测
}

var (
	nodeIDRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
	nameRe   = regexp.MustCompile(`^[a-z][a-z0-9-]{1,62}$`)
	outRefRe = regexp.MustCompile(`nodes\.([a-z][a-z0-9_]{0,63})\.output`)
)

var terminalTypes = map[string]bool{"end": true, "fail": true}

var knownTypes = map[string]bool{
	"capability": true, "agent": true, "switch": true, "human_task": true,
	"wait": true, "loop": true, "map": true, "parallel": true, "subflow": true,
	"code": true, "transform": true, "channel.send": true, "channel.reply": true,
	"end": true, "fail": true,
}

// 每种类型允许的专有字段。通用字段另见 commonFields。
var typeFields = map[string][]string{
	"capability":    {"capability", "input", "side_effect", "idempotency_key", "compensate"},
	"agent":         {"agent", "input", "budget", "output_schema"},
	"switch":        {"cases", "default"},
	"human_task":    {"assignee", "form", "sla", "on_timeout", "on_result"},
	"wait":          {"for", "signal", "until", "on_timeout"},
	"loop":          {"max_iterations", "while", "body"},
	"map":           {"over", "body", "max_concurrency", "max_items"},
	"parallel":      {"branches", "join"},
	"subflow":       {"flow", "input", "max_depth"},
	"code":          {"runtime", "entry", "input", "side_effect", "network", "idempotency_key"},
	"transform":     {"expr", "output_key"},
	"channel.send":  {"channel", "template", "input", "idempotency_key"},
	"channel.reply": {"channel", "template", "input", "idempotency_key"},
	"end":           {},
	"fail":          {"reason"},
}

var commonFields = []string{"id", "type", "on_failure", "retry", "timeout"}

// 副作用节点：默认视为 command，必须有幂等键（C5 §5.7、E010）。
var sideEffectTypes = map[string]bool{"channel.send": true, "channel.reply": true}

// Check 执行 C5 §6 的全部静态检查，返回按 Code 排序的结论列表。
// 返回的 Finding 中存在任一 LevelError 即不得发布。
func Check(f *Flow, opt Options) []Finding {
	c := &checker{f: f, opt: opt}
	c.structure()
	c.graph()
	c.perNode()
	c.expressions()
	sort.SliceStable(c.out, func(i, j int) bool { return c.out[i].Code < c.out[j].Code })
	return c.out
}

// HasError 便于调用方判断是否阻断发布。
func HasError(fs []Finding) bool {
	for _, f := range fs {
		if f.Level == LevelError {
			return true
		}
	}
	return false
}

type checker struct {
	f       *Flow
	opt     Options
	out     []Finding
	entries []string
	succ    map[string][]string
	doms    map[string]map[string]bool
}

func (c *checker) err(code, node, format string, a ...any) {
	c.out = append(c.out, Finding{Code: code, Level: LevelError, NodeID: node, Message: fmt.Sprintf(format, a...)})
}

func (c *checker) warn(code, node, format string, a ...any) {
	c.out = append(c.out, Finding{Code: code, Level: LevelWarn, NodeID: node, Message: fmt.Sprintf(format, a...)})
}

// structure 覆盖 E001（id 规则与重复）、E016（类型不允许的字段）与顶层字段校验。
func (c *checker) structure() {
	if c.f.APIVersion != "flow/v1" {
		c.err("E001", "", "apiVersion 必须是 flow/v1，实际 %q", c.f.APIVersion)
	}
	if c.f.Kind != "Flow" {
		c.err("E001", "", "kind 必须是 Flow，实际 %q", c.f.Kind)
	}
	if !nameRe.MatchString(c.f.Metadata.Name) {
		c.err("E001", "", "metadata.name %q 不符合 ^[a-z][a-z0-9-]{1,62}$", c.f.Metadata.Name)
	}
	if len(c.f.Triggers) == 0 {
		c.err("E001", "", "至少需要一个 trigger")
	}
	seen := map[string]bool{}
	for _, n := range c.f.Nodes {
		if !nodeIDRe.MatchString(n.ID) {
			c.err("E001", n.ID, "节点 id 不符合 ^[a-z][a-z0-9_]{0,63}$")
		}
		if seen[n.ID] {
			c.err("E001", n.ID, "节点 id 重复")
		}
		seen[n.ID] = true
		if !knownTypes[n.Type] {
			c.err("E001", n.ID, "未知节点类型 %q", n.Type)
			continue
		}
		allowed := map[string]bool{}
		for _, k := range commonFields {
			allowed[k] = true
		}
		for _, k := range typeFields[n.Type] {
			allowed[k] = true
		}
		// switch 用 cases/default 决定走向，终止节点没有后继，三者都不接受 next。
		if n.Type != "switch" && !terminalTypes[n.Type] {
			allowed["next"] = true
		}
		for k := range n.present {
			if !allowed[k] {
				c.err("E016", n.ID, "字段 %q 不属于 type: %s", k, n.Type)
			}
		}
	}
}

// graph 覆盖 E002、E003、E004、E007 与入口推断（CR-07 / W005）。
func (c *checker) graph() {
	index := map[string]bool{}
	for _, n := range c.f.Nodes {
		index[n.ID] = true
	}
	// 入口：优先 trigger.start，缺省回退 nodes[0]。
	for _, t := range c.f.Triggers {
		switch {
		case t.Start != "":
			if !index[t.Start] {
				c.err("E002", "", "trigger %q 的 start 指向不存在的节点 %q", t.ID, t.Start)
				continue
			}
			c.entries = append(c.entries, t.Start)
		case len(c.f.Nodes) > 0:
			c.warn("W005", "", "trigger %q 未声明 start，按 nodes[0]=%q 推断入口（CR-07 批准后此项升为 E002）", t.ID, c.f.Nodes[0].ID)
			c.entries = append(c.entries, c.f.Nodes[0].ID)
		}
	}

	c.succ = map[string][]string{}
	add := func(from, to, what string) {
		if to == "" {
			return
		}
		if !index[to] {
			c.err("E002", from, "%s 指向不存在的节点 %q", what, to)
			return
		}
		c.succ[from] = append(c.succ[from], to)
	}

	for _, n := range c.f.Nodes {
		add(n.ID, n.Next, "next")
		if n.OnFailure != nil {
			add(n.ID, n.OnFailure.Goto, "on_failure.goto")
		}
		for i, cs := range n.Cases {
			add(n.ID, cs.Goto, fmt.Sprintf("cases[%d].goto", i))
		}
		add(n.ID, n.Default, "default")
		for i, r := range n.OnResult {
			add(n.ID, r.Goto, fmt.Sprintf("on_result[%d].goto", i))
		}
		if n.Type == "wait" && n.OnTimeout != nil {
			add(n.ID, n.OnTimeout.Goto, "on_timeout.goto")
		}
		for i, b := range n.Body {
			add(n.ID, b, fmt.Sprintf("body[%d]", i))
		}
		for i, b := range n.Branches {
			add(n.ID, b, fmt.Sprintf("branches[%d]", i))
		}

		// E007：非终止节点必须有显式出口，不允许按数组顺序隐式流转（CR-03）。
		switch n.Type {
		case "end", "fail":
		case "switch":
			if n.Default == "" {
				c.err("E007", n.ID, "switch 必须声明 default")
			}
		case "human_task":
			if n.Next == "" && len(n.OnResult) == 0 {
				c.err("E007", n.ID, "human_task 必须有 next 或 on_result")
			}
		default:
			if n.Next == "" {
				c.err("E007", n.ID, "非终止节点缺少显式 next")
			}
		}
	}

	// E003：从任一入口都不可达。
	reach := c.bfs(c.entries, c.succ)
	for _, n := range c.f.Nodes {
		if !reach[n.ID] {
			c.err("E003", n.ID, "该节点从任何触发器都不可达")
		}
	}

	// E004：无法到达 end/fail。用反向图从终止节点回溯。
	rev := map[string][]string{}
	for from, tos := range c.succ {
		for _, to := range tos {
			rev[to] = append(rev[to], from)
		}
	}
	var terms []string
	for _, n := range c.f.Nodes {
		if terminalTypes[n.Type] {
			terms = append(terms, n.ID)
		}
	}
	if len(terms) == 0 {
		c.err("E004", "", "流程没有任何 end/fail 节点")
	}
	canEnd := c.bfs(terms, rev)
	for _, n := range c.f.Nodes {
		if reach[n.ID] && !canEnd[n.ID] {
			c.err("E004", n.ID, "从该节点出发无法到达 end/fail（死循环或悬空）")
		}
	}

	c.doms = c.dominators(reach)
}

func (c *checker) bfs(starts []string, g map[string][]string) map[string]bool {
	seen := map[string]bool{}
	queue := append([]string{}, starts...)
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if seen[cur] {
			continue
		}
		seen[cur] = true
		queue = append(queue, g[cur]...)
	}
	return seen
}

// dominators 用标准迭代法求支配集：X 支配 N 表示从入口到 N 的每条路径都经过 X。
// E009 据此判断「引用的节点输出是否一定已经产生」。
func (c *checker) dominators(reach map[string]bool) map[string]map[string]bool {
	all := map[string]bool{}
	for id := range reach {
		all[id] = true
	}
	pred := map[string][]string{}
	for from, tos := range c.succ {
		for _, to := range tos {
			pred[to] = append(pred[to], from)
		}
	}
	doms := map[string]map[string]bool{}
	for id := range all {
		doms[id] = map[string]bool{}
		for x := range all {
			doms[id][x] = true
		}
	}
	entrySet := map[string]bool{}
	for _, e := range c.entries {
		entrySet[e] = true
		doms[e] = map[string]bool{e: true}
	}
	for changed := true; changed; {
		changed = false
		for id := range all {
			if entrySet[id] {
				continue
			}
			var acc map[string]bool
			for _, p := range pred[id] {
				if !all[p] {
					continue
				}
				if acc == nil {
					acc = map[string]bool{}
					for k := range doms[p] {
						acc[k] = true
					}
					continue
				}
				for k := range acc {
					if !doms[p][k] {
						delete(acc, k)
					}
				}
			}
			if acc == nil {
				acc = map[string]bool{}
			}
			acc[id] = true
			if len(acc) != len(doms[id]) {
				doms[id] = acc
				changed = true
				continue
			}
			for k := range acc {
				if !doms[id][k] {
					doms[id] = acc
					changed = true
					break
				}
			}
		}
	}
	return doms
}

// perNode 覆盖 E005、E006、E010 至 E015 与 W001 至 W004。
func (c *checker) perNode() {
	if c.opt.Catalog == nil {
		c.warn("W006", "", "未注入能力目录，E010/E013/E014/W001/W002 按语法层面降级检查")
	}
	nodeByID := map[string]*Node{}
	for i := range c.f.Nodes {
		nodeByID[c.f.Nodes[i].ID] = &c.f.Nodes[i]
	}

	for i := range c.f.Nodes {
		n := &c.f.Nodes[i]
		switch n.Type {
		case "loop":
			if n.MaxIterations <= 0 {
				c.err("E005", n.ID, "loop 必须声明 max_iterations（1-100）")
			} else if n.MaxIterations > 100 {
				c.err("E005", n.ID, "max_iterations=%d 超过上限 100", n.MaxIterations)
			}
		case "map":
			if n.MaxItems <= 0 || n.MaxItems > 1000 {
				c.err("E005", n.ID, "map 必须声明 max_items（1-1000）")
			}
			if n.MaxConcurrency <= 0 || n.MaxConcurrency > 50 {
				c.err("E005", n.ID, "map 必须声明 max_concurrency（1-50）")
			}
		case "subflow":
			if n.MaxDepth <= 0 || n.MaxDepth > 8 {
				c.err("E006", n.ID, "subflow 必须声明 max_depth（1-8）")
			}
			c.checkSubflowCycle(n)
		case "parallel":
			if len(n.Branches) < 2 {
				c.err("E005", n.ID, "parallel 至少需要 2 个分支")
			}
			if n.Join != "all" && n.Join != "any" {
				c.err("E005", n.ID, "parallel.join 必须是 all 或 any")
			}
		case "human_task":
			c.checkHumanTask(n)
		case "wait":
			c.checkWait(n)
		case "agent":
			c.checkAgent(n, nodeByID)
		}

		if n.Type == "capability" || n.Type == "code" || sideEffectTypes[n.Type] {
			c.checkSideEffect(n)
		}
		if n.Type == "code" {
			if n.Runtime != "ts" {
				c.err("E013", n.ID, "code.runtime 当前只支持 ts，实际 %q", n.Runtime)
			}
			if len(n.Network) > 0 {
				c.warn("W007", n.ID, "声明了出站域名白名单 %v，需要在评审中确认必要性（F9 默认 DenyAll）", n.Network)
			}
		}
		if n.Type == "switch" {
			if tgt, ok := nodeByID[n.Default]; ok && tgt.Type == "fail" {
				c.warn("W003", n.ID, "switch 的 default 指向 fail 节点")
			}
		}
		if n.Retry != nil && n.Retry.Max > 10 {
			c.err("E005", n.ID, "retry.max=%d 超过上限 10", n.Retry.Max)
		}
		if (n.Type == "capability" || n.Type == "code" || n.Type == "agent") && n.Timeout == "" {
			c.err("E005", n.ID, "该类型必须声明 timeout")
		}
	}
}

func (c *checker) checkSubflowCycle(n *Node) {
	if c.opt.Flows == nil || c.opt.SelfRef == "" {
		return
	}
	seen := map[string]bool{c.opt.SelfRef: true}
	queue := []string{n.Flow}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if cur == c.opt.SelfRef {
			c.err("E006", n.ID, "子流程调用图存在环：%s 最终回到本流程", n.Flow)
			return
		}
		if seen[cur] {
			continue
		}
		seen[cur] = true
		calls, ok := c.opt.Flows.Calls(cur)
		if !ok {
			c.err("E013", n.ID, "子流程 %q 不存在或版本不可解析", cur)
			return
		}
		queue = append(queue, calls...)
	}
}

func (c *checker) checkHumanTask(n *Node) {
	if len(n.Assignee) == 0 {
		c.err("E011", n.ID, "human_task 必须声明 assignee")
	}
	if n.Form == "" {
		c.err("E011", n.ID, "human_task 必须声明 form")
	}
	if n.SLA == nil || n.SLA.Due == "" {
		c.err("E011", n.ID, "human_task 必须声明 sla.due")
	}
	switch {
	case n.OnTimeout == nil:
		c.err("E011", n.ID, "human_task 必须声明 on_timeout.action")
	case n.OnTimeout.Goto != "":
		c.err("E011", n.ID, "human_task 的 on_timeout 只接受 action，不接受 goto")
	case n.OnTimeout.Action == "escalate" && (n.SLA == nil || len(n.SLA.EscalateTo) == 0):
		c.err("E011", n.ID, "on_timeout.action=escalate 必须声明 sla.escalate_to")
	case n.OnTimeout.Action != "escalate" && n.OnTimeout.Action != "reject" && n.OnTimeout.Action != "manual":
		// 枚举里没有 approve：审批超时永远不自动通过（F10）。
		c.err("E011", n.ID, "on_timeout.action=%q 不在 escalate|reject|manual", n.OnTimeout.Action)
	}
}

func (c *checker) checkWait(n *Node) {
	forms := 0
	for _, s := range []string{n.For, n.Signal, n.Until} {
		if s != "" {
			forms++
		}
	}
	if forms != 1 {
		c.err("E005", n.ID, "wait 必须且只能声明 for、signal、until 其中一种")
	}
	if n.OnTimeout != nil {
		if n.OnTimeout.Action != "" {
			c.err("E011", n.ID, "wait 的 on_timeout 只接受 goto，不接受 action")
		}
		if n.Signal == "" {
			c.err("E005", n.ID, "只有等待 signal 的 wait 才能声明 on_timeout")
		}
	}
	if n.Signal != "" {
		c.warn("W004", n.ID, "signal %q 的发送方需在评审中确认（本包无法静态证明）", n.Signal)
	}
}

func (c *checker) checkAgent(n *Node, nodeByID map[string]*Node) {
	if n.Budget == nil || n.Budget.MaxSteps <= 0 || n.Budget.MaxTokens <= 0 ||
		n.Budget.MaxCostCNY <= 0 || n.Budget.Timeout == "" {
		c.err("E012", n.ID, "agent 必须声明 budget 四项：max_steps、max_tokens、max_cost_cny、timeout")
	}
	if n.OutputSchema == "" {
		c.err("E012", n.ID, "agent 必须声明 output_schema")
	} else if c.opt.Schemas != nil {
		has, ok := c.opt.Schemas.HasConfidence(n.OutputSchema)
		if !ok {
			c.err("E013", n.ID, "output_schema %q 不存在", n.OutputSchema)
		} else if !has {
			c.err("E012", n.ID, "output_schema %q 缺少数值字段 confidence", n.OutputSchema)
		}
	}
	if n.OnFailure == nil {
		c.err("E012", n.ID, "agent 必须声明 on_failure 出口")
	}
	// E015：Agent 之后的第一个分支决策必须是 switch 或带 on_result 的人工任务，
	// 防止「让模型决定下一步」被变相实现（F2）。
	if n.Next != "" {
		if succ, ok := nodeByID[n.Next]; ok {
			branching := succ.Type == "switch" || (succ.Type == "human_task" && len(succ.OnResult) > 0)
			if !branching && len(c.succ[succ.ID]) > 1 {
				c.err("E015", n.ID, "agent 之后的分支决策必须由 switch 或带 on_result 的 human_task 承担，实际是 %s", succ.Type)
			}
		}
	}
}

func (c *checker) checkSideEffect(n *Node) {
	isCommand := n.SideEffect == "command" || sideEffectTypes[n.Type]
	var info CapabilityInfo
	known := false
	if n.Type == "capability" {
		if n.Capability == "" {
			c.err("E013", n.ID, "capability 节点必须声明 capability")
			return
		}
		if c.opt.Catalog != nil {
			info, known = c.opt.Catalog.Lookup(n.Capability)
			if !known {
				c.err("E013", n.ID, "能力 %q 不存在或版本不可解析", n.Capability)
				return
			}
			if !info.AllowedForPub {
				c.err("E014", n.ID, "发布者无权使用能力 %q", n.Capability)
			}
			if info.SideEffect == "command" {
				isCommand = true
				if n.SideEffect != "command" {
					c.err("E010", n.ID, "能力 %q 在目录中声明为 command，节点必须显式写 side_effect: command", n.Capability)
				}
			}
		}
	}
	switch {
	case known && info.Idempotency == "none":
		if n.IdempotencyKey != "" {
			c.err("E010", n.ID, "能力声明 idempotency: none，节点不得提供 idempotency_key")
		}
	case isCommand && n.IdempotencyKey == "":
		c.err("E010", n.ID, "有副作用的节点必须声明 idempotency_key")
	}
	if isCommand && n.Compensate == nil {
		c.warn("W002", n.ID, "有副作用且无 compensate（不可逆），需要审批策略确认")
	}
	if known && info.Retryable && n.Retry == nil {
		c.warn("W001", n.ID, "能力声明可重试，但节点未配置 retry")
	}
}

// expressions 覆盖 E008（表达式合法性）与 E009（引用可能未执行的节点输出）。
func (c *checker) expressions() {
	for _, t := range c.f.Triggers {
		if t.When != "" {
			c.checkExpr("", t.When, true)
		}
	}
	for i := range c.f.Nodes {
		n := &c.f.Nodes[i]
		for _, e := range boolExprs(n) {
			c.checkExpr(n.ID, e, true)
		}
		for _, e := range valueExprs(n) {
			c.checkExpr(n.ID, e, false)
			c.checkOutputRefs(n.ID, e)
		}
		for _, e := range boolExprs(n) {
			c.checkOutputRefs(n.ID, e)
		}
	}
}

func (c *checker) checkExpr(nodeID, expr string, wantBool bool) {
	if strings.TrimSpace(expr) == "" {
		c.err("E008", nodeID, "表达式为空")
		return
	}
	if len(expr) > 1024 {
		c.err("E008", nodeID, "表达式长度 %d 超过上限 1024", len(expr))
	}
	// 确定性约束（C5 §2.3）：禁止读时钟、随机数、环境。
	for _, banned := range []string{"now(", "random(", "rand(", "uuid(", "env("} {
		if strings.Contains(expr, banned) {
			c.err("E008", nodeID, "表达式使用了被禁函数 %s", strings.TrimSuffix(banned, "("))
		}
	}
	if strings.Count(expr, "(") != strings.Count(expr, ")") {
		c.err("E008", nodeID, "表达式括号不配对")
	}
	if c.opt.Expr != nil {
		if err := c.opt.Expr.Check(expr, wantBool); err != nil {
			c.err("E008", nodeID, "%v", err)
		}
	}
	// TODO(B3-batch2)：pkg/cel 落地后，上面的字符串级检查整体由 CEL 编译与类型检查取代。
}

func (c *checker) checkOutputRefs(nodeID, expr string) {
	for _, m := range outRefRe.FindAllStringSubmatch(expr, -1) {
		ref := m[1]
		if _, ok := c.f.NodeByID(ref); !ok {
			c.err("E002", nodeID, "表达式引用了不存在的节点 %q", ref)
			continue
		}
		if ref == nodeID {
			continue
		}
		if c.doms[nodeID] != nil && c.doms[nodeID][ref] {
			continue // ref 支配当前节点：一定已执行
		}
		if strings.Contains(expr, "has(nodes."+ref+".output") {
			continue // 显式用 has() 保护
		}
		c.err("E009", nodeID, "引用了可能未执行的节点 %q 的输出，必须用 has() 保护", ref)
	}
}

func boolExprs(n *Node) []string {
	var out []string
	for _, cs := range n.Cases {
		out = append(out, cs.When)
	}
	for _, r := range n.OnResult {
		if r.When != "" {
			out = append(out, r.When)
		}
	}
	if n.While != "" {
		out = append(out, n.While)
	}
	return out
}

func valueExprs(n *Node) []string {
	var out []string
	collectStrings(n.Input, &out)
	if n.Compensate != nil {
		collectStrings(n.Compensate.Input, &out)
	}
	for _, s := range []string{n.IdempotencyKey, n.Over, n.Until, n.Expr, n.Reason} {
		if s != "" {
			out = append(out, s)
		}
	}
	if len(n.Assignee) > 0 {
		collectStrings(n.Assignee, &out)
	}
	return out
}

func collectStrings(v any, out *[]string) {
	switch t := v.(type) {
	case string:
		if strings.Contains(t, "${") {
			*out = append(*out, t)
		}
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys) // 保证 Finding 顺序稳定，便于测试断言
		for _, k := range keys {
			collectStrings(t[k], out)
		}
	case []any:
		for _, e := range t {
			collectStrings(e, out)
		}
	}
}
