package engine

import (
	"bytes"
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
	return StartRunWithBackend(ctx, db, it, flowID, triggerID, flow, inputs, at, "postgres")
}

// StartRunWithBackend creates a Run and records the selected execution backend
// in the same transaction as the initial state transition.
func StartRunWithBackend(ctx context.Context, db TransactionSource, it *interpreter.Interpreter, flowID, triggerID string, flow *interpreter.Flow, inputs json.RawMessage, at time.Time, executionBackend string) error {
	if db == nil {
		return ErrInvalidRunStart
	}
	return pgx.BeginTxFunc(ctx, db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		return StartRunTxWithBackend(ctx, tx, it, flowID, triggerID, flow, inputs, at, executionBackend)
	})
}

// StartRunTx starts a Run inside a caller-owned transaction. It lets platform
// ingress atomically commit a durable event receipt with all matching Runs.
func StartRunTx(ctx context.Context, tx pgx.Tx, it *interpreter.Interpreter, flowID, triggerID string, flow *interpreter.Flow, inputs json.RawMessage, at time.Time) error {
	return StartRunTxWithBackend(ctx, tx, it, flowID, triggerID, flow, inputs, at, "postgres")
}

func StartRunTxWithBackend(ctx context.Context, tx pgx.Tx, it *interpreter.Interpreter, flowID, triggerID string, flow *interpreter.Flow, inputs json.RawMessage, at time.Time, executionBackend string) error {
	return startRunTx(ctx, tx, it, flowID, triggerID, flow, inputs, at, false, executionBackend)
}

// StartRunProjection creates a Run for a durable backend and is safe to retry
// after an Activity committed but its completion was not recorded.
func StartRunProjection(ctx context.Context, db TransactionSource, it *interpreter.Interpreter, flowID, triggerID string, flow *interpreter.Flow, inputs json.RawMessage, at time.Time) (interpreter.State, error) {
	return StartRunProjectionWithBackend(ctx, db, it, flowID, triggerID, flow, inputs, at, "postgres")
}

func StartRunProjectionWithBackend(ctx context.Context, db TransactionSource, it *interpreter.Interpreter, flowID, triggerID string, flow *interpreter.Flow, inputs json.RawMessage, at time.Time, executionBackend string) (interpreter.State, error) {
	if db == nil || it == nil || flow == nil || !json.Valid(inputs) || at.IsZero() {
		return interpreter.State{}, ErrInvalidRunStart
	}
	ec, err := execctx.FromContext(ctx)
	if err != nil {
		return interpreter.State{}, err
	}
	initial := interpreter.State{
		RunID: ec.RunID, TenantID: ec.TenantID, WorkspaceID: ec.WorkspaceID,
		FlowName: flow.Name, FlowVersion: flow.Version, Status: interpreter.StatusPending,
	}
	transition, err := it.Next(initial, interpreter.Event{Seq: 1, Kind: interpreter.EvRunStarted, OccurredAt: at, Inputs: inputs}, flow)
	if err != nil {
		return interpreter.State{}, fmt.Errorf("interpret run.started: %w", err)
	}
	var result interpreter.State
	err = pgx.BeginTxFunc(ctx, db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if err := store.New(tx).SetLocalTenant(ctx, ec.TenantID); err != nil {
			return err
		}
		persisted, _, err := lockRunState(ctx, tx, ec.TenantID, ec.RunID)
		if err == nil {
			if err := ensureRunBackendTx(ctx, tx, ec.RunID, executionBackend); err != nil {
				return err
			}
			if !sameRunState(persisted, transition.State) {
				return fmt.Errorf("%w: Run ID already belongs to a different start", ErrInvalidRunStart)
			}
			var storedFlowID, storedTriggerID string
			var storedExecutionContext []byte
			err := tx.QueryRow(ctx, `SELECT flow_id::text, trigger_id, execution_context FROM wf.runs WHERE tenant_id = $1::uuid AND run_id = $2::uuid`, ec.TenantID, ec.RunID).
				Scan(&storedFlowID, &storedTriggerID, &storedExecutionContext)
			if err != nil {
				return err
			}
			parsedFlowID, err := parseUUID(flowID)
			if err != nil {
				return err
			}
			expectedExecutionContext, err := execctx.MarshalRunSnapshot(ctx)
			if err != nil {
				return err
			}
			if storedFlowID != uuidString(parsedFlowID) || storedTriggerID != triggerID || !sameJSON(storedExecutionContext, expectedExecutionContext) {
				return fmt.Errorf("%w: existing Run start metadata differs", ErrInvalidRunStart)
			}
			// Return the deterministic interpreter result so callers see the same
			// representation on the initial call and on an Activity retry. The
			// persisted snapshot has already passed the semantic equality check;
			// JSONB may only have normalized embedded RawMessage formatting.
			result = transition.State
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err := startRunTx(ctx, tx, it, flowID, triggerID, flow, inputs, at, true, executionBackend); err != nil {
			return err
		}
		result = transition.State
		return nil
	})
	if err != nil {
		return interpreter.State{}, err
	}
	return result, nil
}

// sameRunState compares the persisted snapshot by its JSON contract. The
// database round trip can normalize nil and empty omitempty maps differently
// from the in-memory interpreter state; those representations are equivalent
// for a Run snapshot and must not make a retried durable start fail.
func sameRunState(left, right interpreter.State) bool {
	leftJSON, leftErr := json.Marshal(left)
	rightJSON, rightErr := json.Marshal(right)
	return leftErr == nil && rightErr == nil && sameJSON(leftJSON, rightJSON)
}

