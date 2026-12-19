//go:build deno_integration

package platform

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kalandramo/lantai/internal/channel/feishu"
	eventsv1 "github.com/kalandramo/lantai/internal/channel/gateway/eventsv1"
	"github.com/kalandramo/lantai/internal/execctx"
	triggerv1 "github.com/kalandramo/lantai/internal/platform/triggerv1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
)

func TestDenoFeishuIngressSignsAndSerializesGoChannelEvent(t *testing.T) {
	deno, err := exec.LookPath("deno")
	if err != nil {
		t.Fatal("deno is required for Feishu ingress protocol acceptance")
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	key := strings.Repeat("k", 32)
	auth, err := NewInternalRPCAuth([]byte(key))
	if err != nil {
		t.Fatal(err)
	}
	probe := &feishuIngressProbe{auth: auth, received: make(chan *eventsv1.ChannelEvent, 1)}
	server := grpc.NewServer()
	triggerv1.RegisterWorkflowTriggerServiceServer(server, probe)
	serveDone := make(chan error, 1)
	go func() { serveDone <- server.Serve(listener) }()
	t.Cleanup(func() {
		server.Stop()
		_ = listener.Close()
		<-serveDone
	})

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	args := []string{
		"run", "--cached-only", "--no-prompt",
		"--config=" + filepath.Join(root, "sdk/typescript/deno.json"),
		"--allow-env=GRPC_NODE_VERBOSITY,GRPC_VERBOSITY,GRPC_NODE_TRACE,GRPC_TRACE,GRPC_SSL_CIPHER_SUITES,GRPC_DEFAULT_SSL_ROOTS_FILE_PATH,GRPC_EXPERIMENTAL_ENABLE_OUTLIER_DETECTION,GRPC_NODE_USE_ALTERNATIVE_RESOLVER,grpc_proxy,https_proxy,http_proxy,no_grpc_proxy,no_proxy,LANTAI_TEST_FEISHU_HMAC_KEY,LANTAI_TEST_FEISHU_TARGET",
		"--allow-net=" + listener.Addr().String(),
		"--allow-read=" + filepath.Join(root, "proto/platform/v1/trigger.proto"),
		filepath.Join(root, "sdk/typescript/channel/feishu/ingress_probe.ts"),
	}
	cmd := exec.CommandContext(ctx, deno, args...)
	cmd.Dir = root
	cmd.Env = append(denoIntegrationEnv(), "LANTAI_TEST_FEISHU_HMAC_KEY="+key, "LANTAI_TEST_FEISHU_TARGET="+listener.Addr().String())
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("Deno ingress RPC failed: %v\n%s", err, output)
	}
	select {
	case event := <-probe.received:
		if event.EventId != "123e4567-e89b-12d3-a456-426614174002" || event.GetMessage() == nil || event.GetMessage().MessageId != "om_message" || !event.GetMessage().MentionsBot {
			t.Fatalf("unexpected Go-decoded channel event: %+v", event)
		}
	case <-time.After(time.Second):
		t.Fatal("Go gRPC service did not receive the Feishu event")
	}
}

type feishuIngressProbe struct {
	triggerv1.UnimplementedWorkflowTriggerServiceServer
	auth     *InternalRPCAuth
	received chan *eventsv1.ChannelEvent
}

func (p *feishuIngressProbe) AcceptChannelEvent(ctx context.Context, req *triggerv1.AcceptChannelEventRequest) (*triggerv1.AcceptChannelEventResponse, error) {
	ctx, err := p.auth.RestoreIncoming(ctx, triggerv1.WorkflowTriggerService_AcceptChannelEvent_FullMethodName, req)
	if err != nil {
		return nil, status.Error(codes.Unauthenticated, ErrInvalidInternalAuth.Error())
	}
	ec, err := execctx.FromContext(ctx)
	if err != nil || req.GetTenantId() != ec.TenantID {
		return nil, status.Error(codes.InvalidArgument, "signed execution context does not match request tenant")
	}
	event := new(eventsv1.ChannelEvent)
	if err := protojson.Unmarshal(req.GetEventJson(), event); err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "decode channel event: %v", err)
	}
	if event.TenantId != ec.TenantID || event.WorkspaceId != ec.WorkspaceID {
		return nil, status.Error(codes.InvalidArgument, "signed execution context does not match event scope")
	}
	p.received <- event
	return &triggerv1.AcceptChannelEventResponse{}, nil
}

