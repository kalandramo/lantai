package platform

import (
	"context"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kalandramo/lantai/internal/capability/broker"
	"github.com/kalandramo/lantai/internal/capability/catalog"
	"github.com/kalandramo/lantai/internal/execctx"
)

var ErrCapabilityCatalogConflict = errors.New("platform: capability catalog reference exists in global and tenant catalogs")

type CapabilityCatalog struct{ db *pgxpool.Pool }

var _ broker.Catalog = (*CapabilityCatalog)(nil)

func NewCapabilityCatalog(db *pgxpool.Pool) (*CapabilityCatalog, error) {
	if db == nil {
		return nil, errors.New("platform: capability catalog requires database")
	}
	return &CapabilityCatalog{db: db}, nil
}

func (c *CapabilityCatalog) Get(ctx context.Context, ref broker.CapabilityRef) (*catalog.Capability, error) {
	ec, err := execctx.FromContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("platform: capability catalog requires execution context: %w", err)
	}
	if !(catalog.Ref{Name: ref.Name, Version: ref.Version}).Valid() {
		return nil, broker.ErrCapabilityNotFound
	}
	tenantID, err := uuid.Parse(ec.TenantID)
	if err != nil || tenantID.String() != ec.TenantID {
		return nil, errors.New("platform: capability catalog received invalid tenant")
	}
	tx, err := c.db.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("platform: capability catalog unavailable: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "SELECT set_config('lantai.tenant_id', $1, true)", ec.TenantID); err != nil {
		return nil, fmt.Errorf("platform: capability tenant scope unavailable: %w", err)
	}
	var tenantKind string
	var tenantManifest []byte
	err = tx.QueryRow(ctx, "SELECT kind, manifest FROM cp.tenant_capabilities WHERE tenant_id = $1 AND name = $2 AND version = $3", tenantID, ref.Name, ref.Version).Scan(&tenantKind, &tenantManifest)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("platform: tenant capability lookup failed: %w", err)
	}
	hasTenant := err == nil
	var globalKind string
	var globalManifest []byte
	// tenant-isolation: cross-tenant-by-design
	err = tx.QueryRow(ctx, "SELECT kind, manifest FROM cp.capabilities WHERE name = $1 AND version = $2", ref.Name, ref.Version).Scan(&globalKind, &globalManifest)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("platform: builtin capability lookup failed: %w", err)
	}
	hasGlobal := err == nil
	if hasTenant && hasGlobal {
		return nil, ErrCapabilityCatalogConflict
	}
	if !hasTenant && !hasGlobal {
		return nil, broker.ErrCapabilityNotFound
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("platform: capability catalog read commit failed: %w", err)
	}
	kind, raw := globalKind, globalManifest
	if hasTenant {
		kind, raw = tenantKind, tenantManifest
	}
	capability, err := catalog.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("platform: invalid stored capability manifest: %w", err)
	}
	manifest := capability.Manifest()
	if kind != manifest.Kind || manifest.Name != ref.Name || manifest.Version != ref.Version {
		return nil, broker.ErrCapabilityNotFound
	}
	return capability, nil
}
