package platform

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/kalandramo/lantai/internal/workflow/engine"
	"github.com/kalandramo/lantai/internal/workflow/port"
)

// WorkflowBackendRouter owns the mixed deployment boundary. Start chooses a
// backend from the request, while all later control operations choose from the
// immutable binding persisted for that Run.
type WorkflowBackendRouter struct {
	db             engine.TransactionSource
	postgres       port.Backend
	temporal       port.Backend
	defaultBackend port.ExecutionBackend
}

func NewWorkflowBackendRouter(db engine.TransactionSource, postgres, temporal port.Backend, defaultBackend port.ExecutionBackend) (*WorkflowBackendRouter, error) {
	if db == nil || postgres == nil || temporal == nil {
		return nil, errors.New("platform: mixed workflow backend requires database, PostgreSQL, and Temporal backends")
	}
	resolved, err := port.ResolveExecutionBackend(string(defaultBackend), port.ExecutionBackendPostgres)
	if err != nil {
		return nil, err
	}
	return &WorkflowBackendRouter{db: db, postgres: postgres, temporal: temporal, defaultBackend: resolved}, nil
}

var _ port.Backend = (*WorkflowBackendRouter)(nil)
var _ transactionalWorkflowBackend = (*WorkflowBackendRouter)(nil)

func (r *WorkflowBackendRouter) Start(ctx context.Context, req port.StartRequest) (port.RunID, error) {
	backend, err := r.resolveStartBackend(req.ExecutionBackend)
	if err != nil {
		return "", err
	}
	req.ExecutionBackend = string(backend)
	return r.backend(backend).Start(ctx, req)
}

func (r *WorkflowBackendRouter) startTx(ctx context.Context, tx pgx.Tx, req port.StartRequest) (port.RunID, error) {
	backend, err := r.resolveStartBackend(req.ExecutionBackend)
	if err != nil {
		return "", err
	}
	req.ExecutionBackend = string(backend)
	if transactional, ok := r.backend(backend).(transactionalWorkflowBackend); ok {
		return transactional.startTx(ctx, tx, req)
	}
	// Temporal owns its durable backend marker before ExecuteWorkflow. The
	// caller's transaction still commits the channel receipt around this call.
	return r.backend(backend).Start(ctx, req)
}

func (r *WorkflowBackendRouter) Signal(ctx context.Context, runID port.RunID, signal port.Signal) error {
	backend, err := r.lookupBackend(ctx, runID)
	if err != nil {
		return err
	}
	return r.backend(backend).Signal(ctx, runID, signal)
}

func (r *WorkflowBackendRouter) Cancel(ctx context.Context, runID port.RunID, reason string) error {
	backend, err := r.lookupBackend(ctx, runID)
	if err != nil {
		return err
	}
	return r.backend(backend).Cancel(ctx, runID, reason)
}

func (r *WorkflowBackendRouter) Query(ctx context.Context, runID port.RunID) (port.RunView, error) {
	backend, err := r.lookupBackend(ctx, runID)
	if err != nil {
		return port.RunView{}, err
	}
	return r.backend(backend).Query(ctx, runID)
}

func (r *WorkflowBackendRouter) resolveStartBackend(raw string) (port.ExecutionBackend, error) {
	return port.ResolveExecutionBackend(raw, r.defaultBackend)
}

func (r *WorkflowBackendRouter) lookupBackend(ctx context.Context, runID port.RunID) (port.ExecutionBackend, error) {
	if _, err := runScope(ctx, runID); err != nil {
		return "", err
	}
	raw, err := engine.LookupRunBackend(ctx, r.db, string(runID))
	if errors.Is(err, engine.ErrRunBackendNotFound) {
		// Runs created before 0015 are PostgreSQL runs by definition.
		return port.ExecutionBackendPostgres, nil
	}
	if err != nil {
		return "", err
	}
	backend, err := port.ResolveExecutionBackend(raw, r.defaultBackend)
	if err != nil {
		return "", fmt.Errorf("platform: invalid persisted Run backend: %w", err)
	}
	return backend, nil
}

func (r *WorkflowBackendRouter) backend(backend port.ExecutionBackend) port.Backend {
	if backend == port.ExecutionBackendTemporal {
		return r.temporal
	}
	return r.postgres
}
