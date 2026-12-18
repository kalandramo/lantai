package platform

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/kalandramo/lantai/internal/execctx"
	"github.com/kalandramo/lantai/internal/sandbox/manager"
)

type sandboxComponentBackend struct {
	mu        sync.Mutex
	created   []manager.Instance
	destroyed []manager.Instance
}

func (b *sandboxComponentBackend) Create(_ context.Context, instance manager.Instance, _ manager.Spec) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.created = append(b.created, instance)
	return nil
}

func (b *sandboxComponentBackend) Destroy(_ context.Context, instance manager.Instance) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.destroyed = append(b.destroyed, instance)
	return nil
}

type sandboxComponentScanVerifier struct{}

func (sandboxComponentScanVerifier) VerifyPassed(context.Context, string) error { return nil }

func sandboxComponentContext(tenant string) context.Context {
	return execctx.MustInject(context.Background(), execctx.ExecContext{
		TenantID: tenant, WorkspaceID: "workspace", Principal: execctx.Principal{ID: "component-test", Kind: execctx.PrincipalService},
		RunID: "run", NodeID: "node", Attempt: 1, TraceID: "trace", PolicyVer: "p1", DataClass: execctx.DataClassInternal,
		Deadline: time.Now().Add(time.Minute),
	})
}

func TestSandboxManagerComponentReapsDiscoveredTenants(t *testing.T) {
	backend := &sandboxComponentBackend{}
	m, err := manager.New(backend, sandboxComponentScanVerifier{})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	pool, err := manager.NewPool(m, manager.PoolConfig{MaxTotal: 2, MaxPerTenant: 1, IdleTimeout: time.Millisecond, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	tenantCtx := sandboxComponentContext("tenant-a")
	if _, err := pool.Warm(tenantCtx, manager.Spec{PluginDigest: "sha256:test", ScanStatus: manager.ScanPassed}, 1); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Second)
	component := NewSandboxManagerComponent(SandboxManagerConfig{
		Pool: pool, ReapInterval: time.Millisecond,
		TenantContexts: func(context.Context) ([]context.Context, error) { return []context.Context{tenantCtx}, nil },
	})
	if err := component.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = component.Dispose(context.Background()) })
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		backend.mu.Lock()
		destroyed := len(backend.destroyed)
		backend.mu.Unlock()
		if destroyed == 1 {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("sandbox manager component did not reap the discovered tenant")
}

func TestSandboxManagerComponentRequiresDependenciesAndStops(t *testing.T) {
	component := NewSandboxManagerComponent(SandboxManagerConfig{})
	if err := component.Start(context.Background()); err == nil || err.Error() != "platform: sandbox manager pool and tenant discovery are required" {
		t.Fatalf("missing dependencies = %v", err)
	}
	backend := &sandboxComponentBackend{}
	m, err := manager.New(backend, sandboxComponentScanVerifier{})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := manager.NewPool(m, manager.PoolConfig{MaxTotal: 1, MaxPerTenant: 1, IdleTimeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	component = NewSandboxManagerComponent(SandboxManagerConfig{Pool: pool, TenantContexts: func(context.Context) ([]context.Context, error) { return nil, nil }})
	if err := component.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := component.Start(context.Background()); err == nil {
		t.Fatal("second Start unexpectedly succeeded")
	}
	if err := component.Dispose(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := component.Dispose(context.Background()); err != nil {
		t.Fatal(err)
	}
}
