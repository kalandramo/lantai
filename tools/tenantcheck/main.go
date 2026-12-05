package main

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var (
	nameRe       = regexp.MustCompile(`^--\s*name:\s*(\S+)\s*:(\w+)`)
	whitelistTag = "-- tenant-isolation: cross-tenant-by-design"
	writeVerbRe  = regexp.MustCompile(`(?i)^\s*(select|update|delete)\b`)
)

func main() {
	dirs := os.Args[1:]
	if len(dirs) == 0 {
		fmt.Fprintln(os.Stderr, "用法: tenantcheck <dir>...")
		os.Exit(2)
	}

	violations := 0
	for _, dir := range dirs {
		//nolint:gosec // 构建期工具：dir 来自本地命令行，扫描范围是显式传入的仓库目录
		_ = filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
			if err != nil || info.IsDir() || !strings.HasSuffix(path, ".sql") {
				return nil
			}
			v, err := checkFile(path)
			if err != nil {
				fmt.Fprintf(os.Stderr, "读取 %s 失败: %v\n", path, err)
				return nil
			}
			violations += v
			return nil
		})
	}

	fmt.Printf("tenant-isolation-check: %d 处违规\n", violations)
	if violations > 0 {
		os.Exit(1)
	}
}

// checkFile 按 "-- name: X :type" 把文件切成一条条查询块，逐块检查。
func checkFile(path string) (int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()

	violations := 0
	var currentName string
	var whitelisted bool
	var block strings.Builder
	var lastCommentWasWhitelist bool

	flush := func() {
		if currentName == "" {
			return
		}
		body := block.String()
		if writeVerbRe.MatchString(strings.TrimSpace(firstStatementLine(body))) {
			if !whitelisted && !strings.Contains(strings.ToLower(body), "tenant_id") {
				fmt.Printf("FAIL  %s: 查询 %s 没有 tenant_id 条件，也没有白名单注释\n", path, currentName)
				violations++
			}
			if whitelisted {
				fmt.Printf("INFO  %s: 查询 %s 使用白名单例外（cross-tenant-by-design），请人工确认理由仍成立\n", path, currentName)
			}
		}
	}

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		trimmed := strings.TrimSpace(line)

		if strings.Contains(trimmed, whitelistTag) {
			lastCommentWasWhitelist = true
			continue
		}
		if m := nameRe.FindStringSubmatch(trimmed); m != nil {
			flush()
			currentName = m[1]
			whitelisted = lastCommentWasWhitelist
			block.Reset()
			lastCommentWasWhitelist = false
			continue
		}
		if strings.HasPrefix(trimmed, "--") {
			lastCommentWasWhitelist = false
			continue
		}
		block.WriteString(line)
		block.WriteString("\n")
		lastCommentWasWhitelist = false
	}
	flush()
	return violations, sc.Err()
}

func firstStatementLine(body string) string {
	for _, l := range strings.Split(body, "\n") {
		if strings.TrimSpace(l) != "" {
			return l
		}
	}
	return ""
}