// Package runtime runs bounded Agent activities without performing IO itself.
package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/kalandramo/lantai/internal/capability/broker"
	"github.com/kalandramo/lantai/internal/execctx"
)

var (
	ErrInvalidDefinition = errors.New("agent runtime: invalid definition")
	ErrInvalidInput      = errors.New("agent runtime: invalid input")
	ErrModelUnavailable  = errors.New("agent runtime: model unavailable")
	ErrBudgetExceeded    = errors.New("agent runtime: budget exceeded")
	ErrToolNotAllowed    = errors.New("agent runtime: tool not allowed")
	ErrOutputInvalid     = errors.New("agent runtime: output schema invalid")
	ErrStepLimit         = errors.New("agent runtime: step limit exceeded")
	ErrToolLimit         = errors.New("agent runtime: tool call limit exceeded")
)

// Limits are immutable values from the pinned AgentVersion. All numeric limits
// are required and positive; schema retries may be zero.
type Limits struct {
	MaxSteps        int
	MaxToolCalls    int
	MaxTokens       int64
	MaxCostMicroCNY int64
	Timeout         time.Duration
	SchemaRetries   int
}

// Definition is the execution subset of a published AgentVersion.
type Definition struct {
	ID           string
	Version      int64
	Model        string
	SchemaRef    string
	Tools        []Tool
	OutputSchema json.RawMessage
	Limits       Limits
}

// Tool binds a whitelisted capability to its published effect class. Agent
// activities only execute read-only capabilities; commands remain workflow
// nodes so approval and compensation stay explicit in the DSL.
type Tool struct {
	Capability broker.CapabilityRef
	SideEffect broker.SideEffectKind
}

// ToolCall is an untrusted request returned by a model. Runtime validates its
// capability against Definition before passing it to Broker.
type ToolCall struct {
	Capability string          `json:"capability"`
	Input      json.RawMessage `json:"input"`
}

// Message is a bounded continuation item passed back to the injected model.
type Message struct {
	Kind       string          `json:"kind"`
	Content    json.RawMessage `json:"content,omitempty"`
	Capability string          `json:"capability,omitempty"`
	ErrorCode  string          `json:"error_code,omitempty"`
}

// Request describes one deterministic model step. Remaining budgets are hard
// ceilings for this call, not hints.
type Request struct {
	AgentID               string
	AgentVersion          int64
	Model                 string
	Input                 json.RawMessage
	Messages              []Message
	Step                  int
	RemainingTokens       int64
	RemainingCostMicroCNY int64
	Deadline              time.Time
}

// Response contains exactly one of Output or ToolCalls. Provider usage is
// charged before any output is accepted.
type Response struct {
	Output          json.RawMessage
	ToolCalls       []ToolCall
	TokensIn        int64
	TokensOut       int64
	CostMicroCNY    int64
	ProviderModelID string
}

// Model is supplied by platform assembly. Implementations must honor context.
type Model interface {
	Complete(context.Context, Request) (Response, error)
}

// OutputValidator validates JSON against the schema pinned by AgentVersion.
type OutputValidator interface {
	Validate(context.Context, json.RawMessage, json.RawMessage) error
}

// ToolSummary deliberately contains no raw input or output.
type ToolSummary struct {
	Capability string `json:"capability"`
	Outcome    string `json:"outcome"`
	AuditRef   string `json:"audit_ref,omitempty"`
}

// StepEvent follows the C10 agent.step envelope and carries bounded metadata
// only, never prompt, input, output, credentials, or provider errors.
type StepEvent struct {
	SchemaVersion int           `json:"schema_version"`
	NodeID        string        `json:"node_id"`
	Attempt       int           `json:"attempt"`
	Step          int           `json:"step"`
	Model         string        `json:"model"`
	BlobRef       string        `json:"blob_ref"`
	TokensIn      int64         `json:"tokens_in"`
	TokensOut     int64         `json:"tokens_out"`
	CostMicroCNY  int64         `json:"cost_micro_cny"`
	ToolCalls     []ToolSummary `json:"tool_calls,omitempty"`
	ContentHash   string        `json:"content_hash"`
	Outcome       string        `json:"outcome"`
}

// Result is the final validated structured output and the ordered replay
// summaries produced during this activity.
type Result struct {
	Output       json.RawMessage
	TokensIn     int64
	TokensOut    int64
	CostMicroCNY int64
	ToolCalls    int
	Events       []StepEvent
}

// Runtime owns no transport or persistence. The platform injects Model and
// Validator; all capability operations go through the Broker interface.
type Runtime struct {
	Model     Model
	Broker    broker.Broker
	Validator OutputValidator
}

