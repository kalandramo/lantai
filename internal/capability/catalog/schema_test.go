package catalog

import (
	"bytes"
	"encoding/json"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"os"
	"testing"
)

func TestCanonicalManifestSchema(t *testing.T) {
	raw, err := os.ReadFile("../../../schemas/capability.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	compiler := jsonschema.NewCompiler()
	compiler.UseLoader(localSchemasOnly{})
	if err := compiler.AddResource("urn:lantai:manifest", doc); err != nil {
		t.Fatal(err)
	}
	schema, err := compiler.Compile("urn:lantai:manifest")
	if err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir("../../../capabilities")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if file.IsDir() {
			continue
		}
		raw, err := os.ReadFile("../../../capabilities/" + file.Name())
		if err != nil {
			t.Fatal(err)
		}
		c, err := ParseYAML(raw)
		if err != nil {
			t.Fatal(err)
		}
		m, err := json.Marshal(c.Manifest())
		if err != nil {
			t.Fatal(err)
		}
		v, err := jsonschema.UnmarshalJSON(bytes.NewReader(m))
		if err != nil {
			t.Fatal(err)
		}
		if err := schema.Validate(v); err != nil {
			t.Fatalf("canonical schema disagrees for %s: %v", file.Name(), err)
		}
	}
}
