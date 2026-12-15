package engine

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/kalandramo/lantai/internal/execctx"
)

func TestProcessDueTimersRejectsInvalidInputsBeforeDatabaseAccess(t *testing.T) {
	for _, batch := range []int32{0, maxDueTimerBatch + 1} {
		if _, err := ProcessDueTimers(t.Context(), nil, func(context.Context, pgx.Tx, DueTimer) error { return nil }, batch); !errors.Is(err, ErrInvalidTimerBatch) {
			t.Fatalf("batch %d should be rejected before database access: %v", batch, err)
		}
	}
	if _, err := ProcessDueTimers(t.Context(), nil, nil, 1); !errors.Is(err, ErrNilTimerFirer) {
		t.Fatalf("nil timer firer should be rejected before database access: %v", err)
	}
	if _, err := ProcessDueTimers(t.Context(), nil, func(context.Context, pgx.Tx, DueTimer) error { return nil }, 1); !errors.Is(err, execctx.ErrIncompleteContext) {
		t.Fatalf("missing ExecContext should be rejected before database access: %v", err)
	}
}
