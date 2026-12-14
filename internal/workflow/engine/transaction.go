package engine

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/kalandramo/lantai/internal/execctx"
	"github.com/kalandramo/lantai/internal/workflow/interpreter"
)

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
