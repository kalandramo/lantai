package platform

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/kalandramo/lantai/internal/execctx"
	"github.com/kalandramo/lantai/internal/sandbox/egressproxy"
)

func TestEgressAuditFieldsCarryTrustedExecutionIdentity(t *testing.T) {
	ec := execctx.ExecContext{
		TenantID: "tenant-a", WorkspaceID: "workspace-a",
		Principal: execctx.Principal{ID: "plugin-host", Kind: execctx.PrincipalService},
		RunID:     "run-a", NodeID: "node-a", Attempt: 2, TraceID: "trace-a",
		PolicyVer: "policy-a", DataClass: execctx.DataClassInternal,
		Deadline: time.Now().Add(time.Minute),
	}
	ctx := execctx.MustInject(context.Background(), ec)
	args := egressAuditArgs(ctx, egressproxy.AuditEvent{Host: "api.example.com", Port: 443, Outcome: "response", StatusCode: http.StatusOK})
	fields := make(map[string]any, len(args)/2)
	for i := 0; i+1 < len(args); i += 2 {
		key, ok := args[i].(string)
		if ok {
			fields[key] = args[i+1]
		}
	}
	for key, want := range map[string]any{
		"tenant_id": "tenant-a", "workspace_id": "workspace-a",
		"principal_id": "plugin-host", "run_id": "run-a", "node_id": "node-a",
		"attempt": 2, "trace_id": "trace-a", "host": "api.example.com",
	} {
		if got := fields[key]; got != want {
			t.Errorf("audit field %q = %#v, want %#v", key, got, want)
		}
	}
	unauthenticated := egressAuditArgs(context.Background(), egressproxy.AuditEvent{Outcome: "unauthorized"})
	if len(unauthenticated) != 12 {
		t.Fatalf("unauthenticated audit fields = %d, want base event only", len(unauthenticated))
	}
}

func TestDeferredEgressProxyFailsClosedUntilReady(t *testing.T) {
	proxy := NewDeferredEgressProxy()
	req := httptest.NewRequest(http.MethodConnect, "http://proxy.example", nil)
	first := httptest.NewRecorder()
	proxy.ServeHTTP(first, req)
	if first.Code != http.StatusServiceUnavailable {
		t.Fatalf("unready status = %d, want 503", first.Code)
	}
	proxy.set(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	second := httptest.NewRecorder()
	proxy.ServeHTTP(second, req)
	if second.Code != http.StatusNoContent {
		t.Fatalf("ready status = %d, want 204", second.Code)
	}
}

func TestDeferredEgressProxyZeroValueFailsClosed(t *testing.T) {
	var proxy DeferredEgressProxy
	recorder := httptest.NewRecorder()
	proxy.ServeHTTP(recorder, httptest.NewRequest(http.MethodConnect, "http://proxy.example", nil))
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("zero-value status = %d, want 503", recorder.Code)
	}
}

func TestEgressProxyComponentInstallsAndClearsHandler(t *testing.T) {
	proxy := NewDeferredEgressProxy()
	var built egressproxy.Config
	component := NewEgressProxyComponent(EgressProxyComponentConfig{
		Handler:  proxy,
		TokenKey: []byte(strings.Repeat("k", 32)),
		Certificate: func(context.Context, string) (*tls.Certificate, error) {
			return nil, nil
		},
		Build: func(cfg egressproxy.Config) (http.Handler, error) {
			built = cfg
			return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }), nil
		},
	})
	if err := component.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if built.Authorize == nil || built.Certificate == nil || built.Audit == nil || built.OnFailure == nil {
		t.Fatal("component did not wire all proxy dependencies")
	}
	req := httptest.NewRequest(http.MethodConnect, "http://proxy.example", nil)
	ready := httptest.NewRecorder()
	proxy.ServeHTTP(ready, req)
	if ready.Code != http.StatusNoContent {
		t.Fatalf("installed status = %d, want 204", ready.Code)
	}
	if err := component.Dispose(context.Background()); err != nil {
		t.Fatal(err)
	}
	stopped := httptest.NewRecorder()
	proxy.ServeHTTP(stopped, req)
	if stopped.Code != http.StatusServiceUnavailable {
		t.Fatalf("disposed status = %d, want 503", stopped.Code)
	}
}

