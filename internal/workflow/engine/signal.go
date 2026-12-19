package engine

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/kalandramo/lantai/internal/execctx"
	store "github.com/kalandramo/lantai/internal/workflow/store/gen"
)

var ErrInvalidSignal = errors.New("engine: invalid signal")

// ReceiveSignal durably records an external signal for the Run in ExecContext.
// The returned bool is false for a duplicate delivery. Matching and applying
// the interpreter transition remain the responsibility of the event processor.
func ReceiveSignal(ctx context.Context, db TransactionSource, name, dedupKey string, payload json.RawMessage, receivedAt time.Time) (bool, error) {
	if name == "" || dedupKey == "" || receivedAt.IsZero() || !json.Valid(payload) {
		return false, ErrInvalidSignal
	}
	ec, err := execctx.FromContext(ctx)
	if err != nil {
		return false, err
	}
	tenantID, err := parseUUID(ec.TenantID)
	if err != nil {
		return false, err
	}
	runID, err := parseUUID(ec.RunID)
	if err != nil {
		return false, err
	}
	identity, err := json.Marshal([]string{ec.TenantID, ec.RunID, name, dedupKey})
	if err != nil {
		return false, err
	}
	inserted := false
	err = pgx.BeginTxFunc(ctx, db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		q := store.New(tx)
		if err := q.SetLocalTenant(ctx, ec.TenantID); err != nil {
			return err
		}
		if _, err := q.SignalTargetRun(ctx, store.SignalTargetRunParams{TenantID: tenantID, RunID: runID}); err != nil {
			return err
		}
		rows, err := q.InsertSignal(ctx, store.InsertSignalParams{
			SignalID: uuidOf(derivedUUID("signal:" + string(identity))),
			TenantID: tenantID, RunID: runID, Name: name, DedupKey: dedupKey,
			Payload: payload, ReceivedAt: ts(receivedAt),
		})
		if err != nil {
			return err
		}
		inserted = rows == 1
		return nil
	})
	return inserted, err
}
