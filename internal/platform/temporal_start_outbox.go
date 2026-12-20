package platform

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/kalandramo/bald/api"
	"github.com/kalandramo/lantai/internal/execctx"
	"github.com/kalandramo/lantai/internal/workflow/engine"
	"github.com/kalandramo/lantai/internal/workflow/port"
)

const (
	defaultTemporalStartBatch = 32
	temporalStartLease        = 30 * time.Second
)

func enqueueTemporalStartTx(ctx context.Context, tx pgx.Tx, req port.StartRequest) error {
	ec, err := execctx.FromContext(ctx)
	if err != nil || ec.TenantID == "" || tx == nil {
		return fmt.Errorf("platform: Temporal start outbox requires tenant-scoped transaction: %w", execctx.ErrIncompleteContext)
	}
	encoded, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("marshal Temporal start request: %w", err)
	}
	hash := sha256.Sum256(encoded)
	var storedHash []byte
	err = tx.QueryRow(ctx, "SELECT request_hash FROM wf.temporal_start_outbox WHERE tenant_id = $1::uuid AND run_id = $2::uuid", ec.TenantID, req.RunID).Scan(&storedHash)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("load Temporal start outbox row: %w", err)
	}
	if err == nil {
		if string(storedHash) != string(hash[:]) {
			return errors.New("platform: Temporal start outbox request changed for an existing Run")
		}
		return nil
	}
	_, err = tx.Exec(ctx, "INSERT INTO wf.temporal_start_outbox (tenant_id, run_id, request, request_hash, next_attempt_at, created_at) VALUES ($1::uuid, $2::uuid, $3::jsonb, $4, clock_timestamp(), clock_timestamp())", ec.TenantID, req.RunID, encoded, hash[:])
	if err != nil {
		return fmt.Errorf("enqueue Temporal start: %w", err)
	}
	return nil
}

type temporalStartOutboxConfig struct {
	db             engine.TransactionSource
	backend        *TemporalWorkflowBackend
	workerID       string
	pollInterval   time.Duration
	deadline       time.Duration
	batch          int32
	onCycleFailure func(error)
}

func NewTemporalStartOutboxWorker(cfg temporalStartOutboxConfig) (api.Component, error) {
	if cfg.db == nil || cfg.backend == nil || cfg.workerID == "" {
		return nil, errors.New("platform: Temporal start outbox requires database, backend, and worker identity")
	}
	if cfg.pollInterval <= 0 {
		cfg.pollInterval = defaultSchedulerInterval
	}
	if cfg.deadline <= 0 {
		cfg.deadline = defaultWorkerDeadline
	}
	if cfg.batch <= 0 {
		cfg.batch = defaultTemporalStartBatch
	}
	if cfg.batch > 100 {
		return nil, errors.New("platform: Temporal start outbox batch cannot exceed 100")
	}
	return &temporalStartOutboxWorker{cfg: cfg}, nil
}

type temporalStartOutboxWorker struct {
	cfg    temporalStartOutboxConfig
	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
}

func (w *temporalStartOutboxWorker) Name() string { return "temporal-start-outbox" }

func (w *temporalStartOutboxWorker) Start(parent context.Context) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.done != nil {
		return errors.New("platform: Temporal start outbox already started")
	}
	ctx, cancel := context.WithCancel(context.WithoutCancel(parent))
	w.cancel = cancel
	w.done = make(chan struct{})
	go w.loop(ctx)
	return nil
}

