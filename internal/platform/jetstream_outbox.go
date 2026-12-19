package platform

import (
	"context"
	"errors"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

type jetStreamPublisher interface {
	PublishMsg(context.Context, *nats.Msg, ...jetstream.PublishOpt) (*jetstream.PubAck, error)
}

// JetStreamOutboxPublisher acknowledges a durable stream publish before the
// outbox transaction marks its row as published. The stable outbox ID is also
// used as JetStream's deduplication message ID.
type JetStreamOutboxPublisher struct{ publisher jetStreamPublisher }

func NewJetStreamOutboxPublisher(publisher jetStreamPublisher) (*JetStreamOutboxPublisher, error) {
	if publisher == nil {
		return nil, errors.New("platform: nil JetStream publisher")
	}
	return &JetStreamOutboxPublisher{publisher: publisher}, nil
}

func (p *JetStreamOutboxPublisher) Publish(ctx context.Context, eventID, subject string, payload []byte) error {
	if eventID == "" || subject == "" {
		return errors.New("platform: outbox event ID and subject are required")
	}
	msg := &nats.Msg{Subject: subject, Data: payload, Header: nats.Header{}}
	msg.Header.Set(nats.MsgIdHdr, eventID)
	_, err := p.publisher.PublishMsg(ctx, msg)
	return err
}