func sameJSON(left, right []byte) bool {
	var leftValue, rightValue any
	if json.Unmarshal(left, &leftValue) != nil || json.Unmarshal(right, &rightValue) != nil {
		return false
	}
	leftJSON, leftErr := json.Marshal(leftValue)
	rightJSON, rightErr := json.Marshal(rightValue)
	return leftErr == nil && rightErr == nil && bytes.Equal(leftJSON, rightJSON)
}

// BuildStartTransition computes the deterministic run.started transition used
// by a durable backend before it commits the PostgreSQL projection. Keeping
// this helper next to StartRunProjection makes the Temporal activity return the
// exact command envelope that the workflow must orchestrate, without moving IO
// into the interpreter or workflow code.
func BuildStartTransition(ctx context.Context, it *interpreter.Interpreter, flow *interpreter.Flow, inputs json.RawMessage, at time.Time) (interpreter.Transition, error) {
	if it == nil || flow == nil || !json.Valid(inputs) || at.IsZero() {
		return interpreter.Transition{}, ErrInvalidRunStart
	}
	ec, err := execctx.FromContext(ctx)
	if err != nil {
		return interpreter.Transition{}, err
	}
	if ec.NodeID != "" || ec.Attempt != 0 || ec.RunID == "" || !at.Before(ec.Deadline) {
		return interpreter.Transition{}, ErrInvalidRunStart
	}
	initial := interpreter.State{
		RunID: ec.RunID, TenantID: ec.TenantID, WorkspaceID: ec.WorkspaceID,
		FlowName: flow.Name, FlowVersion: flow.Version, Status: interpreter.StatusPending,
	}
	transition, err := it.Next(initial, interpreter.Event{Seq: 1, Kind: interpreter.EvRunStarted, OccurredAt: at, Inputs: inputs}, flow)
	if err != nil {
		return interpreter.Transition{}, fmt.Errorf("interpret run.started: %w", err)
	}
	return transition, nil
}

func startRunTx(ctx context.Context, tx pgx.Tx, it *interpreter.Interpreter, flowID, triggerID string, flow *interpreter.Flow, inputs json.RawMessage, at time.Time, projection bool, executionBackend string) error {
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
	if executionBackend != "postgres" && executionBackend != "temporal" {
		return fmt.Errorf("%w: unsupported execution backend %q", ErrInvalidRunStart, executionBackend)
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
	agentVersions, err := pinnedAgentVersions(flow)
	if err != nil {
		return fmt.Errorf("encode Run Agent version snapshot: %w", err)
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
	if err := ensureRunBackendTx(ctx, tx, ec.RunID, executionBackend); err != nil {
		return err
	}
	if err := q.InsertRun(ctx, store.InsertRunParams{
		TenantID: tenantID, RunID: runID, WorkspaceID: workspaceID, FlowID: flowUUID,
		FlowVersion: flow.Version, AgentVersions: agentVersions, PolicyVer: ec.PolicyVer, ExecutionContext: executionContext,
		Context: initialSnapshot, TriggerID: triggerID, Principal: principal, CreatedAt: ts(at),
	}); err != nil {
		return fmt.Errorf("insert Run: %w", err)
	}
	applier := NewApplier(tx)
	if projection {
		applier = NewProjectionApplier(tx)
	}
	if err := applier.Apply(ctx, transition, 0, at); err != nil {
		return fmt.Errorf("apply run.started: %w", err)
	}
	return nil
}

func pinnedAgentVersions(flow *interpreter.Flow) ([]byte, error) {
	versions := make(map[string]int64)
	for _, nodeID := range flow.NodeIDs() {
		node, ok := flow.Node(nodeID)
		if !ok || node.Type != interpreter.NodeAgent {
			continue
		}
		name, version, err := parseAgentReference(node.Agent)
		if err != nil {
			return nil, fmt.Errorf("node %s: %w", nodeID, err)
		}
		if previous, exists := versions[name]; exists && previous != version {
			return nil, fmt.Errorf("agent %s has conflicting pinned versions %d and %d", name, previous, version)
		}
		versions[name] = version
	}
	return json.Marshal(versions)
}

func ensureRunBackendTx(ctx context.Context, tx pgx.Tx, runID, executionBackend string) error {
	ec, err := execctx.FromContext(ctx)
	if tx == nil || err != nil || ec.TenantID == "" || runID == "" || (executionBackend != "postgres" && executionBackend != "temporal") {
		return ErrInvalidRunStart
	}
	if _, err := tx.Exec(ctx, `
INSERT INTO wf.run_backends (tenant_id, run_id, execution_backend, created_at)
	VALUES ($1::uuid, $2::uuid, $3, clock_timestamp())
	ON CONFLICT (tenant_id, run_id) DO NOTHING`, ec.TenantID, runID, executionBackend); err != nil {
		return fmt.Errorf("persist Run execution backend: %w", err)
	}
	var stored string
	if err := tx.QueryRow(ctx, `SELECT execution_backend FROM wf.run_backends WHERE tenant_id = $1::uuid AND run_id = $2::uuid`, ec.TenantID, runID).Scan(&stored); err != nil {
		return fmt.Errorf("load Run execution backend: %w", err)
	}
	if stored != executionBackend {
		return fmt.Errorf("%w: Run execution backend is %q, request selected %q", ErrInvalidRunStart, stored, executionBackend)
	}
	return nil
}
