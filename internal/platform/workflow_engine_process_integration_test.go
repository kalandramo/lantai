//go:build integration && workflow_engine_process

package platform

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kalandramo/lantai/internal/channel/gateway/eventsv1"
	"github.com/kalandramo/lantai/internal/execctx"
	triggerv1 "github.com/kalandramo/lantai/internal/platform/triggerv1"
	"github.com/nats-io/nats.go/jetstream"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/encoding/protojson"
)

// TestWorkflowEngineProcessMixedRuntime starts the Bald workflow-engine binary,
// drives its Trigger gRPC surface, and verifies mixed backend binding plus
// recovery after the whole process is restarted.
func TestWorkflowEngineProcessMixedRuntime(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	pool := integrationPool(t)
	js := integrationJetStream(t)
	streamName := "workflow"
	_, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: streamName, Subjects: []string{"workflow.>"}, Storage: jetstream.FileStorage, Duplicates: 30 * time.Minute})
	if err != nil {
		_, err = js.Stream(ctx, streamName)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = js.DeleteStream(context.Background(), streamName) })
	if os.Getenv("LANTAI_TEMPORAL_HOST_PORT") == "" {
		t.Fatal("LANTAI_TEMPORAL_HOST_PORT is required")
	}
	root := repositoryRoot(t)
	bin := filepath.Join(t.TempDir(), "lantai-workflow-engine")
	build := exec.CommandContext(ctx, "go", "build", "-o", bin, "./cmd/lantai-workflow-engine")
	build.Dir = root
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build workflow-engine: %v\n%s", err, output)
	}
	port := freeTCPPort(t)
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	key := strings.Repeat("p", 32)
	env := processEnvironment()
	env = append(env,
		"LANTAI_DB_DSN="+os.Getenv("LANTAI_TEST_DB_DSN"),
		"LANTAI_NATS_URL="+os.Getenv("LANTAI_TEST_NATS_URL"),
		"LANTAI_TEMPORAL_HOST_PORT="+os.Getenv("LANTAI_TEMPORAL_HOST_PORT"),
		"LANTAI_TEMPORAL_NAMESPACE="+envOr("LANTAI_TEMPORAL_NAMESPACE", "default"),
		"LANTAI_TEMPORAL_TASK_QUEUE=lantai-process-acceptance",
		"WORKFLOW_ENGINE_BACKEND=mixed",
		"WORKFLOW_ENGINE_DEFAULT_BACKEND=postgres",
		"WORKFLOW_ENGINE_ACCEPTANCE_BROKER=unavailable",
		"LANTAI_INTERNAL_RPC_HMAC_KEY="+key,
		"LANTAI_SERVER_GRPC_ADDR="+addr,
	)
	start := func() *exec.Cmd {
		cmd := exec.CommandContext(ctx, bin)
		cmd.Dir = root
		cmd.Env = env
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatalf("start workflow-engine: %v", err)
		}
		waitTCP(t, addr, 30*time.Second)
		return cmd
	}
	process := start()
	stop := func() {
		if process == nil || process.Process == nil {
			return
		}
		_ = process.Process.Signal(os.Interrupt)
		done := make(chan error, 1)
		go func() { done <- process.Wait() }()
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			_ = process.Process.Kill()
			<-done
		}
		process = nil
	}
	t.Cleanup(stop)

	tenant, workspace := uuid.NewString(), uuid.NewString()
	if _, err := pool.Exec(ctx, "INSERT INTO cp.tenants (tenant_id,name,status,created_at) VALUES ($1,'workflow-engine-process','active',now())", tenant); err != nil {
		t.Fatal(err)
	}
	seedChannelFlow(t, pool, tenant, workspace, "process-end", false)
	clientConn, err := grpc.DialContext(ctx, addr, grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithBlock())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = clientConn.Close() })
	client := triggerv1.NewWorkflowTriggerServiceClient(clientConn)
	auth, err := NewInternalRPCAuth([]byte(key))
	if err != nil {
		t.Fatal(err)
	}
	event := processChannelEvent(tenant, workspace, "process-end-channel")
	resp := triggerProcessEvent(t, ctx, auth, client, tenant, workspace, event)
	if len(resp.RunIds) != 2 || resp.Duplicate {
		t.Fatalf("first process Trigger response = %+v", resp)
	}
	duplicate := triggerProcessEvent(t, ctx, auth, client, tenant, workspace, event)
	if !duplicate.Duplicate || len(duplicate.RunIds) != len(resp.RunIds) || duplicate.RunIds[0] != resp.RunIds[0] || duplicate.RunIds[1] != resp.RunIds[1] {
		t.Fatalf("duplicate process Trigger response = %+v first=%+v", duplicate, resp)
	}
	waitForProcessRuns(t, pool, ctx, tenant, resp.RunIds, "Succeeded", 60*time.Second)
	assertProcessBackends(t, pool, ctx, tenant, resp.RunIds)

	seedChannelFlow(t, pool, tenant, workspace, "process-wait", true)
	waitEvent := processChannelEvent(tenant, workspace, "process-wait-channel")
	waitEvent.EventId = uuid.NewString()
	waitEvent.ExternalEventId = "external-" + uuid.NewString()
	waitResp := triggerProcessEvent(t, ctx, auth, client, tenant, workspace, waitEvent)
	if len(waitResp.RunIds) != 2 {
		t.Fatalf("wait process Trigger response = %+v", waitResp)
	}
	// Stop the actual Bald process while both backend-owned Runs are waiting.
	stop()
	process = start()
	waitForProcessRuns(t, pool, ctx, tenant, waitResp.RunIds, "Succeeded", 60*time.Second)
	assertProcessBackends(t, pool, ctx, tenant, waitResp.RunIds)
}

