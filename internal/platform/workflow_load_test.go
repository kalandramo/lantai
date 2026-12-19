//go:build integration && workflow_load

package platform

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kalandramo/lantai/internal/capability/broker"
	"github.com/kalandramo/lantai/internal/execctx"
	"github.com/kalandramo/lantai/internal/workflow/engine"
	"github.com/kalandramo/lantai/internal/workflow/interpreter"
	"github.com/nats-io/nats.go/jetstream"
)

// Exercise the production lifecycle worker, shared scheduler, resolver, RLS,
// interpreter and transition writer. A deterministic Broker port isolates
// scheduling costs from provider latency; JetStream publication is real.
func TestWorkflowExecutionLoad(t *testing.T) {
	if os.Getenv("LANTAI_LOAD_DISPOSABLE") != "1" {
		t.Fatal("use make workflow-execution-load-containers: a disposable database is required")
	}
	residents := loadSetting(t, "LANTAI_LOAD_RUNS", 100000, 10, 1000000)
	concurrency := loadSetting(t, "LANTAI_LOAD_CONCURRENCY", 32, 1, 128)
	taskBatch := loadSetting(t, "LANTAI_LOAD_TASK_BATCH", defaultTaskBatch, 1, 100)
	schedulerReservation := loadSetting(t, "LANTAI_LOAD_SCHEDULER_RESERVATION", 0, 0, 1024)
	arrivalRate := loadSetting(t, "LANTAI_LOAD_ARRIVAL_RATE", 100, 0, 100000)
	active, waiting := residents/10, residents-residents/10
	admin := integrationPool(t)
	ctx := t.Context()
	var pgVersion string
	if err := admin.QueryRow(ctx, "SELECT version()").Scan(&pgVersion); err != nil {
		t.Fatal(err)
	}
	role := "p0_load_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := admin.Exec(ctx, "CREATE ROLE "+role+" NOSUPERUSER NOBYPASSRLS"); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		"GRANT USAGE ON SCHEMA wf,cp TO ",
		"GRANT SELECT,INSERT,UPDATE,DELETE ON ALL TABLES IN SCHEMA wf TO ",
		"GRANT SELECT ON cp.flows,cp.flow_versions TO ",
		"GRANT SELECT,UPDATE ON cp.tenants TO ",
	} {
		if _, err := admin.Exec(ctx, statement+role); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := admin.Exec(cleanup, "DROP OWNED BY "+role); err != nil {
			t.Error(err)
		}
		if _, err := admin.Exec(cleanup, "DROP ROLE "+role); err != nil {
			t.Error(err)
		}
	})
	cfg, err := pgxpool.ParseConfig(os.Getenv("LANTAI_TEST_DB_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = int32(concurrency + 16)
	cfg.ConnConfig.RuntimeParams["role"] = role
	app, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Close)
	var superuser, bypass bool
	if err := app.QueryRow(ctx, "SELECT rolsuper,rolbypassrls FROM pg_roles WHERE rolname=current_user").Scan(&superuser, &bypass); err != nil {
		t.Fatal(err)
	}
	if superuser || bypass {
		t.Fatal("load worker must enforce RLS")
	}
	tenants := make([]loadTenant, 3)
	for i, weight := range []int{4, 2, 1} {
		f := loadTenant{id: uuid.NewString(), workspace: uuid.NewString(), activeFlow: uuid.NewString(), waitFlow: uuid.NewString()}
		tenants[i] = f
		if _, err := admin.Exec(ctx, "INSERT INTO cp.tenants (tenant_id,name,status,scheduler_weight,created_at) VALUES ($1,$2,'active',$3,now())", f.id, "p0-load", weight); err != nil {
			t.Fatal(err)
		}
		for _, flow := range []struct {
			id, name string
			nodes    []map[string]any
		}{
			{f.activeFlow, "p0-load-active", []map[string]any{
				{"id": "first", "type": "capability", "capability": "load.echo@1", "next": "second", "timeout": "20m"},
				{"id": "second", "type": "capability", "capability": "load.echo@1", "next": "done", "timeout": "20m"},
				{"id": "done", "type": "end"},
			}},
			{f.waitFlow, "p0-load-wait", []map[string]any{{"id": "hold", "type": "wait", "signal": "load.release", "next": "done"}, {"id": "done", "type": "end"}}},
		} {
			definition, err := json.Marshal(map[string]any{"apiVersion": "flow/v1", "kind": "Flow", "metadata": map[string]any{"name": flow.name, "version": 1}, "triggers": []any{map[string]any{"id": "manual", "type": "manual", "start": flow.nodes[0]["id"]}}, "nodes": flow.nodes})
			if err != nil {
				t.Fatal(err)
			}
			hash := sha256.Sum256(definition)
			if _, err := admin.Exec(ctx, "INSERT INTO cp.flows (tenant_id,flow_id,workspace_id,name,created_at) VALUES ($1,$2,$3,$4,now())", f.id, flow.id, f.workspace, flow.name); err != nil {
				t.Fatal(err)
			}
			if _, err := admin.Exec(ctx, "INSERT INTO cp.flow_versions (tenant_id,flow_id,version,definition,content_hash,published_by,published_at) VALUES ($1,$2,1,$3,$4,$5,now())", f.id, flow.id, definition, hash[:], uuid.NewString()); err != nil {
				t.Fatal(err)
			}
		}
	}
	resolve := NewWorkflowFlowResolver(app)
	it, err := NewWorkflowInterpreter()
	if err != nil {
		t.Fatal(err)
	}
	for i := range tenants {
		scope := execctx.MustInject(ctx, tenants[i].executionContext("", time.Now().Add(30*time.Minute)))
		tenants[i].active, err = resolve(scope, "p0-load-active", 1)
		if err != nil {
			t.Fatal(err)
		}
		tenants[i].wait, err = resolve(scope, "p0-load-wait", 1)
		if err != nil {
			t.Fatal(err)
		}
	}
	pattern := []int{0, 0, 1, 0, 2, 0, 1}
	seedStarted := time.Now()
	t.Logf("starting %d signal-waiting Runs through StartRun", waiting)
	if err := loadParallel(waiting, 16, func(index int) error {
		tenant := tenants[pattern[index%len(pattern)]]
		at := time.Now().UTC()
		scope := execctx.MustInject(ctx, tenant.executionContext(uuid.NewString(), at.Add(30*time.Minute)))
		return engine.StartRun(scope, app, it, tenant.waitFlow, "load-manual", tenant.wait, json.RawMessage("{}"), at)
	}); err != nil {
		t.Fatal(err)
	}
	seedDuration := time.Since(seedStarted)
	t.Logf("waiting fixtures ready in %s", seedDuration)
	js := integrationJetStream(t)
	streamName := "load_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	stream, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: streamName, Subjects: []string{"workflow.>"}, Storage: jetstream.FileStorage, Duplicates: 30 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := js.DeleteStream(cleanup, streamName); err != nil {
			t.Error(err)
		}
	})
	publisher, err := NewJetStreamOutboxPublisher(js)
	if err != nil {
		t.Fatal(err)
	}
	port := &loadBroker{calls: make(map[string]int)}
	var samplesMu sync.Mutex
	delays := make([]float64, 0, 2*active)
	var cycleErrors atomic.Int64
	firstFailure := make(chan error, 1)
	worker, err := NewWorkflowWorkerComponent(WorkflowWorkerConfig{
		DB: app, Publisher: publisher, Interpreter: it, ResolveFlow: resolve, CapabilityBroker: port,
		WorkerID: "p0-load-worker", PolicyVersion: "load-worker-policy", Concurrency: concurrency,
		TaskBatch:            int32(taskBatch),
		SchedulerReservation: schedulerReservation,
		OnCycleFailure: func(err error) {
			cycleErrors.Add(1)
			select {
			case firstFailure <- err:
			default:
			}
		},
		OnTaskScheduled: func(_ context.Context, delay time.Duration) {
			samplesMu.Lock()
			delays = append(delays, float64(delay)/float64(time.Millisecond))
			samplesMu.Unlock()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := worker.Start(ctx); err != nil {
		t.Fatal(err)
	}
	stopWorker := func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := worker.Dispose(cleanup); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(stopWorker)
	started := time.Now()
	runIDs := make([]string, active)
	admission := make([]float64, active)
	t.Logf("offering %d two-capability Runs at %d Runs/s (0=burst), concurrency=%d poll=%s", active, arrivalRate, concurrency, defaultSchedulerInterval)
	if err := loadParallel(active, 16, func(index int) error {
		due := started
		if arrivalRate > 0 {
			due = started.Add(time.Duration(float64(index) * float64(time.Second) / float64(arrivalRate)))
		}
		if wait := time.Until(due); wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			}
		}
		select {
		case err := <-firstFailure:
			return err
		default:
		}
		tenant := tenants[pattern[index%len(pattern)]]
		runIDs[index] = uuid.NewString()
		at := time.Now().UTC()
		scope := execctx.MustInject(ctx, tenant.executionContext(runIDs[index], at.Add(30*time.Minute)))
		err := engine.StartRun(scope, app, it, tenant.activeFlow, "load-manual", tenant.active, json.RawMessage("{}"), at)
		admission[index] = float64(time.Since(due)) / float64(time.Millisecond)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	progress := time.NewTicker(time.Second)
	defer progress.Stop()
	drainDeadline := time.Now().Add(15 * time.Minute)
	for {
		select {
		case err := <-firstFailure:
			t.Fatalf("production worker failed: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-progress.C:
			completed, pending := 0, 0
			for _, tenant := range tenants {
				var done, unpublished int
				if err := admin.QueryRow(ctx, "SELECT count(*) FROM wf.runs WHERE tenant_id=$1 AND flow_id=$2 AND state='Succeeded'", tenant.id, tenant.activeFlow).Scan(&done); err != nil {
					t.Fatal(err)
				}
				if err := admin.QueryRow(ctx, "SELECT count(*) FROM wf.outbox WHERE tenant_id=$1 AND published_at IS NULL", tenant.id).Scan(&unpublished); err != nil {
					t.Fatal(err)
				}
				completed += done
				pending += unpublished
			}
			t.Logf("completed=%d/%d unpublished=%d", completed, active, pending)
			if completed == active && pending == 0 {
				goto finished
			}
			if time.Now().After(drainDeadline) {
				t.Fatalf("load did not drain: completed=%d/%d", completed, active)
			}
		}
	}
finished:
	elapsed := time.Since(started)
	stopWorker()
	if cycleErrors.Load() != 0 {
		t.Fatalf("worker cycles failed: %d", cycleErrors.Load())
	}
	samplesMu.Lock()
	queueDelays := append([]float64(nil), delays...)
	samplesMu.Unlock()
	if len(queueDelays) != 2*active {
		t.Fatalf("scheduled=%d expected=%d", len(queueDelays), 2*active)
	}
	port.mu.Lock()
	if len(port.calls) != 2*active {
		t.Errorf("distinct invocations=%d expected=%d", len(port.calls), 2*active)
	}
	for key, count := range port.calls {
		if count != 1 {
			t.Errorf("invocation %s executed %d times", key, count)
		}
	}
	port.mu.Unlock()
	var totals struct{ Runs, Waiting, Succeeded, Tasks, Nodes, Events, Published int }
	tenantResults := make([]map[string]any, 0, len(tenants))
	for _, tenant := range tenants {
		var runs, waits, success, tasks, nodes, events, published int
		if err := admin.QueryRow(ctx, "SELECT count(*),count(*) FILTER (WHERE state='Waiting'),count(*) FILTER (WHERE state='Succeeded') FROM wf.runs WHERE tenant_id=$1", tenant.id).Scan(&runs, &waits, &success); err != nil {
			t.Fatal(err)
		}
		if err := admin.QueryRow(ctx, "SELECT count(*) FROM wf.tasks WHERE tenant_id=$1", tenant.id).Scan(&tasks); err != nil {
			t.Fatal(err)
		}
		if err := admin.QueryRow(ctx, "SELECT count(*) FROM wf.node_executions WHERE tenant_id=$1", tenant.id).Scan(&nodes); err != nil {
			t.Fatal(err)
		}
		if err := admin.QueryRow(ctx, "SELECT count(*) FROM wf.run_events WHERE tenant_id=$1", tenant.id).Scan(&events); err != nil {
			t.Fatal(err)
		}
		if err := admin.QueryRow(ctx, "SELECT count(*) FROM wf.outbox WHERE tenant_id=$1 AND published_at IS NOT NULL", tenant.id).Scan(&published); err != nil {
			t.Fatal(err)
		}
		totals.Runs += runs
		totals.Waiting += waits
		totals.Succeeded += success
		totals.Tasks += tasks
		totals.Nodes += nodes
		totals.Events += events
		totals.Published += published
		tenantResults = append(tenantResults, map[string]any{"runs": runs, "waiting": waits, "succeeded": success, "tasks_remaining": tasks, "published": published})
	}
	if totals.Runs != residents || totals.Waiting != waiting || totals.Succeeded != active || totals.Tasks != 0 || totals.Nodes != waiting+3*active || totals.Events != waiting+3*active || totals.Published != active {
		t.Fatalf("incorrect final counts: %+v", totals)
	}
	info, err := stream.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if info.State.Msgs != uint64(active) {
		t.Fatalf("durable messages=%d expected=%d", info.State.Msgs, active)
	}
	replayStarted := time.Now()
	// Replay every executable Run through RLS and verify its entire event hash chain.
	if err := loadParallel(active, 16, func(index int) error {
		tenant := tenants[pattern[index%len(pattern)]]
		scope := execctx.MustInject(ctx, tenant.executionContext(runIDs[index], time.Now().Add(10*time.Minute)))
		initial := interpreter.State{RunID: runIDs[index], TenantID: tenant.id, WorkspaceID: tenant.workspace, FlowName: tenant.active.Name, FlowVersion: 1, Status: interpreter.StatusPending}
		replayed, err := engine.ReplayRun(scope, app, it, initial, tenant.active)
		if err != nil {
			return err
		}
		var snapshot []byte
		if err := admin.QueryRow(ctx, "SELECT context FROM wf.runs WHERE tenant_id=$1 AND run_id=$2", tenant.id, runIDs[index]).Scan(&snapshot); err != nil {
			return err
		}
		var persisted interpreter.State
		if err := json.Unmarshal(snapshot, &persisted); err != nil {
			return err
		}
		if !reflect.DeepEqual(replayed, persisted) {
			return fmt.Errorf("replay differs from persisted snapshot: %s", runIDs[index])
		}
		if replayed.Status != interpreter.StatusSucceeded || replayed.Seq != 3 {
			return fmt.Errorf("incorrect replay for %s: status=%s seq=%d", initial.RunID, replayed.Status, replayed.Seq)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	p95 := loadPercentile(queueDelays, 0.95)
	throughput := float64(2*active) / elapsed.Seconds()
	recordedReservation := schedulerReservation
	if recordedReservation == 0 {
		recordedReservation = min(defaultSchedulerReservation, concurrency)
	}
	report := map[string]any{
		"recorded_at": time.Now().UTC(), "host_os": runtime.GOOS, "host_arch": runtime.GOARCH, "go_version": runtime.Version(), "postgres": pgVersion,
		"resident_runs": residents, "waiting_runs": waiting, "executable_runs": active, "capability_tasks": 2 * active, "tenants": tenantResults,
		"worker_concurrency": concurrency, "task_batch": taskBatch, "scheduler_reservation": recordedReservation, "worker_poll_policy": "idle-only", "worker_poll_ms": float64(defaultSchedulerInterval) / float64(time.Millisecond), "pool_max_connections": cfg.MaxConns, "rls_enforced": true,
		"arrival_rate_runs_per_second": arrivalRate, "seed_seconds": seedDuration.Seconds(), "workload_seconds": elapsed.Seconds(), "tasks_per_second": throughput,
		"queue_delay_p50_ms": loadPercentile(queueDelays, 0.50), "queue_delay_p95_ms": p95, "queue_delay_p99_ms": loadPercentile(queueDelays, 0.99), "queue_delay_max_ms": loadPercentile(queueDelays, 1),
		"admission_delay_p95_ms": loadPercentile(admission, 0.95), "replayed_runs": active, "replay_seconds": time.Since(replayStarted).Seconds(), "durable_messages": info.State.Msgs,
		"worker_errors": cycleErrors.Load(), "correctness_passed": !t.Failed(), "latency_target_p95_ms": 200, "latency_target_passed": p95 < 200,
		"throughput_target_tasks_per_second": 3000, "throughput_target_exercised": arrivalRate == 0 || arrivalRate*2 >= 3000, "throughput_target_passed": throughput >= 3000,
		"measurement": "persisted task run_at to worker dispatch; includes ready backlog and poll wait; excludes Broker/provider execution; timestamps are never reset",
	}
	output, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	reportPath := os.Getenv("LANTAI_LOAD_REPORT")
	if reportPath == "" {
		reportPath = fmt.Sprintf("../../build/workflow-execution-load-%d-%d.json", arrivalRate, time.Now().UnixNano())
	}
	if err := os.MkdirAll(filepath.Dir(reportPath), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(reportPath, append(output, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	t.Logf("load report: %s\n%s", reportPath, output)
	if p95 >= 200 {
		t.Errorf("NFR-PERF-02 failed: scheduling P95=%.3fms, required <200ms", p95)
	}
	if (arrivalRate == 0 || arrivalRate*2 >= 3000) && throughput < 3000 {
		t.Errorf("P0.3 throughput target missed: %.1f tasks/s, target 3000", throughput)
	}
}

type loadTenant struct {
	id, workspace, activeFlow, waitFlow string
	active, wait                        *interpreter.Flow
}

func (f loadTenant) executionContext(run string, deadline time.Time) execctx.ExecContext {
	return execctx.ExecContext{TenantID: f.id, WorkspaceID: f.workspace, RunID: run, Principal: execctx.Principal{ID: "load-origin", Kind: execctx.PrincipalService}, TraceID: "load-trace", PolicyVer: "load-pinned-policy", DataClass: execctx.DataClassInternal, Budget: execctx.BudgetLease{RemainingCalls: 2}, Deadline: deadline}
}

type loadBroker struct {
	mu    sync.Mutex
	calls map[string]int
}

func (b *loadBroker) Invoke(ctx context.Context, ref broker.CapabilityRef, input json.RawMessage, key string) (broker.Result, error) {
	ec, err := execctx.NodeFromContext(ctx)
	if err != nil {
		return broker.Result{}, err
	}
	if ref.Name != "load.echo" || ref.Version != 1 || ec.PolicyVer != "load-pinned-policy" || ec.Principal.ID != "load-origin" || ec.Budget.RemainingCalls != 2 || key == "" || !json.Valid(input) {
		return broker.Result{}, errors.New("load invocation lost its pinned identity, input or idempotency key")
	}
	b.mu.Lock()
	b.calls[ec.RunID+"/"+ec.NodeID]++
	b.mu.Unlock()
	return broker.Result{Output: json.RawMessage("{\"ok\":true}"), SideEffect: broker.SideEffectNone}, nil
}
func (*loadBroker) Compensate(context.Context, broker.CapabilityRef, broker.Result) error {
	return errors.New("unexpected load compensation")
}
func loadSetting(t *testing.T, name string, fallback, minimum, maximum int) int {
	t.Helper()
	value := os.Getenv(name)
	if value == "" {
		return fallback
	}
	n, err := strconv.Atoi(value)
	if err != nil || n < minimum || n > maximum {
		t.Fatalf("%s must be in [%d,%d]", name, minimum, maximum)
	}
	return n
}
func loadPercentile(values []float64, p float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sorted := append([]float64(nil), values...)
	slices.Sort(sorted)
	index := int(math.Ceil(float64(len(sorted))*p)) - 1
	if index < 0 {
		index = 0
	}
	return sorted[index]
}
func loadParallel(count, workers int, action func(int) error) error {
	var next atomic.Int64
	var group sync.WaitGroup
	errs := make(chan error, workers)
	for range workers {
		group.Go(func() {
			for {
				index := int(next.Add(1) - 1)
				if index >= count {
					return
				}
				if err := action(index); err != nil {
					errs <- err
					return
				}
			}
		})
	}
	group.Wait()
	close(errs)
	var all []error
	for err := range errs {
		all = append(all, err)
	}
	return errors.Join(all...)
}
