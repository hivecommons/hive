package benchmarks

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
)

// resultSchemaJSON is a copy of hivecommons/benchmarks
// schema/result.schema.json. A new enum value must land there and here before
// the exporter emits it: the hub rejects records this copy does not accept.
//
//go:embed result.schema.json
var resultSchemaJSON []byte

var resultSchema = sync.OnceValues(func() (*jsonschema.Resolved, error) {
	var s jsonschema.Schema
	if err := json.Unmarshal(resultSchemaJSON, &s); err != nil {
		return nil, fmt.Errorf("parse benchmark result schema: %w", err)
	}
	return s.Resolve(nil)
})

// formatLayouts are the "format" values the benchmarks build enforces.
// jsonschema-go treats format as an annotation, so they are checked here.
var formatLayouts = map[string]string{"date-time": time.RFC3339, "date": time.DateOnly}

// ValidateRecord reports whether r, as it would be serialized, satisfies the
// published record schema. The error names the failing field.
func ValidateRecord(r Record) error {
	schema, err := resultSchema()
	if err != nil {
		return err
	}
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	if err := schema.Validate(v); err != nil {
		return err
	}
	return checkFormats("", schema.Schema(), v)
}

func checkFormats(path string, s *jsonschema.Schema, v any) error {
	if str, ok := v.(string); ok {
		if layout, ok := formatLayouts[s.Format]; ok {
			if _, err := time.Parse(layout, str); err != nil {
				return fmt.Errorf("validating %s: format: %q is not a valid %s", path, str, s.Format)
			}
		}
		return nil
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	for name, sub := range s.Properties {
		if val, ok := obj[name]; ok {
			if err := checkFormats(path+"/properties/"+name, sub, val); err != nil {
				return err
			}
		}
	}
	return nil
}
