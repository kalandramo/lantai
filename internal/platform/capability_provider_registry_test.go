package platform

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/kalandramo/lantai/internal/capability/broker"
	"github.com/kalandramo/lantai/internal/capability/catalog"
)

type registryTestProvider struct{ marker string }

func (p registryTestProvider) Invoke(context.Context, catalog.Manifest, json.RawMessage, string) (json.RawMessage, error) {
	return json.Marshal(map[string]string{"provider": p.marker})
}

func TestCapabilityProviderRegistryResolvesExactManifestIdentity(t *testing.T) {
	provider := registryTestProvider{marker: "first"}
	entries := map[CapabilityProviderKey]broker.Provider{{Type: "connector", Ref: "internal-crm-http"}: provider}
	registry, err := NewCapabilityProviderRegistry(entries)
	if err != nil {
		t.Fatal(err)
	}
	entries[CapabilityProviderKey{Type: "connector", Ref: "internal-crm-http"}] = registryTestProvider{marker: "mutated"}
	got, err := registry.Resolve(t.Context(), catalog.Manifest{Provider: catalog.Provider{Type: "connector", Ref: "internal-crm-http"}})
	if err != nil || got == nil {
		t.Fatalf("resolve registered provider: %v", err)
	}
	if _, err := registry.Resolve(t.Context(), catalog.Manifest{Provider: catalog.Provider{Type: "plugin", Ref: "internal-crm-http"}}); !errors.Is(err, ErrCapabilityProviderNotRegistered) {
		t.Fatalf("provider type mismatch did not fail closed: %v", err)
	}
	if _, err := NewCapabilityProviderRegistry(map[CapabilityProviderKey]broker.Provider{{Type: "builtin", Ref: "empty"}: nil}); err == nil {
		t.Fatal("nil provider accepted")
	}
}
