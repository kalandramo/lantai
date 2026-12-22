package platform

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/kalandramo/bald/api"
	"github.com/kalandramo/lantai/internal/channel/feishu"
)

const feishuAdapterReadyLine = `{"component":"feishu-ingress","status":"ready","transport":"long_connection"}`

type FeishuLongConnectionConfig struct {
	DenoPath     string
	RootDir      string
	WebhookProxy FeishuWebhookProxy
	OnFailure    func(error)
}

type FeishuWebhookProxy interface {
	http.Handler
	SetTarget(string) error
	Clear()
}

func NewFeishuWebhookProxy() FeishuWebhookProxy { return feishu.NewWebhookProxy() }

// NewFeishuLongConnectionComponent makes the Feishu adapter host a child of the
// bald-managed channel-gateway lifecycle. The selected transport is explicit.
func NewFeishuLongConnectionComponent(cfg FeishuLongConnectionConfig) api.Component {
	if cfg.DenoPath == "" {
		cfg.DenoPath = strings.TrimSpace(os.Getenv("LANTAI_DENO_BIN"))
	}
	if cfg.DenoPath == "" {
		cfg.DenoPath = "deno"
	}
	if cfg.OnFailure == nil {
		cfg.OnFailure = func(error) {}
	}
	return &feishuLongConnectionComponent{cfg: cfg}
}

type feishuLongConnectionComponent struct {
	cfg FeishuLongConnectionConfig

	mu      sync.Mutex
	started bool
	cancel  context.CancelFunc
	done    chan struct{}
}

func (c *feishuLongConnectionComponent) Name() string { return "feishu-long-connection" }

func (c *feishuLongConnectionComponent) Start(parent context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.started {
		return errors.New("platform: Feishu adapter already started")
	}
	transport := strings.TrimSpace(os.Getenv("LANTAI_FEISHU_TRANSPORT"))
	switch transport {
	case "":
		c.started = true
		return nil
	case "webhook", "long_connection":
	default:
		return errors.New("platform: LANTAI_FEISHU_TRANSPORT must be webhook or long_connection")
	}
	if transport == "webhook" && c.cfg.WebhookProxy == nil {
		return errors.New("platform: Feishu webhook proxy is required for webhook transport")
	}
	if _, err := exec.LookPath(c.cfg.DenoPath); err != nil {
		return fmt.Errorf("platform: find Deno for Feishu long connection: %w", err)
	}
	root := c.cfg.RootDir
	if root == "" {
		var err error
		root, err = os.Getwd()
		if err != nil {
			return fmt.Errorf("platform: find project root for Feishu adapter: %w", err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "sdk/typescript/channel/feishu/main.ts")); err != nil {
		return fmt.Errorf("platform: Feishu adapter entrypoint is unavailable under %s: %w", root, err)
	}
	c.cfg.RootDir = root
	ctx, cancel := context.WithCancel(context.WithoutCancel(parent))
	process, err := startFeishuAdapterProcess(ctx, c.cfg.DenoPath, root, transport)
	if err != nil {
		cancel()
		return err
	}
	if transport == "webhook" {
		if err := c.cfg.WebhookProxy.SetTarget(process.address); err != nil {
			stopFeishuAdapterProcess(process)
			cancel()
			return fmt.Errorf("platform: configure Feishu webhook proxy: %w", err)
		}
	}
	done := make(chan struct{})
	c.started, c.cancel, c.done = true, cancel, done
	go c.supervise(ctx, process, transport, done)
	return nil
}

func (c *feishuLongConnectionComponent) supervise(ctx context.Context, process *feishuAdapterProcess, transport string, done chan<- struct{}) {
	defer close(done)
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			stopFeishuAdapterProcess(process)
			return
		case <-process.exited:
			err := process.waitErr
			process.cancel()
			process = nil
			if transport == "webhook" {
				c.cfg.WebhookProxy.Clear()
			}
			if err == nil {
				err = errors.New("feishu adapter child process exited unexpectedly")
			}
			c.cfg.OnFailure(err)
		}
		if !waitForFeishuRestart(ctx, 2*time.Second) {
			return
		}
		for process == nil && ctx.Err() == nil {
			var err error
			process, err = startFeishuAdapterProcess(ctx, c.cfg.DenoPath, c.cfg.RootDir, transport)
			if err == nil && transport == "webhook" {
				err = c.cfg.WebhookProxy.SetTarget(process.address)
				if err != nil {
					stopFeishuAdapterProcess(process)
					process = nil
				}
			}
			if err == nil {
				break
			}
			c.cfg.OnFailure(err)
			if !waitForFeishuRestart(ctx, 5*time.Second) {
				return
			}
		}
	}
}

func stopFeishuAdapterProcess(process *feishuAdapterProcess) {
	process.cancel()
	// The exit error is expected during teardown; startup and proxy errors are
	// returned to their caller separately.
	<-process.exited
}

