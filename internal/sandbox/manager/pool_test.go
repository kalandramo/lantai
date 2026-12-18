package manager

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/kalandramo/lantai/internal/execctx"
)

type poolBackend struct {
	mu          sync.Mutex
	created     []Instance
	destroyed   []Instance
	createErr   error
	destroyErr  error
	createGate  <-chan struct{}
	createStart chan struct{}
}

func (b *poolBackend) Create(ctx context.Context, instance Instance, _ Spec) error {
	if b.createStart != nil {
		select {
		case b.createStart <- struct{}{}:
		default:
		}
	}
	if b.createGate != nil {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-b.createGate:
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.created = append(b.created, instance)
	return b.createErr
}

func (b *poolBackend) Destroy(ctx context.Context, instance Instance) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("cleanup must have a deadline")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.destroyed = append(b.destroyed, instance)
	return b.destroyErr
}

func (b *poolBackend) counts() (int, int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.created), len(b.destroyed)
}

func newTestPool(t *testing.T, backend *poolBackend, scans ScanVerifier, cfg PoolConfig) *Pool {
	t.Helper()
	m, err := New(backend, scans)
	if err != nil {
		t.Fatal(err)
	}
	pool, err := NewPool(m, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return pool
}

func poolSpec() Spec { return Spec{PluginDigest: "sha256:abc", ScanStatus: ScanPassed} }

func poolConfig() PoolConfig {
	return PoolConfig{MaxTotal: 8, MaxPerTenant: 4, IdleTimeout: time.Minute}
}

func TestPoolWarmCheckoutIsSingleUseAndRechecksScan(t *testing.T) {
	backend := &poolBackend{}
	scans := &fakeScanVerifier{}
	pool := newTestPool(t, backend, scans, poolConfig())
	ctx, spec := sandboxContext("tenant-a"), poolSpec()
	if count, err := pool.Warm(ctx, spec, 1); err != nil || count != 1 {
		t.Fatalf("warm = %d, %v", count, err)
	}
	if count, err := pool.Warm(ctx, spec, 1); err != nil || count != 0 {
		t.Fatalf("already warm = %d, %v", count, err)
	}
	scans.err = errors.New("plugin revoked")
	if _, err := pool.Acquire(ctx, spec); !errors.Is(err, ErrScanNotPassed) {
		t.Fatalf("revoked warm checkout = %v", err)
	}
	scans.err = nil
	lease, err := pool.Acquire(ctx, spec)
	if err != nil || !lease.Warm() {
		t.Fatalf("warm checkout = %v, %v", lease, err)
	}
	if created, _ := backend.counts(); created != 1 {
		t.Fatalf("warm checkout created %d instances", created)
	}
	if err := pool.Release(ctx, lease); err != nil {
		t.Fatal(err)
	}
	if err := pool.Release(ctx, lease); !errors.Is(err, ErrInvalidLease) {
		t.Fatalf("double release = %v", err)
	}
	next, err := pool.Acquire(ctx, spec)
	if err != nil || next.Warm() || next.Instance().ID == lease.Instance().ID {
		t.Fatalf("used sandbox was reused: %v, %v", next, err)
	}
	if err := pool.Release(ctx, next); err != nil {
		t.Fatal(err)
	}
	if created, destroyed := backend.counts(); created != 2 || destroyed != 2 {
		t.Fatalf("created=%d destroyed=%d", created, destroyed)
	}
}

func TestPoolWarmWaitsForReadinessBeforeCheckout(t *testing.T) {
	backend := &poolBackend{}
	readyEntered := make(chan struct{}, 1)
	readyRelease := make(chan struct{})
	cfg := poolConfig()
	cfg.Ready = func(ctx context.Context, instance Instance) error {
		if instance.ID == "" {
			return ErrInvalidSpec
		}
		readyEntered <- struct{}{}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-readyRelease:
			return nil
		}
	}
	pool := newTestPool(t, backend, &fakeScanVerifier{}, cfg)
	ctx, spec := sandboxContext("tenant-a"), poolSpec()
	warmDone := make(chan error, 1)
	go func() {
		_, err := pool.Warm(ctx, spec, 1)
		warmDone <- err
	}()
	<-readyEntered
	select {
	case err := <-warmDone:
		t.Fatalf("Warm returned before readiness completed: %v", err)
	default:
	}
	close(readyRelease)
	if err := <-warmDone; err != nil {
		t.Fatal(err)
	}
	lease, err := pool.Acquire(ctx, spec)
	if err != nil || !lease.Warm() {
		t.Fatalf("ready instance was not available as a warm lease: %v, %v", lease, err)
	}
	if err := pool.Release(ctx, lease); err != nil {
		t.Fatal(err)
	}
}

