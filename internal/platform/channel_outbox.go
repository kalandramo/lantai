package platform

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	eventsv1 "github.com/kalandramo/lantai/internal/channel/gateway/eventsv1"
	"github.com/kalandramo/lantai/internal/execctx"
	triggerv1 "github.com/kalandramo/lantai/internal/platform/triggerv1"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/encoding/protojson"
)

var ErrInvalidOutboxLease = errors.New("platform: invalid channel outbox lease")

type ChannelTriggerClient interface {
	TriggerChannelEvent(context.Context, *triggerv1.TriggerChannelEventRequest, ...grpc.CallOption) (*triggerv1.TriggerChannelEventResponse, error)
}

type ChannelOutboxWorker struct {
	db     *pgxpool.Pool
	client ChannelTriggerClient
	auth   *InternalRPCAuth
	now    func() time.Time
}

func NewChannelOutboxWorker(db *pgxpool.Pool, client ChannelTriggerClient, auth *InternalRPCAuth) (*ChannelOutboxWorker, error) {
	if db == nil || client == nil || auth == nil {
		return nil, errors.New("platform: channel outbox database, Trigger client, and internal RPC auth are required")
	}
	return &ChannelOutboxWorker{db: db, client: client, auth: auth, now: time.Now}, nil
}

type channelOutboxItem struct {
	eventID string
	payload []byte
	attempt int
}

// DeliverOne claims one tenant-scoped event. The receiver must durably deduplicate
// by (tenant_id,event_id), making a retry safe after a remote commit and local crash.
func (w *ChannelOutboxWorker) DeliverOne(ctx context.Context, leaseOwner string, lease time.Duration) (bool, error) {
	ec, err := execctx.FromContext(ctx)
	if err != nil {
		return false, err
	}
	if leaseOwner == "" || lease <= 0 || lease > 5*time.Minute {
		return false, ErrInvalidOutboxLease
	}
	item, ok, err := w.claim(ctx, leaseOwner, lease)
	if err != nil || !ok {
		return ok, err
	}
	event := new(eventsv1.ChannelEvent)
	if err := protojson.Unmarshal(item.payload, event); err != nil {
		_ = w.retry(ctx, item.eventID, leaseOwner, item.attempt)
		return true, fmt.Errorf("platform: decode channel outbox event: %w", err)
	}
	if event.EventId != item.eventID || event.TenantId != ec.TenantID {
		_ = w.retry(ctx, item.eventID, leaseOwner, item.attempt)
		return true, ErrInvalidChannelEvent
	}
	if _, err := uuid.Parse(event.WorkspaceId); err != nil {
		_ = w.retry(ctx, item.eventID, leaseOwner, item.attempt)
		return true, ErrInvalidChannelEvent
	}
	req := &triggerv1.TriggerChannelEventRequest{TenantId: ec.TenantID, EventId: event.EventId, PayloadJson: item.payload}
	rpcExecContext := ec
	rpcExecContext.WorkspaceID = event.WorkspaceId
	rpcBaseContext, err := execctx.Inject(ctx, rpcExecContext)
	if err != nil {
		_ = w.retry(ctx, item.eventID, leaseOwner, item.attempt)
		return true, fmt.Errorf("platform: scope channel Trigger call: %w", err)
	}
	rpcCtx, err := w.auth.AttachOutgoing(rpcBaseContext, triggerv1.WorkflowTriggerService_TriggerChannelEvent_FullMethodName, req)
	if err != nil {
		_ = w.retry(ctx, item.eventID, leaseOwner, item.attempt)
		return true, fmt.Errorf("platform: sign channel Trigger call: %w", err)
	}
	if _, err := w.client.TriggerChannelEvent(rpcCtx, req); err != nil {
		if releaseErr := w.retry(ctx, item.eventID, leaseOwner, item.attempt); releaseErr != nil {
			return true, errors.Join(err, releaseErr)
		}
		return true, fmt.Errorf("platform: deliver channel Trigger: %w", err)
	}
	if err := w.markDelivered(ctx, item.eventID, leaseOwner, item.attempt); err != nil {
		return true, err
	}
	return true, nil
}

func (w *ChannelOutboxWorker) claim(ctx context.Context, owner string, lease time.Duration) (channelOutboxItem, bool, error) {
	ec, err := execctx.FromContext(ctx)
	if err != nil {
		return channelOutboxItem{}, false, err
	}
	var item channelOutboxItem
	err = pgx.BeginTxFunc(ctx, w.db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT set_config('lantai.tenant_id', $1, true)", ec.TenantID); err != nil {
			return err
		}
		const query = "WITH candidate AS (" +
			" SELECT event_id FROM ch.trigger_outbox WHERE tenant_id=$1::uuid AND delivered_at IS NULL AND ready_at IS NOT NULL AND next_attempt_at <= $2" +
			" AND (lease_until IS NULL OR lease_until <= $2) ORDER BY next_attempt_at,created_at,event_id FOR UPDATE SKIP LOCKED LIMIT 1" +
			") UPDATE ch.trigger_outbox AS o SET lease_owner=$3, lease_until=$2 + make_interval(secs => $4::double precision / 1000), attempts=o.attempts+1" +
			" FROM candidate AS c WHERE o.tenant_id=$1::uuid AND o.event_id=c.event_id RETURNING o.event_id::text,o.payload,o.attempts"
		var payload []byte
		err := tx.QueryRow(ctx, query, ec.TenantID, w.now().UTC(), owner, lease.Milliseconds()).Scan(&item.eventID, &payload, &item.attempt)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		item.payload = append([]byte(nil), payload...)
		return nil
	})
	if err != nil {
		return channelOutboxItem{}, false, fmt.Errorf("platform: claim channel outbox: %w", err)
	}
	return item, item.eventID != "", nil
}

func (w *ChannelOutboxWorker) markDelivered(ctx context.Context, eventID, owner string, attempt int) error {
	ec, err := execctx.FromContext(ctx)
	if err != nil {
		return err
	}
	return pgx.BeginTxFunc(ctx, w.db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT set_config('lantai.tenant_id', $1, true)", ec.TenantID); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, "UPDATE ch.trigger_outbox SET delivered_at=$4,lease_owner=NULL,lease_until=NULL WHERE tenant_id=$1::uuid AND event_id=$2::uuid AND lease_owner=$3 AND delivered_at IS NULL AND attempts=$5 AND lease_until>$4", ec.TenantID, eventID, owner, w.now().UTC(), attempt)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrInvalidOutboxLease
		}
		return nil
	})
}

func (w *ChannelOutboxWorker) retry(ctx context.Context, eventID, owner string, attempt int) error {
	ec, err := execctx.FromContext(ctx)
	if err != nil {
		return err
	}
	delay := time.Second << min(max(attempt-1, 0), 8)
	if delay > 5*time.Minute {
		delay = 5 * time.Minute
	}
	return pgx.BeginTxFunc(ctx, w.db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT set_config('lantai.tenant_id', $1, true)", ec.TenantID); err != nil {
			return err
		}
		now := w.now().UTC()
		tag, err := tx.Exec(ctx, "UPDATE ch.trigger_outbox SET next_attempt_at=$4,lease_owner=NULL,lease_until=NULL WHERE tenant_id=$1::uuid AND event_id=$2::uuid AND lease_owner=$3 AND delivered_at IS NULL AND attempts=$5 AND lease_until>$6", ec.TenantID, eventID, owner, now.Add(delay), attempt, now)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrInvalidOutboxLease
		}
		return nil
	})
}
