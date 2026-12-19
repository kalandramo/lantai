package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/kalandramo/bald/api"
	"github.com/kalandramo/lantai/internal/capability/broker"
	"github.com/kalandramo/lantai/internal/execctx"
	"github.com/kalandramo/lantai/internal/workflow/engine"
	"github.com/kalandramo/lantai/internal/workflow/interpreter"
	"github.com/kalandramo/lantai/internal/workflow/port"
	store "github.com/kalandramo/lantai/internal/workflow/store/gen"
	"go.temporal.io/sdk/activity"
	temporalclient "go.temporal.io/sdk/client"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"
)

const (
	temporalStartProjectionActivity  = "lantai.temporal.start_projection"
	temporalApplyEventActivity       = "lantai.temporal.apply_event"
	temporalInvokeCapabilityActivity = "lantai.temporal.invoke_capability"
	temporalPublishOutboxActivity    = "lantai.temporal.publish_outbox"
)

type TemporalStartInput struct {
	Request   port.StartRequest
	StartedAt time.Time
}
type TemporalEventInput struct {
	ExecutionContext json.RawMessage
	State            interpreter.State
	Event            interpreter.Event
	ExpectedVersion  int64
}
type TemporalCapabilityInput struct {
	ExecutionContext json.RawMessage
	NodeID           string
	Attempt          int
	Capability       string
	Input            json.RawMessage
	IdempotencyKey   string
	Deadline         time.Time
	SideEffect       bool
}
type TemporalCapabilityResult struct {
	Output       json.RawMessage
	ErrorClass   interpreter.ErrorClass
	ErrorCode    string
	ErrorMessage string
}
type TemporalProjectionResult struct {
	State    interpreter.State
	Version  int64
	Commands json.RawMessage
}
type TemporalOutboxInput struct {
	ExecutionContext json.RawMessage
}
type TemporalCancelSignal struct{ Reason string }

// TemporalRunWorkflow contains orchestration only. Database and Broker IO live in Activities.
func TemporalRunWorkflow(ctx workflow.Context, req port.StartRequest) error {
	activityCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: 10 * time.Minute})
	startedAt := req.OccurredAt
	if startedAt.IsZero() {
		startedAt = workflow.Now(ctx)
	}
	var started TemporalProjectionResult
	if err := workflow.ExecuteActivity(activityCtx, temporalStartProjectionActivity, TemporalStartInput{Request: req, StartedAt: startedAt}).Get(activityCtx, &started); err != nil {
		return err
	}
	if err := publishTemporalOutbox(activityCtx, req.ExecutionContext); err != nil {
		return err
	}
	updatedAt := workflow.Now(ctx)
	view := temporalRunView(started.State, updatedAt)
	if err := workflow.SetQueryHandler(ctx, lantaiRunQueryName, func() (port.RunView, error) { return view, nil }); err != nil {
		return err
	}
	signals := workflow.GetSignalChannel(ctx, lantaiRunSignalName)
	cancels := workflow.GetSignalChannel(ctx, lantaiRunCancelName)
	seenSignalIDs := map[string]struct{}{}
	seenDedupKeys := map[string]struct{}{}
	state, version, commands := started.State, started.Version, started.Commands
	for !state.Status.Terminal() {
		decoded, err := interpreter.UnmarshalCommands(commands)
		if err != nil {
			return temporal.NewNonRetryableApplicationError("decode Temporal command envelope", "CommandDecode", err)
		}
		var capability *interpreter.InvokeCapability
		var timer *interpreter.ScheduleTimer
		for _, command := range decoded {
			switch c := command.(type) {
			case *interpreter.InvokeCapability:
				capability = c
			case *interpreter.ScheduleTimer:
				timer = c
			}
		}
		var event interpreter.Event
		if capability != nil {
			var result TemporalCapabilityResult
			if err := workflow.ExecuteActivity(activityCtx, temporalInvokeCapabilityActivity, TemporalCapabilityInput{ExecutionContext: req.ExecutionContext, NodeID: capability.NodeID, Attempt: capability.Attempt, Capability: capability.Capability, Input: capability.Input, IdempotencyKey: capability.IdempotencyKey, Deadline: capability.Deadline, SideEffect: capability.SideEffect}).Get(activityCtx, &result); err != nil {
				return err
			}
			event = capabilityEvent(state, result, workflow.Now(ctx))
		} else {
			event, err = waitTemporalInput(ctx, signals, cancels, timer, state, seenSignalIDs, seenDedupKeys)
			if err != nil {
				return err
			}
		}
		var applied TemporalProjectionResult
		if err := workflow.ExecuteActivity(activityCtx, temporalApplyEventActivity, TemporalEventInput{ExecutionContext: req.ExecutionContext, State: state, Event: event, ExpectedVersion: version}).Get(activityCtx, &applied); err != nil {
			return err
		}
		if err := publishTemporalOutbox(activityCtx, req.ExecutionContext); err != nil {
			return err
		}
		state, version, commands = applied.State, applied.Version, applied.Commands
		updatedAt = workflow.Now(ctx)
		view = temporalRunView(state, updatedAt)
	}
	return nil
}

