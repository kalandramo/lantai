package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/kalandramo/lantai/internal/execctx"
	"github.com/kalandramo/lantai/internal/workflow/dsl"
	"github.com/kalandramo/lantai/internal/workflow/engine"
	"github.com/kalandramo/lantai/internal/workflow/interpreter"
	store "github.com/kalandramo/lantai/internal/workflow/store/gen"
	"github.com/kalandramo/lantai/pkg/cel"
)

var ErrFlowVersionNotFound = errors.New("platform: pinned FlowVersion not found")

// NewWorkflowFlowResolver loads only the immutable FlowVersion pinned by a Run.
// Tenant and workspace identity come from ExecContext and are applied both to
// the SQL predicate and PostgreSQL RLS before the definition is read.
func NewWorkflowFlowResolver(db engine.TransactionSource) engine.FlowResolver {
	runtime, runtimeErr := cel.NewRuntime()
	return func(ctx context.Context, name string, version int64) (*interpreter.Flow, error) {
		if runtimeErr != nil {
			return nil, fmt.Errorf("platform: create CEL runtime: %w", runtimeErr)
		}
		ec, err := execctx.FromContext(ctx)
		if err != nil {
			return nil, err
		}
		if name == "" || version < 1 {
			return nil, fmt.Errorf("platform: invalid pinned flow %q@%d", name, version)
		}
		var definition []byte
		err = pgx.BeginTxFunc(ctx, db, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
			if err := store.New(tx).SetLocalTenant(ctx, ec.TenantID); err != nil {
				return err
			}
			return tx.QueryRow(ctx,
				"SELECT fv.definition FROM cp.flows AS f "+
					"JOIN cp.flow_versions AS fv ON fv.tenant_id = f.tenant_id AND fv.flow_id = f.flow_id "+
					"WHERE f.tenant_id = $1::uuid AND f.workspace_id = $2::uuid AND f.name = $3 AND fv.version = $4",
				ec.TenantID, ec.WorkspaceID, name, version).Scan(&definition)
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("%w: %s@%d", ErrFlowVersionNotFound, name, version)
		}
		if err != nil {
			return nil, err
		}
		return compileStoredFlowWithChecker(definition, name, version, runtime)
	}
}

func compileStoredFlow(definition []byte, name string, version int64) (*interpreter.Flow, error) {
	return compileStoredFlowWithChecker(definition, name, version, cel.NewLite())
}

func compileStoredFlowWithChecker(definition []byte, name string, version int64, checker dsl.ExprChecker) (*interpreter.Flow, error) {
	var flow dsl.Flow
	if err := json.Unmarshal(definition, &flow); err != nil {
		return nil, fmt.Errorf("platform: decode stored flow: %w", err)
	}
	if flow.Metadata.Name != name {
		return nil, fmt.Errorf("platform: stored flow name %q differs from requested name %q", flow.Metadata.Name, name)
	}
	if findings := dsl.Check(&flow, dsl.Options{Expr: checker}); dsl.HasError(findings) {
		for _, finding := range findings {
			if finding.Level == dsl.LevelError {
				return nil, fmt.Errorf("platform: stored FlowVersion fails DSL validation: %s", finding)
			}
		}
	}
	compiled, err := engine.Compile(&flow, version)
	if err != nil {
		return nil, fmt.Errorf("platform: compile stored FlowVersion: %w", err)
	}
	return compiled, nil
}
