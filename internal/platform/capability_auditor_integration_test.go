//go:build integration

package platform

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kalandramo/lantai/internal/capability/broker"
	"github.com/kalandramo/lantai/internal/execctx"
)

func TestPostgresCapabilityAuditorSerializesHashChainAndScopesByTenant(t *testing.T) {
	pool := integrationPool(t)
	ctx := t.Context()
	tenantA, tenantB := integrationUUID(t), integrationUUID(t)
	failTenant := integrationUUID(t)
	workspace, run, principal := integrationUUID(t), integrationUUID(t), integrationUUID(t)
	deadline := time.Now().UTC().Add(time.Minute)
	makeContext := func(tenant string) context.Context {
		ec := execctx.ExecContext{TenantID: tenant, WorkspaceID: workspace, RunID: run, NodeID: "audit", Attempt: 1, Principal: execctx.Principal{ID: principal, Kind: execctx.PrincipalService}, TraceID: "capability-auditor-it", PolicyVer: "audit-policy@1", DataClass: execctx.DataClassInternal, Deadline: deadline}
		return execctx.MustInject(ctx, ec)
	}
	auditor, err := NewPostgresCapabilityAuditor(pool)
	if err != nil {
		t.Fatal(err)
	}
	functionName := "cap_audit_fail_" + strings.ReplaceAll(integrationUUID(t), "-", "")
	triggerName := functionName + "_trigger"
	functionSQL := fmt.Sprintf("CREATE FUNCTION public.%s() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.tenant_id = '%s'::uuid THEN RAISE EXCEPTION 'injected capability audit failure'; END IF; RETURN NEW; END $$", functionName, failTenant)
	if _, err := pool.Exec(ctx, functionSQL); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "CREATE TRIGGER "+triggerName+" BEFORE INSERT ON aud.audit_events FOR EACH ROW EXECUTE FUNCTION public."+functionName+"()"); err != nil {
		_, _ = pool.Exec(ctx, "DROP FUNCTION public."+functionName+"()")
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DROP TRIGGER IF EXISTS "+triggerName+" ON aud.audit_events")
		_, _ = pool.Exec(context.Background(), "DROP FUNCTION IF EXISTS public."+functionName+"()")
	})
	if _, err := auditor.Record(makeContext(failTenant), broker.AuditRecord{Capability: "demo.read@1", Outcome: "succeeded"}); err == nil {
		t.Fatal("injected audit insert failure was ignored")
	}
	var rolledBackHeads, rolledBackEvents int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM aud.chain_heads WHERE tenant_id=$1", failTenant).Scan(&rolledBackHeads); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM aud.audit_events WHERE tenant_id=$1", failTenant).Scan(&rolledBackEvents); err != nil {
		t.Fatal(err)
	}
	if rolledBackHeads != 0 || rolledBackEvents != 0 {
		t.Fatalf("failed audit transaction left rows: heads=%d events=%d", rolledBackHeads, rolledBackEvents)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, tenant := range []string{tenantA, tenantB} {
			if _, err := pool.Exec(cleanup, "DELETE FROM aud.audit_events WHERE tenant_id=$1", tenant); err != nil {
				t.Errorf("cleanup audit events: %v", err)
			}
			if _, err := pool.Exec(cleanup, "DELETE FROM aud.chain_heads WHERE tenant_id=$1", tenant); err != nil {
				t.Errorf("cleanup audit heads: %v", err)
			}
		}
	})

	const calls = 16
	var group sync.WaitGroup
	for range calls {
		group.Go(func() {
			if _, err := auditor.Record(makeContext(tenantA), broker.AuditRecord{Capability: "demo.read@1", Outcome: "succeeded", IdempotencyKey: "private-key"}); err != nil {
				t.Errorf("record tenant A event: %v", err)
			}
		})
	}
	group.Wait()
	if _, err := auditor.Record(makeContext(tenantB), broker.AuditRecord{Capability: "demo.read@1", Outcome: "policy_denied", ErrorCode: "policy_denied"}); err != nil {
		t.Fatal(err)
	}

	rows, err := pool.Query(ctx, "SELECT seq,occurred_at,type,payload,prev_hash,hash FROM aud.audit_events WHERE tenant_id=$1 ORDER BY seq", tenantA)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var previous = make([]byte, sha256.Size)
	var count int
	for rows.Next() {
		var seq int64
		var occurredAt time.Time
		var eventType string
		var rawPayload, prevHash, hash []byte
		if err := rows.Scan(&seq, &occurredAt, &eventType, &rawPayload, &prevHash, &hash); err != nil {
			t.Fatal(err)
		}
		if seq != int64(count+1) || eventType != capabilityAuditEventType || string(prevHash) != string(previous) {
			t.Fatalf("broken chain at seq=%d type=%s", seq, eventType)
		}
		var payload capabilityAuditPayload
		if err := json.Unmarshal(rawPayload, &payload); err != nil {
			t.Fatal(err)
		}
		canonical, err := capabilityAuditCanonicalJSON(capabilityAuditHashInput{Type: eventType, Payload: payload, Seq: seq, OccurredAt: occurredAt.UTC().Format(time.RFC3339Nano)})
		if err != nil {
			t.Fatal(err)
		}
		expected := sha256.Sum256(append(append([]byte(nil), previous...), canonical...))
		if string(hash) != string(expected[:]) {
			t.Fatalf("audit hash mismatch at seq=%d", seq)
		}
		previous = append(previous[:0], hash...)
		count++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if count != calls {
		t.Fatalf("tenant A audit rows = %d, want %d", count, calls)
	}
	var lastSeq int64
	var lastHash []byte
	if err := pool.QueryRow(ctx, "SELECT last_seq,last_hash FROM aud.chain_heads WHERE tenant_id=$1", tenantA).Scan(&lastSeq, &lastHash); err != nil {
		t.Fatal(err)
	}
	if lastSeq != calls || string(lastHash) != string(previous) {
		t.Fatalf("chain head mismatch: seq=%d hash_matches=%v", lastSeq, string(lastHash) == string(previous))
	}

	role := "cap_audit_it_" + strings.ReplaceAll(integrationUUID(t), "-", "")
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
	if _, err := pool.Exec(ctx, "GRANT USAGE ON SCHEMA aud TO "+role); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "GRANT SELECT,INSERT,UPDATE ON aud.chain_heads TO "+role); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "GRANT SELECT,INSERT ON aud.audit_events TO "+role); err != nil {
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
	tx, err := reader.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, "SELECT set_config('lantai.tenant_id',$1,true)", tenantA); err != nil {
		t.Fatal(err)
	}
	var visible int
	if err := tx.QueryRow(ctx, "SELECT count(*) FROM aud.audit_events WHERE tenant_id=$1", tenantB).Scan(&visible); err != nil {
		t.Fatal(err)
	}
	if visible != 0 {
		t.Fatalf("tenant A saw %d tenant B audit rows", visible)
	}
	if _, err := tx.Exec(ctx, "UPDATE aud.chain_heads SET last_seq=999 WHERE tenant_id=$1", tenantB); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, "SELECT last_seq FROM aud.chain_heads WHERE tenant_id=$1", tenantB).Scan(&lastSeq); err != nil {
		t.Fatal(err)
	}
	if lastSeq != 1 {
		t.Fatalf("cross-tenant update changed tenant B head to %d", lastSeq)
	}
}
