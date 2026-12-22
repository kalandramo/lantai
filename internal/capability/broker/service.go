package broker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/kalandramo/lantai/internal/capability/catalog"
	"github.com/kalandramo/lantai/internal/execctx"
)

var ErrCapabilityNotFound = errors.New("broker: capability version not found")
var ErrIdempotencyConflict = errors.New("broker: idempotency key belongs to another request")
var ErrBudgetChargeConflict = errors.New("broker: budget charge belongs to another request")
var ErrBudgetExhausted = errors.New("broker: budget exhausted")

// All tenant scoped ports derive identity and the pinned policy version from
// ExecContext. None may replace it with the current/latest policy.
type Catalog interface {
	Get(context.Context, CapabilityRef) (*catalog.Capability, error)
}
type Authorizer interface {
	Authorize(context.Context, catalog.Manifest) error
}

// CompensationProof is concrete with private fields: callers cannot fabricate
// evidence by implementing getters through an embedded interface.
type CompensationProof struct {
	source         CapabilityRef
	sourceManifest catalog.Manifest
	sourceResult   Result
	target         CapabilityRef
	targetInput    json.RawMessage
	targetKey      string
	scope          execctx.ExecContext
}

func (p *CompensationProof) Source() CapabilityRef { return p.source }
func (p *CompensationProof) SourceManifest() catalog.Manifest {
	raw, _ := json.Marshal(p.sourceManifest)
	var manifest catalog.Manifest
	_ = json.Unmarshal(raw, &manifest)
	return manifest
}
func (p *CompensationProof) SourceResult() Result {
	result := p.sourceResult
	result.Output = bytes.Clone(result.Output)
	return result
}
func (p *CompensationProof) Target() CapabilityRef        { return p.target }
func (p *CompensationProof) TargetInput() json.RawMessage { return bytes.Clone(p.targetInput) }
func (p *CompensationProof) TargetKey() string            { return p.targetKey }

// ValidFor binds evidence to its execution identity. Recovery may use another
// node or attempt, but cannot change tenant, Run, principal or pinned policy.
func (p *CompensationProof) ValidFor(ctx context.Context) bool {
	ec, err := execctx.NodeFromContext(ctx)
	return p != nil && err == nil && p.targetKey != "" &&
		ec.TenantID == p.scope.TenantID && ec.WorkspaceID == p.scope.WorkspaceID &&
		ec.RunID == p.scope.RunID && ec.Principal == p.scope.Principal && ec.PolicyVer == p.scope.PolicyVer
}

// CompensationAuthorizer may authorize approval-required capabilities only
// when the source invocation can be verified from durable execution evidence.
type CompensationAuthorizer interface {
	AuthorizeCompensation(context.Context, catalog.Manifest, *CompensationProof) error
}
type BudgetLedger interface {
	Consume(context.Context, BudgetCharge) error
}

// BudgetCharge is the durable identity of one logical capability call.
type BudgetCharge struct {
	Capability     CapabilityRef
	IdempotencyKey string
	InputHash      [32]byte
	Reserved       time.Duration
}
type Limiter interface {
	Allow(context.Context, catalog.Manifest) error
}
type Provider interface {
	Invoke(context.Context, catalog.Manifest, json.RawMessage, string) (json.RawMessage, error)
}
type Providers interface {
	Resolve(context.Context, catalog.Manifest) (Provider, error)
}
type CompensationMapper interface {
	Map(context.Context, catalog.Compensation, Result) (json.RawMessage, error)
}

type AuditRecord struct {
	Capability            string `json:"capability"`
	Outcome               string `json:"outcome"`
	ErrorCode             string `json:"error_code,omitempty"`
	IdempotencyKey        string `json:"idempotency_key,omitempty"`
	CompensationSource    string `json:"compensation_source,omitempty"`
	CompensationSourceKey string `json:"compensation_source_key,omitempty"`
}
type Auditor interface {
	Record(context.Context, AuditRecord) (string, error)
}

// Invocation is a fenced acquisition. Acquired is true only for a caller that
// may reach the provider. InputHash binds a key to its original request. The
// ledger must reject mismatching hashes, never reclaim a command without a
// provider idempotency guarantee, and never reuse failed/unvalidated output.
type Invocation struct {
	Acquired bool
	Token    string
	Status   string
	Result   Result
}
type InvocationLedger interface {
	Acquire(context.Context, CapabilityRef, string, [32]byte) (Invocation, error)
	Succeed(context.Context, CapabilityRef, string, string, Result) error
	Fail(context.Context, CapabilityRef, string, string, ErrorClass) error
}

