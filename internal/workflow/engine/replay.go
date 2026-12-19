package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/kalandramo/lantai/internal/execctx"
	"github.com/kalandramo/lantai/internal/workflow/interpreter"
	store "github.com/kalandramo/lantai/internal/workflow/store/gen"
)

var ErrReplayIdentityMismatch = errors.New("engine: replay identity differs from execution context")

// ReadRunEvents reads one tenant's immutable event chain in sequence order.
func ReadRunEvents(ctx context.Context, db TransactionSource) ([]interpreter.PersistedEvent, error) {
	ec, err := execctx.FromContext(ctx)
	if err != nil {
		return nil, err
	}
	if ec.RunID == "" {
		return nil, fmt.Errorf("%w: RunID is required", execctx.ErrIncompleteContext)
	}
	tenantID, err := parseUUID(ec.TenantID)
	if err != nil {
		return nil, err
	}
	runID, err := parseUUID(ec.RunID)
	if err != nil {
		return nil, err
	}
	opCtx, cancel := context.WithDeadline(ctx, ec.Deadline)
	defer cancel()
	var events []interpreter.PersistedEvent
	err = pgx.BeginTxFunc(opCtx, db, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		q := store.New(tx)
		if err := q.SetLocalTenant(opCtx, ec.TenantID); err != nil {
			return err
		}
		rows, err := q.ListRunEventsForReplay(opCtx, store.ListRunEventsForReplayParams{TenantID: tenantID, RunID: runID})
		if err != nil {
			return err
		}
		chain := make([]eventChainRow, 0, len(rows))
		for _, row := range rows {
			chain = append(chain, eventChainRow{seq: row.Seq, typ: row.Type, schemaVersion: row.SchemaVersion, payload: []byte(row.Payload), prevHash: row.PrevHash, hash: row.Hash})
			events = append(events, interpreter.PersistedEvent{
				Seq: row.Seq, Type: row.Type, SchemaVersion: int(row.SchemaVersion),
				OccurredAt: row.CreatedAt.Time, Payload: json.RawMessage(row.Payload),
			})
		}
		return verifyEventChain(chain)
	})
	if err != nil {
		return nil, err
	}
	return events, nil
}

// ErrInvalidEventChain indicates that a persisted event is missing, reordered,
// or no longer matches the CR-20 hash chain. Replay must fail closed.
var ErrInvalidEventChain = errors.New("engine: persisted event hash chain is invalid")

type eventChainRow struct {
	seq           int64
	typ           string
	schemaVersion int16
	payload       []byte
	prevHash      []byte
	hash          []byte
}

func verifyEventChain(rows []eventChainRow) error {
	prev := make([]byte, 32)
	for i, row := range rows {
		if row.seq != int64(i+1) || !equalBytes(row.prevHash, prev) || len(row.hash) != 32 {
			return fmt.Errorf("%w at seq %d", ErrInvalidEventChain, row.seq)
		}
		// Schema 0 predates canonical hashing of the jsonb payload. PostgreSQL
		// does not preserve the original byte encoding, so only its link can be
		// checked. New versioned rows are checked against their persisted JSONB.
		if row.schemaVersion > 0 && !equalBytes(row.hash, chainHash(prev, row.seq, row.typ, row.payload)) {
			return fmt.Errorf("%w at seq %d", ErrInvalidEventChain, row.seq)
		}
		prev = row.hash
	}
	return nil
}

func equalBytes(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// ReplayRun restores interpreter state from the immutable event chain. initial
// must be the zero-sequence state for the pinned FlowVersion; replay discards
// generated commands and performs no database writes.
func ReplayRun(ctx context.Context, db TransactionSource, it *interpreter.Interpreter, initial interpreter.State, flow *interpreter.Flow) (interpreter.State, error) {
	if it == nil || flow == nil {
		return interpreter.State{}, fmt.Errorf("engine: replay requires interpreter and flow")
	}
	ec, err := execctx.FromContext(ctx)
	if err != nil {
		return interpreter.State{}, err
	}
	if ec.RunID != initial.RunID || ec.TenantID != initial.TenantID {
		return interpreter.State{}, ErrReplayIdentityMismatch
	}
	if initial.Seq != 0 {
		return interpreter.State{}, fmt.Errorf("engine: replay initial state must have seq=0")
	}
	events, err := ReadRunEvents(ctx, db)
	if err != nil {
		return interpreter.State{}, err
	}
	return it.ReplayPersisted(initial, events, flow)
}
