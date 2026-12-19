//go:build integration && temporal_load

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
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kalandramo/lantai/internal/capability/broker"
	"github.com/kalandramo/lantai/internal/execctx"
	"github.com/kalandramo/lantai/internal/workflow/port"
	"github.com/nats-io/nats.go/jetstream"
	temporalclient "go.temporal.io/sdk/client"
	temporallog "go.temporal.io/sdk/log"
)

// TestTemporalWorkflowExecutionLoad measures the Temporal adapter against the
// same two capability transition shape used by TestWorkflowExecutionLoad.
func TestTemporalWorkflowExecutionLoad(t *testing.T) {
	if os.Getenv("LANTAI_LOAD_DISPOSABLE") != "1" {
		t.Fatal("use the disposable Temporal load runner")
	}
	runs := temporalLoadSetting(t, "LANTAI_TEMPORAL_RUNS", 1000, 10, 100000)
	concurrency := temporalLoadSetting(t, "LANTAI_TEMPORAL_CONCURRENCY", 64, 1, 256)
	hostPort := strings.TrimSpace(os.Getenv("LANTAI_TEMPORAL_HOST_PORT"))
	if hostPort == "" {
		hostPort = "127.0.0.1:7233"
	}
	namespace := strings.TrimSpace(os.Getenv("LANTAI_TEMPORAL_NAMESPACE"))
	if namespace == "" {
		namespace = "default"
	}
	taskQueue := strings.TrimSpace(os.Getenv("LANTAI_TEMPORAL_TASK_QUEUE"))
	if taskQueue == "" {
		taskQueue = "lantai-temporal-load"
	}

	admin := integrationPool(t)
	ctx := t.Context()
	var pgVersion string
	if err := admin.QueryRow(ctx, "SELECT version()").Scan(&pgVersion); err != nil {
		t.Fatal(err)
	}
	role := "temporal_load_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := admin.Exec(ctx, "CREATE ROLE "+role+" NOSUPERUSER NOBYPASSRLS"); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{"GRANT USAGE ON SCHEMA wf,cp TO ", "GRANT SELECT,INSERT,UPDATE,DELETE ON ALL TABLES IN SCHEMA wf TO ", "GRANT SELECT ON cp.flows,cp.flow_versions TO ", "GRANT SELECT,UPDATE ON cp.tenants TO "} {
		if _, err := admin.Exec(ctx, statement+role); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = admin.Exec(cleanup, "DROP OWNED BY "+role)
		_, _ = admin.Exec(cleanup, "DROP ROLE "+role)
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

	tenant, workspace, flowID := uuid.NewString(), uuid.NewString(), uuid.NewString()
	definition := temporalLoadDefinition(t)
	hash := sha256.Sum256(definition)
	if _, err := admin.Exec(ctx, "INSERT INTO cp.tenants (tenant_id,name,status,scheduler_weight,created_at) VALUES ($1,'temporal-load','active',1,now())", tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, "INSERT INTO cp.flows (tenant_id,flow_id,workspace_id,name,created_at) VALUES ($1,$2,$3,'temporal-load',now())", tenant, flowID, workspace); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, "INSERT INTO cp.flow_versions (tenant_id,flow_id,version,definition,content_hash,published_by,published_at) VALUES ($1,$2,1,$3,$4,$5,now())", tenant, flowID, definition, hash[:], uuid.NewString()); err != nil {
		t.Fatal(err)
	}

	js := integrationJetStream(t)
	streamName := "temporal_load_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	stream, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: streamName, Subjects: []string{"workflow.>"}, Storage: jetstream.FileStorage, Duplicates: 30 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = js.DeleteStream(cleanup, streamName)
	})
	publisher, err := NewJetStreamOutboxPublisher(js)
	if err != nil {
		t.Fatal(err)
	}

	client, err := temporalclient.DialContext(ctx, temporalclient.Options{HostPort: hostPort, Namespace: namespace, Logger: temporalLoadDiscardLogger{}})
	if err != nil {
		t.Fatalf("connect Temporal at %s: %v", hostPort, err)
	}
	t.Cleanup(client.Close)
	activities := &TemporalActivitySet{DB: app, Broker: &temporalLoadBroker{}, Publisher: publisher, OutboxBatch: 100}
	worker, err := NewTemporalWorkerComponent(client, taskQueue, activities)
	if err != nil {
		t.Fatal(err)
	}
	if err := worker.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = worker.Dispose(cleanup)
	})
	backend, err := NewTemporalWorkflowBackend(client, taskQueue)
	if err != nil {
		t.Fatal(err)
	}

	startedAt := time.Now()
	if err := temporalLoadParallel(runs, concurrency, func(index int) error {
		runID, occurred := uuid.NewString(), time.Now().UTC()
		scope, err := execctx.Inject(ctx, execctx.ExecContext{TenantID: tenant, WorkspaceID: workspace, RunID: runID, Principal: execctx.Principal{ID: "temporal-load", Kind: execctx.PrincipalService}, TraceID: fmt.Sprintf("temporal-load-%d", index), PolicyVer: "temporal-load-policy", DataClass: execctx.DataClassInternal, Budget: execctx.BudgetLease{RemainingCalls: 2}, Deadline: occurred.Add(30 * time.Minute)})
		if err != nil {
			return err
		}
		snapshot, err := execctx.MarshalRunSnapshot(scope)
		if err != nil {
			return err
		}
		_, err = backend.Start(scope, port.StartRequest{RunID: port.RunID(runID), FlowID: flowID, FlowName: "temporal-load", FlowVersion: 1, StartNode: "first", TriggerID: "load-manual", Definition: definition, Inputs: json.RawMessage("{}"), ExecutionContext: snapshot, OccurredAt: occurred})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	startElapsed := time.Since(startedAt)
	deadline := time.Now().Add(20 * time.Minute)
	var succeeded, unpublished int
	for {
		if err := admin.QueryRow(ctx, "SELECT count(*) FROM wf.runs WHERE tenant_id=$1 AND flow_id=$2 AND state='Succeeded'", tenant, flowID).Scan(&succeeded); err != nil {
			t.Fatal(err)
		}
		if err := admin.QueryRow(ctx, "SELECT count(*) FROM wf.outbox WHERE tenant_id=$1 AND published_at IS NULL", tenant).Scan(&unpublished); err != nil {
			t.Fatal(err)
		}
		if succeeded == runs && unpublished == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("Temporal load did not drain: succeeded=%d/%d unpublished=%d", succeeded, runs, unpublished)
		}
		time.Sleep(500 * time.Millisecond)
	}
	drainElapsed := time.Since(startedAt)
	var totalRuns, totalTasks, totalNodes, totalEvents, totalPublished int
	if err := admin.QueryRow(ctx, "SELECT count(*) FROM wf.runs WHERE tenant_id=$1 AND flow_id=$2", tenant, flowID).Scan(&totalRuns); err != nil {
		t.Fatal(err)
	}
	if err := admin.QueryRow(ctx, "SELECT count(*) FROM wf.tasks WHERE tenant_id=$1", tenant).Scan(&totalTasks); err != nil {
		t.Fatal(err)
	}
	if err := admin.QueryRow(ctx, "SELECT count(*) FROM wf.node_executions WHERE tenant_id=$1", tenant).Scan(&totalNodes); err != nil {
		t.Fatal(err)
	}
	if err := admin.QueryRow(ctx, "SELECT count(*) FROM wf.run_events WHERE tenant_id=$1", tenant).Scan(&totalEvents); err != nil {
		t.Fatal(err)
	}
	if err := admin.QueryRow(ctx, "SELECT count(*) FROM wf.outbox WHERE tenant_id=$1 AND published_at IS NOT NULL", tenant).Scan(&totalPublished); err != nil {
		t.Fatal(err)
	}
	info, err := stream.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if totalRuns != runs || succeeded != runs || totalTasks != 0 || totalNodes != 3*runs || totalEvents != 3*runs || totalPublished != runs || info.State.Msgs != uint64(runs) {
		t.Fatalf("incorrect final counts: runs=%d succeeded=%d tasks=%d nodes=%d events=%d published=%d messages=%d", totalRuns, succeeded, totalTasks, totalNodes, totalEvents, totalPublished, info.State.Msgs)
	}

	output, err := json.MarshalIndent(map[string]any{"recorded_at": time.Now().UTC(), "host_os": runtime.GOOS, "host_arch": runtime.GOARCH, "go_version": runtime.Version(), "postgres": pgVersion, "temporal_host_port": hostPort, "temporal_namespace": namespace, "temporal_task_queue": taskQueue, "runs": runs, "concurrency": concurrency, "start_seconds": startElapsed.Seconds(), "drain_seconds": drainElapsed.Seconds(), "workflow_starts_per_second": float64(runs) / startElapsed.Seconds(), "capability_tasks_per_second": float64(2*runs) / drainElapsed.Seconds(), "total_runs": totalRuns, "succeeded_runs": succeeded, "tasks_remaining": totalTasks, "node_executions": totalNodes, "run_events": totalEvents, "published_outbox": totalPublished, "durable_messages": info.State.Msgs, "correctness_passed": true, "measurement": "Temporal client start rate and end-to-end drain; drain includes start projection, capability Broker mock, event projection and JetStream outbox activities"}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	reportPath := os.Getenv("LANTAI_TEMPORAL_REPORT")
	if reportPath == "" {
		reportPath = fmt.Sprintf("../../build/temporal-workflow-load-%d.json", time.Now().UnixNano())
	}
	if err := os.MkdirAll(filepath.Dir(reportPath), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(reportPath, append(output, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	t.Logf("Temporal load report: %s\\n%s", reportPath, output)
}

func temporalLoadDefinition(t *testing.T) []byte {
	t.Helper()
	definition, err := json.Marshal(map[string]any{"apiVersion": "flow/v1", "kind": "Flow", "metadata": map[string]any{"name": "temporal-load", "version": 1}, "triggers": []any{map[string]any{"id": "manual", "type": "manual", "start": "first"}}, "nodes": []map[string]any{{"id": "first", "type": "capability", "capability": "load.echo@1", "next": "second", "timeout": "20m"}, {"id": "second", "type": "capability", "capability": "load.echo@1", "next": "done", "timeout": "20m"}, {"id": "done", "type": "end"}}})
	if err != nil {
		t.Fatal(err)
	}
	return definition
}

type temporalLoadBroker struct{ mu sync.Mutex }

type temporalLoadDiscardLogger struct{}

var _ temporallog.Logger = temporalLoadDiscardLogger{}

func (temporalLoadDiscardLogger) Debug(string, ...any) {}
func (temporalLoadDiscardLogger) Info(string, ...any)  {}
func (temporalLoadDiscardLogger) Warn(string, ...any)  {}
func (temporalLoadDiscardLogger) Error(string, ...any) {}

func (b *temporalLoadBroker) Invoke(ctx context.Context, ref broker.CapabilityRef, input json.RawMessage, key string) (broker.Result, error) {
	if _, err := execctx.NodeFromContext(ctx); err != nil {
		return broker.Result{}, err
	}
	if ref.Name != "load.echo" || ref.Version != 1 || key == "" || !json.Valid(input) {
		return broker.Result{}, errors.New("invalid Temporal load capability request")
	}
	b.mu.Lock()
	b.mu.Unlock()
	return broker.Result{Output: json.RawMessage("{\"ok\":true}"), SideEffect: broker.SideEffectNone}, nil
}
func (*temporalLoadBroker) Compensate(context.Context, broker.CapabilityRef, broker.Result) error {
	return errors.New("unexpected load compensation")
}
func temporalLoadSetting(t *testing.T, name string, fallback, minimum, maximum int) int {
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
func temporalLoadParallel(count, workers int, action func(int) error) error {
	var next int
	var mu sync.Mutex
	var group sync.WaitGroup
	errs := make(chan error, workers)
	for range workers {
		group.Add(1)
		go func() {
			defer group.Done()
			for {
				mu.Lock()
				index := next
				next++
				mu.Unlock()
				if index >= count {
					return
				}
				if err := action(index); err != nil {
					errs <- err
					return
				}
			}
		}()
	}
	group.Wait()
	close(errs)
	var all []error
	for err := range errs {
		all = append(all, err)
	}
	return errors.Join(all...)
}
