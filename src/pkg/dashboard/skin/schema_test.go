package skin

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

// TestSchemaFileIsGenerated is the CI drift check for skin.schema.json: it
// fails when the committed schema no longer matches the Go types.
func TestSchemaFileIsGenerated(t *testing.T) {
	committed, err := os.ReadFile(SchemaFile)
	if err != nil {
		t.Fatal(err)
	}
	generated, err := SchemaJSON()
	if err != nil {
		t.Fatal(err)
	}
	var have, want any
	if err := json.Unmarshal(committed, &have); err != nil {
		t.Fatalf("%s is not JSON: %v", SchemaFile, err)
	}
	if err := json.Unmarshal(generated, &want); err != nil {
		t.Fatalf("SchemaJSON is not JSON: %v", err)
	}
	if !reflect.DeepEqual(have, want) {
		t.Fatalf("%s is stale; run `make skin-schema` (go generate ./pkg/dashboard/skin/) and commit it.\nwant:\n%s", SchemaFile, generated)
	}
}

func TestSchemaJSONDeterministic(t *testing.T) {
	a, err := SchemaJSON()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := SchemaJSON()
	if string(a) != string(b) {
		t.Fatal("SchemaJSON output changed between calls")
	}
}

func TestSchemaCoversEveryRuleField(t *testing.T) {
	// Every fieldRules key must name a real field, so a rename cannot
	// silently drop a constraint from the schema.
	types := map[string]reflect.Type{}
	for _, v := range []any{Skin{}, Metadata{}, Spec{}, Feel{}, Layout{}, Requires{}, Widget{}, Charts{}} {
		rt := reflect.TypeOf(v)
		types[rt.Name()] = rt
	}
	for key := range fieldRules {
		var typ, field string
		for i := range key {
			if key[i] == '.' {
				typ, field = key[:i], key[i+1:]
				break
			}
		}
		rt, ok := types[typ]
		if !ok {
			t.Errorf("field rule %s names an unknown type", key)
			continue
		}
		if _, ok := rt.FieldByName(field); !ok {
			t.Errorf("field rule %s names an unknown field", key)
		}
	}
}
