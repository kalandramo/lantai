// Package broker defines the sole capability invocation boundary for Agent
// runtime and workflow task execution.
package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

type SideEffectKind string

const (
	SideEffectNone    SideEffectKind = "none"
	SideEffectQuery   SideEffectKind = "query"
	SideEffectCommand SideEffectKind = "command"
)

type ErrorClass string

const (
	ErrorRetryable      ErrorClass = "retryable"
	ErrorFatal          ErrorClass = "fatal"
	ErrorPolicyDenied   ErrorClass = "policy_denied"
	ErrorOutcomeUnknown ErrorClass = "outcome_unknown"
)

// Broker is the only route for capability calls. Implementations validate
// ExecContext, policy, budget, input/output schemas, idempotency, rate limits,
// credential projection, redaction, and audit before returning.
type Broker interface {
	Invoke(context.Context, CapabilityRef, json.RawMessage, string) (Result, error)
	Compensate(context.Context, CapabilityRef, Result) error
}

type CapabilityRef struct {
	Name    string
	Version int
}

type Result struct {
	Output     json.RawMessage
	SideEffect SideEffectKind
	AuditRef   string
	// IdempotencyKey binds compensation evidence to the successful source call.
	IdempotencyKey string `json:"idempotency_key,omitempty"`
}

// InvocationError carries the stable failure class expected by the workflow
// retry policy. Unknown implementations should wrap this type rather than
// exposing transport or connector details to the workflow engine.
type InvocationError struct {
	Class   ErrorClass
	Code    string
	Message string
	Cause   error
}

func (e *InvocationError) Error() string {
	if e == nil {
		return "capability broker: invocation failed"
	}
	if e.Code != "" {
		return fmt.Sprintf("capability broker: %s: %s", e.Code, e.Message)
	}
	if e.Message != "" {
		return "capability broker: " + e.Message
	}
	return "capability broker: invocation failed"
}

func (e *InvocationError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

var ErrInvalidInvocationError = errors.New("capability broker: invalid invocation error")

func (e *InvocationError) Validate() error {
	if e == nil {
		return ErrInvalidInvocationError
	}
	switch e.Class {
	case ErrorRetryable, ErrorFatal, ErrorPolicyDenied, ErrorOutcomeUnknown:
	default:
		return fmt.Errorf("%w: unknown class %q", ErrInvalidInvocationError, e.Class)
	}
	if e.Code == "" {
		return fmt.Errorf("%w: empty code", ErrInvalidInvocationError)
	}
	if len(e.Code) > 64 {
		return fmt.Errorf("%w: code exceeds 64 characters", ErrInvalidInvocationError)
	}
	if len(e.Message) > 1024 {
		return fmt.Errorf("%w: message exceeds 1024 characters", ErrInvalidInvocationError)
	}
	return nil
}
