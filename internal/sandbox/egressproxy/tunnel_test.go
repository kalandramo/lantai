package egressproxy

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestProxyAuthorizesTerminatesTLSForwardsAndAudits(t *testing.T) {
	root, leaf := testCertificates(t)
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/hello" || r.Method != http.MethodGet {
			t.Errorf("upstream request = %s %s", r.Method, r.URL)
		}
		if r.Header.Get("Proxy-Authorization") != "" {
			t.Error("proxy credential leaked to upstream")
		}
		w.Header().Set("X-Origin", "test")
		_, _ = w.Write([]byte("verified upstream"))
	}))
	upstream.TLS = &tls.Config{Certificates: []tls.Certificate{*leaf}}
	upstream.StartTLS()
	defer upstream.Close()
	upstreamAddr := strings.TrimPrefix(upstream.URL, "https://")

	var mu sync.Mutex
	var events []AuditEvent
	completed := make(chan struct{}, 1)
	proxy, err := New(Config{
		Authorize: func(_ context.Context, token string) (context.Context, Policy, error) {
			if token != "single-invocation-token" {
				return nil, Policy{}, ErrDenied
			}
			return baseContext(), Policy{Hosts: []string{"API.EXAMPLE.COM."}, Ports: []uint16{443}}, nil
		},
		Certificate: func(context.Context, string) (*tls.Certificate, error) { return leaf, nil },
		Audit: func(_ context.Context, event AuditEvent) error {
			mu.Lock()
			events = append(events, event)
			mu.Unlock()
			if event.Outcome != "authorized" {
				completed <- struct{}{}
			}
			return nil
		},
		OnFailure: func(err error) { t.Errorf("fail-closed audit callback: %v", err) },
		Resolver:  staticResolver{{IP: net.ParseIP("93.184.216.34")}},
		Dialer:    localDialer{address: upstreamAddr}, RootCAs: root,
	})
	if err != nil {
		t.Fatal(err)
	}
	proxyServer := httptest.NewServer(proxy.Handler())
	defer proxyServer.Close()
	proxyURL, err := url.Parse(proxyServer.URL)
	if err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{Proxy: http.ProxyURL(proxyURL), TLSClientConfig: &tls.Config{RootCAs: root}, ProxyConnectHeader: http.Header{"Proxy-Authorization": []string{"Bearer single-invocation-token"}}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	response, err := client.Get("https://api.example.com/hello")
	if err != nil {
		t.Fatal(err)
	}
	body, readErr := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	if response.StatusCode != http.StatusOK || string(body) != "verified upstream" || response.Header.Get("X-Origin") != "test" {
		t.Fatalf("response status=%d header=%q body=%q", response.StatusCode, response.Header.Get("X-Origin"), body)
	}
	select {
	case <-completed:
	case <-time.After(5 * time.Second):
		t.Fatal("completion audit missing")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(events) != 2 || events[1].StatusCode != http.StatusOK || events[1].ResponseBytes != int64(len(body)) {
		t.Fatalf("audit events = %+v", events)
	}
}

func TestProxyRejectsOversizedResponse(t *testing.T) {
	root, leaf := testCertificates(t)
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(strings.Repeat("x", 128))) }))
	upstream.TLS = &tls.Config{Certificates: []tls.Certificate{*leaf}}
	upstream.StartTLS()
	defer upstream.Close()
	completed := make(chan AuditEvent, 1)
	proxy, err := New(Config{
		Authorize: func(context.Context, string) (context.Context, Policy, error) {
			return baseContext(), Policy{Hosts: []string{"api.example.com"}, Ports: []uint16{443}}, nil
		},
		Certificate: func(context.Context, string) (*tls.Certificate, error) { return leaf, nil },
		Audit: func(_ context.Context, event AuditEvent) error {
			if event.Outcome != "authorized" {
				completed <- event
			}
			return nil
		}, OnFailure: func(error) {},
		Resolver: staticResolver{{IP: net.ParseIP("93.184.216.34")}}, Dialer: localDialer{address: strings.TrimPrefix(upstream.URL, "https://")}, RootCAs: root, BodyLimit: 32,
	})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(proxy.Handler())
	defer server.Close()
	proxyURL, _ := url.Parse(server.URL)
	transport := &http.Transport{Proxy: http.ProxyURL(proxyURL), TLSClientConfig: &tls.Config{RootCAs: root}, ProxyConnectHeader: http.Header{"Proxy-Authorization": []string{"Bearer token"}}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	response, err := client.Get("https://api.example.com/oversized")
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	select {
	case last := <-completed:
		if response.StatusCode != http.StatusBadGateway || last.Outcome != "response_limit" {
			t.Fatalf("status=%d audit=%+v", response.StatusCode, last)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("completion audit missing")
	}
}

type localDialer struct{ address string }

func (d localDialer) DialContext(ctx context.Context, _, _ string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, "tcp", d.address)
}