func publishTemporalOutbox(ctx workflow.Context, executionContext json.RawMessage) error {
	for {
		var published int
		if err := workflow.ExecuteActivity(ctx, temporalPublishOutboxActivity, TemporalOutboxInput{ExecutionContext: executionContext}).Get(ctx, &published); err != nil {
			return err
		}
		if published == 0 {
			return nil
		}
	}
}

func temporalRunView(state interpreter.State, updatedAt time.Time) port.RunView {
	return port.RunView{RunID: port.RunID(state.RunID), FlowName: state.FlowName, FlowVersion: state.FlowVersion, Status: string(state.Status), LastEventSeq: state.Seq, UpdatedAt: updatedAt}
}

func capabilityEvent(state interpreter.State, result TemporalCapabilityResult, at time.Time) interpreter.Event {
	event := interpreter.Event{Seq: state.Seq + 1, Kind: interpreter.EvNodeSucceeded, OccurredAt: at, NodeID: state.NodeID, Attempt: state.Attempt, Output: result.Output}
	if result.ErrorCode != "" {
		event.Kind = interpreter.EvNodeFailed
		event.Error = &interpreter.NodeError{Class: result.ErrorClass, Code: result.ErrorCode, Message: result.ErrorMessage, NodeID: state.NodeID}
		event.Output = nil
	}
	return event
}

func waitTemporalInput(ctx workflow.Context, signals, cancels workflow.ReceiveChannel, timer *interpreter.ScheduleTimer, state interpreter.State, seenSignalIDs, seenDedupKeys map[string]struct{}) (interpreter.Event, error) {
	var event interpreter.Event
	for event.Kind == "" {
		selector := workflow.NewSelector(ctx)
		if timer != nil {
			delay := timer.FireAt.Sub(workflow.Now(ctx))
			if delay < 0 {
				delay = 0
			}
			selector.AddFuture(workflow.NewTimer(ctx, delay), func(workflow.Future) {
				event = interpreter.Event{Seq: state.Seq + 1, Kind: interpreter.EvTimerFired, OccurredAt: workflow.Now(ctx), NodeID: timer.NodeID, Attempt: timer.Attempt, TimerID: timer.TimerID, TimerKind: timer.Purpose}
			})
		}
		selector.AddReceive(cancels, func(ch workflow.ReceiveChannel, _ bool) {
			var cancel TemporalCancelSignal
			ch.Receive(ctx, &cancel)
			event = interpreter.Event{Seq: state.Seq + 1, Kind: interpreter.EvRunCancelled, OccurredAt: workflow.Now(ctx), Reason: cancel.Reason}
		})
		selector.AddReceive(signals, func(ch workflow.ReceiveChannel, _ bool) {
			var signal port.Signal
			ch.Receive(ctx, &signal)
			if markTemporalSignal(signal, seenSignalIDs, seenDedupKeys) {
				event = signalEvent(state, signal, workflow.Now(ctx))
			}
		})
		selector.Select(ctx)
	}
	if event.Kind == "" {
		return interpreter.Event{}, errors.New("platform: Temporal selector returned without an event")
	}
	return event, nil
}