func (r *Runtime) Execute(ctx context.Context, definition Definition, input json.RawMessage) (Result, error) {
	if r == nil || r.Model == nil || r.Validator == nil || r.Broker == nil {
		return Result{}, fmt.Errorf("%w: missing runtime dependency", ErrInvalidDefinition)
	}
	ec, err := execctx.FromContext(ctx)
	if err != nil || !ec.IsNodeScoped() {
		return Result{}, fmt.Errorf("%w: complete node ExecContext required", ErrInvalidDefinition)
	}
	if err := validateDefinition(definition); err != nil {
		return Result{}, err
	}
	if !json.Valid(input) {
		return Result{}, ErrInvalidInput
	}
	if ec.Deadline.IsZero() {
		return Result{}, fmt.Errorf("%w: execution deadline required", ErrInvalidDefinition)
	}
	const maxDurationMillis = int64((1<<63 - 1) / int64(time.Millisecond))
	if ec.Budget.RemainingMS <= 0 || ec.Budget.RemainingMS > maxDurationMillis {
		return Result{}, ErrBudgetExceeded
	}
	activityTimeout := min(definition.Limits.Timeout, time.Duration(ec.Budget.RemainingMS)*time.Millisecond)
	baseCtx, cancel := context.WithDeadline(ctx, ec.Deadline)
	callCtx, timeoutCancel := context.WithTimeout(baseCtx, activityTimeout)
	defer cancel()
	defer timeoutCancel()
	deadline, ok := callCtx.Deadline()
	if !ok {
		return Result{}, fmt.Errorf("%w: execution deadline required", ErrInvalidDefinition)
	}
	if err := callCtx.Err(); err != nil {
		return Result{}, err
	}
	if deadline.IsZero() {
		return Result{}, context.DeadlineExceeded
	}

	// Run snapshot budgets and AgentVersion limits both constrain this activity.
	// Shared cross-activity accounting remains with the existing Broker/provider
	// boundaries; this runtime never invents a second mutable budget ledger.
	maxTokens := min(definition.Limits.MaxTokens, ec.Budget.RemainingTokens)
	maxCost := min(definition.Limits.MaxCostMicroCNY, ec.Budget.RemainingCostMicroCNY)
	maxToolCalls := min(definition.Limits.MaxToolCalls, int(ec.Budget.RemainingCalls))
	if maxTokens <= 0 || maxCost <= 0 || maxToolCalls < 0 {
		return Result{}, ErrBudgetExceeded
	}
	out := Result{}
	messages := make([]Message, 0)
	schemaRetries := 0
	for step := 1; step <= definition.Limits.MaxSteps; step++ {
		if err := callCtx.Err(); err != nil {
			return out, err
		}
		remainingTokens := maxTokens - out.TokensIn - out.TokensOut
		remainingCost := maxCost - out.CostMicroCNY
		if remainingTokens <= 0 || remainingCost <= 0 {
			return out, ErrBudgetExceeded
		}
		response, err := r.Model.Complete(callCtx, Request{
			AgentID: definition.ID, AgentVersion: definition.Version, Model: definition.Model, Input: input,
			Messages: append([]Message(nil), messages...), Step: step, RemainingTokens: remainingTokens,
			RemainingCostMicroCNY: remainingCost, Deadline: deadline,
		})
		if err != nil {
			return out, fmt.Errorf("%w: %v", ErrModelUnavailable, err)
		}
		if response.TokensIn < 0 || response.TokensOut < 0 || response.CostMicroCNY < 0 ||
			response.TokensIn > remainingTokens || response.TokensOut > remainingTokens-response.TokensIn || response.CostMicroCNY > remainingCost {
			return out, ErrBudgetExceeded
		}
		out.TokensIn += response.TokensIn
		out.TokensOut += response.TokensOut
		out.CostMicroCNY += response.CostMicroCNY
		modelName := response.ProviderModelID
		if modelName == "" {
			modelName = definition.Model
		}
		event := StepEvent{SchemaVersion: 1, NodeID: ec.NodeID, Attempt: ec.Attempt, Step: step, Model: bounded(modelName, 128), TokensIn: response.TokensIn, TokensOut: response.TokensOut, CostMicroCNY: response.CostMicroCNY, ContentHash: hashBytes([]byte(fmt.Sprintf("agent-step:%s:%d", ec.NodeID, step)))}
		if len(response.ToolCalls) > 0 && len(response.Output) > 0 {
			return out, fmt.Errorf("%w: response contains output and tools", ErrModelUnavailable)
		}
		if len(response.ToolCalls) > 0 {
			if out.ToolCalls+len(response.ToolCalls) > maxToolCalls {
				return out, ErrToolLimit
			}
			for index, tool := range response.ToolCalls {
				ref, err := parseCapabilityRef(tool.Capability)
				toolDef, allowed := findTool(definition.Tools, ref)
				if err != nil || !allowed || toolDef.SideEffect != broker.SideEffectQuery {
					event.ToolCalls = append(event.ToolCalls, ToolSummary{Capability: bounded(tool.Capability, 128), Outcome: "denied"})
					event.Outcome = "tool_not_allowed"
					out.Events = append(out.Events, event)
					return out, ErrToolNotAllowed
				}
				if !json.Valid(tool.Input) {
					return out, ErrInvalidInput
				}
				key := toolIdempotencyKey(ec, definition, step, index+1)
				result, err := r.Broker.Invoke(callCtx, ref, tool.Input, key)
				if err != nil {
					event.ToolCalls = append(event.ToolCalls, ToolSummary{Capability: capabilityName(ref), Outcome: "failed"})
					event.Outcome = "tool_failed"
					out.Events = append(out.Events, event)
					return out, err
				}
				out.ToolCalls++
				event.ContentHash = hashBytes(result.Output)
				event.ToolCalls = append(event.ToolCalls, ToolSummary{Capability: capabilityName(ref), Outcome: "succeeded", AuditRef: result.AuditRef})
				messages = append(messages, Message{Kind: "tool_result", Capability: capabilityName(ref), Content: append(json.RawMessage(nil), result.Output...)})
			}
			event.Outcome = "tools_invoked"
			out.Events = append(out.Events, event)
			continue
		}
		if !json.Valid(response.Output) {
			event.Outcome = "output_invalid"
			out.Events = append(out.Events, event)
			return out, ErrOutputInvalid
		}
		hash := sha256.Sum256(response.Output)
		event.ContentHash = hex.EncodeToString(hash[:])
		if err := r.Validator.Validate(callCtx, definition.OutputSchema, response.Output); err != nil {
			event.Outcome = "output_schema_invalid"
			out.Events = append(out.Events, event)
			if schemaRetries >= definition.Limits.SchemaRetries {
				return out, fmt.Errorf("%w: retry limit reached", ErrOutputInvalid)
			}
			schemaRetries++
			messages = append(messages, Message{Kind: "output_schema_error", ErrorCode: "output_schema_invalid"})
			continue
		}
		event.Outcome = "succeeded"
		out.Events = append(out.Events, event)
		out.Output = append(json.RawMessage(nil), response.Output...)
		return out, nil
	}
	return out, ErrStepLimit
}

