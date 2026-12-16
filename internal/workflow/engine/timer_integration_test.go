//go:build integration

package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kalandramo/lantai/internal/execctx"
)

func TestProcessDueTimersIsTenantScopedAtomicAndConcurrent(t *testing.T) {
	dsn := os.Getenv("LANTAI_TEST_DB_DSN")
	if dsn == "" {
		t.Fatal("LANTAI_TEST_DB_DSN is required; integration coverage must not silently skip")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	admin, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	var version int
	if err := admin.QueryRow(ctx, "SELECT current_setting('server_version_num')::int").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version < 160000 || version >= 170000 {
		t.Fatalf("expected PG16, got %d", version)
	}

	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	role := "lantai_timer_it_" + hex.EncodeToString(suffix[:])
	tenantA := "a5000000-0000-4000-8000-" + hex.EncodeToString(suffix[:6])
	tenantB := "a6000000-0000-4000-8000-" + hex.EncodeToString(suffix[:6])
	workspace := "b5000000-0000-4000-8000-" + hex.EncodeToString(suffix[:6])
	newID := func(prefix string) string { return prefix + hex.EncodeToString(suffix[2:8]) }
	ids := []string{
		newID("f7000000-0000-4000-8000-"),
		newID("f8000000-0000-4000-8000-"),
		newID("f9000000-0000-4000-8000-"),
		newID("fa000000-0000-4000-8000-"),
		newID("fb000000-0000-4000-8000-"),
		newID("fc000000-0000-4000-8000-"),
		newID("fd000000-0000-4000-8000-"),
	}
	if _, err := admin.Exec(ctx, "CREATE ROLE "+role+" NOSUPERUSER NOBYPASSRLS"); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := admin.Exec(cleanup, "DROP OWNED BY "+role); err != nil {
			t.Error(err)
		}
		if _, err := admin.Exec(cleanup, "DROP ROLE "+role); err != nil {
			t.Error(err)
		}
		if _, err := admin.Exec(cleanup, "DELETE FROM wf.timers WHERE tenant_id = ANY($1::uuid[])", []string{tenantA, tenantB}); err != nil {
			t.Error(err)
		}
		if _, err := admin.Exec(cleanup, "DELETE FROM wf.outbox WHERE tenant_id = ANY($1::uuid[]) AND topic='test.timer.fired'", []string{tenantA, tenantB}); err != nil {
			t.Error(err)
		}
	}()
	if _, err := admin.Exec(ctx, "GRANT USAGE ON SCHEMA wf TO "+role); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, "GRANT SELECT, UPDATE, DELETE ON wf.timers TO "+role); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, "GRANT INSERT ON wf.outbox TO "+role); err != nil {
		t.Fatal(err)
	}

	base := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
	for _, row := range []struct {
		id, tenant, node string
		fireAt           time.Time
	}{
		{ids[0], tenantA, "first", base},
		{ids[1], tenantA, "second", base.Add(time.Second)},
		{ids[2], tenantB, "other-tenant", base},
		{ids[3], tenantA, "future", time.Now().UTC().Add(24 * time.Hour)},
	} {
		if _, err := admin.Exec(ctx, `INSERT INTO wf.timers (timer_id,tenant_id,run_id,node_id,iteration_key,kind,fire_at)
			VALUES ($1,$2,$3,$4,'','wait',$5)`, row.id, row.tenant, ids[5], row.node, row.fireAt); err != nil {
			t.Fatal(err)
		}
	}
	ec := execctx.ExecContext{
		TenantID: tenantA, WorkspaceID: workspace,
		Principal: execctx.Principal{ID: "scheduler", Kind: execctx.PrincipalService},
		TraceID:   "timer-integration", PolicyVer: "policy-1",
		DataClass: execctx.DataClassInternal, Deadline: time.Now().Add(time.Minute),
	}
	ctx, err = execctx.Inject(ctx, ec)
	if err != nil {
		t.Fatal(err)
	}
	source := roleTransactionSource{pool: admin, role: role}
	recordTransition := func(fireCtx context.Context, tx pgx.Tx, timer DueTimer) error {
		_, err := tx.Exec(fireCtx, `INSERT INTO wf.outbox (outbox_id,tenant_id,topic,payload,created_at)
			VALUES ($1,$2,'test.timer.fired','{}'::jsonb,$3)`, timer.TimerID, tenantA, timer.FireAt)
		return err
	}
	failOnSecond := errors.New("simulated timer transition failure")
	if n, err := ProcessDueTimers(ctx, source, func(fireCtx context.Context, tx pgx.Tx, timer DueTimer) error {
		if timer.TimerID == ids[1] {
			return failOnSecond
		}
		return recordTransition(fireCtx, tx, timer)
	}, 10); n != 0 || !errors.Is(err, failOnSecond) {
		t.Fatalf("failed timer batch must roll back: fired=%d err=%v", n, err)
	}
	assertFiredCounts(ctx, t, admin, tenantA, tenantB, 0, 0)
	var transitions int
	if err := admin.QueryRow(ctx, "SELECT count(*) FROM wf.outbox WHERE tenant_id=$1 AND topic='test.timer.fired'", tenantA).Scan(&transitions); err != nil || transitions != 0 {
		t.Fatalf("failed timer transition must roll back handler writes: count=%d err=%v", transitions, err)
	}

	var fired []string
	count, err := ProcessDueTimers(ctx, source, func(fireCtx context.Context, tx pgx.Tx, timer DueTimer) error {
		fired = append(fired, timer.TimerID)
		if timer.NodeID == "" || timer.Kind != "wait" || !timer.FireAt.Before(time.Now()) {
			return fmt.Errorf("timer metadata was not preserved: %+v", timer)
		}
		return recordTransition(fireCtx, tx, timer)
	}, 10)
	if err != nil || count != 2 || !reflect.DeepEqual(fired, ids[:2]) {
		t.Fatalf("retry should process this tenant's due timers in order: count=%d fired=%v err=%v", count, fired, err)
	}
	assertFiredCounts(ctx, t, admin, tenantA, tenantB, 2, 0)
	if err := admin.QueryRow(ctx, "SELECT count(*) FROM wf.outbox WHERE tenant_id=$1 AND topic='test.timer.fired'", tenantA).Scan(&transitions); err != nil || transitions != 2 {
		t.Fatalf("successful timer transitions should commit with fired markers: count=%d err=%v", transitions, err)
	}

	if _, err := admin.Exec(ctx, `INSERT INTO wf.timers (timer_id,tenant_id,run_id,node_id,iteration_key,kind,fire_at)
		VALUES ($1,$2,$3,'cancel-current','','sla_due',$4)`, ids[6], tenantA, ids[5], base); err != nil {
		t.Fatal(err)
	}
	count, err = ProcessDueTimers(ctx, source, func(fireCtx context.Context, tx pgx.Tx, timer DueTimer) error {
		if _, err := tx.Exec(fireCtx, "DELETE FROM wf.timers WHERE tenant_id=$1 AND timer_id=$2", tenantA, timer.TimerID); err != nil {
			return err
		}
		return recordTransition(fireCtx, tx, timer)
	}, 1)
	if err != nil || count != 1 {
		t.Fatalf("timer callback may delete the currently firing row in its transaction: fired=%d err=%v", count, err)
	}
	var remaining int
	if err := admin.QueryRow(ctx, "SELECT count(*) FROM wf.timers WHERE tenant_id=$1 AND timer_id=$2", tenantA, ids[6]).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("callback delete should commit with its transition: remaining=%d err=%v", remaining, err)
	}

	for i, node := range []string{"concurrent-first", "concurrent-second"} {
		if _, err := admin.Exec(ctx, `INSERT INTO wf.timers (timer_id,tenant_id,run_id,node_id,iteration_key,kind,fire_at)
			VALUES ($1,$2,$3,$4,'','wait',$5)`, ids[i+4], tenantA, ids[5], node, base.Add(time.Duration(i+2)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	started := make(chan DueTimer, 1)
	release := make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	firstDone := make(chan error, 1)
	go func() {
		n, err := ProcessDueTimers(ctx, source, func(_ context.Context, _ pgx.Tx, timer DueTimer) error {
			started <- timer
			<-release
			return nil
		}, 1)
		if err == nil && n != 1 {
			err = fmt.Errorf("first concurrent processor fired %d timers, want 1", n)
		}
		firstDone <- err
	}()
	select {
	case first := <-started:
		if first.TimerID != ids[4] {
			t.Fatalf("first due timer order mismatch: %s", first.TimerID)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	secondCount, secondErr := ProcessDueTimers(ctx, source, func(_ context.Context, _ pgx.Tx, _ DueTimer) error { return nil }, 1)
	close(release)
	if secondErr != nil || secondCount != 1 {
		t.Fatalf("concurrent processor should skip the locked timer: fired=%d err=%v", secondCount, secondErr)
	}
	if err := <-firstDone; err != nil {
		t.Fatal(err)
	}
	assertFiredCounts(ctx, t, admin, tenantA, tenantB, 4, 0)
}

func assertFiredCounts(ctx context.Context, t *testing.T, admin *pgxpool.Pool, tenantA, tenantB string, wantA, wantB int) {
	t.Helper()
	var firedA, firedB int
	if err := admin.QueryRow(ctx, "SELECT count(*) FROM wf.timers WHERE tenant_id=$1 AND fired_at IS NOT NULL", tenantA).Scan(&firedA); err != nil {
		t.Fatal(err)
	}
	if err := admin.QueryRow(ctx, "SELECT count(*) FROM wf.timers WHERE tenant_id=$1 AND fired_at IS NOT NULL", tenantB).Scan(&firedB); err != nil {
		t.Fatal(err)
	}
	if firedA != wantA || firedB != wantB {
		t.Fatalf("unexpected fired timers: tenantA=%d want=%d tenantB=%d want=%d", firedA, wantA, firedB, wantB)
	}
}
