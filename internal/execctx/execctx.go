// Package execctx 定义 ExecContext 并提供唯一的注入与读取入口。
//
// 规则（C15 F7）：任何需要租户、预算或策略信息的函数，只接受 context.Context，
// 内部调用 FromContext 取值；禁止把 TenantID string 之类字段单独作为参数传递。
package execctx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/kalandramo/bald/pkg/contextx"
)

type PrincipalKind string

const (
	PrincipalUser    PrincipalKind = "user"
	PrincipalService PrincipalKind = "service"
	PrincipalAgent   PrincipalKind = "agent"
	PrincipalTrigger PrincipalKind = "trigger"
)

// Principal 是平台身份，不是渠道自报的用户名（C4 §2.5 human_tasks.decided_by 同源）。
type Principal struct {
	ID   string        `json:"id"`
	Kind PrincipalKind `json:"kind"`
}

type DataClass string

const (
	DataClassPublic       DataClass = "public"
	DataClassInternal     DataClass = "internal"
	DataClassConfidential DataClass = "confidential"
	DataClassRestricted   DataClass = "restricted"
)

// BudgetLease 是本次执行可消耗的剩余额度快照，由上游在创建 Run 时分配。
type BudgetLease struct {
	RemainingTokens       int64 `json:"remaining_tokens"`
	RemainingCostMicroCNY int64 `json:"remaining_cost_micro_cny"`
	RemainingCalls        int32 `json:"remaining_calls"`
	RemainingMS           int64 `json:"remaining_ms"`
}

// RunSnapshot is the immutable execution identity captured when a Run starts.
// NodeID and Attempt are deliberately excluded because they are derived from
// the task currently executing. Budget consumption remains authoritative in
// the Broker ledger; this value records the Run's initial lease.
type RunSnapshot struct {
	TenantID    string      `json:"tenant_id"`
	WorkspaceID string      `json:"workspace_id"`
	Principal   Principal   `json:"principal"`
	RunID       string      `json:"run_id"`
	TraceID     string      `json:"trace_id"`
	Budget      BudgetLease `json:"budget"`
	PolicyVer   string      `json:"policy_ver"`
	DataClass   DataClass   `json:"data_class"`
	Deadline    time.Time   `json:"deadline"`
}

// ExecContext 字段定义见架构文档 §5.3。
type ExecContext struct {
	TenantID    string
	WorkspaceID string
	Principal   Principal
	RunID       string
	NodeID      string
	Attempt     int
	TraceID     string
	Budget      BudgetLease
	PolicyVer   string
	DataClass   DataClass
	Deadline    time.Time
}

// MarshalRunSnapshot serializes the Run-scoped identity from context. It
// rejects node-scoped contexts so a task's transient attempt cannot become
// part of the immutable Run identity.
func MarshalRunSnapshot(ctx context.Context) ([]byte, error) {
	ec, err := FromContext(ctx)
	if err != nil {
		return nil, err
	}
	if ec.RunID == "" || ec.NodeID != "" || ec.Attempt != 0 {
		return nil, fmt.Errorf("%w: Run snapshot requires Run scope", ErrIncompleteContext)
	}
	if !validBudget(ec.Budget) {
		return nil, fmt.Errorf("%w: negative Run budget", ErrIncompleteContext)
	}
	snapshot := RunSnapshot{
		TenantID: ec.TenantID, WorkspaceID: ec.WorkspaceID, Principal: ec.Principal,
		RunID: ec.RunID, TraceID: ec.TraceID, Budget: ec.Budget, PolicyVer: ec.PolicyVer,
		DataClass: ec.DataClass, Deadline: ec.Deadline,
	}
	return json.Marshal(snapshot)
}