func waitForFeishuRestart(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (c *feishuLongConnectionComponent) Dispose(ctx context.Context) error {
	c.mu.Lock()
	cancel, done := c.cancel, c.done
	c.cancel, c.done, c.started = nil, nil, false
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if c.cfg.WebhookProxy != nil {
		c.cfg.WebhookProxy.Clear()
	}
	return nil
}

type feishuAdapterProcess struct {
	cancel  context.CancelFunc
	exited  chan struct{}
	waitErr error
	address string
}

type feishuAdapterReady struct {
	Component       string `json:"component"`
	Status          string `json:"status"`
	Transport       string `json:"transport"`
	Address         string `json:"address"`
	ResourceAddress string `json:"resource_address"`
}

func startFeishuAdapterProcess(parent context.Context, denoPath, root, transport string) (*feishuAdapterProcess, error) {
	ctx, cancel := context.WithCancel(parent)
	networkPermission := "--allow-net"
	if transport == "webhook" {
		// The webhook listener and resource endpoint stay loopback-only, while
		// the resource endpoint must reach the Feishu API to stream file bytes.
		networkPermission = "--allow-net=127.0.0.1,localhost,[::1],open.feishu.cn,open.larksuite.com"
	}
	cmd := exec.CommandContext(ctx, denoPath,
		"run",
		"--config", "sdk/typescript/deno.json",
		// The Feishu SDK's Node debug dependency enumerates process.env at
		// import time. Give it unrestricted env permission only over the
		// explicitly filtered child environment below.
		"--allow-env",
		networkPermission,
		"--allow-read=proto/platform/v1/trigger.proto",
		"sdk/typescript/channel/feishu/main.ts",
	)
	cmd.Dir = root
	cmd.Env = feishuAdapterEnvironment()
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		return cmd.Process.Signal(os.Interrupt)
	}
	cmd.WaitDelay = 5 * time.Second
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, fmt.Errorf("platform: capture Feishu adapter readiness: %w", err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, fmt.Errorf("platform: start Deno Feishu adapter: %w", err)
	}
	process := &feishuAdapterProcess{cancel: cancel, exited: make(chan struct{})}
	go func() {
		process.waitErr = cmd.Wait()
		close(process.exited)
	}()
	ready := make(chan feishuAdapterReady, 1)
	readDone := make(chan error, 1)
	go func() {
		reader := bufio.NewScanner(stdout)
		reader.Buffer(make([]byte, 1024), 64*1024)
		for reader.Scan() {
			line := reader.Text()
			var marker feishuAdapterReady
			if json.Unmarshal([]byte(line), &marker) == nil &&
				marker.Component == "feishu-ingress" && marker.Status == "ready" && marker.Transport == transport &&
				(transport == "long_connection" && marker.Address == "" || transport == "webhook" && marker.Address != "") {
				select {
				case ready <- marker:
				default:
				}
				continue
			}
			_, _ = fmt.Fprintln(os.Stderr, line)
		}
		readDone <- reader.Err()
	}()
	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	select {
	case marker := <-ready:
		process.address = marker.Address
		return process, nil
	case <-process.exited:
		cancel()
		err := process.waitErr
		if err == nil {
			err = errors.New("process exited before reporting ready")
		}
		return nil, fmt.Errorf("platform: Feishu adapter startup failed: %w", err)
	case err := <-readDone:
		cancel()
		<-process.exited
		if err == nil {
			err = io.EOF
		}
		return nil, fmt.Errorf("platform: read Feishu adapter startup: %w", err)
	case <-timer.C:
		cancel()
		<-process.exited
		return nil, errors.New("platform: Feishu adapter did not become ready within 30 seconds")
	case <-parent.Done():
		cancel()
		<-process.exited
		return nil, parent.Err()
	}
}

func feishuAdapterEnvironment() []string {
	allowed := []string{
		"PATH", "HOME", "DENO_DIR", "TMPDIR", "LANG",
		"LANTAI_FEISHU_TRANSPORT", "LANTAI_TENANT_ID", "LANTAI_WORKSPACE_ID", "LANTAI_FEISHU_TENANT_KEY",
		"LANTAI_FEISHU_APP_ID", "LANTAI_INTERNAL_RPC_HMAC_KEY", "LANTAI_CHANNEL_GATEWAY_ADDR",
		"LANTAI_FEISHU_BOT_OPEN_ID", "LANTAI_FEISHU_APP_SECRET", "LANTAI_FEISHU_VERIFICATION_TOKEN",
		"LANTAI_FEISHU_ENCRYPT_KEY", "LANTAI_FEISHU_TRIGGER_KEYWORDS", "LANTAI_FEISHU_RESOURCE_ADDR",
		"GRPC_NODE_VERBOSITY", "GRPC_VERBOSITY", "GRPC_NODE_TRACE", "GRPC_TRACE",
		"GRPC_SSL_CIPHER_SUITES", "GRPC_DEFAULT_SSL_ROOTS_FILE_PATH", "GRPC_EXPERIMENTAL_ENABLE_OUTLIER_DETECTION",
		"GRPC_NODE_USE_ALTERNATIVE_RESOLVER", "grpc_proxy", "https_proxy", "http_proxy", "no_grpc_proxy", "no_proxy",
		// Test-only child-process variables are inert in production and are
		// needed by the helper-process lifecycle test.
		"LANTAI_TEST_FEISHU_ADAPTER_HELPER", "LANTAI_TEST_FEISHU_ADAPTER_STARTS",
	}
	env := make([]string, 0, len(allowed))
	for _, name := range allowed {
		if value, ok := os.LookupEnv(name); ok && value != "" {
			env = append(env, name+"="+value)
		}
	}
	return env
}
