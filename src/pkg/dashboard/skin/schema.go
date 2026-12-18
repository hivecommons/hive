package skin

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
)

// SchemaFile is the generated JSON Schema committed next to this package.
const SchemaFile = "skin.schema.json"

// fieldRule adds constraints to the schema of one struct field, keyed by
// "<Go type>.<Go field>". Enum, pattern and bounds apply to the items of a
// list or the values of a map; keys constrains a map's keys. The lists are
// the same ones Validate uses, so schema and Go checks cannot drift apart.
type fieldRule struct {
	required bool
	enum     []string
	pattern  string
	minimum  *float64
	maximum  *float64
	keys     []string
}

func bound(v float64) *float64 { return &v }

var fieldRules = map[string]fieldRule{
	"Skin.APIVersion":   {required: true, enum: []string{APIVersion}},
	"Skin.Kind":         {required: true, enum: kinds},
	"Skin.Metadata":     {required: true},
	"Skin.Spec":         {required: true},
	"Skin.Digest":       {pattern: digestPattern},
	"Metadata.ID":       {required: true, pattern: idPattern},
	"Metadata.Name":     {required: true},
	"Metadata.Version":  {required: true, pattern: semverPattern},
	"Metadata.License":  {enum: licenses},
	"Metadata.Surfaces": {enum: surfaces},
	"Metadata.Layer":    {enum: layerKinds},
	"Metadata.RemixOf":  {pattern: remixPattern},
	"Feel.Density":      {enum: densities},
	"Feel.Corners":      {enum: corners},
	"Feel.Shadows":      {enum: shadows},
	"Feel.Motion":       {enum: motions},
	"Feel.Sound":        {enum: sounds},
	"Feel.TypeScale":    {minimum: bound(MinTypeScale), maximum: bound(MaxTypeScale)},
	"Layout.Spans":      {enum: spans},
	"Layout.Regions":    {keys: regions},
	"Widget.Tiles":      {pattern: `^[a-z0-9][a-z0-9-]{0,39}$`},
	"Widget.Chart":      {enum: chartKinds},
	"Widget.Range":      {enum: chartRanges},
	"Charts.Defaults":   {enum: chartKinds},
	"Charts.Palette":    {pattern: `^--chart-[0-9]+$`},
	"Charts.Gridlines":  {enum: chartGridlines},
	"Charts.Curve":      {enum: chartCurves},
}

// typeKeys constrains the keys of named map types.
var typeKeys = map[reflect.Type][]string{
	reflect.TypeFor[Layouts]():           layoutSurfaces,
	reflect.TypeFor[FormFactorLayouts](): formFactors,
}

// SchemaJSON returns the JSON Schema (draft 2020-12) for a skin document,
// derived from the Go types by reflection. `go generate` writes it to
// skin.schema.json; TestSchemaFileIsGenerated fails CI when they drift.
func SchemaJSON() ([]byte, error) {
	root := schemaFor(reflect.TypeFor[Skin]())
	root["$schema"] = "https://json-schema.org/draft/2020-12/schema"
	root["title"] = "Hive skin"
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(root); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func schemaFor(t reflect.Type) map[string]any {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.String:
		return map[string]any{"type": "string"}
	case reflect.Bool:
		return map[string]any{"type": "boolean"}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return map[string]any{"type": "integer"}
	case reflect.Float32, reflect.Float64:
		return map[string]any{"type": "number"}
	case reflect.Slice:
		return map[string]any{"type": "array", "items": schemaFor(t.Elem())}
	case reflect.Map:
		s := map[string]any{"type": "object", "additionalProperties": schemaFor(t.Elem())}
		if keys, ok := typeKeys[t]; ok {
			s["propertyNames"] = map[string]any{"enum": keys}
		}
		return s
	case reflect.Struct:
		props := map[string]any{}
		var required []string
		collectProperties(t, props, &required)
		s := map[string]any{"type": "object", "additionalProperties": false, "properties": props}
		if len(required) > 0 {
			sort.Strings(required)
			s["required"] = required
		}
		return s
	}
	panic(fmt.Sprintf("skin schema: unsupported Go kind %s", t.Kind()))
}

// collectProperties adds t's JSON fields to props, flattening embedded
// structs the way encoding/json does.
func collectProperties(t reflect.Type, props map[string]any, required *[]string) {
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		tag := f.Tag.Get("json")
		name, _, _ := strings.Cut(tag, ",")
		if f.Anonymous && name == "" {
			ft := f.Type
			if ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			collectProperties(ft, props, required)
			continue
		}
		if !f.IsExported() || name == "-" {
			continue
		}
		if name == "" {
			name = f.Name
		}
		s := schemaFor(f.Type)
		if r, ok := fieldRules[t.Name()+"."+f.Name]; ok {
			applyRule(s, f.Type, r)
			if r.required {
				*required = append(*required, name)
			}
		}
		props[name] = s
	}
}

func applyRule(s map[string]any, ft reflect.Type, r fieldRule) {
	if ft.Kind() == reflect.Pointer {
		ft = ft.Elem()
	}
	if len(r.keys) > 0 {
		s["propertyNames"] = map[string]any{"enum": r.keys}
	}
	target := s
	switch ft.Kind() {
	case reflect.Slice:
		target = s["items"].(map[string]any)
	case reflect.Map:
		if inner, ok := s["additionalProperties"].(map[string]any); ok {
			target = inner
		}
	}
	if len(r.enum) > 0 {
		target["enum"] = r.enum
	}
	if r.pattern != "" {
		target["pattern"] = r.pattern
	}
	if r.minimum != nil {
		target["minimum"] = *r.minimum
	}
	if r.maximum != nil {
		target["maximum"] = *r.maximum
	}
}
