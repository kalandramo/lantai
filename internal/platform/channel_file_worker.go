package platform

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	eventsv1 "github.com/kalandramo/lantai/internal/channel/gateway/eventsv1"
	"github.com/kalandramo/lantai/internal/execctx"
	"google.golang.org/protobuf/encoding/protojson"
)

const (
	defaultChannelFileMaxAttempts = 5
	maxChannelFileBytes           = 64 << 20
)

type ChannelFileDownloadRequest struct {
	MessageID string
	FileKey   string
}
type ChannelFileDownload struct {
	Body io.ReadCloser
	Size int64
	MIME string
}
type ChannelFileDownloader interface {
	Download(context.Context, ChannelFileDownloadRequest) (ChannelFileDownload, error)
}
type ChannelObject struct {
	ObjectID      string
	URI           string
	EncryptionKey string
}
type ChannelObjectStore interface {
	Put(context.Context, string, string, io.Reader, int64) (ChannelObject, error)
}

type ChannelFileWorker struct {
	db           *pgxpool.Pool
	downloader   ChannelFileDownloader
	objects      ChannelObjectStore
	now          func() time.Time
	maxAttempts  int
	maxFileBytes int64
}

func NewChannelFileWorker(db *pgxpool.Pool, downloader ChannelFileDownloader, objects ChannelObjectStore) (*ChannelFileWorker, error) {
	if db == nil || downloader == nil || objects == nil {
		return nil, errors.New("platform: file worker dependencies are required")
	}
	return &ChannelFileWorker{db: db, downloader: downloader, objects: objects, now: time.Now, maxAttempts: defaultChannelFileMaxAttempts, maxFileBytes: maxChannelFileBytes}, nil
}

type channelFileItem struct {
	tenantID, eventID, messageID, fileKey, filename, mime string
	index, attempts                                       int
	expectedBytes                                         int64
}

func (w *ChannelFileWorker) ProcessOne(ctx context.Context, owner string, lease time.Duration) (bool, error) {
	ec, err := execctx.FromContext(ctx)
	if err != nil {
		return false, err
	}
	if owner == "" || lease <= 0 || lease > 5*time.Minute {
		return false, errors.New("platform: invalid file worker lease")
	}
	item, ok, err := w.claim(ctx, ec.TenantID, owner, lease)
	if err != nil || !ok {
		return ok, err
	}
	download, err := w.downloader.Download(ctx, ChannelFileDownloadRequest{MessageID: item.messageID, FileKey: item.fileKey})
	if err != nil {
		return true, w.failOrRetry(ctx, item, owner, err)
	}
	if download.Body == nil || download.Size < -1 || download.Size > w.maxFileBytes || (download.Size >= 0 && item.expectedBytes > 0 && download.Size != item.expectedBytes) {
		if download.Body != nil {
			_ = download.Body.Close()
		}
		return true, w.failOrRetry(ctx, item, owner, errors.New("file download size is invalid"))
	}
	defer download.Body.Close()
	key := stableChannelObjectKey(item.tenantID, item.eventID, item.index)
	hash := sha256.New()
	counted := &countingReader{reader: io.TeeReader(io.LimitReader(download.Body, w.maxFileBytes+1), hash)}
	object, err := w.objects.Put(ctx, key, strings.TrimSpace(download.MIME), counted, download.Size)
	if err != nil {
		return true, w.failOrRetry(ctx, item, owner, err)
	}
	if counted.n > w.maxFileBytes || (download.Size >= 0 && counted.n != download.Size) || (item.expectedBytes > 0 && counted.n != item.expectedBytes) {
		return true, w.failOrRetry(ctx, item, owner, errors.New("object store upload size differs from downloaded size"))
	}
	if object.ObjectID == "" || object.URI == "" {
		return true, w.failOrRetry(ctx, item, owner, errors.New("object store returned an incomplete reference"))
	}
	return true, w.complete(ctx, item, owner, object, counted.n, hash.Sum(nil))
}

type countingReader struct {
	reader io.Reader
	n      int64
}

func (r *countingReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	r.n += int64(n)
	return n, err
}

func stableChannelObjectKey(tenantID, eventID string, index int) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s:%s:%d", tenantID, eventID, index)))
	return "channel/" + tenantID + "/" + eventID + "/" + hex.EncodeToString(sum[:16])
}

func (w *ChannelFileWorker) claim(ctx context.Context, tenantID, owner string, lease time.Duration) (channelFileItem, bool, error) {
	var item channelFileItem
	now := w.now().UTC()
	err := pgx.BeginTxFunc(ctx, w.db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT set_config('lantai.tenant_id', $1, true)", tenantID); err != nil {
			return err
		}
		query := "WITH candidate AS (SELECT tenant_id,event_id,message_id,file_index,file_key,filename,mime,expected_bytes FROM ch.file_downloads WHERE tenant_id=$1::uuid AND status IN ('pending','downloading') AND next_attempt_at <= $2 AND (lease_until IS NULL OR lease_until <= $2) ORDER BY next_attempt_at,created_at,event_id,file_index FOR UPDATE SKIP LOCKED LIMIT 1) UPDATE ch.file_downloads AS f SET status='downloading',lease_owner=$3,lease_until=$2 + make_interval(secs => $4::double precision / 1000),attempts=f.attempts+1,updated_at=$2 FROM candidate c WHERE f.tenant_id=c.tenant_id AND f.event_id=c.event_id AND f.file_index=c.file_index RETURNING f.tenant_id::text,f.event_id::text,f.message_id,f.file_key,f.filename,f.mime,f.expected_bytes,f.file_index,f.attempts"
		return tx.QueryRow(ctx, query, tenantID, now, owner, lease.Milliseconds()).Scan(&item.tenantID, &item.eventID, &item.messageID, &item.fileKey, &item.filename, &item.mime, &item.expectedBytes, &item.index, &item.attempts)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return channelFileItem{}, false, nil
	}
	if err != nil {
		return channelFileItem{}, false, fmt.Errorf("platform: claim file download: %w", err)
	}
	return item, true, nil
}

