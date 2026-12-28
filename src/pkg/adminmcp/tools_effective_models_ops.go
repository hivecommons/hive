package adminmcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

const (
	WriteOpEffectiveModels      = "dashboard.effective_models"
	effectiveModelsSettingsPath = "/api/config/dashboard"

	// EffectiveModelsImpactRead is internal to the write preview, not a listed MCP tool.
	EffectiveModelsImpactRead = "effective_models_impact"
)

var effectiveModelsFields = [...]struct {
	key         string
	max         int
	description string
}{
	{"min_merged_prs", 1000, "Minimum merged PRs. 0 uses the hive environment or default."},
	{"min_runs", 1000, "Minimum contributor runs. 0 uses the hive environment or default."},
	{"half_life_days", 365, "Recency half-life for detailed effectiveness scores. 0 disables weighting."},
}

// effectiveModelsRouterAliases is the one field that is not a whole number:
// alias -> model, replaced as a whole.
const effectiveModelsRouterAliases = "router_aliases"

func effectiveModelsRouterAliasesArg(v any) (map[string]any, error) {
	in, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s must be an object of alias to model", effectiveModelsRouterAliases)
	}
	for alias, model := range in {
		if _, ok := model.(string); !ok {
			return nil, fmt.Errorf("%s: the model of %q must be text", effectiveModelsRouterAliases, alias)
		}
	}
	return in, nil
}

// effectiveModelsRouterAliasesText is an alias map in words, sorted.
func effectiveModelsRouterAliasesText(v any) string {
	aliases, _ := v.(map[string]any)
	if len(aliases) == 0 {
		return "none"
	}
	lines := make([]string, 0, len(aliases))
	for alias, model := range aliases {
		lines = append(lines, fmt.Sprintf("%s = %v", alias, model))
	}
	sort.Strings(lines)
	return strings.Join(lines, ", ")
}

type effectiveModelsOp struct{}

func (effectiveModelsOp) Name() string { return WriteOpEffectiveModels }

func (effectiveModelsOp) Description() string {
	return "Change the dashboard model effectiveness settings through the owner-only Settings → Dashboard endpoint. Pass one or more of min_merged_prs, min_runs, half_life_days and router_aliases (alias to model; replaces the whole list, and an empty object clears it). Preview shows saved values and projected verdict changes for 7d, 30d and all; confirm refuses stale settings, writes only the named fields, then reads back the saved values."
}

func (effectiveModelsOp) InputSchema() map[string]any {
	properties := make(map[string]any, len(effectiveModelsFields))
	for _, field := range effectiveModelsFields {
		properties[field.key] = map[string]any{"type": "integer", "minimum": 0, "maximum": field.max, "description": field.description}
	}
	properties[effectiveModelsRouterAliases] = map[string]any{
		"type": "object", "additionalProperties": map[string]any{"type": "string"},
		"description": "Router alias to the model it serves, e.g. {\"team/glm\": \"glm-5.3\"}. Replaces the whole list, so send the aliases to keep too; {} clears it.",
	}
	return map[string]any{"type": "object", "properties": properties, "minProperties": 1, "additionalProperties": false}
}

func effectiveModelsArgs(args map[string]any) (map[string]any, error) {
	want := make(map[string]any, len(effectiveModelsFields))
	for _, field := range effectiveModelsFields {
		v, exists := args[field.key]
		if !exists {
			continue
		}
		switch v.(type) {
		case int, float64:
		default:
			return nil, fmt.Errorf("%s must be an integer", field.key)
		}
		n, err := intArg(args, field.key)
		if err != nil {
			return nil, err
		}
		if n < 0 || n > field.max {
			return nil, fmt.Errorf("%s must be between 0 and %d", field.key, field.max)
		}
		want[field.key] = n
	}
	if v, exists := args[effectiveModelsRouterAliases]; exists {
		aliases, err := effectiveModelsRouterAliasesArg(v)
		if err != nil {
			return nil, err
		}
		want[effectiveModelsRouterAliases] = aliases
	}
	for key := range args {
		if _, ok := want[key]; !ok {
			return nil, fmt.Errorf("%s: unknown field %q", WriteOpEffectiveModels, key)
		}
	}
	if len(want) == 0 {
		return nil, fmt.Errorf("%s needs at least one field", WriteOpEffectiveModels)
	}
	return want, nil
}

