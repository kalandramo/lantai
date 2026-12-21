//go:build integration

package platform

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kalandramo/lantai/internal/capability/catalog"
	"github.com/kalandramo/lantai/internal/execctx"
)

func TestCapabilityPolicyAuthorizerUsesPinnedTenantPolicyWithRLS(t *testing.T) {
	pool := integrationPool(t)
	ctx := t.Context()
	tenantA, tenantB, policyID := integrationUUID(t), integrationUUID(t), integrationUUID(t)
	allow := []byte(`{"schema_version":1,"rules":[{"effect":"allow","capability":"crm.contact.read@1","when":"principal.kind == 'user'"}]}`)
	deny := []byte(`{"schema_version":1,"rules":[{"effect":"deny","capability":"crm.contact.read@1","when":"true"}]}`)
	for _, row := range []struct {
		tenant   string
		version  int64
		document string
	}{{tenantA, 1, string(allow)}, {tenantA, 2, string(deny)}, {tenantB, 1, string(deny)}} {
		if _, err := pool.Exec(ctx, `INSERT INTO cp.policies (tenant_id,policy_id,version,document,created_by,created_at) VALUES ($1,$2,$3,$4,$5,now())`, row.tenant, policyID, row.version, row.document, integrationUUID(t)); err != nil {
			t.Fatal(err)
		}
	}
	role := "policy_it_" + strings.ReplaceAll(integrationUUID(t), "-", "")
	if _, err := pool.Exec(ctx, "CREATE ROLE "+role+" NOSUPERUSER NOBYPASSRLS"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := pool.Exec(cleanupCtx, "DROP OWNED BY "+role); err != nil {
			t.Error(err)
		}
		if _, err := pool.Exec(cleanupCtx, "DROP ROLE "+role); err != nil {
			t.Error(err)
		}
	})
	if _, err := pool.Exec(ctx, "GRANT USAGE ON SCHEMA cp TO "+role); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "GRANT SELECT, UPDATE, DELETE ON cp.policies TO "+role); err != nil {
		t.Fatal(err)
	}
	cfg, err := pgxpool.ParseConfig(os.Getenv("LANTAI_TEST_DB_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["role"] = role
	reader, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reader.Close)
	authorizer, err := NewCapabilityPolicyAuthorizer(reader)
	if err != nil {
		t.Fatal(err)
	}
	ec := execctx.ExecContext{TenantID: tenantA, WorkspaceID: integrationUUID(t), RunID: integrationUUID(t), NodeID: "lookup", Attempt: 1, TraceID: "policy-authorizer-it", Principal: execctx.Principal{ID: integrationUUID(t), Kind: execctx.PrincipalUser}, PolicyVer: policyID + "@1", DataClass: execctx.DataClassInternal, Deadline: time.Now().Add(time.Minute)}
	callCtx := execctx.MustInject(ctx, ec)
	manifest := catalog.Manifest{Name: "crm.contact.read", Version: 1, Kind: "invoke", SideEffect: "query", Risk: "low", DataClassOut: "internal"}
	if err := authorizer.Authorize(callCtx, manifest); err != nil {
		t.Fatalf("pinned tenant allow should pass: %v", err)
	}
	newerVersion := ec
	newerVersion.PolicyVer = policyID + "@2"
	if err := authorizer.Authorize(execctx.MustInject(ctx, newerVersion), manifest); !errors.Is(err, ErrCapabilityPolicyDenied) {
		t.Fatalf("newer policy version must not replace the Run-pinned allow: %v", err)
	}
	otherTenant := ec
	otherTenant.TenantID = tenantB
	if err := authorizer.Authorize(execctx.MustInject(ctx, otherTenant), manifest); !errors.Is(err, ErrCapabilityPolicyDenied) {
		t.Fatalf("tenant B policy should deny: %v", err)
	}
	for _, query := range []string{"UPDATE cp.policies SET document='{}' WHERE tenant_id=$1 AND policy_id=$2 AND version=1", "DELETE FROM cp.policies WHERE tenant_id=$1 AND policy_id=$2 AND version=1"} {
		if _, err := reader.Exec(callCtx, query, tenantA, policyID); err == nil {
			t.Fatalf("published policy mutation unexpectedly succeeded: %s", query)
		}
	}
	var visible int
	err = reader.QueryRow(ctx, "SELECT count(*) FROM cp.policies WHERE tenant_id=$1", tenantA).Scan(&visible)
	if err == nil && visible != 0 {
		t.Fatalf("RLS exposed %d policy rows without tenant scope", visible)
	}
}