func (w *ChannelFileWorker) failOrRetry(ctx context.Context, item channelFileItem, owner string, _ error) error {
	ec, err := execctx.FromContext(ctx)
	if err != nil {
		return err
	}
	now := w.now().UTC()
	status := "downloading"
	next := now.Add(time.Second << min(max(item.attempts-1, 0), 8))
	terminal := item.attempts >= w.maxAttempts
	if terminal {
		status = "failed"
		next = now
	}
	return pgx.BeginTxFunc(ctx, w.db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT set_config('lantai.tenant_id', $1, true)", ec.TenantID); err != nil {
			return err
		}
		query := "UPDATE ch.file_downloads SET status=$5,error_code='processing_failed',next_attempt_at=$4,lease_owner=NULL,lease_until=NULL,updated_at=$4 WHERE tenant_id=$1::uuid AND event_id=$2::uuid AND file_index=$3 AND lease_owner=$6 AND attempts=$7 AND lease_until>$8 AND status='downloading'"
		tag, err := tx.Exec(ctx, query, ec.TenantID, item.eventID, item.index, next, status, owner, item.attempts, now)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return errors.New("platform: file download lease was fenced")
		}
		if terminal {
			return w.finalizeEventTx(ctx, tx, ec.TenantID, item.eventID)
		}
		return nil
	})
}

func (w *ChannelFileWorker) complete(ctx context.Context, item channelFileItem, owner string, object ChannelObject, size int64, digest []byte) error {
	ec, err := execctx.FromContext(ctx)
	if err != nil {
		return err
	}
	now := w.now().UTC()
	return pgx.BeginTxFunc(ctx, w.db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT set_config('lantai.tenant_id', $1, true)", ec.TenantID); err != nil {
			return err
		}
		query := "UPDATE ch.file_downloads SET status='completed',object_id=$5,object_uri=$6,encryption_key_id=$7,size_bytes=$8,sha256=$9,error_code=NULL,lease_owner=NULL,lease_until=NULL,updated_at=$4 WHERE tenant_id=$1::uuid AND event_id=$2::uuid AND file_index=$3 AND lease_owner=$10 AND attempts=$11 AND lease_until>$4 AND status='downloading'"
		tag, err := tx.Exec(ctx, query, ec.TenantID, item.eventID, item.index, now, object.ObjectID, object.URI, object.EncryptionKey, size, digest, owner, item.attempts)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return errors.New("platform: completed file download lease was fenced")
		}
		return w.finalizeEventTx(ctx, tx, ec.TenantID, item.eventID)
	})
}

func (w *ChannelFileWorker) finalizeEventTx(ctx context.Context, tx pgx.Tx, tenantID, eventID string) error {
	var payload []byte
	if err := tx.QueryRow(ctx, "SELECT payload FROM ch.trigger_outbox WHERE tenant_id=$1::uuid AND event_id=$2::uuid AND delivered_at IS NULL FOR UPDATE", tenantID, eventID).Scan(&payload); err != nil {
		return err
	}
	var pending int
	if err := tx.QueryRow(ctx, "SELECT count(*) FROM ch.file_downloads WHERE tenant_id=$1::uuid AND event_id=$2::uuid AND status IN ('pending','downloading')", tenantID, eventID).Scan(&pending); err != nil {
		return err
	}
	if pending != 0 {
		return nil
	}
	event := new(eventsv1.ChannelEvent)
	if err := protojson.Unmarshal(payload, event); err != nil {
		return err
	}
	message := event.GetMessage()
	if message == nil {
		return errors.New("platform: file outbox payload is not a message")
	}
	rows, err := tx.Query(ctx, "SELECT file_index,filename,mime,object_uri,size_bytes FROM ch.file_downloads WHERE tenant_id=$1::uuid AND event_id=$2::uuid AND status='completed' ORDER BY file_index", tenantID, eventID)
	if err != nil {
		return err
	}
	defer rows.Close()
	message.Files = nil
	for rows.Next() {
		var index int
		var filename, mime, uri string
		var size int64
		if err := rows.Scan(&index, &filename, &mime, &uri, &size); err != nil {
			return err
		}
		message.Files = append(message.Files, &eventsv1.FileRef{FileId: uri, Name: filename, Mime: mime, SizeBytes: size})
	}
	if err := rows.Err(); err != nil {
		return err
	}
	message.HasFile = len(message.Files) > 0
	updated, err := protojson.Marshal(event)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, "UPDATE ch.trigger_outbox SET payload=$3::jsonb,ready_at=$4 WHERE tenant_id=$1::uuid AND event_id=$2::uuid AND delivered_at IS NULL", tenantID, eventID, updated, w.now().UTC())
	return err
}