// RestoreRunSnapshot restores the immutable Run identity into ctx. Callers
// must compare the returned tenant/workspace/run IDs with the locked database
// row before using the context.
func RestoreRunSnapshot(ctx context.Context, raw []byte) (context.Context, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, fmt.Errorf("%w: malformed Run snapshot", ErrIncompleteContext)
	}
	for _, key := range []string{"tenant_id", "workspace_id", "principal", "run_id", "trace_id", "budget", "policy_ver", "data_class", "deadline"} {
		if value, ok := fields[key]; !ok || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return nil, fmt.Errorf("%w: missing Run snapshot field %s", ErrIncompleteContext, key)
		}
	}
	var budgetFields map[string]json.RawMessage
	if err := json.Unmarshal(fields["budget"], &budgetFields); err != nil {
		return nil, fmt.Errorf("%w: malformed Run budget", ErrIncompleteContext)
	}
	for _, key := range []string{"remaining_tokens", "remaining_cost_micro_cny", "remaining_calls", "remaining_ms"} {
		if value, ok := budgetFields[key]; !ok || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return nil, fmt.Errorf("%w: missing budget field %s", ErrIncompleteContext, key)
		}
	}
	var snapshot RunSnapshot
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&snapshot); err != nil {
		return nil, fmt.Errorf("%w: decode Run execution context: %v", ErrIncompleteContext, err)
	}
	ec := ExecContext{
		TenantID: snapshot.TenantID, WorkspaceID: snapshot.WorkspaceID, Principal: snapshot.Principal,
		RunID: snapshot.RunID, TraceID: snapshot.TraceID, Budget: snapshot.Budget,
		PolicyVer: snapshot.PolicyVer, DataClass: snapshot.DataClass, Deadline: snapshot.Deadline,
	}
	if err := ec.validateCore(); err != nil {
		return nil, err
	}
	if ec.RunID == "" || !validBudget(ec.Budget) {
		return nil, fmt.Errorf("%w: empty RunID or negative budget", ErrIncompleteContext)
	}
	return Inject(ctx, ec)
}

func validBudget(b BudgetLease) bool {
	return b.RemainingTokens >= 0 && b.RemainingCostMicroCNY >= 0 && b.RemainingCalls >= 0 && b.RemainingMS >= 0
}

var (
	// ErrIncompleteContext 表示 context 里没有 ExecContext，或其必填字段缺失。
	ErrIncompleteContext = errors.New("execctx: incomplete exec context")
	// ErrNotNodeScope 表示当前 ExecContext 处于 Run 级，尚未进入某个节点。
	ErrNotNodeScope = errors.New("execctx: exec context is not node-scoped")
)

type ctxKey struct{}

// validateCore 校验 Run 级必填字段。NodeID/Attempt 不在此列：
// Run 刚创建、尚未进入任何节点时它们本来就是空的。
func (ec ExecContext) validateCore() error {
	switch {
	case ec.TenantID == "":
		return fmt.Errorf("%w: TenantID 为空", ErrIncompleteContext)
	case ec.WorkspaceID == "":
		return fmt.Errorf("%w: WorkspaceID 为空", ErrIncompleteContext)
	case ec.Principal.ID == "":
		return fmt.Errorf("%w: Principal.ID 为空", ErrIncompleteContext)
	case ec.Principal.Kind == "":
		return fmt.Errorf("%w: Principal.Kind 为空", ErrIncompleteContext)
	case !validPrincipalKind(ec.Principal.Kind):
		return fmt.Errorf("%w: Principal.Kind 非法", ErrIncompleteContext)
	case ec.TraceID == "":
		return fmt.Errorf("%w: TraceID 为空", ErrIncompleteContext)
	case ec.PolicyVer == "":
		return fmt.Errorf("%w: PolicyVer 为空", ErrIncompleteContext)
	case ec.DataClass == "":
		return fmt.Errorf("%w: DataClass 为空", ErrIncompleteContext)
	case !validDataClass(ec.DataClass):
		return fmt.Errorf("%w: DataClass 非法", ErrIncompleteContext)
	case ec.Deadline.IsZero():
		return fmt.Errorf("%w: Deadline 为零值", ErrIncompleteContext)
	}
	return nil
}

func validPrincipalKind(kind PrincipalKind) bool {
	switch kind {
	case PrincipalUser, PrincipalService, PrincipalAgent, PrincipalTrigger:
		return true
	default:
		return false
	}
}

func validDataClass(class DataClass) bool {
	switch class {
	case DataClassPublic, DataClassInternal, DataClassConfidential, DataClassRestricted:
		return true
	default:
		return false
	}
}

