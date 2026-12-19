package port

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

type RunID string

// ExecutionBackend identifies the durable executor that owns a Run for its
// entire lifetime.
type ExecutionBackend string

const (
	ExecutionBackendPostgres ExecutionBackend = "postgres"
	ExecutionBackendTemporal ExecutionBackend = "temporal"
)

func ResolveExecutionBackend(raw string, fallback ExecutionBackend) (ExecutionBackend, error) {
	if raw == "" {
		raw = string(fallback)
	}
	backend := ExecutionBackend(raw)
	if backend != ExecutionBackendPostgres && backend != ExecutionBackendTemporal {
		return "", fmt.Errorf("workflow: unsupported execution backend %q", raw)
	}
	return backend, nil
}

// StartRequest carries the immutable definition and execution snapshot needed
// to start a pinned Run. Tenant and workspace identity are carried in ctx.
type StartRequest struct {
	RunID            RunID           `json:"run_id"`
	FlowID           string          `json:"flow_id"`
	FlowName         string          `json:"flow_name"`
	FlowVersion      int64           `json:"flow_version"`
	StartNode        string          `json:"start_node"`
	TriggerID        string          `json:"trigger_id"`
	Definition       json.RawMessage `json:"definition"`
	Inputs           json.RawMessage `json:"inputs"`
	ExecutionContext json.RawMessage `json:"execution_context"`
	ExecutionBackend string          `json:"execution_backend,omitempty"`
	OccurredAt       time.Time       `json:"occurred_at"`
}

// Signal is a durable message delivered to a Run. SignalID and DedupKey retain
// the caller's idempotency identity across retries.
type Signal struct {
	SignalID   string          `json:"signal_id"`
	Name       string          `json:"name"`
	DedupKey   string          `json:"dedup_key"`
	Payload    json.RawMessage `json:"payload"`
	OccurredAt time.Time       `json:"occurred_at"`
}

type RunView struct {
	RunID        RunID     `json:"run_id"`
	FlowName     string    `json:"flow_name"`
	FlowVersion  int64     `json:"flow_version"`
	Status       string    `json:"status"`
	LastEventSeq int64     `json:"last_event_seq"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// Backend is the only execution control surface that API, Channel and Agent
// callers may use. Tenant, budget and policy scope must be restored from ctx.
type Backend interface {
	Start(context.Context, StartRequest) (RunID, error)
	Signal(context.Context, RunID, Signal) error
	Cancel(context.Context, RunID, string) error
	Query(context.Context, RunID) (RunView, error)
}
