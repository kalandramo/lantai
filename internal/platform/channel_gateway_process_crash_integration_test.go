//go:build integration

package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	eventsv1 "github.com/kalandramo/lantai/internal/channel/gateway/eventsv1"
	"github.com/kalandramo/lantai/internal/execctx"
	triggerv1 "github.com/kalandramo/lantai/internal/platform/triggerv1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// TestChannelGatewayProcessCrashTakesOverCommittedOutbox starts the real Bald
// channel-gateway executable twice. The first process dies after Workflow Trigger
// commits but before it can mark the outbox row delivered; the replacement must
// reclaim the expired lease and deduplicate the Trigger receipt.
func TestChannelGatewayProcessCrashTakesOverCommittedOutbox(t *testing.T) {
	pool := integrationPool(t)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()

	tenant, workspace, principal := integrationUUID(t), integrationUUID(t), integrationUUID(t)
	appID, flowID, triggerID := integrationUUID(t), integrationUUID(t), integrationUUID(t)
	if _, err := pool.Exec(ctx, `INSERT INTO cp.tenants
		(tenant_id,name,status,scheduler_weight,created_at)
		VALUES ($1::uuid,'channel-process-crash-it','active',1,now())`, tenant); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if _, err := pool.Exec(cleanup, `UPDATE cp.tenants SET status='suspended' WHERE tenant_id=$1::uuid`, tenant); err != nil {
			t.Errorf("suspend process-crash test tenant: %v", err)
		}
	})
	definition, err := json.Marshal(map[string]any{
		"apiVersion": "flow/v1", "kind": "Flow", "metadata": map[string]any{"name": "gateway-crash-flow", "version": 1},
		"triggers": []any{map[string]any{"id": "incoming", "type": "channel.message", "channel": "test-channel", "when": "trigger.message.mentions_bot == true", "start": "done"}},
		"nodes":    []any{map[string]any{"id": "done", "type": "end"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO cp.apps (tenant_id,app_id,workspace_id,name,created_at) VALUES ($1::uuid,$2::uuid,$3::uuid,'gateway-crash-it',now())`, []any{tenant, appID, workspace}},
		{`INSERT INTO cp.flows (tenant_id,flow_id,workspace_id,name,created_at) VALUES ($1::uuid,$2::uuid,$3::uuid,'gateway-crash-flow',now())`, []any{tenant, flowID, workspace}},
		{`INSERT INTO cp.flow_versions (tenant_id,flow_id,version,definition,content_hash,published_by,published_at) VALUES ($1::uuid,$2::uuid,1,$3,$4,$5,now())`, []any{tenant, flowID, definition, []byte{1}, integrationUUID(t)}},
		{`INSERT INTO cp.triggers (tenant_id,trigger_id,app_id,type,flow_id,flow_version,config,enabled) VALUES ($1::uuid,$2::uuid,$3::uuid,'channel.message',$4::uuid,1,'{}'::jsonb,true)`, []any{tenant, triggerID, appID, flowID}},
	} {
		if _, err := pool.Exec(ctx, statement.query, statement.args...); err != nil {
			t.Fatal(err)
		}
	}

	key := []byte(strings.Repeat("k", 32))
	auth, err := NewInternalRPCAuth(key)
	if err != nil {
		t.Fatal(err)
	}
	triggerService, err := NewChannelTriggerService(pool, auth)
	if err != nil {
		t.Fatal(err)
	}
	rpcListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	rpcServer := grpc.NewServer()
	triggerServer := &gatewayCrashTriggerServer{
		service: triggerService, committed: make(chan *triggerv1.TriggerChannelEventResponse, 1),
		replayed: make(chan *triggerv1.TriggerChannelEventResponse, 1), firstLost: make(chan struct{}),
	}
	triggerv1.RegisterWorkflowTriggerServiceServer(rpcServer, triggerServer)
	serveDone := make(chan error, 1)
	go func() { serveDone <- rpcServer.Serve(rpcListener) }()
	t.Cleanup(func() {
		rpcServer.Stop()
		if err := <-serveDone; err != nil && !errors.Is(err, grpc.ErrServerStopped) {
			t.Errorf("stop fake Workflow Trigger server: %v", err)
		}
	})

	root := lantaiModuleRoot(t)
	binary := buildChannelGatewayTestBinary(t, root)
	httpAddr, grpcAddr := freeTestAddress(t), freeTestAddress(t)
	configPath := writeGatewayTestConfig(t, root, httpAddr, grpcAddr)
	eventID := integrationUUID(t)
	event := &eventsv1.ChannelEvent{
		EventId: eventID, Channel: "test-channel", ExternalEventId: "external-" + integrationUUID(t),
		TenantId: tenant, WorkspaceId: workspace, OccurredAtUnixMs: time.Now().Add(-time.Second).UnixMilli(),
		Sender: &eventsv1.Sender{ExternalUserId: "external-user", PrincipalId: principal, Mapped: true},
		Body:   &eventsv1.ChannelEvent_Message{Message: &eventsv1.Message{ConversationId: "conversation", ConversationKind: "direct", MessageId: "message", MentionsBot: true}},
	}
	store, err := NewChannelEventStore(pool)
	if err != nil {
		t.Fatal(err)
	}
	eventContext := execctx.ExecContext{TenantID: tenant, WorkspaceID: workspace, Principal: execctx.Principal{ID: principal, Kind: execctx.PrincipalUser}, TraceID: "gateway-process-crash-it", PolicyVer: "policy-1", DataClass: execctx.DataClassInternal, Deadline: time.Now().Add(time.Minute)}
	if inserted, err := store.PersistAndEnqueue(execctx.MustInject(ctx, eventContext), event); err != nil || !inserted {
		t.Fatalf("persist test event: inserted=%v err=%v", inserted, err)
	}
	var scheduled bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM cp.tenants WHERE tenant_id=$1::uuid AND status='active')`, tenant).Scan(&scheduled); err != nil {
		t.Fatal(err)
	}
	if !scheduled {
		t.Fatal("process-crash fixture tenant is not active in the scheduler catalog")
	}
	var queued bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ch.trigger_outbox WHERE tenant_id=$1::uuid AND event_id=$2::uuid AND delivered_at IS NULL AND attempts=0)`, tenant, eventID).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if !queued {
		t.Fatal("process-crash fixture event was not queued for delivery")
	}

	env := map[string]string{
		"LANTAI_DB_DSN":                         os.Getenv("LANTAI_TEST_DB_DSN"),
		"LANTAI_INTERNAL_RPC_HMAC_KEY":          string(key),
		"LANTAI_INTERNAL_WORKFLOW_TRIGGER_ADDR": rpcListener.Addr().String(),
		"LANTAI_FEISHU_TRANSPORT":               "",
	}
	first := startChannelGatewayTestProcess(t, binary, configPath, root, env)
	waitForGatewayTestProcess(t, first, httpAddr, grpcAddr)
	var firstResponse *triggerv1.TriggerChannelEventResponse
	select {
	case firstResponse = <-triggerServer.committed:
	case <-first.done:
		t.Fatalf("first gateway exited before Trigger commit: %v\n%s", first.waitErr, first.output.String())
	case <-time.After(20 * time.Second):
		t.Fatalf("first gateway did not deliver event; scheduler/outbox=%s\n%s", gatewayCrashDatabaseState(t, ctx, pool, tenant, eventID), first.output.String())
	}
	if len(firstResponse.RunIds) != 1 || firstResponse.Duplicate {
		t.Fatalf("first Trigger result = %+v, want one new Run", firstResponse)
	}
	var firstOwner string
	var firstAttempt int
	var pending bool
	var leaseUntil time.Time
	if err := pool.QueryRow(ctx, `SELECT lease_owner,attempts,delivered_at IS NULL,lease_until
		FROM ch.trigger_outbox WHERE tenant_id=$1::uuid AND event_id=$2::uuid`, tenant, eventID).Scan(&firstOwner, &firstAttempt, &pending, &leaseUntil); err != nil {
		t.Fatal(err)
	}
	if firstOwner == "" || firstAttempt != 1 || !pending || !leaseUntil.After(time.Now()) {
		t.Fatalf("first process lease owner=%q attempt=%d pending=%v lease_until=%s", firstOwner, firstAttempt, pending, leaseUntil)
	}

	if err := first.cmd.Process.Kill(); err != nil {
		t.Fatalf("kill first gateway process: %v", err)
	}
	select {
	case <-first.done:
	case <-time.After(10 * time.Second):
		t.Fatal("first gateway did not exit after SIGKILL")
	}
	select {
	case <-triggerServer.firstLost:
	case <-time.After(10 * time.Second):
		t.Fatal("Trigger server did not observe the lost gateway connection")
	}
	var stillPending bool
	if err := pool.QueryRow(ctx, `SELECT delivered_at IS NULL FROM ch.trigger_outbox
		WHERE tenant_id=$1::uuid AND event_id=$2::uuid`, tenant, eventID).Scan(&stillPending); err != nil {
		t.Fatal(err)
	}
	if !stillPending {
		t.Fatal("first gateway marked outbox delivered before its Trigger response")
	}
	// Fast-forward the lease deadline instead of waiting the production 30 seconds.
	// The replacement still has to pass the same lease-expiry predicate in PostgreSQL.
	tag, err := pool.Exec(ctx, `UPDATE ch.trigger_outbox SET lease_until=clock_timestamp()-interval '1 second'
		WHERE tenant_id=$1::uuid AND event_id=$2::uuid AND delivered_at IS NULL`, tenant, eventID)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("expire first process lease: rows=%d err=%v", tag.RowsAffected(), err)
	}

	replacement := startChannelGatewayTestProcess(t, binary, configPath, root, env)
	waitForGatewayTestProcess(t, replacement, httpAddr, grpcAddr)
	var replacementResponse *triggerv1.TriggerChannelEventResponse
	select {
	case replacementResponse = <-triggerServer.replayed:
	case <-replacement.done:
		t.Fatalf("replacement gateway exited before retry: %v\n%s", replacement.waitErr, replacement.output.String())
	case <-time.After(20 * time.Second):
		t.Fatalf("replacement gateway did not reclaim event; scheduler/outbox=%s\n%s", gatewayCrashDatabaseState(t, ctx, pool, tenant, eventID), replacement.output.String())
	}
	if !replacementResponse.Duplicate || len(replacementResponse.RunIds) != 1 || replacementResponse.RunIds[0] != firstResponse.RunIds[0] {
		t.Fatalf("replacement Trigger result = %+v, first = %+v", replacementResponse, firstResponse)
	}
	if err := waitForDeliveredChannelOutbox(ctx, pool, tenant, eventID); err != nil {
		t.Fatal(err)
	}
	var attempts int
	var runIDsJSON []byte
	if err := pool.QueryRow(ctx, `SELECT attempts FROM ch.trigger_outbox WHERE tenant_id=$1::uuid AND event_id=$2::uuid`, tenant, eventID).Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT run_ids FROM wf.trigger_inbox WHERE tenant_id=$1::uuid AND event_id=$2::uuid`, tenant, eventID).Scan(&runIDsJSON); err != nil {
		t.Fatal(err)
	}
	var runIDs []string
	if err := json.Unmarshal(runIDsJSON, &runIDs); err != nil {
		t.Fatal(err)
	}
	var runCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM wf.runs WHERE tenant_id=$1::uuid AND run_id=$2::uuid`, tenant, firstResponse.RunIds[0]).Scan(&runCount); err != nil {
		t.Fatal(err)
	}
	if attempts != 2 || len(runIDs) != 1 || runIDs[0] != firstResponse.RunIds[0] || runCount != 1 {
		t.Fatalf("attempts=%d receipt_runs=%v persisted_runs=%d; want one Run after two process attempts", attempts, runIDs, runCount)
	}
}

func gatewayCrashDatabaseState(t *testing.T, ctx context.Context, pool *pgxpool.Pool, tenant, eventID string) string {
	t.Helper()
	var activeTenants int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM cp.tenants WHERE status='active'`).Scan(&activeTenants); err != nil {
		return fmt.Sprintf("read active tenant count: %v", err)
	}
	var attempts int
	var pending bool
	var wait time.Duration
	err := pool.QueryRow(ctx, `SELECT attempts, delivered_at IS NULL, next_attempt_at-clock_timestamp()
		FROM ch.trigger_outbox WHERE tenant_id=$1::uuid AND event_id=$2::uuid`, tenant, eventID).Scan(&attempts, &pending, &wait)
	if err != nil {
		return fmt.Sprintf("active_tenants=%d read outbox: %v", activeTenants, err)
	}
	return fmt.Sprintf("active_tenants=%d attempts=%d pending=%v next_attempt_in=%s", activeTenants, attempts, pending, wait)
}

