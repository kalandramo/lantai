package port

import (
	"context"
	"encoding/json"
	"time"
)

type RunID string

// StartRequest carries the immutable definition and execution snapshot needed
// to start a pinned Run. Tenant and workspace identity are carried in ctx.
type StartRequest struct {
	RunID            RunID           `json:"run_id"`
	FlowID           string          `json:"flow_id"`
	FlowName         string          `json:"flow_name"`
	FlowVersion      int64           `json:"flow_version"`
	TriggerID        string          `json:"trigger_id"`
	Definition       json.RawMessage `json:"definition"`
	Inputs           json.RawMessage `json:"inputs"`
	ExecutionContext json.RawMessage `json:"execution_context"`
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
