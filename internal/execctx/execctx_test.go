package execctx

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/kalandramo/bald/pkg/contextx"
)

func valid() ExecContext {
	return ExecContext{
		TenantID:    "11111111-1111-1111-1111-111111111111",
		WorkspaceID: "22222222-2222-2222-2222-222222222222",
		Principal:   Principal{ID: "33333333-3333-3333-3333-333333333333", Kind: PrincipalUser},
		TraceID:     "trace-abc",
		PolicyVer:   "p-7",
		DataClass:   DataClassInternal,
		Deadline:    time.Now().Add(time.Minute),
	}
}

// 对应 C15 §7.2 TestIncompleteContextRejected（F7）。
func TestIncompleteContextRejected(t *testing.T) {
	cases := map[string]func(*ExecContext){
		"缺 TenantID":       func(e *ExecContext) { e.TenantID = "" },
		"缺 WorkspaceID":    func(e *ExecContext) { e.WorkspaceID = "" },
		"缺 PrincipalID":    func(e *ExecContext) { e.Principal.ID = "" },
		"缺 PrincipalKind":  func(e *ExecContext) { e.Principal.Kind = "" },
		"缺 TraceID":        func(e *ExecContext) { e.TraceID = "" },
		"缺 PolicyVer":      func(e *ExecContext) { e.PolicyVer = "" },
		"缺 DataClass":      func(e *ExecContext) { e.DataClass = "" },
		"缺 Deadline":       func(e *ExecContext) { e.Deadline = time.Time{} },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			ec := valid()
			mutate(&ec)
			if _, err := Inject(context.Background(), ec); !errors.Is(err, ErrIncompleteContext) {
				t.Fatalf("Inject 应拒绝不完整上下文，实际 err=%v", err)
			}
		})
	}
}

func TestFromContextOnBareContext(t *testing.T) {
	if _, err := FromContext(context.Background()); !errors.Is(err, ErrIncompleteContext) {
		t.Fatalf("裸 context 应 fail-closed，实际 err=%v", err)
	}
}

// ADR-12 v2：两条数据访问路径必须看到同一身份。
func TestInjectMirrorsBaldContextKeys(t *testing.T) {
	ec := valid()
	ctx, err := Inject(context.Background(), ec)
	if err != nil {
		t.Fatal(err)
	}
	if got := contextx.TenantIDFromContext(ctx); got != ec.TenantID {
		t.Fatalf("bald TenantID 不一致：want %q got %q", ec.TenantID, got)
	}
	if got := contextx.UserIDFromContext(ctx); got != ec.Principal.ID {
		t.Fatalf("bald UserID 不一致：want %q got %q", ec.Principal.ID, got)
	}
	if got := contextx.TraceIDFromContext(ctx); got != ec.TraceID {
		t.Fatalf("bald TraceID 不一致：want %q got %q", ec.TraceID, got)
	}
	// 默认不得是平台身份，否则 bald store 会整体跳过租户过滤。
	if contextx.PlatformFromContext(ctx) {
		t.Fatal("默认注入不得标记为平台身份")
	}
}

func TestNodeScope(t *testing.T) {
	ctx := MustInject(context.Background(), valid())
	if _, err := NodeFromContext(ctx); !errors.Is(err, ErrNotNodeScope) {
		t.Fatalf("Run 级上下文不应通过节点级校验，err=%v", err)
	}
	nctx, err := WithNode(ctx, "run-1", "review", 1)
	if err != nil {
		t.Fatal(err)
	}
	ec, err := NodeFromContext(nctx)
	if err != nil {
		t.Fatal(err)
	}
	if ec.NodeID != "review" || ec.Attempt != 1 {
		t.Fatalf("节点字段未写入：%+v", ec)
	}
	if _, err := WithNode(ctx, "run-1", "review", 0); err == nil {
		t.Fatal("attempt=0 应被拒绝")
	}
}

func TestPropagateKeepsDeadlineDropsCancel(t *testing.T) {
	parent, cancelParent := context.WithCancel(context.Background())
	ctx := MustInject(parent, valid())
	child, cancel, err := Propagate(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	cancelParent()
	if child.Err() != nil {
		t.Fatalf("父 ctx 取消不应波及已派生的执行上下文，err=%v", child.Err())
	}
	if _, ok := child.Deadline(); !ok {
		t.Fatal("派生上下文必须带 Deadline")
	}
	if _, err := FromContext(child); err != nil {
		t.Fatalf("派生上下文应保留 ExecContext：%v", err)
	}
}