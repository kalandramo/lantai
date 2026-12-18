package platform

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kalandramo/bald/api"
	"github.com/kalandramo/lantai/internal/capability/broker"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

const (
	defaultWorkerPolicyVersion = "system-worker-v1"
	defaultWorkerConcurrency   = 4
)

type WorkflowRuntimeConfig struct {
	DatabaseURL      string
	NATSURL          string
	WorkerID         string
	PolicyVersion    string
	Concurrency      int
	PollInterval     time.Duration
	WorkerDeadline   time.Duration
	CapabilityBroker broker.Broker
	TenantBatch      int32
	OutboxBatch      int32
	OnCycleFailure   func(error)
	OnTaskScheduled  func(context.Context, time.Duration)
	TriggerService   *DeferredChannelTriggerService
}

// NewWorkflowRuntimeComponent creates the bald lifecycle owner for PostgreSQL,
// JetStream, and the timer/signal/outbox worker. Empty connection settings are
// loaded from LANTAI_DB_DSN and LANTAI_NATS_URL at Start time.
func NewWorkflowRuntimeComponent(cfg WorkflowRuntimeConfig) api.Component {
	if cfg.PolicyVersion == "" {
		cfg.PolicyVersion = defaultWorkerPolicyVersion
	}
	if cfg.Concurrency <= 0 {
		cfg.Concurrency = defaultWorkerConcurrency
	}
	return &workflowRuntimeComponent{cfg: cfg}
}

type workflowRuntimeComponent struct {
	cfg WorkflowRuntimeConfig

	mu      sync.Mutex
	pool    *pgxpool.Pool
	nats    *nats.Conn
	worker  api.Component
	started bool
}

func (c *workflowRuntimeComponent) Name() string { return "workflow-runtime" }

func (c *workflowRuntimeComponent) Start(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.started {
		return errors.New("platform: workflow runtime already started")
	}
	databaseURL := c.cfg.DatabaseURL
	if databaseURL == "" {
		databaseURL = strings.TrimSpace(os.Getenv("LANTAI_DB_DSN"))
	}
	natsURL := c.cfg.NATSURL
	if natsURL == "" {
		natsURL = strings.TrimSpace(os.Getenv("LANTAI_NATS_URL"))
	}
	if databaseURL == "" || natsURL == "" {
		return errors.New("platform: LANTAI_DB_DSN and LANTAI_NATS_URL are required for workflow runtime")
	}
	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("platform: create PostgreSQL pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return fmt.Errorf("platform: connect PostgreSQL: %w", err)
	}
	rows, err := pool.Query(ctx, schedulerQuery("CheckSchedulerSchema"))
	if err != nil {
		pool.Close()
		return fmt.Errorf("platform: workflow scheduler migration is not available: %w", err)
	}
	rows.Close()
	nc, err := nats.Connect(natsURL)
	if err != nil {
		pool.Close()
		return fmt.Errorf("platform: connect NATS: %w", err)
	}
	js, err := jetstream.New(nc)
	if err != nil {
		nc.Close()
		pool.Close()
		return fmt.Errorf("platform: initialize JetStream: %w", err)
	}
	if _, err := js.AccountInfo(ctx); err != nil {
		nc.Close()
		pool.Close()
		return fmt.Errorf("platform: JetStream is unavailable: %w", err)
	}
	publisher, err := NewJetStreamOutboxPublisher(js)
	if err != nil {
		nc.Close()
		pool.Close()
		return err
	}
	workerID := c.cfg.WorkerID
	if workerID == "" {
		workerID, err = defaultWorkerID()
		if err != nil {
			nc.Close()
			pool.Close()
			return err
		}
	}
	worker, err := NewWorkflowWorkerComponent(WorkflowWorkerConfig{
		DB: pool, Publisher: publisher, WorkerID: workerID,
		PolicyVersion: c.cfg.PolicyVersion, Concurrency: c.cfg.Concurrency,
		CapabilityBroker: c.cfg.CapabilityBroker,
		PollInterval:     c.cfg.PollInterval, Deadline: c.cfg.WorkerDeadline,
		TenantBatch: c.cfg.TenantBatch, OutboxBatch: c.cfg.OutboxBatch,
		OnCycleFailure: c.cfg.OnCycleFailure, OnTaskScheduled: c.cfg.OnTaskScheduled,
	})
	if err != nil {
		nc.Close()
		pool.Close()
		return err
	}
	if err := worker.Start(ctx); err != nil {
		nc.Close()
		pool.Close()
		return fmt.Errorf("platform: start workflow worker: %w", err)
	}
	if c.cfg.TriggerService != nil {
		key := []byte(strings.TrimSpace(os.Getenv("LANTAI_INTERNAL_RPC_HMAC_KEY")))
		auth, err := NewInternalRPCAuth(key)
		if err == nil {
			if c.cfg.TriggerService != nil {
				err = c.cfg.TriggerService.Set(pool, auth)
			}
		}
		if err != nil {
			_ = worker.Dispose(ctx)
			nc.Close()
			pool.Close()
			return fmt.Errorf("platform: initialize internal Trigger RPC: %w", err)
		}
	}
	c.pool, c.nats, c.worker, c.started = pool, nc, worker, true
	return nil
}

func (c *workflowRuntimeComponent) Dispose(ctx context.Context) error {
	c.mu.Lock()
	worker, nc, pool := c.worker, c.nats, c.pool
	c.worker, c.nats, c.pool, c.started = nil, nil, nil, false
	c.mu.Unlock()
	var workerErr error
	if worker != nil {
		workerErr = worker.Dispose(ctx)
	}
	if c.cfg.TriggerService != nil {
		_ = c.cfg.TriggerService.Set(nil, nil)
	}
	if nc != nil {
		nc.Close()
	}
	if pool != nil {
		pool.Close()
	}
	return workerErr
}

func defaultWorkerID() (string, error) {
	host, err := os.Hostname()
	if err != nil {
		return "", fmt.Errorf("platform: get worker hostname: %w", err)
	}
	return fmt.Sprintf("%s-%d", host, os.Getpid()), nil
}
