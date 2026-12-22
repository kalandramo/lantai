package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/types"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kalandramo/lantai/internal/capability/broker"
	"github.com/kalandramo/lantai/internal/capability/catalog"
	"github.com/kalandramo/lantai/internal/execctx"
)

var ErrCapabilityPolicyDenied = errors.New("platform: capability policy denied")

const (
	maxPolicyDocumentBytes = 1 << 20
	maxPolicyRules         = 256
	maxPolicyExpression    = 4096
)

type CapabilityPolicyAuthorizer struct {
	db *pgxpool.Pool
}

func NewCapabilityPolicyAuthorizer(db *pgxpool.Pool) (*CapabilityPolicyAuthorizer, error) {
	if db == nil {
		return nil, errors.New("platform: capability policy authorizer requires database")
	}
	return &CapabilityPolicyAuthorizer{db: db}, nil
}

func (a *CapabilityPolicyAuthorizer) Authorize(ctx context.Context, manifest catalog.Manifest) error {
	ec, raw, err := a.pinnedPolicy(ctx)
	if err != nil {
		return err
	}
	return authorizeCapabilityPolicy(ctx, raw, ec, manifest)
}

func (a *CapabilityPolicyAuthorizer) AuthorizeCompensation(ctx context.Context, manifest catalog.Manifest, evidence *broker.CompensationProof) error {
	ec, raw, err := a.pinnedPolicy(ctx)
	if err != nil {
		return err
	}
	if err := a.verifyCompensationEvidence(ctx, ec, manifest, evidence); err != nil {
		return fmt.Errorf("%w: invalid compensation evidence: %w", ErrCapabilityPolicyDenied, err)
	}
	return authorizeCapabilityPolicyWithEvidence(ctx, raw, ec, manifest, true)
}

func (a *CapabilityPolicyAuthorizer) pinnedPolicy(ctx context.Context) (execctx.ExecContext, []byte, error) {
	ec, err := execctx.NodeFromContext(ctx)
	if err != nil {
		return execctx.ExecContext{}, nil, fmt.Errorf("%w: incomplete execution context", ErrCapabilityPolicyDenied)
	}
	tenantID, err := uuid.Parse(ec.TenantID)
	if err != nil || tenantID.String() != ec.TenantID {
		return execctx.ExecContext{}, nil, fmt.Errorf("%w: invalid tenant", ErrCapabilityPolicyDenied)
	}
	policyID, version, err := parsePolicyVersion(ec.PolicyVer)
	if err != nil {
		return execctx.ExecContext{}, nil, fmt.Errorf("%w: invalid pinned policy version", ErrCapabilityPolicyDenied)
	}
	tx, err := a.db.Begin(ctx)
	if err != nil {
		return execctx.ExecContext{}, nil, fmt.Errorf("%w: policy store unavailable", ErrCapabilityPolicyDenied)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "SELECT set_config('lantai.tenant_id', $1, true)", ec.TenantID); err != nil {
		return execctx.ExecContext{}, nil, fmt.Errorf("%w: tenant scope unavailable", ErrCapabilityPolicyDenied)
	}
	var raw []byte
	err = tx.QueryRow(ctx, `
SELECT document
  FROM cp.policies
 WHERE tenant_id = $1 AND policy_id = $2 AND version = $3`, tenantID, policyID, version).Scan(&raw)
	if err != nil {
		return execctx.ExecContext{}, nil, fmt.Errorf("%w: pinned policy unavailable", ErrCapabilityPolicyDenied)
	}
	if err := tx.Commit(ctx); err != nil {
		return execctx.ExecContext{}, nil, fmt.Errorf("%w: policy read commit failed", ErrCapabilityPolicyDenied)
	}
	return ec, raw, nil
}

