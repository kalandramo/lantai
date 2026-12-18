package platform

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"

	"github.com/kalandramo/bald/api"
	baldlog "github.com/kalandramo/bald/log"
	"github.com/kalandramo/lantai/internal/execctx"
	"github.com/kalandramo/lantai/internal/sandbox/egressproxy"
)

const egressPurposeLabel = "lantai/egress-proxy/v1"

// DeferredEgressProxy is the HTTP face mounted by bald while the egress
// component initializes. It fails closed until a ready proxy is installed.
type DeferredEgressProxy struct {
	handler atomicHandler
}

type atomicHandler struct {
	mu      sync.RWMutex
	handler http.Handler
}

func NewDeferredEgressProxy() *DeferredEgressProxy {
	d := &DeferredEgressProxy{}
	d.handler.handler = unavailableEgressHandler()
	return d
}

func (d *DeferredEgressProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.handler.mu.RLock()
	h := d.handler.handler
	d.handler.mu.RUnlock()
	if h == nil {
		h = unavailableEgressHandler()
	}
	h.ServeHTTP(w, r)
}

func (d *DeferredEgressProxy) set(h http.Handler) {
	if h == nil {
		h = unavailableEgressHandler()
	}
	d.handler.mu.Lock()
	d.handler.handler = h
	d.handler.mu.Unlock()
}

func (d *DeferredEgressProxy) clear() { d.set(nil) }

func unavailableEgressHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "1")
		http.Error(w, "egress proxy unavailable", http.StatusServiceUnavailable)
	})
}

// EgressProxyComponentConfig supplies the trusted host dependencies for the
// HTTP CONNECT proxy. Certificate and Build are injectable for tests and for
// a future certificate broker; production defaults use the configured PEM
// files and the real egressproxy implementation.
type EgressProxyComponentConfig struct {
	Handler         *DeferredEgressProxy
	TokenKey        []byte
	Certificate     func(context.Context, string) (*tls.Certificate, error)
	CertificateFile string
	PrivateKeyFile  string
	Audit           func(context.Context, egressproxy.AuditEvent) error
	OnFailure       func(error)
	Build           func(egressproxy.Config) (http.Handler, error)
}

func NewEgressProxyComponent(cfg EgressProxyComponentConfig) api.Component {
	if cfg.Audit == nil {
		cfg.Audit = func(ctx context.Context, event egressproxy.AuditEvent) error {
			baldlog.Info(ctx, "egress proxy audit", egressAuditArgs(ctx, event)...)
			return nil
		}
	}
	if cfg.OnFailure == nil {
		cfg.OnFailure = func(err error) { baldlog.Error(context.Background(), "egress proxy audit failure", "error", err) }
	}
	return &egressProxyComponent{cfg: cfg}
}

func egressAuditArgs(ctx context.Context, event egressproxy.AuditEvent) []any {
	args := []any{
		"host", event.Host, "port", event.Port,
		"status", event.StatusCode, "outcome", event.Outcome,
		"request_bytes", event.RequestBytes, "response_bytes", event.ResponseBytes,
	}
	if ec, err := execctx.FromContext(ctx); err == nil {
		args = append(args,
			"tenant_id", ec.TenantID, "workspace_id", ec.WorkspaceID,
			"principal_id", ec.Principal.ID, "run_id", ec.RunID,
			"node_id", ec.NodeID, "attempt", ec.Attempt, "trace_id", ec.TraceID,
		)
	}
	return args
}

type egressProxyComponent struct {
	cfg     EgressProxyComponentConfig
	mu      sync.Mutex
	started bool
}

func (c *egressProxyComponent) Name() string { return "egress-proxy" }

