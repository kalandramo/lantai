package gateway

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	eventsv1 "github.com/kalandramo/lantai/internal/channel/gateway/eventsv1"
	"github.com/kalandramo/lantai/internal/execctx"
	"google.golang.org/protobuf/proto"
)

var ErrInvalidEvent = errors.New("channel gateway: invalid event")

type IdentityResolver interface {
	ResolveIdentity(context.Context, string, string) (principalID string, mapped bool, err error)
}

// EventStore atomically persists the deduplication row and Trigger outbox row.
type EventStore interface {
	PersistAndEnqueue(context.Context, *eventsv1.ChannelEvent) (inserted bool, err error)
}

type Gateway struct {
	identities IdentityResolver
	store      EventStore
}

func New(identities IdentityResolver, store EventStore) (*Gateway, error) {
	if identities == nil || store == nil {
		return nil, errors.New("channel gateway: identity resolver and event store are required")
	}
	return &Gateway{identities: identities, store: store}, nil
}

// Accept maps the external sender in the trusted tenant context, then atomically
// records the event and schedules Trigger delivery. A duplicate is acknowledged
// without inserting another outbox record.
func (g *Gateway) Accept(ctx context.Context, event *eventsv1.ChannelEvent) (duplicate bool, err error) {
	if err := validateEvent(event); err != nil {
		return false, err
	}
	ec, err := execctx.FromContext(ctx)
	if err != nil {
		return false, err
	}
	if event.TenantId != ec.TenantID || event.WorkspaceId != ec.WorkspaceID {
		return false, fmt.Errorf("%w: event tenant/workspace differs from trusted context", ErrInvalidEvent)
	}
	cloned := proto.Clone(event).(*eventsv1.ChannelEvent)
	principalID, mapped, err := g.identities.ResolveIdentity(ctx, cloned.Channel, cloned.Sender.ExternalUserId)
	if err != nil {
		return false, fmt.Errorf("channel gateway: resolve sender identity: %w", err)
	}
	cloned.Sender.PrincipalId = principalID
	cloned.Sender.Mapped = mapped
	inserted, err := g.store.PersistAndEnqueue(ctx, cloned)
	if err != nil {
		return false, err
	}
	return !inserted, nil
}

func validateEvent(event *eventsv1.ChannelEvent) error {
	if event == nil || event.EventId == "" || event.Channel == "" || event.ExternalEventId == "" ||
		event.TenantId == "" || event.WorkspaceId == "" || event.OccurredAtUnixMs <= 0 ||
		event.Sender == nil || event.Sender.ExternalUserId == "" ||
		(event.GetMessage() == nil && event.GetCardAction() == nil) {
		return fmt.Errorf("%w: required field missing", ErrInvalidEvent)
	}
	if _, err := uuid.Parse(event.EventId); err != nil {
		return fmt.Errorf("%w: event_id must be UUID", ErrInvalidEvent)
	}
	if event.GetMessage() != nil {
		message := event.GetMessage()
		if message.ConversationId == "" || message.MessageId == "" ||
			(message.ConversationKind != "direct" && message.ConversationKind != "group") {
			return fmt.Errorf("%w: invalid message fields", ErrInvalidEvent)
		}
		if message.HasFile != (len(message.Files) > 0) {
			return fmt.Errorf("%w: message file state is inconsistent", ErrInvalidEvent)
		}
		for _, file := range message.Files {
			if file == nil || file.FileId == "" {
				return fmt.Errorf("%w: file reference is empty", ErrInvalidEvent)
			}
		}
	}
	if event.GetCardAction() != nil {
		card := event.GetCardAction()
		if card.MessageId == "" || card.ActionKey == "" {
			return fmt.Errorf("%w: invalid card action fields", ErrInvalidEvent)
		}
	}
	return nil
}
