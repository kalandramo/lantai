package platform

import (
	"testing"

	"google.golang.org/grpc/credentials"
)

func TestChannelTriggerTransportCredentials(t *testing.T) {
	tests := []struct {
		target string
		want   string
		bad    bool
	}{
		{target: "127.0.0.1:9091", want: "insecure"},
		{target: "[::1]:9091", want: "insecure"},
		{target: "localhost:9091", want: "insecure"},
		{target: "workflow.internal:9091", want: "tls"},
		{target: "missing-port", bad: true},
	}
	for _, tc := range tests {
		t.Run(tc.target, func(t *testing.T) {
			got, err := channelTriggerTransportCredentials(tc.target)
			if tc.bad {
				if err == nil {
					t.Fatal("expected invalid target error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got == nil {
				t.Fatal("transport credentials are nil")
			}
			if protocol := credentialsProtocol(got); protocol != tc.want {
				t.Fatalf("security protocol = %q, want %q", protocol, tc.want)
			}
		})
	}
}

func credentialsProtocol(c credentials.TransportCredentials) string {
	return c.Info().SecurityProtocol
}
