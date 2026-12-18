//go:build gvisor_integration

package gvisor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/kalandramo/lantai/internal/execctx"
	pluginv1 "github.com/kalandramo/lantai/internal/plugin/protocol/pluginv1"
	"github.com/kalandramo/lantai/internal/sandbox/manager"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

type integrationResolver struct{}

func (integrationResolver) RootFS(context.Context, string) (string, error) { return "/", nil }

func TestRunscOCILifecycle(t *testing.T) {
	if os.Getenv("LANTAI_RUNSC_INTEGRATION") != "1" {
		t.Skip("set LANTAI_RUNSC_INTEGRATION=1 inside a privileged Linux host with runsc")
	}
	if os.Getenv("LANTAI_GVISOR_IGNORE_CGROUPS") == "0" {
		t.Log("runsc cgroup handling enabled")
	} else {
		t.Log("runsc -ignore-cgroups enabled; OCI resource limits are not enforced by cgroups")
	}
	root := t.TempDir()
	backend, err := New(Config{
		BundleRoot:  filepath.Join(root, "bundles"),
		Resolver:    integrationResolver{},
		ProcessArgs: []string{"/bin/sleep", "30"},
	})
	if err != nil {
		t.Fatal(err)
	}
	instance := manager.Instance{ID: "runsc-integration", TenantID: "tenant-integration"}
	started := time.Now()
	if err := backend.Create(context.Background(), instance, manager.Spec{
		PluginDigest:  "sha256:integration-rootfs",
		NetworkPolicy: manager.DenyAll,
		Limits:        manager.Limits{CPUQuotaMicros: 500_000, MemoryBytes: 256 << 20, ProcessLimit: 32, FileDescriptorLimit: 128, DiskBytes: 64 << 20},
	}); err != nil {
		t.Fatal(err)
	}
	t.Logf("runsc OCI create and start latency: %s", time.Since(started))
	destroyed := false
	t.Cleanup(func() {
		if !destroyed {
			if err := backend.Destroy(context.Background(), instance); err != nil {
				t.Error(err)
			}
		}
	})
	if os.Getenv("LANTAI_GVISOR_IGNORE_CGROUPS") == "0" {
		stateCtx, stateCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer stateCancel()
		stateCmd := exec.CommandContext(stateCtx, "runsc", "state", runtimeID(instance.TenantID, instance.ID))
		stateOut, stateErr := stateCmd.CombinedOutput()
		if stateErr != nil {
			t.Fatalf("read runsc state: %v: %s", stateErr, stateOut)
		}
		var state map[string]json.RawMessage
		if err := json.Unmarshal(stateOut, &state); err != nil {
			t.Fatalf("decode runsc state %q: %v", stateOut, err)
		}
		var pid int
		if err := json.Unmarshal(state["pid"], &pid); err != nil || pid < 1 {
			t.Fatalf("decode runsc PID from %q: pid=%d err=%v", stateOut, pid, err)
		}
		cgroupPath := assertCgroupLimits(t, pid)
		beforeMaxEvents := readMemoryEvent(t, cgroupPath, "max")
		pressureCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		pressure := exec.CommandContext(pressureCtx, "runsc", "exec", runtimeID(instance.TenantID, instance.ID), "/usr/local/bin/gvisor-integration.test", "-test.run=^TestSandboxMemoryPressure$", "-lantai-sandbox-memory-pressure")
		var pressureOut bytes.Buffer
		pressure.Stdout, pressure.Stderr = &pressureOut, &pressureOut
		if err := pressure.Start(); err != nil {
			t.Fatalf("start memory pressure workload: %v", err)
		}
		waited := make(chan error, 1)
		go func() { waited <- pressure.Wait() }()
		maxMemory := int64(0)
		ticker := time.NewTicker(2 * time.Millisecond)
		defer ticker.Stop()
		var pressureErr error
		finished := false
		for !finished {
			select {
			case pressureErr = <-waited:
				finished = true
			case <-ticker.C:
				if current := readCgroupMemoryCurrent(t, cgroupPath); current > maxMemory {
					maxMemory = current
				}
			case <-pressureCtx.Done():
				<-waited
				t.Fatalf("memory pressure workload timed out: %s", pressureOut.String())
			}
		}
		if pressureErr != nil {
			t.Fatalf("memory pressure workload failed: %v: %s", pressureErr, pressureOut.String())
		}
		afterMaxEvents := readMemoryEvent(t, cgroupPath, "max")
		if afterMaxEvents <= beforeMaxEvents || maxMemory > (256<<20)+(4<<20) {
			t.Fatalf("memory limit was not observed (memory.events max %d -> %d, peak memory.current=%d)", beforeMaxEvents, afterMaxEvents, maxMemory)
		}
		t.Logf("cgroup memory limit held for 320 MiB workload (memory.events max %d -> %d, peak memory.current=%d)", beforeMaxEvents, afterMaxEvents, maxMemory)
		beforeThrottled := readCounter(t, filepath.Join(cgroupPath, "cpu.stat"), "nr_throttled")
		cpuCtx, cpuCancel := context.WithTimeout(context.Background(), 10*time.Second)
		cpuPressure := exec.CommandContext(cpuCtx, "runsc", "exec", runtimeID(instance.TenantID, instance.ID), "/usr/local/bin/gvisor-integration.test", "-test.run=^TestSandboxCPUPressure$", "-lantai-sandbox-cpu-pressure")
		cpuOut, cpuErr := cpuPressure.CombinedOutput()
		cpuCancel()
		if cpuErr != nil {
			t.Fatalf("CPU pressure workload: %v: %s", cpuErr, cpuOut)
		}
		afterThrottled := readCounter(t, filepath.Join(cgroupPath, "cpu.stat"), "nr_throttled")
		if afterThrottled <= beforeThrottled {
			t.Fatalf("CPU quota did not throttle a busy workload: nr_throttled %d -> %d", beforeThrottled, afterThrottled)
		}
		t.Logf("cgroup CPU quota throttled busy workload (nr_throttled %d -> %d)", beforeThrottled, afterThrottled)
		beforePIDsMax := readCounter(t, filepath.Join(cgroupPath, "pids.events"), "max")
		pidCtx, pidCancel := context.WithTimeout(context.Background(), 10*time.Second)
		pidPressure := exec.CommandContext(pidCtx, "runsc", "exec", runtimeID(instance.TenantID, instance.ID), "/usr/local/bin/gvisor-integration.test", "-test.run=^TestSandboxPIDPressure$", "-lantai-sandbox-pid-pressure")
		pidOut, pidErr := pidPressure.CombinedOutput()
		pidCancel()
		if pidErr != nil {
			t.Fatalf("PID pressure workload: %v: %s", pidErr, pidOut)
		}
		afterPIDsMax := readCounter(t, filepath.Join(cgroupPath, "pids.events"), "max")
		if afterPIDsMax <= beforePIDsMax {
			t.Fatalf("pids.max did not reject a process burst: pids.events max %d -> %d; output=%s", beforePIDsMax, afterPIDsMax, pidOut)
		}
		t.Logf("cgroup pids.max rejected a process burst (pids.events max %d -> %d)", beforePIDsMax, afterPIDsMax)
	}
	if err := backend.Destroy(context.Background(), instance); err != nil {
		t.Fatal(err)
	}
	destroyed = true
}

