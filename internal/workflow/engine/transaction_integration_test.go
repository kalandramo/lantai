//go:build integration

package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/kalandramo/lantai/internal/execctx"
	"github.com/kalandramo/lantai/internal/workflow/interpreter"
)

func TestApplyTransitionPostgresAtomicityAndTenantRLS(t *testing.T) {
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
	role := "lantai_it_" + hex.EncodeToString(suffix[:])
	if _, err := admin.Exec(ctx, "CREATE ROLE "+role+" NOSUPERUSER NOBYPASSRLS"); err != nil {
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
	if _, err := admin.Exec(ctx, "GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA wf TO "+role); err != nil {
		t.Fatal(err)
	}

	tenantID := "a1000000-0000-4000-8000-000000000001"
	otherTenantID := "b2000000-0000-4000-8000-000000000002"
	workspaceID := "c3000000-0000-4000-8000-000000000003"
	runID := "d4000000-0000-4000-8000-000000000004"
	flowID := "e5000000-0000-4000-8000-000000000005"
	at := time.Now().UTC()
	_, err = admin.Exec(ctx, `INSERT INTO wf.runs
		(tenant_id,run_id,workspace_id,flow_id,flow_version,policy_ver,state,trigger_id,principal,created_at,updated_at)
		VALUES ($1,$2,$3,$4,1,'policy-1','Pending','integration', '{}'::jsonb,$5,$5)`, tenantID, runID, workspaceID, flowID, at)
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

	ec := execctx.ExecContext{TenantID: tenantID, WorkspaceID: workspaceID, Principal: execctx.Principal{ID: "integration-user", Kind: execctx.PrincipalService}, TraceID: "integration-trace", PolicyVer: "policy-1", DataClass: execctx.DataClassInternal, Deadline: at.Add(time.Minute)}
	ctx, err = execctx.Inject(ctx, ec)
	if err != nil {
		t.Fatal(err)
	}
	state := interpreter.State{RunID: runID, TenantID: tenantID, WorkspaceID: workspaceID, FlowName: "atomicity", FlowVersion: 1, Status: interpreter.StatusRunning, Seq: 1}
	tr := interpreter.Transition{State: state, Commands: []interpreter.Command{
		&interpreter.AppendRunEvent{Seq: 1, EventKind: interpreter.EvRunStarted, OccurredAt: at, Payload: json.RawMessage(`{}`)},
		&interpreter.SetRunStatus{Status: interpreter.StatusRunning, At: at},
		&interpreter.StartNodeExecution{NodeID: "review", Attempt: 1, StartedAt: at},
		&interpreter.ScheduleTimer{TimerID: "integration-wait", NodeID: "review", Purpose: "wait", FireAt: at.Add(time.Hour)},
		&interpreter.CreateHumanTask{HumanTaskID: "integration-approval", NodeID: "review", Assignee: json.RawMessage(`{"role":"legal"}`), FormRef: "forms/legal.json", DueAt: at.Add(time.Hour), CreatedAt: at},
		&interpreter.InvokeCapability{NodeID: "review", Attempt: 1, Capability: "contract.read@1", IdempotencyKey: "run/review"},
		&interpreter.PublishOutbox{Topic: "workflow.events", Key: "run.started", Payload: json.RawMessage(`{}`)},
	}}
	// The role switch is local to each transaction and cannot bypass RLS.
	app := roleTransactionSource{pool: admin, role: role}
	applyAsApp := func(transition interpreter.Transition, expected int64) error {
		return ApplyTransition(ctx, app, transition, expected, at)
	}
	if err := applyAsApp(tr, 0); err != nil {
		t.Fatal(err)
	}
	verifyCommitted := func(wantState interpreter.State, wantEvents, wantOutbox, wantVersion int) {
		t.Helper()
		var events, tasks, outbox, gotVersion int
		var lastSeq int64
		var snapshot []byte
		if err := admin.QueryRow(ctx, `SELECT count(*) FROM wf.run_events WHERE tenant_id=$1 AND run_id=$2`, tenantID, runID).Scan(&events); err != nil {
			t.Fatal(err)
		}
		if err := admin.QueryRow(ctx, `SELECT count(*) FROM wf.tasks WHERE tenant_id=$1 AND run_id=$2`, tenantID, runID).Scan(&tasks); err != nil {
			t.Fatal(err)
		}
		if err := admin.QueryRow(ctx, `SELECT count(*) FROM wf.outbox WHERE tenant_id=$1 AND topic='workflow.events'`, tenantID).Scan(&outbox); err != nil {
			t.Fatal(err)
		}
		if err := admin.QueryRow(ctx, `SELECT version FROM wf.runs WHERE tenant_id=$1 AND run_id=$2`, tenantID, runID).Scan(&gotVersion); err != nil {
			t.Fatal(err)
		}
		if err := admin.QueryRow(ctx, "SELECT context,last_event_seq FROM wf.runs WHERE tenant_id=$1 AND run_id=$2", tenantID, runID).Scan(&snapshot, &lastSeq); err != nil {
			t.Fatal(err)
		}
		var gotState interpreter.State
		if err := json.Unmarshal(snapshot, &gotState); err != nil {
			t.Fatal(err)
		}
		if events != wantEvents || tasks != 1 || outbox != wantOutbox || lastSeq != wantState.Seq || gotVersion != wantVersion || !reflect.DeepEqual(gotState, wantState) {
			t.Fatalf("events/tasks/outbox/seq/version=%d/%d/%d/%d/%d state=%+v; want %d/1/%d/%d/%d state=%+v", events, tasks, outbox, lastSeq, gotVersion, gotState, wantEvents, wantOutbox, wantState.Seq, wantVersion, wantState)
		}
	}
	verifyCommitted(state, 1, 1, 1)
	replayEC := ec
	replayEC.RunID = runID
	replayCtx, err := execctx.Inject(ctx, replayEC)
	if err != nil {
		t.Fatal(err)
	}
	events, err := ReadRunEvents(replayCtx, app)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Seq != 1 || events[0].Type != string(interpreter.EvRunStarted) || events[0].SchemaVersion != 0 {
		t.Fatalf("legacy event read projection mismatch: %+v", events)
	}
	if _, err := admin.Exec(ctx, `INSERT INTO wf.signals
		(signal_id,tenant_id,run_id,name,dedup_key,payload,received_at)
		VALUES (gen_random_uuid(),$1,$2,'approval','integration','{}'::jsonb,$3)`, tenantID, runID, at); err != nil {
		t.Fatal(err)
	}
	assertWorkflowTenantRLS(ctx, t, admin, role, tenantID, otherTenantID)
	if err := applyAsApp(tr, 0); !errors.Is(err, ErrConcurrentUpdate) {
		t.Fatalf("duplicate transition must conflict, got %v", err)
	}
	verifyCommitted(state, 1, 1, 1)
	// A stale version must roll back preceding event and outbox SQL writes.
	conflictState := state.Clone()
	conflictState.Seq = 2
	conflictState.Status = interpreter.StatusFailed
	conflict := interpreter.Transition{State: conflictState, Commands: []interpreter.Command{
		&interpreter.AppendRunEvent{Seq: 2, EventKind: interpreter.EvRunCancelled, OccurredAt: at.Add(time.Second), Payload: json.RawMessage(`{}`)},
		&interpreter.SetRunStatus{Status: interpreter.StatusFailed, At: at},
		&interpreter.PublishOutbox{Topic: "workflow.events", Key: "run.failed", Payload: json.RawMessage(`{}`)},
	}}
	if err := applyAsApp(conflict, 0); !errors.Is(err, ErrConcurrentUpdate) {
		t.Fatalf("expected version conflict, got %v", err)
	}
	verifyCommitted(state, 1, 1, 1)

	bad := conflict
	bad.Commands = append(append([]interpreter.Command(nil), conflict.Commands...),
		&interpreter.ScheduleTimer{TimerID: "invalid-purpose", NodeID: "review", Purpose: "invalid", FireAt: at})
	if err := applyAsApp(bad, 1); err == nil {
		t.Fatal("invalid timer kind must fail after earlier commands")
	}
	verifyCommitted(state, 1, 1, 1)

	// PostgreSQL terminates the connection after all writes and before commit.
	// A fresh connection must see only the previously committed transition.
	interrupted, err := app.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := NewApplier(interrupted).Apply(ctx, conflict, 1, at.Add(time.Second)); err != nil {
		_ = interrupted.Rollback(ctx)
		t.Fatal(err)
	}
	pid := interrupted.Conn().PgConn().PID()
	var terminated bool
	if err := admin.QueryRow(ctx, "SELECT pg_terminate_backend($1)", pid).Scan(&terminated); err != nil {
		t.Fatal(err)
	}
	if !terminated {
		t.Fatal("backend was not terminated")
	}
	if err := interrupted.Commit(ctx); err == nil {
		t.Fatal("terminated transaction unexpectedly committed")
	}
	verifyCommitted(state, 1, 1, 1)
	// Retrying with the last committed version recovers the complete transition.
	if err := applyAsApp(conflict, 1); err != nil {
		t.Fatalf("recover interrupted transition: %v", err)
	}
	verifyCommitted(conflictState, 2, 2, 2)

	// Two workers racing the same committed version must produce one complete
	// transition and one conflict, without duplicate event sequence numbers.
	race := conflict
	race.State = conflictState.Clone()
	race.State.Seq = 3
	race.Commands = []interpreter.Command{
		&interpreter.AppendRunEvent{Seq: 3, EventKind: interpreter.EvRunCancelled, OccurredAt: at.Add(2 * time.Second), Payload: json.RawMessage(`{}`)},
		&interpreter.SetRunStatus{Status: interpreter.StatusFailed, At: at},
		&interpreter.PublishOutbox{Topic: "workflow.events", Key: "run.race", Payload: json.RawMessage(`{}`)},
	}
	start := make(chan struct{})
	results := make(chan error, 2)
	for range 2 {
		go func() {
			select {
			case <-ctx.Done():
				results <- ctx.Err()
			case <-start:
				results <- applyAsApp(race, 2)
			}
		}()
	}
	close(start)
	committed, conflicted := 0, 0
	for range 2 {
		switch err := <-results; {
		case err == nil:
			committed++
		case errors.Is(err, ErrConcurrentUpdate):
			conflicted++
		default:
			t.Fatalf("unexpected concurrent transition error: %v", err)
		}
	}
	if committed != 1 || conflicted != 1 {
		t.Fatalf("commits/conflicts=%d/%d, want 1/1", committed, conflicted)
	}
	verifyCommitted(race.State, 3, 3, 3)
}

var workflowTenantTables = []string{"runs", "run_events", "run_events_default", "node_executions", "tasks", "timers", "signals", "outbox", "human_tasks", "capability_invocations"}

func assertWorkflowTenantRLS(ctx context.Context, t *testing.T, admin *pgxpool.Pool, role, owner, other string) {
	t.Helper()
	for _, tc := range []struct{ name, tenant string }{{"owner", owner}, {"other", other}, {"missing", ""}} {
		t.Run("RLS/"+tc.name, func(t *testing.T) {
			tx, err := (roleTransactionSource{pool: admin, role: role}).BeginTx(ctx, pgx.TxOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := tx.Exec(ctx, "SELECT set_config('lantai.tenant_id',$1,true)", tc.tenant); err != nil {
				t.Fatal(err)
			}
			for _, table := range workflowTenantTables {
				// Each probe has its own savepoint: policies may reject an empty
				// tenant setting as an invalid UUID instead of returning zero rows.
				probe, err := tx.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				var visible int
				// Intentionally omit tenant predicates to prove database RLS.
				err = probe.QueryRow(ctx, "SELECT count(*) FROM wf."+table).Scan(&visible)
				if rollbackErr := probe.Rollback(ctx); rollbackErr != nil {
					t.Fatal(rollbackErr)
				}
				if tc.name == "missing" && err != nil {
					if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == "22P02" {
						continue // fail-closed: invalid empty tenant, no rows exposed
					}
				}
				if err != nil {
					t.Fatal(err)
				}
				if (tc.name == "owner" && visible < 1) || (tc.name != "owner" && visible != 0) {
					t.Fatalf("%s: tenant %q can see %d rows", table, tc.name, visible)
				}
			}
			if tc.name == "other" {
				_, err := tx.Exec(ctx, `INSERT INTO wf.outbox (outbox_id,tenant_id,topic,payload,created_at)
					VALUES (gen_random_uuid(),$1,'forbidden','{}',now())`, owner)
				if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "42501" {
					t.Fatal(fmt.Errorf("cross-tenant insert must fail with RLS violation: %w", err))
				}
			}
		})
	}
}

type roleTransactionSource struct {
	pool *pgxpool.Pool
	role string
}

func (s roleTransactionSource) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	tx, err := s.pool.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, "SET LOCAL ROLE "+s.role); err != nil {
		_ = tx.Rollback(ctx)
		return nil, err
	}
	return tx, nil
}
