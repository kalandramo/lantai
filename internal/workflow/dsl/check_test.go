package dsl

import (
	"strings"
	"testing"
)

// base 是一个能通过全部规则的最小流程，各用例在其上做单点改动，
// 确保报出来的 Finding 只可能由被测规则产生。
const base = `
apiVersion: flow/v1
kind: Flow
metadata: {name: demo}
triggers:
  - {id: t1, type: manual, start: step_a}
nodes:
  - {id: step_a, type: transform, expr: "inputs.x", output_key: y, next: done}
  - {id: done, type: end}
`

func findingCodes(fs []Finding) string {
	var b strings.Builder
	for _, f := range fs {
		b.WriteString(f.Code)
		b.WriteString(" ")
	}
	return b.String()
}

func checkYAML(t *testing.T, src string) []Finding {
	t.Helper()
	f, err := Parse([]byte(src))
	if err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	return Check(f, Options{})
}

func TestBaseFlowIsClean(t *testing.T) {
	fs := checkYAML(t, base)
	if HasError(fs) {
		t.Fatalf("基线流程不应有错误，实际：%s", findingCodes(fs))
	}
}

func TestStaticCheck(t *testing.T) {
	cases := []struct {
		code string
		yaml string
	}{
		{"E001", `
apiVersion: flow/v1
kind: Flow
metadata: {name: demo}
triggers: [{id: t1, type: manual, start: step_a}]
nodes:
  - {id: step_a, type: transform, expr: "inputs.x", output_key: y, next: step_a2}
  - {id: step_a2, type: transform, expr: "inputs.x", output_key: y, next: done}
  - {id: step_a2, type: end}
  - {id: done, type: end}
`},
		{"E002", strings.Replace(base, "next: done}", "next: nowhere}", 1)},
		{"E003", strings.Replace(base, "  - {id: done, type: end}", "  - {id: done, type: end}\n  - {id: orphan, type: end}", 1)},
		{"E004", strings.Replace(base, "next: done}", "next: step_a}", 1)},
		{"E005", strings.Replace(base, "next: done}", "next: lp}\n  - {id: lp, type: loop, body: [done], next: done}", 1)},
		{"E006", strings.Replace(base, "next: done}", "next: sf}\n  - {id: sf, type: subflow, flow: other@1, next: done}", 1)},
		{"E007", strings.Replace(base, ", next: done}", "}", 1)},
		{"E008", strings.Replace(base, `expr: "inputs.x"`, `expr: "now()"`, 1)},
		{"E009", `
apiVersion: flow/v1
kind: Flow
metadata: {name: demo}
triggers: [{id: t1, type: manual, start: sw}]
nodes:
  - {id: sw, type: switch, cases: [{when: "inputs.a", goto: maybe}], default: tail}
  - {id: maybe, type: transform, expr: "inputs.x", output_key: m, next: tail}
  - {id: tail, type: transform, expr: "${nodes.maybe.output.m}", output_key: t, next: done}
  - {id: done, type: end}
`},
		{"E010", strings.Replace(base, "next: done}", "next: send}\n  - {id: send, type: channel.reply, channel: feishu, template: tpl, next: done}", 1)},
		{"E011", strings.Replace(base, "next: done}", "next: ht}\n  - {id: ht, type: human_task, assignee: {role: legal}, form: f1, sla: {due: 1d, escalate_to: {role: head}}, on_timeout: {action: approve}, next: done}", 1)},
		{"E012", strings.Replace(base, "next: done}", "next: ag}\n  - {id: ag, type: agent, agent: rev@1, timeout: 60s, input: {}, next: done}", 1)},
		{"E015", strings.Replace(base, "next: done}", `next: ag}
  - {id: ag, type: agent, agent: rev@1, timeout: 60s, input: {}, output_schema: s1, on_failure: {goto: done}, budget: {max_steps: 5, max_tokens: 1000, max_cost_cny: 1, timeout: 60s}, next: mid}
  - {id: mid, type: transform, expr: "inputs.x", output_key: m, next: done, on_failure: {goto: done}}`, 1)},
		{"E016", strings.Replace(base, "  - {id: done, type: end}", "  - {id: done, type: end, max_items: 5}", 1)},
	}

	for _, tc := range cases {
		t.Run(tc.code, func(t *testing.T) {
			fs := checkYAML(t, tc.yaml)
			for _, f := range fs {
				if f.Code == tc.code {
					if f.Level != LevelError {
						t.Fatalf("%s 应是 error 级", tc.code)
					}
					return
				}
			}
			t.Fatalf("期望报出 %s，实际：%s", tc.code, findingCodes(fs))
		})
	}
}

// W002：有副作用且无补偿必须给出警告，但不阻断发布。
func TestWarningsDoNotBlock(t *testing.T) {
	src := strings.Replace(base, "next: done}",
		`next: send}
  - {id: send, type: channel.reply, channel: feishu, template: tpl, idempotency_key: "${run.id}", next: done}`, 1)
	fs := checkYAML(t, src)
	found := false
	for _, f := range fs {
		if f.Code == "W002" {
			found = true
			if f.Level != LevelWarn {
				t.Fatal("W002 应是 warn 级")
			}
		}
	}
	if !found {
		t.Fatalf("期望 W002，实际：%s", findingCodes(fs))
	}
}

// 对应 C15 §7.2 TestHumanTaskTimeoutDefault（F10）：枚举里永远没有 approve。
func TestHumanTaskTimeoutDefault(t *testing.T) {
	src := strings.Replace(base, "next: done}",
		`next: ht}
  - {id: ht, type: human_task, assignee: {role: legal}, form: f1, sla: {due: 1d, escalate_to: {role: head}}, on_timeout: {action: approve}, next: done}`, 1)
	for _, f := range checkYAML(t, src) {
		if f.Code == "E011" && strings.Contains(f.Message, "approve") {
			return
		}
	}
	t.Fatal("on_timeout.action=approve 必须被拒绝")
}

func TestHumanTaskSLAEscalationTargetIsOptional(t *testing.T) {
	src := strings.Replace(base, "next: done}",
		`next: ht}
  - {id: ht, type: human_task, assignee: {role: legal}, form: f1, sla: {due: 1d}, on_timeout: {action: reject}, next: done}`, 1)
	if fs := checkYAML(t, src); HasError(fs) {
		t.Fatalf("省略 escalate_to 应合法: %s", findingCodes(fs))
	}
	src = strings.Replace(src, "action: reject", "action: escalate", 1)
	for _, f := range checkYAML(t, src) {
		if f.Code == "E011" && strings.Contains(f.Message, "escalate_to") {
			return
		}
	}
	t.Fatal("action: escalate 缺少 escalate_to 时必须报 E011")
}
