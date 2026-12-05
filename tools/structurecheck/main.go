package main

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

type allowlist struct {
	AllowedPrefixes []string `yaml:"allowed_prefixes"`
	Restricted      []struct {
		Path             string `yaml:"path"`
		MaxNonMainLines  int    `yaml:"max_non_main_lines"`
	} `yaml:"restricted"`
	ForbiddenPrefixes []string `yaml:"forbidden_prefixes"`
}

func main() {
	raw, err := os.ReadFile("tools/structurecheck/allowlist.yaml")
	if err != nil {
		fatal("读取 allowlist.yaml 失败: %v", err)
	}
	var cfg allowlist
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		fatal("解析 allowlist.yaml 失败: %v", err)
	}

	violations := 0
	warnings := 0

	err = filepath.Walk(".", func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		if strings.Contains(path, string(filepath.Separator)+"vendor"+string(filepath.Separator)) {
			return nil
		}

		for _, f := range cfg.ForbiddenPrefixes {
			if strings.HasPrefix(path, f) {
				fmt.Printf("FAIL  %s 位于禁止目录 %s，不能放 .go 文件\n", path, f)
				violations++
				return nil
			}
		}

		allowed := false
		for _, p := range cfg.AllowedPrefixes {
			if strings.HasPrefix(path, p) {
				allowed = true
				break
			}
		}
		if !allowed {
			fmt.Printf("FAIL  %s 不在任何允许的目录前缀下（C15 §1）\n", path)
			violations++
			return nil
		}

		if strings.HasPrefix(path, "cmd/") && filepath.Base(path) != "main.go" {
			lines, _ := countLines(path)
			if lines > 80 {
				fmt.Printf("WARN  %s 有 %d 行，超过 cmd/ 非 main.go 文件的 80 行经验阈值，"+
					"请确认没有业务逻辑写进了 cmd/（C15 规则 F11）\n", path, lines)
				warnings++
			}
		}
		return nil
	})
	if err != nil {
		fatal("遍历仓库失败: %v", err)
	}

	fmt.Printf("structure-check: %d 处违规，%d 处警告\n", violations, warnings)
	if violations > 0 {
		os.Exit(1)
	}
}

func countLines(path string) (int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	n := 0
	for sc.Scan() {
		n++
	}
	return n, sc.Err()
}

func fatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}