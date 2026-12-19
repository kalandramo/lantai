//go:build integration

package platform

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/kalandramo/lantai/internal/channel/gateway/eventsv1"
	"github.com/kalandramo/lantai/internal/execctx"
	triggerv1 "github.com/kalandramo/lantai/internal/platform/triggerv1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

type recordingChannelTriggerClient struct {
	calls   int
	request *triggerv1.TriggerChannelEventRequest
}

func (c *recordingChannelTriggerClient) TriggerChannelEvent(_ context.Context, req *triggerv1.TriggerChannelEventRequest, _ ...grpc.CallOption) (*triggerv1.TriggerChannelEventResponse, error) {
	c.calls++
	c.request = req
	return &triggerv1.TriggerChannelEventResponse{}, nil
}

func TestChannelEventInboxOutboxAndDelivery(t *testing.T) {
	pool := integrationPool(t)
	ctx := t.Context()
	tenant, workspace, principal := integrationUUID(t), integrationUUID(t), integrationUUID(t)
	ec := execctx.ExecContext{TenantID: tenant, WorkspaceID: workspace, Principal: execctx.Principal{ID: principal, Kind: execctx.PrincipalUser}, TraceID: "channel-outbox-it", PolicyVer: "policy-1", DataClass: execctx.DataClassInternal, Deadline: time.Now().Add(time.Minute)}
	ctx = execctx.MustInject(ctx, ec)
	event := &eventsv1.ChannelEvent{EventId: integrationUUID(t), Channel: "test-channel", ExternalEventId: "external-" + integrationUUID(t), TenantId: tenant, WorkspaceId: workspace, OccurredAtUnixMs: time.Now().UnixMilli(), Sender: &eventsv1.Sender{ExternalUserId: "external-user", PrincipalId: principal, Mapped: true}, Body: &eventsv1.ChannelEvent_Message{Message: &eventsv1.Message{ConversationId: "conversation", ConversationKind: "direct", MessageId: "message", Text: "hello"}}}
	store, err := NewChannelEventStore(pool)
	if err != nil {
		t.Fatal(err)
	}
	inserted, err := store.PersistAndEnqueue(ctx, event)
	if err != nil {
		t.Fatal(err)
	}
	if !inserted {
		t.Fatal("first event was not inserted")
	}
	inserted, err = store.PersistAndEnqueue(ctx, event)
	if err != nil {
		t.Fatal(err)
	}
	if inserted {
		t.Fatal("duplicate event inserted a second outbox row")
	}
	client := &recordingChannelTriggerClient{}
	auth, err := NewInternalRPCAuth([]byte(strings.Repeat("k", 32)))
	if err != nil {
		t.Fatal(err)
	}
	worker, err := NewChannelOutboxWorker(pool, client, auth)
	if err != nil {
		t.Fatal(err)
	}
	delivered, err := worker.DeliverOne(ctx, "worker-1", 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if !delivered {
		t.Fatal("outbox worker found no pending event")
	}
	if client.calls != 1 || client.request == nil || client.request.TenantId != tenant || client.request.EventId != event.EventId {
		t.Fatalf("unexpected Trigger RPC: calls=%d request=%+v", client.calls, client.request)
	}
	var inboxCount, outboxCount int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM ch.inbound_events WHERE tenant_id=$1::uuid AND channel=$2 AND external_event_id=$3", tenant, event.Channel, event.ExternalEventId).Scan(&inboxCount); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM ch.trigger_outbox WHERE tenant_id=$1::uuid AND event_id=$2::uuid AND delivered_at IS NOT NULL", tenant, event.EventId).Scan(&outboxCount); err != nil {
		t.Fatal(err)
	}
	if inboxCount != 1 || outboxCount != 1 {
		t.Fatalf("inbox=%d delivered outbox=%d; want 1 each", inboxCount, outboxCount)
	}
}

