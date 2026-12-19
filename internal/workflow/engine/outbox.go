package engine

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/kalandramo/lantai/internal/execctx"
	store "github.com/kalandramo/lantai/internal/workflow/store/gen"
)

var (
	ErrInvalidOutboxBatch = errors.New("engine: invalid outbox batch size")
	ErrNilOutboxPublisher = errors.New("engine: nil outbox publisher")
	ErrOutboxNotPending   = errors.New("engine: outbox row is no longer pending")
)

const maxOutboxPublishBatch = 100

// OutboxPublisher sends one durable message. eventID is stable across retries
// and should be used by subscribers for deduplication. Delivery is at least
// once: a send followed by transaction failure can be repeated.
type OutboxPublisher interface {
	Publish(context.Context, string, string, []byte) error
}

// PublishPendingOutbox delivers pending messages for the single tenant in
// ExecContext. PostgreSQL row locks divide work among workers; a rollback or
// process crash leaves messages pending for another attempt. The publisher call
// runs inside the transaction so the message is marked published only after a
// successful send. This holds database row locks during publishing, so batches
// are deliberately bounded.
func PublishPendingOutbox(ctx context.Context, db TransactionSource, publisher OutboxPublisher, batch int32) (int, error) {
	if batch < 1 || batch > maxOutboxPublishBatch {
		return 0, ErrInvalidOutboxBatch
	}
	if publisher == nil {
		return 0, ErrNilOutboxPublisher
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
		rows, err := q.LockPendingOutbox(opCtx, store.LockPendingOutboxParams{TenantID: tenantID, Batch: batch})
		if err != nil {
			return err
		}
		for _, row := range rows {
			id := uuidString(row.OutboxID)
			if err := publisher.Publish(opCtx, id, row.Topic, row.Payload); err != nil {
				return err
			}
			n, err := q.MarkOutboxPublished(opCtx, store.MarkOutboxPublishedParams{TenantID: tenantID, OutboxID: row.OutboxID})
			if err != nil {
				return err
			}
			if n != 1 {
				return ErrOutboxNotPending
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
