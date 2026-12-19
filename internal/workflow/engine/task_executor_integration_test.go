//go:build integration

package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kalandramo/lantai/internal/capability/broker"
	"github.com/kalandramo/lantai/internal/execctx"
	"github.com/kalandramo/lantai/internal/workflow/interpreter"
)

type taskTestBroker struct {
	invoke func(context.Context, broker.CapabilityRef, json.RawMessage, string) (broker.Result, error)
}

func (b taskTestBroker) Invoke(ctx context.Context, ref broker.CapabilityRef, in json.RawMessage, key string) (broker.Result, error) {
	return b.invoke(ctx, ref, in, key)
}
func (taskTestBroker) Compensate(context.Context, broker.CapabilityRef, broker.Result) error {
	return errors.New("unexpected compensation")
}

func TestCapabilityTaskExecutionUnderTenantRLS(t *testing.T) {
	dsn := os.Getenv("LANTAI_TEST_DB_DSN")
	if dsn == "" {
		t.Fatal("LANTAI_TEST_DB_DSN is required")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	admin, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	role := "lantai_task_it_" + uuid.NewString()[:8]
	if _, err := admin.Exec(ctx, "CREATE ROLE "+role+" NOSUPERUSER NOBYPASSRLS"); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if _, err := admin.Exec(cleanup, "DROP OWNED BY "+role); err != nil {
			t.Error(err)
		}
		if _, err := admin.Exec(cleanup, "DROP ROLE "+role); err != nil {
			t.Error(err)
		}
	}()
	for _, sql := range []string{"GRANT USAGE ON SCHEMA wf TO ", "GRANT SELECT,INSERT,UPDATE,DELETE ON ALL TABLES IN SCHEMA wf TO "} {
		if _, err := admin.Exec(ctx, sql+role); err != nil {
			t.Fatal(err)
		}
	}
	app := roleTransactionSource{pool: admin, role: role}
	tenant, other := uuid.NewString(), uuid.NewString()
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		for _, id := range []string{tenant, other} {
			for _, table := range workflowTenantTables {
				if _, err := admin.Exec(cleanup, "DELETE FROM wf."+table+" WHERE tenant_id=$1", id); err != nil {
					t.Error(err)
				}
			}
		}
	}()
	flow, err := interpreter.NewFlow("task-execution", 1, "fetch", []interpreter.Node{{ID: "fetch", Type: interpreter.NodeCapability, Capability: "doc.parse@1", Next: "done", Timeout: time.Minute}, {ID: "done", Type: interpreter.NodeEnd}})
	if err != nil {
		t.Fatal(err)
	}
	it := interpreter.New(nil)
	resolve := func(_ context.Context, name string, version int64) (*interpreter.Flow, error) {
		if name != flow.Name || version != 1 {
			t.Fatalf("wrong flow: %s@%d", name, version)
		}
		return flow, nil
	}
	seed := func(owner string, persistExecutionContext bool) string {
		t.Helper()
		run, workspace := uuid.NewString(), uuid.NewString()
		at := time.Now().UTC()
		state := interpreter.State{RunID: run, TenantID: owner, WorkspaceID: workspace, FlowName: flow.Name, FlowVersion: 1, Status: interpreter.StatusPending}
		snapshot, err := json.Marshal(state)
		if err != nil {
			t.Fatal(err)
		}
		principal, err := json.Marshal(execctx.Principal{ID: "origin-user", Kind: execctx.PrincipalUser})
		if err != nil {
			t.Fatal(err)
		}
		runEC := execctx.ExecContext{TenantID: owner, WorkspaceID: workspace, Principal: execctx.Principal{ID: "origin-user", Kind: execctx.PrincipalUser}, RunID: run, TraceID: "origin-trace", Budget: execctx.BudgetLease{RemainingTokens: 900, RemainingCalls: 7}, PolicyVer: "pinned-policy", DataClass: execctx.DataClassConfidential, Deadline: at.Add(time.Minute)}
		runCtx := execctx.MustInject(ctx, runEC)
		executionContext, err := execctx.MarshalRunSnapshot(runCtx)
		if err != nil {
			t.Fatal(err)
		}
		insert := "INSERT INTO wf.runs (tenant_id,run_id,workspace_id,flow_id,flow_version,policy_ver,state,context,trigger_id,principal,created_at,updated_at) VALUES ($1,$2,$3,$4,1,'pinned-policy','Pending',$5::jsonb,'integration',$6::jsonb,$7,$7)"
		args := []any{owner, run, workspace, uuid.NewString(), snapshot, principal, at}
		if persistExecutionContext {
			insert = "INSERT INTO wf.runs (tenant_id,run_id,workspace_id,flow_id,flow_version,policy_ver,state,context,trigger_id,principal,execution_context,created_at,updated_at) VALUES ($1,$2,$3,$4,1,'pinned-policy','Pending',$5::jsonb,'integration',$6::jsonb,$7::jsonb,$8,$8)"
			args = []any{owner, run, workspace, uuid.NewString(), snapshot, principal, executionContext, at}
		}
		if _, err := admin.Exec(ctx, insert, args...); err != nil {
			t.Fatal(err)
		}
		started, err := it.Next(state, interpreter.Event{Seq: 1, Kind: interpreter.EvRunStarted, OccurredAt: at, Inputs: json.RawMessage("{}")}, flow)
		if err != nil {
			t.Fatal(err)
		}
		if err := ApplyTransition(runCtx, app, started, 0, at); err != nil {
			t.Fatal(err)
		}
		return run
	}
	run := seed(tenant, true)
	otherRun := seed(other, true)
	ec := execctx.ExecContext{TenantID: tenant, WorkspaceID: tenant, Principal: execctx.Principal{ID: "worker", Kind: execctx.PrincipalService}, TraceID: "worker-trace", PolicyVer: "worker-policy", DataClass: execctx.DataClassPublic, Deadline: time.Now().Add(time.Minute)}
	workerCtx := execctx.MustInject(ctx, ec)
	claimed, err := ClaimTenantTasks(workerCtx, app, "capability", "worker", 10, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if len(claimed) != 1 || claimed[0].RunID != run {
		t.Fatalf("wrong tenant claim: %+v", claimed)
	}
	calls := 0
	b := taskTestBroker{invoke: func(callCtx context.Context, ref broker.CapabilityRef, input json.RawMessage, key string) (broker.Result, error) {
		calls++
		actual, err := execctx.NodeFromContext(callCtx)
		if err != nil {
			t.Fatal(err)
		}
		if actual.TenantID != tenant || actual.RunID != run || actual.NodeID != "fetch" || actual.Principal.ID != "origin-user" || actual.PolicyVer != "pinned-policy" || actual.TraceID != "origin-trace" || actual.DataClass != execctx.DataClassConfidential || actual.Budget.RemainingTokens != 900 || actual.Budget.RemainingCalls != 7 {
			t.Fatalf("wrong call identity: %+v", actual)
		}
		if ref.Name != "doc.parse" || ref.Version != 1 || key == "" || string(input) != "null" {
			t.Fatalf("wrong invocation: %+v %s %q", ref, input, key)
		}
		return broker.Result{Output: json.RawMessage("{}"), SideEffect: broker.SideEffectQuery, AuditRef: "audit-task"}, nil
	}}
	stale := claimed[0]
	stale.Lease.Worker = "other-worker"
	if err := ExecuteCapabilityTask(workerCtx, app, it, resolve, b, stale, time.Now()); !errors.Is(err, ErrTaskLeaseLost) {
		t.Fatalf("stale lease: %v", err)
	}
	if calls != 0 {
		t.Fatal("stale lease invoked Broker")
	}
	if err := ExecuteCapabilityTask(workerCtx, app, it, resolve, b, claimed[0], time.Now()); err != nil {
		t.Fatal(err)
	}
	var status string
	var seq, remaining, events, otherTasks int
	if err := admin.QueryRow(ctx, "SELECT state,last_event_seq FROM wf.runs WHERE tenant_id=$1 AND run_id=$2", tenant, run).Scan(&status, &seq); err != nil {
		t.Fatal(err)
	}
	if err := admin.QueryRow(ctx, "SELECT count(*) FROM wf.tasks WHERE tenant_id=$1 AND run_id=$2", tenant, run).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if err := admin.QueryRow(ctx, "SELECT count(*) FROM wf.run_events WHERE tenant_id=$1 AND run_id=$2", tenant, run).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if err := admin.QueryRow(ctx, "SELECT count(*) FROM wf.tasks WHERE tenant_id=$1 AND run_id=$2 AND lease_owner IS NULL", other, otherRun).Scan(&otherTasks); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || status != "Succeeded" || seq != 2 || remaining != 0 || events != 2 || otherTasks != 1 {
		t.Fatalf("execution mismatch: calls=%d state=%s seq=%d tasks=%d events=%d other=%d", calls, status, seq, remaining, events, otherTasks)
	}
	for _, tc := range []struct {
		name    string
		output  json.RawMessage
		err     error
		expired bool
		class   interpreter.ErrorClass
	}{
		{name: "policy_denied", err: &broker.InvocationError{Class: broker.ErrorPolicyDenied, Code: "denied", Message: "access denied"}, class: interpreter.ClassPolicyDenied},
		{name: "invalid_output", output: json.RawMessage("invalid"), class: interpreter.ClassFatal},
		{name: "deadline_elapsed", expired: true, class: interpreter.ClassRetryable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failedRun := seed(tenant, true)
			items, err := ClaimTenantTasks(workerCtx, app, "capability", "worker", 1, time.Minute)
			if err != nil || len(items) != 1 || items[0].RunID != failedRun {
				t.Fatalf("claim failure case: %+v %v", items, err)
			}
			if tc.expired {
				var payload capabilityTaskPayload
				if err := json.Unmarshal(items[0].Payload, &payload); err != nil {
					t.Fatal(err)
				}
				payload.Deadline = time.Now().Add(-time.Second)
				items[0].Payload, err = json.Marshal(payload)
				if err != nil {
					t.Fatal(err)
				}
			}
			invocations := 0
			failureBroker := taskTestBroker{invoke: func(context.Context, broker.CapabilityRef, json.RawMessage, string) (broker.Result, error) {
				invocations++
				return broker.Result{Output: tc.output}, tc.err
			}}
			if err := ExecuteCapabilityTask(workerCtx, app, it, resolve, failureBroker, items[0], time.Now()); err != nil {
				t.Fatal(err)
			}
			if tc.expired && invocations != 0 {
				t.Fatal("expired task invoked Broker")
			}
			var snapshot []byte
			if err := admin.QueryRow(ctx, "SELECT state,context FROM wf.runs WHERE tenant_id=$1 AND run_id=$2", tenant, failedRun).Scan(&status, &snapshot); err != nil {
				t.Fatal(err)
			}
			var state interpreter.State
			if err := json.Unmarshal(snapshot, &state); err != nil {
				t.Fatal(err)
			}
			if status != "Failed" || state.Failure == nil || state.Failure.Class != tc.class {
				t.Fatalf("wrong failure state: %s %+v", status, state)
			}
		})
	}
	legacyRun := seed(tenant, false)
	legacyTasks, err := ClaimTenantTasks(workerCtx, app, "capability", "worker", 1, time.Minute)
	if err != nil || len(legacyTasks) != 1 || legacyTasks[0].RunID != legacyRun {
		t.Fatalf("claim legacy Run task: %+v %v", legacyTasks, err)
	}
	legacyCalls := 0
	legacyBroker := taskTestBroker{invoke: func(context.Context, broker.CapabilityRef, json.RawMessage, string) (broker.Result, error) {
		legacyCalls++
		return broker.Result{Output: json.RawMessage("{}")}, nil
	}}
	if err := ExecuteCapabilityTask(workerCtx, app, it, resolve, legacyBroker, legacyTasks[0], time.Now()); !errors.Is(err, ErrRunSnapshot) {
		t.Fatalf("legacy Run must fail closed: %v", err)
	}
	if legacyCalls != 0 {
		t.Fatal("legacy Run invoked Broker without its original execution context")
	}
	if _, err := admin.Exec(ctx, "UPDATE wf.runs SET execution_context='{}'::jsonb WHERE tenant_id=$1 AND run_id=$2", tenant, run); err == nil {
		t.Fatal("Run execution context update must be rejected")
	}
}
