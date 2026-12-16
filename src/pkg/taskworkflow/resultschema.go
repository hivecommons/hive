package taskworkflow

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
)

// Step results are strings, but a step may declare result_schema so its
// result is JSON the next steps can read with {{steps.X.result.field}}.
// The schema is a small JSON Schema subset: type, properties, required,
// items, enum, minimum, maximum and additionalProperties (boolean). Any
// other keyword is refused when the workflow is validated, so a typo is
// not silently ignored.

// MaxSchemaDepth bounds schema nesting.
const MaxSchemaDepth = 8

var schemaTypes = map[string]bool{
	"object": true, "array": true, "string": true, "number": true,
	"integer": true, "boolean": true, "null": true,
}

var schemaKeywords = map[string]bool{
	"type": true, "properties": true, "required": true, "items": true,
	"enum": true, "minimum": true, "maximum": true, "additionalProperties": true,
	"description": true,
}

// checkSchema reports why schema is not a usable result_schema, or "".
func checkSchema(schema map[string]any, depth int) string {
	if depth > MaxSchemaDepth {
		return fmt.Sprintf("nested deeper than %d levels", MaxSchemaDepth)
	}
	keys := make([]string, 0, len(schema))
	for k := range schema {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !schemaKeywords[k] {
			return fmt.Sprintf("unsupported keyword %q", k)
		}
	}
	if t, ok := schema["type"]; ok {
		ts, isStr := t.(string)
		if !isStr || !schemaTypes[ts] {
			return fmt.Sprintf("type %v must be one of object, array, string, number, integer, boolean, null", t)
		}
	}
	if props, ok := schema["properties"]; ok {
		pm, isMap := props.(map[string]any)
		if !isMap {
			return "properties must be an object"
		}
		names := make([]string, 0, len(pm))
		for n := range pm {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			sub, isMap := pm[n].(map[string]any)
			if !isMap {
				return fmt.Sprintf("properties.%s must be a schema object", n)
			}
			if why := checkSchema(sub, depth+1); why != "" {
				return "properties." + n + ": " + why
			}
		}
	}
	if req, ok := schema["required"]; ok {
		list, isList := req.([]any)
		if !isList {
			return "required must be a list of property names"
		}
		for _, r := range list {
			if _, isStr := r.(string); !isStr {
				return "required must be a list of property names"
			}
		}
	}
	if it, ok := schema["items"]; ok {
		sub, isMap := it.(map[string]any)
		if !isMap {
			return "items must be a schema object"
		}
		if why := checkSchema(sub, depth+1); why != "" {
			return "items: " + why
		}
	}
	if e, ok := schema["enum"]; ok {
		if list, isList := e.([]any); !isList || len(list) == 0 {
			return "enum must be a non-empty list"
		}
	}
	for _, k := range []string{"minimum", "maximum"} {
		if v, ok := schema[k]; ok {
			if _, isNum := v.(float64); !isNum {
				return k + " must be a number"
			}
		}
	}
	if ap, ok := schema["additionalProperties"]; ok {
		if _, isBool := ap.(bool); !isBool {
			return "additionalProperties must be true or false"
		}
	}
	return ""
}

// decodeResult parses a result string as one JSON value, keeping numbers
// exact so a large id is not rounded.
func decodeResult(result string) (any, error) {
	dec := json.NewDecoder(strings.NewReader(result))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if dec.More() {
		return nil, fmt.Errorf("unexpected data after the JSON value")
	}
	return v, nil
}

// ValidateResult checks a succeeded result against a step's result_schema.
// With no schema any string is accepted, as before.
func ValidateResult(schema map[string]any, result string) error {
	if len(schema) == 0 {
		return nil
	}
	if len(result) > MaxResultBytes {
		return fmt.Errorf("result is %d bytes, over the %d byte limit a schema-checked result must fit", len(result), MaxResultBytes)
	}
	v, err := decodeResult(result)
	if err != nil {
		return fmt.Errorf("result is not valid JSON: %v", err)
	}
	if msg := conforms(schema, v, "result"); msg != "" {
		return fmt.Errorf("result does not match result_schema: %s", msg)
	}
	return nil
}

