package platform

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/kalandramo/bald/api"

	agentruntime "github.com/kalandramo/lantai/internal/agent/runtime"
	"github.com/kalandramo/lantai/internal/capability/broker"
	"github.com/kalandramo/lantai/internal/execctx"
	"github.com/kalandramo/lantai/internal/workflow/engine"
	"github.com/kalandramo/lantai/internal/workflow/interpreter"
)

const (
	defaultSchedulerInterval    = 100 * time.Millisecond
	defaultWorkerDeadline       = 10 * time.Second
	defaultTenantBatch          = 32
	defaultOutboxBatch          = 50
	defaultSchedulerReservation = 32
	defaultTaskBatch            = 8
)

// WorkflowWorkerConfig supplies the runtime dependencies owned by platform
// assembly. The worker intentionally receives the publisher and resolver as
// interfaces so transport and control-plane implementations stay replaceable.
type WorkflowWorkerConfig struct {
	DB               engine.TransactionSource
	Publisher        engine.OutboxPublisher
	Interpreter      *interpreter.Interpreter
	ResolveFlow      engine.FlowResolver
	CapabilityBroker broker.Broker
	AgentRuntime     *agentruntime.Runtime
	ResolveAgent     engine.AgentDefinitionResolver
	WorkerID         string
	PolicyVersion    string
	PollInterval     time.Duration
	Deadline         time.Duration
	Concurrency      int
	TenantBatch      int32
	OutboxBatch      int32
	TaskBatch        int32
	OnCycleFailure   func(error)
	// OnTaskScheduled observes ready-to-dispatch delay, including queue backlog.
	// The observer must be concurrency-safe and return promptly.
	OnTaskScheduled      func(context.Context, time.Duration)
	SchedulerReservation int
}

// NewWorkflowWorkerComponent creates the bald-managed lifecycle component for
// the workflow timer, signal, and outbox loops.
func NewWorkflowWorkerComponent(cfg WorkflowWorkerConfig) (api.Component, error) {
	if cfg.DB == nil || cfg.Publisher == nil {
		return nil, errors.New("platform: workflow worker requires database and publisher")
	}
	if cfg.OnCycleFailure == nil {
		return nil, errors.New("platform: workflow worker requires a cycle failure handler")
	}
	if cfg.WorkerID == "" || cfg.PolicyVersion == "" {
		return nil, errors.New("platform: workflow worker identity and policy version are required")
	}
	if cfg.Interpreter == nil {
		var err error
		cfg.Interpreter, err = NewWorkflowInterpreter()
		if err != nil {
			return nil, fmt.Errorf("platform: create workflow interpreter: %w", err)
		}
	}
	if (cfg.AgentRuntime == nil) != (cfg.ResolveAgent == nil) {
		return nil, errors.New("platform: Agent runtime and pinned definition resolver must be configured together")
	}
	if cfg.ResolveFlow == nil {
		cfg.ResolveFlow = NewWorkflowFlowResolver(cfg.DB)
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = defaultSchedulerInterval
	}
	if cfg.Deadline <= 0 {
		cfg.Deadline = defaultWorkerDeadline
	}
	if cfg.Concurrency <= 0 {
		cfg.Concurrency = 1
	}
	if cfg.TenantBatch <= 0 {
		cfg.TenantBatch = defaultTenantBatch
	}
	if cfg.OutboxBatch <= 0 {
		cfg.OutboxBatch = defaultOutboxBatch
	}
	if cfg.TaskBatch <= 0 {
		cfg.TaskBatch = defaultTaskBatch
	}
	if cfg.TaskBatch > 100 {
		return nil, errors.New("platform: task batch cannot exceed 100")
	}
	if cfg.SchedulerReservation <= 0 {
		cfg.SchedulerReservation = min(defaultSchedulerReservation, cfg.Concurrency)
	}
	if cfg.SchedulerReservation > 1024 {
		return nil, errors.New("platform: scheduler reservation cannot exceed 1024")
	}
	return &workflowWorker{cfg: cfg, tenantTurns: make(chan string, cfg.SchedulerReservation)}, nil
}

