package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"gopkg.in/yaml.v3"
)

const modulePrefix = "github.com/kalandramo/lantai/internal/"

type matrixFile struct {
	Domains map[string]struct {
		Allow []string `yaml:"allow"`
	} `yaml:"domains"`
	ImplicitAllow       []string `yaml:"implicit_allow"`
	ExternalConstraints map[string]externalConstraint `yaml:"external_constraints"`
}

type externalConstraint struct {
	Prefix   string   `yaml:"prefix"`
	Allow    []string `yaml:"allow"`
	AllowAll bool     `yaml:"allow_all"`
}

type goListPkg struct {
	ImportPath string   `json:"ImportPath"`
	Imports    []string `json:"Imports"`
}

// domainOf 把 "internal/workflow/engine" 映射为矩阵里的 key "workflow/engine"。
// 规则：取 internal/ 之后的前两段路径；少于两段的（如顶层 internal/audit）取一段。
func domainOf(importPath string) (string, bool) {
	rest := strings.TrimPrefix(importPath, modulePrefix)
	if rest == importPath {
		return "", false // 不在 internal/ 下
	}
	parts := strings.Split(rest, "/")
	// bald 生成目录可能包含任意深度的 owned 子包；统一使用
	// bootstrap 规则，确保外部 appkit import 白名单覆盖整个生成树。
	if parts[0] == "bootstrap" {
		return "bootstrap", true
	}
	if len(parts) >= 2 {
		return parts[0] + "/" + parts[1], true
	}
	return parts[0], true
}

func main() {
	raw, err := os.ReadFile("tools/depcheck/depmatrix.yaml")
	if err != nil {
		fatal("读取 depmatrix.yaml 失败: %v", err)
	}
	var matrix matrixFile
	if err := yaml.Unmarshal(raw, &matrix); err != nil {
		fatal("解析 depmatrix.yaml 失败: %v", err)
	}

	//nolint:forbidigo // 构建期工具调用 go list 分析依赖，非运行时执行用户代码（C15 §5.4 不适用）
	out, err := exec.Command("go", "list", "-json", "./internal/...").Output()
	if err != nil {
		fatal("go list 失败（先确保代码能编译）: %v", err)
	}

	dec := json.NewDecoder(strings.NewReader(string(out)))
	violations := 0
	for dec.More() {
		var pkg goListPkg
		if err := dec.Decode(&pkg); err != nil {
			fatal("解析 go list 输出失败: %v", err)
		}
		selfDomain, ok := domainOf(pkg.ImportPath)
		if !ok {
			continue
		}
		rule, known := matrix.Domains[selfDomain]
		// execctx 等基石包按设计只在 implicit_allow 里登记，不应为它们自己报「未登记」警告。
		if !known && !contains(matrix.ImplicitAllow, selfDomain) {
			fmt.Printf("WARN  %-28s 不在 depmatrix.yaml 登记，默认按零依赖处理，建议补登记\n", selfDomain)
		}
		allowSet := map[string]bool{}
		for _, a := range rule.Allow {
			allowSet[a] = true
		}
		for _, imp := range pkg.Imports {
			depDomain, ok := domainOf(imp)
			if !ok || depDomain == selfDomain {
				continue
			}
			if contains(matrix.ImplicitAllow, depDomain) {
				continue
			}
			if allowSet["*"] {
				continue
			}
			if !allowSet[depDomain] {
				fmt.Printf("FAIL  %s 依赖了 %s，不在允许列表内（C15 §4）\n", selfDomain, depDomain)
				violations++
			}
		}
		// 检查外部模块约束（C15 §8）。
		// domainOf 对外部包返回 false，所以这里单独处理。
		if constraint, ok := matrix.ExternalConstraints[selfDomain]; ok {
			for _, imp := range pkg.Imports {
				if strings.HasPrefix(imp, constraint.Prefix) && !externalImportAllowed(constraint, imp) {
					fmt.Printf("FAIL  %s import 了受限外部包 %s\n      只允许：%v（C15 §8）\n",
						selfDomain, imp, constraint.Allow)
					violations++
				}
			}
		}
	}

	if violations > 0 {
		fatal("依赖矩阵检查失败，共 %d 处违规", violations)
	}
	fmt.Println("dep-check 通过")
}

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

func externalImportAllowed(constraint externalConstraint, imp string) bool {
	return strings.HasPrefix(imp, constraint.Prefix) && (constraint.AllowAll || contains(constraint.Allow, imp))
}

func fatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