// Service implements the C6 invocation pipeline. Providers receive the exact
// caller key, so a crash between an external effect and ledger commit can be
// recovered using the target system's idempotency guarantee.
type Service struct {
	Catalog            Catalog
	Authorizer         Authorizer
	Budget             BudgetLedger
	Limiter            Limiter
	Providers          Providers
	Ledger             InvocationLedger
	Audit              Auditor
	CompensationMapper CompensationMapper
}

var _ Broker = (*Service)(nil)

func (s *Service) Invoke(ctx context.Context, ref CapabilityRef, input json.RawMessage, key string) (Result, error) {
	return s.invoke(ctx, ref, input, key, nil)
}

func (s *Service) invoke(ctx context.Context, ref CapabilityRef, input json.RawMessage, key string, compensation *CompensationProof) (Result, error) {
	if compensation != nil {
		ctx = context.WithValue(ctx, compensationAuditSourceKey{}, compensation)
	}
	ec, err := execctx.NodeFromContext(ctx)
	if err != nil {
		return Result{}, invocationError(ErrorFatal, "incomplete_context", err)
	}
	if err := validatePorts(s); err != nil {
		return Result{}, invocationError(ErrorFatal, "broker_unavailable", err)
	}
	if !(catalog.Ref{Name: ref.Name, Version: ref.Version}).Valid() {
		return Result{}, s.fail(ctx, ref, key, ErrorFatal, "invalid_capability_ref", nil)
	}
	capability, err := s.Catalog.Get(ctx, ref)
	if err != nil || capability == nil {
		return Result{}, s.fail(ctx, ref, key, ErrorFatal, "capability_not_found", err)
	}
	m := capability.Manifest()
	if m.Kind != "invoke" || m.Name != ref.Name || m.Version != ref.Version {
		return Result{}, s.fail(ctx, ref, key, ErrorFatal, "capability_not_found", ErrCapabilityNotFound)
	}
	callCtx, cancel := context.WithDeadline(ctx, ec.Deadline)
	defer cancel()
	if err := callCtx.Err(); err != nil {
		return Result{}, s.fail(ctx, ref, key, ErrorRetryable, "deadline_elapsed", err)
	}
	// Authorize checks the Run's fixed PolicyVer and approval evidence. A
	// manifest's approval requirement is satisfied only by this decision.
	var authorizationErr error
	if compensation != nil {
		compensator, ok := s.Authorizer.(CompensationAuthorizer)
		if !ok {
			authorizationErr = errors.New("compensation authorization unavailable")
		} else {
			authorizationErr = compensator.AuthorizeCompensation(callCtx, m, compensation)
		}
	} else {
		authorizationErr = s.Authorizer.Authorize(callCtx, m)
	}
	if authorizationErr != nil {
		return Result{}, s.fail(ctx, ref, key, ErrorPolicyDenied, "policy_denied", authorizationErr)
	}
	// Budget is charged before schema validation by contract. Hash the exact
	// request bytes so malformed input still consumes the attempted reservation.
	budgetKey := key
	if budgetKey == "" {
		budgetKey = fmt.Sprintf("%s/%s/%s@%d", ec.RunID, ec.NodeID, ref.Name, ref.Version)
	}
	if err := s.Budget.Consume(callCtx, BudgetCharge{
		Capability: ref, IdempotencyKey: budgetKey, InputHash: sha256.Sum256(input), Reserved: capability.Timeout(),
	}); err != nil {
		code := "budget_store_failed"
		class := ErrorRetryable
		if errors.Is(err, ErrBudgetExhausted) {
			code, class = "budget_exhausted", ErrorPolicyDenied
		} else if errors.Is(err, ErrBudgetChargeConflict) {
			code, class = "budget_charge_conflict", ErrorFatal
		}
		return Result{}, s.fail(ctx, ref, key, class, code, err)
	}
	if err := capability.ValidateInput(input); err != nil {
		return Result{}, s.fail(ctx, ref, key, ErrorFatal, "input_schema_invalid", err)
	}
	if err := s.Limiter.Allow(callCtx, m); err != nil {
		return Result{}, s.fail(ctx, ref, key, ErrorRetryable, "rate_limited", err)
	}
	deduplicate := m.SideEffect == "command" && m.Idempotency == "key"
	var claim Invocation
	if deduplicate {
		if key == "" {
			return Result{}, s.fail(ctx, ref, key, ErrorFatal, "idempotency_key_required", nil)
		}
		fingerprint, err := inputFingerprint(input)
		if err != nil {
			return Result{}, s.fail(ctx, ref, key, ErrorFatal, "input_schema_invalid", err)
		}
		claim, err = s.Ledger.Acquire(callCtx, ref, key, fingerprint)
		if err != nil {
			if errors.Is(err, ErrIdempotencyConflict) {
				return Result{}, s.fail(ctx, ref, key, ErrorFatal, "idempotency_conflict", err)
			}
			return Result{}, s.fail(ctx, ref, key, ErrorRetryable, "idempotency_store_failed", err)
		}
		if !claim.Acquired {
			if claim.Status == "failed" {
				return Result{}, s.fail(ctx, ref, key, ErrorFatal, "previous_invocation_failed", nil)
			}
			if claim.Status != "succeeded" {
				return Result{}, s.fail(ctx, ref, key, ErrorRetryable, "invocation_in_flight", nil)
			}
			if claim.Result.SideEffect != SideEffectCommand || capability.ValidateOutput(claim.Result.Output) != nil {
				return Result{}, s.fail(ctx, ref, key, ErrorFatal, "invalid_stored_result", nil)
			}
			return s.auditSuccess(ctx, ref, key, claim.Result)
		}
		if claim.Token == "" {
			return Result{}, s.fail(ctx, ref, key, ErrorFatal, "invalid_invocation_claim", nil)
		}
	}
	provider, err := s.Providers.Resolve(callCtx, m)
	if err != nil || provider == nil {
		return Result{}, s.finishFailure(callCtx, ref, key, claim, ErrorFatal, "provider_unavailable", err)
	}
	deadline := time.Now().Add(capability.Timeout())
	if ec.Deadline.Before(deadline) {
		deadline = ec.Deadline
	}
	if inherited, ok := callCtx.Deadline(); ok && inherited.Before(deadline) {
		deadline = inherited
	}
	ec.Deadline = deadline
	providerCtx, err := execctx.Inject(callCtx, ec)
	if err != nil {
		return Result{}, s.finishFailure(callCtx, ref, key, claim, ErrorFatal, "incomplete_context", err)
	}
	providerCtx, stop := context.WithDeadline(providerCtx, deadline)
	defer stop()
	output, err := provider.Invoke(providerCtx, m, bytes.Clone(input), key)
	if err == nil {
		err = providerCtx.Err()
	}
	if err != nil {
		class, code := classifyProviderError(err, m)
		return Result{}, s.finishFailure(callCtx, ref, key, claim, class, code, err)
	}
	if err := capability.ValidateOutput(output); err != nil {
		return Result{}, s.finishFailure(callCtx, ref, key, claim, ErrorFatal, "output_schema_invalid", err)
	}
	result := Result{Output: bytes.Clone(output), SideEffect: SideEffectKind(m.SideEffect), IdempotencyKey: key}
	if deduplicate {
		if err := s.Ledger.Succeed(callCtx, ref, key, claim.Token, result); err != nil {
			return Result{}, s.fail(ctx, ref, key, ErrorOutcomeUnknown, "idempotency_commit_failed", err)
		}
	}
	return s.auditSuccess(ctx, ref, key, result)
}

