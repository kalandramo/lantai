package broker

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/kalandramo/lantai/internal/capability/catalog"
	"github.com/kalandramo/lantai/internal/execctx"
	"testing"
	"time"
)

func TestServiceValidationStopsBeforeUnapprovedEffects(t *testing.T) {
	cases := []struct {
		name  string
		input string
		key   string
		edit  func(*testAuthorizer, *testBudget, *testLimiter, *testProvider, *testAudit)
		class ErrorClass
		calls int
	}{
		{name: "schema", input: `{"status":3}`, key: "key", class: ErrorFatal},
		{name: "missing_key", input: `{"status":"approved"}`, class: ErrorFatal},
		{name: "budget", input: `{"status":"approved"}`, key: "key", edit: func(_ *testAuthorizer, b *testBudget, _ *testLimiter, _ *testProvider, _ *testAudit) {
			b.err = ErrBudgetExhausted
		}, class: ErrorPolicyDenied},
		{name: "rate", input: `{"status":"approved"}`, key: "key", edit: func(_ *testAuthorizer, _ *testBudget, l *testLimiter, _ *testProvider, _ *testAudit) {
			l.err = errors.New("rate exceeded")
		}, class: ErrorRetryable},
		{name: "output_schema", input: `{"status":"approved"}`, key: "key", edit: func(_ *testAuthorizer, _ *testBudget, _ *testLimiter, p *testProvider, _ *testAudit) {
			p.fn = func(context.Context, catalog.Manifest, json.RawMessage, string) (json.RawMessage, error) {
				return json.RawMessage(`{"ok":"wrong"}`), nil
			}
		}, class: ErrorFatal, calls: 1},
		{name: "audit", input: `{"status":"approved"}`, key: "key", edit: func(_ *testAuthorizer, _ *testBudget, _ *testLimiter, _ *testProvider, a *testAudit) {
			a.err = errors.New("audit unavailable")
		}, class: ErrorOutcomeUnknown, calls: 1},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			p := &testProvider{fn: func(context.Context, catalog.Manifest, json.RawMessage, string) (json.RawMessage, error) {
				return json.RawMessage(`{"ok":true}`), nil
			}}
			s, a, b, l, _, audit := newTestService(t, p)
			if tt.edit != nil {
				tt.edit(a, b, l, p, audit)
			}
			result, err := s.Invoke(serviceContext(t), CapabilityRef{Name: "contract.update_status", Version: 2}, json.RawMessage(tt.input), tt.key)
			var invocation *InvocationError
			if !errors.As(err, &invocation) || invocation.Class != tt.class {
				t.Fatalf("wrong rejection: %v", err)
			}
			if p.calls != tt.calls || len(result.Output) != 0 || len(audit.events) != 1 {
				t.Fatalf("unexpected provider/unchecked output/audit: calls=%d result=%+v events=%d", p.calls, result, len(audit.events))
			}
			if tt.name == "missing_key" && (len(b.charges) != 1 || b.charges[0].IdempotencyKey == "") {
				t.Fatalf("missing caller key did not receive an internal budget key: %+v", b.charges)
			}
		})
	}
}
func TestServiceCapsProviderDeadlineAndPreservesContext(t *testing.T) {
	p := &testProvider{fn: func(ctx context.Context, _ catalog.Manifest, _ json.RawMessage, _ string) (json.RawMessage, error) {
		ec, err := execctx.NodeFromContext(ctx)
		if err != nil {
			t.Fatal(err)
		}
		deadline, ok := ctx.Deadline()
		if !ok || !ec.Deadline.Equal(deadline) || time.Until(deadline) > time.Second {
			t.Fatalf("provider deadline escaped parent: context=%v identity=%v", deadline, ec.Deadline)
		}
		return json.RawMessage(`{"ok":true}`), nil
	}}
	s, _, _, _, _, _ := newTestService(t, p)
	ctx, cancel := context.WithTimeout(serviceContext(t), time.Second)
	defer cancel()
	if _, err := s.Invoke(ctx, CapabilityRef{Name: "contract.update_status", Version: 2}, json.RawMessage(`{"status":"approved"}`), "key"); err != nil {
		t.Fatal(err)
	}
}
func TestServiceRejectsIncompleteNodeContextBeforeAnyDependency(t *testing.T) {
	var s *Service
	if _, err := s.Invoke(context.Background(), CapabilityRef{}, json.RawMessage(`{}`), ""); err == nil {
		t.Fatal("missing execution context accepted")
	}
	ctx := serviceContext(t)
	ec, err := execctx.FromContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ec.NodeID = ""
	ec.Attempt = 0
	if _, err := s.Invoke(execctx.MustInject(ctx, ec), CapabilityRef{}, json.RawMessage(`{}`), ""); err == nil {
		t.Fatal("Run scope accepted as node scope")
	}
}
func TestInputFingerprintPreservesLargeNumbers(t *testing.T) {
	a, err := inputFingerprint(json.RawMessage(`{"a":9007199254740992,"b":1}`))
	if err != nil {
		t.Fatal(err)
	}
	b, err := inputFingerprint(json.RawMessage(`{ "b":1, "a":9007199254740992 }`))
	if err != nil {
		t.Fatal(err)
	}
	c, err := inputFingerprint(json.RawMessage(`{"a":9007199254740993,"b":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if a != b || a == c {
		t.Fatal("request hash changed on whitespace/key order or lost integer precision")
	}
}
