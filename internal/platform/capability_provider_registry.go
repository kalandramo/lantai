package platform

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kalandramo/lantai/internal/capability/broker"
	"github.com/kalandramo/lantai/internal/capability/catalog"
)

var ErrCapabilityProviderNotRegistered = errors.New("platform: capability provider is not registered")

type CapabilityProviderKey struct {
	Type string
	Ref  string
}

// CapabilityProviderRegistry resolves only exact manifest provider identities.
// The constructor copies the registry so runtime behavior cannot change later.
type CapabilityProviderRegistry struct {
	providers map[CapabilityProviderKey]broker.Provider
}

var _ broker.Providers = (*CapabilityProviderRegistry)(nil)

func NewCapabilityProviderRegistry(providers map[CapabilityProviderKey]broker.Provider) (*CapabilityProviderRegistry, error) {
	copyOf := make(map[CapabilityProviderKey]broker.Provider, len(providers))
	for key, provider := range providers {
		if key.Type == "" || key.Ref == "" || provider == nil {
			return nil, errors.New("platform: capability provider registry contains an incomplete entry")
		}
		if _, exists := copyOf[key]; exists {
			return nil, fmt.Errorf("platform: duplicate capability provider %q/%q", key.Type, key.Ref)
		}
		copyOf[key] = provider
	}
	return &CapabilityProviderRegistry{providers: copyOf}, nil
}

func (r *CapabilityProviderRegistry) Resolve(_ context.Context, manifest catalog.Manifest) (broker.Provider, error) {
	if r == nil || manifest.Provider.Type == "" || manifest.Provider.Ref == "" {
		return nil, ErrCapabilityProviderNotRegistered
	}
	provider := r.providers[CapabilityProviderKey{Type: manifest.Provider.Type, Ref: manifest.Provider.Ref}]
	if provider == nil {
		return nil, fmt.Errorf("%w: %s/%s", ErrCapabilityProviderNotRegistered, manifest.Provider.Type, manifest.Provider.Ref)
	}
	return provider, nil
}

func NewProductionCapabilityBroker(db *pgxpool.Pool, providers broker.Providers) (broker.Broker, error) {
	if db == nil || providers == nil {
		return nil, errors.New("platform: production capability broker requires database and provider registry")
	}
	capabilityCatalog, err := NewCapabilityCatalog(db)
	if err != nil {
		return nil, err
	}
	authorizer, err := NewCapabilityPolicyAuthorizer(db)
	if err != nil {
		return nil, err
	}
	budget, err := NewPostgresBudgetLedger(db)
	if err != nil {
		return nil, err
	}
	limiter, err := NewPostgresCapabilityLimiter(db)
	if err != nil {
		return nil, err
	}
	ledger, err := NewPostgresInvocationLedger(db)
	if err != nil {
		return nil, err
	}
	auditor, err := NewPostgresCapabilityAuditor(db)
	if err != nil {
		return nil, err
	}
	return &broker.Service{
		Catalog: capabilityCatalog, Authorizer: authorizer, Budget: budget,
		Limiter: limiter, Providers: providers, Ledger: ledger, Audit: auditor,
		CompensationMapper: JSONPointerCompensationMapper{},
	}, nil
}
