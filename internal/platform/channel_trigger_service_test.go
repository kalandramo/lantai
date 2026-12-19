package platform

import (
	eventsv1 "github.com/kalandramo/lantai/internal/channel/gateway/eventsv1"
	"testing"
)

func TestChannelTriggerViewPreservesDefaultsNumbersAndIdentity(t *testing.T) {
	event := &eventsv1.ChannelEvent{EventId: "event", OccurredAtUnixMs: 1770000000000, Sender: &eventsv1.Sender{PrincipalId: "trusted-principal", Mapped: true}, Body: &eventsv1.ChannelEvent_Message{Message: &eventsv1.Message{Files: []*eventsv1.FileRef{{FileId: "file", SizeBytes: 1234}}}}}
	view, err := channelTriggerData(event)
	if err != nil {
		t.Fatal(err)
	}
	message, ok := view["message"].(map[string]any)
	if !ok {
		t.Fatalf("missing top-level message: %+v", view)
	}
	if message["mentions_bot"] != false || message["has_file"] != false {
		t.Fatalf("missing boolean defaults: %+v", message)
	}
	file := message["files"].([]any)[0].(map[string]any)
	if file["size_bytes"] != int64(1234) || view["occurred_at_unix_ms"] != event.OccurredAtUnixMs {
		t.Fatalf("numeric contract changed: %+v", view)
	}
	principal := view["principal"].(map[string]any)
	if principal["id"] != event.Sender.PrincipalId || principal["kind"] != "user" {
		t.Fatalf("incorrect trusted principal: %+v", principal)
	}
}
