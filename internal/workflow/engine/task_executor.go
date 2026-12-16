package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/kalandramo/lantai/internal/capability/broker"
	"github.com/kalandramo/lantai/internal/execctx"
	"github.com/kalandramo/lantai/internal/workflow/interpreter"
	store "github.com/kalandramo/lantai/internal/workflow/store/gen"
)

var (
	ErrNilCapabilityBroker     = errors.New("engine: nil capability broker")
	ErrMalformedCapabilityTask = errors.New("engine: malformed capability task")
	ErrTaskRunMismatch         = errors.New("engine: claimed task does not match Run snapshot")
)

type capabilityTaskPayload struct {
	NodeID         string          `json:"node_id"`
	Attempt        int             `json:"attempt"`
	Capability     string          `json:"capability"`
	Input          json.RawMessage `json:"input"`
	IdempotencyKey string          `json:"idempotency_key"`
	SideEffect     bool            `json:"side_effect"`
	Deadline       time.Time       `json:"deadline"`
}

// ExecuteCapabilityTask invokes the Broker under the originating Run identity,
// then commits the task lease consumption and interpreter transition together.
// The Broker must provide idempotency because a process can die after the remote
// effect succeeds but before this function commits the transition.
func ExecuteCapabilityTask(ctx context.Context, db TransactionSource, it *interpreter.Interpreter, resolve FlowResolver, capabilityBroker broker.Broker, task ClaimedTask, at time.Time) error {
	if it == nil {
		return ErrNilInterpreter
	}
	if resolve == nil {
		return ErrNilFlowResolver
	}
	if capabilityBroker == nil {
		return ErrNilCapabilityBroker
	}
	workerEC, err := execctx.FromContext(ctx)
	if err != nil {
		return err
	}
	if workerEC.TenantID != task.TenantID || task.Lease.TaskID == "" || task.Lease.Worker == "" || task.Lease.Until.IsZero() || task.RunID == "" || task.NodeID == "" || task.Attempt < 1 || task.IterationKey != "" {
		return ErrInvalidTaskLease
	}
	var payload capabilityTaskPayload
	if err := json.Unmarshal(task.Payload, &payload); err != nil {
		return fmt.Errorf("%w: decode payload: %v", ErrMalformedCapabilityTask, err)
	}
	if payload.NodeID != task.NodeID || payload.Attempt != int(task.Attempt) || !json.Valid(payload.Input) {
		return ErrMalformedCapabilityTask
	}
	capability, err := parseCapabilityRef(payload.Capability)
	if err != nil {
		return err
	}
	tenantID, err := parseUUID(task.TenantID)
	if err != nil {
		return err
	}
	runID, err := parseUUID(task.RunID)
	if err != nil {
		return err
	}
	var row store.LoadRunForTaskRow
	var state interpreter.State
	var runCtx context.Context
	var runEC execctx.ExecContext
	loadCtx, cancel := context.WithDeadline(ctx, workerEC.Deadline)
	defer cancel()
	leaseDuration := time.Until(workerEC.Deadline) + time.Second
	if leaseDuration <= time.Second {
		return context.DeadlineExceeded
	}
	err = pgx.BeginTxFunc(loadCtx, db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		q := store.New(tx)
		if err := q.SetLocalTenant(loadCtx, workerEC.TenantID); err != nil {
			return err
		}
		var err error
		row, err = q.LoadRunForTask(loadCtx, store.LoadRunForTaskParams{TenantID: tenantID, RunID: runID})
		if err != nil {
			return err
		}
		if err := json.Unmarshal(row.Context, &state); err != nil {
			return fmt.Errorf("decode Run snapshot: %w", err)
		}
		if state.RunID != task.RunID || state.TenantID != task.TenantID || state.FlowVersion != row.FlowVersion || state.WorkspaceID != uuidString(row.WorkspaceID) || state.Seq != row.LastEventSeq || dbRunState(state.Status) != row.State || state.Status != interpreter.StatusRunning || state.NodeID != task.NodeID || state.Attempt != int(task.Attempt) {
			return ErrTaskRunMismatch
		}
		if len(row.ExecutionContext) == 0 {
			return ErrRunSnapshot
		}
		runCtx, err = execctx.RestoreRunSnapshot(loadCtx, row.ExecutionContext)
		if err != nil {
			return fmt.Errorf("restore Run execution context: %w", err)
		}
		runEC, err = execctx.FromContext(runCtx)
		if err != nil {
			return err
		}
		var principal execctx.Principal
		if err := json.Unmarshal(row.Principal, &principal); err != nil {
			return fmt.Errorf("decode Run principal: %w", err)
		}
		if runEC.TenantID != task.TenantID || runEC.WorkspaceID != state.WorkspaceID || runEC.RunID != task.RunID || runEC.PolicyVer != row.PolicyVer || runEC.Principal != principal || row.PolicyVer == "" {
			return ErrRunSnapshot
		}
		runCtx, err = execctx.WithNode(runCtx, task.RunID, task.NodeID, int(task.Attempt))
		if err != nil {
			return err
		}
		runEC, err = execctx.FromContext(runCtx)
		if err != nil {
			return err
		}
		if !payload.Deadline.IsZero() && payload.Deadline.Before(runEC.Deadline) {
			runEC.Deadline = payload.Deadline
		}
		if !at.Before(workerEC.Deadline) {
			return context.DeadlineExceeded
		}
		runCtx, err = execctx.Inject(runCtx, runEC)
		if err != nil {
			return err
		}
		params, err := taskLeaseParams(runCtx, task.Lease)
		if err != nil {
			return err
		}
		until, err := renewTaskLeaseTx(loadCtx, tx, params, leaseDuration)
		if err != nil {
			return err
		}
		task.Lease.Until = until.Time
		return nil
	})
	if err != nil {
		return fmt.Errorf("load Run and renew capability task lease: %w", err)
	}
	flow, err := resolve(runCtx, state.FlowName, state.FlowVersion)
	if err != nil {
		return fmt.Errorf("resolve pinned FlowVersion: %w", err)
	}
	node, ok := flow.Node(task.NodeID)
	if !ok || node.Type != interpreter.NodeCapability || node.Capability != payload.Capability || node.SideEffect != payload.SideEffect {
		return ErrTaskRunMismatch
	}
	var result broker.Result
	var invokeErr error
	if !time.Now().Before(runEC.Deadline) {
		invokeErr = &broker.InvocationError{Class: broker.ErrorRetryable, Code: "task_deadline_elapsed", Message: "capability deadline elapsed before invocation"}
	} else {
		invokeCtx, cancelInvoke := context.WithDeadline(runCtx, runEC.Deadline)
		result, invokeErr = capabilityBroker.Invoke(invokeCtx, capability, payload.Input, payload.IdempotencyKey)
		cancelInvoke()
	}
	completedAt := time.Now().UTC()
	if invokeErr == nil && !json.Valid(result.Output) {
		invokeErr = &broker.InvocationError{Class: broker.ErrorFatal, Code: "invalid_broker_output", Message: "capability returned invalid JSON output"}
	}
	event := interpreter.Event{Seq: state.Seq + 1, OccurredAt: completedAt, NodeID: task.NodeID, Attempt: int(task.Attempt)}
	if invokeErr == nil {
		event.Kind, event.Output = interpreter.EvNodeSucceeded, result.Output
	} else {
		event.Kind = interpreter.EvNodeFailed
		event.Error = brokerFailure(invokeErr, payload.SideEffect, task.NodeID)
	}
	transition, err := it.Next(state, event, flow)
	if err != nil {
		return fmt.Errorf("interpret capability result: %w", err)
	}
	return ApplyTaskTransition(runCtx, db, task.Lease, transition, row.Version, completedAt)
}