// markTemporalSignal keeps Signal's idempotency identity in deterministic
// workflow state. Temporal may deliver a retried signal more than once; only
// the first SignalID or DedupKey is allowed to become an interpreter event.
func markTemporalSignal(signal port.Signal, seenSignalIDs, seenDedupKeys map[string]struct{}) bool {
	if signal.SignalID != "" {
		if _, ok := seenSignalIDs[signal.SignalID]; ok {
			return false
		}
	}
	if signal.DedupKey != "" {
		if _, ok := seenDedupKeys[signal.DedupKey]; ok {
			return false
		}
	}
	if signal.SignalID != "" {
		seenSignalIDs[signal.SignalID] = struct{}{}
	}
	if signal.DedupKey != "" {
		seenDedupKeys[signal.DedupKey] = struct{}{}
	}
	return true
}

func signalEvent(state interpreter.State, signal port.Signal, fallback time.Time) interpreter.Event {
	at := signal.OccurredAt
	if at.IsZero() {
		at = fallback
	}
	if signal.Name == string(interpreter.EvTaskCompleted) {
		var payload struct {
			HumanTaskID string
			NodeID      string
			TaskStatus  string
			Result      json.RawMessage
			DecidedBy   string
		}
		if json.Unmarshal(signal.Payload, &payload) == nil {
			return interpreter.Event{Seq: state.Seq + 1, Kind: interpreter.EvTaskCompleted, OccurredAt: at, NodeID: payload.NodeID, HumanTaskID: payload.HumanTaskID, TaskStatus: payload.TaskStatus, TaskResult: payload.Result, DecidedBy: payload.DecidedBy}
		}
	}
	return interpreter.Event{Seq: state.Seq + 1, Kind: interpreter.EvSignalReceived, OccurredAt: at, SignalName: signal.Name, SignalID: signal.SignalID, DedupKey: signal.DedupKey, SignalPayload: signal.Payload}
}

type TemporalActivitySet struct {
	DB          engine.TransactionSource
	Broker      broker.Broker
	Publisher   engine.OutboxPublisher
	OutboxBatch int32
	Interpreter *interpreter.Interpreter
	ResolveFlow engine.FlowResolver
}

func (a *TemporalActivitySet) StartProjection(activityCtx context.Context, input TemporalStartInput) (TemporalProjectionResult, error) {
	if a == nil || a.DB == nil {
		return TemporalProjectionResult{}, errors.New("platform: Temporal projection activity requires database")
	}
	runCtx, err := restoreTemporalRunContext(activityCtx, input.Request.ExecutionContext)
	if err != nil {
		return TemporalProjectionResult{}, err
	}
	ec, err := execctx.FromContext(runCtx)
	if err != nil || input.Request.RunID == "" || string(input.Request.RunID) != ec.RunID {
		return TemporalProjectionResult{}, execctx.ErrIncompleteContext
	}
	flow, err := compileStoredFlowAt(input.Request.Definition, input.Request.FlowName, input.Request.FlowVersion, input.Request.StartNode)
	if err != nil {
		return TemporalProjectionResult{}, err
	}
	it := a.Interpreter
	if it == nil {
		it, err = NewWorkflowInterpreter()
		if err != nil {
			return TemporalProjectionResult{}, err
		}
	}
	transition, err := engine.BuildStartTransition(runCtx, it, flow, input.Request.Inputs, input.StartedAt)
	if err != nil {
		return TemporalProjectionResult{}, err
	}
	if _, err := engine.StartRunProjectionWithBackend(runCtx, a.DB, it, input.Request.FlowID, input.Request.TriggerID, flow, input.Request.Inputs, input.StartedAt, string(port.ExecutionBackendTemporal)); err != nil {
		return TemporalProjectionResult{}, err
	}
	commands, err := interpreter.MarshalCommands(transition.Commands)
	if err != nil {
		return TemporalProjectionResult{}, err
	}
	version, err := temporalRunVersion(runCtx, a.DB)
	if err != nil {
		return TemporalProjectionResult{}, err
	}
	return TemporalProjectionResult{State: transition.State, Version: version, Commands: commands}, nil
}

