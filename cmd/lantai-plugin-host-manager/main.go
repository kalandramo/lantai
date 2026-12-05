// lantai-plugin-host-manager 只做 appspec 装配与启动，不写业务逻辑（C15 规则 F12）。
package main

func main() {
	// TODO: 接入 internal/platform 的 MustServe（等 ADR-11 bald 决议 Q1 确认后实现）
	panic("not implemented")
}
