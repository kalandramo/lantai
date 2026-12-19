//go:build integration

package platform

import (
	"bytes"
	"context"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	eventsv1 "github.com/kalandramo/lantai/internal/channel/gateway/eventsv1"
	"github.com/kalandramo/lantai/internal/execctx"
	"google.golang.org/protobuf/encoding/protojson"
)

type integrationFileDownloader struct {
	files map[string][]byte
}

func (d integrationFileDownloader) Download(_ context.Context, request ChannelFileDownloadRequest) (ChannelFileDownload, error) {
	body, ok := d.files[request.FileKey]
	if !ok {
		return ChannelFileDownload{}, io.ErrUnexpectedEOF
	}
	return ChannelFileDownload{Body: io.NopCloser(bytes.NewReader(body)), Size: int64(len(body)), MIME: "application/octet-stream"}, nil
}

type integrationObjectStore struct {
	mu      sync.Mutex
	objects map[string][]byte
}

func (s *integrationObjectStore) Put(_ context.Context, key, _ string, body io.Reader, size int64) (ChannelObject, error) {
	data, err := io.ReadAll(body)
	if err != nil {
		return ChannelObject{}, err
	}
	if int64(len(data)) != size {
		return ChannelObject{}, io.ErrShortBuffer
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.objects == nil {
		s.objects = make(map[string][]byte)
	}
	s.objects[key] = append([]byte(nil), data...)
	return ChannelObject{ObjectID: key, URI: "s3://it-bucket/" + key}, nil
}

func TestChannelFileWorkerGatesOutboxUntilAllAttachmentsAreStored(t *testing.T) {
	pool := integrationPool(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	tenant, workspace, principal := integrationUUID(t), integrationUUID(t), integrationUUID(t)
	eventID := integrationUUID(t)
	fileOne, fileTwo := []byte("first attachment"), []byte("second attachment")
	event := &eventsv1.ChannelEvent{
		EventId: eventID, Channel: "test-channel", ExternalEventId: "external-" + integrationUUID(t),
		TenantId: tenant, WorkspaceId: workspace, OccurredAtUnixMs: time.Now().UnixMilli(),
		Sender: &eventsv1.Sender{ExternalUserId: "external-user", PrincipalId: principal, Mapped: true},
		Body: &eventsv1.ChannelEvent_Message{Message: &eventsv1.Message{
			ConversationId: "conversation", ConversationKind: "direct", MessageId: "message-",
		}},
	}
	ec := execctx.ExecContext{TenantID: tenant, WorkspaceID: workspace, Principal: execctx.Principal{ID: principal, Kind: execctx.PrincipalService}, TraceID: "channel-file-it", PolicyVer: "policy-1", DataClass: execctx.DataClassInternal, Deadline: time.Now().Add(time.Minute)}
	callCtx := execctx.MustInject(ctx, ec)
	store, err := NewChannelEventStore(pool)
	if err != nil {
		t.Fatal(err)
	}
	attachments := []channelFileDownloadInput{
		{Index: 0, FileKey: "raw-file-key-0", Filename: "one.txt", MIME: "text/plain", ExpectedBytes: int64(len(fileOne))},
		{Index: 1, FileKey: "raw-file-key-1", Filename: "two.txt", MIME: "text/plain", ExpectedBytes: int64(len(fileTwo))},
	}
	inserted, err := (&channelAttachmentEventStore{base: store, attachments: attachments}).PersistAndEnqueue(callCtx, event)
	if err != nil || !inserted {
		t.Fatalf("persist attachment event: inserted=%v err=%v", inserted, err)
	}
	var payload []byte
	var readyAt *time.Time
	if err := pool.QueryRow(callCtx, `SELECT payload,ready_at FROM ch.trigger_outbox WHERE tenant_id=$1::uuid AND event_id=$2::uuid`, tenant, eventID).Scan(&payload, &readyAt); err != nil {
		t.Fatal(err)
	}
	if readyAt != nil || strings.Contains(string(payload), "raw-file-key-") {
		t.Fatalf("attachment outbox exposed data before processing: ready_at=%v payload=%s", readyAt, payload)
	}
	client := &recordingChannelTriggerClient{}
	auth, err := NewInternalRPCAuth([]byte(strings.Repeat("k", 32)))
	if err != nil {
		t.Fatal(err)
	}
	outbox, err := NewChannelOutboxWorker(pool, client, auth)
	if err != nil {
		t.Fatal(err)
	}
	if delivered, err := outbox.DeliverOne(callCtx, "file-it-outbox", 30*time.Second); err != nil || delivered {
		t.Fatalf("outbox delivered before attachments completed: delivered=%v err=%v", delivered, err)
	}
	objects := &integrationObjectStore{}
	worker, err := NewChannelFileWorker(pool, integrationFileDownloader{files: map[string][]byte{"raw-file-key-0": fileOne, "raw-file-key-1": fileTwo}}, objects)
	if err != nil {
		t.Fatal(err)
	}
	if worked, err := worker.ProcessOne(callCtx, "file-it-worker", 2*time.Minute); err != nil || !worked {
		t.Fatalf("first attachment processing failed: worked=%v err=%v", worked, err)
	}
	if delivered, err := outbox.DeliverOne(callCtx, "file-it-outbox-2", 30*time.Second); err != nil || delivered {
		t.Fatalf("outbox delivered with one attachment pending: delivered=%v err=%v", delivered, err)
	}
	if worked, err := worker.ProcessOne(callCtx, "file-it-worker", 2*time.Minute); err != nil || !worked {
		t.Fatalf("second attachment processing failed: worked=%v err=%v", worked, err)
	}
	if delivered, err := outbox.DeliverOne(callCtx, "file-it-outbox-3", 30*time.Second); err != nil || !delivered {
		t.Fatalf("outbox was not released after attachments completed: delivered=%v err=%v", delivered, err)
	}
	if client.calls != 1 || client.request == nil {
		t.Fatalf("unexpected Trigger calls: %d", client.calls)
	}
	decoded := new(eventsv1.ChannelEvent)
	if err := protojson.Unmarshal(client.request.PayloadJson, decoded); err != nil {
		t.Fatal(err)
	}
	message := decoded.GetMessage()
	if message == nil || !message.HasFile || len(message.Files) != 2 || strings.Contains(string(client.request.PayloadJson), "raw-file-key-") {
		t.Fatalf("Trigger payload did not contain safe completed file refs: %s", client.request.PayloadJson)
	}
	objects.mu.Lock()
	defer objects.mu.Unlock()
	if len(objects.objects) != 2 {
		t.Fatalf("stored %d objects, want 2", len(objects.objects))
	}
}

func TestChannelFileWorkerPermanentFailureReleasesTextOnlyEvent(t *testing.T) {
	pool := integrationPool(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	tenant, workspace, principal := integrationUUID(t), integrationUUID(t), integrationUUID(t)
	eventID := integrationUUID(t)
	event := &eventsv1.ChannelEvent{
		EventId: eventID, Channel: "test-channel", ExternalEventId: "external-" + integrationUUID(t),
		TenantId: tenant, WorkspaceId: workspace, OccurredAtUnixMs: time.Now().UnixMilli(),
		Sender: &eventsv1.Sender{ExternalUserId: "external-user", PrincipalId: principal, Mapped: true},
		Body: &eventsv1.ChannelEvent_Message{Message: &eventsv1.Message{
			ConversationId: "conversation", ConversationKind: "direct", MessageId: "message-failed",
		}},
	}
	ec := execctx.ExecContext{TenantID: tenant, WorkspaceID: workspace, Principal: execctx.Principal{ID: principal, Kind: execctx.PrincipalService}, TraceID: "channel-file-failure-it", PolicyVer: "policy-1", DataClass: execctx.DataClassInternal, Deadline: time.Now().Add(time.Minute)}
	callCtx := execctx.MustInject(ctx, ec)
	store, err := NewChannelEventStore(pool)
	if err != nil {
		t.Fatal(err)
	}
	inserted, err := (&channelAttachmentEventStore{base: store, attachments: []channelFileDownloadInput{{
		Index: 0, FileKey: "permanent-failure-key", Filename: "unavailable.txt", MIME: "text/plain",
	}}}).PersistAndEnqueue(callCtx, event)
	if err != nil || !inserted {
		t.Fatalf("persist failure event: inserted=%v err=%v", inserted, err)
	}
	worker, err := NewChannelFileWorker(pool, integrationFileDownloader{files: map[string][]byte{}}, &integrationObjectStore{})
	if err != nil {
		t.Fatal(err)
	}
	worker.maxAttempts = 1
	if worked, err := worker.ProcessOne(callCtx, "file-failure-worker", 2*time.Minute); err != nil || !worked {
		t.Fatalf("permanent failure was not finalized: worked=%v err=%v", worked, err)
	}
	client := &recordingChannelTriggerClient{}
	auth, err := NewInternalRPCAuth([]byte(strings.Repeat("k", 32)))
	if err != nil {
		t.Fatal(err)
	}
	outbox, err := NewChannelOutboxWorker(pool, client, auth)
	if err != nil {
		t.Fatal(err)
	}
	if delivered, err := outbox.DeliverOne(callCtx, "file-failure-outbox", 30*time.Second); err != nil || !delivered {
		t.Fatalf("permanent failure event was not released: delivered=%v err=%v", delivered, err)
	}
	decoded := new(eventsv1.ChannelEvent)
	if err := protojson.Unmarshal(client.request.PayloadJson, decoded); err != nil {
		t.Fatal(err)
	}
	message := decoded.GetMessage()
	if message == nil || message.HasFile || len(message.Files) != 0 || strings.Contains(string(client.request.PayloadJson), "permanent-failure-key") {
		t.Fatalf("failed attachment leaked into Trigger payload: %s", client.request.PayloadJson)
	}
}
