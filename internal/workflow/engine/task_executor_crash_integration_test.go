//go:build integration

package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kalandramo/lantai/internal/capability/broker"
	"github.com/kalandramo/lantai/internal/execctx"
	"github.com/kalandramo/lantai/internal/workflow/interpreter"
)

func taskCrashFlow(key string) (*interpreter.Flow, error) {
	return interpreter.NewFlow("task-crash", 1, "write", []interpreter.Node{
		{ID: "write", Type: interpreter.NodeCapability, Capability: "contract.update_status@2", IdempotencyKey: key, SideEffect: true, Input: []byte("{}"), Next: "done", Timeout: time.Minute},
		{ID: "done", Type: interpreter.NodeEnd},
	})
}

// The fixture models an external command endpoint with durable effect/key
// ownership in the parent process. Worker death must not reset that ownership.
func TestCapabilityTaskReclaimsAfterProcessCrashAndReplaysResult(t *testing.T) {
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
	defer db.Close()
	role := "lantai_task_crash_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := db.Exec(ctx, "CREATE ROLE "+role+" NOSUPERUSER NOBYPASSRLS"); err != nil {
		t.Fatal(err)
	}
	tenant, workspace, run := uuid.NewString(), uuid.NewString(), uuid.NewString()
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		for _, table := range workflowTenantTables {
			if _, err := db.Exec(cleanup, "DELETE FROM wf."+table+" WHERE tenant_id=$1", tenant); err != nil {
				t.Error(err)
			}
		}
		if _, err := db.Exec(cleanup, "DROP OWNED BY "+role); err != nil {
			t.Error(err)
		}
		if _, err := db.Exec(cleanup, "DROP ROLE "+role); err != nil {
			t.Error(err)
		}
	}()
	if _, err := db.Exec(ctx, "GRANT USAGE ON SCHEMA wf TO "+role); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, "GRANT SELECT,INSERT,UPDATE,DELETE ON ALL TABLES IN SCHEMA wf TO "+role); err != nil {
		t.Fatal(err)
	}
	app := roleTransactionSource{pool: db, role: role}
	key := run + ":write"
	var mu sync.Mutex
	var requests, effects int
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct{ Key string }
		if err := json.NewDecoder(io.LimitReader(r.Body, 1024)).Decode(&request); err != nil || request.Key != key {
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		mu.Lock()
		requests++
		if effects == 0 {
			effects++
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]bool{"ok": true}); err != nil {
			t.Error(err)
		}
	}))
	defer target.Close()
	flow, err := taskCrashFlow(key)
	if err != nil {
		t.Fatal(err)
	}
	it := interpreter.New(nil)
	at := time.Now().UTC()
	ec := execctx.ExecContext{TenantID: tenant, WorkspaceID: workspace, RunID: run, Principal: execctx.Principal{ID: "origin", Kind: execctx.PrincipalUser}, TraceID: "task-crash-origin", Budget: execctx.BudgetLease{RemainingCalls: 4, RemainingMS: 60000}, PolicyVer: "pinned-policy", DataClass: execctx.DataClassInternal, Deadline: at.Add(time.Minute)}
	runCtx := execctx.MustInject(ctx, ec)
	if err := StartRun(runCtx, app, it, uuid.NewString(), "integration", flow, json.RawMessage("{}"), at); err != nil {
		t.Fatal(err)
	}
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestCapabilityTaskCrashProcess$")
	child.Env = append(os.Environ(), "LANTAI_TASK_CRASH_HELPER=1", "LANTAI_TASK_CRASH_TENANT="+tenant, "LANTAI_TASK_CRASH_WORKSPACE="+workspace, "LANTAI_TASK_CRASH_ROLE="+role, "LANTAI_TASK_CRASH_KEY="+key, "LANTAI_TASK_CRASH_TARGET="+target.URL)
	output, err := child.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 92 {
		t.Fatalf("worker must die after external effect, before transition: %v %s", err, output)
	}
	var status string
	var seq, tasks int
	if err := db.QueryRow(ctx, "SELECT state,last_event_seq FROM wf.runs WHERE tenant_id=$1 AND run_id=$2", tenant, run).Scan(&status, &seq); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(ctx, "SELECT count(*) FROM wf.tasks WHERE tenant_id=$1 AND run_id=$2", tenant, run).Scan(&tasks); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	beforeRequests, beforeEffects := requests, effects
	mu.Unlock()
	if status != "Running" || seq != 1 || tasks != 1 || beforeRequests != 1 || beforeEffects != 1 {
		t.Fatalf("crash left unexpected state: %s seq=%d tasks=%d requests=%d effects=%d", status, seq, tasks, beforeRequests, beforeEffects)
	}
	workerEC := ec
	workerEC.RunID = ""
	workerEC.Principal = execctx.Principal{ID: "replacement", Kind: execctx.PrincipalService}
	workerEC.TraceID = "task-crash-recovery"
	workerEC.Deadline = time.Now().Add(15 * time.Second)
	workerCtx := execctx.MustInject(ctx, workerEC)
	var recovered ClaimedTask
	deadline := time.NewTimer(6 * time.Second)
	defer deadline.Stop()
	poll := time.NewTicker(20 * time.Millisecond)
	defer poll.Stop()
	for recovered.RunID == "" {
		claimed, err := ClaimTenantTasks(workerCtx, app, "capability", "replacement", 1, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if len(claimed) == 1 {
			recovered = claimed[0]
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-deadline.C:
			t.Fatal("task was not reclaimed after its real database lease expired")
		case <-poll.C:
		}
	}
	resolve := func(context.Context, string, int64) (*interpreter.Flow, error) { return flow, nil }
	replacement := taskCrashBroker{url: target.URL}
	if err := ExecuteCapabilityTask(workerCtx, app, it, resolve, replacement, recovered, time.Now()); err != nil {
		t.Fatal(err)
	}
	initial := interpreter.State{RunID: run, TenantID: tenant, WorkspaceID: workspace, FlowName: flow.Name, FlowVersion: flow.Version, Status: interpreter.StatusPending}
	replayed, err := ReplayRun(runCtx, app, it, initial, flow)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(ctx, "SELECT state,last_event_seq FROM wf.runs WHERE tenant_id=$1 AND run_id=$2", tenant, run).Scan(&status, &seq); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(ctx, "SELECT count(*) FROM wf.tasks WHERE tenant_id=$1 AND run_id=$2", tenant, run).Scan(&tasks); err != nil {
		t.Fatal(err)
	}
	if status != "Succeeded" || seq != 2 || tasks != 0 || replayed.Status != interpreter.StatusSucceeded || replayed.Seq != 2 {
		t.Fatalf("recovery/replay mismatch: state=%s seq=%d tasks=%d replay=%+v", status, seq, tasks, replayed)
	}
	if err := ExecuteCapabilityTask(workerCtx, app, it, resolve, replacement, recovered, time.Now()); !errors.Is(err, ErrTaskRunMismatch) {
		t.Fatalf("duplicate delivered task must be rejected before provider: %v", err)
	}
	mu.Lock()
	afterRequests, afterEffects := requests, effects
	mu.Unlock()
	if afterRequests != 2 || afterEffects != 1 {
		t.Fatalf("idempotent recovery: requests=%d effects=%d", afterRequests, afterEffects)
	}
}

