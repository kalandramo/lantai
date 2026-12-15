//go:build integration

package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kalandramo/lantai/internal/execctx"
)

func TestProcessDueTimersRollsBackOnFirerProcessCrash(t *testing.T) {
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

	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	role := "lantai_timer_crash_it_" + hex.EncodeToString(suffix[:])
	tenantID := "a7000000-0000-4000-8000-" + hex.EncodeToString(suffix[:6])
	workspaceID := "b7000000-0000-4000-8000-" + hex.EncodeToString(suffix[:6])
	timerID := "e8000000-0000-4000-8000-" + hex.EncodeToString(suffix[2:8])
	runID := "f7000000-0000-4000-8000-" + hex.EncodeToString(suffix[2:8])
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
		if _, err := admin.Exec(cleanup, "DELETE FROM wf.timers WHERE tenant_id=$1", tenantID); err != nil {
			t.Error(err)
		}
		if _, err := admin.Exec(cleanup, "DELETE FROM wf.outbox WHERE tenant_id=$1 AND topic='test.timer.crash'", tenantID); err != nil {
			t.Error(err)
		}
	}()
	if _, err := admin.Exec(ctx, "GRANT USAGE ON SCHEMA wf TO "+role); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, "GRANT SELECT, UPDATE ON wf.timers TO "+role); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, "GRANT INSERT ON wf.outbox TO "+role); err != nil {
		t.Fatal(err)
	}
	fireAt := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	if _, err := admin.Exec(ctx, `INSERT INTO wf.timers
		(timer_id, tenant_id, run_id, node_id, iteration_key, kind, fire_at)
		VALUES ($1,$2,$3,'crash-test','','wait',$4)`, timerID, tenantID, runID, fireAt); err != nil {
		t.Fatal(err)
	}

	childCtx, cancelChild := context.WithTimeout(ctx, 20*time.Second)
	defer cancelChild()
	cmd := exec.CommandContext(childCtx, os.Args[0], "-test.run=^TestTimerFirerCrashProcess$")
	cmd.Env = append(os.Environ(),
		"LANTAI_TIMER_CRASH_HELPER=1",
		"LANTAI_TEST_DB_DSN="+dsn,
		"LANTAI_TIMER_CRASH_ROLE="+role,
		"LANTAI_TIMER_CRASH_TENANT="+tenantID,
		"LANTAI_TIMER_CRASH_WORKSPACE="+workspaceID,
	)
	output, err := cmd.CombinedOutput()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 93 {
		t.Fatalf("timer firer child should exit inside the open transaction with code 93; err=%v output=%s", err, output)
	}

	var fired bool
	if err := admin.QueryRow(ctx, "SELECT fired_at IS NOT NULL FROM wf.timers WHERE tenant_id=$1 AND timer_id=$2", tenantID, timerID).Scan(&fired); err != nil || fired {
		t.Fatalf("process crash must leave timer pending: fired=%v err=%v", fired, err)
	}
	var transitionCount int
	if err := admin.QueryRow(ctx, "SELECT count(*) FROM wf.outbox WHERE tenant_id=$1 AND topic='test.timer.crash'", tenantID).Scan(&transitionCount); err != nil || transitionCount != 0 {
		t.Fatalf("process crash must roll back firer writes: count=%d err=%v", transitionCount, err)
	}

	retryCtx := timerCrashContext(t, ctx, tenantID, workspaceID)
	source := roleTransactionSource{pool: admin, role: role}
	count, err := ProcessDueTimers(retryCtx, source, func(fireCtx context.Context, tx pgx.Tx, timer DueTimer) error {
		_, err := tx.Exec(fireCtx, `INSERT INTO wf.outbox
			(outbox_id, tenant_id, topic, payload, created_at)
			VALUES ($1,$2,'test.timer.crash','{}'::jsonb,$3)`, timer.TimerID, tenantID, timer.FireAt)
		return err
	}, 1)
	if err != nil || count != 1 {
		t.Fatalf("retry after process crash should fire timer once: count=%d err=%v", count, err)
	}
	if err := admin.QueryRow(ctx, "SELECT fired_at IS NOT NULL FROM wf.timers WHERE tenant_id=$1 AND timer_id=$2", tenantID, timerID).Scan(&fired); err != nil || !fired {
		t.Fatalf("successful retry must persist fired_at: fired=%v err=%v", fired, err)
	}
	if err := admin.QueryRow(ctx, "SELECT count(*) FROM wf.outbox WHERE tenant_id=$1 AND outbox_id=$2 AND topic='test.timer.crash'", tenantID, timerID).Scan(&transitionCount); err != nil || transitionCount != 1 {
		t.Fatalf("successful retry must persist the firer write once: count=%d err=%v", transitionCount, err)
	}
}

func TestTimerFirerCrashProcess(t *testing.T) {
	if os.Getenv("LANTAI_TIMER_CRASH_HELPER") != "1" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, os.Getenv("LANTAI_TEST_DB_DSN"))
	if err != nil {
		t.Fatalf("open test database: %v", err)
	}
	defer pool.Close()
	retryCtx := timerCrashContext(t, ctx, os.Getenv("LANTAI_TIMER_CRASH_TENANT"), os.Getenv("LANTAI_TIMER_CRASH_WORKSPACE"))
	source := roleTransactionSource{pool: pool, role: os.Getenv("LANTAI_TIMER_CRASH_ROLE")}
	_, err = ProcessDueTimers(retryCtx, source, func(fireCtx context.Context, tx pgx.Tx, timer DueTimer) error {
		if _, err := tx.Exec(fireCtx, `INSERT INTO wf.outbox
			(outbox_id, tenant_id, topic, payload, created_at)
			VALUES ($1,$2,'test.timer.crash','{}'::jsonb,$3)`, timer.TimerID, os.Getenv("LANTAI_TIMER_CRASH_TENANT"), timer.FireAt); err != nil {
			return fmt.Errorf("record timer transition before simulated crash: %w", err)
		}
		_, _ = fmt.Fprintln(os.Stderr, "simulated timer worker crash inside firer")
		os.Exit(93)
		return nil
	}, 1)
	t.Fatalf("timer firer process unexpectedly returned: %v", err)
}

func timerCrashContext(t *testing.T, parent context.Context, tenantID, workspaceID string) context.Context {
	t.Helper()
	ec := execctx.ExecContext{
		TenantID: tenantID, WorkspaceID: workspaceID,
		Principal: execctx.Principal{ID: "scheduler", Kind: execctx.PrincipalService},
		TraceID:   "timer-crash", PolicyVer: "policy-1",
		DataClass: execctx.DataClassInternal, Deadline: time.Now().Add(15 * time.Second),
	}
	ctx, err := execctx.Inject(parent, ec)
	if err != nil {
		t.Fatal(err)
	}
	return ctx
}
