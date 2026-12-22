//go:build integration

package platform

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/kalandramo/lantai/internal/execctx"
	"github.com/kalandramo/lantai/internal/sandbox/manager"
)

type pluginAdmissionBackend struct {
	created  []manager.Instance
	policies []manager.NetworkPolicy
}

func (b *pluginAdmissionBackend) Create(_ context.Context, instance manager.Instance, spec manager.Spec) error {
	b.created = append(b.created, instance)
	b.policies = append(b.policies, spec.NetworkPolicy)
	return nil
}

func (*pluginAdmissionBackend) Destroy(context.Context, manager.Instance) error { return nil }

func TestPluginInstallScanVerifierGatesSandboxAdmission(t *testing.T) {
	db := integrationPool(t)
	ctx := t.Context()
	tenantA, tenantB := integrationUUID(t), integrationUUID(t)
	workspaceA, workspaceAOther := integrationUUID(t), integrationUUID(t)
	principal := integrationUUID(t)
	for _, tenant := range []string{tenantA, tenantB} {
		if _, err := db.Exec(ctx, "INSERT INTO cp.tenants (tenant_id,name,status,scheduler_weight,created_at) VALUES ($1,'plugin-admission-test','active',1,clock_timestamp())", tenant); err != nil {
			t.Fatal(err)
		}
	}
	for _, row := range []struct{ tenant, workspace string }{{tenantA, workspaceA}, {tenantA, workspaceAOther}} {
		if _, err := db.Exec(ctx, "INSERT INTO cp.workspaces (tenant_id,workspace_id,name,created_at) VALUES ($1,$2,$3,clock_timestamp())", row.tenant, row.workspace, "plugin-admission-"+row.workspace); err != nil {
			t.Fatal(err)
		}
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = db.Exec(cleanup, "DELETE FROM cp.plugin_installs WHERE tenant_id IN ($1,$2)", tenantA, tenantB)
		_, _ = db.Exec(cleanup, "DELETE FROM cp.workspaces WHERE tenant_id IN ($1,$2)", tenantA, tenantB)
		_, _ = db.Exec(cleanup, "DELETE FROM cp.tenants WHERE tenant_id IN ($1,$2)", tenantA, tenantB)
	}()

	type fixture struct {
		name, tenant, workspace, state, scan string
		digest                               []byte
	}
	fixtures := []fixture{
		{name: "allowed", tenant: tenantA, workspace: workspaceA, state: "active", scan: "passed", digest: bytesOf(0x11)},
		{name: "pending", tenant: tenantA, workspace: workspaceA, state: "installed", scan: "pending", digest: bytesOf(0x22)},
		{name: "failed", tenant: tenantA, workspace: workspaceA, state: "installed", scan: "failed", digest: bytesOf(0x33)},
		{name: "inactive", tenant: tenantA, workspace: workspaceA, state: "installed", scan: "passed", digest: bytesOf(0x44)},
		{name: "other_workspace", tenant: tenantA, workspace: workspaceAOther, state: "active", scan: "passed", digest: bytesOf(0x55)},
		{name: "other_tenant", tenant: tenantB, workspace: workspaceA, state: "active", scan: "passed", digest: bytesOf(0x66)},
	}
	for _, row := range fixtures {
		if _, err := db.Exec(ctx, "INSERT INTO cp.plugin_installs (tenant_id,install_id,workspace_id,package_ref,package_digest,scan_status,state,installed_at) VALUES ($1,$2,$3,$4,$5,$6,$7,clock_timestamp())", row.tenant, integrationUUID(t), row.workspace, row.name, row.digest, row.scan, row.state); err != nil {
			t.Fatalf("insert %s fixture: %v", row.name, err)
		}
	}
	if _, err := db.Exec(ctx, "INSERT INTO cp.plugin_installs (tenant_id,install_id,workspace_id,package_ref,package_digest,scan_status,state,installed_at) VALUES ($1,$2,$3,'invalid-active',$4,'pending','active',clock_timestamp())", tenantA, integrationUUID(t), workspaceA, bytesOf(0x77)); err == nil {
		t.Fatal("database accepted active plugin install without a passed scan")
	}

	backend := &pluginAdmissionBackend{}
	pool, err := NewPluginSandboxPool(db, backend, manager.PoolConfig{MaxTotal: 2, MaxPerTenant: 1, IdleTimeout: time.Minute})
	if err != nil {
		t.Fatalf("compose plugin sandbox pool: %v", err)
	}
	callContext := execctx.MustInject(ctx, execctx.ExecContext{
		TenantID: tenantA, WorkspaceID: workspaceA, Principal: execctx.Principal{ID: principal, Kind: execctx.PrincipalService},
		TraceID: "plugin-admission-test", PolicyVer: "policy@1", DataClass: execctx.DataClassInternal, Deadline: time.Now().Add(time.Minute),
	})
	if _, err := pool.Acquire(callContext, manager.Spec{PluginDigest: digestString(fixtures[0].digest), ScanStatus: manager.ScanPassed}); err != nil {
		t.Fatalf("active passed install was rejected: %v", err)
	}
	for _, row := range fixtures[1:] {
		t.Run(row.name, func(t *testing.T) {
			if _, err := pool.Acquire(callContext, manager.Spec{PluginDigest: digestString(row.digest), ScanStatus: manager.ScanPassed}); !errors.Is(err, manager.ErrScanNotPassed) {
				t.Fatalf("sandbox admission error = %v, want ErrScanNotPassed", err)
			}
		})
	}
	if len(backend.created) != 1 || backend.created[0].TenantID != tenantA || backend.policies[0] != manager.DenyAll {
		t.Fatalf("backend admission calls = %+v policies=%v; want one tenant-bound DenyAll instance", backend.created, backend.policies)
	}
	verifier, err := NewPluginInstallScanVerifier(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifier.VerifyPassed(callContext, "sha256:bad"); !errors.Is(err, ErrPluginInstallNotAdmissible) {
		t.Fatalf("malformed digest error = %v, want ErrPluginInstallNotAdmissible", err)
	}
}

func bytesOf(value byte) []byte {
	result := make([]byte, 32)
	for i := range result {
		result[i] = value
	}
	return result
}

func digestString(value []byte) string { return fmt.Sprintf("sha256:%s", hex.EncodeToString(value)) }