type workflowWorker struct {
	cfg WorkflowWorkerConfig

	mu          sync.Mutex
	cancel      context.CancelFunc
	done        chan struct{}
	remaining   int
	tenantTurns chan string
	schedulerMu sync.Mutex
}

func (w *workflowWorker) Name() string { return "workflow-worker" }

func (w *workflowWorker) Start(parent context.Context) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.done != nil {
		return errors.New("platform: workflow worker already started")
	}
	ctx, cancel := context.WithCancel(context.WithoutCancel(parent))
	w.cancel = cancel
	w.done = make(chan struct{})
	w.remaining = 1
	if w.hasTaskExecutor() {
		w.remaining += w.cfg.Concurrency
	}
	go w.maintenanceLoop(ctx)
	if w.hasTaskExecutor() {
		for i := 0; i < w.cfg.Concurrency; i++ {
			go w.taskLoop(ctx, i)
		}
	}
	return nil
}

func (w *workflowWorker) Dispose(ctx context.Context) error {
	w.mu.Lock()
	cancel, done := w.cancel, w.done
	w.mu.Unlock()
	if cancel == nil || done == nil {
		return nil
	}
	cancel()
	// Each loop closes the shared completion channel only after the final worker exits.
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (w *workflowWorker) loop(ctx context.Context, index int, cycle func(context.Context) (bool, error)) {
	defer func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.remaining--
		if w.remaining == 0 {
			close(w.done)
		}
	}()
	for ctx.Err() == nil {
		worked, err := cycle(ctx)
		if err != nil && ctx.Err() == nil {
			w.cfg.OnCycleFailure(fmt.Errorf("worker %d: %w", index, err))
		}
		if err == nil && worked {
			continue
		}
		timer := time.NewTimer(w.cfg.PollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (w *workflowWorker) taskLoop(ctx context.Context, index int) {
	w.loop(ctx, index, w.runTaskCycle)
}

func (w *workflowWorker) hasTaskExecutor() bool {
	return w.cfg.CapabilityBroker != nil || (w.cfg.AgentRuntime != nil && w.cfg.ResolveAgent != nil)
}

func (w *workflowWorker) maintenanceLoop(ctx context.Context) {
	w.loop(ctx, w.cfg.Concurrency, w.runMaintenanceCycle)
}

func (w *workflowWorker) nextTenant(ctx context.Context) (string, error) {
	select {
	case tenant := <-w.tenantTurns:
		return tenant, nil
	default:
	}
	w.schedulerMu.Lock()
	defer w.schedulerMu.Unlock()
	select {
	case tenant := <-w.tenantTurns:
		return tenant, nil
	default:
	}
	turns, err := NextSchedulerTenants(ctx, w.cfg.DB, w.cfg.SchedulerReservation)
	if err != nil {
		return "", err
	}
	for _, tenant := range turns {
		w.tenantTurns <- tenant
	}
	return <-w.tenantTurns, nil
}

func (w *workflowWorker) tenantContext(ctx context.Context) (context.Context, string, error) {
	selectionCtx, cancel := context.WithTimeout(ctx, w.cfg.Deadline)
	defer cancel()
	tenantID, err := w.nextTenant(selectionCtx)
	if err != nil {
		return nil, "", err
	}
	deadline := time.Now().Add(w.cfg.Deadline)
	ec := execctx.ExecContext{
		TenantID: tenantID, WorkspaceID: tenantID,
		Principal: execctx.Principal{ID: w.cfg.WorkerID, Kind: execctx.PrincipalService},
		TraceID:   "workflow-worker-" + w.cfg.WorkerID + "-" + strconv.FormatInt(time.Now().UnixNano(), 10),
		PolicyVer: w.cfg.PolicyVersion, DataClass: execctx.DataClassInternal, Deadline: deadline,
	}
	tenantCtx, err := execctx.Inject(ctx, ec)
	return tenantCtx, tenantID, err
}

// Capability execution has its own bounded worker pool. Timer, signal and
// outbox scans run in a separate lifecycle loop so empty maintenance queries do
// not sit on the hot path for every capability task.
func (w *workflowWorker) runTaskCycle(ctx context.Context) (bool, error) {
	if !w.hasTaskExecutor() {
		return false, nil
	}
	tenantCtx, tenantID, err := w.tenantContext(ctx)
	if errors.Is(err, ErrNoActiveSchedulerTenants) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	worked := false
	if w.cfg.AgentRuntime != nil && w.cfg.ResolveAgent != nil {
		tasks, err := engine.ClaimTenantTasks(tenantCtx, w.cfg.DB, "agent", w.cfg.WorkerID, w.cfg.TaskBatch, w.cfg.Deadline)
		if err != nil {
			return false, fmt.Errorf("claim Agent task for tenant %s: %w", tenantID, err)
		}
		for _, task := range tasks {
			if w.cfg.OnTaskScheduled != nil {
				w.cfg.OnTaskScheduled(tenantCtx, time.Since(task.ReadyAt))
			}
			if err := engine.ExecuteAgentTask(tenantCtx, w.cfg.DB, w.cfg.Interpreter, w.cfg.ResolveFlow, w.cfg.ResolveAgent, w.cfg.AgentRuntime, task, time.Now()); err != nil {
				return false, fmt.Errorf("execute Agent task %s: %w", task.Lease.TaskID, err)
			}
		}
		worked = len(tasks) > 0
	}
	if w.cfg.CapabilityBroker == nil {
		return worked, nil
	}
	tasks, err := engine.ClaimTenantTasks(tenantCtx, w.cfg.DB, "capability", w.cfg.WorkerID, w.cfg.TaskBatch, w.cfg.Deadline)
	if err != nil {
		return false, fmt.Errorf("claim capability task for tenant %s: %w", tenantID, err)
	}
	for _, task := range tasks {
		if w.cfg.OnTaskScheduled != nil {
			w.cfg.OnTaskScheduled(tenantCtx, time.Since(task.ReadyAt))
		}
		if err := engine.ExecuteCapabilityTask(tenantCtx, w.cfg.DB, w.cfg.Interpreter, w.cfg.ResolveFlow, w.cfg.CapabilityBroker, task, time.Now()); err != nil {
			return false, fmt.Errorf("execute capability task %s: %w", task.Lease.TaskID, err)
		}
	}
	return worked || len(tasks) > 0, nil
}

func (w *workflowWorker) runMaintenanceCycle(ctx context.Context) (bool, error) {
	tenantCtx, tenantID, err := w.tenantContext(ctx)
	if errors.Is(err, ErrNoActiveSchedulerTenants) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	timers, err := engine.ProcessDueTimerTransitions(tenantCtx, w.cfg.DB, w.cfg.Interpreter, w.cfg.ResolveFlow, w.cfg.TenantBatch)
	if err != nil {
		return false, fmt.Errorf("process timers for tenant %s: %w", tenantID, err)
	}
	signals, err := engine.ProcessPendingSignals(tenantCtx, w.cfg.DB, w.cfg.Interpreter, w.cfg.ResolveFlow, w.cfg.TenantBatch)
	if err != nil {
		return false, fmt.Errorf("process signals for tenant %s: %w", tenantID, err)
	}
	published, err := engine.PublishPendingOutbox(tenantCtx, w.cfg.DB, w.cfg.Publisher, w.cfg.OutboxBatch)
	if err != nil {
		return false, fmt.Errorf("publish outbox for tenant %s: %w", tenantID, err)
	}
	return timers > 0 || signals > 0 || published > 0, nil
}