func (w *temporalStartOutboxWorker) Dispose(ctx context.Context) error {
	w.mu.Lock()
	cancel, done := w.cancel, w.done
	w.mu.Unlock()
	if cancel == nil || done == nil {
		return nil
	}
	cancel()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (w *temporalStartOutboxWorker) loop(ctx context.Context) {
	defer close(w.done)
	for ctx.Err() == nil {
		worked, err := w.runCycle(ctx)
		if err != nil && ctx.Err() == nil && w.cfg.onCycleFailure != nil {
			w.cfg.onCycleFailure(err)
		}
		if worked && err == nil {
			continue
		}
		timer := time.NewTimer(w.cfg.pollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (w *temporalStartOutboxWorker) runCycle(ctx context.Context) (bool, error) {
	selectionCtx, cancel := context.WithTimeout(ctx, w.cfg.deadline)
	defer cancel()
	tenantID, err := NextSchedulerTenant(selectionCtx, w.cfg.db)
	if errors.Is(err, ErrNoActiveSchedulerTenants) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	tenantCtx, err := injectWorkerTenantContext(ctx, tenantID, w.cfg.workerID, w.cfg.deadline, "temporal-start")
	if err != nil {
		return false, err
	}
	rows, err := claimTemporalStarts(tenantCtx, w.cfg.db, w.cfg.workerID, w.cfg.batch)
	if err != nil {
		return false, err
	}
	for _, row := range rows {
		startCtx, err := temporalStartContext(tenantCtx, row.request, w.cfg.deadline)
		if err == nil {
			_, err = w.cfg.backend.Start(startCtx, row.request)
		}
		if err != nil {
			if releaseErr := releaseTemporalStart(tenantCtx, w.cfg.db, row.runID, w.cfg.workerID, err); releaseErr != nil {
				return false, errors.Join(err, releaseErr)
			}
			return false, fmt.Errorf("start Temporal Run %s: %w", row.runID, err)
		}
		if err := markTemporalStartStarted(tenantCtx, w.cfg.db, row.runID, w.cfg.workerID); err != nil {
			return false, err
		}
	}
	return len(rows) > 0, nil
}

type temporalStartOutboxRow struct {
	runID   port.RunID
	request port.StartRequest
}

func claimTemporalStarts(ctx context.Context, db engine.TransactionSource, workerID string, batch int32) ([]temporalStartOutboxRow, error) {
	ec, err := execctx.FromContext(ctx)
	if err != nil {
		return nil, err
	}
	tenantID := ec.TenantID
	rows := make([]temporalStartOutboxRow, 0, batch)
	err = pgx.BeginTxFunc(ctx, db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT set_config('lantai.tenant_id', $1, true)", tenantID); err != nil {
			return err
		}
		result, err := tx.Query(ctx, "SELECT run_id::text, request FROM wf.temporal_start_outbox WHERE tenant_id = $1::uuid AND started_at IS NULL AND next_attempt_at <= clock_timestamp() AND (lease_until IS NULL OR lease_until < clock_timestamp()) ORDER BY next_attempt_at, created_at, run_id FOR UPDATE SKIP LOCKED LIMIT $2", tenantID, batch)
		if err != nil {
			return err
		}
		pending := make([]temporalStartOutboxRow, 0, batch)
		for result.Next() {
			var runID string
			var raw []byte
			if err := result.Scan(&runID, &raw); err != nil {
				return err
			}
			var request port.StartRequest
			if err := json.Unmarshal(raw, &request); err != nil {
				return fmt.Errorf("decode Temporal start request: %w", err)
			}
			if request.RunID == "" {
				request.RunID = port.RunID(runID)
			}
			pending = append(pending, temporalStartOutboxRow{runID: port.RunID(runID), request: request})
		}
		result.Close()
		if err := result.Err(); err != nil {
			return err
		}
		for _, row := range pending {
			if _, err := tx.Exec(ctx, "UPDATE wf.temporal_start_outbox SET attempts = attempts + 1, lease_owner = $3, lease_until = clock_timestamp() + $4 * interval '1 second' WHERE tenant_id = $1::uuid AND run_id = $2::uuid", tenantID, row.runID, workerID, temporalStartLease.Seconds()); err != nil {
				return err
			}
			rows = append(rows, row)
		}
		return nil
	})
	return rows, err
}

func markTemporalStartStarted(ctx context.Context, db engine.TransactionSource, runID port.RunID, workerID string) error {
	ec, err := execctx.FromContext(ctx)
	if err != nil {
		return err
	}
	tenantID := ec.TenantID
	return pgx.BeginTxFunc(ctx, db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT set_config('lantai.tenant_id', $1, true)", tenantID); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, "UPDATE wf.temporal_start_outbox SET started_at = clock_timestamp(), lease_owner = NULL, lease_until = NULL, last_error = NULL WHERE tenant_id = $1::uuid AND run_id = $2::uuid AND lease_owner = $3", tenantID, runID, workerID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return errors.New("platform: Temporal start outbox lease was lost")
		}
		return nil
	})
}

func releaseTemporalStart(ctx context.Context, db engine.TransactionSource, runID port.RunID, workerID string, startErr error) error {
	ec, err := execctx.FromContext(ctx)
	if err != nil {
		return err
	}
	tenantID := ec.TenantID
	message := startErr.Error()
	if len(message) > 2000 {
		message = message[:2000]
	}
	return pgx.BeginTxFunc(ctx, db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT set_config('lantai.tenant_id', $1, true)", tenantID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "UPDATE wf.temporal_start_outbox SET next_attempt_at = clock_timestamp() + LEAST(60, GREATEST(1, attempts * attempts)) * interval '1 second', lease_owner = NULL, lease_until = NULL, last_error = $4 WHERE tenant_id = $1::uuid AND run_id = $2::uuid AND lease_owner = $3", tenantID, runID, workerID, message)
		return err
	})
}

func temporalStartContext(parent context.Context, request port.StartRequest, deadline time.Duration) (context.Context, error) {
	ctx, err := execctx.RestoreRunSnapshot(context.WithoutCancel(parent), request.ExecutionContext)
	if err != nil {
		return nil, err
	}
	ec, err := execctx.FromContext(ctx)
	if err != nil {
		return nil, err
	}
	ec.Deadline = time.Now().Add(deadline)
	return execctx.Inject(ctx, ec)
}

func injectWorkerTenantContext(parent context.Context, tenantID, workerID string, deadline time.Duration, tracePrefix string) (context.Context, error) {
	ec := execctx.ExecContext{
		TenantID: tenantID, WorkspaceID: tenantID,
		Principal: execctx.Principal{ID: workerID, Kind: execctx.PrincipalService},
		TraceID:   tracePrefix + "-" + workerID + "-" + strconv.FormatInt(time.Now().UnixNano(), 10),
		PolicyVer: defaultWorkerPolicyVersion, DataClass: execctx.DataClassInternal,
		Deadline: time.Now().Add(deadline),
	}
	return execctx.Inject(parent, ec)
}
