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
	agentruntime "github.com/kalandramo/lantai/internal/agent/runtime"
	"github.com/kalandramo/lantai/internal/capability/broker"
	"github.com/kalandramo/lantai/internal/workflow/engine"
	"github.com/kalandramo/lantai/internal/workflow/port"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	temporalclient "go.temporal.io/sdk/client"
)

const (
	defaultWorkerPolicyVersion = "system-worker-v1"
	defaultWorkerConcurrency   = 4
	startupCleanupTimeout      = 30 * time.Second
)

const (
	workflowBackendModePostgres = "postgres"
	workflowBackendModeTemporal = "temporal"
	workflowBackendModeMixed    = "mixed"
)

type WorkflowRuntimeConfig struct {
	DatabaseURL         string
	NATSURL             string
	WorkerID            string
	PolicyVersion       string
	Concurrency         int
	PollInterval        time.Duration
	WorkerDeadline      time.Duration
	CapabilityBroker    broker.Broker
	CapabilityProviders broker.Providers
	AgentRuntime        *agentruntime.Runtime
	ResolveAgent        engine.AgentDefinitionResolver
	// TemporalHostPort enables Temporal when the selected mode is temporal or
	// mixed. Mixed mode starts both workers and routes each Run once.
	TemporalHostPort       string
	TemporalNamespace      string
	TemporalTaskQueue      string
	TemporalClient         temporalclient.Client
	WorkflowBackendMode    string
	WorkflowDefaultBackend string
	TenantBatch            int32
	OutboxBatch            int32
	OnCycleFailure         func(error)
	OnTaskScheduled        func(context.Context, time.Duration)
	TriggerService         *DeferredChannelTriggerService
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

	mu                  sync.Mutex
	pool                *pgxpool.Pool
	nats                *nats.Conn
	worker              api.Component
	temporalClient      temporalclient.Client
	temporalWorker      api.Component
	temporalStartWorker api.Component
	temporalClientOwned bool
	started             bool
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
	temporalHostPort := strings.TrimSpace(c.cfg.TemporalHostPort)
	if temporalHostPort == "" {
		temporalHostPort = strings.TrimSpace(os.Getenv("LANTAI_TEMPORAL_HOST_PORT"))
	}
	temporalConfigured := temporalHostPort != "" || c.cfg.TemporalClient != nil
	mode := strings.TrimSpace(c.cfg.WorkflowBackendMode)
	if mode == "" {
		mode = strings.TrimSpace(os.Getenv("LANTAI_WORKFLOW_BACKEND"))
	}
	if mode == "" {
		mode = strings.TrimSpace(os.Getenv("WORKFLOW_ENGINE_BACKEND"))
	}
	if mode == "" {
		if temporalConfigured {
			mode = workflowBackendModeTemporal
		} else {
			mode = workflowBackendModePostgres
		}
	}
	if mode != workflowBackendModePostgres && mode != workflowBackendModeTemporal && mode != workflowBackendModeMixed {
		return fmt.Errorf("platform: unsupported workflow backend mode %q", mode)
	}
	temporalRequested := mode == workflowBackendModeTemporal || mode == workflowBackendModeMixed
	if temporalRequested && !temporalConfigured {
		return errors.New("platform: Temporal or mixed workflow mode requires TemporalHostPort or TemporalClient")
	}
	if temporalRequested {
		if c.cfg.OutboxBatch > 100 {
			return errors.New("platform: Temporal outbox batch cannot exceed 100")
		}
	}
	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("platform: create PostgreSQL pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return fmt.Errorf("platform: connect PostgreSQL: %w", err)
	}
	capabilityBroker := c.cfg.CapabilityBroker
	if capabilityBroker == nil {
		providers := c.cfg.CapabilityProviders
		if providers == nil {
			providers, err = NewCapabilityProviderRegistry(nil)
			if err != nil {
				pool.Close()
				return fmt.Errorf("platform: create capability provider registry: %w", err)
			}
		}
		capabilityBroker, err = NewProductionCapabilityBroker(pool, providers)
		if err != nil {
			pool.Close()
			return fmt.Errorf("platform: assemble production capability Broker: %w", err)
		}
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
	var worker api.Component
	if mode == workflowBackendModePostgres || mode == workflowBackendModeMixed {
		worker, err = NewWorkflowWorkerComponent(WorkflowWorkerConfig{
			DB: pool, Publisher: publisher, WorkerID: workerID,
			PolicyVersion: c.cfg.PolicyVersion, Concurrency: c.cfg.Concurrency,
			CapabilityBroker: capabilityBroker,
			AgentRuntime:     c.cfg.AgentRuntime, ResolveAgent: c.cfg.ResolveAgent,
			PollInterval: c.cfg.PollInterval, Deadline: c.cfg.WorkerDeadline,
			TenantBatch: c.cfg.TenantBatch, OutboxBatch: c.cfg.OutboxBatch,
			OnCycleFailure: c.cfg.OnCycleFailure, OnTaskScheduled: c.cfg.OnTaskScheduled,
		})
		if err != nil {
			nc.Close()
			pool.Close()
			return err
		}
		if err := worker.Start(ctx); err != nil {
			disposeStartupComponent(worker)
			nc.Close()
			pool.Close()
			return fmt.Errorf("platform: start workflow worker: %w", err)
		}
	}
	var temporalClient temporalclient.Client
	var temporalWorker api.Component
	var temporalStartWorker api.Component
	var postgresBackend port.Backend
	var temporalBackend port.Backend
	var workflowBackend port.Backend
	temporalClientOwned := false
	if temporalRequested {
		temporalClient = c.cfg.TemporalClient
		if temporalClient == nil {
			namespace := strings.TrimSpace(c.cfg.TemporalNamespace)
			if namespace == "" {
				namespace = strings.TrimSpace(os.Getenv("LANTAI_TEMPORAL_NAMESPACE"))
			}
			if namespace == "" {
				namespace = "lantai"
			}
			var err error
			temporalClient, err = temporalclient.DialContext(ctx, temporalclient.Options{
				HostPort:  temporalHostPort,
				Namespace: namespace,
			})
			if err != nil {
				disposeStartupComponent(worker)
				nc.Close()
				pool.Close()
				return fmt.Errorf("platform: connect Temporal: %w", err)
			}
			temporalClientOwned = true
		}
		taskQueue := strings.TrimSpace(c.cfg.TemporalTaskQueue)
		if taskQueue == "" {
			taskQueue = strings.TrimSpace(os.Getenv("LANTAI_TEMPORAL_TASK_QUEUE"))
		}
		if taskQueue == "" {
			taskQueue = "lantai-workflow"
		}
		temporalBackend, err = NewTemporalWorkflowBackend(temporalClient, taskQueue, pool)
		if err != nil {
			if temporalClientOwned {
				temporalClient.Close()
			}
			disposeStartupComponent(worker)
			nc.Close()
			pool.Close()
			return fmt.Errorf("platform: initialize Temporal workflow backend: %w", err)
		}
		outboxBatch := c.cfg.OutboxBatch
		if outboxBatch <= 0 {
			outboxBatch = defaultOutboxBatch
		}
		activities := &TemporalActivitySet{DB: pool, Broker: capabilityBroker, Publisher: publisher, OutboxBatch: outboxBatch}
		temporalWorker, err = NewTemporalWorkerComponent(temporalClient, taskQueue, activities)
		if err == nil {
			err = temporalWorker.Start(ctx)
		}
		if err != nil {
			if temporalStartWorker != nil {
				disposeStartupComponent(temporalStartWorker)
			}
			if temporalWorker != nil {
				disposeStartupComponent(temporalWorker)
			}
			if temporalClientOwned {
				temporalClient.Close()
			}
			disposeStartupComponent(worker)
			nc.Close()
			pool.Close()
			return fmt.Errorf("platform: start Temporal worker: %w", err)
		}
		temporalBackendImpl, ok := temporalBackend.(*TemporalWorkflowBackend)
		if !ok {
			disposeStartupComponent(temporalWorker)
			if temporalClientOwned {
				temporalClient.Close()
			}
			disposeStartupComponent(worker)
			nc.Close()
			pool.Close()
			return errors.New("platform: Temporal backend has an unexpected implementation")
		}
		temporalStartWorker, err = NewTemporalStartOutboxWorker(temporalStartOutboxConfig{
			db: pool, backend: temporalBackendImpl, workerID: workerID,
			pollInterval: c.cfg.PollInterval, deadline: c.cfg.WorkerDeadline,
			batch: c.cfg.OutboxBatch, onCycleFailure: c.cfg.OnCycleFailure,
		})
		if err == nil {
			err = temporalStartWorker.Start(ctx)
		}
		if err != nil {
			disposeStartupComponent(temporalStartWorker)
			disposeStartupComponent(temporalWorker)
			if temporalClientOwned {
				temporalClient.Close()
			}
			disposeStartupComponent(worker)
			nc.Close()
			pool.Close()
			return fmt.Errorf("platform: start Temporal start outbox: %w", err)
		}
	}
	if mode == workflowBackendModePostgres || mode == workflowBackendModeMixed {
		postgresBackend, err = NewPostgresWorkflowBackend(pool)
		if err != nil {
			if temporalStartWorker != nil {
				disposeStartupComponent(temporalStartWorker)
			}
			if temporalWorker != nil {
				disposeStartupComponent(temporalWorker)
			}
			if temporalClientOwned {
				temporalClient.Close()
			}
			disposeStartupComponent(worker)
			nc.Close()
			pool.Close()
			return fmt.Errorf("platform: initialize PostgreSQL workflow backend: %w", err)
		}
	}
	switch mode {
	case workflowBackendModePostgres:
		workflowBackend = postgresBackend
	case workflowBackendModeTemporal:
		workflowBackend = temporalBackend
	case workflowBackendModeMixed:
		defaultBackend := strings.TrimSpace(c.cfg.WorkflowDefaultBackend)
		if defaultBackend == "" {
			defaultBackend = strings.TrimSpace(os.Getenv("LANTAI_WORKFLOW_DEFAULT_BACKEND"))
		}
		if defaultBackend == "" {
			defaultBackend = strings.TrimSpace(os.Getenv("WORKFLOW_ENGINE_DEFAULT_BACKEND"))
		}
		if defaultBackend == "" {
			defaultBackend = string(port.ExecutionBackendPostgres)
		}
		workflowBackend, err = NewWorkflowBackendRouter(pool, postgresBackend, temporalBackend, port.ExecutionBackend(defaultBackend))
		if err != nil {
			if temporalStartWorker != nil {
				disposeStartupComponent(temporalStartWorker)
			}
			if temporalWorker != nil {
				disposeStartupComponent(temporalWorker)
			}
			if temporalClientOwned {
				temporalClient.Close()
			}
			disposeStartupComponent(worker)
			nc.Close()
			pool.Close()
			return fmt.Errorf("platform: initialize mixed workflow backend: %w", err)
		}
	}
	if c.cfg.TriggerService != nil {
		key := []byte(strings.TrimSpace(os.Getenv("LANTAI_INTERNAL_RPC_HMAC_KEY")))
		auth, err := NewInternalRPCAuth(key)
		if err == nil {
			if c.cfg.TriggerService != nil {
				err = c.cfg.TriggerService.Set(pool, auth, workflowBackend)
			}
		}
		if err != nil {
			if temporalStartWorker != nil {
				disposeStartupComponent(temporalStartWorker)
			}
			if temporalWorker != nil {
				disposeStartupComponent(temporalWorker)
			}
			if temporalClientOwned {
				temporalClient.Close()
			}
			disposeStartupComponent(worker)
			nc.Close()
			pool.Close()
			return fmt.Errorf("platform: initialize internal Trigger RPC: %w", err)
		}
	}
	c.pool, c.nats, c.worker = pool, nc, worker
	c.temporalClient, c.temporalWorker, c.temporalStartWorker, c.temporalClientOwned, c.started = temporalClient, temporalWorker, temporalStartWorker, temporalClientOwned, true
	return nil
}

func (c *workflowRuntimeComponent) Dispose(ctx context.Context) error {
	c.mu.Lock()
	worker, nc, pool := c.worker, c.nats, c.pool
	temporalClient, temporalWorker, temporalStartWorker, temporalClientOwned := c.temporalClient, c.temporalWorker, c.temporalStartWorker, c.temporalClientOwned
	c.worker, c.nats, c.pool = nil, nil, nil
	c.temporalClient, c.temporalWorker, c.temporalStartWorker, c.temporalClientOwned, c.started = nil, nil, nil, false, false
	c.mu.Unlock()
	var workerErr error
	var temporalStopDone <-chan struct{}
	if temporalStartWorker != nil {
		workerErr = temporalStartWorker.Dispose(ctx)
	}
	if temporalWorker != nil {
		if err := temporalWorker.Dispose(ctx); workerErr == nil {
			workerErr = err
		}
		if workerErr != nil {
			if temporalComponent, ok := temporalWorker.(*TemporalWorkerComponent); ok {
				temporalStopDone = temporalComponent.stopped()
			}
		}
	}
	if worker != nil {
		if err := worker.Dispose(ctx); workerErr == nil {
			workerErr = err
		}
	}
	if c.cfg.TriggerService != nil {
		_ = c.cfg.TriggerService.Set(nil, nil)
	}
	closeResources := func() {
		if temporalClient != nil && temporalClientOwned {
			temporalClient.Close()
		}
		if nc != nil {
			nc.Close()
		}
		if pool != nil {
			pool.Close()
		}
	}
	if temporalStopDone != nil {
		go func() {
			<-temporalStopDone
			closeResources()
		}()
	} else {
		closeResources()
	}
	return workerErr
}

func disposeStartupComponent(component api.Component) {
	if component == nil {
		return
	}
	cleanupCtx, cancel := context.WithTimeout(context.Background(), startupCleanupTimeout)
	defer cancel()
	_ = component.Dispose(cleanupCtx)
}

func defaultWorkerID() (string, error) {
	host, err := os.Hostname()
	if err != nil {
		return "", fmt.Errorf("platform: get worker hostname: %w", err)
	}
	return fmt.Sprintf("%s-%d", host, os.Getpid()), nil
}
