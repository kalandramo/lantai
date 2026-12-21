package platform

import "testing"

func TestCapabilityAuditCanonicalJSONSortsKeysAndOmitsEmptyOptionalFields(t *testing.T) {
	got, err := capabilityAuditCanonicalJSON(capabilityAuditHashInput{
		Type:    capabilityAuditEventType,
		Payload: capabilityAuditPayload{Capability: "demo.read@1", Outcome: "succeeded", NodeID: "audit", Attempt: 1, PrincipalID: "service<1>", PrincipalKind: "service", PolicyVersion: "policy@2"},
		Seq:     2, OccurredAt: "2026-12-21T10:00:00Z",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := "{\"occurred_at\":\"2026-12-21T10:00:00Z\",\"payload\":{\"attempt\":1,\"capability\":\"demo.read@1\",\"node_id\":\"audit\",\"outcome\":\"succeeded\",\"policy_version\":\"policy@2\",\"principal_id\":\"service<1>\",\"principal_kind\":\"service\"},\"seq\":2,\"type\":\"capability.invocation\"}"
	if string(got) != want {
		t.Fatalf("canonical audit envelope = %s, want %s", got, want)
	}
}
