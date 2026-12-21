package platform

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kalandramo/bald/api"
	"github.com/kalandramo/lantai/internal/execctx"
	triggerv1 "github.com/kalandramo/lantai/internal/platform/triggerv1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
)

type ChannelGatewayRuntimeConfig struct {
	DatabaseURL       string
	WorkflowTarget    string
	WorkerID          string
	PollInterval      time.Duration
	Lease             time.Duration
	FileLease         time.Duration
	OnCycleFailure    func(error)
	Ingress           *DeferredChannelIngressService
	FileWorker        *ChannelFileWorker
	FileWorkerFactory func(*pgxpool.Pool) (*ChannelFileWorker, error)
}

func NewChannelGatewayRuntimeComponent(cfg ChannelGatewayRuntimeConfig) api.Component {
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 250 * time.Millisecond
	}
	if cfg.Lease <= 0 {
		cfg.Lease = 30 * time.Second
	}
	if cfg.FileLease <= 0 {
		cfg.FileLease = 2 * time.Minute
	}
	if cfg.OnCycleFailure == nil {
		cfg.OnCycleFailure = func(error) {}
	}
	return &channelGatewayRuntimeComponent{cfg: cfg}
}

type channelGatewayRuntimeComponent struct {
	cfg    ChannelGatewayRuntimeConfig
	mu     sync.Mutex
	pool   *pgxpool.Pool
	conn   *grpc.ClientConn
	cancel context.CancelFunc
	done   chan struct{}
}

func (c *channelGatewayRuntimeComponent) Name() string { return "channel-gateway-runtime" }

func (c *channelGatewayRuntimeComponent) Start(parent context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.done != nil {
		return errors.New("platform: channel gateway runtime already started")
	}
	databaseURL := c.cfg.DatabaseURL
	if databaseURL == "" {
		databaseURL = strings.TrimSpace(os.Getenv("LANTAI_DB_DSN"))
	}
	target := c.cfg.WorkflowTarget
	if target == "" {
		target = strings.TrimSpace(os.Getenv("LANTAI_INTERNAL_WORKFLOW_TRIGGER_ADDR"))
	}
	if target == "" {
		target = "127.0.0.1:9091"
	}
	if databaseURL == "" {
		return errors.New("platform: LANTAI_DB_DSN is required for channel gateway runtime")
	}
	if c.cfg.Ingress == nil {
		return errors.New("platform: channel ingress service is required")
	}
	pool, err := pgxpool.New(parent, databaseURL)
	if err != nil {
		return fmt.Errorf("platform: create channel PostgreSQL pool: %w", err)
	}
	if err := pool.Ping(parent); err != nil {
		pool.Close()
		return fmt.Errorf("platform: connect channel PostgreSQL: %w", err)
	}
	rows, err := pool.Query(parent, schedulerQuery("CheckSchedulerSchema"))
	if err != nil {
		pool.Close()
		return fmt.Errorf("platform: channel scheduler migration is not available: %w", err)
	}
	rows.Close()
	auth, err := NewInternalRPCAuth([]byte(strings.TrimSpace(os.Getenv("LANTAI_INTERNAL_RPC_HMAC_KEY"))))
	if err != nil {
		pool.Close()
		return fmt.Errorf("platform: initialize channel RPC auth: %w", err)
	}
	transportCredentials, err := channelTriggerTransportCredentials(target)
	if err != nil {
		pool.Close()
		return err
	}
	conn, err := grpc.NewClient(target, grpc.WithTransportCredentials(transportCredentials))
	if err != nil {
		pool.Close()
		return fmt.Errorf("platform: create workflow Trigger client: %w", err)
	}
	workerID := c.cfg.WorkerID
	if workerID == "" {
		workerID, err = defaultWorkerID()
		if err != nil {
			conn.Close()
			pool.Close()
			return err
		}
	}
	if c.cfg.FileWorker == nil && c.cfg.FileWorkerFactory != nil {
		c.cfg.FileWorker, err = c.cfg.FileWorkerFactory(pool)
		if err != nil {
			conn.Close()
			pool.Close()
			return err
		}
	}
	if err := c.cfg.Ingress.Set(pool, auth, c.cfg.FileWorker != nil); err != nil {
		conn.Close()
		pool.Close()
		return err
	}
	worker, err := NewChannelOutboxWorker(pool, triggerv1.NewWorkflowTriggerServiceClient(conn), auth)
	if err != nil {
		_ = c.cfg.Ingress.Set(nil, nil)
		conn.Close()
		pool.Close()
		return err
	}
	ctx, cancel := context.WithCancel(context.WithoutCancel(parent))
	done := make(chan struct{})
	c.pool, c.conn, c.cancel, c.done = pool, conn, cancel, done
	go c.deliveryLoop(ctx, worker, workerID, pool, done)
	return nil
}

func channelTriggerTransportCredentials(target string) (credentials.TransportCredentials, error) {
	host, _, err := net.SplitHostPort(target)
	if err != nil {
		return nil, fmt.Errorf("platform: invalid workflow Trigger address: %w", err)
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if strings.EqualFold(host, "localhost") || (ip != nil && ip.IsLoopback()) {
		return insecure.NewCredentials(), nil
	}
	return credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS13}), nil
}

func (c *channelGatewayRuntimeComponent) deliveryLoop(ctx context.Context, worker *ChannelOutboxWorker, workerID string, pool *pgxpool.Pool, done chan<- struct{}) {
	defer close(done)
	for ctx.Err() == nil {
		worked, err := c.deliverCycle(ctx, worker, workerID, pool)
		if err != nil && ctx.Err() == nil {
			c.cfg.OnCycleFailure(err)
		}
		if err == nil && worked {
			continue
		}
		timer := time.NewTimer(c.cfg.PollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (c *channelGatewayRuntimeComponent) deliverCycle(ctx context.Context, worker *ChannelOutboxWorker, workerID string, pool *pgxpool.Pool) (bool, error) {
	selectionCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	tenantID, err := NextSchedulerTenant(selectionCtx, pool)
	cancel()
	if errors.Is(err, ErrNoActiveSchedulerTenants) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("select channel outbox tenant: %w", err)
	}
	now := time.Now()
	ec := execctx.ExecContext{
		TenantID: tenantID, WorkspaceID: tenantID,
		Principal: execctx.Principal{ID: workerID, Kind: execctx.PrincipalService},
		TraceID:   fmt.Sprintf("channel-outbox-%s-%d", workerID, now.UnixNano()),
		PolicyVer: defaultWorkerPolicyVersion, DataClass: execctx.DataClassInternal,
		Deadline: now.Add(max(c.cfg.Lease, c.cfg.FileLease, 35*time.Second)),
	}
	workerCtx, err := execctx.Inject(ctx, ec)
	if err != nil {
		return false, err
	}
	if c.cfg.FileWorker != nil {
		worked, err := c.cfg.FileWorker.ProcessOne(workerCtx, workerID, c.cfg.FileLease)
		if worked || err != nil {
			return worked, err
		}
	}
	return worker.DeliverOne(workerCtx, workerID, c.cfg.Lease)
}

func (c *channelGatewayRuntimeComponent) Dispose(ctx context.Context) error {
	c.mu.Lock()
	cancel, done, conn, pool := c.cancel, c.done, c.conn, c.pool
	c.cancel, c.done, c.conn, c.pool = nil, nil, nil, nil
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
	if c.cfg.Ingress != nil {
		_ = c.cfg.Ingress.Set(nil, nil)
	}
	if conn != nil {
		_ = conn.Close()
	}
	if pool != nil {
		pool.Close()
	}
	return nil
}