func (a *CapabilityPolicyAuthorizer) verifyCompensationEvidence(ctx context.Context, ec execctx.ExecContext, target catalog.Manifest, evidence *broker.CompensationProof) error {
	if !evidence.ValidFor(ctx) {
		return errors.New("platform: missing compensation evidence")
	}
	sourceRef := evidence.Source()
	sourceManifest := evidence.SourceManifest()
	sourceResult := evidence.SourceResult()
	targetRef := evidence.Target()
	targetInput := evidence.TargetInput()
	targetKey := evidence.TargetKey()
	if sourceRef.Name == "" || sourceRef.Version < 1 || targetRef.Name != target.Name || targetRef.Version != target.Version || targetKey == "" || sourceResult.IdempotencyKey == "" || sourceResult.SideEffect != broker.SideEffectCommand || !json.Valid(targetInput) {
		return errors.New("platform: incomplete compensation evidence")
	}
	if sourceManifest.Name != sourceRef.Name || sourceManifest.Version != sourceRef.Version || sourceManifest.SideEffect != "command" || sourceManifest.Compensate == nil || sourceManifest.Compensate.Capability != fmt.Sprintf("%s@%d", target.Name, target.Version) {
		return errors.New("platform: compensation target mismatch")
	}
	expectedInput, err := (JSONPointerCompensationMapper{}).Map(ctx, *sourceManifest.Compensate, sourceResult)
	if err != nil {
		return fmt.Errorf("platform: source compensation mapping invalid: %w", err)
	}
	inputMatches, err := equalJSON(expectedInput, targetInput)
	if err != nil || !inputMatches {
		return errors.New("platform: compensation target input does not match immutable mapping")
	}
	tenantID, err := uuid.Parse(ec.TenantID)
	if err != nil || tenantID.String() != ec.TenantID {
		return errors.New("platform: invalid compensation tenant")
	}
	var runID uuid.UUID
	if runID, err = uuid.Parse(ec.RunID); err != nil || runID.String() != ec.RunID {
		return errors.New("platform: invalid compensation run")
	}
	tx, err := a.db.Begin(ctx)
	if err != nil {
		return errors.New("platform: compensation evidence store unavailable")
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "SELECT set_config('lantai.tenant_id', $1, true)", ec.TenantID); err != nil {
		return errors.New("platform: compensation tenant scope unavailable")
	}
	var raw []byte
	err = tx.QueryRow(ctx, `
SELECT result
  FROM wf.capability_invocation_ledger
 WHERE tenant_id = $1 AND run_id = $2 AND capability = $3 AND idempotency_key = $4
   AND principal_id = $5 AND policy_ver = $6 AND status = 'succeeded'`, tenantID, runID, fmt.Sprintf("%s@%d", sourceRef.Name, sourceRef.Version), sourceResult.IdempotencyKey, ec.Principal.ID, ec.PolicyVer).Scan(&raw)
	if err != nil {
		return fmt.Errorf("platform: source invocation evidence unavailable: %w", err)
	}
	var stored broker.Result
	if err := json.Unmarshal(raw, &stored); err != nil {
		return fmt.Errorf("platform: invalid source invocation evidence: %w", err)
	}
	outputMatches, err := equalJSON(stored.Output, sourceResult.Output)
	if err != nil || stored.SideEffect != broker.SideEffectCommand || stored.IdempotencyKey != sourceResult.IdempotencyKey || !outputMatches {
		return errors.New("platform: source invocation result mismatch")
	}
	if err := tx.Commit(ctx); err != nil {
		return errors.New("platform: compensation evidence read commit failed")
	}
	return nil
}

func equalJSON(left, right []byte) (bool, error) {
	canonicalize := func(raw []byte) ([]byte, error) {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		var value any
		if err := decoder.Decode(&value); err != nil {
			return nil, err
		}
		if decoder.Decode(new(any)) != io.EOF {
			return nil, errors.New("platform: trailing JSON data")
		}
		return json.Marshal(value)
	}
	canonicalLeft, err := canonicalize(left)
	if err != nil {
		return false, err
	}
	canonicalRight, err := canonicalize(right)
	if err != nil {
		return false, err
	}
	return bytes.Equal(canonicalLeft, canonicalRight), nil
}

type capabilityPolicyDocument struct {
	SchemaVersion int                    `json:"schema_version"`
	Rules         []capabilityPolicyRule `json:"rules"`
}

type capabilityPolicyRule struct {
	Effect           string `json:"effect"`
	Capability       string `json:"capability"`
	When             string `json:"when"`
	RequiresApproval bool   `json:"requires_approval,omitempty"`
}

func parsePolicyVersion(raw string) (uuid.UUID, int64, error) {
	idText, versionText, ok := strings.Cut(raw, "@")
	id, err := uuid.Parse(idText)
	version, versionErr := strconv.ParseInt(versionText, 10, 64)
	if !ok || err != nil || id.String() != idText || versionErr != nil || version < 1 || strconv.FormatInt(version, 10) != versionText {
		return uuid.Nil, 0, errors.New("invalid policy version")
	}
	return id, version, nil
}

func authorizeCapabilityPolicy(ctx context.Context, raw []byte, ec execctx.ExecContext, manifest catalog.Manifest) error {
	return authorizeCapabilityPolicyWithEvidence(ctx, raw, ec, manifest, false)
}

