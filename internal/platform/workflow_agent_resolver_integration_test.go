//go:build integration

package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kalandramo/lantai/internal/capability/broker"
	"github.com/kalandramo/lantai/internal/execctx"
)

func TestWorkflowAgentResolverLoadsPinnedTenantVersion(t *testing.T) {
	db := integrationPool(t)
	ctx := t.Context()
	tenantA, tenantB, workspaceA, workspaceB := integrationUUID(t), integrationUUID(t), integrationUUID(t), integrationUUID(t)
	agentA, agentB := integrationUUID(t), integrationUUID(t)
	name := "resolver-" + integrationUUID(t)
	definition := func(model string) string {
		return fmt.Sprintf(`{"model_policy":{"primary":{"tier":%q}},"capabilities":[],"limits":{"max_steps":4,"max_tool_calls":2,"max_tokens":200,"max_cost_cny":0.5,"timeout":"30s"},"output":{"schema":"result-v1","on_schema_violation":{"retry":1}}}`, model)
	}
	for _, row := range []struct{ tenant, workspace, id, model string }{{tenantA, workspaceA, agentA, "reasoning"}, {tenantB, workspaceB, agentB, "standard"}} {
		if _, err := db.Exec(ctx, "INSERT INTO cp.agent_defs(tenant_id,agent_id,workspace_id,name,created_at) VALUES($1,$2,$3,$4,now())", row.tenant, row.id, row.workspace, name); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(ctx, "INSERT INTO cp.agent_versions(tenant_id,agent_id,version,definition,content_hash,published_at) VALUES($1,$2,3,$3::jsonb,$4,now())", row.tenant, row.id, definition(row.model), []byte{1}); err != nil {
			t.Fatal(err)
		}
	}
	role := "agent_resolver_" + strings.ReplaceAll(integrationUUID(t), "-", "")
	if _, err := db.Exec(ctx, "CREATE ROLE "+role+" NOSUPERUSER NOBYPASSRLS"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if _, err := db.Exec(cleanup, "DROP OWNED BY "+role); err != nil {
			t.Error(err)
		}
		if _, err := db.Exec(cleanup, "DROP ROLE "+role); err != nil {
			t.Error(err)
		}
	})
	if _, err := db.Exec(ctx, "GRANT USAGE ON SCHEMA cp TO "+role); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, "GRANT SELECT ON cp.agent_defs, cp.agent_versions TO "+role); err != nil {
		t.Fatal(err)
	}
	config, err := pgxpool.ParseConfig(os.Getenv("LANTAI_TEST_DB_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	config.ConnConfig.RuntimeParams["role"] = role
	reader, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reader.Close)
	t.Cleanup(func() {
		for _, row := range []struct{ tenant, id string }{{tenantA, agentA}, {tenantB, agentB}} {
			if _, err := db.Exec(context.Background(), "DELETE FROM cp.agent_versions WHERE tenant_id=$1 AND agent_id=$2", row.tenant, row.id); err != nil {
				t.Error(err)
			}
			if _, err := db.Exec(context.Background(), "DELETE FROM cp.agent_defs WHERE tenant_id=$1 AND agent_id=$2", row.tenant, row.id); err != nil {
				t.Error(err)
			}
		}
	})
	resolver := NewWorkflowAgentDefinitionResolver(reader, func(_ context.Context, raw json.RawMessage) (string, error) {
		var p struct {
			Tier string `json:"tier"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return "", err
		}
		return p.Tier, nil
	}, func(context.Context, string) (json.RawMessage, error) {
		return json.RawMessage(`{"type":"object"}`), nil
	}, func(context.Context, broker.CapabilityRef) (broker.SideEffectKind, error) {
		return broker.SideEffectQuery, nil
	})
	call := func(tenant, workspace string) context.Context {
		return execctx.MustInject(ctx, execctx.ExecContext{TenantID: tenant, WorkspaceID: workspace, Principal: execctx.Principal{ID: integrationUUID(t), Kind: execctx.PrincipalService}, TraceID: "agent-resolver-it", PolicyVer: "policy-1", DataClass: execctx.DataClassInternal, Deadline: time.Now().Add(time.Minute)})
	}
	gotA, err := resolver(call(tenantA, workspaceA), name, 3)
	if err != nil {
		t.Fatal(err)
	}
	if gotA.ID != agentA || gotA.Model != "reasoning" || gotA.SchemaRef != "result-v1" {
		t.Fatalf("wrong pinned definition: %+v", gotA)
	}
	if _, err := resolver(call(tenantB, workspaceA), name, 3); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("cross-tenant/workspace version was visible: %v", err)
	}
	gotB, err := resolver(call(tenantB, workspaceB), name, 3)
	if err != nil || gotB.ID != agentB || gotB.Model != "standard" {
		t.Fatalf("tenant B version mismatch: %+v %v", gotB, err)
	}
}
