package platform

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/kalandramo/lantai/internal/workflow/engine"
)

type testTransactionSource struct{ engine.TransactionSource }

type testOutboxPublisher struct{}

func (testOutboxPublisher) Publish(context.Context, string, string, []byte) error { return nil }

func TestNewWorkflowWorkerComponentRejectsMissingDependencies(t *testing.T) {
	if _, err := NewWorkflowWorkerComponent(WorkflowWorkerConfig{}); err == nil {
		t.Fatal("worker without dependencies must fail during assembly")
	}
}

func TestNewWorkflowWorkerComponentBuildsInterpreterAndResolver(t *testing.T) {
	component, err := NewWorkflowWorkerComponent(WorkflowWorkerConfig{
		DB: testTransactionSource{}, Publisher: testOutboxPublisher{}, WorkerID: "worker-1", PolicyVersion: "policy-1",
		OnCycleFailure: func(error) {},
	})
	if err != nil {
		t.Fatal(err)
	}
	if component == nil {
		t.Fatal("worker component is nil")
	}
}

func TestWorkflowWorkerOutlivesStartHookContext(t *testing.T) {
	db := &testCycleFailureDB{started: make(chan struct{}, 1), release: make(chan struct{})}
	failures := make(chan error, 1)
	component, err := NewWorkflowWorkerComponent(WorkflowWorkerConfig{
		DB: db, Publisher: testOutboxPublisher{}, WorkerID: "worker-1", PolicyVersion: "policy-1",
		PollInterval: time.Millisecond, OnCycleFailure: func(err error) {
			select {
			case failures <- err:
			default:
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	parent, cancel := context.WithCancel(context.Background())
	if err := component.Start(parent); err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stopCtx, stop := context.WithTimeout(context.Background(), time.Second)
		defer stop()
		if err := component.Dispose(stopCtx); err != nil {
			t.Errorf("dispose workflow worker: %v", err)
		}
	})
	select {
	case <-db.started:
	case <-time.After(time.Second):
		cancel()
		t.Fatal("workflow worker did not begin its first cycle")
	}
	cancel() // Bald cancels the component Start hook context after Start returns.
	close(db.release)
	select {
	case err := <-failures:
		if err == nil {
			t.Fatal("worker reported an empty cycle failure")
		}
	case <-time.After(time.Second):
		t.Fatal("workflow worker stopped with the Start hook context")
	}
}

type testCycleFailureDB struct {
	started chan struct{}
	release chan struct{}
}

func (db *testCycleFailureDB) BeginTx(ctx context.Context, _ pgx.TxOptions) (pgx.Tx, error) {
	select {
	case db.started <- struct{}{}:
	default:
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-db.release:
		return nil, errors.New("injected worker cycle failure")
	}
}

func TestWorkflowRuntimeRequiresDatabaseAndNATSSettings(t *testing.T) {
	t.Setenv("LANTAI_DB_DSN", "")
	t.Setenv("LANTAI_NATS_URL", "")
	component := NewWorkflowRuntimeComponent(WorkflowRuntimeConfig{})
	if err := component.Start(t.Context()); err == nil {
		t.Fatal("runtime without database and NATS settings must fail")
	}
}

func TestWorkflowRuntimeBuildsCapabilityBrokerAfterDatabaseConnect(t *testing.T) {
	t.Setenv("LANTAI_DB_DSN", "postgres://localhost:1/unused?connect_timeout=1")
	t.Setenv("LANTAI_NATS_URL", "nats://unused")
	component := NewWorkflowRuntimeComponent(WorkflowRuntimeConfig{
		TemporalHostPort: "127.0.0.1:7233",
		TriggerService:   NewDeferredChannelTriggerService(),
	})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err := component.Start(ctx)
	if err == nil || !strings.Contains(err.Error(), "connect PostgreSQL") || strings.Contains(err.Error(), "requires a capability Broker") {
		t.Fatalf("runtime should reach database initialization before Broker construction, got %v", err)
	}
}
