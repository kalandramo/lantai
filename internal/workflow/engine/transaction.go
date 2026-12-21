package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/kalandramo/lantai/internal/execctx"
	"github.com/kalandramo/lantai/internal/workflow/interpreter"
	store "github.com/kalandramo/lantai/internal/workflow/store/gen"
)

var ErrTaskTransitionMismatch = errors.New("engine: transition event does not match claimed work item")

// TransactionSource is implemented by pgx.Conn and pgxpool.Pool.
type TransactionSource interface {
	BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
}

// ApplyTransition owns the transaction for a precomputed interpreter transition.
// A conflict rolls back every command before being returned to the caller. The
// caller must reload the snapshot and recompute the transition before retrying.
// It must not retry this function with a previously computed transition.
func ApplyTransition(ctx context.Context, db TransactionSource, tr interpreter.Transition, expectedVersion int64, at time.Time) error {
	if _, err := transitionContext(ctx, tr); err != nil {
		return err
	}
	return pgx.BeginTxFunc(ctx, db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		return NewApplier(tx).Apply(ctx, tr, expectedVersion, at)
	})
}

// ApplyProjectionTransition applies a transition produced by the durable
// workflow backend and treats an identical already-committed event as success.
// That makes activity retries safe while preserving one transaction per event.
func ApplyProjectionTransition(ctx context.Context, db TransactionSource, tr interpreter.Transition, expectedVersion int64, at time.Time) error {
	ec, err := transitionContext(ctx, tr)
	if err != nil {
		return err
	}
	if db == nil {
		return errors.New("engine: nil transition database")
	}
	return pgx.BeginTxFunc(ctx, db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if err := store.New(tx).SetLocalTenant(ctx, ec.TenantID); err != nil {
			return err
		}
		persisted, version, err := lockRunState(ctx, tx, ec.TenantID, tr.State.RunID)
		if err != nil {
			return err
		}
		if persisted.Seq == tr.State.Seq {
			if sameRunState(persisted, tr.State) {
				return nil
			}
			return fmt.Errorf("%w: persisted event sequence %d has a different state", ErrConcurrentUpdate, persisted.Seq)
		}
		if version != expectedVersion {
			return fmt.Errorf("%w: run=%s expected_version=%d actual_version=%d", ErrConcurrentUpdate, tr.State.RunID, expectedVersion, version)
		}
		return NewProjectionApplier(tx).Apply(ctx, tr, expectedVersion, at)
	})
}

// Both transaction entry points enforce the same identity boundary. An Applier
// may also be used inside a caller-owned transaction.
func transitionContext(ctx context.Context, tr interpreter.Transition) (execctx.ExecContext, error) {
	ec, err := execctx.FromContext(ctx)
	if err != nil {
		return execctx.ExecContext{}, err
	}
	if tr.State.TenantID != ec.TenantID || tr.State.WorkspaceID != ec.WorkspaceID ||
		(ec.RunID != "" && tr.State.RunID != ec.RunID) {
		return execctx.ExecContext{}, fmt.Errorf("%w: transition identity differs from execution context", execctx.ErrIncompleteContext)
	}
	return ec, nil
}

func firstTransitionEvent(tr interpreter.Transition) (*interpreter.AppendRunEvent, error) {
	if len(tr.Commands) == 0 {
		return nil, ErrTaskTransitionMismatch
	}
	var terminal *interpreter.AppendRunEvent
	for _, command := range tr.Commands {
		event, ok := command.(*interpreter.AppendRunEvent)
		if !ok {
			continue
		}
		if event.EventKind == interpreter.EvAgentStep && terminal == nil {
			continue
		}
		if terminal != nil {
			return nil, ErrTaskTransitionMismatch
		}
		terminal = event
	}
	if terminal == nil {
		return nil, ErrTaskTransitionMismatch
	}
	return terminal, nil
}
