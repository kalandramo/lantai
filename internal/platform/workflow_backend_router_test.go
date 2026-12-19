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
	starts []port.StartRequest
}

func (b *recordingWorkflowBackend) Start(_ context.Context, req port.StartRequest) (port.RunID, error) {
	b.starts = append(b.starts, req)
	return req.RunID, nil
}
func (*recordingWorkflowBackend) Signal(context.Context, port.RunID, port.Signal) error { return nil }
func (*recordingWorkflowBackend) Cancel(context.Context, port.RunID, string) error      { return nil }
func (*recordingWorkflowBackend) Query(context.Context, port.RunID) (port.RunView, error) {
	return port.RunView{}, nil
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
