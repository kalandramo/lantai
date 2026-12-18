package platform

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/kalandramo/bald/api"
	"github.com/kalandramo/lantai/internal/sandbox/manager"
)

// SandboxManagerConfig supplies the already policy-bound pool and the tenant
// contexts whose idle entries may be reaped. Tenant discovery belongs to the
// control-plane adapter; this component only owns lifecycle and scheduling.
type SandboxManagerConfig struct {
	Pool           *manager.Pool
	ReapInterval   time.Duration
	TenantContexts func(context.Context) ([]context.Context, error)
	OnReapError    func(error)
}

func NewSandboxManagerComponent(cfg SandboxManagerConfig) api.Component {
	if cfg.ReapInterval <= 0 {
		cfg.ReapInterval = time.Minute
	}
	if cfg.OnReapError == nil {
		cfg.OnReapError = func(error) {}
	}
	return &sandboxManagerComponent{cfg: cfg}
}

type sandboxManagerComponent struct {
	cfg    SandboxManagerConfig
	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
}

func (c *sandboxManagerComponent) Name() string { return "sandbox-manager-runtime" }

func (c *sandboxManagerComponent) Start(parent context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cfg.Pool == nil || c.cfg.TenantContexts == nil {
		return errors.New("platform: sandbox manager pool and tenant discovery are required")
	}
	if c.done != nil {
		return errors.New("platform: sandbox manager already started")
	}
	ctx, cancel := context.WithCancel(context.WithoutCancel(parent))
	c.cancel = cancel
	c.done = make(chan struct{})
	go c.reapLoop(ctx, c.done)
	return nil
}

func (c *sandboxManagerComponent) reapLoop(ctx context.Context, done chan<- struct{}) {
	defer close(done)
	ticker := time.NewTicker(c.cfg.ReapInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			contexts, err := c.cfg.TenantContexts(ctx)
			if err != nil {
				c.cfg.OnReapError(fmt.Errorf("sandbox manager: discover tenants for reap: %w", err))
				continue
			}
			for _, tenantCtx := range contexts {
				if _, err := c.cfg.Pool.Reap(tenantCtx); err != nil && ctx.Err() == nil {
					c.cfg.OnReapError(err)
				}
			}
		}
	}
}

func (c *sandboxManagerComponent) Dispose(ctx context.Context) error {
	c.mu.Lock()
	cancel, done := c.cancel, c.done
	c.cancel, c.done = nil, nil
	c.mu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

var _ api.Component = (*sandboxManagerComponent)(nil)
