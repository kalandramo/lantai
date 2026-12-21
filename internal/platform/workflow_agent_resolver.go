package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	agentruntime "github.com/kalandramo/lantai/internal/agent/runtime"
	"github.com/kalandramo/lantai/internal/capability/broker"
	"github.com/kalandramo/lantai/internal/execctx"
	"github.com/kalandramo/lantai/internal/workflow/engine"
	store "github.com/kalandramo/lantai/internal/workflow/store/gen"
)

type AgentModelResolver func(context.Context, json.RawMessage) (string, error)
type AgentOutputSchemaResolver func(context.Context, string) (json.RawMessage, error)
type AgentCapabilityResolver func(context.Context, broker.CapabilityRef) (broker.SideEffectKind, error)

// NewWorkflowAgentDefinitionResolver loads the immutable version under the Run
// tenant/workspace RLS context. Model policy and schema references are resolved
// through platform supplied catalogs.
func NewWorkflowAgentDefinitionResolver(db engine.TransactionSource, model AgentModelResolver, schema AgentOutputSchemaResolver, capability AgentCapabilityResolver) engine.AgentDefinitionResolver {
	return func(ctx context.Context, name string, version int64) (agentruntime.Definition, error) {
		ec, err := execctx.FromContext(ctx)
		if err != nil {
			return agentruntime.Definition{}, err
		}
		if db == nil || model == nil || schema == nil || capability == nil || name == "" || version < 1 {
			return agentruntime.Definition{}, errors.New("platform: incomplete Agent resolver")
		}
		var id string
		var raw []byte
		err = pgx.BeginTxFunc(ctx, db, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
			if err := store.New(tx).SetLocalTenant(ctx, ec.TenantID); err != nil {
				return err
			}
			return tx.QueryRow(ctx, "SELECT av.agent_id::text, av.definition FROM cp.agent_defs ad JOIN cp.agent_versions av ON av.tenant_id=ad.tenant_id AND av.agent_id=ad.agent_id WHERE ad.tenant_id=$1::uuid AND ad.workspace_id=$2::uuid AND ad.name=$3 AND av.version=$4", ec.TenantID, ec.WorkspaceID, name, version).Scan(&id, &raw)
		})
		if err != nil {
			return agentruntime.Definition{}, fmt.Errorf("platform: load pinned AgentVersion %s@%d: %w", name, version, err)
		}
		var doc struct {
			ModelPolicy struct {
				Primary json.RawMessage `json:"primary"`
			} `json:"model_policy"`
			Capabilities []string `json:"capabilities"`
			Limits       struct {
				MaxSteps  int     `json:"max_steps"`
				MaxTools  int     `json:"max_tool_calls"`
				MaxTokens int64   `json:"max_tokens"`
				MaxCost   float64 `json:"max_cost_cny"`
				Timeout   string  `json:"timeout"`
			} `json:"limits"`
			Output struct {
				Schema            string `json:"schema"`
				OnSchemaViolation struct {
					Retry int `json:"retry"`
				} `json:"on_schema_violation"`
			} `json:"output"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			return agentruntime.Definition{}, err
		}
		modelName, err := model(ctx, doc.ModelPolicy.Primary)
		if err != nil {
			return agentruntime.Definition{}, err
		}
		outputSchema, err := schema(ctx, doc.Output.Schema)
		if err != nil {
			return agentruntime.Definition{}, err
		}
		timeout, err := time.ParseDuration(doc.Limits.Timeout)
		if err != nil {
			return agentruntime.Definition{}, fmt.Errorf("platform: invalid Agent timeout: %w", err)
		}
		if math.IsNaN(doc.Limits.MaxCost) || math.IsInf(doc.Limits.MaxCost, 0) || doc.Limits.MaxCost <= 0 || doc.Limits.MaxCost >= float64(math.MaxInt64)/1_000_000 {
			return agentruntime.Definition{}, errors.New("platform: invalid Agent cost limit")
		}
		tools := make([]agentruntime.Tool, 0, len(doc.Capabilities))
		for _, ref := range doc.Capabilities {
			name, version := parseCapabilityReference(ref)
			if name == "" || version < 1 {
				return agentruntime.Definition{}, fmt.Errorf("platform: invalid Agent capability reference %q", ref)
			}
			ref := broker.CapabilityRef{Name: name, Version: version}
			sideEffect, err := capability(ctx, ref)
			if err != nil {
				return agentruntime.Definition{}, err
			}
			if sideEffect != broker.SideEffectQuery {
				return agentruntime.Definition{}, fmt.Errorf("platform: Agent capability %s@%d is not read-only", name, version)
			}
			tools = append(tools, agentruntime.Tool{Capability: ref, SideEffect: sideEffect})
		}
		return agentruntime.Definition{ID: id, Version: version, Model: modelName, SchemaRef: doc.Output.Schema, Tools: tools, OutputSchema: outputSchema, Limits: agentruntime.Limits{MaxSteps: doc.Limits.MaxSteps, MaxToolCalls: doc.Limits.MaxTools, MaxTokens: doc.Limits.MaxTokens, MaxCostMicroCNY: int64(math.Ceil(doc.Limits.MaxCost * 1_000_000)), Timeout: timeout, SchemaRetries: doc.Output.OnSchemaViolation.Retry}}, nil
	}
}

func parseCapabilityReference(ref string) (string, int) {
	name, versionText, ok := strings.Cut(ref, "@")
	if !ok || name == "" || strings.TrimSpace(name) != name || strings.Contains(versionText, "@") {
		return "", 0
	}
	version, err := strconv.Atoi(versionText)
	if err != nil || version < 1 {
		return "", 0
	}
	return name, version
}
