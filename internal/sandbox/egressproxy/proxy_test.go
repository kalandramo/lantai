package egressproxy

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/kalandramo/lantai/internal/execctx"
)

type staticResolver []net.IPAddr

func (s staticResolver) LookupIPAddr(context.Context, string) ([]net.IPAddr, error) { return s, nil }

func baseContext() context.Context {
	ec := execctx.ExecContext{
		TenantID: "tenant-a", WorkspaceID: "workspace-a",
		Principal: execctx.Principal{ID: "plugin-host", Kind: execctx.PrincipalService},
		RunID:     "run-a", NodeID: "node-a", Attempt: 1, TraceID: "trace-a",
		PolicyVer: "policy-1", DataClass: execctx.DataClassInternal, Deadline: time.Now().Add(time.Minute),
	}
	return execctx.MustInject(context.Background(), ec)
}

func validConfig() Config {
	return Config{
		Authorize: func(ctx context.Context, _ string) (context.Context, Policy, error) {
			return ctx, Policy{Hosts: []string{"api.example.com"}, Ports: []uint16{443}}, nil
		},
		Certificate: func(context.Context, string) (*tls.Certificate, error) {
			return nil, errors.New("not used in policy tests")
		},
		Audit:     func(context.Context, AuditEvent) error { return nil },
		OnFailure: func(error) {},
	}
}

func TestResolveAllowedFailsClosed(t *testing.T) {
	tests := []struct {
		name      string
		host      string
		port      uint16
		addresses []net.IPAddr
		wantErr   bool
	}{
		{name: "public allowed", host: "api.example.com", port: 443, addresses: []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}}},
		{name: "public IPv6 allowed", host: "api.example.com", port: 443, addresses: []net.IPAddr{{IP: net.ParseIP("2606:4700:4700::1111")}}},
		{name: "unlisted hostname", host: "other.example.com", port: 443, addresses: []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}}, wantErr: true},
		{name: "unlisted port", host: "api.example.com", port: 80, addresses: []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}}, wantErr: true},
		{name: "private IPv4", host: "api.example.com", port: 443, addresses: []net.IPAddr{{IP: net.ParseIP("10.0.0.8")}}, wantErr: true},
		{name: "loopback IPv4", host: "api.example.com", port: 443, addresses: []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, wantErr: true},
		{name: "link local metadata", host: "api.example.com", port: 443, addresses: []net.IPAddr{{IP: net.ParseIP("169.254.169.254")}}, wantErr: true},
		{name: "private IPv6", host: "api.example.com", port: 443, addresses: []net.IPAddr{{IP: net.ParseIP("fd00::1")}}, wantErr: true},
		{name: "shared IPv4", host: "api.example.com", port: 443, addresses: []net.IPAddr{{IP: net.ParseIP("100.64.0.1")}}, wantErr: true},
		{name: "special IPv4", host: "api.example.com", port: 443, addresses: []net.IPAddr{{IP: net.ParseIP("192.31.196.1")}}, wantErr: true},
		{name: "documentation IPv6", host: "api.example.com", port: 443, addresses: []net.IPAddr{{IP: net.ParseIP("2001:db8::1")}}, wantErr: true},
		{name: "IPv4-mapped metadata", host: "api.example.com", port: 443, addresses: []net.IPAddr{{IP: net.ParseIP("::ffff:169.254.169.254")}}, wantErr: true},
		{name: "IPv6 translation range", host: "api.example.com", port: 443, addresses: []net.IPAddr{{IP: net.ParseIP("64:ff9b::a9fe:a9fe")}}, wantErr: true},
		{name: "NAT64 translation prefix", host: "api.example.com", port: 443, addresses: []net.IPAddr{{IP: net.ParseIP("64:ff9b::808:808")}}, wantErr: true},
		{name: "NAT64 local translation prefix", host: "api.example.com", port: 443, addresses: []net.IPAddr{{IP: net.ParseIP("64:ff9b:1::808:808")}}, wantErr: true},
		{name: "IPv6 benchmarking prefix", host: "api.example.com", port: 443, addresses: []net.IPAddr{{IP: net.ParseIP("2001:2::1")}}, wantErr: true},
		{name: "IPv6 discard-only prefix", host: "api.example.com", port: 443, addresses: []net.IPAddr{{IP: net.ParseIP("100::1")}}, wantErr: true},
		{name: "IPv6 dummy prefix", host: "api.example.com", port: 443, addresses: []net.IPAddr{{IP: net.ParseIP("100:0:0:1::1")}}, wantErr: true},
		{name: "IPv6 SRv6 prefix", host: "api.example.com", port: 443, addresses: []net.IPAddr{{IP: net.ParseIP("5f00::1")}}, wantErr: true},
		{name: "deprecated IPv6 ORCHID prefix", host: "api.example.com", port: 443, addresses: []net.IPAddr{{IP: net.ParseIP("2001:10::1")}}, wantErr: true},
		{name: "mixed DNS answer", host: "api.example.com", port: 443, addresses: []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}, {IP: net.ParseIP("10.0.0.1")}}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := validConfig()
			p, err := New(config)
			if err != nil {
				t.Fatal(err)
			}
			p.cfg.Resolver = staticResolver(tt.addresses)
			ips, err := p.resolveAllowed(baseContext(), Policy{Hosts: []string{"api.example.com"}, Ports: []uint16{443}}, tt.host, tt.port)
			if (err != nil) != tt.wantErr {
				t.Fatalf("resolve error = %v, wantErr %v", err, tt.wantErr)
			}
			if err == nil && len(ips) == 0 {
				t.Fatal("allowed target resolved to no addresses")
			}
		})
	}
}

