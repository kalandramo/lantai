//go:build deno_integration

package host

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	pluginv1 "github.com/kalandramo/lantai/internal/plugin/protocol/pluginv1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

func denoHost(t *testing.T, entry string) pluginv1.PluginServiceClient {
	t.Helper()
	deno, err := exec.LookPath("deno")
	if err != nil {
		t.Fatal("deno is required for P0.7 acceptance")
	}
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	socketDir, err := os.MkdirTemp("/tmp", "lt-deno-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(socketDir); err != nil {
			t.Error(err)
		}
	})
	socket := filepath.Join(socketDir, "plugin.sock")
	logFile, err := os.CreateTemp(socketDir, "host-log-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := logFile.Close(); err != nil {
			t.Error(err)
		}
	})
	sdk := filepath.Join(root, "sdk", "typescript")
	args := []string{"run", "--frozen", "--cached-only", "--no-prompt", "--unstable-worker-options", "--allow-read=" + sdk + "," + filepath.Join(root, "proto") + "," + socketDir, "--allow-write=" + socketDir, "--allow-net=unix:" + socket, "--allow-env", "--allow-sys", "--config=" + filepath.Join(sdk, "deno.json"), filepath.Join(sdk, "host", "main.ts"), socket, "tenant-a", "node", filepath.Join(sdk, entry)}
	processCtx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	cmd := exec.CommandContext(processCtx, deno, args...)
	for _, name := range []string{"PATH", "HOME", "DENO_DIR", "TMPDIR", "LANG"} {
		if value, ok := os.LookupEnv(name); ok {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	}
	cmd.Env = append(cmd.Env, "NO_COLOR=1", "DENO_NO_UPDATE_CHECK=1", "NPM_CONFIG_REGISTRY=https://registry.npmjs.org", "LANTAI_P0_SENTINEL=host-secret-must-not-reach-worker")
	cmd.Stdout, cmd.Stderr = logFile, logFile
	started := time.Now()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	var waitErr error
	go func() { waitErr = cmd.Wait(); close(done) }()
	t.Cleanup(func() {
		if err := cmd.Process.Signal(os.Interrupt); err != nil {
			cancel()
		}
		select {
		case <-done:
			if waitErr != nil {
				t.Errorf("Deno host shutdown: %v", waitErr)
			}
		case <-time.After(3 * time.Second):
			cancel()
			<-done
			body, _ := os.ReadFile(logFile.Name())
			t.Errorf("Deno host failed to exit after shutdown: %s", body)
		}
	})
	conn, err := grpc.NewClient("unix://"+socket, grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(2<<20), grpc.MaxCallSendMsgSize(2<<20)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
	})
	client := pluginv1.NewPluginServiceClient(conn)
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		callCtx, stop := context.WithTimeout(t.Context(), 150*time.Millisecond)
		health, err := client.Health(callCtx, &pluginv1.HealthRequest{})
		stop()
		if err == nil && health.State == pluginv1.HealthResponse_STATE_READY {
			info, err := os.Stat(socket)
			if err != nil || info.Mode().Perm() != 0600 {
				t.Fatalf("socket is not private: %v %v", info, err)
			}
			t.Logf("local Deno host ready in %s", time.Since(started))
			return client
		}
		select {
		case <-done:
			body, _ := os.ReadFile(logFile.Name())
			t.Fatalf("Deno host exited: %v %s", waitErr, body)
		default:
		}
		time.Sleep(20 * time.Millisecond)
	}
	body, _ := os.ReadFile(logFile.Name())
	t.Fatalf("Deno host did not become ready: %s", body)
	return nil
}

