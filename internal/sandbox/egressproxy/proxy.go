// Package egressproxy implements tenant-authorized HTTPS egress over CONNECT.
package egressproxy

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/time/rate"

	"github.com/kalandramo/lantai/internal/execctx"
)

var ErrDenied = errors.New("egress proxy: destination denied")

type Resolver interface {
	LookupIPAddr(context.Context, string) ([]net.IPAddr, error)
}

type Dialer interface {
	DialContext(context.Context, string, string) (net.Conn, error)
}

// Policy is the intersection of the tenant policy and plugin manifest, resolved
// by the trusted host for this invocation. Hosts are exact DNS names, not globs.
type Policy struct {
	Hosts []string
	Ports []uint16
}

type AuditEvent struct {
	Host          string
	Port          uint16
	StatusCode    int
	Outcome       string
	RequestBytes  int64
	ResponseBytes int64
}

type Config struct {
	// Authorize validates a host-issued credential and returns its execution
	// context and policy. No tenant or policy field is accepted from HTTP headers.
	Authorize func(context.Context, string) (context.Context, Policy, error)
	// Certificate returns a host-scoped leaf from the CA trusted by the sandbox.
	Certificate    func(context.Context, string) (*tls.Certificate, error)
	Audit          func(context.Context, AuditEvent) error
	OnFailure      func(error)
	Resolver       Resolver
	Dialer         Dialer
	RootCAs        *x509.CertPool
	Timeout        time.Duration
	BodyLimit      int64
	BytesPerSecond int
}

type Proxy struct{ cfg Config }

func New(cfg Config) (*Proxy, error) {
	if cfg.Authorize == nil || cfg.Certificate == nil || cfg.Audit == nil || cfg.OnFailure == nil {
		return nil, errors.New("egress proxy: authorization, certificate, audit and failure handlers are required")
	}
	if cfg.Timeout < 0 || cfg.BodyLimit < 0 || cfg.BodyLimit > 1<<20 || cfg.BytesPerSecond < 0 {
		return nil, errors.New("egress proxy: invalid resource limits")
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = 30 * time.Second
	}
	if cfg.BodyLimit == 0 {
		cfg.BodyLimit = 1 << 20
	}
	if cfg.BytesPerSecond == 0 {
		cfg.BytesPerSecond = 1 << 20
	}
	if cfg.Resolver == nil {
		cfg.Resolver = net.DefaultResolver
	}
	if cfg.Dialer == nil {
		cfg.Dialer = &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
	}
	if cfg.RootCAs != nil {
		cfg.RootCAs = cfg.RootCAs.Clone()
	}
	return &Proxy{cfg: cfg}, nil
}

// Handler must be mounted by the platform's bald-managed HTTP server. Each
// tunnel serves one request; the connection then closes so new invocations must
// be authorized again. TLS terminates here to enforce Host, size and rate limits.
func (p *Proxy) Handler() http.Handler { return http.HandlerFunc(p.serveHTTP) }

func (p *Proxy) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodConnect {
		http.Error(w, "CONNECT required", http.StatusMethodNotAllowed)
		return
	}
	scheme, token, ok := strings.Cut(r.Header.Get("Proxy-Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" {
		p.record(r.Context(), AuditEvent{Outcome: "unauthorized", StatusCode: http.StatusProxyAuthRequired})
		w.Header().Set("Proxy-Authenticate", "Bearer")
		http.Error(w, "proxy authorization required", http.StatusProxyAuthRequired)
		return
	}
	ctx, policy, err := p.cfg.Authorize(r.Context(), token)
	if err != nil || ctx == nil {
		p.record(r.Context(), AuditEvent{Outcome: "unauthorized", StatusCode: http.StatusProxyAuthRequired})
		http.Error(w, "proxy authorization denied", http.StatusProxyAuthRequired)
		return
	}
	ec, err := execctx.NodeFromContext(ctx)
	if err != nil || !time.Now().Before(ec.Deadline) {
		p.record(ctx, AuditEvent{Outcome: "invalid_execution_context", StatusCode: http.StatusForbidden})
		http.Error(w, "execution context denied", http.StatusForbidden)
		return
	}
	ctx, cancel := context.WithTimeout(ctx, p.cfg.Timeout)
	defer cancel()
	stopRequest := context.AfterFunc(r.Context(), cancel)
	defer stopRequest()
	ctx, cancelDeadline := context.WithDeadline(ctx, ec.Deadline)
	defer cancelDeadline()
	host, port, err := parseAuthority(r.Host)
	if err != nil {
		http.Error(w, "invalid CONNECT authority", http.StatusBadRequest)
		return
	}
	event := AuditEvent{Host: host, Port: port, Outcome: "denied", StatusCode: http.StatusForbidden}
	addresses, err := p.resolveAllowed(ctx, policy, host, port)
	if err != nil {
		p.record(ctx, event)
		http.Error(w, "destination denied", http.StatusForbidden)
		return
	}
	certificate, err := p.cfg.Certificate(ctx, host)
	if err != nil || certificate == nil || len(certificate.Certificate) == 0 {
		http.Error(w, "proxy certificate unavailable", http.StatusServiceUnavailable)
		return
	}
	leaf, err := x509.ParseCertificate(certificate.Certificate[0])
	if err != nil || leaf.VerifyHostname(host) != nil || time.Now().Before(leaf.NotBefore) || time.Now().After(leaf.NotAfter) {
		http.Error(w, "proxy certificate invalid", http.StatusServiceUnavailable)
		return
	}
	event.Outcome, event.StatusCode = "authorized", http.StatusOK
	if err := p.cfg.Audit(ctx, event); err != nil {
		p.cfg.OnFailure(errors.New("egress proxy: authorization audit unavailable"))
		http.Error(w, "proxy audit unavailable", http.StatusServiceUnavailable)
		return
	}
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "CONNECT unsupported", http.StatusInternalServerError)
		return
	}
	conn, buffered, err := hijacker.Hijack()
	if err != nil {
		return
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return
	}
	if _, err := buffered.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}
	if err := buffered.Flush(); err != nil {
		return
	}
	tlsConn := tls.Server(&bufferedConn{Conn: conn, reader: buffered.Reader}, &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{*certificate},
		NextProtos:   []string{"http/1.1"},
		GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
			if normalizeHost(hello.ServerName) != host {
				return nil, ErrDenied
			}
			return nil, nil
		},
	})
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		event.Outcome, event.StatusCode = "tls_denied", http.StatusBadRequest
		p.record(ctx, event)
		return
	}
	event = p.forward(ctx, tlsConn, host, port, addresses)
	p.record(ctx, event)
}

type bufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c *bufferedConn) Read(b []byte) (int, error) { return c.reader.Read(b) }

func (p *Proxy) record(ctx context.Context, event AuditEvent) {
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	if err := p.cfg.Audit(auditCtx, event); err != nil {
		p.cfg.OnFailure(errors.New("egress proxy: completion audit unavailable"))
	}
}

func (p *Proxy) forward(ctx context.Context, conn net.Conn, host string, port uint16, addresses []net.IPAddr) AuditEvent {
	event := AuditEvent{Host: host, Port: port, Outcome: "request_denied", StatusCode: http.StatusBadRequest}
	// Bound the entire decrypted request, including headers and chunk metadata.
	request, err := http.ReadRequest(bufio.NewReader(io.LimitReader(conn, p.cfg.BodyLimit+(64<<10))))
	if err != nil {
		writeError(conn, http.StatusBadRequest)
		return event
	}
	defer request.Body.Close()
	requestHost, requestPort, err := parseAuthority(request.Host)
	if !strings.Contains(request.Host, ":") {
		requestHost, requestPort, err = normalizeHost(request.Host), 443, nil
	}
	if err != nil || requestHost != host || requestPort != port || request.Method == http.MethodConnect || request.URL.IsAbs() || request.Header.Get("Upgrade") != "" {
		writeError(conn, http.StatusForbidden)
		event.StatusCode = http.StatusForbidden
		return event
	}
	if request.ContentLength > p.cfg.BodyLimit {
		writeError(conn, http.StatusRequestEntityTooLarge)
		event.StatusCode = http.StatusRequestEntityTooLarge
		return event
	}
	input, err := io.ReadAll(io.LimitReader(request.Body, p.cfg.BodyLimit+1))
	if err != nil || int64(len(input)) > p.cfg.BodyLimit {
		writeError(conn, http.StatusRequestEntityTooLarge)
		event.StatusCode = http.StatusRequestEntityTooLarge
		return event
	}
	event.RequestBytes = int64(len(input))
	request = request.WithContext(ctx)
	request.RequestURI = ""
	request.URL = &url.URL{Scheme: "https", Host: net.JoinHostPort(host, strconv.Itoa(int(port))), Path: request.URL.Path, RawPath: request.URL.RawPath, RawQuery: request.URL.RawQuery}
	request.Body = io.NopCloser(bytes.NewReader(input))
	request.ContentLength = int64(len(input))
	request.TransferEncoding, request.Trailer = nil, nil
	stripHopHeaders(request.Header)
	transport := &http.Transport{
		Proxy:               nil,
		DialContext:         func(ctx context.Context, _, _ string) (net.Conn, error) { return p.dialPinned(ctx, port, addresses) },
		TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12, ServerName: host, RootCAs: p.cfg.RootCAs},
		TLSHandshakeTimeout: 5 * time.Second, ResponseHeaderTimeout: 5 * time.Second,
		MaxResponseHeaderBytes: 64 << 10, DisableKeepAlives: true, DisableCompression: true,
	}
	defer transport.CloseIdleConnections()
	response, err := transport.RoundTrip(request)
	if err != nil {
		writeError(conn, http.StatusBadGateway)
		event.Outcome, event.StatusCode = "upstream_failed", http.StatusBadGateway
		return event
	}
	defer response.Body.Close()
	output, err := io.ReadAll(io.LimitReader(response.Body, p.cfg.BodyLimit+1))
	if err != nil || int64(len(output)) > p.cfg.BodyLimit {
		writeError(conn, http.StatusBadGateway)
		event.Outcome, event.StatusCode = "response_limit", http.StatusBadGateway
		return event
	}
	response.Close = true
	response.TransferEncoding, response.Trailer = nil, nil
	response.ContentLength = int64(len(output))
	stripHopHeaders(response.Header)
	response.Header.Del("Content-Length")
	response.Body = io.NopCloser(&pacedReader{ctx: ctx, source: bytes.NewReader(output), limiter: rate.NewLimiter(rate.Limit(p.cfg.BytesPerSecond), min(p.cfg.BytesPerSecond, 32<<10))})
	event.Outcome, event.StatusCode = "response", response.StatusCode
	if err := response.Write(conn); err != nil {
		event.Outcome = "transfer_failed"
	} else {
		event.ResponseBytes = int64(len(output))
	}
	return event
}

