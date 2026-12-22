// Package cel 是工作流表达式的求值与校验封装（C5 §2.3）。
//
// 批次 1 只提供 Lite：一个确定性的语法前哨，覆盖「根标识符是否在白名单」
// 与「when/while 是否像布尔表达式」。它不是真正的 CEL——不做类型检查、
// 不求值。批次 2 用 google/cel-go 落地真正的编译与类型检查后，
// 本包对外签名（ExprChecker.Check）不变，workflow/dsl 的调用点零改动。
//
// 本包禁止任何 IO：不读时钟、不联网、不读环境。
package cel

import (
	"fmt"
	"regexp"
	"strings"
)

// Lite 实现 workflow/dsl.ExprChecker。零值可用。
type Lite struct{}

// NewLite 返回一个 Lite 校验器。
func NewLite() Lite { return Lite{} }

// 允许作为表达式根的标识符（C5 §3 变量绑定）。
//
//	inputs  流程输入        trigger 入站触发事件
//	nodes  其它节点输出
//	run     本次运行元信息   item  map/loop 当前元素
//	loop    loop 轮次信息    env   仅发布期注入的只读常量（不含机密）
//	has     存在性保护谓词
var allowedRoots = map[string]bool{
	"inputs": true, "trigger": true, "nodes": true, "run": true, "node": true,
	"item": true, "loop": true, "env": true, "has": true,
}

// 确定性约束：这些函数读时钟/随机/环境，表达式里一律禁止（与 dsl 内联检查同源，
// 这里重复一份是为了 Lite 能独立使用，不依赖调用方先跑过 dsl 的检查）。
var bannedCalls = []string{"now(", "random(", "rand(", "uuid(", "env(", "time("}

var (
	rootRe  = regexp.MustCompile(`([A-Za-z_][A-Za-z0-9_]*)\s*[.\[(]?`)
	identRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	// 把字符串字面量挖掉，避免把 "now()" 这种字面量误判为函数调用。
	strLitRe = regexp.MustCompile(`"(\\.|[^"\\])*"|'(\\.|[^'\\])*'`)
)

// 布尔上下文里至少要出现一个比较/逻辑算子，或是 has(...) 保护，或是纯布尔字面量。
// 这不是完备判断，只拦住「把一个字符串/数值表达式误写进 when」这类低级错误。
var boolShapeRe = regexp.MustCompile(`(==|!=|<=|>=|<|>|&&|\|\||!|\bin\b|\bhas\s*\()`)

// Check 校验一条表达式。wantBool=true 时额外要求它看起来是布尔表达式。
// 返回的 error 直接作为 dsl Finding 的 message（E008）。
func (Lite) Check(expr string, wantBool bool) error {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return fmt.Errorf("表达式为空")
	}
	if len(expr) > 1024 {
		return fmt.Errorf("表达式长度 %d 超过上限 1024", len(expr))
	}

	// 先剥掉字符串字面量再做后续判断。
	stripped := strLitRe.ReplaceAllString(expr, `""`)

	if strings.Count(stripped, "(") != strings.Count(stripped, ")") {
		return fmt.Errorf("括号不配对")
	}
	if strings.Count(stripped, "[") != strings.Count(stripped, "]") {
		return fmt.Errorf("方括号不配对")
	}
	for _, b := range bannedCalls {
		if strings.Contains(strings.ReplaceAll(stripped, " ", ""), b) {
			return fmt.Errorf("使用了被禁函数 %s（确定性约束）", strings.TrimSuffix(b, "("))
		}
	}
	// 赋值不是表达式；= 只能成对出现在 == 里。
	if eqOnly(stripped) {
		return fmt.Errorf("表达式不允许赋值 =")
	}

	if err := checkRoots(stripped); err != nil {
		return err
	}
	if wantBool && !boolShapeRe.MatchString(stripped) {
		return fmt.Errorf("期望布尔表达式，但未出现任何比较或逻辑算子")
	}
	return nil
}

// checkRoots 检查每个「点/下标/调用引导的标识符链」的根是否在白名单。
// 跳过紧跟在 . 后面的标识符（那是字段名，不是根）。
func checkRoots(expr string) error {
	for _, loc := range rootRe.FindAllStringSubmatchIndex(expr, -1) {
		start, id := loc[2], expr[loc[2]:loc[3]]
		if start > 0 {
			// 前一个非空字符是 . 说明这是字段名，不是根标识符。
			j := start - 1
			for j >= 0 && expr[j] == ' ' {
				j--
			}
			if j >= 0 && expr[j] == '.' {
				continue
			}
		}
		if isKeyword(id) || !identRe.MatchString(id) {
			continue
		}
		if !allowedRoots[id] {
			return fmt.Errorf("未知的根标识符 %q（允许：inputs/trigger/nodes/run/node/item/loop/env/has）", id)
		}
	}
	return nil
}

// CEL 的布尔/空字面量不算根标识符。
func isKeyword(s string) bool {
	switch s {
	case "true", "false", "null", "in":
		return true
	}
	return false
}

// eqOnly 判断是否存在单独的 =（非 == != <= >=）。
func eqOnly(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] != '=' {
			continue
		}
		prev := byte(' ')
		if i > 0 {
			prev = s[i-1]
		}
		next := byte(' ')
		if i+1 < len(s) {
			next = s[i+1]
		}
		if prev != '=' && prev != '!' && prev != '<' && prev != '>' && next != '=' {
			return true
		}
	}
	return false
}
