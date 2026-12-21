package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/kalandramo/lantai/internal/execctx"
	"github.com/kalandramo/lantai/internal/workflow/interpreter"
	store "github.com/kalandramo/lantai/internal/workflow/store/gen"
)

var (
	ErrTaskLeaseLost    = errors.New("engine: task lease lost")
	ErrInvalidTaskLease = errors.New("engine: invalid task lease")
)

// TaskLease identifies one acquisition of a task. Until is a fencing value:
// after renewal or reacquisition, earlier handles cannot mutate the task.
// Run/node/attempt and tenant identity always come from ExecContext.
type TaskLease struct {
	TaskID string
	Worker string
	Until  time.Time
}

// ClaimedTask is the tenant-tagged task returned by the cross-tenant scheduler
// claim query. The caller must inject its identity into ExecContext before using
// the lease for any tenant data access.
type ClaimedTask struct {
	Lease        TaskLease
	TenantID     string
	RunID        string
	NodeID       string
	IterationKey string
	Attempt      int32
	Payload      []byte
	ReadyAt      time.Time
}

// ClaimTasks claims due tasks across tenants. The database connection must use
// the dedicated claimer role described by C4; all later operations use the
// returned tenant identity through ExecContext and RLS.
func ClaimTasks(ctx context.Context, db TransactionSource, queue, worker string, batch int32, duration time.Duration) ([]ClaimedTask, error) {
	if queue == "" || worker == "" || batch < 1 || duration < time.Microsecond {
		return nil, ErrInvalidTaskLease
	}
	var claimed []ClaimedTask
	err := pgx.BeginTxFunc(ctx, db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		rows, err := store.New(tx).ClaimTasks(ctx, store.ClaimTasksParams{
			Queue: queue, Worker: text(worker), Batch: batch,
			Lease: pgtype.Interval{Microseconds: duration.Microseconds(), Valid: true},
		})
		if err != nil {
			return err
		}
		claimed = make([]ClaimedTask, 0, len(rows))
		for _, row := range rows {
			claimed = append(claimed, ClaimedTask{
				Lease:    TaskLease{TaskID: uuidString(row.TaskID), Worker: worker, Until: row.LeaseUntil.Time},
				TenantID: uuidString(row.TenantID), RunID: uuidString(row.RunID), NodeID: row.NodeID,
				IterationKey: row.IterationKey, Attempt: row.Attempt, Payload: append([]byte(nil), row.Payload...), ReadyAt: row.RunAt.Time,
			})
		}
		return nil
	})
	return claimed, err
}

// ClaimTenantTasks claims work only for the tenant selected by platform's
// weighted scheduler. Unlike the legacy cross-tenant claimer, this query runs
// under the tenant's ordinary RLS context and needs no BYPASSRLS role.
func ClaimTenantTasks(ctx context.Context, db TransactionSource, queue, worker string, batch int32, duration time.Duration) ([]ClaimedTask, error) {
	ec, err := execctx.FromContext(ctx)
	if err != nil {
		return nil, err
	}
	if queue == "" || worker == "" || batch < 1 || duration < time.Microsecond {
		return nil, ErrInvalidTaskLease
	}
	tenantID, err := parseUUID(ec.TenantID)
	if err != nil {
		return nil, err
	}
	var claimed []ClaimedTask
	err = pgx.BeginTxFunc(ctx, db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		q := store.New(tx)
		if err := q.SetLocalTenant(ctx, ec.TenantID); err != nil {
			return err
		}
		rows, err := q.ClaimTenantTasks(ctx, store.ClaimTenantTasksParams{
			TenantID: tenantID, Queue: queue, Worker: text(worker), Batch: batch,
			Lease: pgtype.Interval{Microseconds: duration.Microseconds(), Valid: true},
		})
		if err != nil {
			return err
		}
		claimed = make([]ClaimedTask, 0, len(rows))
		for _, row := range rows {
			claimed = append(claimed, ClaimedTask{
				Lease:    TaskLease{TaskID: uuidString(row.TaskID), Worker: worker, Until: row.LeaseUntil.Time},
				TenantID: uuidString(row.TenantID), RunID: uuidString(row.RunID), NodeID: row.NodeID,
				IterationKey: row.IterationKey, Attempt: row.Attempt, Payload: append([]byte(nil), row.Payload...), ReadyAt: row.RunAt.Time,
			})
		}
		return nil
	})
	return claimed, err
}

