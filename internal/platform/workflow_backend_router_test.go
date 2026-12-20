package platform

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/kalandramo/lantai/internal/workflow/engine"
	"github.com/kalandramo/lantai/internal/workflow/port"
)

type routerDB struct{}

func (routerDB) BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error) {
	return nil, errors.New("router test database is not used")
}

type recordingWorkflowBackend struct {
	starts    []port.StartRequest
	signals   []port.Signal
	cancels   []string
	queries   []port.RunID
	queryView port.RunView
}

func (b *recordingWorkflowBackend) Start(_ context.Context, req port.StartRequest) (port.RunID, error) {
	b.starts = append(b.starts, req)
	return req.RunID, nil
}
func (b *recordingWorkflowBackend) Signal(_ context.Context, _ port.RunID, signal port.Signal) error {
	b.signals = append(b.signals, signal)
	return nil
}
func (b *recordingWorkflowBackend) Cancel(_ context.Context, _ port.RunID, reason string) error {
	b.cancels = append(b.cancels, reason)
	return nil
}
func (b *recordingWorkflowBackend) Query(_ context.Context, runID port.RunID) (port.RunView, error) {
	b.queries = append(b.queries, runID)
	return b.queryView, nil
}

func TestWorkflowBackendRouterRoutesExplicitBackend(t *testing.T) {
	postgres := &recordingWorkflowBackend{}
	temporal := &recordingWorkflowBackend{}
	router, err := NewWorkflowBackendRouter(routerDB{}, postgres, temporal, port.ExecutionBackendPostgres)
	if err != nil {
		t.Fatal(err)
	}
	request := port.StartRequest{RunID: "run-temporal", ExecutionBackend: string(port.ExecutionBackendTemporal), OccurredAt: time.Now().UTC()}
	if _, err := router.Start(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	if len(temporal.starts) != 1 || len(postgres.starts) != 0 {
		t.Fatalf("explicit Temporal route did not select Temporal: postgres=%d temporal=%d", len(postgres.starts), len(temporal.starts))
	}
	if temporal.starts[0].ExecutionBackend != string(port.ExecutionBackendTemporal) {
		t.Fatalf("router did not normalize Temporal backend: %#v", temporal.starts[0])
	}
}

func TestWorkflowBackendRouterUsesPostgresDefault(t *testing.T) {
	postgres := &recordingWorkflowBackend{}
	temporal := &recordingWorkflowBackend{}
	router, err := NewWorkflowBackendRouter(routerDB{}, postgres, temporal, port.ExecutionBackendPostgres)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := router.Start(context.Background(), port.StartRequest{RunID: "run-postgres"}); err != nil {
		t.Fatal(err)
	}
	if len(postgres.starts) != 1 || postgres.starts[0].ExecutionBackend != string(port.ExecutionBackendPostgres) {
		t.Fatalf("missing backend did not use PostgreSQL default: %#v", postgres.starts)
	}
}

func TestResolveExecutionBackendRejectsUnknownValue(t *testing.T) {
	if _, err := port.ResolveExecutionBackend("workflow-x", port.ExecutionBackendPostgres); err == nil {
		t.Fatal("unknown execution backend must be rejected")
	}
}

var _ engine.TransactionSource = routerDB{}
