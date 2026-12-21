//go:build integration

package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kalandramo/lantai/internal/capability/broker"
	"github.com/kalandramo/lantai/internal/capability/catalog"
	"github.com/kalandramo/lantai/internal/execctx"
	"github.com/kalandramo/lantai/internal/workflow/engine"
	"github.com/kalandramo/lantai/internal/workflow/interpreter"
)

type productionBrokerTestProvider struct{ calls atomic.Int64 }

func (p *productionBrokerTestProvider) Invoke(_ context.Context, manifest catalog.Manifest, input json.RawMessage, key string) (json.RawMessage, error) {
	p.calls.Add(1)
	if strings.HasPrefix(manifest.Name, "it.compensate.") {
		return json.RawMessage(`{"ok":true}`), nil
	}
	var args struct {
		ContractID     string `json:"contract_id"`
		PreviousStatus string `json:"previous_status"`
	}
	_ = json.Unmarshal(input, &args)
	if args.ContractID == "" {
		args.ContractID = "contract-1"
	}
	if args.PreviousStatus == "" {
		args.PreviousStatus = "draft"
	}
	return json.RawMessage(fmt.Sprintf(`{"ok":true,"key":%q,"contract_id":%q,"previous_status":%q}`, key, args.ContractID, args.PreviousStatus)), nil
}