func (c *egressProxyComponent) Start(_ context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.started {
		return errors.New("platform: egress proxy already started")
	}
	if c.cfg.Handler == nil {
		return errors.New("platform: egress proxy HTTP handler is required")
	}
	key, err := c.tokenKey()
	if err != nil {
		return err
	}
	authorizer, err := egressproxy.NewTokenAuthorizer(key)
	if err != nil {
		return fmt.Errorf("platform: initialize egress proxy token authorizer: %w", err)
	}
	certificate, err := c.certificateProvider()
	if err != nil {
		return err
	}
	build := c.cfg.Build
	if build == nil {
		build = func(cfg egressproxy.Config) (http.Handler, error) {
			proxy, err := egressproxy.New(cfg)
			if err != nil {
				return nil, err
			}
			return proxy.Handler(), nil
		}
	}
	handler, err := build(egressproxy.Config{
		Authorize:   authorizer.Authorize,
		Certificate: certificate,
		Audit:       c.cfg.Audit,
		OnFailure:   c.cfg.OnFailure,
	})
	if err != nil {
		return fmt.Errorf("platform: build egress proxy: %w", err)
	}
	if handler == nil {
		return errors.New("platform: build egress proxy returned a nil handler")
	}
	c.cfg.Handler.set(handler)
	c.started = true
	return nil
}

func (c *egressProxyComponent) tokenKey() ([]byte, error) {
	if len(c.cfg.TokenKey) > 0 && len(c.cfg.TokenKey) < 32 {
		return nil, errors.New("platform: configured egress token HMAC key must contain at least 32 bytes")
	}
	if len(c.cfg.TokenKey) >= 32 {
		return append([]byte(nil), c.cfg.TokenKey...), nil
	}
	if raw := strings.TrimSpace(os.Getenv("LANTAI_EGRESS_TOKEN_HMAC_KEY")); raw != "" {
		if len(raw) < 32 {
			return nil, errors.New("platform: LANTAI_EGRESS_TOKEN_HMAC_KEY must contain at least 32 bytes")
		}
		return []byte(raw), nil
	}
	if raw := strings.TrimSpace(os.Getenv("LANTAI_INTERNAL_RPC_HMAC_KEY")); raw != "" {
		if len(raw) < 32 {
			return nil, errors.New("platform: LANTAI_INTERNAL_RPC_HMAC_KEY must contain at least 32 bytes")
		}
		mac := hmac.New(sha256.New, []byte(raw))
		_, _ = mac.Write([]byte(egressPurposeLabel))
		return mac.Sum(nil), nil
	}
	return nil, errors.New("platform: LANTAI_EGRESS_TOKEN_HMAC_KEY or LANTAI_INTERNAL_RPC_HMAC_KEY must contain at least 32 bytes")
}

func (c *egressProxyComponent) certificateProvider() (func(context.Context, string) (*tls.Certificate, error), error) {
	if c.cfg.Certificate != nil {
		return c.cfg.Certificate, nil
	}
	certFile := c.cfg.CertificateFile
	if certFile == "" {
		certFile = strings.TrimSpace(os.Getenv("LANTAI_EGRESS_CERT_FILE"))
	}
	keyFile := c.cfg.PrivateKeyFile
	if keyFile == "" {
		keyFile = strings.TrimSpace(os.Getenv("LANTAI_EGRESS_KEY_FILE"))
	}
	if certFile == "" || keyFile == "" {
		return nil, errors.New("platform: LANTAI_EGRESS_CERT_FILE and LANTAI_EGRESS_KEY_FILE are required")
	}
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("platform: load egress proxy certificate: %w", err)
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return nil, fmt.Errorf("platform: parse egress proxy certificate: %w", err)
	}
	cert.Leaf = leaf
	return func(_ context.Context, host string) (*tls.Certificate, error) {
		if leaf.VerifyHostname(host) != nil {
			return nil, egressproxy.ErrDenied
		}
		return &cert, nil
	}, nil
}

func (c *egressProxyComponent) Dispose(_ context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cfg.Handler != nil {
		c.cfg.Handler.clear()
	}
	c.started = false
	return nil
}

var _ api.Component = (*egressProxyComponent)(nil)
