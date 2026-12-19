//go:build integration

package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kalandramo/lantai/internal/execctx"
	"github.com/kalandramo/lantai/internal/workflow/interpreter"
	store "github.com/kalandramo/lantai/internal/workflow/store/gen"
)

func TestStartRunPersistsExecutionContextWithInitialTransition(t *testing.T) {
	dsn := os.Getenv("LANTAI_TEST_DB_DSN")
	if dsn == "" {
		t.Fatal("LANTAI_TEST_DB_DSN is required")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	app := startRunRole(t, db)
	tenant, workspace, runID, flowID := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		for _, table := range workflowTenantTables {
			if _, err := db.Exec(cleanup, "DELETE FROM wf."+table+" WHERE tenant_id=$1", tenant); err != nil {
				t.Error(err)
			}
		}
	}()
	at := time.Now().UTC()
	flow, err := interpreter.NewFlow("start-run", 1, "fetch", []interpreter.Node{
		{ID: "fetch", Type: interpreter.NodeCapability, Capability: "doc.parse@1", Next: "done", Timeout: time.Minute},
		{ID: "done", Type: interpreter.NodeEnd},
	})
	if err != nil {
		t.Fatal(err)
	}
	ec := execctx.ExecContext{
		TenantID: tenant, WorkspaceID: workspace,
		Principal: execctx.Principal{ID: "initiator", Kind: execctx.PrincipalUser},
		RunID:     runID, TraceID: "start-run-trace",
		Budget:    execctx.BudgetLease{RemainingTokens: 1200, RemainingCostMicroCNY: 500, RemainingCalls: 4, RemainingMS: 30000},
		PolicyVer: "policy-pinned", DataClass: execctx.DataClassConfidential, Deadline: at.Add(time.Minute),
	}
	runCtx, err := execctx.Inject(ctx, ec)
	if err != nil {
		t.Fatal(err)
	}
	if err := StartRun(runCtx, app, interpreter.New(nil), flowID, "api-trigger", flow, json.RawMessage("{}"), at); err != nil {
		t.Fatal(err)
	}
	if err := StartRun(runCtx, app, interpreter.New(nil), flowID, "api-trigger", flow, json.RawMessage("{}"), at); err == nil {
		t.Fatal("duplicate Run start must fail")
	} else {
		var duplicate *pgconn.PgError
		if !errors.As(err, &duplicate) || duplicate.Code != "23505" {
			t.Fatalf("unexpected duplicate failure: %v", err)
		}
	}
	var status string
	var runSnapshot, executionContext []byte
	var seq int64
	if err := db.QueryRow(ctx, "SELECT state,context,execution_context,last_event_seq FROM wf.runs WHERE tenant_id=$1 AND run_id=$2", tenant, runID).Scan(&status, &runSnapshot, &executionContext, &seq); err != nil {
		t.Fatal(err)
	}
	var state interpreter.State
	if err := json.Unmarshal(runSnapshot, &state); err != nil {
		t.Fatal(err)
	}
	restoredCtx, err := execctx.RestoreRunSnapshot(ctx, executionContext)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := execctx.FromContext(restoredCtx)
	if err != nil {
		t.Fatal(err)
	}
	var tasks, events int
	if err := db.QueryRow(ctx, "SELECT count(*) FROM wf.tasks WHERE tenant_id=$1 AND run_id=$2", tenant, runID).Scan(&tasks); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(ctx, "SELECT count(*) FROM wf.run_events WHERE tenant_id=$1 AND run_id=$2", tenant, runID).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if status != "Running" || seq != 1 || state.Seq != 1 || state.NodeID != "fetch" ||
		restored.TenantID != tenant || restored.WorkspaceID != workspace || restored.RunID != runID ||
		restored.TraceID != ec.TraceID || restored.Principal != ec.Principal || restored.Budget != ec.Budget ||
		restored.PolicyVer != ec.PolicyVer || restored.DataClass != ec.DataClass || !restored.Deadline.Equal(ec.Deadline) || tasks != 1 || events != 1 {
		t.Fatalf("Run start mismatch: status=%s seq=%d state=%+v restored=%+v tasks=%d events=%d", status, seq, state, restored, tasks, events)
	}

	projectionRunID := uuid.NewString()
	projectionEC := ec
	projectionEC.RunID = projectionRunID
	projectionCtx := execctx.MustInject(ctx, projectionEC)
	projected, err := StartRunProjection(projectionCtx, app, interpreter.New(nil), flowID, "temporal-trigger", flow, json.RawMessage(`{"source":"temporal"}`), at)
	if err != nil {
		t.Fatal(err)
	}
	retried, err := StartRunProjection(projectionCtx, app, interpreter.New(nil), flowID, "temporal-trigger", flow, json.RawMessage(`{"source":"temporal"}`), at)
	if err != nil || !reflect.DeepEqual(projected, retried) {
		t.Fatalf("projection start was not idempotent: state=%+v retry=%+v err=%v", projected, retried, err)
	}
	completed, err := interpreter.New(nil).Next(projected, interpreter.Event{
		Seq: projected.Seq + 1, Kind: interpreter.EvNodeSucceeded, OccurredAt: at.Add(time.Second),
		NodeID: "fetch", Attempt: 1, Output: json.RawMessage(`{"ok":true}`),
	}, flow)
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyProjectionTransition(projectionCtx, app, completed, projected.Seq, at.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := ApplyProjectionTransition(projectionCtx, app, completed, projected.Seq, at.Add(time.Second)); err != nil {
		t.Fatalf("projection transition retry was not idempotent: %v", err)
	}
	var projectionTasks, projectionEvents int
	if err := db.QueryRow(ctx, "SELECT count(*) FROM wf.tasks WHERE tenant_id=$1 AND run_id=$2", tenant, projectionRunID).Scan(&projectionTasks); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(ctx, "SELECT count(*) FROM wf.run_events WHERE tenant_id=$1 AND run_id=$2", tenant, projectionRunID).Scan(&projectionEvents); err != nil {
		t.Fatal(err)
	}
	if completed.State.Status != interpreter.StatusSucceeded || projectionTasks != 0 || projectionEvents != 2 {
		t.Fatalf("projection run mismatch: state=%+v tasks=%d events=%d", completed.State, projectionTasks, projectionEvents)
	}
}

func startRunRole(t *testing.T, db *pgxpool.Pool) TransactionSource {
	t.Helper()
	role := "lantai_start_it_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := db.Exec(t.Context(), "CREATE ROLE "+role+" NOSUPERUSER NOBYPASSRLS"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := db.Exec(cleanup, "DROP OWNED BY "+role); err != nil {
			t.Error(err)
		}
		if _, err := db.Exec(cleanup, "DROP ROLE "+role); err != nil {
			t.Error(err)
		}
	})
	for _, statement := range []string{"GRANT USAGE ON SCHEMA wf TO ", "GRANT SELECT,INSERT,UPDATE,DELETE ON ALL TABLES IN SCHEMA wf TO "} {
		if _, err := db.Exec(t.Context(), statement+role); err != nil {
			t.Fatal(err)
		}
	}
	return roleTransactionSource{pool: db, role: role}
}

