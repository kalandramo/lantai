package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/kalandramo/lantai/internal/capability/catalog"
	"github.com/kalandramo/lantai/internal/execctx"
)

type testCatalog struct {
	entries map[string]*catalog.Capability
}

func (c testCatalog) Get(_ context.Context, ref CapabilityRef) (*catalog.Capability, error) {
	v := c.entries[fmt.Sprintf("%s@%d", ref.Name, ref.Version)]
	if v == nil {
		return nil, ErrCapabilityNotFound
	}
	return v, nil
}

type testAuthorizer struct {
	calls      int
	err        error
	gotContext execctx.ExecContext
}

func (a *testAuthorizer) Authorize(ctx context.Context, _ catalog.Manifest) error {
	a.calls++
	a.gotContext, _ = execctx.FromContext(ctx)
	return a.err
}

type testBudget struct {
	calls   int
	err     error
	charges []BudgetCharge
}

func (b *testBudget) Consume(_ context.Context, charge BudgetCharge) error {
	b.calls++
	b.charges = append(b.charges, charge)
	return b.err
}

type testLimiter struct {
	calls int
	err   error
}

func (l *testLimiter) Allow(context.Context, catalog.Manifest) error { l.calls++; return l.err }

type testProvider struct {
	calls int
	fn    func(context.Context, catalog.Manifest, json.RawMessage, string) (json.RawMessage, error)
}

func (p *testProvider) Invoke(ctx context.Context, m catalog.Manifest, input json.RawMessage, key string) (json.RawMessage, error) {
	p.calls++
	return p.fn(ctx, m, input, key)
}

type testProviders struct{ p Provider }

func (p testProviders) Resolve(context.Context, catalog.Manifest) (Provider, error) { return p.p, nil }

type ledgerRow struct {
	hash          [32]byte
	token, status string
	result        Result
}
type testLedger struct {
	rows map[string]ledgerRow
	next int
}

func (l *testLedger) Acquire(_ context.Context, ref CapabilityRef, key string, hash [32]byte) (Invocation, error) {
	id := fmt.Sprintf("%s@%d/%s", ref.Name, ref.Version, key)
	row, ok := l.rows[id]
	if ok && row.hash != hash {
		return Invocation{}, ErrIdempotencyConflict
	}
	if ok && row.status == "succeeded" {
		return Invocation{Status: row.status, Result: row.result}, nil
	}
	if ok && row.status == "in_flight" {
		return Invocation{Status: row.status}, nil
	}
	l.next++
	row.hash = hash
	row.status = "in_flight"
	row.token = fmt.Sprint(l.next)
	l.rows[id] = row
	return Invocation{Acquired: true, Token: row.token, Status: row.status}, nil
}
func (l *testLedger) Succeed(_ context.Context, ref CapabilityRef, key, token string, r Result) error {
	id := fmt.Sprintf("%s@%d/%s", ref.Name, ref.Version, key)
	row := l.rows[id]
	if row.status != "in_flight" || row.token != token {
		return errors.New("fence lost")
	}
	row.status = "succeeded"
	row.result = r
	l.rows[id] = row
	return nil
}
func (l *testLedger) Fail(_ context.Context, ref CapabilityRef, key, token string, _ ErrorClass) error {
	id := fmt.Sprintf("%s@%d/%s", ref.Name, ref.Version, key)
	row := l.rows[id]
	if row.status != "in_flight" || row.token != token {
		return errors.New("fence lost")
	}
	row.status = "failed"
	l.rows[id] = row
	return nil
}

type testAudit struct {
	events []AuditRecord
	err    error
}

func (a *testAudit) Record(_ context.Context, r AuditRecord) (string, error) {
	a.events = append(a.events, r)
	if a.err != nil {
		return "", a.err
	}
	return fmt.Sprintf("audit-%d", len(a.events)), nil
}

func serviceContext(t *testing.T) context.Context {
	t.Helper()
	ec := execctx.ExecContext{TenantID: "11111111-1111-4111-8111-111111111111", WorkspaceID: "22222222-2222-4222-8222-222222222222", Principal: execctx.Principal{ID: "origin", Kind: execctx.PrincipalUser}, RunID: "33333333-3333-4333-8333-333333333333", NodeID: "parse", Attempt: 1, TraceID: "trace", Budget: execctx.BudgetLease{RemainingCalls: 1, RemainingMS: 10000}, PolicyVer: "policy-17", DataClass: execctx.DataClassInternal, Deadline: time.Now().Add(time.Minute)}
	return execctx.MustInject(t.Context(), ec)
}
func commandCapability(t *testing.T) *catalog.Capability {
	t.Helper()
	raw := []byte(`{"name":"contract.update_status","version":2,"kind":"invoke","summary":"Update contract","side_effect":"command","idempotency":"key","risk":"medium","requires_approval":true,"data_class_out":"internal","timeout_max":"10s","provider":{"type":"connector","ref":"crm"},"input_schema":{"type":"object","additionalProperties":false,"required":["status"],"properties":{"status":{"type":"string"}}},"output_schema":{"type":"object","additionalProperties":false,"required":["ok"],"properties":{"ok":{"type":"boolean"}}}}`)
	c, err := catalog.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return c
}
func newTestService(t *testing.T, p *testProvider) (*Service, *testAuthorizer, *testBudget, *testLimiter, *testLedger, *testAudit) {
	t.Helper()
	c := commandCapability(t)
	a, b, l := &testAuthorizer{}, &testBudget{}, &testLimiter{}
	ledger, audit := &testLedger{rows: map[string]ledgerRow{}}, &testAudit{}
	s := &Service{Catalog: testCatalog{entries: map[string]*catalog.Capability{c.Ref().String(): c}}, Authorizer: a, Budget: b, Limiter: l, Providers: testProviders{p: p}, Ledger: ledger, Audit: audit}
	return s, a, b, l, ledger, audit
}