func denoContext() *pluginv1.ExecContextWire {
	return &pluginv1.ExecContextWire{
		TenantId: "tenant-a", WorkspaceId: "workspace-a", PrincipalId: "origin-user", PrincipalKind: "user", RunId: "run-a", NodeId: "node-a", Attempt: 2, TraceId: "trace-a", PolicyVer: "pinned-v17", DataClass: "confidential", DeadlineUnixMs: time.Now().Add(5 * time.Second).UnixMilli(), Budget: &pluginv1.BudgetWire{RemainingTokens: 9007199254740993, RemainingCostMicroCny: 9007199254740995, RemainingCalls: 7, RemainingMs: 5000},
	}
}
func denoInvoke(t *testing.T, c pluginv1.PluginServiceClient, input []byte, ec *pluginv1.ExecContextWire) *pluginv1.InvokeResponse {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	response, err := c.Invoke(ctx, &pluginv1.InvokeRequest{Ctx: ec, Kind: "code_node", Target: "node", InputJson: input})
	if err != nil {
		t.Fatal(err)
	}
	return response
}
func inputJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestDenoCodeNodeExampleAndFailClosedContext(t *testing.T) {
	client := denoHost(t, "examples/uppercase.ts")
	response := denoInvoke(t, client, inputJSON(t, map[string]string{"text": "hello"}), denoContext())
	if response.GetError() != nil {
		t.Fatalf("uppercase failed: %v", response.GetError())
	}
	var result struct{ Text string }
	if err := json.Unmarshal(response.GetOutputJson(), &result); err != nil || result.Text != "HELLO" {
		t.Fatalf("invalid example output: %s %v", response.GetOutputJson(), err)
	}
	for _, tc := range []struct {
		name   string
		change func(*pluginv1.ExecContextWire)
		code   string
		class  pluginv1.ErrorClass
	}{
		{"tenant", func(ec *pluginv1.ExecContextWire) { ec.TenantId = "tenant-b" }, "tenant_mismatch", pluginv1.ErrorClass_ERROR_CLASS_POLICY_DENIED},
		{"workspace", func(ec *pluginv1.ExecContextWire) { ec.WorkspaceId = "" }, "incomplete_context", pluginv1.ErrorClass_ERROR_CLASS_FATAL},
		{"budget", func(ec *pluginv1.ExecContextWire) { ec.Budget = nil }, "incomplete_context", pluginv1.ErrorClass_ERROR_CLASS_FATAL},
		{"negative_budget", func(ec *pluginv1.ExecContextWire) { ec.Budget.RemainingTokens = -1 }, "incomplete_context", pluginv1.ErrorClass_ERROR_CLASS_FATAL},
		{"expired", func(ec *pluginv1.ExecContextWire) { ec.DeadlineUnixMs = time.Now().Add(-time.Second).UnixMilli() }, "deadline_exceeded", pluginv1.ErrorClass_ERROR_CLASS_RETRYABLE},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ec := denoContext()
			tc.change(ec)
			r := denoInvoke(t, client, []byte("{}"), ec)
			if r.GetError() == nil || r.GetError().Code != tc.code || r.GetError().Class != tc.class || len(r.GetOutputJson()) != 0 {
				t.Fatalf("invalid rejection: %v", r)
			}
		})
	}
	for _, tc := range []struct {
		input []byte
		code  string
	}{
		{[]byte{0xff}, "invalid_input_json"}, {[]byte("[]"), "input_schema_invalid"}, {bytes.Repeat([]byte(" "), (1<<20)+1), "input_too_large"},
	} {
		r := denoInvoke(t, client, tc.input, denoContext())
		if r.GetError() == nil || r.GetError().Code != tc.code {
			t.Fatalf("invalid payload handling: %v", r)
		}
	}
}

