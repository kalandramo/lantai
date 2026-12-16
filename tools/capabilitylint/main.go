package main

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/kalandramo/lantai/internal/capability/catalog"
)

var suspectSecret = regexp.MustCompile(`(?i)(api[_-]?key|secret|password|token)\s*[:=]\s*['"][A-Za-z0-9+/=_-]{16,}['"]`)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "用法: capabilitylint <dir>")
		os.Exit(2)
	}
	if err := checkDirectory(os.Args[1], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func checkDirectory(dir string, out io.Writer) error {
	var entries []*catalog.Capability
	var failures int
	//nolint:gosec // Read-only CLI scanner; the user intentionally selects the scan root.
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || (!strings.HasSuffix(path, ".yaml") && !strings.HasSuffix(path, ".yml")) {
			return nil
		}
		//nolint:gosec // Build tool reads manifest paths within the explicit CLI root.
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if suspectSecret.Match(raw) {
			fmt.Fprintf(out, "FAIL  %s: CAP-008 疑似明文密钥\n", path)
			failures++
		}
		capability, err := catalog.ParseYAML(raw)
		if err != nil {
			fmt.Fprintf(out, "FAIL  %s: %v\n", path, err)
			failures++
			return nil
		}
		m := capability.Manifest()
		if m.SideEffect == "command" && m.Compensate == nil {
			fmt.Fprintf(out, "WARN  %s: CAP-009 command 无 compensate（不可逆），已要求审批\n", path)
		}
		entries = append(entries, capability)
		return nil
	})
	if err != nil {
		return fmt.Errorf("capability-lint: 读取目录失败: %w", err)
	}
	if len(entries) == 0 {
		return fmt.Errorf("capability-lint: 未发现有效 manifest")
	}
	if err := catalog.ValidateSet(entries); err != nil {
		fmt.Fprintf(out, "FAIL  CAP-003/CAP-004: %v\n", err)
		failures++
	}
	fmt.Fprintf(out, "capability-lint: %d 处错误，%d 个有效 manifest\n", failures, len(entries))
	if failures != 0 {
		return fmt.Errorf("capability-lint: validation failed")
	}
	return nil
}
