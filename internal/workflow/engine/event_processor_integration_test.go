//go:build integration

package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/kalandramo/lantai/internal/execctx"
	"github.com/kalandramo/lantai/internal/workflow/interpreter"
)

func TestTimerAndSignalAdvanceRunsAtomically(t *testing.T) {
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
	var pgVersion int
	if err := admin.QueryRow(ctx, "SELECT current_setting('server_version_num')::int").Scan(&pgVersion); err != nil {
		t.Fatal(err)
	}
	if pgVersion < 160000 || pgVersion >= 170000 {
		t.Fatalf("expected PG16, got %d", pgVersion)
	}

	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	newID := func(prefix string) string { return prefix + hex.EncodeToString(suffix[:]) }
	tenantID := newID("a7100000-0000-4000-8000-")
	workspaceID := newID("b7100000-0000-4000-8000-")
	flowID := newID("c7100000-0000-4000-8000-")
	timerRunID := newID("d7100000-0000-4000-8000-")
	signalRunID := newID("e7100000-0000-4000-8000-")
	otherTenant := newID("a7200000-0000-4000-8000-")
	otherRunID := newID("d7200000-0000-4000-8000-")
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		for _, tenant := range []string{tenantID, otherTenant} {
			for _, table := range workflowTenantTables {
				if _, err := admin.Exec(cleanup, "DELETE FROM wf."+table+" WHERE tenant_id=$1", tenant); err != nil {
					t.Error(err)
				}
			}
		}
	}()

	base := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	timerState := interpreter.State{
		RunID: timerRunID, TenantID: tenantID, WorkspaceID: workspaceID, FlowName: "processor", FlowVersion: 1,
		Status: interpreter.StatusWaiting, Seq: 1, NodeID: "wait_timer", Attempt: 1,
		PendingTimer: "timer:test:" + timerRunID, PendingTimerKind: "wait",
	}
	signalState := interpreter.State{
		RunID: signalRunID, TenantID: tenantID, WorkspaceID: workspaceID, FlowName: "processor", FlowVersion: 1,
		Status: interpreter.StatusWaiting, Seq: 1, NodeID: "wait_signal", Attempt: 1, PendingSignal: "approval",
	}
	otherState := timerState
	otherState.RunID, otherState.TenantID = otherRunID, otherTenant
	otherState.PendingTimer = "timer:test:" + otherRunID
	otherState.PendingSignal = "approval"
	for _, state := range []interpreter.State{timerState, signalState, otherState} {
		snapshot, err := json.Marshal(state)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := admin.Exec(ctx, `INSERT INTO wf.runs
			(tenant_id,run_id,workspace_id,flow_id,flow_version,policy_ver,state,context,trigger_id,principal,last_event_seq,version,created_at,updated_at)
			VALUES ($1,$2,$3,$4,1,'policy-1','Waiting',$5::jsonb,'integration','{}'::jsonb,1,1,$6,$6)`,
			state.TenantID, state.RunID, state.WorkspaceID, flowID, snapshot, base); err != nil {
			t.Fatal(err)
		}
		prevHash := make([]byte, 32)
		payload := []byte(`{}`)
		hash := chainHash(prevHash, 1, "run.started", payload)
		if _, err := admin.Exec(ctx, `INSERT INTO wf.run_events
			(tenant_id,run_id,seq,created_at,type,schema_version,payload,prev_hash,hash)
			VALUES ($1,$2,1,$3,'run.started',0,$4::jsonb,$5,$6)`,
			state.TenantID, state.RunID, base, payload, prevHash, hash); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := admin.Exec(ctx, `INSERT INTO wf.timers
		(timer_id,tenant_id,run_id,node_id,iteration_key,kind,fire_at) VALUES ($1,$2,$3,'wait_timer','','wait',$4)`,
		uuidString(uuidOf(timerUUID(timerState.PendingTimer))), tenantID, timerRunID, base); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, `INSERT INTO wf.timers
		(timer_id,tenant_id,run_id,node_id,iteration_key,kind,fire_at) VALUES ($1,$2,$3,'wait_timer','','wait',$4)`,
		uuidString(uuidOf(timerUUID(otherState.PendingTimer))), otherTenant, otherRunID, base); err != nil {
		t.Fatal(err)
	}
	signalID := newID("f7100000-0000-4000-8000-")
	if _, err := admin.Exec(ctx, `INSERT INTO wf.signals
		(signal_id,tenant_id,run_id,name,dedup_key,payload,received_at) VALUES ($1,$2,$3,'approval','one','{"approved":true}'::jsonb,$4)`,
		signalID, tenantID, signalRunID, base); err != nil {
		t.Fatal(err)
	}
	otherSignalID := newID("f7200000-0000-4000-8000-")
	if _, err := admin.Exec(ctx, `INSERT INTO wf.signals
		(signal_id,tenant_id,run_id,name,dedup_key,payload,received_at) VALUES ($1,$2,$3,'approval','other','{}'::jsonb,$4)`,
		otherSignalID, otherTenant, otherRunID, base); err != nil {
		t.Fatal(err)
	}

	ec := execctx.ExecContext{TenantID: tenantID, WorkspaceID: workspaceID, Principal: execctx.Principal{ID: "processor", Kind: execctx.PrincipalService}, TraceID: "processor-it", PolicyVer: "policy-1", DataClass: execctx.DataClassInternal, Deadline: time.Now().Add(time.Minute)}
	ctx, err = execctx.Inject(ctx, ec)
	if err != nil {
		t.Fatal(err)
	}
	flow, err := interpreter.NewFlow("processor", 1, "wait_timer", []interpreter.Node{
		{ID: "wait_timer", Type: interpreter.NodeWait, Next: "done", WaitFor: time.Minute},
		{ID: "wait_signal", Type: interpreter.NodeWait, Next: "done", Signal: "approval"},
		{ID: "done", Type: interpreter.NodeEnd},
	})
	if err != nil {
		t.Fatal(err)
	}
	resolve := func(_ context.Context, name string, version int64) (*interpreter.Flow, error) {
		if name != flow.Name || version != flow.Version {
			t.Fatalf("unexpected flow ref %s@%d", name, version)
		}
		return flow, nil
	}
	it := interpreter.New(nil)
	resolverFailure := errors.New("flow resolver temporarily unavailable")
	failResolve := func(context.Context, string, int64) (*interpreter.Flow, error) {
		return nil, resolverFailure
	}
	if n, err := ProcessDueTimerTransitions(ctx, admin, it, failResolve, 10); n != 0 || !errors.Is(err, resolverFailure) {
		t.Fatalf("timer resolver failure should roll back the claim: processed=%d err=%v", n, err)
	}
	var timerStillPending bool
	if err := admin.QueryRow(ctx, "SELECT fired_at IS NULL FROM wf.timers WHERE tenant_id=$1 AND run_id=$2", tenantID, timerRunID).Scan(&timerStillPending); err != nil || !timerStillPending {
		t.Fatalf("timer claim was not rolled back: pending=%v err=%v", timerStillPending, err)
	}
	if n, err := ProcessPendingSignals(ctx, admin, it, failResolve, 10); n != 0 || !errors.Is(err, resolverFailure) {
		t.Fatalf("signal resolver failure should roll back the batch: processed=%d err=%v", n, err)
	}
	var signalStillPending bool
	if err := admin.QueryRow(ctx, "SELECT consumed_at IS NULL FROM wf.signals WHERE tenant_id=$1 AND signal_id=$2", tenantID, signalID).Scan(&signalStillPending); err != nil || !signalStillPending {
		t.Fatalf("signal claim was not rolled back: pending=%v err=%v", signalStillPending, err)
	}

	if n, err := ProcessDueTimerTransitions(ctx, admin, it, resolve, 10); err != nil || n != 1 {
		t.Fatalf("ProcessDueTimerTransitions returned %d, %v", n, err)
	}
	if n, err := ProcessPendingSignals(ctx, admin, it, resolve, 10); err != nil || n != 1 {
		t.Fatalf("ProcessPendingSignals returned %d, %v", n, err)
	}
	for _, runID := range []string{timerRunID, signalRunID} {
		var runState string
		var seq int64
		if err := admin.QueryRow(ctx, "SELECT state,last_event_seq FROM wf.runs WHERE tenant_id=$1 AND run_id=$2", tenantID, runID).Scan(&runState, &seq); err != nil {
			t.Fatal(err)
		}
		if runState != "Succeeded" || seq != 2 {
			t.Fatalf("run %s was not advanced atomically: state=%s seq=%d", runID, runState, seq)
		}
		var eventType string
		var schemaVersion int16
		if err := admin.QueryRow(ctx, "SELECT type,schema_version FROM wf.run_events WHERE tenant_id=$1 AND run_id=$2 AND seq=2", tenantID, runID).Scan(&eventType, &schemaVersion); err != nil {
			t.Fatal(err)
		}
		if schemaVersion != 1 || (runID == timerRunID && eventType != "timer.fired") || (runID == signalRunID && eventType != "signal.received") {
			t.Fatalf("C10 event was not persisted: type=%s schema_version=%d", eventType, schemaVersion)
		}
		runCtx, runEC, err := withRunIdentity(ctx, runID)
		if err != nil {
			t.Fatal(err)
		}
		runEC.WorkspaceID = workspaceID
		runCtx, err = execctx.Inject(runCtx, runEC)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ReadRunEvents(runCtx, admin); err != nil {
			t.Fatalf("persisted %s chain failed verification: %v", runID, err)
		}
	}
	var consumed time.Time
	if err := admin.QueryRow(ctx, "SELECT consumed_at FROM wf.signals WHERE tenant_id=$1 AND signal_id=$2", tenantID, signalID).Scan(&consumed); err != nil || consumed.IsZero() {
		t.Fatalf("signal was not consumed with transition: at=%v err=%v", consumed, err)
	}
	var otherFired int
	if err := admin.QueryRow(ctx, "SELECT count(*) FROM wf.timers WHERE tenant_id=$1 AND run_id=$2 AND fired_at IS NULL", otherTenant, otherRunID).Scan(&otherFired); err != nil || otherFired != 1 {
		t.Fatalf("timer processor crossed tenant boundary: pending=%d err=%v", otherFired, err)
	}
	var otherSignalPending bool
	if err := admin.QueryRow(ctx, "SELECT consumed_at IS NULL FROM wf.signals WHERE tenant_id=$1 AND signal_id=$2", otherTenant, otherSignalID).Scan(&otherSignalPending); err != nil || !otherSignalPending {
		t.Fatalf("signal processor crossed tenant boundary: pending=%v err=%v", otherSignalPending, err)
	}
}
