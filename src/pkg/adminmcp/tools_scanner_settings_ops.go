package adminmcp

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
)

const (
	WriteOpScannerSettings = "scanner.settings"
	scannerSettingsPath    = "/api/config/scanner"
)

func scannerSettingsWriteOps() []WriteOp {
	return []WriteOp{scannerSettingsOp{}, scannerDedupeFindingsOp{}}
}

type scannerSettingsOp struct{}

var scannerSettingsFields = []reviewSettingsField{
	{key: "enabled", kind: rsBool},
	{key: "min", kind: rsInt},
	{key: "max", kind: rsInt},
	{key: "target_backlog_per_scanner", kind: rsInt},
	{key: "scale_up_cycles", kind: rsInt},
	{key: "scale_down_cycles", kind: rsInt},
	{key: "cooldown", kind: rsString},
	{key: "cpu_per_scanner", kind: rsNumber},
	{key: "mem_per_scanner_mb", kind: rsInt},
}

func scannerSettingsKeys() []string {
	keys := make([]string, 0, len(scannerSettingsFields))
	for _, field := range scannerSettingsFields {
		keys = append(keys, field.key)
	}
	return keys
}

func (scannerSettingsOp) Name() string { return WriteOpScannerSettings }

func (scannerSettingsOp) Description() string {
	return "Change scanner.autoscale through PUT " + scannerSettingsPath + ", the same owner-only endpoint as Settings → Review Gate → Scanner lane. Pass only what changes, for example {\"autoscale\":{\"enabled\":true}}. Accepted autoscale fields: " + strings.Join(scannerSettingsKeys(), ", ") + ". Only changed named fields are sent; every other setting keeps its value. The preview reads settings_read section scanner and shows before and after. Enabling autoscale or raising max (0 means the default ceiling, 4) is disclosed as widening. write_confirm refuses if a named field changed after the preview, then reads the settings back. The endpoint's own validation and owner refusals come back unchanged. This operation merges, approves and closes nothing itself."
}

func (scannerSettingsOp) InputSchema() map[string]any {
	fields := map[string]any{}
	for i := range scannerSettingsFields {
		f := &scannerSettingsFields[i]
		fields[f.key] = f.schema()
	}
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"autoscale": map[string]any{
				"type": "object", "properties": fields, "additionalProperties": false,
				"description": "Only named fields change; 0 restores the default for numeric settings.",
			},
		},
		"required": []string{"autoscale"}, "additionalProperties": false,
	}
}

func scannerSettingsParseArgs(args map[string]any) ([]reviewSettingsValue, error) {
	if err := rejectUnknownKeys(args, WriteOpScannerSettings, "autoscale"); err != nil {
		return nil, err
	}
	fields, ok := args["autoscale"].(map[string]any)
	if !ok || len(fields) == 0 {
		return nil, fmt.Errorf("%s.autoscale must name at least one of: %s", WriteOpScannerSettings, strings.Join(scannerSettingsKeys(), ", "))
	}
	if err := rejectUnknownKeys(fields, WriteOpScannerSettings+".autoscale", scannerSettingsKeys()...); err != nil {
		return nil, err
	}
	var values []reviewSettingsValue
	for i := range scannerSettingsFields {
		f := &scannerSettingsFields[i]
		raw, present := fields[f.key]
		if !present {
			continue
		}
		value, err := f.parse(raw, WriteOpScannerSettings+".autoscale."+f.key)
		if err != nil {
			return nil, err
		}
		values = append(values, reviewSettingsValue{field: f, value: value})
	}
	return values, nil
}

func scannerSettingsRead(ctx context.Context, provider Provider) (map[string]any, error) {
	if provider == nil {
		return nil, fmt.Errorf("%s needs the current scanner settings, and this connection cannot read them", WriteOpScannerSettings)
	}
	data, err := provider.Read(ctx, ToolSettingsRead, map[string]any{"section": "scanner"})
	if err != nil {
		return nil, fmt.Errorf("%s needs settings_read section scanner: %w", WriteOpScannerSettings, err)
	}
	section, _ := data.(map[string]any)
	autoscale, ok := section["autoscale"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s: settings_read section scanner returned no autoscale object", WriteOpScannerSettings)
	}
	return autoscale, nil
}

func scannerSettingsFingerprint(values []reviewSettingsValue, current map[string]any) string {
	before := map[string]any{}
	for _, v := range values {
		before[v.field.key] = v.field.current(current[v.field.key])
	}
	return settingsFingerprint(before)
}

func (scannerSettingsOp) Preview(_ context.Context, args map[string]any) (WritePreview, error) {
	if _, err := scannerSettingsParseArgs(args); err != nil {
		return WritePreview{}, err
	}
	return WritePreview{
		Operation:           WriteOpScannerSettings,
		Summary:             "Change scanner settings (current settings not read)",
		Target:              "scanner settings",
		Request:             WriteRequest{Method: http.MethodPut, Path: scannerSettingsPath},
		WideningDisclosure:  "Potential widening: the current scanner settings were not read.",
		ConfirmationMessage: "Use write_preview to read the settings and see what would change.",
	}, nil
}