var errStartTaskWrite = errors.New("injected initial task write failure")

type startTaskFailureSource struct {
	TransactionSource
	reached *bool
}

func (s startTaskFailureSource) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	tx, err := s.TransactionSource.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return startTaskFailureTx{Tx: tx, reached: s.reached}, nil
}

type startTaskFailureTx struct {
	pgx.Tx
	reached *bool
}

func (tx startTaskFailureTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if strings.Contains(sql, "INSERT INTO wf.tasks") {
		// The Run, initial event and node execution have already been written in
		// this real transaction. Refusing the task write must roll all of them back.
		*tx.reached = true
		return pgconn.CommandTag{}, errStartTaskWrite
	}
	return tx.Tx.Exec(ctx, sql, args...)
}

func (tx startTaskFailureTx) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	return &startTaskFailureBatchResults{BatchResults: tx.Tx.SendBatch(ctx, batch), batch: batch, reached: tx.reached}
}

type startTaskFailureBatchResults struct {
	pgx.BatchResults
	batch   *pgx.Batch
	reached *bool
	index   int
}

func (r *startTaskFailureBatchResults) Exec() (pgconn.CommandTag, error) {
	if r.index < len(r.batch.QueuedQueries) && strings.Contains(r.batch.QueuedQueries[r.index].SQL, "INSERT INTO wf.tasks") {
		*r.reached = true
		r.index++
		return pgconn.CommandTag{}, errStartTaskWrite
	}
	r.index++
	return r.BatchResults.Exec()
}

