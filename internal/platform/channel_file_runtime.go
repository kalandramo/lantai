package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kalandramo/lantai/internal/execctx"
)

// NewChannelFileWorkerFromEnvironment is the local single-application binding.
// Bucket absence disables attachments; partial configuration fails startup.
// Only secret references are configured here. Values remain in Vault.
func NewChannelFileWorkerFromEnvironment(db *pgxpool.Pool) (*ChannelFileWorker, error) {
	bucket := strings.TrimSpace(os.Getenv("LANTAI_CHANNEL_FILE_BUCKET"))
	if bucket == "" {
		return nil, nil
	}
	pathStyle := false
	if raw := strings.TrimSpace(os.Getenv("LANTAI_CHANNEL_FILE_PATH_STYLE")); raw != "" {
		parsed, err := strconv.ParseBool(raw)
		if err != nil {
			return nil, errors.New("platform: LANTAI_CHANNEL_FILE_PATH_STYLE must be a boolean")
		}
		pathStyle = parsed
	}
	objects, err := NewChannelS3ObjectStore(ChannelS3ObjectStoreConfig{
		Bucket: bucket, Endpoint: strings.TrimSpace(os.Getenv("LANTAI_CHANNEL_FILE_ENDPOINT")),
		Region: strings.TrimSpace(os.Getenv("LANTAI_CHANNEL_FILE_REGION")), UseSSL: true, ForcePathStyle: pathStyle,
		AccessKeySecretRef:    strings.TrimSpace(os.Getenv("LANTAI_CHANNEL_FILE_ACCESS_KEY_SECRET_REF")),
		SecretKeySecretRef:    strings.TrimSpace(os.Getenv("LANTAI_CHANNEL_FILE_SECRET_KEY_SECRET_REF")),
		SessionTokenSecretRef: strings.TrimSpace(os.Getenv("LANTAI_CHANNEL_FILE_SESSION_TOKEN_SECRET_REF")),
		EncryptionKey:         strings.TrimSpace(os.Getenv("LANTAI_CHANNEL_FILE_ENCRYPTION_KEY_ID")),
		Secrets:               &channelVaultSecretResolver{db: db},
	})
	if err != nil {
		return nil, err
	}
	downloader, err := NewFeishuResourceDownloader(os.Getenv("LANTAI_FEISHU_RESOURCE_ADDR"), os.Getenv("LANTAI_INTERNAL_RPC_HMAC_KEY"))
	if err != nil {
		return nil, err
	}
	worker, err := NewChannelFileWorker(db, downloader, objects)
	if err != nil {
		return nil, err
	}
	return worker, nil
}

// This is a read-only adapter for the service's storage credentials, not the
// policy/short-lived credential broker used by plugins. cp.secrets stores only
// the Vault API path; its content field holds the value (KV v1 or KV v2).
type channelVaultSecretResolver struct{ db *pgxpool.Pool }

func (r *channelVaultSecretResolver) Resolve(ctx context.Context, ref string) (string, error) {
	ec, err := execctx.FromContext(ctx)
	if err != nil {
		return "", err
	}
	var backend, path string
	err = pgx.BeginTxFunc(ctx, r.db, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT set_config('lantai.tenant_id', $1, true)", ec.TenantID); err != nil {
			return err
		}
		return tx.QueryRow(ctx, "SELECT backend,backend_path FROM cp.secrets WHERE tenant_id=$1::uuid AND secret_ref=$2", ec.TenantID, ref).Scan(&backend, &path)
	})
	if err != nil || backend != "vault" || strings.TrimSpace(path) == "" {
		return "", errors.New("platform: storage secret reference is unavailable")
	}
	address := strings.TrimRight(strings.TrimSpace(os.Getenv("VAULT_ADDR")), "/")
	if address == "" {
		address = "https://127.0.0.1:8200"
	}
	parsed, err := url.Parse(address)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", errors.New("platform: storage secret backend configuration is invalid")
	}
	requestURL, err := url.JoinPath(parsed.String(), "v1", strings.TrimLeft(path, "/"))
	if err != nil {
		return "", errors.New("platform: storage secret backend path is invalid")
	}
	//nolint:gosec // Vault address is deployment-owned and restricted to an explicit HTTP(S) URL above.
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, requestURL, nil)
	if err != nil {
		return "", errors.New("platform: storage secret backend request is invalid")
	}
	token := strings.TrimSpace(os.Getenv("VAULT_TOKEN"))
	if token == "" {
		token = strings.TrimSpace(os.Getenv("LANTAI_VAULT_TOKEN"))
	}
	if token == "" {
		return "", errors.New("platform: storage secret backend token is unavailable")
	}
	request.Header.Set("X-Vault-Token", token)
	//nolint:gosec // The request URL was parsed and scheme/host validated above.
	response, err := (&http.Client{Timeout: 5 * time.Second}).Do(request)
	if err != nil {
		return "", errors.New("platform: storage secret backend is unavailable")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", errors.New("platform: storage secret backend rejected the request")
	}
	payload, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return "", errors.New("platform: storage secret backend response is unreadable")
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(payload, &document); err != nil {
		return "", errors.New("platform: storage secret backend response is invalid")
	}
	value, ok := vaultSecretValue(document)
	if !ok {
		return "", fmt.Errorf("platform: storage secret %q has no content", ref)
	}
	return value, nil
}

func vaultSecretValue(document map[string]json.RawMessage) (string, bool) {
	data, ok := document["data"]
	if !ok {
		return "", false
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return "", false
	}
	if nested, ok := fields["data"]; ok {
		if err := json.Unmarshal(nested, &fields); err != nil {
			return "", false
		}
	}
	for _, key := range []string{"content", "value"} {
		raw, ok := fields[key]
		if !ok {
			continue
		}
		var value string
		if json.Unmarshal(raw, &value) == nil && value != "" {
			return value, true
		}
	}
	return "", false
}
