//go:build integration && mixed_runtime

package platform

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/kalandramo/lantai/internal/capability/broker"
	"github.com/kalandramo/lantai/internal/execctx"
	"github.com/kalandramo/lantai/internal/workflow/engine"
	"github.com/kalandramo/lantai/internal/workflow/port"
	"github.com/nats-io/nats.go/jetstream"
	temporalclient "go.temporal.io/sdk/client"
	temporallog "go.temporal.io/sdk/log"
)

// TestMixedWorkflowBackendsRunTogether is the runtime acceptance for
// LANTAI_WORKFLOW_BACKEND=mixed: both workers run in one process and each Run
// remains pinned to the backend selected at start time.
func TestMixedWorkflowBackendsRunTogether(t *testing.T) {
	if os.Getenv("LANTAI_MIXED_RUNTIME") != "1" {
		t.Fatal("use the disposable mixed runtime runner")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()

	pool := integrationPool(t)
	js := integrationJetStream(t)
	streamName := "mixed_runtime_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	stream, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: streamName, Subjects: []string{"workflow.>"}, Storage: jetstream.FileStorage, Duplicates: 30 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		_ = js.DeleteStream(cleanup, streamName)
	})
	publisher, err := NewJetStreamOutboxPublisher(js)
	if err != nil {
		t.Fatal(err)
	}

	tenant, workspace, flowID := uuid.NewString(), uuid.NewString(), uuid.NewString()
	definition := mixedRuntimeDefinition(t)
	hash := sha256.Sum256(definition)
	if _, err := pool.Exec(ctx, "INSERT INTO cp.tenants (tenant_id,name,status,scheduler_weight,created_at) VALUES ($1,'mixed-runtime','active',1,now())", tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "INSERT INTO cp.flows (tenant_id,flow_id,workspace_id,name,created_at) VALUES ($1,$2,$3,'mixed-runtime',now())", tenant, flowID, workspace); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "INSERT INTO cp.flow_versions (tenant_id,flow_id,version,definition,content_hash,published_by,published_at) VALUES ($1,$2,1,$3,$4,$5,now())", tenant, flowID, definition, hash[:], uuid.NewString()); err != nil {
		t.Fatal(err)
	}

	b := &mixedRuntimeBroker{}
	cycleErrors := make(chan error, 8)
	pgWorker, err := NewWorkflowWorkerComponent(WorkflowWorkerConfig{
		DB: pool, Publisher: publisher, CapabilityBroker: b, WorkerID: "mixed-runtime-pg",
		PolicyVersion: "mixed-runtime-policy", Concurrency: 2, PollInterval: 25 * time.Millisecond,
		OnCycleFailure: func(err error) {
			select {
			case cycleErrors <- err:
			default:
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := pgWorker.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 20*time.Second)
		defer stop()
		_ = pgWorker.Dispose(cleanup)
	})

	hostPort := strings.TrimSpace(os.Getenv("LANTAI_TEMPORAL_HOST_PORT"))
	if hostPort == "" {
		hostPort = "127.0.0.1:7233"
	}
	namespace := strings.TrimSpace(os.Getenv("LANTAI_TEMPORAL_NAMESPACE"))
	if namespace == "" {
		namespace = "default"
	}
	taskQueue := "lantai-mixed-runtime-" + strings.ReplaceAll(uuid.NewString(), "-", "")
	client, err := temporalclient.DialContext(ctx, temporalclient.Options{HostPort: hostPort, Namespace: namespace, Logger: mixedRuntimeDiscardLogger{}})
	if err != nil {
		t.Fatalf("connect Temporal at %s: %v", hostPort, err)
	}
	t.Cleanup(client.Close)
	activities := &TemporalActivitySet{DB: pool, Broker: b, Publisher: publisher, OutboxBatch: 50}
	temporalWorker, err := NewTemporalWorkerComponent(client, taskQueue, activities)
	if err != nil {
		t.Fatal(err)
	}
	if err := temporalWorker.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 20*time.Second)
		defer stop()
		_ = temporalWorker.Dispose(cleanup)
	})

	postgresBackend, err := NewPostgresWorkflowBackend(pool)
	if err != nil {
		t.Fatal(err)
	}
	temporalBackend, err := NewTemporalWorkflowBackend(client, taskQueue, pool)
	if err != nil {
		t.Fatal(err)
	}
	router, err := NewWorkflowBackendRouter(pool, postgresBackend, temporalBackend, port.ExecutionBackendPostgres)
	if err != nil {
		t.Fatal(err)
	}

	runs := map[port.ExecutionBackend]string{
		port.ExecutionBackendPostgres: uuid.NewString(),
		port.ExecutionBackendTemporal: uuid.NewString(),
	}
	for backend, runID := range runs {
		at := time.Now().UTC()
		scope := execctx.MustInject(ctx, execctx.ExecContext{
			TenantID: tenant, WorkspaceID: workspace, RunID: runID,
			Principal: execctx.Principal{ID: "mixed-runtime", Kind: execctx.PrincipalService},
			TraceID:   "mixed-runtime-" + string(backend), PolicyVer: "mixed-runtime-policy",
			DataClass: execctx.DataClassInternal, Budget: execctx.BudgetLease{RemainingCalls: 1}, Deadline: at.Add(time.Minute),
		})
		snapshot, err := execctx.MarshalRunSnapshot(scope)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := router.Start(scope, port.StartRequest{
			RunID: port.RunID(runID), FlowID: flowID, FlowName: "mixed-runtime", FlowVersion: 1,
			StartNode: "first", TriggerID: "mixed-runtime", Definition: definition,
			Inputs: json.RawMessage("{\"backend\":\"" + string(backend) + "\"}"), ExecutionContext: snapshot,
			ExecutionBackend: string(backend), OccurredAt: at,
		}); err != nil {
			t.Fatalf("start %s Run: %v", backend, err)
		}
	}

	deadline := time.Now().Add(90 * time.Second)
	for {
		var succeeded int
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM wf.runs WHERE tenant_id=$1::uuid AND state='Succeeded'", tenant).Scan(&succeeded); err != nil {
			t.Fatal(err)
		}
		if succeeded == len(runs) {
			break
		}
		select {
		case err := <-cycleErrors:
			t.Fatalf("workflow worker cycle failed: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("mixed runtime did not drain: succeeded=%d/%d", succeeded, len(runs))
		}
		time.Sleep(250 * time.Millisecond)
	}

	for backend, runID := range runs {
		scope := execctx.MustInject(ctx, execctx.ExecContext{TenantID: tenant, WorkspaceID: workspace, RunID: runID, Principal: execctx.Principal{ID: "mixed-runtime", Kind: execctx.PrincipalService}, TraceID: "mixed-runtime-query", PolicyVer: "mixed-runtime-policy", DataClass: execctx.DataClassInternal, Deadline: time.Now().Add(time.Minute)})
		persisted, err := engine.LookupRunBackend(scope, pool, runID)
		if err != nil || persisted != string(backend) {
			t.Fatalf("Run %s persisted backend = %q, want %q (err=%v)", runID, persisted, backend, err)
		}
		view, err := router.Query(scope, port.RunID(runID))
		if err != nil {
			t.Fatalf("query %s Run: %v", backend, err)
		}
		if !strings.EqualFold(view.Status, "succeeded") {
			t.Fatalf("query %s Run status = %q", backend, view.Status)
		}
	}
	info, err := stream.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if info.State.Msgs != uint64(len(runs)) {
		t.Fatalf("mixed runtime published %d outbox messages, want %d", info.State.Msgs, len(runs))
	}
	t.Logf("mixed runtime accepted: postgres=%s temporal=%s outbox=%d", runs[port.ExecutionBackendPostgres], runs[port.ExecutionBackendTemporal], info.State.Msgs)

	// Keep both backends in a durable wait state, stop both workers, then start
	// replacements. PostgreSQL must reclaim the timer from wf.timers and
	// Temporal must resume the server-persisted workflow after worker restart.
	waitFlowID := uuid.NewString()
	waitDefinition := mixedRuntimeWaitDefinition(t)
	waitHash := sha256.Sum256(waitDefinition)
	if _, err := pool.Exec(ctx, "INSERT INTO cp.flows (tenant_id,flow_id,workspace_id,name,created_at) VALUES ($1,$2,$3,'mixed-runtime-wait',now())", tenant, waitFlowID, workspace); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "INSERT INTO cp.flow_versions (tenant_id,flow_id,version,definition,content_hash,published_by,published_at) VALUES ($1,$2,1,$3,$4,$5,now())", tenant, waitFlowID, waitDefinition, waitHash[:], uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	waitRuns := map[port.ExecutionBackend]string{
		port.ExecutionBackendPostgres: uuid.NewString(),
		port.ExecutionBackendTemporal: uuid.NewString(),
	}
	for backend, runID := range waitRuns {
		at := time.Now().UTC()
		scope := execctx.MustInject(ctx, execctx.ExecContext{TenantID: tenant, WorkspaceID: workspace, RunID: runID, Principal: execctx.Principal{ID: "mixed-runtime", Kind: execctx.PrincipalService}, TraceID: "mixed-runtime-wait-" + string(backend), PolicyVer: "mixed-runtime-policy", DataClass: execctx.DataClassInternal, Budget: execctx.BudgetLease{RemainingCalls: 1}, Deadline: at.Add(time.Minute)})
		snapshot, err := execctx.MarshalRunSnapshot(scope)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := router.Start(scope, port.StartRequest{RunID: port.RunID(runID), FlowID: waitFlowID, FlowName: "mixed-runtime-wait", FlowVersion: 1, StartNode: "wait", TriggerID: "mixed-runtime-wait", Definition: waitDefinition, Inputs: json.RawMessage("{}"), ExecutionContext: snapshot, ExecutionBackend: string(backend), OccurredAt: at}); err != nil {
			t.Fatalf("start waiting %s Run: %v", backend, err)
		}
	}
	waitingDeadline := time.Now().Add(30 * time.Second)
	for {
		var waiting int
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM wf.runs WHERE tenant_id=$1::uuid AND flow_id=$2::uuid AND state='Waiting'", tenant, waitFlowID).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting == len(waitRuns) {
			break
		}
		if time.Now().After(waitingDeadline) {
			t.Fatalf("mixed runtime wait Runs did not reach Waiting: %d/%d", waiting, len(waitRuns))
		}
		time.Sleep(100 * time.Millisecond)
	}
	stopCtx, stop := context.WithTimeout(context.Background(), 20*time.Second)
	if err := pgWorker.Dispose(stopCtx); err != nil {
		stop()
		t.Fatal(err)
	}
	if err := temporalWorker.Dispose(stopCtx); err != nil {
		stop()
		t.Fatal(err)
	}
	stop()

	pgWorker, err = NewWorkflowWorkerComponent(WorkflowWorkerConfig{
		DB: pool, Publisher: publisher, CapabilityBroker: b, WorkerID: "mixed-runtime-pg-restarted",
		PolicyVersion: "mixed-runtime-policy", Concurrency: 2, PollInterval: 25 * time.Millisecond,
		OnCycleFailure: func(err error) {
			select {
			case cycleErrors <- err:
			default:
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := pgWorker.Start(ctx); err != nil {
		t.Fatal(err)
	}
	temporalWorker, err = NewTemporalWorkerComponent(client, taskQueue, activities)
	if err != nil {
		t.Fatal(err)
	}
	if err := temporalWorker.Start(ctx); err != nil {
		t.Fatal(err)
	}
	recoveryDeadline := time.Now().Add(45 * time.Second)
	for {
		var succeeded int
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM wf.runs WHERE tenant_id=$1::uuid AND flow_id=$2::uuid AND state='Succeeded'", tenant, waitFlowID).Scan(&succeeded); err != nil {
			t.Fatal(err)
		}
		if succeeded == len(waitRuns) {
			break
		}
		select {
		case err := <-cycleErrors:
			t.Fatalf("restarted PostgreSQL worker cycle failed: %v", err)
		default:
		}
		if time.Now().After(recoveryDeadline) {
			t.Fatalf("mixed runtime restart did not recover wait Runs: %d/%d", succeeded, len(waitRuns))
		}
		time.Sleep(250 * time.Millisecond)
	}
	for backend, runID := range waitRuns {
		lookupCtx := execctx.MustInject(ctx, execctx.ExecContext{
			TenantID: tenant, WorkspaceID: workspace, RunID: runID,
			Principal: execctx.Principal{ID: "mixed-runtime", Kind: execctx.PrincipalService},
			TraceID: "mixed-runtime-recovery-lookup-" + string(backend), PolicyVer: "mixed-runtime-policy",
			DataClass: execctx.DataClassInternal, Deadline: time.Now().Add(time.Minute),
		})
		if persisted, err := engine.LookupRunBackend(lookupCtx, pool, runID); err != nil || persisted != string(backend) {
			t.Fatalf("recovered Run %s persisted backend = %q, want %q (err=%v)", runID, persisted, backend, err)
		}
	}
	t.Logf("mixed runtime restart recovery accepted: postgres=%s temporal=%s", waitRuns[port.ExecutionBackendPostgres], waitRuns[port.ExecutionBackendTemporal])

	benchmarkRuns := mixedRuntimeBenchmarkSetting(t)
	if benchmarkRuns == 0 {
		return
	}
	benchmarkStarted := time.Now()
	var postgresRuns, temporalRuns int
	for i := 0; i < benchmarkRuns; i++ {
		backend := port.ExecutionBackendPostgres
		if i%2 == 1 {
			backend = port.ExecutionBackendTemporal
		}
		runID := uuid.NewString()
		at := time.Now().UTC()
		scope := execctx.MustInject(ctx, execctx.ExecContext{TenantID: tenant, WorkspaceID: workspace, RunID: runID, Principal: execctx.Principal{ID: "mixed-runtime-benchmark", Kind: execctx.PrincipalService}, TraceID: fmt.Sprintf("mixed-runtime-benchmark-%d", i), PolicyVer: "mixed-runtime-policy", DataClass: execctx.DataClassInternal, Budget: execctx.BudgetLease{RemainingCalls: 1}, Deadline: at.Add(5 * time.Minute)})
		snapshot, err := execctx.MarshalRunSnapshot(scope)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := router.Start(scope, port.StartRequest{RunID: port.RunID(runID), FlowID: flowID, FlowName: "mixed-runtime", FlowVersion: 1, StartNode: "first", TriggerID: "mixed-runtime-benchmark", Definition: definition, Inputs: json.RawMessage("{}"), ExecutionContext: snapshot, ExecutionBackend: string(backend), OccurredAt: at}); err != nil {
			t.Fatalf("start benchmark %s Run: %v", backend, err)
		}
		if backend == port.ExecutionBackendPostgres {
			postgresRuns++
		} else {
			temporalRuns++
		}
	}
	startElapsed := time.Since(benchmarkStarted)
	benchmarkDeadline := time.Now().Add(3 * time.Minute)
	for {
		var succeeded int
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM wf.runs WHERE tenant_id=$1::uuid AND flow_id=$2::uuid AND state='Succeeded'", tenant, flowID).Scan(&succeeded); err != nil {
			t.Fatal(err)
		}
		if succeeded >= 2+benchmarkRuns {
			break
		}
		select {
		case err := <-cycleErrors:
			t.Fatalf("benchmark PostgreSQL worker cycle failed: %v", err)
		default:
		}
		if time.Now().After(benchmarkDeadline) {
			t.Fatalf("mixed runtime benchmark did not drain: succeeded=%d want=%d", succeeded, 2+benchmarkRuns)
		}
		time.Sleep(250 * time.Millisecond)
	}
	drainElapsed := time.Since(benchmarkStarted)
	report := map[string]any{
		"recorded_at": time.Now().UTC(), "host_os": runtime.GOOS, "host_arch": runtime.GOARCH, "go_version": runtime.Version(),
		"runs": benchmarkRuns, "postgres_runs": postgresRuns, "temporal_runs": temporalRuns,
		"start_seconds": startElapsed.Seconds(), "drain_seconds": drainElapsed.Seconds(),
		"workflow_starts_per_second":  float64(benchmarkRuns) / startElapsed.Seconds(),
		"capability_tasks_per_second": float64(benchmarkRuns) / drainElapsed.Seconds(),
		"correctness_passed":          true,
		"measurement":                 "Mixed PostgreSQL Worker and Temporal Worker in one process; one capability transition per Run; Run assignment alternates between backends.",
	}
	encoded, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	reportPath := strings.TrimSpace(os.Getenv("LANTAI_MIXED_RUNTIME_REPORT"))
	if reportPath != "" {
		if err := os.MkdirAll(filepath.Dir(reportPath), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(reportPath, append(encoded, '\n'), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("mixed runtime benchmark: %s", encoded)
}

func mixedRuntimeDefinition(t *testing.T) []byte {
	t.Helper()
	definition, err := json.Marshal(map[string]any{
		"apiVersion": "flow/v1", "kind": "Flow",
		"metadata": map[string]any{"name": "mixed-runtime", "version": 1},
		"triggers": []any{map[string]any{"id": "mixed-runtime", "type": "manual", "start": "first"}},
		"nodes": []any{
			map[string]any{"id": "first", "type": "capability", "capability": "load.echo@1", "next": "done", "timeout": "20m"},
			map[string]any{"id": "done", "type": "end"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return definition
}

func mixedRuntimeWaitDefinition(t *testing.T) []byte {
	t.Helper()
	definition, err := json.Marshal(map[string]any{
		"apiVersion": "flow/v1", "kind": "Flow",
		"metadata": map[string]any{"name": "mixed-runtime-wait", "version": 1},
		"triggers": []any{map[string]any{"id": "mixed-runtime-wait", "type": "manual", "start": "wait"}},
		"nodes": []any{
			map[string]any{"id": "wait", "type": "wait", "for": "8s", "next": "done"},
			map[string]any{"id": "done", "type": "end"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return definition
}

func mixedRuntimeBenchmarkSetting(t *testing.T) int {
	t.Helper()
	value := strings.TrimSpace(os.Getenv("LANTAI_MIXED_RUNTIME_RUNS"))
	if value == "" {
		return 0
	}
	n, err := strconv.Atoi(value)
	if err != nil || n < 1 || n > 10000 {
		t.Fatalf("LANTAI_MIXED_RUNTIME_RUNS must be in [1,10000]")
	}
	return n
}

type mixedRuntimeBroker struct{}

func (*mixedRuntimeBroker) Invoke(ctx context.Context, ref broker.CapabilityRef, input json.RawMessage, key string) (broker.Result, error) {
	if _, err := execctx.NodeFromContext(ctx); err != nil {
		return broker.Result{}, err
	}
	if ref.Name != "load.echo" || ref.Version != 1 || key == "" || !json.Valid(input) {
		return broker.Result{}, errors.New("invalid mixed runtime capability request")
	}
	return broker.Result{Output: json.RawMessage("{\"ok\":true}"), SideEffect: broker.SideEffectNone}, nil
}

func (*mixedRuntimeBroker) Compensate(context.Context, broker.CapabilityRef, broker.Result) error {
	return fmt.Errorf("unexpected mixed runtime compensation")
}

type mixedRuntimeDiscardLogger struct{}

var _ temporallog.Logger = mixedRuntimeDiscardLogger{}

func (mixedRuntimeDiscardLogger) Debug(string, ...any) {}
func (mixedRuntimeDiscardLogger) Info(string, ...any)  {}
func (mixedRuntimeDiscardLogger) Warn(string, ...any)  {}
func (mixedRuntimeDiscardLogger) Error(string, ...any) {}
