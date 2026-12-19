//go:build integration

package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kalandramo/lantai/internal/execctx"
)

func TestPublishPendingOutboxRetriesAfterRollbackAndIsTenantScoped(t *testing.T) {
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
	role := "lantai_outbox_it_" + hex.EncodeToString(suffix[:])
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
	}()
	if _, err := admin.Exec(ctx, "GRANT USAGE ON SCHEMA wf TO "+role); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, "GRANT SELECT, UPDATE ON wf.outbox TO "+role); err != nil {
		t.Fatal(err)
	}

	tenantA, tenantB := "a2000000-0000-4000-8000-00000000000a", "a2000000-0000-4000-8000-00000000000b"
	workspaceID := "b3000000-0000-4000-8000-00000000000a"
	ids := []string{
		"e6000000-0000-4000-8000-000000000011",
		"e6000000-0000-4000-8000-000000000012",
		"e6000000-0000-4000-8000-000000000013",
		"e6000000-0000-4000-8000-000000000014",
	}
	created := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := admin.Exec(cleanup, "DELETE FROM wf.outbox WHERE tenant_id = ANY($1::uuid[])", []string{tenantA, tenantB}); err != nil {
			t.Error(err)
		}
	}()
	for i, row := range []struct{ id, tenant, topic string }{
		{ids[0], tenantA, "test.first"}, {ids[1], tenantA, "test.second"}, {ids[2], tenantB, "test.other-tenant"},
	} {
		if _, err := admin.Exec(ctx, "INSERT INTO wf.outbox (outbox_id,tenant_id,topic,payload,created_at) VALUES ($1,$2,$3,$4::jsonb,$5)", row.id, row.tenant, row.topic, fmt.Sprintf(`{"index":%d}`, i+1), created.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	ec := execctx.ExecContext{TenantID: tenantA, WorkspaceID: workspaceID, Principal: execctx.Principal{ID: "scheduler", Kind: execctx.PrincipalService}, TraceID: "outbox-test", PolicyVer: "policy-1", DataClass: execctx.DataClassInternal, Deadline: time.Now().Add(time.Hour)}
	ctx, err = execctx.Inject(ctx, ec)
	if err != nil {
		t.Fatal(err)
	}
	source := roleTransactionSource{pool: admin, role: role}
	failed := &recordingOutboxPublisher{failOn: 2}
	if n, err := PublishPendingOutbox(ctx, source, failed, 10); !errors.Is(err, errOutboxPublish) || n != 0 {
		t.Fatalf("failed delivery must roll back database marks: published=%d err=%v", n, err)
	}
	var published int
	if err := admin.QueryRow(ctx, "SELECT count(*) FROM wf.outbox WHERE tenant_id=$1 AND published_at IS NOT NULL", tenantA).Scan(&published); err != nil || published != 0 {
		t.Fatalf("failed batch partially marked rows: published=%d err=%v", published, err)
	}

	retry := &recordingOutboxPublisher{}
	if n, err := PublishPendingOutbox(ctx, source, retry, 10); err != nil || n != 2 {
		t.Fatalf("retry did not publish tenant rows: published=%d err=%v", n, err)
	}
	if len(retry.calls) != 2 || retry.calls[0] != ids[0] || retry.calls[1] != ids[1] {
		t.Fatalf("tenant A received unexpected outbox rows: %v", retry.calls)
	}
	if len(failed.calls) != 2 || failed.calls[0] != retry.calls[0] {
		t.Fatalf("retry must reuse the stable message ID after a possible duplicate send: first=%v retry=%v", failed.calls, retry.calls)
	}
	if err := admin.QueryRow(ctx, "SELECT count(*) FROM wf.outbox WHERE tenant_id=$1 AND published_at IS NOT NULL", tenantB).Scan(&published); err != nil || published != 0 {
		t.Fatalf("tenant A publisher changed tenant B rows: published=%d err=%v", published, err)
	}
	if _, err := admin.Exec(ctx, "INSERT INTO wf.outbox (outbox_id,tenant_id,topic,payload,created_at) VALUES ($1,$2,$3,'{}'::jsonb,$4)", ids[3], tenantA, "test.concurrent", created.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}

	blocking := &blockingOutboxPublisher{started: make(chan struct{}), release: make(chan struct{})}
	done := make(chan struct {
		count int
		err   error
	}, 1)
	go func() {
		n, err := PublishPendingOutbox(ctx, source, blocking, 1)
		done <- struct {
			count int
			err   error
		}{n, err}
	}()
	select {
	case <-blocking.started:
	case <-ctx.Done():
		t.Fatal("first publisher did not acquire its row before deadline")
	}
	if n, err := PublishPendingOutbox(ctx, source, &recordingOutboxPublisher{}, 1); err != nil || n != 0 {
		close(blocking.release)
		t.Fatalf("concurrent publisher must skip locked rows: published=%d err=%v", n, err)
	}
	close(blocking.release)
	select {
	case result := <-done:
		if result.err != nil || result.count != 1 {
			t.Fatalf("locked row was not completed by first publisher: published=%d err=%v", result.count, result.err)
		}
	case <-ctx.Done():
		t.Fatal("blocked publisher did not finish before deadline")
	}
}

var errOutboxPublish = errors.New("test publisher failure")

type recordingOutboxPublisher struct {
	calls  []string
	failOn int
}

type blockingOutboxPublisher struct {
	started chan struct{}
	release chan struct{}
}

func (p *blockingOutboxPublisher) Publish(ctx context.Context, _, _ string, _ []byte) error {
	close(p.started)
	select {
	case <-p.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *recordingOutboxPublisher) Publish(_ context.Context, id, _ string, _ []byte) error {
	p.calls = append(p.calls, id)
	if p.failOn > 0 && len(p.calls) == p.failOn {
		return errOutboxPublish
	}
	return nil
}
