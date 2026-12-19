package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/kalandramo/lantai/internal/execctx"
	store "github.com/kalandramo/lantai/internal/workflow/store/gen"
)

var (
	ErrInvalidTimerBatch = errors.New("engine: invalid timer batch size")
	ErrNilTimerFirer     = errors.New("engine: nil timer firer")
	ErrTimerNotPending   = errors.New("engine: timer is no longer pending")
	ErrTimerDeferred     = errors.New("engine: timer deferred for an earlier human task action")
)

const maxDueTimerBatch = 100

// DueTimer is one tenant-scoped timer locked for firing. FireAt is its
// persisted logical deadline; ProcessDueTimers records completion and runs the
// callback in the same transaction.
type DueTimer struct {
	TimerID      string
	RunID        string
	NodeID       string
	IterationKey string
	Kind         string
	FireAt       time.Time
}

// TimerFirer applies a timer transition using tx. Its writes and the fired_at
// update commit together; an error or process crash leaves the timer pending.
// Implementations must not perform external side effects in this callback.
type TimerFirer func(context.Context, pgx.Tx, DueTimer) error

// ProcessDueTimers fires due timers for the tenant in ExecContext. Row locks
// divide work among workers. Each timer is marked fired before its callback so
// an interpreter transition may cancel/delete that same timer; the marker and
// callback writes commit or roll back together. Timer batches are bounded to
// limit lock duration.
func ProcessDueTimers(ctx context.Context, db TransactionSource, fire TimerFirer, batch int32) (int, error) {
	if batch < 1 || batch > maxDueTimerBatch {
		return 0, ErrInvalidTimerBatch
	}
	if fire == nil {
		return 0, ErrNilTimerFirer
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
		timers, err := q.LockDueTimers(opCtx, store.LockDueTimersParams{TenantID: tenantID, Batch: batch})
		if err != nil {
			return err
		}
		for _, row := range timers {
			timer := DueTimer{
				TimerID: uuidString(row.TimerID), RunID: uuidString(row.RunID),
				NodeID: row.NodeID, IterationKey: row.IterationKey, Kind: row.Kind,
				FireAt: row.FireAt.Time,
			}
			rows, err := q.MarkTimerFired(opCtx, store.MarkTimerFiredParams{
				TenantID: tenantID, TimerID: row.TimerID,
			})
			if err != nil {
				return err
			}
			if rows != 1 {
				return ErrTimerNotPending
			}
			if err := fire(opCtx, tx, timer); errors.Is(err, ErrTimerDeferred) {
				rows, resetErr := q.UnmarkTimerFired(opCtx, store.UnmarkTimerFiredParams{
					TenantID: tenantID, TimerID: row.TimerID,
				})
				if resetErr != nil {
					return resetErr
				}
				if rows != 1 {
					return ErrTimerNotPending
				}
				continue
			} else if err != nil {
				return fmt.Errorf("fire timer %s: %w", timer.TimerID, err)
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