func TestChannelTriggerReceiptAndRunsCommitAtomically(t *testing.T) {
	pool := integrationPool(t)
	ctx := t.Context()
	tenant, workspace, appID, flowID, triggerID := integrationUUID(t), integrationUUID(t), integrationUUID(t), integrationUUID(t), integrationUUID(t)
	definition, err := json.Marshal(map[string]any{
		"apiVersion": "flow/v1", "kind": "Flow", "metadata": map[string]any{"name": "channel-flow", "version": 1},
		"triggers": []any{map[string]any{"id": "incoming", "type": "channel.message", "channel": "test-channel", "when": "trigger.message.mentions_bot == true", "start": "done"}},
		"nodes":    []any{map[string]any{"id": "done", "type": "end"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "INSERT INTO cp.apps (tenant_id,app_id,workspace_id,name,created_at) VALUES ($1,$2,$3,'channel-it',now())", tenant, appID, workspace); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "INSERT INTO cp.flows (tenant_id,flow_id,workspace_id,name,created_at) VALUES ($1,$2,$3,'channel-flow',now())", tenant, flowID, workspace); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "INSERT INTO cp.flow_versions (tenant_id,flow_id,version,definition,content_hash,published_by,published_at) VALUES ($1,$2,1,$3,$4,$5,now())", tenant, flowID, definition, []byte{1}, integrationUUID(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "INSERT INTO cp.triggers (tenant_id,trigger_id,app_id,type,flow_id,flow_version,config,enabled) VALUES ($1,$2,$3,'channel.message',$4,1,'{}'::jsonb,true)", tenant, triggerID, appID, flowID); err != nil {
		t.Fatal(err)
	}
	auth, err := NewInternalRPCAuth([]byte(strings.Repeat("s", 32)))
	if err != nil {
		t.Fatal(err)
	}
	service, err := NewChannelTriggerService(pool, auth)
	if err != nil {
		t.Fatal(err)
	}
	principal := integrationUUID(t)
	ec := execctx.ExecContext{TenantID: tenant, WorkspaceID: workspace, Principal: execctx.Principal{ID: integrationUUID(t), Kind: execctx.PrincipalService}, TraceID: "channel-trigger-it", PolicyVer: "policy-1", DataClass: execctx.DataClassInternal, Budget: execctx.BudgetLease{RemainingCalls: 4}, Deadline: time.Now().Add(2 * time.Minute)}
	callCtx := execctx.MustInject(ctx, ec)
	event := &eventsv1.ChannelEvent{EventId: integrationUUID(t), Channel: "test-channel", ExternalEventId: "external-" + integrationUUID(t), TenantId: tenant, WorkspaceId: workspace, OccurredAtUnixMs: time.Now().Add(-time.Second).UnixMilli(), Sender: &eventsv1.Sender{ExternalUserId: "external", PrincipalId: principal, Mapped: true}, Body: &eventsv1.ChannelEvent_Message{Message: &eventsv1.Message{ConversationId: "conversation", ConversationKind: "direct", MessageId: "message", MentionsBot: true}}}
	payload, err := protojson.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	req := &triggerv1.TriggerChannelEventRequest{TenantId: tenant, EventId: event.EventId, PayloadJson: payload}
	triggerMethod := triggerv1.WorkflowTriggerService_TriggerChannelEvent_FullMethodName
	signedCtx, err := auth.AttachOutgoing(callCtx, triggerMethod, req)
	if err != nil {
		t.Fatal(err)
	}
	outgoing, ok := metadata.FromOutgoingContext(signedCtx)
	if !ok {
		t.Fatal("signed gRPC metadata missing")
	}
	incoming := metadata.NewIncomingContext(ctx, outgoing.Copy())
	first, err := service.TriggerChannelEvent(incoming, req)
	if err != nil {
		t.Fatal(err)
	}
	if first.Duplicate || len(first.RunIds) != 1 {
		t.Fatalf("first result = %+v", first)
	}
	second, err := service.TriggerChannelEvent(incoming, req)
	if err != nil {
		t.Fatal(err)
	}
	if !second.Duplicate || len(second.RunIds) != 1 || second.RunIds[0] != first.RunIds[0] {
		t.Fatalf("duplicate result = %+v, first = %+v", second, first)
	}
	noMatch := proto.Clone(event).(*eventsv1.ChannelEvent)
	noMatch.EventId = integrationUUID(t)
	noMatch.ExternalEventId = "external-" + integrationUUID(t)
	noMatch.GetMessage().MentionsBot = false
	noMatchPayload, err := protojson.Marshal(noMatch)
	if err != nil {
		t.Fatal(err)
	}
	noMatchReq := &triggerv1.TriggerChannelEventRequest{TenantId: tenant, EventId: noMatch.EventId, PayloadJson: noMatchPayload}
	signedNoMatch, err := auth.AttachOutgoing(callCtx, triggerMethod, noMatchReq)
	if err != nil {
		t.Fatal(err)
	}
	noMatchMD, _ := metadata.FromOutgoingContext(signedNoMatch)
	noMatchResult, err := service.TriggerChannelEvent(metadata.NewIncomingContext(ctx, noMatchMD), noMatchReq)
	if err != nil {
		t.Fatal(err)
	}
	if noMatchResult.Duplicate || len(noMatchResult.RunIds) != 0 {
		t.Fatalf("non-matching trigger result = %+v", noMatchResult)
	}

	changed := proto.Clone(event).(*eventsv1.ChannelEvent)
	changed.GetMessage().Text = "changed content"
	changedPayload, err := protojson.Marshal(changed)
	if err != nil {
		t.Fatal(err)
	}
	changedReq := &triggerv1.TriggerChannelEventRequest{TenantId: tenant, EventId: event.EventId, PayloadJson: changedPayload}
	if _, err := service.TriggerChannelEvent(signedInternalRequest(callCtx, t, auth, triggerMethod, changedReq), changedReq); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("same event with different payload accepted: %v", err)
	}

	future := proto.Clone(event).(*eventsv1.ChannelEvent)
	future.EventId = integrationUUID(t)
	future.OccurredAtUnixMs = ec.Deadline.Add(time.Hour).UnixMilli()
	futurePayload, err := protojson.Marshal(future)
	if err != nil {
		t.Fatal(err)
	}
	futureReq := &triggerv1.TriggerChannelEventRequest{TenantId: tenant, EventId: future.EventId, PayloadJson: futurePayload}
	if _, err := service.TriggerChannelEvent(signedInternalRequest(callCtx, t, auth, triggerMethod, futureReq), futureReq); status.Code(err) != codes.Internal {
		t.Fatalf("expected Run start failure: %v", err)
	}
	var rolledBack int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM wf.trigger_inbox WHERE tenant_id=$1::uuid AND event_id=$2::uuid", tenant, future.EventId).Scan(&rolledBack); err != nil {
		t.Fatal(err)
	}
	if rolledBack != 0 {
		t.Fatal("failed Run start left a committed receipt")
	}

	lostEvent := proto.Clone(event).(*eventsv1.ChannelEvent)
	lostEvent.EventId = integrationUUID(t)
	lostEvent.ExternalEventId = "external-" + integrationUUID(t)
	store, err := NewChannelEventStore(pool)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.PersistAndEnqueue(callCtx, lostEvent); err != nil {
		t.Fatal(err)
	}
	client := &lostChannelResponseClient{service: service}
	worker, err := NewChannelOutboxWorker(pool, client, auth)
	if err != nil {
		t.Fatal(err)
	}
	clock := time.Now().UTC()
	worker.now = func() time.Time { return clock }
	if delivered, err := worker.DeliverOne(callCtx, "first-process", 30*time.Second); !delivered || status.Code(errors.Unwrap(err)) != codes.Unavailable {
		t.Fatalf("missing response loss: delivered=%v err=%v", delivered, err)
	}
	firstRun := client.result.RunIds[0]
	restarted, err := NewChannelOutboxWorker(pool, client, auth)
	if err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(2 * time.Second)
	restarted.now = func() time.Time { return clock }
	if delivered, err := restarted.DeliverOne(callCtx, "replacement-process", 30*time.Second); !delivered || err != nil {
		t.Fatalf("retry failed: delivered=%v err=%v", delivered, err)
	}
	if client.calls != 2 || !client.result.Duplicate || len(client.result.RunIds) != 1 || client.result.RunIds[0] != firstRun {
		t.Fatalf("retry created a new Run: %+v", client.result)
	}
	var deliveredCount, attempts, runCount int
	if err := pool.QueryRow(ctx, "SELECT count(*),max(attempts) FROM ch.trigger_outbox WHERE tenant_id=$1::uuid AND event_id=$2::uuid AND delivered_at IS NOT NULL", tenant, lostEvent.EventId).Scan(&deliveredCount, &attempts); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM wf.runs WHERE tenant_id=$1::uuid AND run_id=$2::uuid", tenant, firstRun).Scan(&runCount); err != nil {
		t.Fatal(err)
	}
	if deliveredCount != 1 || attempts != 2 || runCount != 1 {
		t.Fatalf("delivered=%d attempts=%d Runs=%d", deliveredCount, attempts, runCount)
	}

	fencedEvent := proto.Clone(event).(*eventsv1.ChannelEvent)
	fencedEvent.EventId = integrationUUID(t)
	fencedEvent.ExternalEventId = "external-" + integrationUUID(t)
	if _, err := store.PersistAndEnqueue(callCtx, fencedEvent); err != nil {
		t.Fatal(err)
	}
	otherEC := ec
	otherEC.WorkspaceID = integrationUUID(t)
	workspaceClaim, ok, err := restarted.claim(execctx.MustInject(ctx, otherEC), "other-workspace", time.Second)
	if !ok || err != nil {
		t.Fatalf("tenant outbox claim across workspace: claimed=%v err=%v", ok, err)
	}
	if err := restarted.retry(execctx.MustInject(ctx, otherEC), workspaceClaim.eventID, "other-workspace", workspaceClaim.attempt); err != nil {
		t.Fatalf("release cross-workspace tenant claim: %v", err)
	}
	clock = clock.Add(2 * time.Second)
	otherEC = ec
	otherEC.TenantID = integrationUUID(t)
	if delivered, err := restarted.DeliverOne(execctx.MustInject(ctx, otherEC), "other-tenant", 30*time.Second); delivered || err != nil {
		t.Fatalf("cross-tenant claim: delivered=%v err=%v", delivered, err)
	}
	old, ok, err := restarted.claim(callCtx, "same-owner", time.Second)
	if !ok || err != nil {
		t.Fatalf("claim: ok=%v err=%v", ok, err)
	}
	clock = clock.Add(2 * time.Second)
	current, ok, err := restarted.claim(callCtx, "same-owner", time.Minute)
	if !ok || err != nil || current.attempt != old.attempt+1 {
		t.Fatalf("reclaim: ok=%v attempt=%d err=%v", ok, current.attempt, err)
	}
	if err := restarted.markDelivered(callCtx, old.eventID, "same-owner", old.attempt); !errors.Is(err, ErrInvalidOutboxLease) {
		t.Fatalf("stale completion accepted: %v", err)
	}
	if err := restarted.retry(callCtx, old.eventID, "same-owner", old.attempt); !errors.Is(err, ErrInvalidOutboxLease) {
		t.Fatalf("stale retry accepted: %v", err)
	}
	if err := restarted.markDelivered(callCtx, current.eventID, "same-owner", current.attempt); err != nil {
		t.Fatal(err)
	}
	var runs, receipts int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM wf.runs WHERE tenant_id=$1::uuid AND run_id=$2::uuid", tenant, first.RunIds[0]).Scan(&runs); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM wf.trigger_inbox WHERE tenant_id=$1::uuid AND event_id=$2::uuid", tenant, event.EventId).Scan(&receipts); err != nil {
		t.Fatal(err)
	}
	if runs != 1 || receipts != 1 {
		t.Fatalf("runs=%d receipts=%d", runs, receipts)
	}
}