func TestStartRunRollbackDeadlineAndTenantIsolation(t *testing.T) {
	dsn := os.Getenv("LANTAI_TEST_DB_DSN")
	if dsn == "" {
		t.Fatal("LANTAI_TEST_DB_DSN is required")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	app := startRunRole(t, db)
	tenant, workspace := uuid.NewString(), uuid.NewString()
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		for _, table := range workflowTenantTables {
			if _, err := db.Exec(cleanup, "DELETE FROM wf."+table+" WHERE tenant_id=$1", tenant); err != nil {
				t.Error(err)
			}
		}
	})
	flow, err := interpreter.NewFlow("atomic-start", 1, "fetch", []interpreter.Node{
		{ID: "fetch", Type: interpreter.NodeCapability, Capability: "doc.parse@1", Next: "done", Timeout: time.Minute},
		{ID: "done", Type: interpreter.NodeEnd},
	})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	ec := execctx.ExecContext{
		TenantID: tenant, WorkspaceID: workspace, RunID: uuid.NewString(),
		Principal: execctx.Principal{ID: "trigger-identity", Kind: execctx.PrincipalTrigger},
		TraceID:   "start-atomic", Budget: execctx.BudgetLease{RemainingCalls: 4, RemainingMS: 60000},
		PolicyVer: "pinned-policy", DataClass: execctx.DataClassConfidential, Deadline: at.Add(time.Minute),
	}
	runCtx := execctx.MustInject(ctx, ec)
	reached := false
	failedDB := startTaskFailureSource{TransactionSource: app, reached: &reached}
	err = StartRun(runCtx, failedDB, interpreter.New(nil), uuid.NewString(), "test-trigger", flow, json.RawMessage("{}"), at)
	if !errors.Is(err, errStartTaskWrite) || !reached {
		t.Fatalf("initial task failure was not reached: %v", err)
	}
	for _, table := range workflowTenantTables {
		var count int
		if err := db.QueryRow(ctx, "SELECT count(*) FROM wf."+table+" WHERE tenant_id=$1", tenant).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Fatalf("partial Run start survived rollback in %s: %d rows", table, count)
		}
	}
	expired := ec
	expired.RunID = uuid.NewString()
	expired.Deadline = at.Add(-time.Second)
	expiredCtx := execctx.MustInject(ctx, expired)
	if err := StartRun(expiredCtx, app, interpreter.New(nil), uuid.NewString(), "test-trigger", flow, json.RawMessage("{}"), at.Add(-2*time.Second)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("backdated event bypassed actual deadline: %v", err)
	}
	if err := StartRun(runCtx, app, interpreter.New(nil), uuid.NewString(), "test-trigger", flow, json.RawMessage("{}"), at); err != nil {
		t.Fatal(err)
	}
	err = pgx.BeginTxFunc(ctx, app, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if err := store.New(tx).SetLocalTenant(ctx, uuid.NewString()); err != nil {
			return err
		}
		var raw []byte
		return tx.QueryRow(ctx, "SELECT execution_context FROM wf.runs WHERE tenant_id=$1 AND run_id=$2", tenant, ec.RunID).Scan(&raw)
	})
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("ordinary role read another tenant's execution context: %v", err)
	}
}
