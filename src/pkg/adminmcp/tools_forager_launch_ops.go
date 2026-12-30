package adminmcp

import (
	"context"
	"fmt"
	"net/http"
)

// dashboard.forager_launch turns the contributor page's alpha "Use Forager in
// your browser" section on or off (hivecommons/hive#28307). It writes through
// PUT /api/config/dashboard, the owner-only endpoint Settings → Dashboard
// saves through, sending only {"forager_launch":...}, so the endpoint's owner
// check, its audit entry and every other dashboard setting are unchanged. The
// setting is off by default; the contributor page reads it on every request.
const (
	WriteOpDashboardForagerLaunch = "dashboard.forager_launch"
	foragerLaunchPath             = "/api/config/dashboard"
	foragerLaunchKey              = "dashboard.forager_launch"
	foragerLaunchField            = "forager_launch"
	// foragerLaunchReleaseLimit is the limit every surface of the setting
	// states, as the maintainer asked on #28307.
	foragerLaunchReleaseLimit = "Do not turn it on yet: Forager's install command downloads only from a full Forager release, and the only release so far, v0.1.0-rc1, is a pre-release without the forager-web program, so the install command the section shows cannot install anything until a full Forager release with forager-web is out."
)

func foragerLaunchWriteOps() []WriteOp { return []WriteOp{foragerLaunchOp{}} }

type foragerLaunchOp struct{}

func (foragerLaunchOp) Name() string { return WriteOpDashboardForagerLaunch }

func (foragerLaunchOp) Description() string {
	return "Turn " + foragerLaunchKey + " on or off through PUT " + foragerLaunchPath + ", the same owner-only endpoint as Settings → Dashboard → Forager launch button on the contributor page. Pass {\"enabled\": true} or {\"enabled\": false}; only forager_launch is sent. On adds the alpha \"Use Forager in your browser\" section to the contributor page's Onboarding tab: a Launch in browser button that opens an installed Forager at this hive through a forager://hive/<address> link that names only the hive, and the steps to install Forager; the terminal commands stay below it. Off (the default) leaves the contributor page exactly as it was. " + foragerLaunchReleaseLimit + " The preview reads settings_read section dashboard and shows the value before and after. write_confirm refuses if the setting changed after the preview, then reads it back. Applies to the next page load without a restart. This operation publishes, merges, approves and closes nothing itself."
}

func (foragerLaunchOp) InputSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"enabled": map[string]any{"type": "boolean", "description": "true shows the Forager section on the contributor page, false hides it."},
		},
		"required": []string{"enabled"}, "additionalProperties": false,
	}
}

func foragerLaunchParseArgs(args map[string]any) (bool, error) {
	if err := rejectUnknownKeys(args, WriteOpDashboardForagerLaunch, "enabled"); err != nil {
		return false, err
	}
	enabled, ok := args["enabled"].(bool)
	if !ok {
		return false, fmt.Errorf("%s.enabled must be true or false", WriteOpDashboardForagerLaunch)
	}
	return enabled, nil
}

func foragerLaunchRead(ctx context.Context, provider Provider) (bool, error) {
	if provider == nil {
		return false, fmt.Errorf("%s needs the current dashboard settings, and this connection cannot read them", WriteOpDashboardForagerLaunch)
	}
	data, err := provider.Read(ctx, ToolSettingsRead, map[string]any{"section": "dashboard"})
	if err != nil {
		return false, fmt.Errorf("%s needs settings_read section dashboard: %w", WriteOpDashboardForagerLaunch, err)
	}
	section, _ := data.(map[string]any)
	v, ok := section[foragerLaunchField].(bool)
	if !ok {
		return false, fmt.Errorf("%s: settings_read section dashboard does not report forager_launch; this hive predates the operation", WriteOpDashboardForagerLaunch)
	}
	return v, nil
}

func foragerLaunchFingerprint(v bool) string {
	return settingsFingerprint(map[string]any{foragerLaunchField: v})
}

