package adminmcp

import (
	"context"
	"fmt"
	"net/http"
)

const WriteOpScannerDedupeFindings = "scanner.dedupe_findings"

// scannerDedupeFindingsOp turns scanner.act_on_dedupe_findings on or off
// (hivecommons/hive#28019). It is its own operation because everything in
// scanner.settings is built around the autoscale object.
type scannerDedupeFindingsOp struct{}

func (scannerDedupeFindingsOp) Name() string { return WriteOpScannerDedupeFindings }

func (scannerDedupeFindingsOp) Description() string {
	return "Turn scanner.act_on_dedupe_findings on or off through PUT " + scannerSettingsPath + ", the same owner-only endpoint as Settings → Review Gate → Scanner lane. Pass {\"enabled\":true} or {\"enabled\":false}. On, the dedupe-action sweep closes duplicates the dedupe agent found, after checking each one itself; turning it on is disclosed as widening. Every other scanner setting keeps its value. write_confirm refuses if the setting changed after the preview, then reads it back. This operation merges, approves and closes nothing itself."
}

func (scannerDedupeFindingsOp) InputSchema() map[string]any {
	return map[string]any{
		"type":       "object",
		"properties": map[string]any{"enabled": map[string]any{"type": "boolean", "description": "true lets the hive act on verified dedupe findings; false leaves them as recommendations."}},
		"required":   []string{"enabled"}, "additionalProperties": false,
	}
}

func scannerDedupeFindingsArg(args map[string]any) (bool, error) {
	if err := rejectUnknownKeys(args, WriteOpScannerDedupeFindings, "enabled"); err != nil {
		return false, err
	}
	enabled, ok := args["enabled"].(bool)
	if !ok {
		return false, fmt.Errorf("%s.enabled must be true or false", WriteOpScannerDedupeFindings)
	}
	return enabled, nil
}

func scannerDedupeFindingsRead(ctx context.Context, provider Provider) (bool, error) {
	if provider == nil {
		return false, fmt.Errorf("%s needs the current scanner settings, and this connection cannot read them", WriteOpScannerDedupeFindings)
	}
	data, err := provider.Read(ctx, ToolSettingsRead, map[string]any{"section": "scanner"})
	if err != nil {
		return false, fmt.Errorf("%s needs settings_read section scanner: %w", WriteOpScannerDedupeFindings, err)
	}
	section, _ := data.(map[string]any)
	on, ok := section["act_on_dedupe_findings"].(bool)
	if !ok {
		return false, fmt.Errorf("%s: settings_read section scanner returned no act_on_dedupe_findings", WriteOpScannerDedupeFindings)
	}
	return on, nil
}

func (scannerDedupeFindingsOp) Preview(_ context.Context, args map[string]any) (WritePreview, error) {
	enabled, err := scannerDedupeFindingsArg(args)
	if err != nil {
		return WritePreview{}, err
	}
	disclosure := "No widening: the hive stops acting on dedupe findings and leaves them as recommendations."
	if enabled {
		disclosure = "Widening: the hive may close duplicate pull requests and issues that its dedupe agent found, after checking each one, at most 10 per pass. It never closes a person's pull request or issue this way."
	}
	return WritePreview{
		Operation: WriteOpScannerDedupeFindings,
		Summary:   fmt.Sprintf("Set scanner.act_on_dedupe_findings to %t", enabled),
		Target:    "scanner settings",
		Request:   WriteRequest{Method: http.MethodPut, Path: scannerSettingsPath, Body: map[string]any{"act_on_dedupe_findings": enabled}},
		Effects: []string{
			"Only this setting is sent. Every other scanner setting keeps its value.",
			"The dedupe-action sweep reads the setting on its next pass; no restart is needed.",
			"The owner-only endpoint saves the setting and records a config_scanner audit entry naming you. Its refusals come back unchanged.",
		},
		WideningDisclosure:  disclosure + " This operation merges, approves and closes nothing itself.",
		ConfirmationMessage: fmt.Sprintf("Confirm setting scanner.act_on_dedupe_findings to %t.", enabled),
	}, nil
}

func (op scannerDedupeFindingsOp) PreviewWithProvider(ctx context.Context, args map[string]any, provider Provider) (WritePreview, error) {
	preview, err := op.Preview(ctx, args)
	if err != nil {
		return WritePreview{}, err
	}
	enabled, _ := args["enabled"].(bool)
	current, err := scannerDedupeFindingsRead(ctx, provider)
	if err != nil {
		return WritePreview{}, err
	}
	if current == enabled {
		return WritePreview{}, fmt.Errorf("no change: scanner.act_on_dedupe_findings is already %t", enabled)
	}
	preview.Details = map[string]any{"before": current, "after": enabled}
	preview.StateFingerprint = settingsFingerprint(map[string]any{"act_on_dedupe_findings": current})
	return preview, nil
}

func (scannerDedupeFindingsOp) ConfirmGuard(ctx context.Context, _ map[string]any, provider Provider) (string, error) {
	current, err := scannerDedupeFindingsRead(ctx, provider)
	if err != nil {
		return "", err
	}
	return settingsFingerprint(map[string]any{"act_on_dedupe_findings": current}), nil
}

func (scannerDedupeFindingsOp) ConfirmResult(ctx context.Context, _ map[string]any, provider Provider) (any, error) {
	current, err := scannerDedupeFindingsRead(ctx, provider)
	if err != nil {
		return nil, err
	}
	return map[string]any{"act_on_dedupe_findings": current}, nil
}