func (a *TemporalActivitySet) ApplyEvent(activityCtx context.Context, input TemporalEventInput) (TemporalProjectionResult, error) {
	if a == nil || a.DB == nil {
		return TemporalProjectionResult{}, errors.New("platform: Temporal event activity requires database")
	}
	runCtx, err := restoreTemporalRunContext(activityCtx, input.ExecutionContext)
	if err != nil {
		return TemporalProjectionResult{}, err
	}
	ec, err := execctx.FromContext(runCtx)
	if err != nil || input.State.RunID == "" || input.State.RunID != ec.RunID {
		return TemporalProjectionResult{}, execctx.ErrIncompleteContext
	}
	resolve := a.ResolveFlow
	if resolve == nil {
		resolve = NewWorkflowFlowResolver(a.DB)
	}
	it := a.Interpreter
	if it == nil {
		it, err = NewWorkflowInterpreter()
		if err != nil {
			return TemporalProjectionResult{}, err
		}
	}
	flow, err := resolve(runCtx, input.State.FlowName, input.State.FlowVersion)
	if err != nil {
		return TemporalProjectionResult{}, err
	}
	transition, err := it.Next(input.State, input.Event, flow)
	if err != nil {
		return TemporalProjectionResult{}, err
	}
	if err := engine.ApplyProjectionTransition(runCtx, a.DB, transition, input.ExpectedVersion, input.Event.OccurredAt); err != nil {
		return TemporalProjectionResult{}, err
	}
	commands, err := interpreter.MarshalCommands(transition.Commands)
	if err != nil {
		return TemporalProjectionResult{}, err
	}
	version, err := temporalRunVersion(runCtx, a.DB)
	if err != nil {
		return TemporalProjectionResult{}, err
	}
	return TemporalProjectionResult{State: transition.State, Version: version, Commands: commands}, nil
}

func (a *TemporalActivitySet) InvokeCapability(activityCtx context.Context, input TemporalCapabilityInput) (TemporalCapabilityResult, error) {
	if a == nil || a.Broker == nil {
		return TemporalCapabilityResult{}, errors.New("platform: Temporal capability activity requires Broker")
	}
	runCtx, err := restoreTemporalRunContext(activityCtx, input.ExecutionContext)
	if err != nil {
		return TemporalCapabilityResult{}, err
	}
	ec, err := execctx.FromContext(runCtx)
	if err != nil {
		return TemporalCapabilityResult{}, err
	}
	runCtx, err = execctx.WithNode(runCtx, ec.RunID, input.NodeID, input.Attempt)
	if err != nil {
		return TemporalCapabilityResult{}, err
	}
	capability, err := parseTemporalCapability(input.Capability)
	if err != nil {
		return TemporalCapabilityResult{}, err
	}
	deadline := input.Deadline
	if deadline.IsZero() {
		deadline = ec.Deadline
	}
	invokeCtx, cancel := context.WithDeadline(runCtx, deadline)
	defer cancel()
	result, invokeErr := a.Broker.Invoke(invokeCtx, capability, input.Input, input.IdempotencyKey)
	if invokeErr == nil && !json.Valid(result.Output) {
		invokeErr = &broker.InvocationError{Class: broker.ErrorFatal, Code: "invalid_broker_output", Message: "capability returned invalid JSON output"}
	}
	if invokeErr == nil {
		return TemporalCapabilityResult{Output: result.Output}, nil
	}
	var classified *broker.InvocationError
	if errors.As(invokeErr, &classified) && classified.Validate() == nil {
		return TemporalCapabilityResult{ErrorClass: interpreter.ErrorClass(classified.Class), ErrorCode: classified.Code, ErrorMessage: classified.Message}, nil
	}
	class := interpreter.ClassRetryable
	if input.SideEffect {
		class = interpreter.ClassOutcomeUnknown
	}
	return TemporalCapabilityResult{ErrorClass: class, ErrorCode: "broker_unclassified", ErrorMessage: "capability invocation failed"}, nil
}