func validateDefinition(definition Definition) error {
	limits := definition.Limits
	if definition.ID == "" || definition.Version < 1 || definition.Model == "" || !json.Valid(definition.OutputSchema) || limits.MaxSteps < 1 || limits.MaxToolCalls < 0 || limits.MaxTokens < 1 || limits.MaxCostMicroCNY < 1 || limits.Timeout <= 0 || limits.SchemaRetries < 0 || limits.SchemaRetries >= limits.MaxSteps {
		return ErrInvalidDefinition
	}
	seen := make(map[string]struct{}, len(definition.Tools))
	for _, tool := range definition.Tools {
		ref := tool.Capability
		if ref.Name == "" || ref.Version < 1 || tool.SideEffect != broker.SideEffectQuery {
			return ErrInvalidDefinition
		}
		if _, ok := seen[capabilityName(ref)]; ok {
			return ErrInvalidDefinition
		}
		seen[capabilityName(ref)] = struct{}{}
	}
	return nil
}

func parseCapabilityRef(value string) (broker.CapabilityRef, error) {
	name, version, ok := strings.Cut(value, "@")
	if !ok || name == "" || strings.Contains(version, "@") {
		return broker.CapabilityRef{}, ErrToolNotAllowed
	}
	var v int
	if _, err := fmt.Sscanf(version, "%d", &v); err != nil || v < 1 || fmt.Sprintf("%d", v) != version {
		return broker.CapabilityRef{}, ErrToolNotAllowed
	}
	return broker.CapabilityRef{Name: name, Version: v}, nil
}

func findTool(tools []Tool, candidate broker.CapabilityRef) (Tool, bool) {
	for _, tool := range tools {
		if tool.Capability == candidate {
			return tool, true
		}
	}
	return Tool{}, false
}

func capabilityName(ref broker.CapabilityRef) string {
	return fmt.Sprintf("%s@%d", ref.Name, ref.Version)
}

func toolIdempotencyKey(ec execctx.ExecContext, definition Definition, step, index int) string {
	identity := fmt.Sprintf("%s/%s/%s@%d/%d/%d", ec.RunID, ec.NodeID, definition.ID, definition.Version, step, index)
	sum := sha256.Sum256([]byte(identity))
	return "agent/" + hex.EncodeToString(sum[:])
}

func bounded(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	return value[:limit]
}

func hashBytes(value []byte) string {
	sum := sha256.Sum256(value)
	return hex.EncodeToString(sum[:])
}