var sandboxMemoryPressure = flag.Bool("lantai-sandbox-memory-pressure", false, "run the gVisor integration memory pressure workload")
var sandboxCPUPressure = flag.Bool("lantai-sandbox-cpu-pressure", false, "run the gVisor integration CPU pressure workload")
var sandboxPIDPressure = flag.Bool("lantai-sandbox-pid-pressure", false, "run the gVisor integration PID pressure workload")

func TestSandboxMemoryPressure(t *testing.T) {
	if !*sandboxMemoryPressure {
		t.Skip("invoked only by the cgroup resource integration test")
	}
	data := make([]byte, 320<<20)
	for offset := 0; offset < len(data); offset += 4096 {
		data[offset] = byte(offset >> 12)
	}
	runtime.KeepAlive(data)
}

func TestSandboxCPUPressure(t *testing.T) {
	if !*sandboxCPUPressure {
		t.Skip("invoked only by the cgroup resource integration test")
	}
	deadline := time.Now().Add(time.Second)
	var counter uint64
	for time.Now().Before(deadline) {
		counter++
	}
	runtime.KeepAlive(counter)
}

func TestSandboxPIDPressure(t *testing.T) {
	if !*sandboxPIDPressure {
		t.Skip("invoked only by the cgroup resource integration test")
	}
	children := make([]*exec.Cmd, 0, 64)
	defer func() {
		for _, child := range children {
			if child.Process != nil {
				_ = child.Process.Kill()
			}
			_ = child.Wait()
		}
	}()
	for range 64 {
		child := exec.Command("/bin/sleep", "5")
		if err := child.Start(); err != nil {
			if errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.ENOMEM) || strings.Contains(strings.ToLower(err.Error()), "resource temporarily unavailable") || strings.Contains(strings.ToLower(err.Error()), "cannot allocate memory") {
				return
			}
			t.Fatalf("start PID pressure child: %v", err)
		}
		children = append(children, child)
	}
	t.Fatal("pids.max did not reject a process burst")
}

