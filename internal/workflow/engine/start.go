package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/kalandramo/lantai/internal/execctx"
	"github.com/kalandramo/lantai/internal/workflow/interpreter"
	store "github.com/kalandramo/lantai/internal/workflow/store/gen"
)

var ErrInvalidRunStart = errors.New("engine: invalid Run start request")

// StartRun creates a Run and applies its run.started transition atomically.
// The caller supplies a Run-scoped ExecContext with RunID already bound; node
// identity is introduced only when a task is claimed for execution.
func StartRun(ctx context.Context, db TransactionSource, it *interpreter.Interpreter, flowID, triggerID string, flow *interpreter.Flow, inputs json.RawMessage, at time.Time) error {
	if db == nil {
		return ErrInvalidRunStart
	}
	return pgx.BeginTxFunc(ctx, db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		return StartRunTx(ctx, tx, it, flowID, triggerID, flow, inputs, at)
	})
}

// StartRunTx starts a Run inside a caller-owned transaction. It lets platform
// ingress atomically commit a durable event receipt with all matching Runs.
func StartRunTx(ctx context.Context, tx pgx.Tx, it *interpreter.Interpreter, flowID, triggerID string, flow *interpreter.Flow, inputs json.RawMessage, at time.Time) error {
	if tx == nil || it == nil || flow == nil || flow.Name == "" || flow.Version < 1 || triggerID == "" || !json.Valid(inputs) || at.IsZero() {
		return ErrInvalidRunStart
	}
	ec, err := execctx.FromContext(ctx)
	if err != nil {
		return err
	}
	if ec.NodeID != "" || ec.Attempt != 0 || !at.Before(ec.Deadline) {
		return ErrInvalidRunStart
	}
	tenantID, err := parseUUID(ec.TenantID)
	if err != nil {
		return fmt.Errorf("tenant_id: %w", err)
	}
	workspaceID, err := parseUUID(ec.WorkspaceID)
	if err != nil {
		return fmt.Errorf("workspace_id: %w", err)
	}
	runID, err := parseUUID(ec.RunID)
	if err != nil {
		return fmt.Errorf("run_id: %w", err)
	}
	flowUUID, err := parseUUID(flowID)
	if err != nil {
		return fmt.Errorf("flow_id: %w", err)
	}
	executionContext, err := execctx.MarshalRunSnapshot(ctx)
	if err != nil {
		return err
	}
	principal, err := json.Marshal(ec.Principal)
	if err != nil {
		return fmt.Errorf("encode Run principal: %w", err)
	}
	initial := interpreter.State{
		RunID: ec.RunID, TenantID: ec.TenantID, WorkspaceID: ec.WorkspaceID,
		FlowName: flow.Name, FlowVersion: flow.Version, Status: interpreter.StatusPending,
	}
	initialSnapshot, err := json.Marshal(initial)
	if err != nil {
		return fmt.Errorf("encode initial Run snapshot: %w", err)
	}
	event := interpreter.Event{Seq: 1, Kind: interpreter.EvRunStarted, OccurredAt: at, Inputs: inputs}
	transition, err := it.Next(initial, event, flow)
	if err != nil {
		return fmt.Errorf("interpret run.started: %w", err)
	}
	ctx, cancel := context.WithDeadline(ctx, ec.Deadline)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	q := store.New(tx)
	if err := q.SetLocalTenant(ctx, ec.TenantID); err != nil {
		return fmt.Errorf("set Run tenant: %w", err)
	}
	if err := q.InsertRun(ctx, store.InsertRunParams{
		TenantID: tenantID, RunID: runID, WorkspaceID: workspaceID, FlowID: flowUUID,
		FlowVersion: flow.Version, PolicyVer: ec.PolicyVer, ExecutionContext: executionContext,
		Context: initialSnapshot, TriggerID: triggerID, Principal: principal, CreatedAt: ts(at),
	}); err != nil {
		return fmt.Errorf("insert Run: %w", err)
	}
	if err := NewApplier(tx).Apply(ctx, transition, 0, at); err != nil {
		return fmt.Errorf("apply run.started: %w", err)
	}
	return nil
}
