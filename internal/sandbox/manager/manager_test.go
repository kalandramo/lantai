package manager

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/kalandramo/lantai/internal/execctx"
)

type fakeBackend struct {
	created   *Spec
	instance  Instance
	createErr error
	destroys  int
}

type fakeScanVerifier struct {
	err     error
	digests []string
}

func (s *fakeScanVerifier) VerifyPassed(_ context.Context, digest string) error {
	s.digests = append(s.digests, digest)
	return s.err
}

func (b *fakeBackend) Create(_ context.Context, instance Instance, spec Spec) error {
	b.instance = instance
	b.created = &spec
	return b.createErr
}
func (b *fakeBackend) Destroy(context.Context, Instance) error { b.destroys++; return nil }

func sandboxContext(tenant string) context.Context {
	ec := execctx.ExecContext{TenantID: tenant, WorkspaceID: "workspace", Principal: execctx.Principal{ID: "operator", Kind: execctx.PrincipalService}, TraceID: "trace", PolicyVer: "p1", DataClass: execctx.DataClassInternal, Deadline: time.Now().Add(time.Minute)}
	return execctx.MustInject(context.Background(), ec)
}

func TestCreateDefaultsToDenyAllAndRequiresPassedScan(t *testing.T) {
	backend := &fakeBackend{}
	scans := &fakeScanVerifier{}
	manager, err := New(backend, scans)
	if err != nil {
		t.Fatal(err)
	}
	spec := Spec{PluginDigest: "sha256:abc", ScanStatus: ScanPassed}
	instance, err := manager.Create(sandboxContext("tenant-a"), "instance-a", spec)
	if err != nil {
		t.Fatal(err)
	}
	if instance.NetworkPolicy != DenyAll || backend.created.NetworkPolicy != DenyAll {
		t.Fatalf("network policy = %q, want DenyAll", instance.NetworkPolicy)
	}
	if instance.TenantID != "tenant-a" {
		t.Fatalf("tenant = %q, want tenant-a", instance.TenantID)
	}
	if backend.created.Limits.MemoryBytes != 256<<20 || backend.created.Limits.OutputBytes != 1<<20 || backend.created.Limits.FileDescriptorLimit != 128 {
		t.Fatalf("defaults not applied: %+v", backend.created.Limits)
	}
	if len(scans.digests) != 1 || scans.digests[0] != spec.PluginDigest {
		t.Fatalf("scan verifier calls = %v", scans.digests)
	}
	if _, err := manager.Create(sandboxContext("tenant-a"), "instance-b", Spec{PluginDigest: "sha256:abc", ScanStatus: ScanPending}); !errors.Is(err, ErrScanNotPassed) {
		t.Fatalf("pending scan error = %v", err)
	}
}

func TestCreateRequiresExplicitAllowlistForProxyAndRejectsUnsafePolicy(t *testing.T) {
	manager, err := New(&fakeBackend{}, &fakeScanVerifier{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := sandboxContext("tenant-a")
	_, err = manager.Create(ctx, "instance", Spec{PluginDigest: "sha256:abc", ScanStatus: ScanPassed, NetworkPolicy: EgressProxyOnly})
	if !errors.Is(err, ErrInvalidSpec) {
		t.Fatalf("missing allowlist error = %v", err)
	}
	_, err = manager.Create(ctx, "instance", Spec{PluginDigest: "sha256:abc", ScanStatus: ScanPassed, NetworkPolicy: "allow_all"})
	if !errors.Is(err, ErrInvalidSpec) {
		t.Fatalf("unknown policy error = %v", err)
	}
}

func TestDestroyRejectsCrossTenantInstance(t *testing.T) {
	backend := &fakeBackend{}
	manager, err := New(backend, &fakeScanVerifier{})
	if err != nil {
		t.Fatal(err)
	}
	err = manager.Destroy(sandboxContext("tenant-a"), Instance{ID: "instance", TenantID: "tenant-b"})
	if !errors.Is(err, ErrInvalidSpec) {
		t.Fatalf("cross-tenant destroy error = %v", err)
	}
	if backend.destroys != 0 {
		t.Fatal("backend called for cross-tenant instance")
	}
}

func TestCreateRejectsUnverifiedScanStatus(t *testing.T) {
	backend := &fakeBackend{}
	manager, err := New(backend, &fakeScanVerifier{err: errors.New("scan record missing")})
	if err != nil {
		t.Fatal(err)
	}
	_, err = manager.Create(sandboxContext("tenant-a"), "instance", Spec{PluginDigest: "sha256:abc", ScanStatus: ScanPassed})
	if !errors.Is(err, ErrScanNotPassed) {
		t.Fatalf("unverified scan error = %v", err)
	}
	if backend.created != nil {
		t.Fatal("backend called for unverified plugin")
	}
}