func assertCgroupLimits(t *testing.T, pid int) string {
	t.Helper()
	cgroupData, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cgroup")
	if err != nil {
		t.Fatalf("read runsc process cgroup: %v", err)
	}
	var cgroupPath string
	for _, line := range strings.Split(string(cgroupData), "\n") {
		if strings.HasPrefix(line, "0::") {
			cgroupPath = strings.TrimPrefix(line, "0::")
			break
		}
	}
	if cgroupPath == "" {
		t.Fatalf("runsc process has no unified cgroup path: %q", cgroupData)
	}
	cgroupPath = strings.TrimPrefix(filepath.Clean(cgroupPath), "/")
	base := filepath.Join("/sys/fs/cgroup", cgroupPath)
	read := func(name string) string {
		data, err := os.ReadFile(filepath.Join(base, name))
		if err != nil {
			t.Fatalf("read %s for runsc PID %d cgroup %q: %v", name, pid, cgroupPath, err)
		}
		return strings.TrimSpace(string(data))
	}
	memory, cpu, pids := read("memory.max"), read("cpu.max"), read("pids.max")
	wantCPU := fmt.Sprintf("%d %d", int64(500_000), int64(1_000_000))
	if memory != fmt.Sprint(int64(256<<20)) || cpu != wantCPU || pids != "32" {
		t.Fatalf("runsc cgroup limits: memory=%q cpu=%q pids=%q; want memory=%d cpu=%q pids=32", memory, cpu, pids, int64(256<<20), wantCPU)
	}
	t.Logf("runsc cgroup limits enforced: memory=%s cpu=%s pids=%s", memory, cpu, pids)
	return base
}

func readMemoryEvent(t *testing.T, cgroupPath, event string) int64 {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(cgroupPath, "memory.events"))
	if err != nil {
		t.Fatalf("read cgroup memory.events: %v", err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[0] == event {
			count, err := strconv.ParseInt(fields[1], 10, 64)
			if err != nil {
				t.Fatalf("parse cgroup %s counter %q: %v", event, fields[1], err)
			}
			return count
		}
	}
	t.Fatalf("cgroup memory.events has no %s counter: %q", event, data)
	return 0
}

func readCgroupMemoryCurrent(t *testing.T, cgroupPath string) int64 {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(cgroupPath, "memory.current"))
	if err != nil {
		t.Fatalf("read cgroup memory.current: %v", err)
	}
	current, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	if err != nil {
		t.Fatalf("parse cgroup memory.current %q: %v", data, err)
	}
	return current
}

func readCounter(t *testing.T, path, key string) int64 {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read cgroup counter %s: %v", path, err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[0] == key {
			value, err := strconv.ParseInt(fields[1], 10, 64)
			if err != nil {
				t.Fatalf("parse cgroup counter %s=%s: %v", key, fields[1], err)
			}
			return value
		}
	}
	t.Fatalf("cgroup counter %s not found in %s: %q", key, path, data)
	return 0
}

type integrationScanVerifier struct{}

func (integrationScanVerifier) VerifyPassed(context.Context, string) error { return nil }

var sandboxDenoClientMode = flag.String("lantai-sandbox-deno-client", "", "run the Deno PluginService client inside the gVisor sandbox")