func (scannerSettingsOp) PreviewWithProvider(ctx context.Context, args map[string]any, provider Provider) (WritePreview, error) {
	values, err := scannerSettingsParseArgs(args)
	if err != nil {
		return WritePreview{}, err
	}
	current, err := scannerSettingsRead(ctx, provider)
	if err != nil {
		return WritePreview{}, err
	}
	body := map[string]any{}
	var rows []reviewSettingsRow
	var fields, unchanged, lines []string
	var changes []map[string]any
	for _, v := range values {
		f := v.field
		key := "autoscale." + f.key
		before, after := f.current(current[f.key]), f.requested(v.value)
		if compactJSON(before) == compactJSON(after) {
			unchanged = append(unchanged, key)
			continue
		}
		body[f.key] = v.value
		fields = append(fields, key)
		rows = append(rows, reviewSettingsRow{field: key, before: before, after: after})
		changes = append(changes, map[string]any{"field": key, "before": before, "after": after})
		lines = append(lines, key+": "+compactJSON(before)+" → "+compactJSON(after))
	}
	if len(fields) == 0 {
		return WritePreview{}, fmt.Errorf("no change: %s already as requested", strings.Join(unchanged, ", "))
	}
	effects := append([]string{}, lines...)
	effects = append(effects,
		"Only these changed fields are sent. Unnamed scanner settings keep their value.",
		"The owner-only endpoint validates and saves the settings, applies replica caps, and records a config_scanner audit entry naming you. Its refusals come back unchanged.",
		"write_confirm refuses if any named field changed after the preview, then reads the settings back.",
	)
	details := map[string]any{"fields": fields, "changes": changes}
	if len(unchanged) > 0 {
		effects = append(effects, "No change (not sent): "+strings.Join(unchanged, ", ")+".")
		details["unchanged"] = unchanged
	}
	return WritePreview{
		Operation:           WriteOpScannerSettings,
		Summary:             "Change scanner settings: " + strings.Join(fields, ", "),
		Target:              "scanner settings",
		Request:             WriteRequest{Method: http.MethodPut, Path: scannerSettingsPath, Body: map[string]any{"autoscale": body}},
		Effects:             effects,
		WideningDisclosure:  scannerSettingsDisclosure(rows, current),
		ConfirmationMessage: "Confirm changing scanner settings: " + strings.Join(lines, "; ") + ".",
		Details:             details,
		StateFingerprint:    scannerSettingsFingerprint(values, current),
	}, nil
}

func (scannerSettingsOp) ConfirmGuard(ctx context.Context, args map[string]any, provider Provider) (string, error) {
	values, err := scannerSettingsParseArgs(args)
	if err != nil {
		return "", err
	}
	current, err := scannerSettingsRead(ctx, provider)
	if err != nil {
		return "", err
	}
	// Fingerprint every named field, including no-ops, even if the request
	// would now be entirely unchanged.
	return scannerSettingsFingerprint(values, current), nil
}

func (scannerSettingsOp) ConfirmResult(ctx context.Context, args map[string]any, provider Provider) (any, error) {
	values, err := scannerSettingsParseArgs(args)
	if err != nil {
		return nil, err
	}
	current, err := scannerSettingsRead(ctx, provider)
	if err != nil {
		return nil, err
	}
	after := map[string]any{}
	for _, v := range values {
		after["autoscale."+v.field.key] = v.field.current(current[v.field.key])
	}
	return after, nil
}

func scannerSettingsDisclosure(rows []reviewSettingsRow, current map[string]any) string {
	var notes []string
	beforeMin, _ := reviewSettingsNumber(current["min"])
	beforeMax, _ := reviewSettingsNumber(current["max"])
	afterMin, afterMax := beforeMin, beforeMax
	for _, row := range rows {
		switch row.field {
		case "autoscale.enabled":
			if row.before == false && row.after == true {
				notes = append(notes, "Scanner autoscale turns on: the hive may add scanner replicas automatically, which can raise spend.")
			}
		case "autoscale.min":
			if n, ok := reviewSettingsNumber(row.after); ok {
				afterMin = n
			}
		case "autoscale.max":
			if n, ok := reviewSettingsNumber(row.after); ok {
				afterMax = n
			}
		}
	}
	// Compared against the default fleet replica cap: this preview has no
	// live config, and the endpoint re-clamps to the configured
	// max_agent_replicas before saving, so a raised cap still widens through
	// the save even when this estimate understates it.
	beforeEffectiveMax := (config.ScannerAutoscaleConfig{Min: int(beforeMin), Max: int(beforeMax)}).EffectiveMax()
	afterEffectiveMax := (config.ScannerAutoscaleConfig{Min: int(afterMin), Max: int(afterMax)}).EffectiveMax()
	if afterEffectiveMax > beforeEffectiveMax {
		notes = append(notes, fmt.Sprintf("The effective scanner ceiling rises from %d to %d: the hive may run more scanners at once, which can raise spend.", beforeEffectiveMax, afterEffectiveMax))
	}
	const never = "This operation merges, approves and closes nothing itself."
	if len(notes) == 0 {
		return "No widening: these changes do not enable scanner autoscale or raise its ceiling. " + never
	}
	return "Widening: " + strings.Join(notes, " ") + " " + never
}
