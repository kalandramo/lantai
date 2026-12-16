package platform

import (
	"context"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

type recordingJetStreamPublisher struct{ message *nats.Msg }

func (p *recordingJetStreamPublisher) PublishMsg(_ context.Context, msg *nats.Msg, _ ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	p.message = msg
	return nil, nil
}

func TestJetStreamOutboxPublisherUsesStableMessageID(t *testing.T) {
	js := &recordingJetStreamPublisher{}
	publisher, err := NewJetStreamOutboxPublisher(js)
	if err != nil {
		t.Fatal(err)
	}
	payload := []byte("{\"event\":\"run.completed\"}")
	if err := publisher.Publish(context.Background(), "outbox-1", "lantai.workflow", payload); err != nil {
		t.Fatal(err)
	}
	if js.message == nil {
		t.Fatal("JetStream publish was not called")
	}
	if js.message.Subject != "lantai.workflow" || string(js.message.Data) != string(payload) {
		t.Fatalf("published message = %#v", js.message)
	}
	if got := js.message.Header.Get(nats.MsgIdHdr); got != "outbox-1" {
		t.Fatalf("Nats-Msg-Id = %q, want outbox-1", got)
	}
}

func TestJetStreamOutboxPublisherRejectsMissingIdentity(t *testing.T) {
	publisher, err := NewJetStreamOutboxPublisher(&recordingJetStreamPublisher{})
	if err != nil {
		t.Fatal(err)
	}
	if err := publisher.Publish(context.Background(), "", "topic", nil); err == nil {
		t.Fatal("empty event ID must fail")
	}
	if err := publisher.Publish(context.Background(), "event", "", nil); err == nil {
		t.Fatal("empty subject must fail")
	}
}
