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

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kalandramo/lantai/internal/execctx"
)

func TestPublishPendingOutboxRollsBackOnPublisherProcessCrash(t *testing.T) {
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
	role := "lantai_outbox_crash_it_" + hex.EncodeToString(suffix[:])
	tenantID := "a3000000-0000-4000-8000-" + hex.EncodeToString(suffix[:6])
	outboxID := "e7000000-0000-4000-8000-" + hex.EncodeToString(suffix[2:8])
	workspaceID := "b4000000-0000-4000-8000-" + hex.EncodeToString(suffix[:6])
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
		if _, err := admin.Exec(cleanup, "DELETE FROM wf.outbox WHERE tenant_id=$1", tenantID); err != nil {
			t.Error(err)
		}
	}()
	if _, err := admin.Exec(ctx, "GRANT USAGE ON SCHEMA wf TO "+role); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, "GRANT SELECT, UPDATE ON wf.outbox TO "+role); err != nil {
		t.Fatal(err)
	}
	createdAt := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	if _, err := admin.Exec(ctx, "INSERT INTO wf.outbox (outbox_id,tenant_id,topic,payload,created_at) VALUES ($1,$2,$3,'{}'::jsonb,$4)", outboxID, tenantID, "test.crash", createdAt); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestOutboxPublisherCrashProcess$")
	cmd.Env = append(os.Environ(),
		"LANTAI_OUTBOX_CRASH_HELPER=1",
		"LANTAI_TEST_DB_DSN="+dsn,
		"LANTAI_OUTBOX_CRASH_ROLE="+role,
		"LANTAI_OUTBOX_CRASH_TENANT="+tenantID,
		"LANTAI_OUTBOX_CRASH_WORKSPACE="+workspaceID,
	)
	output, err := cmd.CombinedOutput()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 91 {
		t.Fatalf("publisher child should exit from inside the open transaction with code 91; err=%v output=%s", err, output)
	}

	var published bool
	if err := admin.QueryRow(ctx, "SELECT published_at IS NOT NULL FROM wf.outbox WHERE tenant_id=$1 AND outbox_id=$2", tenantID, outboxID).Scan(&published); err != nil || published {
		t.Fatalf("process crash must leave outbox row pending: published=%v err=%v", published, err)
	}

	ec := execctx.ExecContext{
		TenantID: tenantID, WorkspaceID: workspaceID,
		Principal: execctx.Principal{ID: "scheduler", Kind: execctx.PrincipalService},
		TraceID:   "outbox-crash-retry", PolicyVer: "policy-1",
		DataClass: execctx.DataClassInternal, Deadline: time.Now().Add(20 * time.Second),
	}
	retryCtx, err := execctx.Inject(ctx, ec)
	if err != nil {
		t.Fatal(err)
	}
	retrySource := roleTransactionSource{pool: admin, role: role}
	retryPublisher := &recordingOutboxPublisher{}
	if n, err := PublishPendingOutbox(retryCtx, retrySource, retryPublisher, 1); err != nil || n != 1 {
		t.Fatalf("retry after process crash failed: published=%d err=%v", n, err)
	}
	if len(retryPublisher.calls) != 1 || retryPublisher.calls[0] != outboxID {
		t.Fatalf("retry must use the original stable outbox ID %s, got %v", outboxID, retryPublisher.calls)
	}
	if err := admin.QueryRow(ctx, "SELECT published_at IS NOT NULL FROM wf.outbox WHERE tenant_id=$1 AND outbox_id=$2", tenantID, outboxID).Scan(&published); err != nil || !published {
		t.Fatalf("successful retry must persist published_at: published=%v err=%v", published, err)
	}
}

func TestOutboxPublisherCrashProcess(t *testing.T) {
	if os.Getenv("LANTAI_OUTBOX_CRASH_HELPER") != "1" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, os.Getenv("LANTAI_TEST_DB_DSN"))
	if err != nil {
		t.Fatalf("open test database: %v", err)
	}
	defer pool.Close()
	ec := execctx.ExecContext{
		TenantID:    os.Getenv("LANTAI_OUTBOX_CRASH_TENANT"),
		WorkspaceID: os.Getenv("LANTAI_OUTBOX_CRASH_WORKSPACE"),
		Principal:   execctx.Principal{ID: "scheduler", Kind: execctx.PrincipalService},
		TraceID:     "outbox-crash-child", PolicyVer: "policy-1",
		DataClass: execctx.DataClassInternal, Deadline: time.Now().Add(15 * time.Second),
	}
	ctx, err = execctx.Inject(ctx, ec)
	if err != nil {
		t.Fatalf("inject scheduler context: %v", err)
	}
	source := roleTransactionSource{pool: pool, role: os.Getenv("LANTAI_OUTBOX_CRASH_ROLE")}
	_, err = PublishPendingOutbox(ctx, source, exitDuringPublish{}, 1)
	t.Fatalf("publisher process unexpectedly returned: %v", err)
}

type exitDuringPublish struct{}

func (exitDuringPublish) Publish(context.Context, string, string, []byte) error {
	_, _ = fmt.Fprintln(os.Stderr, "simulated worker crash inside publisher")
	os.Exit(91)
	return nil
}
