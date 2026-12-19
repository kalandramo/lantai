package platform

import (
	"strings"
	"testing"
	"time"
)

func TestCardActionTokenSignsAndRejectsTampering(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	service := &CardActionTokenService{
		key: []byte(strings.Repeat("k", 32)),
		now: func() time.Time { return now },
	}
	claims := cardActionTokenClaims{
		Version:     1,
		TokenID:     "123e4567-e89b-12d3-a456-426614174000",
		TenantID:    "123e4567-e89b-12d3-a456-426614174001",
		WorkspaceID: "123e4567-e89b-12d3-a456-426614174002",
		RunID:       "123e4567-e89b-12d3-a456-426614174003",
		HumanTaskID: "123e4567-e89b-12d3-a456-426614174004",
		PrincipalID: "123e4567-e89b-12d3-a456-426614174005",
		ActionKey:   "approve", SignalName: cardActionSignalName,
		SignalDedupKey: "123e4567-e89b-12d3-a456-426614174000", Decision: "completed",
		IssuedAtUnixNS: now.UnixNano(), ExpiresAtUnixNS: now.Add(time.Hour).UnixNano(),
	}
	token, err := service.sign(claims)
	if err != nil {
		t.Fatal(err)
	}
	got, err := service.verify([]byte(token))
	if err != nil || got != claims {
		t.Fatalf("verified claims=%+v err=%v", got, err)
	}
	tampered := token[:len(token)-1] + "x"
	if _, err := service.verify([]byte(tampered)); err == nil {
		t.Fatal("tampered token accepted")
	}
	service.now = func() time.Time { return now.Add(time.Hour) }
	if _, err := service.verify([]byte(token)); err == nil {
		t.Fatal("expired token accepted")
	}
}

func TestCardActionKeyUsesDomainSeparation(t *testing.T) {
	root := []byte(strings.Repeat("r", 32))
	derived := deriveCardActionKey(root)
	if string(derived) == string(root) {
		t.Fatal("card action key reused internal RPC root")
	}
	if string(derived) != string(deriveCardActionKey(root)) {
		t.Fatal("card action key derivation is not deterministic")
	}
}
