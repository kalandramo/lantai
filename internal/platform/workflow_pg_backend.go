package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kalandramo/lantai/internal/execctx"
	"github.com/kalandramo/lantai/internal/workflow/engine"
	"github.com/kalandramo/lantai/internal/workflow/interpreter"
	"github.com/kalandramo/lantai/internal/workflow/port"
	store "github.com/kalandramo/lantai/internal/workflow/store/gen"
)

// PostgresWorkflowBackend is the P0 reference adapter behind Workflow Port.
// Channel ingress may use startTx to keep its durable receipt and Run start in
// one PostgreSQL transaction; callers outside ingress use Start.
type PostgresWorkflowBackend struct {
	db          *pgxpool.Pool
	interpreter *interpreter.Interpreter
}

var _ port.Backend = (*PostgresWorkflowBackend)(nil)

func NewPostgresWorkflowBackend(db *pgxpool.Pool) (*PostgresWorkflowBackend, error) {
	if db == nil {
		return nil, errors.New("platform: PostgreSQL workflow backend requires database")
	}
	it, err := NewWorkflowInterpreter()
	if err != nil {
		return nil, err
	}
	return &PostgresWorkflowBackend{db: db, interpreter: it}, nil
}

func (b *PostgresWorkflowBackend) Start(ctx context.Context, req port.StartRequest) (port.RunID, error) {
	backend, err := port.ResolveExecutionBackend(req.ExecutionBackend, port.ExecutionBackendPostgres)
	if err != nil || backend != port.ExecutionBackendPostgres {
		return "", fmt.Errorf("platform: PostgreSQL backend cannot own %q", req.ExecutionBackend)
	}
	req.ExecutionBackend = string(backend)
	if err := b.validateStart(ctx, &req); err != nil {
		return "", err
	}
	flow, err := compileStoredFlowAt(req.Definition, req.FlowName, req.FlowVersion, req.StartNode)
	if err != nil {
		return "", err
	}
	if err := engine.StartRunWithBackend(ctx, b.db, b.interpreter, req.FlowID, req.TriggerID, flow, req.Inputs, req.OccurredAt, string(backend)); err != nil {
		return "", fmt.Errorf("platform: start PostgreSQL Run %s: %w", req.RunID, err)
	}
	return req.RunID, nil
}

type transactionalWorkflowBackend interface {
	port.Backend
	startTx(context.Context, pgx.Tx, port.StartRequest) (port.RunID, error)
}

var _ transactionalWorkflowBackend = (*PostgresWorkflowBackend)(nil)

func (b *PostgresWorkflowBackend) startTx(ctx context.Context, tx pgx.Tx, req port.StartRequest) (port.RunID, error) {
	backend, err := port.ResolveExecutionBackend(req.ExecutionBackend, port.ExecutionBackendPostgres)
	if err != nil || backend != port.ExecutionBackendPostgres {
		return "", fmt.Errorf("platform: PostgreSQL backend cannot own %q", req.ExecutionBackend)
	}
	req.ExecutionBackend = string(backend)
	if err := b.validateStart(ctx, &req); err != nil {
		return "", err
	}
	flow, err := compileStoredFlowAt(req.Definition, req.FlowName, req.FlowVersion, req.StartNode)
	if err != nil {
		return "", err
	}
	if err := engine.StartRunTxWithBackend(ctx, tx, b.interpreter, req.FlowID, req.TriggerID, flow, req.Inputs, req.OccurredAt, string(backend)); err != nil {
		return "", fmt.Errorf("platform: start PostgreSQL Run %s: %w", req.RunID, err)
	}
	return req.RunID, nil
}

func (b *PostgresWorkflowBackend) validateStart(ctx context.Context, req *port.StartRequest) error {
	if b == nil || b.db == nil || b.interpreter == nil || req == nil {
		return errors.New("platform: invalid PostgreSQL workflow start")
	}
	if req.OccurredAt.IsZero() {
		req.OccurredAt = time.Now().UTC()
	}
	if !json.Valid(req.Definition) || !json.Valid(req.Inputs) || !json.Valid(req.ExecutionContext) {
		return errors.New("platform: invalid PostgreSQL workflow start payload")
	}
	ec, err := runScope(ctx, req.RunID)
	if err != nil {
		return err
	}
	snapshotCtx, err := execctx.RestoreRunSnapshot(context.Background(), req.ExecutionContext)
	if err != nil {
		return fmt.Errorf("platform: restore PostgreSQL Run context: %w", err)
	}
	snapshot, err := execctx.FromContext(snapshotCtx)
	if err != nil || snapshot.TenantID != ec.TenantID || snapshot.WorkspaceID != ec.WorkspaceID || snapshot.RunID != string(req.RunID) {
		return fmt.Errorf("platform: PostgreSQL Run context does not match control request: %w", execctx.ErrIncompleteContext)
	}
	return nil
}

