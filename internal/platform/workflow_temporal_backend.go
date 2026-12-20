package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/kalandramo/lantai/internal/execctx"
	"github.com/kalandramo/lantai/internal/workflow/engine"
	"github.com/kalandramo/lantai/internal/workflow/port"
	"go.temporal.io/api/enums/v1"
	temporalclient "go.temporal.io/sdk/client"
	"go.temporal.io/sdk/temporal"
)

const (
	lantaiRunWorkflowType = "lantai.run"
	lantaiRunQueryName    = "lantai.run.view"
	lantaiRunSignalName   = "lantai.run.signal"
	lantaiRunCancelName   = "lantai.run.cancel"
)

type temporalCancelRequest struct {
	Reason string `json:"reason"`
}

// TemporalWorkflowBackend implements the Workflow Port control operations.
// The workflow and activities are registered by the workflow runtime component.
type TemporalWorkflowBackend struct {
	client    temporalclient.Client
	taskQueue string
	db        engine.TransactionSource
}

func NewTemporalWorkflowBackend(client temporalclient.Client, taskQueue string, db ...engine.TransactionSource) (*TemporalWorkflowBackend, error) {
	if client == nil || taskQueue == "" {
		return nil, errors.New("platform: Temporal client and task queue are required")
	}
	var source engine.TransactionSource
	if len(db) > 0 {
		source = db[0]
	}
	return &TemporalWorkflowBackend{client: client, taskQueue: taskQueue, db: source}, nil
}

var _ port.Backend = (*TemporalWorkflowBackend)(nil)
var _ transactionalWorkflowBackend = (*TemporalWorkflowBackend)(nil)

func (b *TemporalWorkflowBackend) Start(ctx context.Context, req port.StartRequest) (port.RunID, error) {
	req, ec, err := validateTemporalStart(ctx, req)
	if err != nil {
		return "", err
	}
	if b.db != nil {
		if err := engine.EnsureRunBackend(ctx, b.db, string(req.RunID), string(port.ExecutionBackendTemporal)); err != nil {
			return "", err
		}
	}
	workflowID := temporalWorkflowID(ec.TenantID, req.RunID)
	_, err = b.client.ExecuteWorkflow(ctx, temporalclient.StartWorkflowOptions{
		ID: workflowID, TaskQueue: b.taskQueue,
		WorkflowIDReusePolicy:                    enums.WORKFLOW_ID_REUSE_POLICY_REJECT_DUPLICATE,
		WorkflowExecutionErrorWhenAlreadyStarted: true,
	}, lantaiRunWorkflowType, req)
	if temporal.IsWorkflowExecutionAlreadyStartedError(err) {
		return req.RunID, nil
	}
	if err != nil {
		return "", fmt.Errorf("platform: start Temporal Run %s: %w", req.RunID, err)
	}
	return req.RunID, nil
}

func (b *TemporalWorkflowBackend) startTx(ctx context.Context, tx pgx.Tx, req port.StartRequest) (port.RunID, error) {
	req, _, err := validateTemporalStart(ctx, req)
	if err != nil {
		return "", err
	}
	if tx == nil {
		return "", errors.New("platform: Temporal transactional start requires a database transaction")
	}
	if err := engine.EnsureRunBackendTx(ctx, tx, string(req.RunID), string(port.ExecutionBackendTemporal)); err != nil {
		return "", err
	}
	if err := enqueueTemporalStartTx(ctx, tx, req); err != nil {
		return "", err
	}
	return req.RunID, nil
}