type gatewayCrashTriggerServer struct {
	triggerv1.UnimplementedWorkflowTriggerServiceServer
	service   *ChannelTriggerService
	calls     atomic.Int32
	committed chan *triggerv1.TriggerChannelEventResponse
	replayed  chan *triggerv1.TriggerChannelEventResponse
	firstLost chan struct{}
}

func (s *gatewayCrashTriggerServer) TriggerChannelEvent(ctx context.Context, request *triggerv1.TriggerChannelEventRequest) (*triggerv1.TriggerChannelEventResponse, error) {
	response, err := s.service.TriggerChannelEvent(ctx, request)
	if err != nil {
		return nil, err
	}
	if s.calls.Add(1) == 1 {
		s.committed <- response
		<-ctx.Done() // Simulate a response lost when the gateway process is killed.
		close(s.firstLost)
		return nil, status.Error(codes.Unavailable, "gateway process died after Trigger commit")
	}
	s.replayed <- response
	return response, nil
}

type synchronizedTestBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *synchronizedTestBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *synchronizedTestBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type channelGatewayTestProcess struct {
	cmd     *exec.Cmd
	done    chan struct{}
	waitErr error
	output  *synchronizedTestBuffer
}

func lantaiModuleRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("locate integration test source")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "../.."))
}

