package platform

import (
	"context"
	"encoding/json"
	"errors"
	"os"

	"github.com/kalandramo/lantai/internal/capability/broker"
)

// NewWorkflowAcceptanceBrokerFromEnvironment returns an explicit acceptance
// broker only for process-level runtime tests. Production startup keeps the
// Temporal/mixed runtime fail-closed until the real capability assembly is
// provided by bootstrap.
func NewWorkflowAcceptanceBrokerFromEnvironment() broker.Broker {
	if os.Getenv("WORKFLOW_ENGINE_ACCEPTANCE_BROKER") == "unavailable" {
		return unavailableCapabilityBroker{}
	}
	return nil
}

type unavailableCapabilityBroker struct{}

func (unavailableCapabilityBroker) Invoke(context.Context, broker.CapabilityRef, json.RawMessage, string) (broker.Result, error) {
	return broker.Result{}, errors.New("workflow acceptance broker: capability invocation unavailable")
}

func (unavailableCapabilityBroker) Compensate(context.Context, broker.CapabilityRef, broker.Result) error {
	return errors.New("workflow acceptance broker: compensation unavailable")
}
