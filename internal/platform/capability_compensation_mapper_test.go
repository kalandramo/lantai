package platform

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/kalandramo/lantai/internal/capability/broker"
	"github.com/kalandramo/lantai/internal/capability/catalog"
)

func TestJSONPointerCompensationMapperBuildsValidatedTargetInput(t *testing.T) {
	mapper := JSONPointerCompensationMapper{}
	compensation := catalog.Compensation{InputMap: map[string]json.RawMessage{
		"contract_id":     json.RawMessage(`"/contract~1id"`),
		"previous_status": json.RawMessage(`"/history/0/status"`),
	}}
	got, err := mapper.Map(context.Background(), compensation, broker.Result{Output: json.RawMessage(`{"contract/id":"c-1","history":[{"status":"draft"}]}`)})
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]string
	if err := json.Unmarshal(got, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["contract_id"] != "c-1" || decoded["previous_status"] != "draft" {
		t.Fatalf("mapped compensation input = %s", got)
	}
}

func TestJSONPointerCompensationMapperRejectsInvalidOrMissingPointers(t *testing.T) {
	mapper := JSONPointerCompensationMapper{}
	for name, pointer := range map[string]string{"bad_escape": "/value~2", "missing": "/absent", "scalar_traversal": "/value/child"} {
		t.Run(name, func(t *testing.T) {
			mapping := catalog.Compensation{InputMap: map[string]json.RawMessage{"target": json.RawMessage(mustJSONPointerTest(t, pointer))}}
			if _, err := mapper.Map(context.Background(), mapping, broker.Result{Output: json.RawMessage(`{"value":"scalar"}`)}); err == nil {
				t.Fatal("invalid compensation pointer accepted")
			}
		})
	}
	if _, err := mapper.Map(context.Background(), catalog.Compensation{}, broker.Result{Output: json.RawMessage(`{}`)}); err == nil {
		t.Fatal("empty compensation input map accepted")
	}
}

func mustJSONPointerTest(t *testing.T, value string) []byte {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}