func testCertificates(t *testing.T) (*x509.CertPool, *tls.Certificate) {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTemplate := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test egress CA"}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leafTemplate := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "api.example.com"}, DNSNames: []string{"api.example.com"}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTemplate, ca, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	leafParsed, err := x509.ParseCertificate(leafDER)
	if err != nil {
		t.Fatal(err)
	}
	certificate := &tls.Certificate{Certificate: [][]byte{leafDER, caDER}, PrivateKey: leafKey, Leaf: leafParsed}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	return roots, certificate
}

type trackingDialer struct{ calls atomic.Int32 }

func (d *trackingDialer) DialContext(context.Context, string, string) (net.Conn, error) {
	d.calls.Add(1)
	return nil, io.ErrClosedPipe
}

func TestProxyRejectsBlockedDNSBeforeCertificateOrDial(t *testing.T) {
	tests := []struct {
		name string
		ip   string
	}{
		{name: "private IPv4", ip: "10.0.0.8"},
		{name: "loopback IPv4", ip: "127.0.0.1"},
		{name: "link-local metadata", ip: "169.254.169.254"},
		{name: "shared IPv4", ip: "100.64.0.1"},
		{name: "documentation IPv4", ip: "192.0.2.1"},
		{name: "benchmark IPv4", ip: "198.18.0.1"},
		{name: "private IPv6", ip: "fd00::1"},
		{name: "mapped metadata IPv4", ip: "::ffff:169.254.169.254"},
		{name: "NAT64 embedded metadata IPv4", ip: "64:ff9b::a9fe:a9fe"},
		{name: "documentation IPv6", ip: "2001:db8::1"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var certificateCalls atomic.Int32
			dialer := &trackingDialer{}
			audits := make(chan AuditEvent, 2)
			proxy, err := New(Config{
				Authorize: func(context.Context, string) (context.Context, Policy, error) {
					return baseContext(), Policy{Hosts: []string{"api.example.com"}, Ports: []uint16{443}}, nil
				},
				Certificate: func(context.Context, string) (*tls.Certificate, error) {
					certificateCalls.Add(1)
					return nil, nil
				},
				Audit: func(_ context.Context, event AuditEvent) error {
					audits <- event
					return nil
				},
				OnFailure: func(error) {},
				Resolver:  staticResolver{{IP: net.ParseIP(test.ip)}},
				Dialer:    dialer,
			})
			if err != nil {
				t.Fatal(err)
			}
			server := httptest.NewServer(proxy.Handler())
			defer server.Close()
			proxyURL, err := url.Parse(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			transport := &http.Transport{Proxy: http.ProxyURL(proxyURL), ProxyConnectHeader: http.Header{"Proxy-Authorization": []string{"Bearer token"}}}
			defer transport.CloseIdleConnections()
			client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
			response, requestErr := client.Get("https://api.example.com/")
			if response != nil {
				_ = response.Body.Close()
			}
			if requestErr == nil {
				t.Fatal("request through proxy succeeded for blocked DNS result")
			}
			if got := certificateCalls.Load(); got != 0 {
				t.Fatalf("certificate calls = %d, want 0 before destination authorization", got)
			}
			if got := dialer.calls.Load(); got != 0 {
				t.Fatalf("upstream dial calls = %d, want 0 for blocked DNS result", got)
			}
			select {
			case event := <-audits:
				if event.Outcome != "denied" || event.StatusCode != http.StatusForbidden {
					t.Fatalf("denial audit = %+v", event)
				}
			default:
				t.Fatal("blocked destination was not audited")
			}
		})
	}
}