func buildChannelGatewayTestBinary(t *testing.T, root string) string {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "lantai-channel-gateway")
	buildCtx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	command := exec.CommandContext(buildCtx, "go", "build", "-race", "-o", binary, "./cmd/lantai-channel-gateway")
	command.Dir = root
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("build channel-gateway process: %v\n%s", err, output)
	}
	return binary
}

func freeTestAddress(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return address
}

func writeGatewayTestConfig(t *testing.T, root, httpAddr, grpcAddr string) string {
	t.Helper()
	config, err := os.ReadFile(filepath.Join(root, "configs/lantai-channel-gateway.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	content := string(config)
	for _, replacement := range []struct{ old, new string }{{"addr: :8082", "addr: " + httpAddr}, {"addr: :9092", "addr: " + grpcAddr}} {
		if strings.Count(content, replacement.old) != 1 {
			t.Fatalf("expected exactly one %q in channel-gateway config", replacement.old)
		}
		content = strings.Replace(content, replacement.old, replacement.new, 1)
	}
	path := filepath.Join(t.TempDir(), "channel-gateway.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func startChannelGatewayTestProcess(t *testing.T, binary, configPath, root string, overrides map[string]string) *channelGatewayTestProcess {
	t.Helper()
	command := exec.Command(binary, "--config", configPath)
	command.Dir = root
	command.Env = channelGatewayTestEnvironment(overrides)
	output := new(synchronizedTestBuffer)
	command.Stdout, command.Stderr = output, output
	process := &channelGatewayTestProcess{cmd: command, done: make(chan struct{}), output: output}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		process.waitErr = command.Wait()
		close(process.done)
	}()
	t.Cleanup(func() { process.stop(t) })
	return process
}

func channelGatewayTestEnvironment(overrides map[string]string) []string {
	environment := make([]string, 0, len(os.Environ())+len(overrides))
	for _, entry := range os.Environ() {
		key, _, ok := strings.Cut(entry, "=")
		if !ok || strings.HasPrefix(key, "LANTAI_") {
			continue
		}
		environment = append(environment, entry)
	}
	for key, value := range overrides {
		environment = append(environment, key+"="+value)
	}
	return environment
}

func waitForGatewayTestProcess(t *testing.T, process *channelGatewayTestProcess, addresses ...string) {
	t.Helper()
	deadline := time.NewTimer(15 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		ready := true
		for _, address := range addresses {
			connection, err := net.DialTimeout("tcp", address, 100*time.Millisecond)
			if err != nil {
				ready = false
				break
			}
			if err := connection.Close(); err != nil {
				t.Fatal(err)
			}
		}
		if ready {
			return
		}
		select {
		case <-process.done:
			t.Fatalf("channel-gateway exited before becoming ready: %v\n%s", process.waitErr, process.output.String())
		case <-deadline.C:
			t.Fatalf("channel-gateway did not listen on all addresses\n%s", process.output.String())
		case <-ticker.C:
		}
	}
}

func (p *channelGatewayTestProcess) stop(t *testing.T) {
	t.Helper()
	select {
	case <-p.done:
		return
	default:
	}
	if err := p.cmd.Process.Signal(os.Interrupt); err != nil && !errors.Is(err, os.ErrProcessDone) {
		t.Errorf("signal channel-gateway shutdown: %v", err)
		return
	}
	select {
	case <-p.done:
		if p.waitErr != nil {
			t.Errorf("channel-gateway shutdown: %v\n%s", p.waitErr, p.output.String())
		}
	case <-time.After(15 * time.Second):
		if err := p.cmd.Process.Kill(); err != nil {
			t.Errorf("kill stuck channel-gateway: %v", err)
		}
		<-p.done
		t.Errorf("channel-gateway did not stop after interrupt\n%s", p.output.String())
	}
}

func waitForDeliveredChannelOutbox(ctx context.Context, pool *pgxpool.Pool, tenant, eventID string) error {
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		var delivered bool
		err := pool.QueryRow(ctx, `SELECT delivered_at IS NOT NULL FROM ch.trigger_outbox
			WHERE tenant_id=$1::uuid AND event_id=$2::uuid`, tenant, eventID).Scan(&delivered)
		if err != nil {
			return err
		}
		if delivered {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("outbox was not marked delivered: %w", ctx.Err())
		case <-ticker.C:
		}
	}
}
