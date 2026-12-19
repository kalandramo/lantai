//go:build integration

package platform

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

func integrationJetStream(t *testing.T) jetstream.JetStream {
	t.Helper()
	url := os.Getenv("LANTAI_TEST_NATS_URL")
	if url == "" {
		t.Fatal("LANTAI_TEST_NATS_URL is required")
	}
	nc, err := nats.Connect(url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AccountInfo(t.Context()); err != nil {
		t.Fatal(err)
	}
	return js
}

func TestJetStreamOutboxDurabilityAndDeduplication(t *testing.T) {
	js := integrationJetStream(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	name := "outbox_it_" + strings.ReplaceAll(integrationUUID(t), "-", "")
	subject := name + ".event"
	stream, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: name, Subjects: []string{subject}, Storage: jetstream.FileStorage, Duplicates: 2 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if err := js.DeleteStream(cleanup, name); err != nil {
			t.Error(err)
		}
	})
	publisher, err := NewJetStreamOutboxPublisher(js)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := publisher.Publish(ctx, "stable-outbox-id", subject, []byte(`{"ok":true}`)); err != nil {
			t.Fatal(err)
		}
	}
	info, err := stream.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if info.State.Msgs != 1 {
		t.Fatalf("duplicate outbox deliveries stored %d messages", info.State.Msgs)
	}
	msg, err := stream.GetMsg(ctx, info.State.FirstSeq)
	if err != nil {
		t.Fatal(err)
	}
	if string(msg.Data) != `{"ok":true}` || msg.Header.Get(nats.MsgIdHdr) != "stable-outbox-id" {
		t.Fatalf("unexpected durable message: %+v", msg)
	}
	if err := publisher.Publish(ctx, "second-outbox-id", subject, []byte(`{"ok":false}`)); err != nil {
		t.Fatal(err)
	}
	info, err = stream.Info(ctx)
	if err != nil || info.State.Msgs != 2 {
		t.Fatalf("distinct event was dropped: info=%+v error=%v", info, err)
	}
	if err := publisher.Publish(ctx, "no-stream", name+".unbound", nil); err == nil {
		t.Fatal("unbound subject was acknowledged")
	}
}
