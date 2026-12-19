//go:build integration

package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kalandramo/lantai/internal/execctx"
	"github.com/kalandramo/lantai/internal/workflow/interpreter"
)

func TestTaskLeaseLifecycleAndAtomicCompletion(t *testing.T) {
	dsn := os.Getenv("LANTAI_TEST_DB_DSN")
	if dsn == "" {
		t.Fatal("LANTAI_TEST_DB_DSN is required; integration coverage must not silently skip")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	admin, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	var version int
	if err := admin.QueryRow(ctx, "SELECT current_setting('server_version_num')::int").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version < 160000 || version >= 170000 {
		t.Fatalf("expected PG16, got %d", version)
	}

	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	role := "lantai_claim_it_" + hex.EncodeToString(suffix[:])
	if _, err := admin.Exec(ctx, "CREATE ROLE "+role+" NOSUPERUSER BYPASSRLS"); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := admin.Exec(cleanup, "DROP OWNED BY "+role); err != nil {
			t.Error(err)
		}
		if _, err := admin.Exec(cleanup, "DROP ROLE "+role); err != nil {
			t.Error(err)
		}
	}()
	if _, err := admin.Exec(ctx, "GRANT USAGE ON SCHEMA wf TO "+role); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, "GRANT SELECT, UPDATE ON wf.tasks TO "+role); err != nil {
		t.Fatal(err)
	}
	signalRole := "lantai_signal_it_" + hex.EncodeToString(suffix[:])
	if _, err := admin.Exec(ctx, "CREATE ROLE "+signalRole+" NOSUPERUSER NOBYPASSRLS"); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := admin.Exec(cleanup, "DROP OWNED BY "+signalRole); err != nil {
			t.Error(err)
		}
		if _, err := admin.Exec(cleanup, "DROP ROLE "+signalRole); err != nil {
			t.Error(err)
		}
	}()
	if _, err := admin.Exec(ctx, "GRANT USAGE ON SCHEMA wf TO "+signalRole); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, "GRANT SELECT, UPDATE ON wf.runs TO "+signalRole); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, "GRANT SELECT, INSERT ON wf.signals TO "+signalRole); err != nil {
		t.Fatal(err)
	}

	tenantID, workspaceID := "a2000000-0000-4000-8000-000000000001", "b3000000-0000-4000-8000-000000000002"
	runID, flowID, taskID := "c4000000-0000-4000-8000-000000000003", "d5000000-0000-4000-8000-000000000004", "e6000000-0000-4000-8000-000000000005"
	at := time.Date(2026, 12, 15, 10, 30, 0, 0, time.UTC)
	initial := interpreter.State{RunID: runID, TenantID: tenantID, WorkspaceID: workspaceID, FlowName: "lease", FlowVersion: 1, Status: interpreter.StatusRunning}
	_, err = admin.Exec(ctx, "INSERT INTO wf.runs (tenant_id,run_id,workspace_id,flow_id,flow_version,policy_ver,state,context,trigger_id,principal,created_at,updated_at) VALUES ($1,$2,$3,$4,1,'policy-1','Running',$5,'integration','{}'::jsonb,$6,$6)", tenantID, runID, workspaceID, flowID, initial, at)
	if err != nil {
		t.Fatal(err)
	}
	_, err = admin.Exec(ctx, "INSERT INTO wf.tasks (task_id,tenant_id,run_id,node_id,iteration_key,attempt,queue,payload,run_at,created_at) VALUES ($1,$2,$3,'review','',1,'capability','{}'::jsonb,clock_timestamp()-interval '1 second',$4)", taskID, tenantID, runID, at)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, table := range workflowTenantTables {
			if _, err := admin.Exec(cleanup, "DELETE FROM wf."+table+" WHERE tenant_id=$1", tenantID); err != nil {
				t.Error(err)
			}
		}
	}()

	claimer := roleTransactionSource{pool: admin, role: role}
	first, err := ClaimTasks(ctx, claimer, "capability", "worker-a", 1, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 1 || first[0].Lease.TaskID != taskID || first[0].TenantID != tenantID {
		t.Fatalf("unexpected claim: %+v", first)
	}
	second, err := ClaimTasks(ctx, claimer, "capability", "worker-b", 1, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if len(second) != 0 {
		t.Fatalf("leased task was claimed twice: %+v", second)
	}

	ec := execctx.ExecContext{TenantID: tenantID, WorkspaceID: workspaceID, RunID: runID, NodeID: "review", Attempt: 1, Principal: execctx.Principal{ID: "worker-a", Kind: execctx.PrincipalService}, TraceID: "lease-test", PolicyVer: "policy-1", DataClass: execctx.DataClassInternal, Deadline: at.Add(2 * time.Hour)}
	ctx, err = execctx.Inject(ctx, ec)
	if err != nil {
		t.Fatal(err)
	}
	signalApp := roleTransactionSource{pool: admin, role: signalRole}
	inserted, err := ReceiveSignal(ctx, signalApp, "approval", "callback-1", []byte("{\"approved\":true}"), at)
	if err != nil || !inserted {
		t.Fatalf("first signal delivery was not persisted: inserted=%t err=%v", inserted, err)
	}
	inserted, err = ReceiveSignal(ctx, signalApp, "approval", "callback-1", []byte("{\"approved\":false}"), at.Add(time.Second))
	if err != nil || inserted {
		t.Fatalf("duplicate signal was not deduplicated: inserted=%t err=%v", inserted, err)
	}
	var signalCount int
	if err := admin.QueryRow(ctx, "SELECT count(*) FROM wf.signals WHERE tenant_id=$1 AND run_id=$2 AND name='approval' AND dedup_key='callback-1' AND payload=$3::jsonb AND received_at=$4", tenantID, runID, "{\"approved\":true}", at).Scan(&signalCount); err != nil || signalCount != 1 {
		t.Fatalf("duplicate delivery changed original signal: count=%d err=%v", signalCount, err)
	}
	otherEC := ec
	otherEC.TenantID = "a2000000-0000-4000-8000-000000000009"
	otherCtx, err := execctx.Inject(ctx, otherEC)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ReceiveSignal(otherCtx, signalApp, "approval", "callback-2", []byte("{}"), at); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("cross-tenant Run must be invisible to signal receiver, got %v", err)
	}
	renewed, err := RenewTaskLease(ctx, admin, first[0].Lease, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if !renewed.Until.After(first[0].Lease.Until) {
		t.Fatalf("renewal did not advance lease: %v -> %v", first[0].Lease.Until, renewed.Until)
	}
	if err := ReleaseTaskLease(ctx, admin, first[0].Lease); !errors.Is(err, ErrTaskLeaseLost) {
		t.Fatalf("old lease handle must be fenced, got %v", err)
	}
	if err := ReleaseTaskLease(ctx, admin, renewed); err != nil {
		t.Fatal(err)
	}

	second, err = ClaimTasks(ctx, claimer, "capability", "worker-b", 1, time.Hour)
	if err != nil || len(second) != 1 {
		t.Fatalf("released task was not claimable: %+v %v", second, err)
	}
	if _, err := admin.Exec(ctx, "UPDATE wf.tasks SET lease_until=clock_timestamp()-interval '1 second' WHERE tenant_id=$1 AND task_id=$2", tenantID, taskID); err != nil {
		t.Fatal(err)
	}
	third, err := ClaimTasks(ctx, claimer, "capability", "worker-c", 1, time.Hour)
	if err != nil || len(third) != 1 || third[0].Lease.Worker != "worker-c" {
		t.Fatalf("expired task was not reclaimed: %+v %v", third, err)
	}

	ec.Principal.ID = "worker-c"
	ctx, err = execctx.Inject(ctx, ec)
	if err != nil {
		t.Fatal(err)
	}
	next := initial.Clone()
	next.Seq = 1
	tr := interpreter.Transition{State: next, Commands: []interpreter.Command{
		&interpreter.AppendRunEvent{Seq: 1, EventKind: interpreter.EvNodeSucceeded, NodeID: "review", Attempt: 1, OccurredAt: at, Payload: []byte("{}")},
		&interpreter.SetRunStatus{Status: interpreter.StatusRunning, At: at},
	}}
	bad := tr
	bad.Commands = append(append([]interpreter.Command(nil), tr.Commands...), &interpreter.ScheduleTimer{TimerID: "bad", NodeID: "review", Purpose: "invalid", FireAt: at})
	if err := ApplyTaskTransition(ctx, admin, third[0].Lease, bad, 0, at); err == nil {
		t.Fatal("invalid command must roll back task completion")
	}
	var tasks, events int
	if err := admin.QueryRow(ctx, "SELECT count(*) FROM wf.tasks WHERE tenant_id=$1 AND task_id=$2", tenantID, taskID).Scan(&tasks); err != nil {
		t.Fatal(err)
	}
	if err := admin.QueryRow(ctx, "SELECT count(*) FROM wf.run_events WHERE tenant_id=$1 AND run_id=$2", tenantID, runID).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if tasks != 1 || events != 0 {
		t.Fatalf("failed transition partially committed: tasks=%d events=%d", tasks, events)
	}
	if err := ApplyTaskTransition(ctx, admin, third[0].Lease, tr, 0, at); err != nil {
		t.Fatal(err)
	}
	if err := admin.QueryRow(ctx, "SELECT count(*) FROM wf.tasks WHERE tenant_id=$1 AND task_id=$2", tenantID, taskID).Scan(&tasks); err != nil {
		t.Fatal(err)
	}
	if err := admin.QueryRow(ctx, "SELECT count(*) FROM wf.run_events WHERE tenant_id=$1 AND run_id=$2", tenantID, runID).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if tasks != 0 || events != 1 {
		t.Fatalf("transition did not atomically consume task: tasks=%d events=%d", tasks, events)
	}
}
