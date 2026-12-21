//go:build integration

package platform

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kalandramo/lantai/internal/capability/broker"
	"github.com/kalandramo/lantai/internal/execctx"
)

func TestCapabilityCatalogBuiltinTenantIsolationAndConflict(t *testing.T) {
	pool := integrationPool(t)
	ctx := t.Context()
	tenantA, tenantB := integrationUUID(t), integrationUUID(t)
	globalName := "it.global.c" + strings.ReplaceAll(integrationUUID(t), "-", "")
	privateName := "it.private.c" + strings.ReplaceAll(integrationUUID(t), "-", "")
	conflictName := "it.conflict.c" + strings.ReplaceAll(integrationUUID(t), "-", "")
	manifest := func(name string) string {
		return fmt.Sprintf("{\"name\":%q,\"version\":1,\"kind\":\"invoke\",\"summary\":\"integration capability\",\"side_effect\":\"query\",\"risk\":\"low\",\"input_schema\":{\"type\":\"object\",\"additionalProperties\":false},\"output_schema\":{\"type\":\"object\",\"additionalProperties\":false},\"data_class_out\":\"internal\",\"timeout_max\":\"10s\",\"provider\":{\"type\":\"connector\",\"ref\":\"integration\"}}", name)
	}
	insertGlobal := func(name string) {
		t.Helper()
		if _, err := pool.Exec(ctx, "INSERT INTO cp.capabilities (name,version,kind,manifest,content_hash,registered_at) VALUES ($1,1,'invoke',$2,$3,now())", name, manifest(name), []byte{1}); err != nil {
			t.Fatal(err)
		}
	}
	insertTenant := func(tenant, name string) {
		t.Helper()
		if _, err := pool.Exec(ctx, "INSERT INTO cp.tenant_capabilities (tenant_id,name,version,kind,manifest,content_hash,registered_at) VALUES ($1,$2,1,'invoke',$3,$4,now())", tenant, name, manifest(name), []byte{1}); err != nil {
			t.Fatal(err)
		}
	}
	insertGlobal(globalName)
	insertGlobal(conflictName)
	insertTenant(tenantA, privateName)
	insertTenant(tenantA, conflictName)

	role := "catalog_it_" + strings.ReplaceAll(integrationUUID(t), "-", "")
	if _, err := pool.Exec(ctx, "CREATE ROLE "+role+" NOSUPERUSER NOBYPASSRLS"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := pool.Exec(cleanup, "DROP OWNED BY "+role); err != nil {
			t.Error(err)
		}
		if _, err := pool.Exec(cleanup, "DROP ROLE "+role); err != nil {
			t.Error(err)
		}
	})
	if _, err := pool.Exec(ctx, "GRANT USAGE ON SCHEMA cp TO "+role); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "GRANT SELECT ON cp.capabilities, cp.tenant_capabilities TO "+role); err != nil {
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
	catalog, err := NewCapabilityCatalog(reader)
	if err != nil {
		t.Fatal(err)
	}
	callContext := func(tenant string) context.Context {
		ec := execctx.ExecContext{TenantID: tenant, WorkspaceID: integrationUUID(t), Principal: execctx.Principal{ID: integrationUUID(t), Kind: execctx.PrincipalService}, TraceID: "capability-catalog-it", PolicyVer: "policy-1", DataClass: execctx.DataClassInternal, Deadline: time.Now().Add(time.Minute)}
		return execctx.MustInject(ctx, ec)
	}
	for _, tenant := range []string{tenantA, tenantB} {
		got, err := catalog.Get(callContext(tenant), broker.CapabilityRef{Name: globalName, Version: 1})
		if err != nil || got.Manifest().Name != globalName {
			t.Fatalf("tenant %s global lookup: capability=%v err=%v", tenant, got, err)
		}
	}
	if _, err := catalog.Get(callContext(tenantA), broker.CapabilityRef{Name: privateName, Version: 1}); err != nil {
		t.Fatalf("tenant private capability unavailable: %v", err)
	}
	if _, err := catalog.Get(callContext(tenantB), broker.CapabilityRef{Name: privateName, Version: 1}); !errors.Is(err, broker.ErrCapabilityNotFound) {
		t.Fatalf("tenant B received tenant A capability: %v", err)
	}
	if _, err := catalog.Get(callContext(tenantA), broker.CapabilityRef{Name: conflictName, Version: 1}); !errors.Is(err, ErrCapabilityCatalogConflict) {
		t.Fatalf("global/tenant collision was not rejected: %v", err)
	}
	if _, err := catalog.Get(context.Background(), broker.CapabilityRef{Name: globalName, Version: 1}); err == nil {
		t.Fatal("lookup without ExecContext succeeded")
	}
}
