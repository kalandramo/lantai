// Package port defines the stable control boundary between Lantai callers and
// durable workflow execution backends. The first production adapter is
// Temporal; PostgreSQL remains available as the P0 reference implementation.
//
// 依赖边界见 docs/c15-repo-guardrails.md §4，
// 机器检查配置见 tools/depcheck/depmatrix.yaml。
package port