func (a *TemporalActivitySet) PublishOutbox(activityCtx context.Context, input TemporalOutboxInput) (int, error) {
	if a == nil || a.DB == nil || a.Publisher == nil {
		return 0, errors.New("platform: Temporal outbox activity requires database and publisher")
	}
	runCtx, err := restoreTemporalRunContext(activityCtx, input.ExecutionContext)
	if err != nil {
		return 0, err
	}
	batch := a.OutboxBatch
	if batch <= 0 {
		batch = defaultOutboxBatch
	}
	return engine.PublishPendingOutbox(runCtx, a.DB, a.Publisher, batch)
}

func restoreTemporalRunContext(parent context.Context, raw json.RawMessage) (context.Context, error) {
	if len(raw) == 0 {
		return nil, execctx.ErrIncompleteContext
	}
	if parent == nil {
		parent = context.Background()
	}
	ctx, err := execctx.RestoreRunSnapshot(parent, raw)
	if err != nil {
		return nil, err
	}
	if _, err := execctx.FromContext(ctx); err != nil {
		return nil, err
	}
	return ctx, nil
}

func parseTemporalCapability(ref string) (broker.CapabilityRef, error) {
	name, version, ok := strings.Cut(ref, "@")
	if !ok || name == "" || version == "" {
		return broker.CapabilityRef{}, fmt.Errorf("platform: invalid capability reference %q", ref)
	}
	parsed, err := strconv.Atoi(version)
	if err != nil || parsed < 1 {
		return broker.CapabilityRef{}, fmt.Errorf("platform: invalid capability version %q", version)
	}
	return broker.CapabilityRef{Name: name, Version: parsed}, nil
}

func temporalRunVersion(ctx context.Context, db engine.TransactionSource) (int64, error) {
	ec, err := execctx.FromContext(ctx)
	if err != nil {
		return 0, err
	}
	var version int64
	err = pgx.BeginTxFunc(ctx, db, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		q := store.New(tx)
		if err := q.SetLocalTenant(ctx, ec.TenantID); err != nil {
			return err
		}
		return tx.QueryRow(ctx, "SELECT version FROM wf.runs WHERE tenant_id = $1::uuid AND run_id = $2::uuid", ec.TenantID, ec.RunID).Scan(&version)
	})
	return version, err
}

type TemporalWorkerComponent struct {
	worker   worker.Worker
	stopOnce sync.Once
	stopDone chan struct{}
}

func NewTemporalWorkerComponent(client temporalclient.Client, taskQueue string, activities *TemporalActivitySet) (api.Component, error) {
	if client == nil || strings.TrimSpace(taskQueue) == "" || activities == nil || activities.DB == nil || activities.Broker == nil || activities.Publisher == nil {
		return nil, errors.New("platform: Temporal worker requires client, task queue, database, Broker, and outbox publisher")
	}
	w := worker.New(client, taskQueue, worker.Options{})
	w.RegisterWorkflowWithOptions(TemporalRunWorkflow, workflow.RegisterOptions{Name: lantaiRunWorkflowType})
	w.RegisterActivityWithOptions(activities.StartProjection, activity.RegisterOptions{Name: temporalStartProjectionActivity})
	w.RegisterActivityWithOptions(activities.ApplyEvent, activity.RegisterOptions{Name: temporalApplyEventActivity})
	w.RegisterActivityWithOptions(activities.InvokeCapability, activity.RegisterOptions{Name: temporalInvokeCapabilityActivity})
	w.RegisterActivityWithOptions(activities.PublishOutbox, activity.RegisterOptions{Name: temporalPublishOutboxActivity})
	return &TemporalWorkerComponent{worker: w, stopDone: make(chan struct{})}, nil
}

func (c *TemporalWorkerComponent) Name() string                { return "temporal-workflow-worker" }
func (c *TemporalWorkerComponent) Start(context.Context) error { return c.worker.Start() }
func (c *TemporalWorkerComponent) Dispose(ctx context.Context) error {
	c.stopOnce.Do(func() {
		go func() {
			c.worker.Stop()
			close(c.stopDone)
		}()
	})
	select {
	case <-c.stopDone:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *TemporalWorkerComponent) stopped() <-chan struct{} { return c.stopDone }

var _ api.Component = (*TemporalWorkerComponent)(nil)