func (s *Service) Compensate(ctx context.Context, ref CapabilityRef, result Result) error {
	ec, err := execctx.NodeFromContext(ctx)
	if err != nil {
		return invocationError(ErrorFatal, "incomplete_context", err)
	}
	if err := validatePorts(s); err != nil {
		return invocationError(ErrorFatal, "broker_unavailable", err)
	}
	capability, err := s.Catalog.Get(ctx, ref)
	if err != nil || capability == nil {
		return s.fail(ctx, ref, "", ErrorFatal, "capability_not_found", err)
	}
	m := capability.Manifest()
	if m.Name != ref.Name || m.Version != ref.Version || m.SideEffect != "command" || result.SideEffect != SideEffectCommand || m.Compensate == nil {
		return s.fail(ctx, ref, "", ErrorFatal, "not_compensable", nil)
	}
	if s.CompensationMapper == nil {
		return s.fail(ctx, ref, "", ErrorFatal, "compensation_mapping_unavailable", nil)
	}
	if err := capability.ValidateOutput(result.Output); err != nil {
		return s.fail(ctx, ref, "", ErrorFatal, "invalid_compensation_result", err)
	}
	target, err := catalog.ParseRef(m.Compensate.Capability)
	if err != nil {
		return s.fail(ctx, ref, "", ErrorFatal, "invalid_compensator", err)
	}
	input, err := s.CompensationMapper.Map(ctx, *m.Compensate, result)
	if err != nil {
		return s.fail(ctx, ref, "", ErrorFatal, "compensation_mapping_failed", err)
	}
	// Canonical source identity remains stable across recovery nodes and attempts.
	identity, _ := json.Marshal([]string{capabilityName(ref), result.IdempotencyKey, target.String()})
	digest := sha256.Sum256(identity)
	key := fmt.Sprintf("%s:compensate:%x", ec.RunID, digest)
	targetRef := CapabilityRef{Name: target.Name, Version: target.Version}
	result.Output = bytes.Clone(result.Output)
	authorization := &CompensationProof{
		source: ref, sourceManifest: m, sourceResult: result, target: targetRef,
		targetInput: bytes.Clone(input), targetKey: key, scope: ec,
	}
	_, err = s.invoke(ctx, targetRef, input, key, authorization)
	return err
}