func TestPoolReadinessFailureDestroysCreatedInstance(t *testing.T) {
	backend := &poolBackend{}
	readinessErr := errors.New("host did not become ready")
	cfg := poolConfig()
	cfg.Ready = func(context.Context, Instance) error { return readinessErr }
	pool := newTestPool(t, backend, &fakeScanVerifier{}, cfg)
	if _, err := pool.Warm(sandboxContext("tenant-a"), poolSpec(), 1); !errors.Is(err, readinessErr) {
		t.Fatalf("readiness failure = %v", err)
	}
	if created, destroyed := backend.counts(); created != 1 || destroyed != 1 {
		t.Fatalf("readiness failure cleanup: created=%d destroyed=%d", created, destroyed)
	}
}

func TestPoolNeverSharesWarmInstancesAcrossScopeOrSpecification(t *testing.T) {
	tests := []struct {
		name   string
		change func(*execctx.ExecContext, *Spec)
	}{
		{"tenant", func(ec *execctx.ExecContext, _ *Spec) { ec.TenantID = "tenant-b" }},
		{"workspace", func(ec *execctx.ExecContext, _ *Spec) { ec.WorkspaceID = "workspace-b" }},
		{"principal", func(ec *execctx.ExecContext, _ *Spec) { ec.Principal.ID = "operator-b" }},
		{"policy", func(ec *execctx.ExecContext, _ *Spec) { ec.PolicyVer = "p2" }},
		{"data class", func(ec *execctx.ExecContext, _ *Spec) { ec.DataClass = execctx.DataClassRestricted }},
		{"plugin", func(_ *execctx.ExecContext, spec *Spec) { spec.PluginDigest = "sha256:other" }},
		{"limits", func(_ *execctx.ExecContext, spec *Spec) { spec.Limits.MemoryBytes = 32 << 20 }},
		{"network", func(_ *execctx.ExecContext, spec *Spec) {
			spec.NetworkPolicy, spec.AllowedHosts = EgressProxyOnly, []string{"example.com"}
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			backend := &poolBackend{}
			pool := newTestPool(t, backend, &fakeScanVerifier{}, poolConfig())
			ctx, spec := sandboxContext("tenant-a"), poolSpec()
			if _, err := pool.Warm(ctx, spec, 1); err != nil {
				t.Fatal(err)
			}
			ec, err := execctx.FromContext(ctx)
			if err != nil {
				t.Fatal(err)
			}
			test.change(&ec, &spec)
			otherCtx := execctx.MustInject(context.Background(), ec)
			lease, err := pool.Acquire(otherCtx, spec)
			if err != nil || lease.Warm() {
				t.Fatalf("cross-scope/spec warm hit: %v, %v", lease, err)
			}
			if test.name == "tenant" {
				if err := pool.Release(ctx, lease); !errors.Is(err, ErrInvalidLease) {
					t.Fatalf("cross-tenant release = %v", err)
				}
			} else if err := pool.Release(otherCtx, lease); err != nil {
				t.Fatalf("same-tenant release across scope = %v", err)
			}
			if test.name == "tenant" {
				if err := pool.Release(otherCtx, lease); err != nil {
					t.Fatalf("owning tenant release = %v", err)
				}
			}
		})
	}
}

