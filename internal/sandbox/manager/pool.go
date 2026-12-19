package manager

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/kalandramo/lantai/internal/execctx"
)

var (
	ErrPoolCapacity = errors.New("sandbox pool: capacity reached")
	ErrInvalidLease = errors.New("sandbox pool: invalid lease")
)

// PoolConfig bounds all instances, including in-progress creates and failed
// destroys. Now is injected so idle expiry can be checked without sleeping.
type PoolConfig struct {
	MaxTotal       int
	MaxPerTenant   int
	IdleTimeout    time.Duration
	CleanupTimeout time.Duration
	Now            func() time.Time
	Ready          func(context.Context, Instance) error
}

// Pool holds unused instances for one checkout each. Used instances are
// destroyed, never returned to the idle list (A1 section 11.3).
type Pool struct {
	manager *Manager
	cfg     PoolConfig
	mu      sync.Mutex
	entries map[string]*poolEntry
}

type poolScope struct {
	tenant, workspace, policy string
	principal                 execctx.Principal
	dataClass                 execctx.DataClass
}

type poolState uint8

const (
	poolCreating poolState = iota
	poolWarming
	poolIdle
	poolLeased
	poolDestroying
	poolCleanupFailed
)

type poolEntry struct {
	scope     poolScope
	spec      [32]byte
	instance  Instance
	state     poolState
	idleSince time.Time
	lease     *Lease
	ready     chan struct{}
}

// Lease is an opaque checkout identity. Instance returns a copy so a caller
// cannot change which sandbox will be released.
type Lease struct {
	instance Instance
	warm     bool
}

func (l *Lease) Instance() Instance { return l.instance }
func (l *Lease) Warm() bool         { return l.warm }

func NewPool(m *Manager, cfg PoolConfig) (*Pool, error) {
	if m == nil || cfg.MaxTotal < 1 || cfg.MaxPerTenant < 1 || cfg.MaxPerTenant > cfg.MaxTotal || cfg.IdleTimeout <= 0 {
		return nil, fmt.Errorf("%w: invalid pool configuration", ErrInvalidSpec)
	}
	if cfg.CleanupTimeout == 0 {
		cfg.CleanupTimeout = 5 * time.Second
	}
	if cfg.CleanupTimeout < 0 {
		return nil, fmt.Errorf("%w: invalid cleanup timeout", ErrInvalidSpec)
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Pool{manager: m, cfg: cfg, entries: make(map[string]*poolEntry)}, nil
}

func scopeFromContext(ctx context.Context) (poolScope, error) {
	ec, err := execctx.FromContext(ctx)
	if err != nil {
		return poolScope{}, err
	}
	return poolScope{tenant: ec.TenantID, workspace: ec.WorkspaceID, policy: ec.PolicyVer, principal: ec.Principal, dataClass: ec.DataClass}, nil
}

func (p *Pool) prepare(ctx context.Context, spec Spec) (poolScope, Spec, [32]byte, error) {
	scope, err := scopeFromContext(ctx)
	if err != nil {
		return poolScope{}, Spec{}, [32]byte{}, err
	}
	// Copy before sorting so caller-owned slices remain untouched.
	spec.AllowedHosts = slices.Clone(spec.AllowedHosts)
	slices.Sort(spec.AllowedHosts)
	spec.AllowedHosts = slices.Compact(spec.AllowedHosts)
	if len(spec.AllowedHosts) == 0 {
		spec.AllowedHosts = nil
	}
	spec, err = p.manager.prepareSpec(ctx, spec)
	if err != nil {
		return poolScope{}, Spec{}, [32]byte{}, err
	}
	data, err := json.Marshal(spec)
	if err != nil {
		return poolScope{}, Spec{}, [32]byte{}, err
	}
	return scope, spec, sha256.Sum256(data), nil
}

// reserve runs under mu. The placeholder consumes capacity before backend IO,
// preventing concurrent creates from exceeding either bound.
func (p *Pool) reserve(ctx context.Context, spec [32]byte) (*poolEntry, error) {
	scope, err := scopeFromContext(ctx)
	if err != nil {
		return nil, err
	}
	count := 0
	for _, entry := range p.entries {
		if entry.scope.tenant == scope.tenant {
			count++
		}
	}
	if len(p.entries) >= p.cfg.MaxTotal || count >= p.cfg.MaxPerTenant {
		return nil, ErrPoolCapacity
	}
	entry := &poolEntry{scope: scope, spec: spec, state: poolCreating, instance: Instance{ID: uuid.NewString()}, ready: make(chan struct{})}
	p.entries[entry.instance.ID] = entry
	return entry, nil
}

// Warm raises the unused count for this exact context scope and specification
// to target. It never evicts another tenant to obtain capacity.
func (p *Pool) Warm(ctx context.Context, spec Spec, target int) (int, error) {
	if target < 0 || target > p.cfg.MaxPerTenant {
		return 0, ErrInvalidSpec
	}
	if _, err := p.Reap(ctx); err != nil {
		return 0, fmt.Errorf("sandbox pool: reap before warming: %w", err)
	}
	scope, spec, fingerprint, err := p.prepare(ctx, spec)
	if err != nil {
		return 0, err
	}
	created := 0
	for {
		if err := ctx.Err(); err != nil {
			return created, err
		}
		p.mu.Lock()
		idle, warming := 0, 0
		var ready <-chan struct{}
		for _, entry := range p.entries {
			if entry.scope == scope && entry.spec == fingerprint {
				switch entry.state {
				case poolIdle:
					idle++
				case poolWarming:
					warming++
					ready = entry.ready
				}
			}
		}
		if idle >= target {
			p.mu.Unlock()
			return created, nil
		}
		if idle+warming >= target {
			p.mu.Unlock()
			select {
			case <-ctx.Done():
				return created, ctx.Err()
			case <-ready:
				continue
			}
		}
		entry, err := p.reserve(ctx, fingerprint)
		if err == nil {
			entry.state = poolWarming
		}
		p.mu.Unlock()
		if err != nil {
			return created, err
		}
		if err := p.create(ctx, entry, spec, true); err != nil {
			return created, err
		}
		created++
	}
}

// Acquire rechecks the scan record even on a warm hit, and matches workspace,
// principal, policy, data class, plugin, network policy and resource limits.
func (p *Pool) Acquire(ctx context.Context, spec Spec) (*Lease, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, err := p.Reap(ctx); err != nil {
		return nil, fmt.Errorf("sandbox pool: reap before checkout: %w", err)
	}
	var scope poolScope
	var fingerprint [32]byte
	var err error
	for {
		// Revalidate the authoritative scan after waiting for a concurrent warm.
		scope, spec, fingerprint, err = p.prepare(ctx, spec)
		if err != nil {
			return nil, err
		}
		p.mu.Lock()
		var warming <-chan struct{}
		for _, entry := range p.entries {
			if entry.scope != scope || entry.spec != fingerprint {
				continue
			}
			if entry.state == poolIdle && p.cfg.Now().Before(entry.idleSince.Add(p.cfg.IdleTimeout)) {
				entry.state = poolLeased
				entry.lease = &Lease{instance: entry.instance, warm: true}
				p.mu.Unlock()
				return entry.lease, nil
			}
			if entry.state == poolWarming {
				warming = entry.ready
			}
		}
		if warming != nil {
			p.mu.Unlock()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-warming:
				continue
			}
		}
		entry, err := p.reserve(ctx, fingerprint)
		p.mu.Unlock()
		if err != nil {
			return nil, err
		}
		if err := p.create(ctx, entry, spec, false); err != nil {
			return nil, err
		}
		return entry.lease, nil
	}
}