func processEnvironment() []string {
	result := make([]string, 0, len(os.Environ()))
	for _, item := range os.Environ() {
		if strings.HasPrefix(item, "LANTAI_TEST_") || strings.HasPrefix(item, "LANTAI_MIXED_") {
			continue
		}
		result = append(result, item)
	}
	return result
}

func repositoryRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

func envOr(name, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(name)); value != "" {
		return value
	}
	return fallback
}

func freeTCPPort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port
}

func waitTCP(t *testing.T, addr string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", addr, time.Second)
		if err == nil {
			_ = conn.Close()
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("TCP readiness deadline exceeded for %s", addr)
}

func seedChannelFlow(t *testing.T, pool *pgxpool.Pool, tenant, workspace, name string, wait bool) []string {
	t.Helper()
	appID, flowID := uuid.NewString(), uuid.NewString()
	definition := processFlowDefinition(t, name, wait)
	hash := sha256.Sum256(definition)
	ctx := t.Context()
	if _, err := pool.Exec(ctx, "INSERT INTO cp.apps (tenant_id,app_id,workspace_id,name,created_at) VALUES ($1,$2,$3,$4,now())", tenant, appID, workspace, name); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "INSERT INTO cp.flows (tenant_id,flow_id,workspace_id,name,created_at) VALUES ($1,$2,$3,$4,now())", tenant, flowID, workspace, name); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "INSERT INTO cp.flow_versions (tenant_id,flow_id,version,definition,content_hash,published_by,published_at) VALUES ($1,$2,1,$3,$4,$5,now())", tenant, flowID, definition, hash[:], uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	triggerIDs := []string{uuid.NewString(), uuid.NewString()}
	for index, backend := range []string{"postgres", "temporal"} {
		config := fmt.Sprintf(`{"execution_backend":"%s"}`, backend)
		if _, err := pool.Exec(ctx, "INSERT INTO cp.triggers (tenant_id,trigger_id,app_id,type,flow_id,flow_version,config,enabled) VALUES ($1,$2,$3,'channel.message',$4,1,$5::jsonb,true)", tenant, triggerIDs[index], appID, flowID, config); err != nil {
			t.Fatal(err)
		}
	}
	return triggerIDs
}

