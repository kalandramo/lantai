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
	ec, err := execctx.NodeFromContext(ctx)
	if err != nil {
		return fmt.Errorf("%w: incomplete execution context", ErrCapabilityPolicyDenied)
	}
	tenantID, err := uuid.Parse(ec.TenantID)
	if err != nil || tenantID.String() != ec.TenantID {
		return fmt.Errorf("%w: invalid tenant", ErrCapabilityPolicyDenied)
	}
	policyID, version, err := parsePolicyVersion(ec.PolicyVer)
	if err != nil {
		return fmt.Errorf("%w: invalid pinned policy version", ErrCapabilityPolicyDenied)
	}
	tx, err := a.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("%w: policy store unavailable", ErrCapabilityPolicyDenied)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "SELECT set_config('lantai.tenant_id', $1, true)", ec.TenantID); err != nil {
		return fmt.Errorf("%w: tenant scope unavailable", ErrCapabilityPolicyDenied)
	}
	var raw []byte
	err = tx.QueryRow(ctx, `
SELECT document
  FROM cp.policies
 WHERE tenant_id = $1 AND policy_id = $2 AND version = $3`, tenantID, policyID, version).Scan(&raw)
	if err != nil {
		return fmt.Errorf("%w: pinned policy unavailable", ErrCapabilityPolicyDenied)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("%w: policy read commit failed", ErrCapabilityPolicyDenied)
	}
	return authorizeCapabilityPolicy(ctx, raw, ec, manifest)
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
	if manifest.RequiresApproval {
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
		if rule.RequiresApproval {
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