type taskCrashBroker struct {
	url   string
	crash bool
}

func (b taskCrashBroker) Invoke(ctx context.Context, ref broker.CapabilityRef, _ json.RawMessage, key string) (broker.Result, error) {
	if ref.Name != "contract.update_status" || ref.Version != 2 || key == "" {
		return broker.Result{}, errors.New("unexpected command")
	}
	payload, err := json.Marshal(map[string]string{"Key": key})
	if err != nil {
		return broker.Result{}, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, b.url, bytes.NewReader(payload))
	if err != nil {
		return broker.Result{}, err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return broker.Result{}, err
	}
	result, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	err = errors.Join(err, response.Body.Close())
	if err != nil {
		return broker.Result{}, err
	}
	if response.StatusCode != http.StatusOK {
		return broker.Result{}, errors.New("fixture rejected command")
	}
	if b.crash {
		os.Exit(92)
	}
	return broker.Result{Output: result, SideEffect: broker.SideEffectCommand, AuditRef: "fixture-audit"}, nil
}
func (taskCrashBroker) Compensate(context.Context, broker.CapabilityRef, broker.Result) error {
	return errors.New("unexpected compensation")
}

func TestCapabilityTaskCrashProcess(t *testing.T) {
	if os.Getenv("LANTAI_TASK_CRASH_HELPER") != "1" {
		return
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	db, err := pgxpool.New(ctx, os.Getenv("LANTAI_TEST_DB_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ec := execctx.ExecContext{TenantID: os.Getenv("LANTAI_TASK_CRASH_TENANT"), WorkspaceID: os.Getenv("LANTAI_TASK_CRASH_WORKSPACE"), Principal: execctx.Principal{ID: "crashing-worker", Kind: execctx.PrincipalService}, TraceID: "task-crash-child", PolicyVer: "worker-policy", DataClass: execctx.DataClassInternal, Deadline: time.Now().Add(2 * time.Second)}
	ctx = execctx.MustInject(ctx, ec)
	app := roleTransactionSource{pool: db, role: os.Getenv("LANTAI_TASK_CRASH_ROLE")}
	tasks, err := ClaimTenantTasks(ctx, app, "capability", "crashing-worker", 1, time.Second)
	if err != nil || len(tasks) != 1 {
		t.Fatalf("claim: %v %v", tasks, err)
	}
	flow, err := taskCrashFlow(os.Getenv("LANTAI_TASK_CRASH_KEY"))
	if err != nil {
		t.Fatal(err)
	}
	resolve := func(context.Context, string, int64) (*interpreter.Flow, error) { return flow, nil }
	err = ExecuteCapabilityTask(ctx, app, interpreter.New(nil), resolve, taskCrashBroker{url: os.Getenv("LANTAI_TASK_CRASH_TARGET"), crash: true}, tasks[0], time.Now())
	t.Fatalf("crashing task unexpectedly returned: %v", err)
}
