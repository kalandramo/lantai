package gvisor

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/kalandramo/lantai/internal/sandbox/manager"
)

type testResolver string

func (r testResolver) RootFS(context.Context, string) (string, error) { return string(r), nil }

type testRuntime struct {
	calls [][]string
	fail  map[string]error
}

func (r *testRuntime) Run(_ context.Context, args ...string) error {
	r.calls = append(r.calls, append([]string(nil), args...))
	if len(args) > 0 {
		return r.fail[args[0]]
	}
	return nil
}

func TestCreateWritesIsolatedDenyAllOCIConfigAndDestroyRemovesBundle(t *testing.T) {
	root := t.TempDir()
	rootfs := filepath.Join(root, "rootfs")
	if err := os.Mkdir(rootfs, 0o700); err != nil {
		t.Fatal(err)
	}
	runtime := &testRuntime{fail: map[string]error{}}
	bundleRoot := filepath.Join(root, "bundles")
	backend, err := New(Config{BundleRoot: bundleRoot, Runtime: runtime, Resolver: testResolver(rootfs), ProcessArgs: []string{"/deno", "run"}})
	if err != nil {
		t.Fatal(err)
	}
	instance := manager.Instance{ID: "instance-a", TenantID: "tenant-a", PluginDigest: "sha256:abc", NetworkPolicy: manager.DenyAll}
	spec := manager.Spec{PluginDigest: "sha256:abc", NetworkPolicy: manager.DenyAll, Limits: manager.Limits{CPUQuotaMicros: 250000, MemoryBytes: 64 << 20, ProcessLimit: 12, FileDescriptorLimit: 48, DiskBytes: 8 << 20}}
	if err := backend.Create(context.Background(), instance, spec); err != nil {
		t.Fatal(err)
	}
	key := runtimeID(instance.TenantID, instance.ID)
	bundle := filepath.Join(bundleRoot, key)
	data, err := os.ReadFile(filepath.Join(bundle, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cfg ociConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	if !cfg.Root.Readonly || cfg.Root.Path != rootfs {
		t.Fatalf("root config = %+v", cfg.Root)
	}
	if cfg.Linux.Resources.Memory.Limit != 64<<20 || cfg.Linux.Resources.CPU.Quota != 250000 || cfg.Linux.Resources.CPU.Period != 1_000_000 || cfg.Linux.Resources.Pids.Limit != 12 {
		t.Fatalf("OCI resource limits = %+v", cfg.Linux.Resources)
	}
	if len(cfg.Process.Rlimits) != 1 || cfg.Process.Rlimits[0].Type != "RLIMIT_NOFILE" || cfg.Process.Rlimits[0].Hard != 48 || cfg.Process.Rlimits[0].Soft != 48 {
		t.Fatalf("OCI file descriptor limit = %+v", cfg.Process.Rlimits)
	}
	if len(cfg.Mounts) != 1 || cfg.Mounts[0].Destination != "/tmp" || !reflect.DeepEqual(cfg.Mounts[0].Options, []string{"nosuid", "nodev", "noexec", "mode=1777", "size=8388608"}) {
		t.Fatalf("OCI scratch mount = %+v", cfg.Mounts)
	}
	if got, want := runtime.calls[0], []string{"-network=none", "create", "--bundle", bundle, key}; !reflect.DeepEqual(got, want) {
		t.Fatalf("create args = %v, want %v", got, want)
	}
	if err := backend.Destroy(context.Background(), instance); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(bundle); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("bundle remains after destroy: %v", err)
	}
}

func TestCreateRejectsProxyPolicyWithoutProvisionedNetworkNamespace(t *testing.T) {
	root := t.TempDir()
	runtime := &testRuntime{fail: map[string]error{}}
	backend, err := New(Config{BundleRoot: filepath.Join(root, "bundles"), Runtime: runtime, Resolver: testResolver(root), ProcessArgs: []string{"/deno"}})
	if err != nil {
		t.Fatal(err)
	}
	err = backend.Create(context.Background(), manager.Instance{ID: "i", TenantID: "t"}, manager.Spec{PluginDigest: "sha256:abc", NetworkPolicy: manager.EgressProxyOnly, AllowedHosts: []string{"example.com"}, Limits: manager.Limits{CPUQuotaMicros: 500000, MemoryBytes: 256 << 20, ProcessLimit: 32, FileDescriptorLimit: 128, DiskBytes: 64 << 20}})
	if !errors.Is(err, ErrUnsupportedNetwork) {
		t.Fatalf("proxy policy error = %v", err)
	}
	if len(runtime.calls) != 0 {
		t.Fatalf("runtime called for unsupported policy: %v", runtime.calls)
	}
}

func TestCreateStartFailureDeletesRuntimeAndBundle(t *testing.T) {
	root := t.TempDir()
	rootfs := filepath.Join(root, "rootfs")
	if err := os.Mkdir(rootfs, 0o700); err != nil {
		t.Fatal(err)
	}
	runtime := &testRuntime{fail: map[string]error{"start": errors.New("start failed")}}
	bundleRoot := filepath.Join(root, "bundles")
	backend, err := New(Config{BundleRoot: bundleRoot, Runtime: runtime, Resolver: testResolver(rootfs), ProcessArgs: []string{"/deno"}})
	if err != nil {
		t.Fatal(err)
	}
	err = backend.Create(context.Background(), manager.Instance{ID: "i", TenantID: "t"}, manager.Spec{PluginDigest: "sha256:abc", NetworkPolicy: manager.DenyAll, Limits: manager.Limits{CPUQuotaMicros: 500000, MemoryBytes: 256 << 20, ProcessLimit: 32, FileDescriptorLimit: 128, DiskBytes: 64 << 20}})
	if err == nil {
		t.Fatal("expected start failure")
	}
	if len(runtime.calls) != 3 || !reflect.DeepEqual(runtime.calls[2], []string{"delete", "--force", runtimeID("t", "i")}) {
		t.Fatalf("runtime cleanup calls = %v", runtime.calls)
	}
	if _, err := os.Stat(filepath.Join(bundleRoot, runtimeID("t", "i"))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed bundle remains: %v", err)
	}
}

func TestCreateFailureAttemptsRuntimeAndBundleCleanup(t *testing.T) {
	root := t.TempDir()
	rootfs := filepath.Join(root, "rootfs")
	if err := os.Mkdir(rootfs, 0o700); err != nil {
		t.Fatal(err)
	}
	runtime := &testRuntime{fail: map[string]error{"-network=none": errors.New("create failed after partial setup")}}
	bundleRoot := filepath.Join(root, "bundles")
	backend, err := New(Config{BundleRoot: bundleRoot, Runtime: runtime, Resolver: testResolver(rootfs), ProcessArgs: []string{"/deno"}})
	if err != nil {
		t.Fatal(err)
	}
	instance := manager.Instance{ID: "i", TenantID: "t"}
	err = backend.Create(context.Background(), instance, manager.Spec{PluginDigest: "sha256:abc", NetworkPolicy: manager.DenyAll, Limits: manager.Limits{CPUQuotaMicros: 500000, MemoryBytes: 256 << 20, ProcessLimit: 32, FileDescriptorLimit: 128, DiskBytes: 64 << 20}})
	if err == nil {
		t.Fatal("expected runtime create failure")
	}
	if len(runtime.calls) != 2 || !reflect.DeepEqual(runtime.calls[1], []string{"delete", "--force", runtimeID("t", "i")}) {
		t.Fatalf("runtime cleanup calls = %v", runtime.calls)
	}
	if _, err := os.Stat(filepath.Join(bundleRoot, runtimeID("t", "i"))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed bundle remains: %v", err)
	}
}

func TestCreateRejectsDuplicateTenantInstanceWithoutReplacingBundle(t *testing.T) {
	root := t.TempDir()
	rootfs := filepath.Join(root, "rootfs")
	if err := os.Mkdir(rootfs, 0o700); err != nil {
		t.Fatal(err)
	}
	runtime := &testRuntime{fail: map[string]error{}}
	bundleRoot := filepath.Join(root, "bundles")
	backend, err := New(Config{BundleRoot: bundleRoot, Runtime: runtime, Resolver: testResolver(rootfs), ProcessArgs: []string{"/deno"}})
	if err != nil {
		t.Fatal(err)
	}
	instance := manager.Instance{ID: "same-id", TenantID: "tenant-a"}
	spec := manager.Spec{PluginDigest: "sha256:abc", NetworkPolicy: manager.DenyAll, Limits: manager.Limits{CPUQuotaMicros: 500000, MemoryBytes: 256 << 20, ProcessLimit: 32, FileDescriptorLimit: 128, DiskBytes: 64 << 20}}
	if err := backend.Create(context.Background(), instance, spec); err != nil {
		t.Fatal(err)
	}
	callCount := len(runtime.calls)
	if err := backend.Create(context.Background(), instance, spec); !errors.Is(err, ErrInstanceExists) {
		t.Fatalf("duplicate create error = %v", err)
	}
	if len(runtime.calls) != callCount {
		t.Fatalf("duplicate create reached runtime: %v", runtime.calls[callCount:])
	}
	if _, err := os.Stat(filepath.Join(bundleRoot, runtimeID(instance.TenantID, instance.ID), "config.json")); err != nil {
		t.Fatalf("existing bundle was replaced or removed: %v", err)
	}
	if runtimeID("tenant-a", "same-id") == runtimeID("tenant-b", "same-id") {
		t.Fatal("same instance id in separate tenants shares a runtime id")
	}
}

func TestDestroyAfterManagerRestartRemovesDeterministicBundle(t *testing.T) {
	root := t.TempDir()
	rootfs := filepath.Join(root, "rootfs")
	if err := os.Mkdir(rootfs, 0o700); err != nil {
		t.Fatal(err)
	}
	bundleRoot := filepath.Join(root, "bundles")
	instance := manager.Instance{ID: "instance", TenantID: "tenant"}
	limits := manager.Limits{CPUQuotaMicros: 500_000, MemoryBytes: 256 << 20, ProcessLimit: 32, FileDescriptorLimit: 128, DiskBytes: 64 << 20}
	first, err := New(Config{BundleRoot: bundleRoot, Runtime: &testRuntime{fail: map[string]error{}}, Resolver: testResolver(rootfs), ProcessArgs: []string{"/deno"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Create(context.Background(), instance, manager.Spec{PluginDigest: "sha256:abc", NetworkPolicy: manager.DenyAll, Limits: limits}); err != nil {
		t.Fatal(err)
	}
	second, err := New(Config{BundleRoot: bundleRoot, Runtime: &testRuntime{fail: map[string]error{}}, Resolver: testResolver(rootfs), ProcessArgs: []string{"/deno"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := second.Destroy(context.Background(), instance); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(bundleRoot, runtimeID(instance.TenantID, instance.ID))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("bundle remains after restart cleanup: %v", err)
	}
}