func (p *Pool) create(ctx context.Context, entry *poolEntry, spec Spec, idle bool) error {
	instance, err := p.manager.create(ctx, entry.instance.ID, spec)
	if err == nil && p.cfg.Ready != nil {
		err = p.cfg.Ready(ctx, instance)
	}
	p.mu.Lock()
	defer close(entry.ready)
	if err != nil {
		if instance.ID == "" {
			delete(p.entries, entry.instance.ID)
			p.mu.Unlock()
			return err
		}
		entry.instance = instance
		entry.state = poolDestroying
		p.mu.Unlock()
		return errors.Join(err, p.destroy(ctx, entry))
	}
	entry.instance = instance
	if err := ctx.Err(); err != nil {
		entry.state = poolDestroying
		p.mu.Unlock()
		return errors.Join(err, p.destroy(ctx, entry))
	}
	entry.state = poolLeased
	if idle {
		entry.state, entry.idleSince = poolIdle, p.cfg.Now()
	} else {
		entry.lease = &Lease{instance: instance}
	}
	p.mu.Unlock()
	return nil
}

// Release destroys the checked-out sandbox. Failed cleanup stays counted and
// can be retried with the same lease or Reap; it can never be checked out again.
func (p *Pool) Release(ctx context.Context, lease *Lease) error {
	scope, err := scopeFromContext(ctx)
	if err != nil {
		return err
	}
	if lease == nil {
		return ErrInvalidLease
	}
	p.mu.Lock()
	entry := p.entries[lease.instance.ID]
	if entry == nil || entry.scope.tenant != scope.tenant || entry.lease != lease || (entry.state != poolLeased && entry.state != poolCleanupFailed) {
		p.mu.Unlock()
		return ErrInvalidLease
	}
	entry.state = poolDestroying
	p.mu.Unlock()
	return p.destroy(ctx, entry)
}

// Reap expires idle instances and retries failed cleanup in the caller's tenant.
// Each destruction uses a bounded context independent of request cancellation.
func (p *Pool) Reap(ctx context.Context) (int, error) {
	scope, err := scopeFromContext(ctx)
	if err != nil {
		return 0, err
	}
	p.mu.Lock()
	var expired []*poolEntry
	for _, entry := range p.entries {
		if entry.scope.tenant == scope.tenant && (entry.state == poolCleanupFailed || (entry.state == poolIdle && !p.cfg.Now().Before(entry.idleSince.Add(p.cfg.IdleTimeout)))) {
			entry.state = poolDestroying
			expired = append(expired, entry)
		}
	}
	p.mu.Unlock()
	count := 0
	var failures []error
	for _, entry := range expired {
		if err := p.destroy(ctx, entry); err != nil {
			failures = append(failures, err)
		} else {
			count++
		}
	}
	return count, errors.Join(failures...)
}

func (p *Pool) destroy(ctx context.Context, entry *poolEntry) error {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), p.cfg.CleanupTimeout)
	defer cancel()
	err := p.manager.Destroy(cleanupCtx, entry.instance)
	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil {
		entry.state = poolCleanupFailed
		return err
	}
	delete(p.entries, entry.instance.ID)
	return nil
}