func authorizeCapabilityPolicyWithEvidence(ctx context.Context, raw []byte, ec execctx.ExecContext, manifest catalog.Manifest, approvalEvidence bool) error {
	if len(raw) == 0 || len(raw) > maxPolicyDocumentBytes {
		return fmt.Errorf("%w: invalid policy document size", ErrCapabilityPolicyDenied)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return fmt.Errorf("%w: invalid policy document", ErrCapabilityPolicyDenied)
	}
	var document capabilityPolicyDocument
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&document); err != nil || decoder.Decode(new(any)) != io.EOF || document.SchemaVersion != 1 || len(document.Rules) == 0 || len(document.Rules) > maxPolicyRules {
		return fmt.Errorf("%w: invalid policy document", ErrCapabilityPolicyDenied)
	}
	if manifest.RequiresApproval && !approvalEvidence {
		return fmt.Errorf("%w: approval evidence model unavailable", ErrCapabilityPolicyDenied)
	}
	capabilityRef := fmt.Sprintf("%s@%d", manifest.Name, manifest.Version)
	allowed := false
	for _, rule := range document.Rules {
		if ctx.Err() != nil {
			return fmt.Errorf("%w: policy evaluation deadline elapsed", ErrCapabilityPolicyDenied)
		}
		if rule.Effect != "allow" && rule.Effect != "deny" || rule.When == "" || len(rule.When) > maxPolicyExpression {
			return fmt.Errorf("%w: invalid policy rule", ErrCapabilityPolicyDenied)
		}
		ref, err := catalog.ParseRef(rule.Capability)
		if err != nil || ref.String() != rule.Capability {
			return fmt.Errorf("%w: invalid capability reference in policy", ErrCapabilityPolicyDenied)
		}
		matched, err := evaluateCapabilityPolicyRule(rule.When, ec, manifest)
		if err != nil {
			return fmt.Errorf("%w: policy expression failed", ErrCapabilityPolicyDenied)
		}
		if rule.Capability != capabilityRef || !matched {
			continue
		}
		if rule.RequiresApproval && !approvalEvidence {
			return fmt.Errorf("%w: approval evidence model unavailable", ErrCapabilityPolicyDenied)
		}
		if rule.Effect == "deny" {
			return ErrCapabilityPolicyDenied
		}
		allowed = true
	}
	if ctx.Err() != nil {
		return fmt.Errorf("%w: policy evaluation deadline elapsed", ErrCapabilityPolicyDenied)
	}
	if !allowed {
		return ErrCapabilityPolicyDenied
	}
	return nil
}

func evaluateCapabilityPolicyRule(source string, ec execctx.ExecContext, manifest catalog.Manifest) (bool, error) {
	env, err := cel.NewEnv(
		cel.Variable("tenant", cel.MapType(cel.StringType, cel.DynType)),
		cel.Variable("workspace", cel.MapType(cel.StringType, cel.DynType)),
		cel.Variable("run", cel.MapType(cel.StringType, cel.DynType)),
		cel.Variable("node", cel.MapType(cel.StringType, cel.DynType)),
		cel.Variable("principal", cel.MapType(cel.StringType, cel.DynType)),
		cel.Variable("capability", cel.MapType(cel.StringType, cel.DynType)),
	)
	if err != nil {
		return false, err
	}
	ast, issues := env.Compile(source)
	if issues != nil && issues.Err() != nil {
		return false, issues.Err()
	}
	if ast.OutputType() != cel.BoolType {
		return false, errors.New("policy expression must return bool")
	}
	program, err := env.Program(ast, cel.CostLimit(1000))
	if err != nil {
		return false, err
	}
	value, _, err := program.Eval(map[string]any{
		"tenant":     map[string]any{"id": ec.TenantID},
		"workspace":  map[string]any{"id": ec.WorkspaceID},
		"run":        map[string]any{"id": ec.RunID},
		"node":       map[string]any{"id": ec.NodeID},
		"principal":  map[string]any{"id": ec.Principal.ID, "kind": string(ec.Principal.Kind)},
		"capability": map[string]any{"name": manifest.Name, "version": manifest.Version, "side_effect": manifest.SideEffect, "risk": manifest.Risk, "data_class_out": manifest.DataClassOut},
	})
	if err != nil {
		return false, err
	}
	result, ok := value.(types.Bool)
	if !ok {
		return false, errors.New("policy expression did not return bool")
	}
	return bool(result), nil
}
