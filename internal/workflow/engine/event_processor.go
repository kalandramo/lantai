package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/kalandramo/lantai/internal/execctx"
	"github.com/kalandramo/lantai/internal/workflow/interpreter"
	store "github.com/kalandramo/lantai/internal/workflow/store/gen"
)

var (
	ErrNilInterpreter  = errors.New("engine: nil interpreter")
	ErrNilFlowResolver = errors.New("engine: nil flow resolver")
	ErrRunSnapshot     = errors.New("engine: run snapshot does not match persisted sequence or identity")
)

const maxPendingSignalBatch = 100

// FlowResolver loads the immutable flow version pinned by the run. The callback
// receives a run-scoped ExecContext and must not change the selected version.
type FlowResolver func(context.Context, string, int64) (*interpreter.Flow, error)

// ProcessDueTimerTransitions turns due timers into interpreter events. Timer
// completion, event append, commands, outbox rows, and the Run snapshot commit
// in the same transaction. Flow definitions are resolved by the caller so the
// engine package does not depend on the control-plane domain.
func ProcessDueTimerTransitions(
	ctx context.Context,
	db TransactionSource,
	it *interpreter.Interpreter,
	resolve FlowResolver,
	batch int32,
) (int, error) {
	if it == nil {
		return 0, ErrNilInterpreter
	}
	if resolve == nil {
		return 0, ErrNilFlowResolver
	}
	return ProcessDueTimers(ctx, db, func(fireCtx context.Context, tx pgx.Tx, timer DueTimer) error {
		runCtx, ec, err := withRunIdentity(fireCtx, timer.RunID)
		if err != nil {
			return err
		}
		state, version, err := lockRunState(runCtx, tx, ec.TenantID, timer.RunID)
		if err != nil {
			return err
		}
		runCtx, err = withRunWorkspace(runCtx, state.WorkspaceID)
		if err != nil {
			return err
		}
		dbTimerID := uuidString(uuidOf(timerUUID(state.PendingTimer)))
		if state.Status != interpreter.StatusWaiting && state.Status != interpreter.StatusRunning ||
			state.PendingTimer == "" || dbTimerID != timer.TimerID ||
			state.NodeID != timer.NodeID || state.PendingTimerKind != timer.Kind {
			return fmt.Errorf("engine: due timer %s does not match Run state", timer.TimerID)
		}
		if state.PendingHumanTaskID != "" && (timer.Kind == "sla_due" || timer.Kind == "sla_escalate") {
			tenantUUID, err := parseUUID(ec.TenantID)
			if err != nil {
				return err
			}
			runUUID, err := parseUUID(timer.RunID)
			if err != nil {
				return err
			}
			hasEarlierAction, err := store.New(tx).HasTimelyHumanTaskAction(runCtx, store.HasTimelyHumanTaskActionParams{
				TenantID: tenantUUID, RunID: runUUID, HumanTaskID: HumanTaskDBID(state.PendingHumanTaskID), FireAt: ts(timer.FireAt),
			})
			if err != nil {
				return err
			}
			if hasEarlierAction {
				return ErrTimerDeferred
			}
		}
		flow, err := resolve(runCtx, state.FlowName, state.FlowVersion)
		if err != nil {
			return err
		}
		attempt := state.Attempt
		if state.PendingTimerKind == "retry" {
			attempt = state.PendingAttempt
		}
		tr, err := it.Next(state, interpreter.Event{
			Seq: state.Seq + 1, Kind: interpreter.EvTimerFired, OccurredAt: timer.FireAt,
			NodeID: state.NodeID, Attempt: attempt, TimerID: state.PendingTimer, TimerKind: timer.Kind,
		}, flow)
		if err != nil {
			return err
		}
		return NewApplier(tx).Apply(runCtx, tr, version, timer.FireAt)
	}, batch)
}

