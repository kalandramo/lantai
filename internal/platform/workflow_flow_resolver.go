package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/kalandramo/lantai/internal/execctx"
	"github.com/kalandramo/lantai/internal/workflow/dsl"
	"github.com/kalandramo/lantai/internal/workflow/engine"
	"github.com/kalandramo/lantai/internal/workflow/interpreter"
	store "github.com/kalandramo/lantai/internal/workflow/store/gen"
	"github.com/kalandramo/lantai/pkg/cel"
)

var ErrFlowVersionNotFound = errors.New("platform: pinned FlowVersion not found")

const flowResolverCacheCapacity = 256

// flowResolverCache stores compiled, published FlowVersions. FlowVersion rows
// are append-only, so a tenant/workspace/name/version key is immutable after
// the first successful load and can be safely shared by all task workers.
type flowResolverCache struct {
	mu      sync.RWMutex
	entries map[flowResolverCacheKey]*interpreter.Flow
	order   []flowResolverCacheKey
}

type flowResolverCacheKey struct {
	tenantID, workspaceID, name string
	version                     int64
}

func newFlowResolverCache() *flowResolverCache {
	return &flowResolverCache{entries: make(map[flowResolverCacheKey]*interpreter.Flow)}
}

func (c *flowResolverCache) get(key flowResolverCacheKey) (*interpreter.Flow, bool) {
	c.mu.RLock()
	flow, ok := c.entries[key]
	c.mu.RUnlock()
	return flow, ok
}

func (c *flowResolverCache) put(key flowResolverCacheKey, flow *interpreter.Flow) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.entries[key]; exists {
		return
	}
	if len(c.order) >= flowResolverCacheCapacity {
		oldest := c.order[0]
		delete(c.entries, oldest)
		c.order = c.order[1:]
	}
	c.entries[key] = flow
	c.order = append(c.order, key)
}

// NewWorkflowFlowResolver loads only the immutable FlowVersion pinned by a Run.
// Tenant and workspace identity come from ExecContext and are applied both to
// the SQL predicate and PostgreSQL RLS before the definition is read.
func NewWorkflowFlowResolver(db engine.TransactionSource) engine.FlowResolver {
	runtime, runtimeErr := cel.NewRuntime()
	cache := newFlowResolverCache()
	var loadMu sync.Mutex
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
		key := flowResolverCacheKey{tenantID: ec.TenantID, workspaceID: ec.WorkspaceID, name: name, version: version}
		if flow, ok := cache.get(key); ok {
			return flow, nil
		}
		// Serialize misses so a fresh worker pool does not issue the same immutable
		// catalog query and compile concurrently for every first task.
		loadMu.Lock()
		defer loadMu.Unlock()
		if flow, ok := cache.get(key); ok {
			return flow, nil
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
		flow, err := compileStoredFlowWithChecker(definition, name, version, runtime)
		if err != nil {
			return nil, err
		}
		cache.put(key, flow)
		return flow, nil
	}
}

func compileStoredFlow(definition []byte, name string, version int64) (*interpreter.Flow, error) {
	return compileStoredFlowAt(definition, name, version, "")
}

func compileStoredFlowAt(definition []byte, name string, version int64, start string) (*interpreter.Flow, error) {
	return compileStoredFlowWithCheckerAndStart(definition, name, version, cel.NewLite(), start)
}

func compileStoredFlowWithChecker(definition []byte, name string, version int64, checker dsl.ExprChecker) (*interpreter.Flow, error) {
	return compileStoredFlowWithCheckerAndStart(definition, name, version, checker, "")
}

func compileStoredFlowWithCheckerAndStart(definition []byte, name string, version int64, checker dsl.ExprChecker, start string) (*interpreter.Flow, error) {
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
	var compiled *interpreter.Flow
	var err error
	if start == "" {
		compiled, err = engine.Compile(&flow, version)
	} else {
		compiled, err = engine.CompileWithStart(&flow, version, start)
	}
	if err != nil {
		return nil, fmt.Errorf("platform: compile stored FlowVersion: %w", err)
	}
	return compiled, nil
}