func TestServiceInvokesWithPinnedContextAndReturnsVerifiedIdempotentResult(t *testing.T) {
	provider := &testProvider{fn: func(ctx context.Context, m catalog.Manifest, input json.RawMessage, key string) (json.RawMessage, error) {
		ec, err := execctx.NodeFromContext(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if ec.PolicyVer != "policy-17" || ec.TenantID != "11111111-1111-4111-8111-111111111111" || ec.RunID != "33333333-3333-4333-8333-333333333333" || ec.NodeID != "parse" || ec.Attempt != 1 {
			t.Fatalf("identity lost: %+v", ec)
		}
		if m.Version != 2 || key != "run/node" || string(input) != `{"status":"approved"}` {
			return nil, errors.New("wrong provider request")
		}
		return json.RawMessage(`{"ok":true}`), nil
	}}
	s, a, b, l, ledger, audit := newTestService(t, provider)
	ctx := serviceContext(t)
	ref := CapabilityRef{Name: "contract.update_status", Version: 2}
	input := json.RawMessage(`{"status":"approved"}`)
	first, err := s.Invoke(ctx, ref, input, "run/node")
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.Invoke(ctx, ref, input, "run/node")
	if err != nil {
		t.Fatal(err)
	}
	if provider.calls != 1 || a.calls != 2 || b.calls != 2 || l.calls != 2 || first.AuditRef == "" || second.AuditRef == "" || string(first.Output) != `{"ok":true}` || string(second.Output) != string(first.Output) || len(audit.events) != 2 {
		t.Fatalf("unexpected invocation: calls=%d auth=%d budget=%d rate=%d result=%+v/%+v audits=%d", provider.calls, a.calls, b.calls, l.calls, first, second, len(audit.events))
	}
	if ledger.next != 1 || a.gotContext.PolicyVer != "policy-17" {
		t.Fatal("policy version or idempotency behavior changed")
	}
	if len(b.charges) != 2 || b.charges[0].IdempotencyKey != "run/node" || b.charges[0].InputHash != b.charges[1].InputHash || b.charges[0].Capability != ref || b.charges[0].Reserved <= 0 {
		t.Fatalf("budget charge identity was not stable: %+v", b.charges)
	}
}

func TestServiceDenialFailsClosedBeforeProvider(t *testing.T) {
	provider := &testProvider{fn: func(context.Context, catalog.Manifest, json.RawMessage, string) (json.RawMessage, error) {
		t.Fatal("denied call reached provider")
		return nil, nil
	}}
	s, auth, budget, limiter, _, audit := newTestService(t, provider)
	auth.err = errors.New("policy revoked in pinned version")
	_, err := s.Invoke(serviceContext(t), CapabilityRef{Name: "contract.update_status", Version: 2}, json.RawMessage(`{"status":"approved"}`), "key")
	var invocation *InvocationError
	if !errors.As(err, &invocation) || invocation.Class != ErrorPolicyDenied {
		t.Fatalf("wrong denial: %v", err)
	}
	if budget.calls != 0 || limiter.calls != 0 || provider.calls != 0 || len(audit.events) != 1 || audit.events[0].ErrorCode != "policy_denied" {
		t.Fatal("denial did not stop downstream work and audit")
	}
}

func TestServiceRejectsChangedInputForIdempotencyKey(t *testing.T) {
	provider := &testProvider{fn: func(context.Context, catalog.Manifest, json.RawMessage, string) (json.RawMessage, error) {
		return json.RawMessage(`{"ok":true}`), nil
	}}
	s, _, _, _, _, _ := newTestService(t, provider)
	ref := CapabilityRef{Name: "contract.update_status", Version: 2}
	if _, err := s.Invoke(serviceContext(t), ref, json.RawMessage(`{"status":"approved"}`), "same"); err != nil {
		t.Fatal(err)
	}
	_, err := s.Invoke(serviceContext(t), ref, json.RawMessage(`{"status":"rejected"}`), "same")
	var invocation *InvocationError
	if !errors.As(err, &invocation) || invocation.Class != ErrorFatal {
		t.Fatalf("changed idempotency request should be rejected: %v", err)
	}
	if provider.calls != 1 {
		t.Fatalf("changed request reached provider %d times", provider.calls)
	}
}

func TestProviderFailureForKeyedCommandUsesStableRetryClass(t *testing.T) {
	provider := &testProvider{fn: func(context.Context, catalog.Manifest, json.RawMessage, string) (json.RawMessage, error) {
		return nil, errors.New("transport closed after request")
	}}
	s, _, _, _, _, _ := newTestService(t, provider)
	_, err := s.Invoke(serviceContext(t), CapabilityRef{Name: "contract.update_status", Version: 2}, json.RawMessage(`{"status":"approved"}`), "stable")
	var invocation *InvocationError
	if !errors.As(err, &invocation) || invocation.Class != ErrorOutcomeUnknown {
		t.Fatalf("command transport failure must be outcome_unknown: %v", err)
	}
}
