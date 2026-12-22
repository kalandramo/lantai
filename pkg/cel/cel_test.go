package cel

import "testing"

func TestLiteAcceptsValid(t *testing.T) {
	c := NewLite()
	ok := []struct {
		expr     string
		wantBool bool
	}{
		{`inputs.amount > 1000`, true},
		{`nodes.review.output.score >= 0.8 && inputs.ok`, true},
		{`node.id == "review" && node.attempt > 0`, true},
		{`has(nodes.maybe.output.m)`, true},
		{`item.id`, false},
		{`run.id`, false},
		{`inputs.name == "now()"`, true}, // 字面量里的 now() 不算函数调用
		{`loop.index < 100`, true},
	}
	for _, tc := range ok {
		if err := c.Check(tc.expr, tc.wantBool); err != nil {
			t.Errorf("Check(%q) 应通过，实际 err=%v", tc.expr, err)
		}
	}
}

func TestLiteRejectsInvalid(t *testing.T) {
	c := NewLite()
	bad := []struct {
		name     string
		expr     string
		wantBool bool
	}{
		{"空", "", false},
		{"禁用函数", "now() > run.started", true},
		{"括号不配对", "inputs.a > (1 + 2", true},
		{"未知根", "secrets.token == \"x\"", true},
		{"赋值", "inputs.x = 1", false},
		{"布尔形状缺失", "inputs.amount", true},
		{"超长", string(make([]byte, 1025)), false},
	}
	for _, tc := range bad {
		if err := c.Check(tc.expr, tc.wantBool); err == nil {
			t.Errorf("%s：Check(%q) 应被拒绝", tc.name, tc.expr)
		}
	}
}

// env 是允许的根，但确认它不是机密通道的占位——此测试仅锁定白名单包含 env。
func TestEnvRootAllowed(t *testing.T) {
	if err := NewLite().Check(`env.region == "cn"`, true); err != nil {
		t.Fatalf("env 根应允许：%v", err)
	}
}
