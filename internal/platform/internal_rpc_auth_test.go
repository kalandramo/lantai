package platform

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/kalandramo/lantai/internal/execctx"
	triggerv1 "github.com/kalandramo/lantai/internal/platform/triggerv1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"
)

func signedInternalRequest(ctx context.Context, t *testing.T, auth *InternalRPCAuth, method string, req proto.Message) context.Context {
	t.Helper()
	outgoing, err := auth.AttachOutgoing(ctx, method, req)
	if err != nil {
		t.Fatal(err)
	}
	md, ok := metadata.FromOutgoingContext(outgoing)
	if !ok {
		t.Fatal("missing outgoing authentication")
	}
	return metadata.NewIncomingContext(ctx, md.Copy())
}

func TestInternalRPCAuthBindsIdentityRequestAndExpiry(t *testing.T) {
	now := time.Now().UTC()
	auth, err := NewInternalRPCAuth([]byte(strings.Repeat("a", 32)))
	if err != nil {
		t.Fatal(err)
	}
	auth.now = func() time.Time { return now }
	ec := execctx.ExecContext{TenantID: "tenant-a", WorkspaceID: "workspace-a", Principal: execctx.Principal{ID: "channel-worker", Kind: execctx.PrincipalService}, TraceID: "trace-a", PolicyVer: "policy-v1", DataClass: execctx.DataClassInternal, Budget: execctx.BudgetLease{RemainingCalls: 4}, Deadline: now.Add(2 * time.Minute)}
	ctx := execctx.MustInject(t.Context(), ec)
	req := &triggerv1.TriggerChannelEventRequest{TenantId: ec.TenantID, EventId: "event-a", PayloadJson: []byte("original payload")}
	method := triggerv1.WorkflowTriggerService_TriggerChannelEvent_FullMethodName
	incoming := signedInternalRequest(ctx, t, auth, method, req)
	restored, err := auth.RestoreIncoming(incoming, method, req)
	if err != nil {
		t.Fatal(err)
	}
	got, err := execctx.FromContext(restored)
	if err != nil || !reflect.DeepEqual(got, ec) {
		t.Fatalf("restored context=%+v, err=%v", got, err)
	}
	changed := proto.Clone(req).(*triggerv1.TriggerChannelEventRequest)
	changed.PayloadJson = []byte("altered payload")
	if _, err := auth.RestoreIncoming(incoming, method, changed); !errors.Is(err, ErrInvalidInternalAuth) {
		t.Fatalf("changed payload accepted: %v", err)
	}
	changed = proto.Clone(req).(*triggerv1.TriggerChannelEventRequest)
	changed.TenantId = "tenant-b"
	if _, err := auth.RestoreIncoming(incoming, method, changed); !errors.Is(err, ErrInvalidInternalAuth) {
		t.Fatalf("changed tenant accepted: %v", err)
	}
	if _, err := auth.RestoreIncoming(ctx, method, req); !errors.Is(err, ErrInvalidInternalAuth) {
		t.Fatalf("unsigned context accepted: %v", err)
	}
	md, _ := metadata.FromIncomingContext(incoming)
	token := md.Get(internalAuthMetadataKey)[0]
	for _, values := range [][]string{{token, token}, {"invalid" + token}, {strings.Repeat("x", internalAuthMaxBytes*2+1)}} {
		bad := metadata.NewIncomingContext(ctx, metadata.MD{internalAuthMetadataKey: values})
		if _, err := auth.RestoreIncoming(bad, method, req); !errors.Is(err, ErrInvalidInternalAuth) {
			t.Fatalf("invalid metadata accepted: %v", err)
		}
	}
	otherKey, err := NewInternalRPCAuth([]byte(strings.Repeat("b", 32)))
	if err != nil {
		t.Fatal(err)
	}
	otherKey.now = auth.now
	if _, err := otherKey.RestoreIncoming(incoming, method, req); !errors.Is(err, ErrInvalidInternalAuth) {
		t.Fatalf("wrong key accepted: %v", err)
	}
	now = now.Add(internalAuthMaxTTL)
	if _, err := auth.RestoreIncoming(incoming, method, req); !errors.Is(err, ErrInvalidInternalAuth) {
		t.Fatalf("expired credential accepted: %v", err)
	}
	ec.RunID = "run-a"
	if _, err := auth.AttachOutgoing(execctx.MustInject(ctx, ec), method, req); !errors.Is(err, ErrInvalidInternalAuth) {
		t.Fatalf("Run scope accepted: %v", err)
	}
	if _, err := NewInternalRPCAuth([]byte("short")); err == nil {
		t.Fatal("short key accepted")
	}
}