func processFlowDefinition(t *testing.T, name string, wait bool) []byte {
	t.Helper()
	nodes := []any{map[string]any{"id": "done", "type": "end"}}
	start := "done"
	if wait {
		start = "wait"
		nodes = []any{map[string]any{"id": "wait", "type": "wait", "for": "8s", "next": "done"}, nodes[0]}
	}
	definition, err := json.Marshal(map[string]any{
		"apiVersion": "flow/v1", "kind": "Flow",
		"metadata": map[string]any{"name": name, "version": 1},
		"triggers": []any{map[string]any{"id": "incoming", "type": "channel.message", "channel": "process-" + strings.TrimPrefix(name, "process-") + "-channel", "when": "trigger.message.mentions_bot == true", "start": start}},
		"nodes":    nodes,
	})
	if err != nil {
		t.Fatal(err)
	}
	return definition
}

func processChannelEvent(tenant, workspace, channel string) *eventsv1.ChannelEvent {
	return &eventsv1.ChannelEvent{EventId: uuid.NewString(), Channel: channel, ExternalEventId: "external-" + uuid.NewString(), TenantId: tenant, WorkspaceId: workspace, OccurredAtUnixMs: time.Now().UnixMilli(), Sender: &eventsv1.Sender{ExternalUserId: "process-user", PrincipalId: uuid.NewString(), Mapped: true}, Body: &eventsv1.ChannelEvent_Message{Message: &eventsv1.Message{ConversationId: "process-conversation", ConversationKind: "direct", MessageId: uuid.NewString(), MentionsBot: true, Text: "process acceptance"}}}
}

func triggerProcessEvent(t *testing.T, ctx context.Context, auth *InternalRPCAuth, client triggerv1.WorkflowTriggerServiceClient, tenant, workspace string, event *eventsv1.ChannelEvent) *triggerv1.TriggerChannelEventResponse {
	t.Helper()
	payload, err := protojson.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	ec := execctx.ExecContext{TenantID: tenant, WorkspaceID: workspace, Principal: execctx.Principal{ID: uuid.NewString(), Kind: execctx.PrincipalService}, TraceID: event.EventId, PolicyVer: "process-acceptance", DataClass: execctx.DataClassInternal, Budget: execctx.BudgetLease{RemainingCalls: 4}, Deadline: time.Now().Add(2 * time.Minute)}
	callCtx := execctx.MustInject(ctx, ec)
	req := &triggerv1.TriggerChannelEventRequest{TenantId: tenant, EventId: event.EventId, PayloadJson: payload}
	signed, err := auth.AttachOutgoing(callCtx, triggerv1.WorkflowTriggerService_TriggerChannelEvent_FullMethodName, req)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.TriggerChannelEvent(signed, req)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

func waitForProcessRuns(t *testing.T, pool *pgxpool.Pool, ctx context.Context, tenant string, runIDs []string, state string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		var count int
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM wf.runs WHERE tenant_id=$1::uuid AND run_id = ANY($2::uuid[]) AND state=$3", tenant, runIDs, state).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count == len(runIDs) {
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatalf("Runs did not reach %s: %v", state, runIDs)
}

func assertProcessBackends(t *testing.T, pool *pgxpool.Pool, ctx context.Context, tenant string, runIDs []string) {
	t.Helper()
	var postgres, temporal int
	if err := pool.QueryRow(ctx, "SELECT count(*) FILTER (WHERE execution_backend='postgres'), count(*) FILTER (WHERE execution_backend='temporal') FROM wf.run_backends WHERE tenant_id=$1::uuid AND run_id = ANY($2::uuid[])", tenant, runIDs).Scan(&postgres, &temporal); err != nil {
		t.Fatal(err)
	}
	if postgres != 1 || temporal != 1 {
		t.Fatalf("backend bindings postgres=%d temporal=%d for %v", postgres, temporal, runIDs)
	}
}
