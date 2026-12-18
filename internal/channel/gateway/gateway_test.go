package gateway

import (
	"context"
	"errors"
	"testing"
	"time"

	eventsv1 "github.com/kalandramo/lantai/internal/channel/gateway/eventsv1"
	"github.com/kalandramo/lantai/internal/execctx"
)

type identityResolverFunc func(context.Context, string, string) (string, bool, error)

func (f identityResolverFunc) ResolveIdentity(ctx context.Context, channel, user string) (string, bool, error) {
	return f(ctx, channel, user)
}

type eventStoreFunc func(context.Context, *eventsv1.ChannelEvent) (bool, error)

func (f eventStoreFunc) PersistAndEnqueue(ctx context.Context, event *eventsv1.ChannelEvent) (bool, error) {
	return f(ctx, event)
}

func TestAcceptUsesTenantBindingInsteadOfSenderClaims(t *testing.T) {
	const tenant = "11111111-1111-4111-8111-111111111111"
	const workspace = "22222222-2222-4222-8222-222222222222"
	const principal = "33333333-3333-4333-8333-333333333333"
	ctx := execctx.MustInject(context.Background(), execctx.ExecContext{TenantID: tenant, WorkspaceID: workspace, Principal: execctx.Principal{ID: principal, Kind: execctx.PrincipalService}, RunID: "44444444-4444-4444-8444-444444444444", TraceID: "trace", PolicyVer: "v1", DataClass: execctx.DataClassInternal, Deadline: time.Now().Add(time.Minute)})
	var stored *eventsv1.ChannelEvent
	g, err := New(identityResolverFunc(func(_ context.Context, channel, user string) (string, bool, error) {
		if channel != "chat" || user != "external" {
			t.Fatalf("unexpected identity lookup: %s %s", channel, user)
		}
		return principal, true, nil
	}), eventStoreFunc(func(_ context.Context, event *eventsv1.ChannelEvent) (bool, error) { stored = event; return true, nil }))
	if err != nil {
		t.Fatal(err)
	}
	input := &eventsv1.ChannelEvent{EventId: "55555555-5555-4555-8555-555555555555", Channel: "chat", ExternalEventId: "ext-event", TenantId: tenant, WorkspaceId: workspace, OccurredAtUnixMs: time.Now().UnixMilli(), Sender: &eventsv1.Sender{ExternalUserId: "external", PrincipalId: "99999999-9999-4999-8999-999999999999", Mapped: true}, Body: &eventsv1.ChannelEvent_Message{Message: &eventsv1.Message{ConversationId: "c", ConversationKind: "direct", MessageId: "m"}}}
	duplicate, err := g.Accept(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if duplicate {
		t.Fatal("first event reported as duplicate")
	}
	if stored == input {
		t.Fatal("Gateway passed caller-owned event to store")
	}
	if stored.Sender.PrincipalId != principal || !stored.Sender.Mapped {
		t.Fatalf("untrusted identity claims retained: %+v", stored.Sender)
	}
	if input.Sender.PrincipalId == principal {
		t.Fatal("Gateway mutated caller event")
	}
}

func TestAcceptRejectsTenantMismatchBeforeLookup(t *testing.T) {
	ctx := execctx.MustInject(context.Background(), execctx.ExecContext{TenantID: "11111111-1111-4111-8111-111111111111", WorkspaceID: "22222222-2222-4222-8222-222222222222", Principal: execctx.Principal{ID: "33333333-3333-4333-8333-333333333333", Kind: execctx.PrincipalService}, RunID: "44444444-4444-4444-8444-444444444444", TraceID: "trace", PolicyVer: "v1", DataClass: execctx.DataClassInternal, Deadline: time.Now().Add(time.Minute)})
	called := false
	g, err := New(identityResolverFunc(func(context.Context, string, string) (string, bool, error) { called = true; return "", false, nil }), eventStoreFunc(func(context.Context, *eventsv1.ChannelEvent) (bool, error) {
		t.Fatal("store called for invalid tenant")
		return false, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	event := &eventsv1.ChannelEvent{EventId: "55555555-5555-4555-8555-555555555555", Channel: "chat", ExternalEventId: "ext-event", TenantId: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", WorkspaceId: "22222222-2222-4222-8222-222222222222", OccurredAtUnixMs: time.Now().UnixMilli(), Sender: &eventsv1.Sender{ExternalUserId: "external"}, Body: &eventsv1.ChannelEvent_Message{Message: &eventsv1.Message{ConversationId: "c", ConversationKind: "direct", MessageId: "m"}}}
	if _, err := g.Accept(ctx, event); !errors.Is(err, ErrInvalidEvent) {
		t.Fatalf("expected invalid event, got %v", err)
	}
	if called {
		t.Fatal("identity lookup called before tenant validation")
	}
}

func TestAcceptDoesNotRetryStoreFailureAsSuccess(t *testing.T) {
	ctx := execctx.MustInject(context.Background(), execctx.ExecContext{TenantID: "11111111-1111-4111-8111-111111111111", WorkspaceID: "22222222-2222-4222-8222-222222222222", Principal: execctx.Principal{ID: "33333333-3333-4333-8333-333333333333", Kind: execctx.PrincipalService}, RunID: "44444444-4444-4444-8444-444444444444", TraceID: "trace", PolicyVer: "v1", DataClass: execctx.DataClassInternal, Deadline: time.Now().Add(time.Minute)})
	want := errors.New("db unavailable")
	g, err := New(identityResolverFunc(func(context.Context, string, string) (string, bool, error) { return "", false, nil }), eventStoreFunc(func(context.Context, *eventsv1.ChannelEvent) (bool, error) { return false, want }))
	if err != nil {
		t.Fatal(err)
	}
	event := &eventsv1.ChannelEvent{EventId: "55555555-5555-4555-8555-555555555555", Channel: "chat", ExternalEventId: "ext-event", TenantId: "11111111-1111-4111-8111-111111111111", WorkspaceId: "22222222-2222-4222-8222-222222222222", OccurredAtUnixMs: time.Now().UnixMilli(), Sender: &eventsv1.Sender{ExternalUserId: "external"}, Body: &eventsv1.ChannelEvent_Message{Message: &eventsv1.Message{ConversationId: "c", ConversationKind: "direct", MessageId: "m"}}}
	if duplicate, err := g.Accept(ctx, event); duplicate || !errors.Is(err, want) {
		t.Fatalf("got duplicate=%v err=%v", duplicate, err)
	}
}