func EffectiveModelsImpactReadPath(args map[string]any) (string, error) {
	want, err := effectiveModelsArgs(args)
	if err != nil {
		return "", err
	}
	q := make(url.Values, len(want))
	for key, v := range want {
		if n, ok := v.(int); ok {
			q.Set(key, strconv.Itoa(n))
			continue
		}
		data, err := json.Marshal(v)
		if err != nil {
			return "", err
		}
		q.Set(key, string(data))
	}
	return effectiveModelsSettingsPath + "/effective-models/preview?" + q.Encode(), nil
}

func effectiveModelsSaved(data any) (map[string]any, error) {
	body, _ := data.(map[string]any)
	saved, _ := body["effective_models"].(map[string]any)
	values := make(map[string]any, len(effectiveModelsFields))
	for _, field := range effectiveModelsFields {
		n, err := intArg(saved, field.key)
		if err != nil {
			return nil, fmt.Errorf("dashboard settings did not report effective_models.%s: %w", field.key, err)
		}
		values[field.key] = n
	}
	// Absent while no alias is saved, as in the settings answer.
	if aliases, _ := saved[effectiveModelsRouterAliases].(map[string]any); len(aliases) > 0 {
		values[effectiveModelsRouterAliases] = aliases
	}
	return values, nil
}

func (effectiveModelsOp) Preview(_ context.Context, args map[string]any) (WritePreview, error) {
	if _, err := effectiveModelsArgs(args); err != nil {
		return WritePreview{}, err
	}
	return unreadSettingsPreview(WriteOpEffectiveModels, WriteOpEffectiveModels, effectiveModelsSettingsPath, "model effectiveness settings"), nil
}

func (effectiveModelsOp) PreviewWithProvider(ctx context.Context, args map[string]any, provider Provider) (WritePreview, error) {
	want, err := effectiveModelsArgs(args)
	if err != nil {
		return WritePreview{}, err
	}
	data, err := provider.Read(ctx, EffectiveModelsImpactRead, want)
	if err != nil {
		return WritePreview{}, fmt.Errorf("preview model verdict changes: %w", err)
	}
	before, err := effectiveModelsSaved(data)
	if err != nil {
		return WritePreview{}, err
	}
	fingerprint, err := stateFingerprint(before)
	if err != nil {
		return WritePreview{}, err
	}
	effects := make([]string, 0, len(effectiveModelsFields))
	for _, field := range effectiveModelsFields {
		after := before[field.key]
		if v, ok := want[field.key]; ok {
			after = v
		}
		effects = append(effects, fmt.Sprintf("%s: %d → %d (saved)", field.key, before[field.key], after))
	}
	if after, ok := want[effectiveModelsRouterAliases]; ok {
		effects = append(effects, fmt.Sprintf("%s: %s → %s (saved)", effectiveModelsRouterAliases,
			effectiveModelsRouterAliasesText(before[effectiveModelsRouterAliases]), effectiveModelsRouterAliasesText(after)))
	}
	impact, ok := data.(map[string]any)["effects"].([]any)
	if !ok {
		return WritePreview{}, fmt.Errorf("dashboard did not report the projected model verdict changes")
	}
	for _, line := range impact {
		if text, ok := line.(string); ok {
			effects = append(effects, text)
		}
	}
	return WritePreview{
		Operation:           WriteOpEffectiveModels,
		Target:              WriteOpEffectiveModels,
		Summary:             "Change the dashboard model effectiveness settings",
		Request:             WriteRequest{Method: http.MethodPut, Path: effectiveModelsSettingsPath, Body: map[string]any{"effective_models": want}},
		Effects:             effects,
		WideningDisclosure:  "No authority widening: this changes ranking criteria, not permissions or model admission.",
		ConfirmationMessage: "Confirm saving the named model effectiveness settings.",
		StateFingerprint:    fingerprint,
	}, nil
}

func (effectiveModelsOp) ConfirmGuard(ctx context.Context, args map[string]any, provider Provider) (string, error) {
	saved, err := (effectiveModelsOp{}).ConfirmResult(ctx, args, provider)
	if err != nil {
		return "", err
	}
	return stateFingerprint(saved)
}

func (effectiveModelsOp) ConfirmResult(ctx context.Context, _ map[string]any, provider Provider) (any, error) {
	data, err := provider.Read(ctx, ToolSettingsRead, map[string]any{"section": "dashboard"})
	if err != nil {
		return nil, err
	}
	return effectiveModelsSaved(data)
}
