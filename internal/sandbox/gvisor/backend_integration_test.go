//go:build gvisor_integration

package gvisor

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kalandramo/lantai/internal/sandbox/manager"
)

type integrationResolver struct{}

func (integrationResolver) RootFS(context.Context, string) (string, error) { return "/", nil }

func TestRunscOCILifecycle(t *testing.T) {
	if os.Getenv("LANTAI_RUNSC_INTEGRATION") != "1" {
		t.Skip("set LANTAI_RUNSC_INTEGRATION=1 inside a privileged Linux host with runsc")
	}
	root := t.TempDir()
	backend, err := New(Config{
		BundleRoot:  filepath.Join(root, "bundles"),
		Resolver:    integrationResolver{},
		ProcessArgs: []string{"/bin/sleep", "30"},
	})
	if err != nil {
		t.Fatal(err)
	}
	instance := manager.Instance{ID: "runsc-integration", TenantID: "tenant-integration"}
	started := time.Now()
	if err := backend.Create(context.Background(), instance, manager.Spec{
		PluginDigest:  "sha256:integration-rootfs",
		NetworkPolicy: manager.DenyAll,
		Limits:        manager.Limits{CPUQuotaMicros: 500_000, MemoryBytes: 256 << 20, ProcessLimit: 32, FileDescriptorLimit: 128, DiskBytes: 64 << 20},
	}); err != nil {
		t.Fatal(err)
	}
	t.Logf("runsc OCI create and start latency: %s", time.Since(started))
	if err := backend.Destroy(context.Background(), instance); err != nil {
		t.Fatal(err)
	}
}