func TestSandboxDenoHostClient(t *testing.T) {
	if *sandboxDenoClientMode == "" {
		t.Skip("invoked only by the gVisor sandbox integration test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	conn, err := grpc.NewClient("unix:///tmp/lantai-plugin.sock", grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	client := pluginv1.NewPluginServiceClient(conn)
	switch *sandboxDenoClientMode {
	case "health":
		response, err := client.Health(ctx, &pluginv1.HealthRequest{})
		if err != nil {
			t.Fatal(err)
		}
		if response.GetState() != pluginv1.HealthResponse_STATE_READY {
			t.Fatalf("Deno host state is %s", response.GetState())
		}
		fmt.Println("LANTAI_DENO_HOST_READY")
	case "invoke":
		deadline := time.Now().Add(5 * time.Second)
		response, err := client.Invoke(ctx, &pluginv1.InvokeRequest{
			Ctx: &pluginv1.ExecContextWire{
				TenantId: "tenant-a", WorkspaceId: "workspace-a", PrincipalId: "integration", PrincipalKind: "service",
				RunId: "run-integration", NodeId: "node-uppercase", Attempt: 1, TraceId: "trace-integration",
				PolicyVer: "p1", DataClass: "internal", DeadlineUnixMs: deadline.UnixMilli(),
				Budget: &pluginv1.BudgetWire{RemainingTokens: 1, RemainingCostMicroCny: 1, RemainingCalls: 1, RemainingMs: 5000},
			},
			Kind: "code_node", Target: "node", InputJson: []byte("{\"text\":\"hello\"}"),
		})
		if err != nil {
			t.Fatal(err)
		}
		if response.GetError() != nil || string(response.GetOutputJson()) != "{\"text\":\"HELLO\"}" {
			t.Fatalf("Deno Code Node response: %s", response)
		}
		fmt.Printf("LANTAI_DENO_WORKER_DURATION_MS=%d\n", response.GetDurationMs())
	default:
		t.Fatalf("unknown Deno client mode %q", *sandboxDenoClientMode)
	}
}

func TestRunscWarmPoolLifecycle(t *testing.T) {
	if os.Getenv("LANTAI_RUNSC_INTEGRATION") != "1" {
		t.Skip("set LANTAI_RUNSC_INTEGRATION=1 inside a privileged Linux host with runsc")
	}
	bundleRoot := filepath.Join(t.TempDir(), "bundles")
	backend, err := New(Config{
		BundleRoot: bundleRoot, Resolver: integrationResolver{},
		ProcessArgs: []string{
			"/usr/local/bin/deno", "run", "--no-check", "--frozen", "--cached-only", "--no-prompt", "--unstable-worker-options",
			"--allow-read=/mnt/sdk/typescript,/mnt/proto,/tmp", "--allow-write=/tmp", "--allow-net=unix:/tmp/lantai-plugin.sock", "--allow-env", "--allow-sys",
			"--config=/mnt/sdk/typescript/deno.json", "/mnt/sdk/typescript/host/main.ts", "/tmp/lantai-plugin.sock", "tenant-a", "node", "/mnt/sdk/typescript/examples/uppercase.ts",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	m, err := manager.New(backend, integrationScanVerifier{})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	pool, err := manager.NewPool(m, manager.PoolConfig{
		MaxTotal: 2, MaxPerTenant: 1, IdleTimeout: time.Minute, Now: func() time.Time { return now }, Ready: waitForDenoHost,
	})
	if err != nil {
		t.Fatal(err)
	}
	spec := manager.Spec{PluginDigest: "sha256:integration-rootfs", ScanStatus: manager.ScanPassed}
	contexts := make([]context.Context, 0, 2)
	for _, tenant := range []string{"tenant-a", "tenant-b"} {
		ctx := execctx.MustInject(context.Background(), execctx.ExecContext{
			TenantID: tenant, WorkspaceID: "workspace", Principal: execctx.Principal{ID: "integration", Kind: execctx.PrincipalService},
			TraceID: "trace", PolicyVer: "p1", DataClass: execctx.DataClassInternal, Deadline: now.Add(time.Minute),
		})
		contexts = append(contexts, ctx)
		// Always clean up real runtimes, including when an assertion fails.
		t.Cleanup(func() {
			now = now.Add(2 * time.Minute)
			if _, err := pool.Reap(ctx); err != nil {
				t.Error(err)
			}
		})
		started := time.Now()
		if n, err := pool.Warm(ctx, spec, 1); err != nil || n != 1 {
			t.Fatalf("warm %s = %d, %v", tenant, n, err)
		}
		t.Logf("%s sandbox + persistent Deno Host prewarm: %s", tenant, time.Since(started))
	}
	for _, ctx := range contexts {
		started := time.Now()
		lease, err := pool.Acquire(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		released := false
		t.Cleanup(func() {
			if !released {
				if err := pool.Release(ctx, lease); err != nil {
					t.Error(err)
				}
			}
		})
		if !lease.Warm() {
			t.Fatal("expected precreated sandbox")
		}
		if lease.Instance().TenantID == "tenant-a" {
			output, err := invokeDenoCodeNode(ctx, lease.Instance())
			if err != nil {
				t.Fatalf("Deno Code Node invocation failed: %v: %s", err, output)
			}
			warmLatency := time.Since(started)
			workerDuration, err := denoWorkerDuration(output)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("%s warm sandbox checkout + Deno readiness + in-sandbox gRPC Worker invocation: %s (Deno Host reported Worker duration: %s)", lease.Instance().TenantID, warmLatency, workerDuration)
			if warmLatency >= 100*time.Millisecond {
				t.Logf("warm sandbox Code Node latency %s exceeds the 100ms target", warmLatency)
			}
			secondOutput, err := invokeDenoCodeNode(ctx, lease.Instance())
			if err != nil {
				t.Fatalf("second isolated Worker invocation failed: %v: %s", err, secondOutput)
			}
			secondDuration, err := denoWorkerDuration(secondOutput)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("same sandbox, fresh Worker invocation: Host-reported Worker duration %s", secondDuration)
		}
		if err := pool.Release(ctx, lease); err != nil {
			t.Fatal(err)
		}
		released = true
		instance := lease.Instance()
		if _, err := os.Stat(filepath.Join(bundleRoot, runtimeID(instance.TenantID, instance.ID))); !os.IsNotExist(err) {
			t.Fatalf("used sandbox bundle remains: %v", err)
		}
	}
	coldStarted := time.Now()
	coldLease, err := pool.Acquire(contexts[0], spec)
	if err != nil {
		t.Fatal(err)
	}
	if coldLease.Warm() {
		t.Fatal("expected cold sandbox creation after the warm lease was destroyed")
	}
	output, err := invokeDenoCodeNode(contexts[0], coldLease.Instance())
	if err != nil {
		t.Fatalf("cold Deno Code Node invocation failed: %v: %s", err, output)
	}
	coldLatency := time.Since(coldStarted)
	workerDuration, err := denoWorkerDuration(output)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("cold sandbox + persistent Deno Host startup + Worker invocation: %s (Deno Host reported Worker duration: %s)", coldLatency, workerDuration)
	if coldLatency >= 2*time.Second {
		t.Logf("cold sandbox Code Node latency %s exceeds the 2s target", coldLatency)
	}
	if err := pool.Release(contexts[0], coldLease); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Warm(contexts[0], spec, 1); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	if n, err := pool.Reap(contexts[0]); err != nil || n != 1 {
		t.Fatalf("idle reap = %d, %v", n, err)
	}
	entries, err := os.ReadDir(bundleRoot)
	if err != nil || len(entries) != 0 {
		t.Fatalf("bundles remain after release/reap: %v, %v", entries, err)
	}
}

func waitForDenoHost(ctx context.Context, instance manager.Instance) error {
	deadline := time.Now().Add(8 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		output, err := runDenoHostClient(ctx, instance, "health")
		if err == nil && bytes.Contains(output, []byte("LANTAI_DENO_HOST_READY")) {
			return nil
		}
		lastErr = fmt.Errorf("%v: %s", err, output)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	return fmt.Errorf("Deno Host did not become ready: %w", lastErr)
}

func invokeDenoCodeNode(ctx context.Context, instance manager.Instance) ([]byte, error) {
	return runDenoHostClient(ctx, instance, "invoke")
}

func runDenoHostClient(ctx context.Context, instance manager.Instance, mode string) ([]byte, error) {
	commandCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	command := exec.CommandContext(commandCtx, "runsc", "exec", runtimeID(instance.TenantID, instance.ID), "/usr/local/bin/gvisor-integration.test", "-test.run=^TestSandboxDenoHostClient$", "-lantai-sandbox-deno-client="+mode)
	return command.CombinedOutput()
}

func denoWorkerDuration(output []byte) (time.Duration, error) {
	for _, line := range strings.Split(string(output), "\n") {
		if value, ok := strings.CutPrefix(line, "LANTAI_DENO_WORKER_DURATION_MS="); ok {
			millis, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
			if err != nil {
				return 0, fmt.Errorf("parse Deno Worker duration %q: %w", value, err)
			}
			return time.Duration(millis) * time.Millisecond, nil
		}
	}
	return 0, fmt.Errorf("Deno invocation output has no Worker duration: %s", output)
}
