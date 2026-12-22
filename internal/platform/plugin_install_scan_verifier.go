package platform

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kalandramo/lantai/internal/execctx"
	"github.com/kalandramo/lantai/internal/sandbox/manager"
)

var ErrPluginInstallNotAdmissible = errors.New("platform: plugin install is not active with a passed scan")

// PluginInstallScanVerifier binds sandbox admission to the current tenant and
// workspace's active installation record for the exact package digest.
type PluginInstallScanVerifier struct {
	db *pgxpool.Pool
}

func NewPluginInstallScanVerifier(db *pgxpool.Pool) (*PluginInstallScanVerifier, error) {
	if db == nil {
		return nil, errors.New("platform: plugin install scan reader is required")
	}
	return &PluginInstallScanVerifier{db: db}, nil
}

// NewPluginSandboxPool is the platform composition boundary for plugin
// sandboxes. Callers provide the durable install reader and runtime backend;
// the pool always uses the tenant-bound scan verifier.
func NewPluginSandboxPool(db *pgxpool.Pool, backend manager.Backend, cfg manager.PoolConfig) (*manager.Pool, error) {
	verifier, err := NewPluginInstallScanVerifier(db)
	if err != nil {
		return nil, err
	}
	sandbox, err := manager.New(backend, verifier)
	if err != nil {
		return nil, err
	}
	return manager.NewPool(sandbox, cfg)
}

func (v *PluginInstallScanVerifier) VerifyPassed(ctx context.Context, digest string) error {
	ec, err := execctx.FromContext(ctx)
	if err != nil {
		return fmt.Errorf("platform: read plugin install scope: %w", err)
	}
	contentDigest, err := parsePluginDigest(digest)
	if err != nil {
		return err
	}
	tenantID, err := uuid.Parse(ec.TenantID)
	if err != nil || tenantID.String() != ec.TenantID {
		return fmt.Errorf("%w: invalid tenant identity", ErrPluginInstallNotAdmissible)
	}
	err = pgx.BeginTxFunc(ctx, v.db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT set_config('lantai.tenant_id', $1, true)", ec.TenantID); err != nil {
			return fmt.Errorf("platform: set plugin scan tenant scope: %w", err)
		}
		var admissible bool
		err := tx.QueryRow(ctx, `SELECT EXISTS (
			SELECT 1 FROM cp.plugin_installs
			WHERE tenant_id = $1 AND workspace_id = $2::uuid
			  AND package_digest = $3 AND scan_status = 'passed' AND state = 'active'
		)`, tenantID, ec.WorkspaceID, contentDigest).Scan(&admissible)
		if err != nil {
			return fmt.Errorf("platform: verify plugin install scan: %w", err)
		}
		if !admissible {
			return ErrPluginInstallNotAdmissible
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("platform: verify plugin install scan: %w", err)
	}
	return nil
}

func parsePluginDigest(digest string) ([]byte, error) {
	encoded, ok := strings.CutPrefix(digest, "sha256:")
	if !ok || len(encoded) != 64 {
		return nil, fmt.Errorf("%w: invalid SHA-256 plugin digest", ErrPluginInstallNotAdmissible)
	}
	decoded, err := hex.DecodeString(encoded)
	if err != nil || len(decoded) != 32 {
		return nil, fmt.Errorf("%w: invalid SHA-256 plugin digest", ErrPluginInstallNotAdmissible)
	}
	return decoded, nil
}

var _ manager.ScanVerifier = (*PluginInstallScanVerifier)(nil)