func TestResolveAllowedRejectsEveryBlockedSpecialPurposePrefix(t *testing.T) {
	for _, prefix := range blockedPrefixes {
		prefix := prefix
		t.Run(prefix.String(), func(t *testing.T) {
			p, err := New(validConfig())
			if err != nil {
				t.Fatal(err)
			}
			p.cfg.Resolver = staticResolver{{IP: net.IP(netip.AddrFrom16(prefix.Addr().As16()).AsSlice())}}
			if _, err := p.resolveAllowed(baseContext(), Policy{Hosts: []string{"api.example.com"}, Ports: []uint16{443}}, "api.example.com", 443); !errors.Is(err, ErrDenied) {
				t.Fatalf("special-purpose prefix %s was allowed: %v", prefix, err)
			}
		})
	}
}

type recordingDialer struct {
	network string
	address string
}

func (d *recordingDialer) DialContext(_ context.Context, network, address string) (net.Conn, error) {
	d.network, d.address = network, address
	return nil, errors.New("test dial stop")
}

func TestDialPinnedUsesResolvedAddressInsteadOfHostname(t *testing.T) {
	p, err := New(validConfig())
	if err != nil {
		t.Fatal(err)
	}
	dialer := &recordingDialer{}
	p.cfg.Dialer = dialer
	_, err = p.dialPinned(baseContext(), 443, []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}})
	if err == nil {
		t.Fatal("expected the recording dialer to stop the connection")
	}
	if dialer.network != "tcp" || dialer.address != "93.184.216.34:443" {
		t.Fatalf("dial target = %s %q, want pinned IP literal", dialer.network, dialer.address)
	}
}

func TestNewRequiresAuthorizationAuditAndCertificate(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Config)
	}{
		{name: "authorization", mutate: func(c *Config) { c.Authorize = nil }},
		{name: "audit", mutate: func(c *Config) { c.Audit = nil }},
		{name: "certificate", mutate: func(c *Config) { c.Certificate = nil }},
		{name: "failure handler", mutate: func(c *Config) { c.OnFailure = nil }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validConfig()
			tc.mutate(&cfg)
			if _, err := New(cfg); err == nil {
				t.Fatal("incomplete proxy configuration accepted")
			}
		})
	}
}

func TestResolveRequiresNodeContextAndExactAllowlist(t *testing.T) {
	p, err := New(validConfig())
	if err != nil {
		t.Fatal(err)
	}
	p.cfg.Resolver = staticResolver{{IP: net.ParseIP("93.184.216.34")}}
	policy := Policy{Hosts: []string{"api.example.com"}, Ports: []uint16{443}}
	if _, err := p.resolveAllowed(context.Background(), policy, "api.example.com", 443); !errors.Is(err, ErrDenied) {
		t.Fatalf("missing context = %v", err)
	}
	if _, err := p.resolveAllowed(baseContext(), Policy{Hosts: []string{"*.example.com"}, Ports: []uint16{443}}, "api.example.com", 443); !errors.Is(err, ErrDenied) {
		t.Fatalf("wildcard policy = %v", err)
	}
}

func TestParseAuthorityRejectsIPAndInvalidPorts(t *testing.T) {
	for _, authority := range []string{"127.0.0.1:443", "api.example.com:0", "api.example.com:99999", "*.example.com:443", "api.example.com"} {
		if _, _, err := parseAuthority(authority); err == nil {
			t.Errorf("accepted authority %q", authority)
		}
	}
}
