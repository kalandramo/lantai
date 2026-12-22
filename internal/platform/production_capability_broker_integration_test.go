//go:build integration

package platform

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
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

type productionBrokerTestProvider struct {
	calls            atomic.Int64
	compensatedInput json.RawMessage
}

func (p *productionBrokerTestProvider) Invoke(_ context.Context, manifest catalog.Manifest, input json.RawMessage, key string) (json.RawMessage, error) {
	p.calls.Add(1)
	if strings.HasPrefix(manifest.Name, "it.compensate.") {
		p.compensatedInput = append(p.compensatedInput[:0], input...)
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
	return json.RawMessage(fmt.Sprintf(`{"ok":true,"contract_id":%q,"previous_status":%q}`, args.ContractID, args.PreviousStatus)), nil
}

func TestProductionCapabilityBrokerPersistsAndReplaysCommand(t *testing.T) {
	pool := integrationPool(t)
	ctx := t.Context()
	tenant, otherTenant, run, workspace, flowID, principal, policyID := integrationUUID(t), integrationUUID(t), integrationUUID(t), integrationUUID(t), integrationUUID(t), integrationUUID(t), integrationUUID(t)
	capabilityName := "it.command.c" + integrationUUID(t)[:8]
	compensatorName := "it.compensate.c" + integrationUUID(t)[:8]
	policyVersion := policyID + "@1"
	deadline := time.Now().UTC().Add(time.Minute).Truncate(time.Microsecond)
	v3Raw, err := os.ReadFile("../../capabilities/contract.update_status.v3.yaml")
	if err != nil {
		t.Fatal(err)
	}
	v3Capability, err := catalog.ParseYAML(v3Raw)
	if err != nil {
		t.Fatal(err)
	}
	v3Manifest := v3Capability.Manifest()
	v3Manifest.Name = capabilityName
	v3Manifest.Compensate.Capability = compensatorName + "@2"
	v3Manifest.Provider = catalog.Provider{Type: "builtin", Ref: "production-broker-test"}
	manifestBytes, err := json.Marshal(v3Manifest)
	if err != nil {
		t.Fatal(err)
	}
	manifest := string(manifestBytes)
	compensatorManifest := fmt.Sprintf(`{"name":%q,"version":2,"kind":"invoke","summary":"integration compensator","side_effect":"command","idempotency":"key","risk":"medium","requires_approval":true,"compensate":{"capability":"demo.final@1"},"input_schema":{"type":"object","additionalProperties":false,"required":["contract_id","previous_status"],"properties":{"contract_id":{"type":"string"},"previous_status":{"type":"string"}}},"output_schema":{"type":"object","additionalProperties":false,"required":["ok"],"properties":{"ok":{"type":"boolean"}}},"data_class_out":"internal","timeout_max":"10s","provider":{"type":"builtin","ref":"production-broker-test"}}`, compensatorName)
	if _, err := pool.Exec(ctx, "INSERT INTO cp.tenants (tenant_id,name,status,scheduler_weight,created_at) VALUES ($1,'production-broker-test','active',1,clock_timestamp())", tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "INSERT INTO cp.tenants (tenant_id,name,status,scheduler_weight,created_at) VALUES ($1,'production-broker-other-tenant-test','active',1,clock_timestamp())", otherTenant); err != nil {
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
		{ID: "update", Type: interpreter.NodeCapability, Capability: capabilityName + "@3", Input: []byte(`{"contract_id":"contract-1","status":"reviewed","risk":"high"}`), SideEffect: true, Next: "done", Timeout: time.Minute},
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
	if _, err := pool.Exec(ctx, "INSERT INTO cp.capabilities (name,version,kind,manifest,content_hash,registered_at) VALUES ($1,3,'invoke',$2,$3,clock_timestamp())", capabilityName, manifest, []byte{1}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "INSERT INTO cp.capabilities (name,version,kind,manifest,content_hash,registered_at) VALUES ($1,2,'invoke',$2,$3,clock_timestamp())", compensatorName, compensatorManifest, []byte{2}); err != nil {
		t.Fatal(err)
	}
	policyDoc := fmt.Sprintf(`{"schema_version":1,"rules":[{"effect":"allow","capability":%q,"when":"true"},{"effect":"allow","capability":%q,"when":"true","requires_approval":true}]}`, capabilityName+"@3", compensatorName+"@2")
	if _, err := pool.Exec(ctx, "INSERT INTO cp.policies (tenant_id,policy_id,version,document,created_by,created_at) VALUES ($1,$2,1,$3::jsonb,$4,clock_timestamp())", tenant, policyID, policyDoc, principal); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "INSERT INTO cp.policies (tenant_id,policy_id,version,document,created_by,created_at) VALUES ($1,$2,1,$3::jsonb,$4,clock_timestamp())", otherTenant, policyID, policyDoc, principal); err != nil {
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
		_, _ = pool.Exec(cleanup, "DELETE FROM aud.audit_events WHERE tenant_id=$1", otherTenant)
		_, _ = pool.Exec(cleanup, "DELETE FROM aud.chain_heads WHERE tenant_id=$1", otherTenant)
		_, _ = pool.Exec(cleanup, "DELETE FROM cp.policies WHERE tenant_id=$1", otherTenant)
		_, _ = pool.Exec(cleanup, "DELETE FROM cp.tenants WHERE tenant_id=$1", otherTenant)
		_, _ = pool.Exec(cleanup, "DELETE FROM wf.runs WHERE tenant_id=$1", tenant)
		_, _ = pool.Exec(cleanup, "DELETE FROM cp.flows WHERE tenant_id=$1", tenant)
		_, _ = pool.Exec(cleanup, "DELETE FROM cp.workspaces WHERE tenant_id=$1", tenant)
		_, _ = pool.Exec(cleanup, "DELETE FROM cp.tenants WHERE tenant_id=$1", tenant)
		_, _ = pool.Exec(cleanup, "DELETE FROM cp.capabilities WHERE name=$1 AND version=3", capabilityName)
		_, _ = pool.Exec(cleanup, "DELETE FROM cp.capabilities WHERE name=$1 AND version=2", compensatorName)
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
	ref := broker.CapabilityRef{Name: capabilityName, Version: 3}
	updateInput := json.RawMessage(`{"contract_id":"contract-1","status":"reviewed","risk":"high"}`)
	first, err := callBroker.Invoke(callCtx, ref, updateInput, "stable-command-key")
	if err != nil {
		t.Fatalf("first production Broker call: %v", err)
	}
	second, err := callBroker.Invoke(callCtx, ref, updateInput, "stable-command-key")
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
	compensatorRef := broker.CapabilityRef{Name: compensatorName, Version: 2}
	if _, err := callBroker.Invoke(callCtx, compensatorRef, json.RawMessage(`{"contract_id":"contract-1","previous_status":"draft"}`), "forged-compensation"); err == nil {
		t.Fatal("normal invocation must not satisfy approval-required compensation policy")
	}
	forgedResult := first
	forgedResult.Output = json.RawMessage(`{"ok":true,"contract_id":"contract-2","previous_status":"draft"}`)
	if err := callBroker.Compensate(callCtx, ref, forgedResult); err == nil {
		t.Fatal("compensation must reject a result that differs from the successful source ledger record")
	}
	missingSource := first
	missingSource.IdempotencyKey = "not-in-the-source-ledger"
	if err := callBroker.Compensate(callCtx, ref, missingSource); err == nil {
		t.Fatal("compensation must reject a source idempotency key without a success record")
	}
	otherRunEC := ec
	otherRunEC.RunID = integrationUUID(t)
	if err := callBroker.Compensate(execctx.MustInject(ctx, otherRunEC), ref, first); err == nil {
		t.Fatal("compensation must reject source evidence from another Run")
	}
	otherTenantEC := ec
	otherTenantEC.TenantID = otherTenant
	if err := callBroker.Compensate(execctx.MustInject(ctx, otherTenantEC), ref, first); err == nil {
		t.Fatal("compensation must reject source evidence from another tenant")
	}
	if err := callBroker.Compensate(callCtx, ref, first); err != nil {
		var invocationErr *broker.InvocationError
		if errors.As(err, &invocationErr) {
			t.Fatalf("production Broker compensation: %v (cause: %v)", err, invocationErr.Cause)
		}
		t.Fatalf("production Broker compensation: %v", err)
	}
	recoveryEC := ec
	recoveryEC.NodeID = "different-recovery-node"
	recoveryEC.Attempt++
	if err := callBroker.Compensate(execctx.MustInject(ctx, recoveryEC), ref, first); err != nil {
		t.Fatalf("idempotent production Broker compensation retry: %v", err)
	}
	if provider.calls.Load() != 2 {
		t.Fatalf("compensation retry repeated external effect: provider_calls=%d", provider.calls.Load())
	}
	var mappedInput map[string]string
	if err := json.Unmarshal(provider.compensatedInput, &mappedInput); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(mappedInput, map[string]string{"contract_id": "contract-1", "previous_status": "draft"}) {
		t.Fatalf("v3 compensation did not map the provider's prior state: %s", provider.compensatedInput)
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
	if events != 8 {
		t.Fatalf("audit events = %d, want two direct calls, three rejected attempts, two compensation attempts, and one workflow task", events)
	}
	var compensationAuditEvents int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM aud.audit_events WHERE tenant_id=$1 AND run_id=$2 AND type=$3 AND payload->>'capability'=$4 AND payload->>'compensation_source'=$5", tenant, run, capabilityAuditEventType, compensatorName+"@2", capabilityName+"@3").Scan(&compensationAuditEvents); err != nil {
		t.Fatal(err)
	}
	if compensationAuditEvents != 4 {
		t.Fatalf("compensation attempts were not attributed to their source capability in the audit chain: count=%d", compensationAuditEvents)
	}
	sourceKeyDigest := sha256.Sum256([]byte("stable-command-key"))
	sourceKeyHash := hex.EncodeToString(sourceKeyDigest[:])
	var sourceKeyHashEvents int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM aud.audit_events WHERE tenant_id=$1 AND run_id=$2 AND type=$3 AND payload->>'capability'=$4 AND payload->>'compensation_source_key_hash'=$5", tenant, run, capabilityAuditEventType, compensatorName+"@2", sourceKeyHash).Scan(&sourceKeyHashEvents); err != nil {
		t.Fatal(err)
	}
	if sourceKeyHashEvents != 3 {
		t.Fatalf("source-key-bearing compensation attempts are not bound to the source idempotency key hash: matching=%d want=3", sourceKeyHashEvents)
	}
	var crossRunAuditEvents int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM aud.audit_events WHERE tenant_id=$1 AND run_id=$2 AND type=$3 AND payload->>'outcome'='policy_denied' AND payload->>'compensation_source'=$4", tenant, otherRunEC.RunID, capabilityAuditEventType, capabilityName+"@3").Scan(&crossRunAuditEvents); err != nil {
		t.Fatal(err)
	}
	if crossRunAuditEvents != 1 {
		t.Fatalf("cross-Run compensation rejection was not audited: count=%d", crossRunAuditEvents)
	}
	var crossTenantAuditEvents int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM aud.audit_events WHERE tenant_id=$1 AND run_id=$2 AND type=$3 AND payload->>'outcome'='policy_denied' AND payload->>'compensation_source'=$4", otherTenant, run, capabilityAuditEventType, capabilityName+"@3").Scan(&crossTenantAuditEvents); err != nil {
		t.Fatal(err)
	}
	if crossTenantAuditEvents != 1 {
		t.Fatalf("cross-tenant compensation rejection was not audited: count=%d", crossTenantAuditEvents)
	}
}