func denoIntegrationEnv() []string {
	var env []string
	for _, name := range []string{"PATH", "HOME", "DENO_DIR", "TMPDIR", "LANG"} {
		if value, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+value)
		}
	}
	return append(env, "NO_COLOR=1", "DENO_NO_UPDATE_CHECK=1")
}
func TestDenoFeishuWebhookHostProxiesVerifiedEventToGoIngress(t *testing.T) {
	deno, err := exec.LookPath("deno")
	if err != nil {
		t.Fatal("deno is required for Feishu webhook acceptance")
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	key := strings.Repeat("w", 32)
	auth, err := NewInternalRPCAuth([]byte(key))
	if err != nil {
		t.Fatal(err)
	}
	probe := &feishuIngressProbe{auth: auth, received: make(chan *eventsv1.ChannelEvent, 1)}
	server := grpc.NewServer()
	triggerv1.RegisterWorkflowTriggerServiceServer(server, probe)
	serveDone := make(chan error, 1)
	go func() { serveDone <- server.Serve(listener) }()
	t.Cleanup(func() {
		server.Stop()
		_ = listener.Close()
		<-serveDone
	})

	t.Setenv("LANTAI_FEISHU_TRANSPORT", "webhook")
	t.Setenv("LANTAI_TENANT_ID", "123e4567-e89b-12d3-a456-426614174000")
	t.Setenv("LANTAI_WORKSPACE_ID", "123e4567-e89b-12d3-a456-426614174001")
	t.Setenv("LANTAI_FEISHU_TENANT_KEY", "feishu-tenant")
	t.Setenv("LANTAI_FEISHU_APP_ID", "cli_0123456789abcdef")
	t.Setenv("LANTAI_FEISHU_APP_SECRET", "test-app-secret")
	t.Setenv("LANTAI_INTERNAL_RPC_HMAC_KEY", key)
	t.Setenv("LANTAI_CHANNEL_GATEWAY_ADDR", listener.Addr().String())
	t.Setenv("LANTAI_FEISHU_BOT_OPEN_ID", "ou_bot")
	t.Setenv("LANTAI_FEISHU_VERIFICATION_TOKEN", "verification-token")
	t.Setenv("LANTAI_FEISHU_TRIGGER_KEYWORDS", "")

	proxy := feishu.NewWebhookProxy()
	component := NewFeishuLongConnectionComponent(FeishuLongConnectionConfig{
		DenoPath:     deno,
		RootDir:      root,
		WebhookProxy: proxy,
	})
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if err := component.Start(ctx); err != nil {
		t.Fatalf("start Deno webhook host: %v", err)
	}
	defer func() { _ = component.Dispose(context.Background()) }()

	contentJSON, err := json.Marshal(map[string]string{"text": "hello"})
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]any{
		"schema": "2.0",
		"header": map[string]any{
			"event_id": "evt-webhook-1", "event_type": "im.message.receive_v1",
			"tenant_key": "feishu-tenant", "token": "verification-token",
			"app_id": "cli_0123456789abcdef", "create_time": "1710000000",
		},
		"event": map[string]any{
			"sender": map[string]any{"sender_id": map[string]any{"open_id": "ou_user"}},
			"message": map[string]any{
				"message_id": "om_webhook", "chat_id": "oc_chat",
				"chat_type": "p2p", "message_type": "text",
				"content": string(contentJSON),
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	payload := strings.NewReader(string(body))
	request := httptest.NewRequest(http.MethodPost, "http://channel-gateway"+feishu.WebhookPath, payload)
	recorder := httptest.NewRecorder()
	proxy.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("webhook response = %d %s", recorder.Code, recorder.Body.String())
	}
	select {
	case event := <-probe.received:
		if event.ExternalEventId != "evt-webhook-1" || event.GetMessage() == nil || event.GetMessage().MessageId != "om_webhook" {
			t.Fatalf("unexpected webhook event: %+v", event)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Go gRPC service did not receive the proxied Feishu webhook event")
	}
}
