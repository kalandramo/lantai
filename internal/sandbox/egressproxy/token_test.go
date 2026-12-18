package egressproxy

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/kalandramo/lantai/internal/execctx"
)

func TestTokenAuthorizerBindsExecutionContextAndPolicy(t *testing.T) {
	authorizer, err := NewTokenAuthorizer([]byte(strings.Repeat("k", 32)))
	if err != nil {
		t.Fatal(err)
	}
	ctx := baseContext()
	policy := Policy{Hosts: []string{"api.example.com"}, Ports: []uint16{443}}
	token, err := authorizer.Issue(ctx, policy, 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	gotContext, gotPolicy, err := authorizer.Authorize(context.Background(), token)
	if err != nil {
		t.Fatal(err)
	}
	gotEC, err := execctx.NodeFromContext(gotContext)
	if err != nil {
		t.Fatal(err)
	}
	wantEC, err := execctx.NodeFromContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if gotEC.TenantID != wantEC.TenantID || gotEC.RunID != wantEC.RunID || gotEC.NodeID != wantEC.NodeID || gotEC.PolicyVer != wantEC.PolicyVer || !gotEC.Deadline.Equal(wantEC.Deadline) {
		t.Fatalf("execution context changed across token: got=%+v want=%+v", gotEC, wantEC)
	}
	if len(gotPolicy.Hosts) != 1 || gotPolicy.Hosts[0] != policy.Hosts[0] || len(gotPolicy.Ports) != 1 || gotPolicy.Ports[0] != policy.Ports[0] {
		t.Fatalf("policy changed across token: got=%+v want=%+v", gotPolicy, policy)
	}
}

func TestTokenAuthorizerRejectsExpiredTamperedAndUnboundedTokens(t *testing.T) {
	authorizer, err := NewTokenAuthorizer([]byte(strings.Repeat("k", 32)))
	if err != nil {
		t.Fatal(err)
	}
	ctx := baseContext()
	policy := Policy{Hosts: []string{"api.example.com"}, Ports: []uint16{443}}
	token, err := authorizer.Issue(ctx, policy, 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := authorizer.Authorize(context.Background(), token+"x"); !errors.Is(err, ErrDenied) {
		t.Fatalf("tampered token error = %v", err)
	}
	authorizer.now = func() time.Time { return time.Now().Add(31 * time.Second) }
	if _, _, err := authorizer.Authorize(context.Background(), token); !errors.Is(err, ErrDenied) {
		t.Fatalf("expired token error = %v", err)
	}
	authorizer.now = time.Now
	if _, err := authorizer.Issue(ctx, policy, 2*time.Minute); !errors.Is(err, ErrDenied) {
		t.Fatalf("unbounded lifetime error = %v", err)
	}
	if _, err := authorizer.Issue(context.Background(), policy, time.Second); !errors.Is(err, ErrDenied) {
		t.Fatalf("missing execution context error = %v", err)
	}
}

func TestTokenAuthorizerRequiresStrongKey(t *testing.T) {
	if _, err := NewTokenAuthorizer([]byte("short")); err == nil {
		t.Fatal("short token signing key accepted")
	}
}