func (b *PostgresWorkflowBackend) Signal(ctx context.Context, runID port.RunID, signal port.Signal) error {
	if _, err := runScope(ctx, runID); err != nil {
		return err
	}
	if signal.Name == "" || signal.DedupKey == "" || signal.OccurredAt.IsZero() || !json.Valid(signal.Payload) {
		return errors.New("platform: invalid PostgreSQL Run signal")
	}
	if _, err := engine.ReceiveSignal(ctx, b.db, signal.Name, signal.DedupKey, signal.Payload, signal.OccurredAt); err != nil {
		return fmt.Errorf("platform: signal PostgreSQL Run %s: %w", runID, err)
	}
	return nil
}

func (b *PostgresWorkflowBackend) Cancel(ctx context.Context, runID port.RunID, reason string) error {
	ec, err := runScope(ctx, runID)
	if err != nil {
		return err
	}
	if reason == "" {
		return errors.New("platform: PostgreSQL Run cancellation reason is required")
	}
	at := time.Now().UTC()
	return pgx.BeginTxFunc(ctx, b.db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		q := store.New(tx)
		if err := q.SetLocalTenant(ctx, ec.TenantID); err != nil {
			return err
		}
		var raw []byte
		var version int64
		var workspaceID string
		if err := tx.QueryRow(ctx, `SELECT context, version, workspace_id::text FROM wf.runs WHERE tenant_id=$1::uuid AND run_id=$2::uuid FOR UPDATE`, ec.TenantID, string(runID)).Scan(&raw, &version, &workspaceID); err != nil {
			return err
		}
		var state interpreter.State
		if err := json.Unmarshal(raw, &state); err != nil {
			return fmt.Errorf("decode PostgreSQL Run state: %w", err)
		}
		if state.Status.Terminal() {
			return nil
		}
		runEC := ec
		runEC.WorkspaceID = workspaceID
		runCtx, err := execctx.Inject(ctx, runEC)
		if err != nil {
			return err
		}
		flow, err := NewWorkflowFlowResolver(b.db)(runCtx, state.FlowName, state.FlowVersion)
		if err != nil {
			return err
		}
		transition, err := b.interpreter.Next(state, interpreter.Event{Seq: state.Seq + 1, Kind: interpreter.EvRunCancelled, OccurredAt: at, Reason: reason}, flow)
		if err != nil {
			return err
		}
		return engine.NewApplier(tx).Apply(runCtx, transition, version, at)
	})
}

func (b *PostgresWorkflowBackend) Query(ctx context.Context, runID port.RunID) (port.RunView, error) {
	ec, err := runScope(ctx, runID)
	if err != nil {
		return port.RunView{}, err
	}
	var raw []byte
	var updatedAt time.Time
	err = pgx.BeginTxFunc(ctx, b.db, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		q := store.New(tx)
		if err := q.SetLocalTenant(ctx, ec.TenantID); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT context, updated_at FROM wf.runs WHERE tenant_id=$1::uuid AND run_id=$2::uuid`, ec.TenantID, string(runID)).Scan(&raw, &updatedAt)
	})
	if err != nil {
		return port.RunView{}, fmt.Errorf("platform: query PostgreSQL Run %s: %w", runID, err)
	}
	var state interpreter.State
	if err := json.Unmarshal(raw, &state); err != nil {
		return port.RunView{}, fmt.Errorf("decode PostgreSQL Run state: %w", err)
	}
	return port.RunView{RunID: runID, FlowName: state.FlowName, FlowVersion: state.FlowVersion, Status: string(state.Status), LastEventSeq: state.Seq, UpdatedAt: updatedAt}, nil
}
