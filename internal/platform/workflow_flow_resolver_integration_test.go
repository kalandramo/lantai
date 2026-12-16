//go:build integration

package platform

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/kalandramo/lantai/internal/execctx"
)

func integrationPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("LANTAI_TEST_DB_DSN")
	if dsn == "" {
		t.Fatal("LANTAI_TEST_DB_DSN is required")
	}
	pool, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	var version int
	if err := pool.QueryRow(t.Context(), "SELECT current_setting('server_version_num')::int").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version < 160000 || version >= 170000 {
		t.Fatalf("expected PG16, got %d", version)
	}
	return pool
}

func TestWorkflowFlowResolverPinnedVersionAndRLS(t *testing.T) {
	pool := integrationPool(t)
	ctx := t.Context()
	tenant, workspace, flowID := integrationUUID(t), integrationUUID(t), integrationUUID(t)
	definition := testFlowDefinition(t, "end")
	if _, err := pool.Exec(ctx, "INSERT INTO cp.flows (tenant_id,flow_id,workspace_id,name,created_at) VALUES ($1,$2,$3,'demo',now())", tenant, flowID, workspace); err != nil {
		t.Fatal(err)
	}
	for _, version := range []int64{7, 8} {
		if _, err := pool.Exec(ctx, "INSERT INTO cp.flow_versions (tenant_id,flow_id,version,definition,content_hash,published_by,published_at) VALUES ($1,$2,$3,$4,$5,$6,now())", tenant, flowID, version, definition, []byte{0}, integrationUUID(t)); err != nil {
			t.Fatal(err)
		}
	}
	// Published fixture versions remain immutable until the dedicated database is removed.
	role := "resolver_it_" + strings.ReplaceAll(integrationUUID(t), "-", "")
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
	if _, err := pool.Exec(ctx, "GRANT SELECT ON cp.flows, cp.flow_versions TO "+role); err != nil {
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
	resolve := NewWorkflowFlowResolver(reader)
	ec := execctx.ExecContext{TenantID: tenant, WorkspaceID: workspace, Principal: execctx.Principal{ID: "resolver-test", Kind: execctx.PrincipalService}, TraceID: "resolver-test", PolicyVer: "policy-1", DataClass: execctx.DataClassInternal, Deadline: time.Now().Add(time.Minute)}
	ctx = execctx.MustInject(ctx, ec)
	flow, err := resolve(ctx, "demo", 7)
	if err != nil {
		t.Fatal(err)
	}
	if flow.Version != 7 {
		t.Fatalf("resolved latest version instead of pinned 7: %d", flow.Version)
	}
	for _, version := range []int64{6, 9} {
		if _, err := resolve(ctx, "demo", version); !errors.Is(err, ErrFlowVersionNotFound) {
			t.Fatalf("missing version %d: %v", version, err)
		}
	}
	for _, scope := range []execctx.ExecContext{
		func() execctx.ExecContext { c := ec; c.TenantID = integrationUUID(t); return c }(),
		func() execctx.ExecContext { c := ec; c.WorkspaceID = integrationUUID(t); return c }(),
	} {
		if _, err := resolve(execctx.MustInject(ctx, scope), "demo", 7); !errors.Is(err, ErrFlowVersionNotFound) {
			t.Fatalf("cross-scope resolver returned definition: %v", err)
		}
	}
	// The application role cannot read the catalog without an RLS tenant setting.
	var visible int
	err = reader.QueryRow(ctx, "SELECT count(*) FROM cp.flow_versions WHERE tenant_id=$1", tenant).Scan(&visible)
	if err != nil {
		// SET LOCAL can leave an empty custom setting after transaction end;
		// the policy rejects its UUID cast before any row can be returned.
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "22P02" {
			t.Fatal(err)
		}
	}
	if err == nil && visible != 0 {
		t.Fatalf("RLS leaked %d versions without tenant setting", visible)
	}
}
