package platform

import (
	"context"
	"errors"
	"testing"

	"github.com/kalandramo/lantai/internal/capability/catalog"
	"github.com/kalandramo/lantai/internal/execctx"
)

func TestCapabilityPolicyAuthorizerDefaultDenyAndDenyOverridesAllow(t *testing.T) {
	ec := policyTestContext()
	manifest := catalog.Manifest{Name: "crm.contact.read", Version: 1, SideEffect: "query", Risk: "low", DataClassOut: "internal"}
	cases := []struct {
		name      string
		document  string
		wantAllow bool
	}{
		{name: "no matching allow", document: `{"schema_version":1,"rules":[{"effect":"allow","capability":"crm.contact.write@1","when":"true"}]}`},
		{name: "matching allow", document: `{"schema_version":1,"rules":[{"effect":"allow","capability":"crm.contact.read@1","when":"principal.kind == 'user'"}]}`, wantAllow: true},
		{name: "deny overrides allow", document: `{"schema_version":1,"rules":[{"effect":"allow","capability":"crm.contact.read@1","when":"true"},{"effect":"deny","capability":"crm.contact.read@1","when":"principal.id == 'principal-a'"}]}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := authorizeCapabilityPolicy(context.Background(), []byte(tc.document), ec, manifest)
			if tc.wantAllow && err != nil {
				t.Fatalf("expected allow, got %v", err)
			}
			if !tc.wantAllow && !errors.Is(err, ErrCapabilityPolicyDenied) {
				t.Fatalf("expected policy denial, got %v", err)
			}
		})
	}
}

func TestCapabilityPolicyAuthorizerFailsClosed(t *testing.T) {
	ec := policyTestContext()
	manifest := catalog.Manifest{Name: "crm.contact.read", Version: 1, SideEffect: "query", Risk: "low", DataClassOut: "internal"}
	for name, document := range map[string]string{
		"invalid CEL":                  `{"schema_version":1,"rules":[{"effect":"allow","capability":"crm.contact.read@1","when":"principal.missing == 'x'"}]}`,
		"invalid unrelated CEL":        `{"schema_version":1,"rules":[{"effect":"deny","capability":"crm.contact.write@1","when":"principal.missing == 'x'"},{"effect":"allow","capability":"crm.contact.read@1","when":"true"}]}`,
		"unknown document field":       `{"schema_version":1,"rules":[{"effect":"allow","capability":"crm.contact.read@1","when":"true"}],"fallback":"allow"}`,
		"invalid capability reference": `{"schema_version":1,"rules":[{"effect":"allow","capability":"not a ref","when":"true"}]}`,
		"non boolean expression":       `{"schema_version":1,"rules":[{"effect":"allow","capability":"crm.contact.read@1","when":"'allow'"}]}`,
		"rule approval":                `{"schema_version":1,"rules":[{"effect":"allow","capability":"crm.contact.read@1","when":"true","requires_approval":true}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			if err := authorizeCapabilityPolicy(context.Background(), []byte(document), ec, manifest); !errors.Is(err, ErrCapabilityPolicyDenied) {
				t.Fatalf("expected fail-closed denial, got %v", err)
			}
		})
	}
	manifest.RequiresApproval = true
	allow := []byte(`{"schema_version":1,"rules":[{"effect":"allow","capability":"crm.contact.read@1","when":"true"}]}`)
	if err := authorizeCapabilityPolicy(context.Background(), allow, ec, manifest); !errors.Is(err, ErrCapabilityPolicyDenied) {
		t.Fatalf("manifest approval requirement must deny without evidence, got %v", err)
	}
}

func TestCompensationEvidenceSatisfiesApprovalButCannotOverrideDeny(t *testing.T) {
	ec := policyTestContext()
	manifest := catalog.Manifest{Name: "crm.contact.revert", Version: 2, SideEffect: "command", Risk: "medium", DataClassOut: "internal", RequiresApproval: true}
	allowWithApproval := []byte(`{"schema_version":1,"rules":[{"effect":"allow","capability":"crm.contact.revert@2","when":"true","requires_approval":true}]}`)
	if err := authorizeCapabilityPolicyWithEvidence(context.Background(), allowWithApproval, ec, manifest, true); err != nil {
		t.Fatalf("verified compensation evidence should satisfy approval requirements: %v", err)
	}
	denyOverridesEvidence := []byte(`{"schema_version":1,"rules":[{"effect":"allow","capability":"crm.contact.revert@2","when":"true","requires_approval":true},{"effect":"deny","capability":"crm.contact.revert@2","when":"true"}]}`)
	if err := authorizeCapabilityPolicyWithEvidence(context.Background(), denyOverridesEvidence, ec, manifest, true); !errors.Is(err, ErrCapabilityPolicyDenied) {
		t.Fatalf("compensation evidence must not override explicit deny: %v", err)
	}
}

func TestCapabilityPolicyAuthorizerRejectsExpiredContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	document := []byte(`{"schema_version":1,"rules":[{"effect":"allow","capability":"crm.contact.read@1","when":"true"}]}`)
	manifest := catalog.Manifest{Name: "crm.contact.read", Version: 1, SideEffect: "query", Risk: "low", DataClassOut: "internal"}
	if err := authorizeCapabilityPolicy(ctx, document, policyTestContext(), manifest); !errors.Is(err, ErrCapabilityPolicyDenied) {
		t.Fatalf("expired context must deny, got %v", err)
	}
}

func TestParsePolicyVersionRequiresCanonicalUUIDAndPositiveVersion(t *testing.T) {
	const valid = "11111111-1111-4111-8111-111111111111@7"
	if _, version, err := parsePolicyVersion(valid); err != nil || version != 7 {
		t.Fatalf("parse valid policy version: version=%d err=%v", version, err)
	}
	for _, invalid := range []string{"11111111-1111-4111-8111-111111111111@0", "11111111-1111-4111-8111-111111111111@07", "11111111-1111-4111-8111-111111111111@1@2", "not-a-uuid@1"} {
		if _, _, err := parsePolicyVersion(invalid); err == nil {
			t.Errorf("expected %q to be rejected", invalid)
		}
	}
}

func policyTestContext() execctx.ExecContext {
	return execctx.ExecContext{
		TenantID: "11111111-1111-4111-8111-111111111111", WorkspaceID: "22222222-2222-4222-8222-222222222222",
		RunID: "33333333-3333-4333-8333-333333333333", NodeID: "lookup", PolicyVer: "44444444-4444-4444-8444-444444444444@2",
		Principal: execctx.Principal{ID: "principal-a", Kind: execctx.PrincipalUser},
	}
}