// ProcessPendingSignals matches durable signals to the Run's current wait. The
// signal row, interpreter transition, and snapshot update share one transaction;
// unmatched rows remain pending for a later wait or operator action.
func ProcessPendingSignals(
	ctx context.Context,
	db TransactionSource,
	it *interpreter.Interpreter,
	resolve FlowResolver,
	batch int32,
) (int, error) {
	if batch < 1 || batch > maxPendingSignalBatch {
		return 0, fmt.Errorf("engine: invalid signal batch size %d", batch)
	}
	if it == nil {
		return 0, ErrNilInterpreter
	}
	if resolve == nil {
		return 0, ErrNilFlowResolver
	}
	ec, err := execctx.FromContext(ctx)
	if err != nil {
		return 0, err
	}
	tenantID, err := parseUUID(ec.TenantID)
	if err != nil {
		return 0, err
	}
	opCtx, cancel := context.WithDeadline(ctx, ec.Deadline)
	defer cancel()
	count := 0
	err = pgx.BeginTxFunc(opCtx, db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		q := store.New(tx)
		if err := q.SetLocalTenant(opCtx, ec.TenantID); err != nil {
			return err
		}
		signals, err := q.LockPendingSignals(opCtx, store.LockPendingSignalsParams{TenantID: tenantID, Batch: batch})
		if err != nil {
			return err
		}
		for _, signal := range signals {
			runID := uuidString(signal.RunID)
			runCtx, runEC, err := withRunIdentity(opCtx, runID)
			if err != nil {
				return err
			}
			state, version, err := lockRunState(runCtx, tx, runEC.TenantID, runID)
			if err != nil {
				return err
			}
			runCtx, err = withRunWorkspace(runCtx, state.WorkspaceID)
			if err != nil {
				return err
			}
			var envelope struct {
				Kind string `json:"kind"`
			}
			if err := json.Unmarshal(signal.Payload, &envelope); err != nil {
				return err
			}
			isCardAction := signal.Name == humanTaskActionSignalName && envelope.Kind == "human_task_action"
			var action humanTaskActionSignal
			if isCardAction {
				if err := decodeHumanTaskActionSignal(signal.Payload, &action); err != nil {
					return err
				}
			}
			if isCardAction {
				if state.Status != interpreter.StatusWaiting || state.PendingHumanTaskID == "" ||
					state.PendingHumanTaskID != action.HumanTaskKey ||
					HumanTaskDBID(state.PendingHumanTaskID) != action.HumanTaskID {
					continue
				}
			} else if state.Status != interpreter.StatusWaiting || state.PendingSignal != signal.Name {
				continue
			}
			flow, err := resolve(runCtx, state.FlowName, state.FlowVersion)
			if err != nil {
				return err
			}
			event := interpreter.Event{
				Seq: state.Seq + 1, Kind: interpreter.EvSignalReceived, OccurredAt: signal.ReceivedAt.Time,
				NodeID: state.NodeID, Attempt: state.Attempt, SignalName: signal.Name,
				SignalID: uuidString(signal.SignalID), DedupKey: signal.DedupKey, SignalPayload: json.RawMessage(signal.Payload),
			}
			if isCardAction {
				result, err := json.Marshal(map[string]string{"action_key": action.ActionKey})
				if err != nil {
					return err
				}
				event = interpreter.Event{
					Seq: state.Seq + 1, Kind: interpreter.EvTaskCompleted, OccurredAt: signal.ReceivedAt.Time,
					NodeID: state.NodeID, Attempt: state.Attempt, HumanTaskID: state.PendingHumanTaskID,
					TaskStatus: action.TaskStatus, TaskResult: result, DecidedBy: action.DecidedBy,
				}
			}
			tr, err := it.Next(state, event, flow)
			if err != nil {
				return err
			}
			if isCardAction {
				tr.Commands = append(tr.Commands, &interpreter.ConsumeSignal{SignalID: uuidString(signal.SignalID), At: signal.ReceivedAt.Time})
			}
			if err := NewApplier(tx).Apply(runCtx, tr, version, signal.ReceivedAt.Time); err != nil {
				return err
			}
			if isCardAction {
				taskID, err := parseUUID(action.HumanTaskID)
				if err != nil {
					return err
				}
				rows, err := q.MarkCardActionApplied(opCtx, store.MarkCardActionAppliedParams{TenantID: tenantID, HumanTaskID: taskID, AppliedAt: ts(signal.ReceivedAt.Time)})
				if err != nil {
					return err
				}
				if rows != 1 {
					return fmt.Errorf("engine: card action use for human task %s was not pending", action.HumanTaskID)
				}
			}
			count++
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return count, nil
}

func withRunIdentity(ctx context.Context, runID string) (context.Context, execctx.ExecContext, error) {
	ec, err := execctx.FromContext(ctx)
	if err != nil {
		return nil, execctx.ExecContext{}, err
	}
	ec.RunID, ec.NodeID, ec.Attempt = runID, "", 0
	runCtx, err := execctx.Inject(ctx, ec)
	return runCtx, ec, err
}

func withRunWorkspace(ctx context.Context, workspaceID string) (context.Context, error) {
	ec, err := execctx.FromContext(ctx)
	if err != nil {
		return nil, err
	}
	ec.WorkspaceID = workspaceID
	return execctx.Inject(ctx, ec)
}

func lockRunState(ctx context.Context, tx pgx.Tx, tenantID, runID string) (interpreter.State, int64, error) {
	tenantUUID, err := parseUUID(tenantID)
	if err != nil {
		return interpreter.State{}, 0, err
	}
	runUUID, err := parseUUID(runID)
	if err != nil {
		return interpreter.State{}, 0, err
	}
	row, err := store.New(tx).LockRunForTransition(ctx, store.LockRunForTransitionParams{TenantID: tenantUUID, RunID: runUUID})
	if err != nil {
		return interpreter.State{}, 0, err
	}
	var state interpreter.State
	if err := json.Unmarshal(row.Context, &state); err != nil {
		return interpreter.State{}, 0, fmt.Errorf("decode Run snapshot: %w", err)
	}
	if state.RunID != runID || state.TenantID != tenantID || state.Seq != row.LastEventSeq ||
		state.FlowVersion != row.FlowVersion || state.WorkspaceID != uuidString(row.WorkspaceID) ||
		dbRunState(state.Status) != row.State {
		return interpreter.State{}, 0, ErrRunSnapshot
	}
	return state, row.Version, nil
}
