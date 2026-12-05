// Package dsl 工作流 DSL 的解析与发布前静态检查（C5）。
//
// 本包是纯函数包：不读文件系统、不访问网络、不读系统时钟。
// 外部事实（能力目录、子流程定义）一律通过 Options 里的接口注入。
package dsl

import "gopkg.in/yaml.v3"

type Metadata struct {
	Name    string `yaml:"name" json:"name"`
	Version int    `yaml:"version" json:"version"`
}

type Trigger struct {
	ID      string `yaml:"id" json:"id"`
	Type    string `yaml:"type" json:"type"`
	Channel string `yaml:"channel" json:"channel"`
	When    string `yaml:"when" json:"when"`
	Cron    string `yaml:"cron" json:"cron"`
	// Start 是入口节点 id（CR-07）。缺省时检查器回退到 nodes[0] 并报 W005。
	Start string `yaml:"start" json:"start"`
}

type Goto struct {
	Goto string `yaml:"goto" json:"goto"`
}

type Retry struct {
	Max     int    `yaml:"max" json:"max"`
	Backoff string `yaml:"backoff" json:"backoff"`
	Initial string `yaml:"initial" json:"initial"`
}

type Compensate struct {
	Capability string         `yaml:"capability" json:"capability"`
	Input      map[string]any `yaml:"input" json:"input"`
}

type Budget struct {
	MaxSteps   int     `yaml:"max_steps" json:"max_steps"`
	MaxTokens  int     `yaml:"max_tokens" json:"max_tokens"`
	MaxCostCNY float64 `yaml:"max_cost_cny" json:"max_cost_cny"`
	Timeout    string  `yaml:"timeout" json:"timeout"`
}

type Case struct {
	When string `yaml:"when" json:"when"`
	Goto string `yaml:"goto" json:"goto"`
}

type SLA struct {
	Due        string         `yaml:"due" json:"due"`
	EscalateTo map[string]any `yaml:"escalate_to" json:"escalate_to"`
}

// OnTimeout 在 human_task 上用 Action，在 wait 上用 Goto，二者互斥（E011）。
type OnTimeout struct {
	Action string `yaml:"action" json:"action"`
	Goto   string `yaml:"goto" json:"goto"`
}

type Node struct {
	ID        string `yaml:"id" json:"id"`
	Type      string `yaml:"type" json:"type"`
	Next      string `yaml:"next" json:"next"`
	OnFailure *Goto  `yaml:"on_failure" json:"on_failure"`
	Retry     *Retry `yaml:"retry" json:"retry"`
	Timeout   string `yaml:"timeout" json:"timeout"`

	Capability     string         `yaml:"capability" json:"capability"`
	Input          map[string]any `yaml:"input" json:"input"`
	SideEffect     string         `yaml:"side_effect" json:"side_effect"`
	IdempotencyKey string         `yaml:"idempotency_key" json:"idempotency_key"`
	Compensate     *Compensate    `yaml:"compensate" json:"compensate"`

	Agent        string  `yaml:"agent" json:"agent"`
	Budget       *Budget `yaml:"budget" json:"budget"`
	OutputSchema string  `yaml:"output_schema" json:"output_schema"`

	Cases   []Case `yaml:"cases" json:"cases"`
	Default string `yaml:"default" json:"default"`

	Assignee  map[string]any `yaml:"assignee" json:"assignee"`
	Form      string         `yaml:"form" json:"form"`
	SLA       *SLA           `yaml:"sla" json:"sla"`
	OnTimeout *OnTimeout     `yaml:"on_timeout" json:"on_timeout"`
	OnResult  []Case         `yaml:"on_result" json:"on_result"`

	For    string `yaml:"for" json:"for"`
	Signal string `yaml:"signal" json:"signal"`
	Until  string `yaml:"until" json:"until"`

	MaxIterations int      `yaml:"max_iterations" json:"max_iterations"`
	While         string   `yaml:"while" json:"while"`
	Body          []string `yaml:"body" json:"body"`

	Over           string `yaml:"over" json:"over"`
	MaxConcurrency int    `yaml:"max_concurrency" json:"max_concurrency"`
	MaxItems       int    `yaml:"max_items" json:"max_items"`

	Branches []string `yaml:"branches" json:"branches"`
	Join     string   `yaml:"join" json:"join"`

	Flow     string `yaml:"flow" json:"flow"`
	MaxDepth int    `yaml:"max_depth" json:"max_depth"`

	Runtime string   `yaml:"runtime" json:"runtime"`
	Entry   string   `yaml:"entry" json:"entry"`
	Network []string `yaml:"network" json:"network"`

	Expr      string `yaml:"expr" json:"expr"`
	OutputKey string `yaml:"output_key" json:"output_key"`

	Channel  string `yaml:"channel" json:"channel"`
	Template string `yaml:"template" json:"template"`

	Reason string `yaml:"reason" json:"reason"`

	// present 记录源文件里实际出现过的字段名，供 E016 判定「该类型不允许的字段」。
	present map[string]struct{}
}

// Has 返回该字段是否在源文件里显式出现过（区别于零值）。
func (n Node) Has(field string) bool {
	_, ok := n.present[field]
	return ok
}

// UnmarshalYAML 在正常解码之外，额外记录出现过的键名。
func (n *Node) UnmarshalYAML(value *yaml.Node) error {
	type plain Node
	var p plain
	if err := value.Decode(&p); err != nil {
		return err
	}
	*n = Node(p)
	n.present = make(map[string]struct{}, len(value.Content)/2)
	for i := 0; i+1 < len(value.Content); i += 2 {
		n.present[value.Content[i].Value] = struct{}{}
	}
	return nil
}

type Flow struct {
	APIVersion string         `yaml:"apiVersion" json:"apiVersion"`
	Kind       string         `yaml:"kind" json:"kind"`
	Metadata   Metadata       `yaml:"metadata" json:"metadata"`
	Triggers   []Trigger      `yaml:"triggers" json:"triggers"`
	Inputs     map[string]any `yaml:"inputs" json:"inputs"`
	Nodes      []Node         `yaml:"nodes" json:"nodes"`
}

// NodeByID 返回节点及是否存在。
func (f *Flow) NodeByID(id string) (*Node, bool) {
	for i := range f.Nodes {
		if f.Nodes[i].ID == id {
			return &f.Nodes[i], true
		}
	}
	return nil, false
}