func TestPoolCanonicalizesAllowlistAndDefaultsWithoutMutatingCaller(t *testing.T) {
	pool := newTestPool(t, &poolBackend{}, &fakeScanVerifier{}, poolConfig())
	ctx, spec := sandboxContext("tenant-a"), poolSpec()
	spec.NetworkPolicy = EgressProxyOnly
	spec.AllowedHosts = []string{"z.example", "a.example", "a.example"}
	if _, err := pool.Warm(ctx, spec, 1); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(spec.AllowedHosts, []string{"z.example", "a.example", "a.example"}) {
		t.Fatal("caller-owned allowlist changed")
	}
	spec.AllowedHosts = []string{"a.example", "z.example"}
	spec.Limits.MemoryBytes = 256 << 20
	lease, err := pool.Acquire(ctx, spec)
	if err != nil || !lease.Warm() {
		t.Fatalf("equivalent spec missed warm pool: %v, %v", lease, err)
	}
	spec.AllowedHosts = []string{"other.example"}
	other, err := pool.Acquire(ctx, spec)
	if err != nil || other.Warm() {
		t.Fatalf("different allowlist hit warm pool: %v, %v", other, err)
	}
}

func TestPoolReapsOnlyExpiredUnusedInstancesInCurrentTenant(t *testing.T) {
	now := time.Now()
	cfg := poolConfig()
	cfg.Now = func() time.Time { return now }
	backend := &poolBackend{}
	pool := newTestPool(t, backend, &fakeScanVerifier{}, cfg)
	ctxA, ctxB, spec := sandboxContext("tenant-a"), sandboxContext("tenant-b"), poolSpec()
	if _, err := pool.Warm(ctxA, spec, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Warm(ctxB, spec, 1); err != nil {
		t.Fatal(err)
	}
	lease, err := pool.Acquire(ctxA, spec)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	if n, err := pool.Reap(ctxA); err != nil || n != 1 {
		t.Fatalf("tenant A reap = %d, %v", n, err)
	}
	if _, destroyed := backend.counts(); destroyed != 1 {
		t.Fatalf("destroyed %d instances, want only tenant A idle instance", destroyed)
	}
	if err := pool.Release(ctxA, lease); err != nil {
		t.Fatalf("active instance was reaped: %v", err)
	}
	if n, err := pool.Reap(ctxB); err != nil || n != 1 {
		t.Fatalf("tenant B reap = %d, %v", n, err)
	}
}

func TestPoolExpiredCheckoutCreatesFreshSandboxAtCapacity(t *testing.T) {
	now := time.Now()
	cfg := PoolConfig{MaxTotal: 1, MaxPerTenant: 1, IdleTimeout: time.Second, Now: func() time.Time { return now }}
	backend := &poolBackend{}
	pool := newTestPool(t, backend, &fakeScanVerifier{}, cfg)
	ctx, spec := sandboxContext("tenant-a"), poolSpec()
	if _, err := pool.Warm(ctx, spec, 1); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Second)
	lease, err := pool.Acquire(ctx, spec)
	if err != nil || lease.Warm() {
		t.Fatalf("expired checkout = %v, %v", lease, err)
	}
	if created, destroyed := backend.counts(); created != 2 || destroyed != 1 {
		t.Fatalf("created=%d destroyed=%d", created, destroyed)
	}
}

