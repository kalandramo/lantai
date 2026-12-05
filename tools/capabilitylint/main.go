package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

type manifest struct {
	Name             string            `yaml:"name"`
	Version          int               `yaml:"version"`
	Kind             string            `yaml:"kind"`
	Summary          string            `yaml:"summary"`
	SideEffect       string            `yaml:"side_effect"`
	Idempotency      string            `yaml:"idempotency"`
	Risk             string            `yaml:"risk"`
	RequiresApproval bool              `yaml:"requires_approval"`
	Compensate       *struct {
		Capability string `yaml:"capability"`
	} `yaml:"compensate"`
	InputSchema  map[string]any `yaml:"input_schema"`
	OutputSchema map[string]any `yaml:"output_schema"`
	TimeoutMax   string         `yaml:"timeout_max"`
	Auth         *struct {
		SecretRef string `yaml:"secret_ref"`
	} `yaml:"auth"`
	path string `yaml:"-"`
}

var (
	capRefRe      = regexp.MustCompile(`^[a-z][a-z0-9_.]*@[0-9]+$`)
	nameRe        = regexp.MustCompile(`^[a-z][a-z0-9]*(\.[a-z][a-z0-9_]*){1,3}$`)
	suspectSecret = regexp.MustCompile(`(?i)(api[_-]?key|secret|password|token)\s*[:=]\s*['"][A-Za-z0-9+/=_-]{16,}['"]`)
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "用法: capabilitylint <dir>")
		os.Exit(2)
	}
	dir := os.Args[1]

	manifests := map[string]manifest{}
	var errs int

	//nolint:gosec // 构建期工具：dir 来自本地命令行，扫描范围是显式传入的仓库目录
	_ = filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		if !strings.HasSuffix(path, ".yaml") && !strings.HasSuffix(path, ".yml") {
			return nil
		}
		//nolint:gosec // 构建期工具：只读取本地 manifest，路径由 filepath.Walk 限定
		raw, err := os.ReadFile(path)
		if err != nil {
			fmt.Printf("FAIL  %s: 读取失败 %v\n", path, err)
			errs++
			return nil
		}
		if suspectSecret.Match(raw) {
			fmt.Printf("FAIL  %s: CAP-008 疑似明文密钥，应使用 auth.secret_ref 引用\n", path)
			errs++
		}
		var m manifest
		if err := yaml.Unmarshal(raw, &m); err != nil {
			fmt.Printf("FAIL  %s: YAML 解析失败 %v\n", path, err)
			errs++
			return nil
		}
		m.path = path
		key := fmt.Sprintf("%s@%d", m.Name, m.Version)
		manifests[key] = m
		errs += checkOne(m)
		return nil
	})

	errs += checkCompensateCycles(manifests)

	fmt.Printf("capability-lint: %d 处错误，%d 个 manifest\n", errs, len(manifests))
	if errs > 0 {
		os.Exit(1)
	}
}

func checkOne(m manifest) int {
	n := 0
	fail := func(code, msg string) {
		fmt.Printf("FAIL  %s: %s %s\n", m.path, code, msg)
		n++
	}

	if !nameRe.MatchString(m.Name) {
		fail("CAP-001", "name 不符合命名规则")
	}
	if m.Version < 1 {
		fail("CAP-001", "version 必须 >= 1")
	}
	if m.Kind != "invoke" && m.Kind != "event" {
		fail("CAP-001", "kind 必须是 invoke 或 event")
	}
	if len(m.Summary) == 0 || len(m.Summary) > 120 {
		fail("CAP-001", "summary 缺失或超过 120 字符")
	}

	if m.Kind == "invoke" {
		if m.SideEffect == "" {
			fail("CAP-001", "invoke 类型必须填 side_effect")
		}
		if m.InputSchema == nil || m.OutputSchema == nil {
			fail("CAP-001", "invoke 类型必须填 input_schema 和 output_schema")
		}
		if m.InputSchema != nil && m.InputSchema["additionalProperties"] != false {
			fail("CAP-005", "input_schema 缺少 additionalProperties: false")
		}
		if m.OutputSchema != nil && m.OutputSchema["additionalProperties"] != false {
			fail("CAP-005", "output_schema 缺少 additionalProperties: false")
		}
	}
	if m.Kind == "event" && (m.SideEffect != "" || m.Compensate != nil) {
		fail("CAP-006", "event 类型不应带 side_effect 或 compensate")
	}

	if m.SideEffect == "command" {
		if m.Idempotency != "key" && m.Idempotency != "none" {
			fail("CAP-002", "command 必须声明 idempotency: key 或 none")
		}
		if m.Compensate == nil {
			fmt.Printf("WARN  %s: CAP-009 command 无 compensate（不可逆），需确认已知晓\n", m.path)
			if m.Risk == "low" {
				fail("CAP-007", "无 compensate 的 command，risk 不能是 low")
			}
			if m.Risk == "high" && !m.RequiresApproval {
				fail("CAP-007", "risk=high 且无 compensate 时 requires_approval 必须为 true")
			}
		} else if !capRefRe.MatchString(m.Compensate.Capability) {
			fail("CAP-003", "compensate.capability 格式必须是 name@version")
		}
	}

	if m.Auth != nil && m.Auth.SecretRef == "" {
		fail("CAP-008", "auth 存在但 secret_ref 为空")
	}

	return n
}

// checkCompensateCycles 实现 CAP-004：A 的补偿是 B，B 的补偿又是 A，视为成环。
func checkCompensateCycles(manifests map[string]manifest) int {
	n := 0
	for key, m := range manifests {
		if m.Compensate == nil {
			continue
		}
		comp, ok := manifests[m.Compensate.Capability]
		if !ok {
			continue // 不存在由 CAP-003 的扩展检查覆盖（此处只查环）
		}
		if comp.Compensate != nil && comp.Compensate.Capability == key {
			fmt.Printf("FAIL  %s: CAP-004 补偿链成环（%s <-> %s）\n", m.path, key, m.Compensate.Capability)
			n++
		}
	}
	return n
}