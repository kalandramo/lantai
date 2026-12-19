// Package manager owns tenant-isolated sandbox instance creation and policy.
package manager

import (
	"context"
	"errors"
	"fmt"

	"github.com/kalandramo/lantai/internal/execctx"
)

type NetworkPolicy string

const (
	DenyAll         NetworkPolicy = ""
	EgressProxyOnly NetworkPolicy = "egress_proxy_only"
)

type ScanStatus string

const (
	ScanPending ScanStatus = "pending"
	ScanPassed  ScanStatus = "passed"
	ScanFailed  ScanStatus = "failed"
)

var (
	ErrInvalidSpec   = errors.New("sandbox manager: invalid sandbox specification")
	ErrScanNotPassed = errors.New("sandbox manager: plugin scan has not passed")
)

type Limits struct {
	CPUQuotaMicros      int64
	MemoryBytes         int64
	TimeoutMillis       int64
	DiskBytes           int64
	ProcessLimit        int64
	FileDescriptorLimit int64
	OutputBytes         int64
}

type Spec struct {
	PluginDigest  string
	ScanStatus    ScanStatus
	NetworkPolicy NetworkPolicy
	AllowedHosts  []string
	Limits        Limits
}

type Instance struct {
	ID            string
	TenantID      string
	PluginDigest  string
	NetworkPolicy NetworkPolicy
}

type Backend interface {
	Create(context.Context, Instance, Spec) error
	Destroy(context.Context, Instance) error
}

// ScanVerifier reads the authoritative immutable plugin scan record.
type ScanVerifier interface {
	VerifyPassed(context.Context, string) error
}

type Manager struct {
	backend Backend
	scans   ScanVerifier
}

func New(backend Backend, scans ScanVerifier) (*Manager, error) {
	if backend == nil || scans == nil {
		return nil, errors.New("sandbox manager: backend and scan verifier are required")
	}
	return &Manager{backend: backend, scans: scans}, nil
}

// Create reads tenant identity only from the trusted execution context. A zero
// network policy is normalized to DenyAll before the backend sees the request.
func (m *Manager) Create(ctx context.Context, id string, spec Spec) (Instance, error) {
	if id == "" {
		return Instance{}, ErrInvalidSpec
	}
	spec, err := m.prepareSpec(ctx, spec)
	if err != nil {
		return Instance{}, err
	}
	return m.create(ctx, id, spec)
}

// prepareSpec is also used on a warm checkout: a cached sandbox must never
// bypass the current authoritative scan check.
func (m *Manager) prepareSpec(ctx context.Context, spec Spec) (Spec, error) {
	if _, err := execctx.FromContext(ctx); err != nil {
		return Spec{}, err
	}
	if spec.PluginDigest == "" {
		return Spec{}, ErrInvalidSpec
	}
	if spec.ScanStatus != ScanPassed {
		return Spec{}, ErrScanNotPassed
	}
	if err := m.scans.VerifyPassed(ctx, spec.PluginDigest); err != nil {
		return Spec{}, fmt.Errorf("%w: %v", ErrScanNotPassed, err)
	}
	if spec.NetworkPolicy == "" {
		spec.NetworkPolicy = DenyAll
	}
	if spec.NetworkPolicy != DenyAll && spec.NetworkPolicy != EgressProxyOnly {
		return Spec{}, fmt.Errorf("%w: unknown network policy %q", ErrInvalidSpec, spec.NetworkPolicy)
	}
	if spec.NetworkPolicy == DenyAll && len(spec.AllowedHosts) != 0 {
		return Spec{}, fmt.Errorf("%w: deny-all policy cannot include hosts", ErrInvalidSpec)
	}
	if spec.NetworkPolicy == EgressProxyOnly && len(spec.AllowedHosts) == 0 {
		return Spec{}, fmt.Errorf("%w: proxy policy requires an explicit host allowlist", ErrInvalidSpec)
	}
	if err := applyLimits(&spec.Limits); err != nil {
		return Spec{}, err
	}
	return spec, nil
}

func (m *Manager) create(ctx context.Context, id string, spec Spec) (Instance, error) {
	ec, err := execctx.FromContext(ctx)
	if err != nil {
		return Instance{}, err
	}
	instance := Instance{ID: id, TenantID: ec.TenantID, PluginDigest: spec.PluginDigest, NetworkPolicy: spec.NetworkPolicy}
	if err := m.backend.Create(ctx, instance, spec); err != nil {
		return Instance{}, fmt.Errorf("sandbox manager: create backend instance: %w", err)
	}
	return instance, nil
}

func applyLimits(limits *Limits) error {
	if limits.CPUQuotaMicros == 0 {
		limits.CPUQuotaMicros = 500_000
	}
	if limits.MemoryBytes == 0 {
		limits.MemoryBytes = 256 << 20
	}
	if limits.TimeoutMillis == 0 {
		limits.TimeoutMillis = 30_000
	}
	if limits.DiskBytes == 0 {
		limits.DiskBytes = 64 << 20
	}
	if limits.ProcessLimit == 0 {
		limits.ProcessLimit = 32
	}
	if limits.FileDescriptorLimit == 0 {
		limits.FileDescriptorLimit = 128
	}
	if limits.OutputBytes == 0 {
		limits.OutputBytes = 1 << 20
	}
	if limits.CPUQuotaMicros < 1 || limits.MemoryBytes < 1 || limits.TimeoutMillis < 1 || limits.DiskBytes < 1 || limits.ProcessLimit < 1 || limits.FileDescriptorLimit < 1 || limits.OutputBytes < 1 || limits.OutputBytes > 1<<20 {
		return fmt.Errorf("%w: invalid resource limits", ErrInvalidSpec)
	}
	return nil
}

func (m *Manager) Destroy(ctx context.Context, instance Instance) error {
	if instance.ID == "" || instance.TenantID == "" {
		return ErrInvalidSpec
	}
	ec, err := execctx.FromContext(ctx)
	if err != nil {
		return err
	}
	if instance.TenantID != ec.TenantID {
		return fmt.Errorf("sandbox manager: tenant mismatch: %w", ErrInvalidSpec)
	}
	return m.backend.Destroy(ctx, instance)
}
