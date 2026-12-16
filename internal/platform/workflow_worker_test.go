package platform

import (
	"context"
	"testing"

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

func TestWorkflowRuntimeRequiresDatabaseAndNATSSettings(t *testing.T) {
	t.Setenv("LANTAI_DB_DSN", "")
	t.Setenv("LANTAI_NATS_URL", "")
	component := NewWorkflowRuntimeComponent(WorkflowRuntimeConfig{})
	if err := component.Start(t.Context()); err == nil {
		t.Fatal("runtime without database and NATS settings must fail")
	}
}