func TestPoolFailedDestroyRetainsCapacityAndCanBeRetriedAfterCancellation(t *testing.T) {
	backend := &poolBackend{}
	cfg := PoolConfig{MaxTotal: 1, MaxPerTenant: 1, IdleTimeout: time.Minute}
	pool := newTestPool(t, backend, &fakeScanVerifier{}, cfg)
	ctx, spec := sandboxContext("tenant-a"), poolSpec()
	lease, err := pool.Acquire(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	backend.destroyErr = errors.New("runtime unavailable")
	if err := pool.Release(ctx, lease); err == nil {
		t.Fatal("expected destroy failure")
	}
	if _, err := pool.Warm(ctx, spec, 1); err == nil {
		t.Fatal("warm unexpectedly proceeded after cleanup failure")
	}
	if created, _ := backend.counts(); created != 1 {
		t.Fatalf("failed cleanup allowed another sandbox: created=%d", created)
	}
	backend.destroyErr = nil
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := pool.Release(canceled, lease); err != nil {
		t.Fatalf("canceled request prevented bounded cleanup: %v", err)
	}
	if _, err := pool.Acquire(ctx, spec); err != nil {
		t.Fatalf("successful cleanup did not free capacity: %v", err)
	}
}

func TestPoolFailedCreateReleasesReservation(t *testing.T) {
	backend := &poolBackend{createErr: errors.New("runtime failed")}
	cfg := PoolConfig{MaxTotal: 1, MaxPerTenant: 1, IdleTimeout: time.Minute}
	pool := newTestPool(t, backend, &fakeScanVerifier{}, cfg)
	ctx, spec := sandboxContext("tenant-a"), poolSpec()
	if _, err := pool.Acquire(ctx, spec); err == nil {
		t.Fatal("expected create failure")
	}
	backend.createErr = nil
	if _, err := pool.Acquire(ctx, spec); err != nil {
		t.Fatalf("failed create leaked reservation: %v", err)
	}
}

func TestPoolConcurrentCreatesRespectTenantAndGlobalCapacity(t *testing.T) {
	gate := make(chan struct{})
	backend := &poolBackend{createGate: gate}
	// Each request uses its own scan verifier call through a concurrency-safe no-op.
	pool := newTestPool(t, backend, passedScan{}, PoolConfig{MaxTotal: 3, MaxPerTenant: 2, IdleTimeout: time.Minute})
	type result struct {
		tenant string
		lease  *Lease
		err    error
	}
	results := make(chan result, 30)
	var wg sync.WaitGroup
	var unblockOnce sync.Once
	unblock := func() { unblockOnce.Do(func() { close(gate) }) }
	defer unblock()
	for i := range 30 {
		tenant := "tenant-a"
		if i%2 != 0 {
			tenant = "tenant-b"
		}
		wg.Go(func() {
			lease, err := pool.Acquire(sandboxContext(tenant), poolSpec())
			results <- result{tenant: tenant, lease: lease, err: err}
		})
	}
	// Blocked creates must already count: the other 27 calls fail immediately.
	for range 27 {
		select {
		case result := <-results:
			if !errors.Is(result.err, ErrPoolCapacity) {
				t.Fatalf("reservation capacity error = %v", result.err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("concurrent creates exceeded reservation capacity")
		}
	}
	unblock()
	wg.Wait()
	counts := make(map[string]int)
	for range 3 {
		result := <-results
		if result.err != nil {
			t.Fatal(result.err)
		}
		counts[result.tenant]++
	}
	if counts["tenant-a"] > 2 || counts["tenant-b"] > 2 {
		t.Fatalf("per-tenant capacity exceeded: %v", counts)
	}
	if created, _ := backend.counts(); created != 3 {
		t.Fatalf("created = %d", created)
	}
}

func TestPoolConcurrentWarmWaitsForSingleReadySlot(t *testing.T) {
	gate, started := make(chan struct{}), make(chan struct{}, 1)
	backend := &poolBackend{createGate: gate, createStart: started}
	pool := newTestPool(t, backend, passedScan{}, poolConfig())
	ctx, spec := sandboxContext("tenant-a"), poolSpec()
	results := make(chan error, 2)
	go func() {
		_, err := pool.Warm(ctx, spec, 1)
		results <- err
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("first warm did not start")
	}
	go func() {
		_, err := pool.Warm(ctx, spec, 1)
		results <- err
	}()
	close(gate)
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	if created, _ := backend.counts(); created != 1 {
		t.Fatalf("concurrent warm created %d slots, want 1", created)
	}
}

type passedScan struct{}

func (passedScan) VerifyPassed(context.Context, string) error { return nil }
