package catalog

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func validManifest() Manifest {
	return Manifest{Name: "doc.parse", Version: 1, Kind: "invoke", Summary: "Parse a document", SideEffect: "query", Risk: "low", DataClassOut: "internal", TimeoutMax: "10s", Provider: Provider{Type: "connector", Ref: "document-parser"},
		InputSchema:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["file_id"],"properties":{"file_id":{"type":"string","minLength":1}}}`),
		OutputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["text"],"properties":{"text":{"type":"string"}}}`)}
}
func parseTestManifest(t *testing.T, m Manifest) (*Capability, error) {
	t.Helper()
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return Parse(raw)
}
func TestManifestRejectsInvalidRegistration(t *testing.T) {
	cases := []struct {
		name string
		edit func(*Manifest)
	}{
		{"name_separator", func(m *Manifest) { m.Name = "doc/parse" }},
		{"version", func(m *Manifest) { m.Version = 0 }},
		{"kind", func(m *Manifest) { m.Kind = "tool" }},
		{"risk", func(m *Manifest) { m.Risk = "unknown" }},
		{"data_class", func(m *Manifest) { m.DataClassOut = "secret" }},
		{"provider", func(m *Manifest) { m.Provider.Ref = "" }},
		{"timeout", func(m *Manifest) { m.TimeoutMax = "-1s" }},
		{"timeout_unit", func(m *Manifest) { m.TimeoutMax = "1ns" }},
		{"timeout_zero", func(m *Manifest) { m.TimeoutMax = "0s" }},
		{"timeout_overflow", func(m *Manifest) { m.TimeoutMax = "999999d" }},
		{"side_effect", func(m *Manifest) { m.SideEffect = "read" }},
		{"rate", func(m *Manifest) { m.RateLimit.PerRunCalls = -1 }},
		{"secret_ref", func(m *Manifest) { m.Auth = &Auth{} }},
		{"open_input", func(m *Manifest) { m.InputSchema = json.RawMessage(`{"type":"object"}`) }},
		{"bad_schema", func(m *Manifest) {
			m.OutputSchema = json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"x":{"type":"bad"}}}`)
		}},
		{"remote_reference", func(m *Manifest) {
			m.InputSchema = json.RawMessage(`{"type":"object","additionalProperties":false,"$ref":"https://example.invalid/schema"}`)
		}},
		{"missing_idempotency", func(m *Manifest) { m.SideEffect = "command"; m.Risk = "medium"; m.RequiresApproval = true }},
		{"irreversible_approval", func(m *Manifest) { m.SideEffect = "command"; m.Risk = "medium"; m.Idempotency = "key" }},
		{"irreversible_low_risk", func(m *Manifest) { m.SideEffect = "command"; m.Idempotency = "key"; m.RequiresApproval = true }},
		{"non_idempotent_retry", func(m *Manifest) {
			m.SideEffect = "command"
			m.Risk = "medium"
			m.Idempotency = "none"
			m.RequiresApproval = true
			m.Retry = &Retry{MaxAttempts: 2}
		}},
		{"event_side_effect", func(m *Manifest) { m.Kind = "event" }},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			m := validManifest()
			tt.edit(&m)
			if _, err := parseTestManifest(t, m); !errors.Is(err, ErrInvalidManifest) {
				t.Fatalf("expected rejection, got %v", err)
			}
		})
	}
	for _, raw := range []string{`{} {}`, `{"unexpected":true}`} {
		if _, err := Parse([]byte(raw)); !errors.Is(err, ErrInvalidManifest) {
			t.Fatalf("accepted %s", raw)
		}
	}
}
func TestCompiledManifestSchemaAndImmutability(t *testing.T) {
	m := validManifest()
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	c, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	for i := range raw {
		raw[i] = ' '
	}
	if c.Timeout() != 10*time.Second || c.Ref().String() != "doc.parse@1" {
		t.Fatal("wrong metadata")
	}
	if err := c.ValidateInput(json.RawMessage(`{"file_id":"f1"}`)); err != nil {
		t.Fatal(err)
	}
	for _, input := range []string{`{"file_id":1}`, `{"file_id":""}`, `{"file_id":"f","tenant_id":"other"}`, `null`, `[]`, `{}`, `{} {}`} {
		if c.ValidateInput(json.RawMessage(input)) == nil {
			t.Fatalf("accepted %s", input)
		}
	}
	if c.ValidateOutput(json.RawMessage(`{"text":"contract"}`)) != nil {
		t.Fatal("valid output rejected")
	}
	if c.ValidateOutput(json.RawMessage(`{"text":42}`)) == nil {
		t.Fatal("invalid output accepted")
	}
	metadata := c.Manifest()
	metadata.InputSchema[0] = ' '
	metadata.Provider.Ref = "mutated"
	if c.Manifest().Provider.Ref != "document-parser" || c.ValidateInput(json.RawMessage(`{"file_id":"f"}`)) != nil {
		t.Fatal("manifest mutated")
	}
}

func TestContractUpdateStatusV3ExposesCompensationContract(t *testing.T) {
	raw, err := os.ReadFile("../../../capabilities/contract.update_status.v3.yaml")
	if err != nil {
		t.Fatal(err)
	}
	capability, err := ParseYAML(raw)
	if err != nil {
		t.Fatalf("parse v3 manifest: %v", err)
	}
	manifest := capability.Manifest()
	if manifest.Name != "contract.update_status" || manifest.Version != 3 || manifest.Compensate == nil || manifest.Compensate.Capability != "contract.revert_status@2" {
		t.Fatalf("unexpected v3 identity/compensation: %+v", manifest)
	}
	if err := capability.ValidateInput(json.RawMessage(`{"contract_id":"c-1","status":"reviewed","risk":"high"}`)); err != nil {
		t.Fatalf("valid input rejected: %v", err)
	}
	for _, invalid := range []string{`{"contract_id":"c-1","status":"reviewed"}`, `{"contract_id":"c-1","status":"reviewed","risk":"high","tenant_id":"other"}`} {
		if err := capability.ValidateInput(json.RawMessage(invalid)); err == nil {
			t.Errorf("accepted invalid input %s", invalid)
		}
	}
	if err := capability.ValidateOutput(json.RawMessage(`{"ok":true,"contract_id":"c-1","previous_status":"draft"}`)); err != nil {
		t.Fatalf("valid compensation output rejected: %v", err)
	}
	for _, invalid := range []string{`{"ok":true}`, `{"ok":true,"contract_id":"c-1","previous_status":"draft","extra":true}`} {
		if err := capability.ValidateOutput(json.RawMessage(invalid)); err == nil {
			t.Errorf("accepted output without strict compensation contract: %s", invalid)
		}
	}
}
func TestValidateCompensationGraph(t *testing.T) {
	command := func(name, target string) *Capability {
		m := validManifest()
		m.Name = name
		m.SideEffect = "command"
		m.Risk = "medium"
		m.Idempotency = "key"
		m.RequiresApproval = true
		if target != "" {
			m.Compensate = &Compensation{Capability: target}
		}
		c, err := parseTestManifest(t, m)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	a, b, c := command("test.first", "test.second@1"), command("test.second", "test.third@1"), command("test.third", "")
	if err := ValidateSet([]*Capability{a, b, c}); err != nil {
		t.Fatal(err)
	}
	for _, set := range [][]*Capability{{a, b}, {a, b, command("test.third", "test.first@1")}, {a, a}, {nil}} {
		if !errors.Is(ValidateSet(set), ErrInvalidManifest) {
			t.Fatal("invalid compensation graph accepted")
		}
	}
}
func TestRepositoryManifestSet(t *testing.T) {
	files, err := os.ReadDir("../../../capabilities")
	if err != nil {
		t.Fatal(err)
	}
	var set []*Capability
	for _, file := range files {
		if !strings.HasSuffix(file.Name(), ".yaml") {
			continue
		}
		raw, err := os.ReadFile("../../../capabilities/" + file.Name())
		if err != nil {
			t.Fatal(err)
		}
		c, err := ParseYAML(raw)
		if err != nil {
			t.Fatalf("%s: %v", file.Name(), err)
		}
		set = append(set, c)
	}
	if len(set) < 4 {
		t.Fatalf("scenario A needs four manifests, got %d", len(set))
	}
	if err := ValidateSet(set); err != nil {
		t.Fatal(err)
	}
	if _, err := ParseYAML([]byte("name: x\nname: y\n")); err == nil {
		t.Fatal("duplicate keys accepted")
	}
	if _, err := ParseYAML([]byte("---\n{}\n---\n{}")); err == nil {
		t.Fatal("multiple documents accepted")
	}
}