func TestChannelIngressAuthenticatesMapsIdentityAndEnqueues(t *testing.T) {
	pool := integrationPool(t)
	ctx := t.Context()
	tenant, workspace, principal := integrationUUID(t), integrationUUID(t), integrationUUID(t)
	externalUser := "external-" + integrationUUID(t)
	if _, err := pool.Exec(ctx, "INSERT INTO ch.identity_bindings (tenant_id,channel,external_user_id,principal_id,bound_by,bound_at) VALUES ($1::uuid,'test-channel',$2,$3::uuid,$3::uuid,now())", tenant, externalUser, principal); err != nil {
		t.Fatal(err)
	}
	auth, err := NewInternalRPCAuth([]byte(strings.Repeat("i", 32)))
	if err != nil {
		t.Fatal(err)
	}
	ingress, err := NewChannelIngressService(pool, auth)
	if err != nil {
		t.Fatal(err)
	}
	ec := execctx.ExecContext{TenantID: tenant, WorkspaceID: workspace, Principal: execctx.Principal{ID: "channel-adapter", Kind: execctx.PrincipalService}, TraceID: "channel-ingress-it", PolicyVer: "policy-1", DataClass: execctx.DataClassInternal, Deadline: time.Now().Add(2 * time.Minute)}
	callCtx := execctx.MustInject(ctx, ec)
	event := &eventsv1.ChannelEvent{EventId: integrationUUID(t), Channel: "test-channel", ExternalEventId: "platform-" + integrationUUID(t), TenantId: tenant, WorkspaceId: workspace, OccurredAtUnixMs: time.Now().UnixMilli(), Sender: &eventsv1.Sender{ExternalUserId: externalUser, PrincipalId: integrationUUID(t), Mapped: true}, Body: &eventsv1.ChannelEvent_Message{Message: &eventsv1.Message{ConversationId: "conversation", ConversationKind: "direct", MessageId: "message", Text: "hello"}}}
	eventJSON, err := protojson.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	req := &triggerv1.AcceptChannelEventRequest{TenantId: tenant, EventJson: eventJSON}
	method := triggerv1.WorkflowTriggerService_AcceptChannelEvent_FullMethodName
	incoming := signedInternalRequest(callCtx, t, auth, method, req)
	first, err := ingress.AcceptChannelEvent(incoming, req)
	if err != nil {
		t.Fatal(err)
	}
	if first.Duplicate {
		t.Fatal("first accepted event reported as duplicate")
	}
	second, err := ingress.AcceptChannelEvent(incoming, req)
	if err != nil {
		t.Fatal(err)
	}
	if !second.Duplicate {
		t.Fatal("duplicate event was not deduplicated")
	}
	var principalID string
	if err := pool.QueryRow(ctx, "SELECT payload->'sender'->>'principalId' FROM ch.trigger_outbox WHERE tenant_id=$1::uuid AND event_id=$2::uuid", tenant, event.EventId).Scan(&principalID); err != nil {
		t.Fatal(err)
	}
	if principalID != principal {
		t.Fatalf("outbox retained untrusted identity %q", principalID)
	}
}

// Simulate a committed receiver response being lost on the return path.
type lostChannelResponseClient struct {
	service *ChannelTriggerService
	calls   int
	result  *triggerv1.TriggerChannelEventResponse
}

func (c *lostChannelResponseClient) TriggerChannelEvent(ctx context.Context, req *triggerv1.TriggerChannelEventRequest, _ ...grpc.CallOption) (*triggerv1.TriggerChannelEventResponse, error) {
	md, _ := metadata.FromOutgoingContext(ctx)
	result, err := c.service.TriggerChannelEvent(metadata.NewIncomingContext(ctx, md.Copy()), req)
	if err != nil {
		return nil, err
	}
	c.calls++
	c.result = result
	if c.calls == 1 {
		return nil, status.Error(codes.Unavailable, "response dropped after commit")
	}
	return result, nil
}