func (foragerLaunchOp) Preview(_ context.Context, args map[string]any) (WritePreview, error) {
	if _, err := foragerLaunchParseArgs(args); err != nil {
		return WritePreview{}, err
	}
	return WritePreview{
		Operation:           WriteOpDashboardForagerLaunch,
		Summary:             "Change the contributor page's Forager section (current setting not read)",
		Target:              foragerLaunchKey,
		Request:             WriteRequest{Method: http.MethodPut, Path: foragerLaunchPath},
		WideningDisclosure:  "Potential widening: the current Forager launch setting was not read.",
		ConfirmationMessage: "Use write_preview to read the setting and see what would change.",
	}, nil
}

func (foragerLaunchOp) PreviewWithProvider(ctx context.Context, args map[string]any, provider Provider) (WritePreview, error) {
	enabled, err := foragerLaunchParseArgs(args)
	if err != nil {
		return WritePreview{}, err
	}
	current, err := foragerLaunchRead(ctx, provider)
	if err != nil {
		return WritePreview{}, err
	}
	if current == enabled {
		return WritePreview{}, fmt.Errorf("no change: %s is already %s", foragerLaunchKey, onOff(enabled))
	}
	line := foragerLaunchKey + ": " + onOff(current) + " → " + onOff(enabled)
	effects := []string{line + "."}
	if enabled {
		effects = append(effects,
			"The contributor page's Onboarding tab shows the alpha \"Use Forager in your browser\" section above the terminal commands, whose heading becomes \"Or use a terminal\". Its Launch in browser link names only this hive: no token, registration code or visitor name, and it joins, agrees to and starts nothing.",
			foragerLaunchReleaseLimit,
		)
	} else {
		effects = append(effects, "The contributor page goes back to exactly what it was without the section, with \"How it works\" over the terminal commands.")
	}
	effects = append(effects,
		"Only forager_launch is sent; every other dashboard setting keeps its value.",
		"The owner-only endpoint saves hive.yaml and records a config_dashboard_settings audit entry naming you and forager_launch. Its refusals come back unchanged. The contributor page reads the live setting, so it applies to the next page load without a restart.",
		"write_confirm refuses if the setting changed after the preview, then reads it back.",
	)
	return WritePreview{
		Operation:           WriteOpDashboardForagerLaunch,
		Summary:             "Turn the contributor page's Forager section " + onOff(enabled),
		Target:              foragerLaunchKey,
		Request:             WriteRequest{Method: http.MethodPut, Path: foragerLaunchPath, Body: map[string]any{foragerLaunchField: enabled}},
		Effects:             effects,
		WideningDisclosure:  foragerLaunchDisclosure(enabled),
		ConfirmationMessage: "Confirm " + line + ".",
		Details: map[string]any{
			"before": current,
			"after":  enabled,
		},
		StateFingerprint: foragerLaunchFingerprint(current),
	}, nil
}

func foragerLaunchDisclosure(enabled bool) string {
	const never = "It changes no access: the link only names the hive, and Forager asks for everything else itself. This operation publishes, merges, approves and closes nothing itself."
	if !enabled {
		return "No widening: turning it off only removes the Forager section from the contributor page. " + never
	}
	return "No widening: the public contributor page shows the alpha Forager section to every visitor. " + never
}

func (foragerLaunchOp) ConfirmGuard(ctx context.Context, args map[string]any, provider Provider) (string, error) {
	if _, err := foragerLaunchParseArgs(args); err != nil {
		return "", err
	}
	current, err := foragerLaunchRead(ctx, provider)
	if err != nil {
		return "", err
	}
	return foragerLaunchFingerprint(current), nil
}

func (foragerLaunchOp) ConfirmResult(ctx context.Context, args map[string]any, provider Provider) (any, error) {
	if _, err := foragerLaunchParseArgs(args); err != nil {
		return nil, err
	}
	current, err := foragerLaunchRead(ctx, provider)
	if err != nil {
		return nil, err
	}
	return map[string]any{foragerLaunchKey: current}, nil
}