func validatePorts(s *Service) error {
	if s == nil || s.Catalog == nil || s.Authorizer == nil || s.Budget == nil || s.Limiter == nil || s.Providers == nil || s.Ledger == nil || s.Audit == nil {
		return errors.New("broker: all call ports are required")
	}
	return nil
}
func (s *Service) finishFailure(ctx context.Context, ref CapabilityRef, key string, claim Invocation, class ErrorClass, code string, cause error) error {
	if claim.Acquired && claim.Token != "" {
		if err := s.Ledger.Fail(ctx, ref, key, claim.Token, class); err != nil {
			cause = errors.Join(cause, err)
			if class != ErrorPolicyDenied && class != ErrorFatal {
				class, code = ErrorOutcomeUnknown, "idempotency_commit_failed"
			}
		}
	}
	return s.fail(ctx, ref, key, class, code, cause)
}
func (s *Service) fail(ctx context.Context, ref CapabilityRef, key string, class ErrorClass, code string, cause error) error {
	if _, err := s.recordAudit(ctx, AuditRecord{Capability: capabilityName(ref), Outcome: string(class), ErrorCode: code, IdempotencyKey: key, CompensationSource: compensationAuditSource(ctx), CompensationSourceKey: compensationAuditSourceID(ctx)}); err != nil {
		cause = errors.Join(cause, err)
	}
	return invocationError(class, code, cause)
}
func (s *Service) auditSuccess(ctx context.Context, ref CapabilityRef, key string, result Result) (Result, error) {
	auditRef, err := s.recordAudit(ctx, AuditRecord{Capability: capabilityName(ref), Outcome: "succeeded", IdempotencyKey: key, CompensationSource: compensationAuditSource(ctx), CompensationSourceKey: compensationAuditSourceID(ctx)})
	if err != nil || auditRef == "" {
		class := ErrorRetryable
		if result.SideEffect == SideEffectCommand {
			class = ErrorOutcomeUnknown
		}
		return Result{}, invocationError(class, "audit_write_failed", err)
	}
	result.AuditRef = auditRef
	result.Output = bytes.Clone(result.Output)
	return result, nil
}

type compensationAuditSourceKey struct{}

func compensationAuditSource(ctx context.Context) string {
	proof, _ := ctx.Value(compensationAuditSourceKey{}).(*CompensationProof)
	if proof == nil {
		return ""
	}
	return capabilityName(proof.source)
}
func compensationAuditSourceID(ctx context.Context) string {
	proof, _ := ctx.Value(compensationAuditSourceKey{}).(*CompensationProof)
	if proof == nil {
		return ""
	}
	return proof.sourceResult.IdempotencyKey
}
func (s *Service) recordAudit(ctx context.Context, event AuditRecord) (string, error) {
	// Audit remains available if the provider consumed the invocation deadline.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	return s.Audit.Record(ctx, event)
}
func invocationError(class ErrorClass, code string, cause error) error {
	return &InvocationError{Class: class, Code: code, Message: code, Cause: cause}
}
func capabilityName(ref CapabilityRef) string { return fmt.Sprintf("%s@%d", ref.Name, ref.Version) }
func classifyProviderError(err error, m catalog.Manifest) (ErrorClass, string) {
	var invocation *InvocationError
	if errors.As(err, &invocation) && invocation.Validate() == nil {
		return invocation.Class, invocation.Code
	}
	if m.SideEffect == "command" {
		return ErrorOutcomeUnknown, "provider_outcome_unknown"
	}
	return ErrorRetryable, "provider_failed"
}
func inputFingerprint(raw json.RawMessage) ([32]byte, error) {
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return [32]byte{}, err
	}
	normalized, err := json.Marshal(value)
	if err != nil {
		return [32]byte{}, err
	}
	return sha256.Sum256(normalized), nil
}