func TestEgressProxyComponentRunsRealFailClosedProxy(t *testing.T) {
	key := []byte(strings.Repeat("p", 32))
	deferred := NewDeferredEgressProxy()
	certificateCalls := 0
	type auditRecord struct {
		event egressproxy.AuditEvent
		ec    execctx.ExecContext
	}
	audits := make(chan auditRecord, 1)
	dialer := &egressComponentTestDialer{}
	component := NewEgressProxyComponent(EgressProxyComponentConfig{
		Handler:  deferred,
		TokenKey: key,
		Certificate: func(context.Context, string) (*tls.Certificate, error) {
			certificateCalls++
			return nil, nil
		},
		Audit: func(ctx context.Context, event egressproxy.AuditEvent) error {
			ec, err := execctx.FromContext(ctx)
			if err != nil {
				return err
			}
			audits <- auditRecord{event: event, ec: ec}
			return nil
		},
		Build: func(cfg egressproxy.Config) (http.Handler, error) {
			cfg.Resolver = egressComponentTestResolver{{IP: net.ParseIP("10.0.0.8")}}
			cfg.Dialer = dialer
			proxy, err := egressproxy.New(cfg)
			if err != nil {
				return nil, err
			}
			return proxy.Handler(), nil
		},
	})
	if err := component.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = component.Dispose(context.Background()) }()

	ec := execctx.ExecContext{
		TenantID: "tenant-a", WorkspaceID: "workspace-a",
		Principal: execctx.Principal{ID: "plugin-host", Kind: execctx.PrincipalService},
		RunID:     "run-a", NodeID: "node-a", Attempt: 1, TraceID: "trace-a",
		PolicyVer: "policy-a", DataClass: execctx.DataClassInternal,
		Deadline: time.Now().Add(time.Minute),
	}
	ctx := execctx.MustInject(context.Background(), ec)
	policy := egressproxy.Policy{Hosts: []string{"api.example.com"}, Ports: []uint16{443}}
	issuer, err := egressproxy.NewTokenAuthorizer(key)
	if err != nil {
		t.Fatal(err)
	}
	token, err := issuer.Issue(ctx, policy, 15*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(deferred)
	defer server.Close()
	proxyURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{
		Proxy:              http.ProxyURL(proxyURL),
		ProxyConnectHeader: http.Header{"Proxy-Authorization": []string{"Bearer " + token}},
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	response, requestErr := client.Get("https://api.example.com/private")
	if response != nil {
		_ = response.Body.Close()
	}
	if requestErr == nil {
		t.Fatal("proxy allowed a private DNS destination")
	}
	if certificateCalls != 0 {
		t.Fatalf("certificate provider calls = %d, want 0 for blocked destination", certificateCalls)
	}
	if dialer.called {
		t.Fatal("proxy dialed upstream for blocked destination")
	}
	select {
	case audit := <-audits:
		if audit.event.Outcome != "denied" || audit.event.StatusCode != http.StatusForbidden {
			t.Fatalf("denial audit = %+v", audit.event)
		}
		if audit.ec.TenantID != ec.TenantID || audit.ec.RunID != ec.RunID || audit.ec.NodeID != ec.NodeID {
			t.Fatalf("audit context = %+v, want tenant/run/node %q/%q/%q", audit.ec, ec.TenantID, ec.RunID, ec.NodeID)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("blocked request audit missing")
	}
}

type egressComponentTestResolver []net.IPAddr

func (r egressComponentTestResolver) LookupIPAddr(context.Context, string) ([]net.IPAddr, error) {
	return r, nil
}

type egressComponentTestDialer struct{ called bool }

func (d *egressComponentTestDialer) DialContext(context.Context, string, string) (net.Conn, error) {
	d.called = true
	return nil, errors.New("unexpected upstream dial")
}

func TestEgressProxyComponentRequiresTrustedConfiguration(t *testing.T) {
	t.Setenv("LANTAI_EGRESS_TOKEN_HMAC_KEY", "")
	t.Setenv("LANTAI_INTERNAL_RPC_HMAC_KEY", "")
	proxy := NewDeferredEgressProxy()
	component := NewEgressProxyComponent(EgressProxyComponentConfig{Handler: proxy})
	if err := component.Start(context.Background()); err == nil || !strings.Contains(err.Error(), "HMAC_KEY") {
		t.Fatalf("missing key error = %v", err)
	}
}

func TestEgressProxyComponentRejectsWeakKeys(t *testing.T) {
	t.Setenv("LANTAI_EGRESS_TOKEN_HMAC_KEY", "short")
	t.Setenv("LANTAI_INTERNAL_RPC_HMAC_KEY", strings.Repeat("i", 32))
	component := NewEgressProxyComponent(EgressProxyComponentConfig{Handler: NewDeferredEgressProxy()})
	if err := component.Start(context.Background()); err == nil || !strings.Contains(err.Error(), "LANTAI_EGRESS_TOKEN_HMAC_KEY") {
		t.Fatalf("weak explicit key error = %v", err)
	}

	t.Setenv("LANTAI_EGRESS_TOKEN_HMAC_KEY", "")
	t.Setenv("LANTAI_INTERNAL_RPC_HMAC_KEY", "short")
	component = NewEgressProxyComponent(EgressProxyComponentConfig{Handler: NewDeferredEgressProxy()})
	if err := component.Start(context.Background()); err == nil || !strings.Contains(err.Error(), "LANTAI_INTERNAL_RPC_HMAC_KEY") {
		t.Fatalf("weak fallback key error = %v", err)
	}
}

func TestEgressProxyComponentRejectsNilBuiltHandler(t *testing.T) {
	component := NewEgressProxyComponent(EgressProxyComponentConfig{
		Handler:  NewDeferredEgressProxy(),
		TokenKey: []byte(strings.Repeat("k", 32)),
		Certificate: func(context.Context, string) (*tls.Certificate, error) {
			return nil, nil
		},
		Build: func(egressproxy.Config) (http.Handler, error) { return nil, nil },
	})
	if err := component.Start(context.Background()); err == nil || !strings.Contains(err.Error(), "nil handler") {
		t.Fatalf("nil handler error = %v", err)
	}
}