func stripHopHeaders(header http.Header) {
	for _, value := range header.Values("Connection") {
		for name := range strings.SplitSeq(value, ",") {
			header.Del(strings.TrimSpace(name))
		}
	}
	for _, name := range []string{"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authorization", "Proxy-Authenticate", "TE", "Trailer", "Transfer-Encoding", "Upgrade"} {
		header.Del(name)
	}
}

func writeError(conn net.Conn, status int) {
	response := &http.Response{StatusCode: status, ProtoMajor: 1, ProtoMinor: 1, Close: true, Header: make(http.Header), ContentLength: 0}
	_ = response.Write(conn)
}

type pacedReader struct {
	ctx     context.Context
	source  io.Reader
	limiter *rate.Limiter
}

func (r *pacedReader) Read(b []byte) (int, error) {
	n, err := r.source.Read(b[:min(len(b), r.limiter.Burst())])
	if n > 0 {
		if waitErr := r.limiter.WaitN(r.ctx, n); waitErr != nil {
			return 0, waitErr
		}
	}
	return n, err
}

func normalizeHost(host string) string { return strings.ToLower(strings.TrimSuffix(host, ".")) }

func parseAuthority(authority string) (string, uint16, error) {
	host, rawPort, err := net.SplitHostPort(authority)
	if err != nil {
		return "", 0, ErrDenied
	}
	port, err := strconv.ParseUint(rawPort, 10, 16)
	host = normalizeHost(host)
	if err != nil || port == 0 || !validHostname(host) {
		return "", 0, ErrDenied
	}
	return host, uint16(port), nil
}

func validHostname(host string) bool {
	if host == "" || len(host) > 253 || net.ParseIP(host) != nil {
		return false
	}
	for label := range strings.SplitSeq(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
				return false
			}
		}
	}
	return true
}

func (p *Proxy) resolveAllowed(ctx context.Context, policy Policy, host string, port uint16) ([]net.IPAddr, error) {
	if _, err := execctx.NodeFromContext(ctx); err != nil {
		return nil, ErrDenied
	}
	host = normalizeHost(host)
	if !validHostname(host) {
		return nil, ErrDenied
	}
	hostAllowed, portAllowed := false, false
	for _, candidate := range policy.Hosts {
		candidate = normalizeHost(candidate)
		if !validHostname(candidate) {
			return nil, ErrDenied
		}
		if candidate == host {
			hostAllowed = true
		}
	}
	for _, candidate := range policy.Ports {
		if candidate == port && candidate != 0 {
			portAllowed = true
		}
	}
	if !hostAllowed || !portAllowed {
		return nil, ErrDenied
	}
	addresses, err := p.cfg.Resolver.LookupIPAddr(ctx, host)
	if err != nil || len(addresses) == 0 {
		return nil, ErrDenied
	}
	for _, address := range addresses {
		if address.Zone != "" || !isPublicUnicast(address.IP) {
			return nil, ErrDenied
		}
	}
	return addresses, nil
}

func (p *Proxy) dialPinned(ctx context.Context, port uint16, addresses []net.IPAddr) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for _, address := range addresses {
		if address.Zone != "" || !isPublicUnicast(address.IP) {
			return nil, ErrDenied
		}
		conn, err := p.cfg.Dialer.DialContext(ctx, "tcp", net.JoinHostPort(address.IP.String(), strconv.Itoa(int(port))))
		if err == nil {
			return conn, nil
		}
	}
	return nil, fmt.Errorf("%w: upstream unavailable", ErrDenied)
}