// IsNodeScoped 表示当前上下文已绑定到具体节点执行。
func (ec ExecContext) IsNodeScoped() bool {
	return ec.RunID != "" && ec.NodeID != "" && ec.Attempt > 0
}

// Inject 把 ExecContext 整体写入 context，并同步写入 bald contextx 的标准键，
// 使控制面经 bald pkg/store 发起的查询与工作流热路径看到同一个身份（ADR-12 v2）。
//
// 校验失败返回错误而不是静默写入：坏的 context 必须在产生处就被拒绝，
// 否则会一路传播到很远的调用点才暴露。
func Inject(ctx context.Context, ec ExecContext) (context.Context, error) {
	if err := ec.validateCore(); err != nil {
		return nil, err
	}
	ctx = context.WithValue(ctx, ctxKey{}, ec)
	ctx = contextx.WithTenantID(ctx, ec.TenantID)
	ctx = contextx.WithUserID(ctx, ec.Principal.ID)
	ctx = contextx.WithTraceID(ctx, ec.TraceID)
	return ctx, nil
}

// MustInject 供装配期与测试使用；运行时请求路径一律用 Inject 并处理错误。
func MustInject(ctx context.Context, ec ExecContext) context.Context {
	out, err := Inject(ctx, ec)
	if err != nil {
		panic(err)
	}
	return out
}

// FromContext 取出 ExecContext，缺失或不完整返回 ErrIncompleteContext（fail-closed）。
func FromContext(ctx context.Context) (ExecContext, error) {
	ec, ok := ctx.Value(ctxKey{}).(ExecContext)
	if !ok {
		return ExecContext{}, fmt.Errorf("%w: context 中没有 ExecContext", ErrIncompleteContext)
	}
	if err := ec.validateCore(); err != nil {
		return ExecContext{}, err
	}
	return ec, nil
}

// NodeFromContext 在 FromContext 之上额外要求节点级字段齐全，
// 供 Capability 调用、沙箱执行等必须知道"是哪个节点第几次重试"的调用点使用。
func NodeFromContext(ctx context.Context) (ExecContext, error) {
	ec, err := FromContext(ctx)
	if err != nil {
		return ExecContext{}, err
	}
	if !ec.IsNodeScoped() {
		return ExecContext{}, ErrNotNodeScope
	}
	return ec, nil
}

// WithNode 从 Run 级上下文派生出节点级上下文。attempt 从 1 起。
func WithNode(ctx context.Context, runID, nodeID string, attempt int) (context.Context, error) {
	ec, err := FromContext(ctx)
	if err != nil {
		return nil, err
	}
	if runID == "" || nodeID == "" || attempt < 1 {
		return nil, fmt.Errorf("%w: runID/nodeID/attempt 非法", ErrIncompleteContext)
	}
	ec.RunID, ec.NodeID, ec.Attempt = runID, nodeID, attempt
	return Inject(ctx, ec)
}

// Propagate 为新 goroutine 派生上下文：保留 ExecContext 与 Deadline，
// 但切断父 ctx 的取消信号，避免调用方提前返回导致已经发出的副作用半途而废。
// 调用方必须 defer cancel()（C15 §7.3：新 goroutine 必须绑定 Deadline）。
func Propagate(ctx context.Context) (context.Context, context.CancelFunc, error) {
	ec, err := FromContext(ctx)
	if err != nil {
		return nil, nil, err
	}
	base, cancel := context.WithDeadline(context.WithoutCancel(ctx), ec.Deadline)
	out, err := Inject(base, ec)
	if err != nil {
		cancel()
		return nil, nil, err
	}
	return out, cancel, nil
}

// WithPlatformIdentity 显式标记跨租户视图（bald contextx.WithPlatform）。
//
// 只允许平台运维接口使用，例如能力目录的全局注册、跨租户巡检作业。
// 工作流热路径、Agent 运行时、渠道网关一律禁止调用——用到它就意味着
// 某条链路绕过了租户隔离，评审必须追问理由（C15 F8）。
func WithPlatformIdentity(ctx context.Context) context.Context {
	return contextx.WithPlatform(ctx)
}