func jsonTypeOf(v any) string {
	switch t := v.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case string:
		return "string"
	case json.Number:
		if _, err := t.Int64(); err == nil {
			return "integer"
		}
		if f, err := t.Float64(); err == nil && f == math.Trunc(f) && !math.IsInf(f, 0) {
			return "integer"
		}
		return "number"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	}
	return fmt.Sprintf("%T", v)
}

// conforms returns "" when v satisfies schema, else why not, naming path.
func conforms(schema map[string]any, v any, path string) string {
	if t, ok := schema["type"].(string); ok {
		got := jsonTypeOf(v)
		if got != t && !(t == "number" && got == "integer") {
			return fmt.Sprintf("%s must be %s, got %s", path, t, got)
		}
	}
	if list, ok := schema["enum"].([]any); ok {
		match := false
		for _, e := range list {
			if sameJSON(e, v) {
				match = true
				break
			}
		}
		if !match {
			return fmt.Sprintf("%s is not one of the allowed values", path)
		}
	}
	if n, ok := v.(json.Number); ok {
		f, _ := n.Float64()
		if lo, ok := schema["minimum"].(float64); ok && f < lo {
			return fmt.Sprintf("%s is %v, below the minimum %v", path, f, lo)
		}
		if hi, ok := schema["maximum"].(float64); ok && f > hi {
			return fmt.Sprintf("%s is %v, above the maximum %v", path, f, hi)
		}
	}
	if obj, ok := v.(map[string]any); ok {
		props, _ := schema["properties"].(map[string]any)
		if req, ok := schema["required"].([]any); ok {
			for _, r := range req {
				name, _ := r.(string)
				if _, has := obj[name]; !has {
					return fmt.Sprintf("%s.%s is required", path, name)
				}
			}
		}
		keys := make([]string, 0, len(obj))
		for k := range obj {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			sub, declared := props[k].(map[string]any)
			if !declared {
				if ap, ok := schema["additionalProperties"].(bool); ok && !ap {
					return fmt.Sprintf("%s.%s is not an allowed property", path, k)
				}
				continue
			}
			if msg := conforms(sub, obj[k], path+"."+k); msg != "" {
				return msg
			}
		}
	}
	if arr, ok := v.([]any); ok {
		if items, ok := schema["items"].(map[string]any); ok {
			for i, el := range arr {
				if msg := conforms(items, el, path+"."+strconv.Itoa(i)); msg != "" {
					return msg
				}
			}
		}
	}
	return ""
}

// sameJSON compares a schema enum value with a result value by their JSON
// encoding.
func sameJSON(schemaVal, resultVal any) bool {
	a, _ := json.Marshal(schemaVal)
	b, _ := json.Marshal(resultVal)
	return bytes.Equal(a, b)
}

// resultField reads the field at path from a JSON result: object keys and
// array indexes. Scalars come back as plain text (a string without quotes),
// objects and arrays as compact JSON.
func resultField(result string, path []string) (string, error) {
	v, err := decodeResult(result)
	if err != nil {
		return "", fmt.Errorf("result is not JSON: %v", err)
	}
	for i, key := range path {
		switch t := v.(type) {
		case map[string]any:
			next, ok := t[key]
			if !ok {
				return "", fmt.Errorf("result has no field %q", strings.Join(path[:i+1], "."))
			}
			v = next
		case []any:
			idx, err := strconv.Atoi(key)
			if err != nil || idx < 0 || idx >= len(t) {
				return "", fmt.Errorf("result has no element %q", strings.Join(path[:i+1], "."))
			}
			v = t[idx]
		default:
			return "", fmt.Errorf("result field %q is not an object or array", strings.Join(path[:i], "."))
		}
	}
	switch t := v.(type) {
	case string:
		return t, nil
	case nil:
		return "", fmt.Errorf("result field %q is null", strings.Join(path, "."))
	case json.Number:
		return t.String(), nil
	case bool:
		return strconv.FormatBool(t), nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(b), nil
}