// ApplyTaskTransition consumes the completed task and persists all transition
// commands and the run snapshot in one transaction. On any failure both task
// deletion and transition writes roll back; lease expiry permits recovery.
func ApplyTaskTransition(ctx context.Context, db TransactionSource, lease TaskLease, tr interpreter.Transition, expectedVersion int64, at time.Time) error {
	ec, err := transitionContext(ctx, tr)
	if err != nil {
		return err
	}
	event, err := firstTransitionEvent(tr)
	if err != nil {
		return err
	}
	if (event.EventKind != interpreter.EvNodeSucceeded && event.EventKind != interpreter.EvNodeFailed) ||
		event.NodeID != ec.NodeID || event.Attempt != ec.Attempt {
		return ErrTaskTransitionMismatch
	}
	for _, command := range tr.Commands {
		step, ok := command.(*interpreter.AppendRunEvent)
		if ok && step.EventKind == interpreter.EvAgentStep && (step.NodeID != ec.NodeID || step.Attempt != ec.Attempt) {
			return ErrTaskTransitionMismatch
		}
	}
	return withTaskLease(ctx, db, lease, func(tx pgx.Tx, p store.CompleteTaskParams) error {
		rows, err := store.New(tx).CompleteTask(ctx, p)
		if err != nil {
			return err
		}
		if rows != 1 {
			return ErrTaskLeaseLost
		}
		return NewApplier(tx).Apply(ctx, tr, expectedVersion, at)
	})
}

// RenewTaskLease returns the new fencing value. A caller must use that handle
// for subsequent renew/release/complete operations. Lease timing uses the
// database clock, independently of the interpreter's persisted event time.
func RenewTaskLease(ctx context.Context, db TransactionSource, lease TaskLease, duration time.Duration) (TaskLease, error) {
	if duration < time.Microsecond {
		return TaskLease{}, ErrInvalidTaskLease
	}
	var until pgtype.Timestamptz
	err := withTaskLease(ctx, db, lease, func(tx pgx.Tx, p store.CompleteTaskParams) error {
		var err error
		until, err = renewTaskLeaseTx(ctx, tx, p, duration)
		return err
	})
	if err != nil {
		return TaskLease{}, err
	}
	lease.Until = until.Time
	return lease, nil
}

func renewTaskLeaseTx(ctx context.Context, tx pgx.Tx, p store.CompleteTaskParams, duration time.Duration) (pgtype.Timestamptz, error) {
	if duration < time.Microsecond {
		return pgtype.Timestamptz{}, ErrInvalidTaskLease
	}
	until, err := store.New(tx).RenewTaskLease(ctx, store.RenewTaskLeaseParams{
		TenantID: p.TenantID, TaskID: p.TaskID, RunID: p.RunID, NodeID: p.NodeID, Attempt: p.Attempt,
		Worker: p.Worker, ExpectedLeaseUntil: p.ExpectedLeaseUntil,
		Lease: pgtype.Interval{Microseconds: duration.Microseconds(), Valid: true},
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return pgtype.Timestamptz{}, ErrTaskLeaseLost
	}
	return until, err
}

// ReleaseTaskLease makes a still-owned task claimable again without changing
// its persisted activity input or run state.
func ReleaseTaskLease(ctx context.Context, db TransactionSource, lease TaskLease) error {
	return withTaskLease(ctx, db, lease, func(tx pgx.Tx, p store.CompleteTaskParams) error {
		rows, err := store.New(tx).ReleaseTaskLease(ctx, store.ReleaseTaskLeaseParams(p))
		if err != nil {
			return err
		}
		if rows != 1 {
			return ErrTaskLeaseLost
		}
		return nil
	})
}

func taskLeaseParams(ctx context.Context, lease TaskLease) (store.CompleteTaskParams, error) {
	ec, err := execctx.NodeFromContext(ctx)
	if err != nil {
		return store.CompleteTaskParams{}, err
	}
	if lease.Worker == "" || lease.Until.IsZero() {
		return store.CompleteTaskParams{}, ErrInvalidTaskLease
	}
	taskID, err := parseUUID(lease.TaskID)
	if err != nil {
		return store.CompleteTaskParams{}, fmt.Errorf("task_id: %w", err)
	}
	tenantID, err := parseUUID(ec.TenantID)
	if err != nil {
		return store.CompleteTaskParams{}, fmt.Errorf("tenant_id: %w", err)
	}
	runID, err := parseUUID(ec.RunID)
	if err != nil {
		return store.CompleteTaskParams{}, fmt.Errorf("run_id: %w", err)
	}
	attempt, err := attempt32(ec.Attempt)
	if err != nil {
		return store.CompleteTaskParams{}, err
	}
	return store.CompleteTaskParams{TenantID: tenantID, TaskID: taskID, RunID: runID, NodeID: ec.NodeID, Attempt: attempt, Worker: text(lease.Worker), ExpectedLeaseUntil: ts(lease.Until)}, nil
}

func withTaskLease(ctx context.Context, db TransactionSource, lease TaskLease, f func(pgx.Tx, store.CompleteTaskParams) error) error {
	ec, err := execctx.NodeFromContext(ctx)
	if err != nil {
		return err
	}
	p, err := taskLeaseParams(ctx, lease)
	if err != nil {
		return err
	}
	return pgx.BeginTxFunc(ctx, db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if err := store.New(tx).SetLocalTenant(ctx, ec.TenantID); err != nil {
			return fmt.Errorf("set transaction tenant: %w", err)
		}
		return f(tx, p)
	})
}

func uuidString(id pgtype.UUID) string {
	b := id.Bytes
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
