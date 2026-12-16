package platform

import (
	"encoding/json"
	"testing"
)

func TestCompileStoredFlowUsesPinnedVersion(t *testing.T) {
	definition := testFlowDefinition(t, "end")
	flow, err := compileStoredFlow(definition, "demo", 7)
	if err != nil {
		t.Fatal(err)
	}
	if flow.Name != "demo" || flow.Version != 7 || flow.Start != "done" {
		t.Fatalf("compiled flow = %+v, want demo@7 starting at done", flow)
	}
}

func TestCompileStoredFlowRejectsInvalidOrUnsupportedDefinitions(t *testing.T) {
	tests := map[string][]byte{
		"invalid JSON":     []byte("{"),
		"unsupported node": testFlowDefinition(t, "agent"),
	}
	for name, definition := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := compileStoredFlow(definition, "demo", 1); err == nil {
				t.Fatal("compileStoredFlow succeeded for invalid definition")
			}
		})
	}
}

func testFlowDefinition(t *testing.T, nodeType string) []byte {
	t.Helper()
	definition := map[string]any{
		"apiVersion": "flow/v1",
		"kind":       "Flow",
		"metadata":   map[string]any{"name": "demo", "version": 99},
		"triggers":   []any{map[string]any{"id": "manual", "type": "manual", "start": "done"}},
		"nodes":      []any{map[string]any{"id": "done", "type": nodeType}},
	}
	raw, err := json.Marshal(definition)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