func parseCapabilityRef(value string) (broker.CapabilityRef, error) {
	name, versionText, ok := strings.Cut(value, "@")
	if !ok || name == "" || versionText == "" || strings.Contains(versionText, "@") {
		return broker.CapabilityRef{}, fmt.Errorf("%w: invalid capability reference %q", ErrMalformedCapabilityTask, value)
	}
	version, err := strconv.Atoi(versionText)
	if err != nil || version < 1 {
		return broker.CapabilityRef{}, fmt.Errorf("%w: invalid capability version", ErrMalformedCapabilityTask)
	}
	return broker.CapabilityRef{Name: name, Version: version}, nil
}

func brokerFailure(err error, sideEffect bool, nodeID string) *interpreter.NodeError {
	var invocationErr *broker.InvocationError
	if errors.As(err, &invocationErr) && invocationErr.Validate() == nil {
		return &interpreter.NodeError{Class: interpreter.ErrorClass(invocationErr.Class), Code: invocationErr.Code, Message: invocationErr.Message, NodeID: nodeID}
	}
	class := interpreter.ClassRetryable
	if sideEffect {
		class = interpreter.ClassOutcomeUnknown
	}
	return &interpreter.NodeError{Class: class, Code: "broker_unclassified", Message: "capability invocation failed", NodeID: nodeID}
}