func TestProductionCapabilityBrokerPersistsAndReplaysCommand(t *testing.T) {
	pool := integrationPool(t)
	ctx := t.Context()
	tenant, run, workspace, flowID, principal, policyID := integrationUUID(t), integrationUUID(t), integrationUUID(t), integrationUUID(t), integrationUUID(t), integrationUUID(t)
	capabilityName := "it.command.c" + integrationUUID(t)[:8]
	compensatorName := "it.compensate.c" + integrationUUID(t)[:8]
	policyVersion := policyID + "@1"
	deadline := time.Now().UTC().Add(time.Minute).Truncate(time.Microsecond)
	manifest := fmt.Sprintf(`{"name":%q,"version":1,"kind":"invoke","summary":"production Broker integration","side_effect":"command","idempotency":"key","risk":"medium","compensate":{"capability":%q,"input_map":{"contract_id":"/contract_id","previous_status":"/previous_status"}},"input_schema":{"type":"object","additionalProperties":false,"required":["value"],"properties":{"value":{"type":"string"}}},"output_schema":{"type":"object","additionalProperties":false,"required":["ok","key","contract_id","previous_status"],"properties":{"ok":{"type":"boolean"},"key":{"type":"string"},"contract_id":{"type":"string"},"previous_status":{"type":"string"}}},"rate_limit":{"per_run_calls":5},"data_class_out":"internal","timeout_max":"10s","provider":{"type":"builtin","ref":"production-broker-test"}}`, capabilityName, compensatorName+"@1")
	compensatorManifest := fmt.Sprintf(`{"name":%q,"version":1,"kind":"invoke","summary":"integration compensator","side_effect":"command","idempotency":"key","risk":"medium","compensate":{"capability":"demo.final@1"},"input_schema":{"type":"object","additionalProperties":false,"required":["contract_id","previous_status"],"properties":{"contract_id":{"type":"string"},"previous_status":{"type":"string"}}},"output_schema":{"type":"object","additionalProperties":false,"required":["ok"],"properties":{"ok":{"type":"boolean"}}},"data_class_out":"internal","timeout_max":"10s","provider":{"type":"builtin","ref":"production-broker-test"}}`, compensatorName)
	if _, err := pool.Exec(ctx, "INSERT INTO cp.tenants (tenant_id,name,status,scheduler_weight,created_at) VALUES ($1,'production-broker-test','active',1,clock_timestamp())", tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "INSERT INTO cp.workspaces (tenant_id,workspace_id,name,created_at) VALUES ($1,$2,'production-broker-test',clock_timestamp())", tenant, workspace); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "INSERT INTO cp.flows (tenant_id,flow_id,workspace_id,name,created_at) VALUES ($1,$2,$3,'production-broker-test',clock_timestamp())", tenant, flowID, workspace); err != nil {
		t.Fatal(err)
	}
	runEC := execctx.ExecContext{TenantID: tenant, WorkspaceID: workspace, RunID: run, Principal: execctx.Principal{ID: principal, Kind: execctx.PrincipalService}, TraceID: "production-broker-it", PolicyVer: policyVersion, DataClass: execctx.DataClassInternal, Budget: execctx.BudgetLease{RemainingCalls: 3, RemainingMS: 30000}, Deadline: deadline}
	executionContextBytes, err := execctx.MarshalRunSnapshot(execctx.MustInject(ctx, runEC))
	if err != nil {
		t.Fatal(err)
	}
	flow, err := interpreter.NewFlow("production-broker-test", 1, "update", []interpreter.Node{
		{ID: "update", Type: interpreter.NodeCapability, Capability: capabilityName + "@1", Input: []byte(`{"value":"approved"}`), SideEffect: true, Next: "done", Timeout: time.Minute},
		{ID: "done", Type: interpreter.NodeEnd},
	})
	if err != nil {
		t.Fatal(err)
	}
	state := interpreter.State{RunID: run, TenantID: tenant, WorkspaceID: workspace, FlowName: flow.Name, FlowVersion: 1, Status: interpreter.StatusPending}
	stateBytes, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	principalJSON := fmt.Sprintf(`{"id":%q,"kind":"service"}`, principal)
	if _, err := pool.Exec(ctx, "INSERT INTO wf.runs (tenant_id,run_id,workspace_id,flow_id,flow_version,policy_ver,state,context,trigger_id,principal,execution_context,created_at,updated_at) VALUES ($1,$2,$3,$4,1,$5,'Pending',$6::jsonb,'production-broker-test',$7::jsonb,$8::jsonb,clock_timestamp(),clock_timestamp())", tenant, run, workspace, flowID, policyVersion, stateBytes, principalJSON, executionContextBytes); err != nil {
		t.Fatal(err)
	}
	started, err := interpreter.New(nil).Next(state, interpreter.Event{Seq: 1, Kind: interpreter.EvRunStarted, OccurredAt: deadline.Add(-time.Minute), Inputs: json.RawMessage("{}")}, flow)
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.ApplyTransition(execctx.MustInject(ctx, runEC), pool, started, 0, deadline.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "INSERT INTO cp.capabilities (name,version,kind,manifest,content_hash,registered_at) VALUES ($1,1,'invoke',$2,$3,clock_timestamp())", capabilityName, manifest, []byte{1}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "INSERT INTO cp.capabilities (name,version,kind,manifest,content_hash,registered_at) VALUES ($1,1,'invoke',$2,$3,clock_timestamp())", compensatorName, compensatorManifest, []byte{2}); err != nil {
		t.Fatal(err)
	}
	policyDoc := fmt.Sprintf(`{"schema_version":1,"rules":[{"effect":"allow","capability":%q,"when":"true"},{"effect":"allow","capability":%q,"when":"true"}]}`, capabilityName+"@1", compensatorName+"@1")
	if _, err := pool.Exec(ctx, "INSERT INTO cp.policies (tenant_id,policy_id,version,document,created_by,created_at) VALUES ($1,$2,1,$3::jsonb,$4,clock_timestamp())", tenant, policyID, policyDoc, principal); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = pool.Exec(cleanup, "DELETE FROM wf.capability_invocation_ledger WHERE tenant_id=$1", tenant)
		_, _ = pool.Exec(cleanup, "DELETE FROM wf.capability_budget_charges WHERE tenant_id=$1", tenant)
		_, _ = pool.Exec(cleanup, "DELETE FROM wf.run_budget_balances WHERE tenant_id=$1", tenant)
		_, _ = pool.Exec(cleanup, "DELETE FROM wf.capability_run_call_counts WHERE tenant_id=$1", tenant)
		_, _ = pool.Exec(cleanup, "DELETE FROM wf.capability_tenant_rate_buckets WHERE tenant_id=$1", tenant)
		_, _ = pool.Exec(cleanup, "DELETE FROM aud.audit_events WHERE tenant_id=$1", tenant)
		_, _ = pool.Exec(cleanup, "DELETE FROM aud.chain_heads WHERE tenant_id=$1", tenant)
		_, _ = pool.Exec(cleanup, "DELETE FROM wf.runs WHERE tenant_id=$1", tenant)
		_, _ = pool.Exec(cleanup, "DELETE FROM cp.flows WHERE tenant_id=$1", tenant)
		_, _ = pool.Exec(cleanup, "DELETE FROM cp.workspaces WHERE tenant_id=$1", tenant)
		_, _ = pool.Exec(cleanup, "DELETE FROM cp.tenants WHERE tenant_id=$1", tenant)
		_, _ = pool.Exec(cleanup, "DELETE FROM cp.capabilities WHERE name=$1 AND version=1", capabilityName)
		_, _ = pool.Exec(cleanup, "DELETE FROM cp.capabilities WHERE name=$1 AND version=1", compensatorName)
	})
	provider := &productionBrokerTestProvider{}
	registry, err := NewCapabilityProviderRegistry(map[CapabilityProviderKey]broker.Provider{{Type: "builtin", Ref: "production-broker-test"}: provider})
	if err != nil {
		t.Fatal(err)
	}
	callBroker, err := NewProductionCapabilityBroker(pool, registry)
	if err != nil {
		t.Fatal(err)
	}
	ec := execctx.ExecContext{TenantID: tenant, WorkspaceID: workspace, RunID: run, NodeID: "update", Attempt: 1, Principal: execctx.Principal{ID: principal, Kind: execctx.PrincipalService}, TraceID: "production-broker-it", PolicyVer: policyVersion, DataClass: execctx.DataClassInternal, Budget: execctx.BudgetLease{RemainingCalls: 3, RemainingMS: 30000}, Deadline: deadline}
	callCtx := execctx.MustInject(ctx, ec)
	ref := broker.CapabilityRef{Name: capabilityName, Version: 1}
	first, err := callBroker.Invoke(callCtx, ref, json.RawMessage(`{"value":"approved"}`), "stable-command-key")
	if err != nil {
		t.Fatalf("first production Broker call: %v", err)
	}
	second, err := callBroker.Invoke(callCtx, ref, json.RawMessage(`{"value":"approved"}`), "stable-command-key")
	if err != nil {
		t.Fatalf("replayed production Broker call: %v", err)
	}
	var firstOutput, secondOutput map[string]any
	if err := json.Unmarshal(first.Output, &firstOutput); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(second.Output, &secondOutput); err != nil {
		t.Fatal(err)
	}
	if provider.calls.Load() != 1 || !reflect.DeepEqual(firstOutput, secondOutput) || first.AuditRef == "" || second.AuditRef == "" {
		t.Fatalf("unexpected invocation/replay: provider_calls=%d first=%+v second=%+v", provider.calls.Load(), first, second)
	}
	if err := callBroker.Compensate(callCtx, ref, first); err != nil {
		t.Fatalf("production Broker compensation: %v", err)
	}
	workerCtx := execctx.MustInject(ctx, execctx.ExecContext{TenantID: tenant, WorkspaceID: workspace, Principal: execctx.Principal{ID: principal, Kind: execctx.PrincipalService}, TraceID: "production-broker-worker", PolicyVer: policyVersion, DataClass: execctx.DataClassInternal, Deadline: deadline})
	claimed, err := engine.ClaimTenantTasks(workerCtx, pool, "capability", "production-broker-worker", 1, time.Minute)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim workflow capability task: count=%d err=%v", len(claimed), err)
	}
	resolve := func(_ context.Context, name string, version int64) (*interpreter.Flow, error) {
		if name != flow.Name || version != flow.Version {
			return nil, fmt.Errorf("unexpected flow %s@%d", name, version)
		}
		return flow, nil
	}
	if err := engine.ExecuteCapabilityTask(workerCtx, pool, interpreter.New(nil), resolve, callBroker, claimed[0], deadline.Add(-time.Minute)); err != nil {
		t.Fatalf("execute workflow capability task through production Broker: %v", err)
	}
	if provider.calls.Load() != 3 {
		t.Fatalf("workflow capability task did not reach production Provider: provider_calls=%d", provider.calls.Load())
	}
	var runState string
	if err := pool.QueryRow(ctx, "SELECT state FROM wf.runs WHERE tenant_id=$1 AND run_id=$2", tenant, run).Scan(&runState); err != nil {
		t.Fatal(err)
	}
	if runState != "Succeeded" {
		t.Fatalf("workflow Run state = %s, want Succeeded", runState)
	}
	var events int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM aud.audit_events WHERE tenant_id=$1 AND run_id=$2 AND type=$3", tenant, run, capabilityAuditEventType).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if events != 4 {
		t.Fatalf("audit events = %d, want two direct calls, compensation, and one workflow task", events)
	}
}