func validateTemporalStart(ctx context.Context, req port.StartRequest) (port.StartRequest, execctx.ExecContext, error) {
	backend, err := port.ResolveExecutionBackend(req.ExecutionBackend, port.ExecutionBackendTemporal)
	if err != nil || backend != port.ExecutionBackendTemporal {
		return port.StartRequest{}, execctx.ExecContext{}, fmt.Errorf("platform: Temporal backend cannot own %q", req.ExecutionBackend)
	}
	req.ExecutionBackend = string(backend)
	ec, err := runScope(ctx, req.RunID)
	if err != nil {
		return port.StartRequest{}, execctx.ExecContext{}, err
	}
	if req.FlowID == "" || req.FlowName == "" || req.FlowVersion < 1 || req.TriggerID == "" ||
		!json.Valid(req.Definition) || !json.Valid(req.Inputs) || !json.Valid(req.ExecutionContext) || len(req.ExecutionContext) == 0 {
		return port.StartRequest{}, execctx.ExecContext{}, errors.New("platform: invalid Temporal workflow start request")
	}
	if req.OccurredAt.IsZero() {
		req.OccurredAt = time.Now().UTC()
	}
	if _, err := uuid.Parse(req.FlowID); err != nil {
		return port.StartRequest{}, execctx.ExecContext{}, fmt.Errorf("platform: invalid flow id: %w", err)
	}
	snapshotCtx, err := execctx.RestoreRunSnapshot(context.Background(), req.ExecutionContext)
	if err != nil {
		return port.StartRequest{}, execctx.ExecContext{}, fmt.Errorf("platform: restore Temporal Run context: %w", err)
	}
	snapshot, err := execctx.FromContext(snapshotCtx)
	if err != nil || snapshot.TenantID != ec.TenantID || snapshot.WorkspaceID != ec.WorkspaceID || snapshot.RunID != string(req.RunID) {
		return port.StartRequest{}, execctx.ExecContext{}, fmt.Errorf("platform: Temporal Run context does not match control request: %w", execctx.ErrIncompleteContext)
	}
	return req, ec, nil
}

func (b *TemporalWorkflowBackend) Signal(ctx context.Context, runID port.RunID, signal port.Signal) error {
	ec, err := runScope(ctx, runID)
	if err != nil {
		return err
	}
	if signal.Name == "" || signal.SignalID == "" || signal.DedupKey == "" || !json.Valid(signal.Payload) || signal.OccurredAt.IsZero() {
		return errors.New("platform: invalid Temporal Run signal")
	}
	if err := b.client.SignalWorkflow(ctx, temporalWorkflowID(ec.TenantID, runID), "", lantaiRunSignalName, signal); err != nil {
		return fmt.Errorf("platform: signal Temporal Run %s: %w", runID, err)
	}
	return nil
}

func (b *TemporalWorkflowBackend) Cancel(ctx context.Context, runID port.RunID, reason string) error {
	ec, err := runScope(ctx, runID)
	if err != nil {
		return err
	}
	if reason == "" {
		return errors.New("platform: Temporal Run cancellation reason is required")
	}
	// Cancellation is a workflow event so the interpreter and PostgreSQL
	// projection record the same terminal transition. A raw Temporal cancel
	// would stop execution without emitting run.cancelled or updating wf.runs.
	if err := b.client.SignalWorkflow(ctx, temporalWorkflowID(ec.TenantID, runID), "", lantaiRunCancelName, temporalCancelRequest{Reason: reason}); err != nil {
		return fmt.Errorf("platform: cancel Temporal Run %s: %w", runID, err)
	}
	return nil
}

func (b *TemporalWorkflowBackend) Query(ctx context.Context, runID port.RunID) (port.RunView, error) {
	ec, err := runScope(ctx, runID)
	if err != nil {
		return port.RunView{}, err
	}
	response, err := b.client.QueryWorkflow(ctx, temporalWorkflowID(ec.TenantID, runID), "", lantaiRunQueryName)
	if err != nil {
		return port.RunView{}, fmt.Errorf("platform: query Temporal Run %s: %w", runID, err)
	}
	var view port.RunView
	if err := response.Get(&view); err != nil {
		return port.RunView{}, fmt.Errorf("platform: decode Temporal Run %s query: %w", runID, err)
	}
	if view.RunID != runID {
		return port.RunView{}, fmt.Errorf("platform: Temporal Run query returned a different Run: %w", execctx.ErrIncompleteContext)
	}
	return view, nil
}

func runScope(ctx context.Context, runID port.RunID) (execctx.ExecContext, error) {
	ec, err := execctx.FromContext(ctx)
	if err != nil {
		return execctx.ExecContext{}, err
	}
	if runID == "" || ec.RunID != string(runID) || ec.NodeID != "" || ec.Attempt != 0 {
		return execctx.ExecContext{}, execctx.ErrIncompleteContext
	}
	if _, err := uuid.Parse(ec.TenantID); err != nil {
		return execctx.ExecContext{}, fmt.Errorf("platform: invalid Temporal tenant id: %w", err)
	}
	if _, err := uuid.Parse(ec.RunID); err != nil {
		return execctx.ExecContext{}, fmt.Errorf("platform: invalid Temporal Run id: %w", err)
	}
	return ec, nil
}

func temporalWorkflowID(tenantID string, runID port.RunID) string {
	return "lantai/" + tenantID + "/" + string(runID)
}