func TestDenoFreshWorkerIdentityPermissionsAndDeadline(t *testing.T) {
	client := denoHost(t, "test/fixtures/probe.ts")
	for range 2 {
		ec := denoContext()
		r := denoInvoke(t, client, inputJSON(t, map[string]string{"kind": "identity"}), ec)
		var got struct {
			Calls                                                                    int
			Tenant, Workspace, Principal, Run, Node, Trace, Policy, Tokens, Cost, MS string
			Attempt                                                                  int
			DataClass                                                                string `json:"data_class"`
			BudgetCalls                                                              int    `json:"budget_calls"`
			Deadline                                                                 int64
		}
		if err := json.Unmarshal(r.GetOutputJson(), &got); err != nil {
			t.Fatalf("identity failed: %v response=%v", err, r)
		}
		if got.Calls != 1 || got.Tenant != ec.TenantId || got.Workspace != ec.WorkspaceId || got.Principal != ec.PrincipalId || got.Run != ec.RunId || got.Node != ec.NodeId || got.Attempt != int(ec.Attempt) || got.Trace != ec.TraceId || got.Policy != ec.PolicyVer || got.DataClass != ec.DataClass || got.Tokens != "9007199254740993" || got.Cost != "9007199254740995" || got.BudgetCalls != 7 || got.MS != "5000" || got.Deadline != ec.DeadlineUnixMs {
			t.Fatalf("lost identity or reused Worker state: %+v", got)
		}
	}
	secret := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secret, []byte("must-not-be-readable"), 0600); err != nil {
		t.Fatal(err)
	}
	var networkCalls atomic.Int32
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { networkCalls.Add(1); w.WriteHeader(http.StatusNoContent) }))
	defer endpoint.Close()
	r := denoInvoke(t, client, inputJSON(t, map[string]string{"kind": "permissions", "url": endpoint.URL, "path": secret}), denoContext())
	var denied struct{ Env, Net, File, Run bool }
	if err := json.Unmarshal(r.GetOutputJson(), &denied); err != nil {
		t.Fatalf("permission probe: %v response=%v", err, r)
	}
	if !denied.Env || !denied.Net || !denied.File || !denied.Run || networkCalls.Load() != 0 {
		t.Fatalf("Worker escaped permissions: %+v network=%d", denied, networkCalls.Load())
	}
	for _, tc := range []struct{ kind, code string }{{"large", "output_too_large"}, {"throw", "code_failed"}, {"busy", "deadline_exceeded"}} {
		ec := denoContext()
		ec.DeadlineUnixMs = time.Now().Add(750 * time.Millisecond).UnixMilli()
		start := time.Now()
		r := denoInvoke(t, client, inputJSON(t, map[string]string{"kind": tc.kind}), ec)
		if r.GetError() == nil || r.GetError().Code != tc.code || strings.Contains(r.GetError().Message, "sensitive") || len(r.GetOutputJson()) != 0 {
			t.Fatalf("invalid %s result: %v", tc.kind, r)
		}
		if time.Since(start) > 3*time.Second {
			t.Fatalf("worker deadline did not bound %s", tc.kind)
		}
	}
}

func TestDenoDrainRejectsNewCallsAndBoundsInflightWork(t *testing.T) {
	client := denoHost(t, "test/fixtures/probe.ts")
	ec := denoContext()
	ec.DeadlineUnixMs = time.Now().Add(5 * time.Second).UnixMilli()
	result := make(chan *pluginv1.InvokeResponse, 1)
	failures := make(chan error, 1)
	go func() {
		r, err := client.Invoke(t.Context(), &pluginv1.InvokeRequest{Ctx: ec, Kind: "code_node", Target: "node", InputJson: []byte("{\"kind\":\"busy\"}")})
		if err != nil {
			failures <- err
			return
		}
		result <- r
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		h, err := client.Health(t.Context(), &pluginv1.HealthRequest{})
		if err != nil {
			t.Fatal(err)
		}
		if h.Inflight == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("inflight invocation did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	drained, err := client.Drain(t.Context(), &pluginv1.DrainRequest{DeadlineUnixMs: time.Now().Add(100 * time.Millisecond).UnixMilli()})
	if err != nil || drained.GetInflightRemaining() != 0 {
		t.Fatalf("drain failed: %v %v", drained, err)
	}
	select {
	case err := <-failures:
		t.Fatal(err)
	case r := <-result:
		if r.GetError() == nil || r.GetError().Code != "cancelled" {
			t.Fatalf("drain did not terminate inflight worker: %v", r)
		}
	case <-time.After(time.Second):
		t.Fatal("drained invocation did not settle")
	}
	rejected := denoInvoke(t, client, []byte("{}"), denoContext())
	if rejected.GetError() == nil || rejected.GetError().Code != "draining" || rejected.GetError().Class != pluginv1.ErrorClass_ERROR_CLASS_RETRYABLE {
		t.Fatalf("new work admitted after drain: %v", rejected)
	}
}
