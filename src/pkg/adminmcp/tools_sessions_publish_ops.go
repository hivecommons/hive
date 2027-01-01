package adminmcp

import (
	"context"
	"fmt"
	"net/http"
)

// sessions.publish turns dashboard.sessions.publish on or off (#23355): the
// owner opt-in that lets the creator of an Inception (spek) session ask the
// hive to file that session's RFC and child issues, and push only its own
// hive-session/<id> branch, with the hive's GitHub credential. The same
// switch also gates starting an RFC from Hive News (#28900): a signed-in
// owner or read-write user has the hive file the draft in any managed
// repository that is not paused. It writes
// through PUT /api/config/dashboard, the owner-only endpoint Settings →
// Dashboard saves through, sending only {"sessions":{"publish":...}}, so the
// endpoint's owner check, audit entry and every other dashboard setting are
// unchanged. It never widens who may publish or where: those checks live in
// the publish routes and the Hive News RFC routes, and read the live config.
//
// HIVE_SESSIONS_PUBLISH overrides the saved value. The preview and the read
// back report the effective value and its source (settings_read section
// dashboard: sessions.publish_effective, sessions.publish_source), so a saved
// value the variable overrides is never presented as the one in effect.
const (
	WriteOpSessionsPublish = "sessions.publish"
	sessionsPublishPath    = "/api/config/dashboard"
	sessionsPublishKey     = "dashboard.sessions.publish"
	sessionsPublishEnvVar  = "HIVE_SESSIONS_PUBLISH"
	sessionsPublishSrcEnv  = "env"
)

func sessionsPublishWriteOps() []WriteOp { return []WriteOp{sessionsPublishOp{}} }

type sessionsPublishOp struct{}

// sessionsPublishState is dashboard.sessions' publish fields as settings_read
// section dashboard reports them.
type sessionsPublishState struct {
	saved     bool
	effective bool
	source    string
}

func (st sessionsPublishState) envDecides() bool { return st.source == sessionsPublishSrcEnv }

func (st sessionsPublishState) fingerprint() string {
	return settingsFingerprint(map[string]any{"saved": st.saved, "effective": st.effective, "source": st.source})
}

func (sessionsPublishOp) Name() string { return WriteOpSessionsPublish }

func (sessionsPublishOp) Description() string {
	return "Turn " + sessionsPublishKey + " on or off through PUT " + sessionsPublishPath + ", the same owner-only endpoint as Settings → Dashboard → Publish specs from sessions. Pass {\"enabled\": true} or {\"enabled\": false}; only sessions.publish is sent. On lets an Inception (spek) session's creator use Publish spec… so the hive files that session's RFC and child issues in the session's own workspace repository and pushes only its own hive-session/<id> branch, with the hive's GitHub credential; the session never receives a credential. On also lets a signed-in owner or read-write user start an RFC from Hive News and have the hive file it in any managed repository that is not paused. Off by default. The preview reads settings_read section dashboard and shows the saved value, the effective value and its source; when " + sessionsPublishEnvVar + " is set it decides, and the preview says the saved change does not take effect until the variable is unset. Turning it on is disclosed as widening. write_confirm refuses if the setting changed after the preview, then reads it back. Applies to the next publish without a restart. This operation publishes, merges, approves and closes nothing itself."
}

func (sessionsPublishOp) InputSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"enabled": map[string]any{"type": "boolean", "description": "true turns session publishing on, false turns it off."},
		},
		"required": []string{"enabled"}, "additionalProperties": false,
	}
}

func sessionsPublishParseArgs(args map[string]any) (bool, error) {
	if err := rejectUnknownKeys(args, WriteOpSessionsPublish, "enabled"); err != nil {
		return false, err
	}
	enabled, ok := args["enabled"].(bool)
	if !ok {
		return false, fmt.Errorf("%s.enabled must be true or false", WriteOpSessionsPublish)
	}
	return enabled, nil
}

func sessionsPublishRead(ctx context.Context, provider Provider) (sessionsPublishState, error) {
	if provider == nil {
		return sessionsPublishState{}, fmt.Errorf("%s needs the current dashboard settings, and this connection cannot read them", WriteOpSessionsPublish)
	}
	data, err := provider.Read(ctx, ToolSettingsRead, map[string]any{"section": "dashboard"})
	if err != nil {
		return sessionsPublishState{}, fmt.Errorf("%s needs settings_read section dashboard: %w", WriteOpSessionsPublish, err)
	}
	section, _ := data.(map[string]any)
	sessions, ok := section["sessions"].(map[string]any)
	if !ok {
		return sessionsPublishState{}, fmt.Errorf("%s: settings_read section dashboard returned no sessions object", WriteOpSessionsPublish)
	}
	saved, okSaved := sessions["publish"].(bool)
	effective, okEffective := sessions["publish_effective"].(bool)
	source, _ := sessions["publish_source"].(string)
	if !okSaved || !okEffective || source == "" {
		return sessionsPublishState{}, fmt.Errorf("%s: settings_read section dashboard does not report sessions.publish, publish_effective and publish_source; this hive predates the operation", WriteOpSessionsPublish)
	}
	return sessionsPublishState{saved: saved, effective: effective, source: source}, nil
}

func onOff(v bool) string {
	if v {
		return "on"
	}
	return "off"
}

func (sessionsPublishOp) Preview(_ context.Context, args map[string]any) (WritePreview, error) {
	if _, err := sessionsPublishParseArgs(args); err != nil {
		return WritePreview{}, err
	}
	return WritePreview{
		Operation:           WriteOpSessionsPublish,
		Summary:             "Change session publishing (current setting not read)",
		Target:              sessionsPublishKey,
		Request:             WriteRequest{Method: http.MethodPut, Path: sessionsPublishPath},
		WideningDisclosure:  "Potential widening: the current session publishing setting was not read.",
		ConfirmationMessage: "Use write_preview to read the setting and see what would change.",
	}, nil
}

func (sessionsPublishOp) PreviewWithProvider(ctx context.Context, args map[string]any, provider Provider) (WritePreview, error) {
	enabled, err := sessionsPublishParseArgs(args)
	if err != nil {
		return WritePreview{}, err
	}
	current, err := sessionsPublishRead(ctx, provider)
	if err != nil {
		return WritePreview{}, err
	}
	if current.saved == enabled {
		return WritePreview{}, fmt.Errorf("no change: %s is already saved %s (effective %s, source %s)", sessionsPublishKey, onOff(enabled), onOff(current.effective), current.source)
	}
	effectiveAfter := enabled
	if current.envDecides() {
		effectiveAfter = current.effective
	}
	line := sessionsPublishKey + ": " + onOff(current.saved) + " → " + onOff(enabled)
	effects := []string{
		line + " (saved value).",
		"Effective after the write: " + onOff(effectiveAfter) + ".",
	}
	if current.envDecides() {
		effects = append(effects, sessionsPublishEnvVar+" is set on this hive and decides the effective value ("+onOff(current.effective)+"). The saved value changes, but the hive keeps enforcing "+onOff(current.effective)+" until that variable is unset.")
	}
	effects = append(effects,
		"Only sessions.publish is sent; every other dashboard setting keeps its value.",
		"Publish authorization is unchanged: only a session's signed-in creator with a write role may publish, only to that session's own workspace repository and its own hive-session/<id> branch (never forced), and the session never receives a hive credential. Starting an RFC from Hive News keeps its own rule: a signed-in owner or read-write user, any managed repository that is not paused, audited as hive_news_rfc.",
		"The owner-only endpoint saves hive.yaml and records a config_dashboard_settings audit entry naming you and the new value. Its refusals come back unchanged. The publish routes read the live setting, so it applies to the next publish without a restart.",
		"write_confirm refuses if the setting changed after the preview, then reads it back.",
	)
	return WritePreview{
		Operation:           WriteOpSessionsPublish,
		Summary:             "Turn session publishing " + onOff(enabled) + " (saved value)",
		Target:              sessionsPublishKey,
		Request:             WriteRequest{Method: http.MethodPut, Path: sessionsPublishPath, Body: map[string]any{"sessions": map[string]any{"publish": enabled}}},
		Effects:             effects,
		WideningDisclosure:  sessionsPublishDisclosure(enabled, current),
		ConfirmationMessage: "Confirm " + line + "; effective after the write: " + onOff(effectiveAfter) + ".",
		Details: map[string]any{
			"saved_before":     current.saved,
			"saved_after":      enabled,
			"effective_before": current.effective,
			"effective_after":  effectiveAfter,
			"source":           current.source,
		},
		StateFingerprint: current.fingerprint(),
	}, nil
}

func sessionsPublishDisclosure(enabled bool, current sessionsPublishState) string {
	const never = "This operation publishes, merges, approves and closes nothing itself."
	if !enabled {
		return "No widening: turning session publishing off removes the Publish spec… action and starting an RFC from Hive News, and grants no action. " + never
	}
	const what = "a session's creator can have the hive file issues in the session's own workspace repository and push the session's own hive-session/<id> branch with the hive's GitHub credential, and a signed-in owner or read-write user can have the hive file an RFC started from Hive News in any managed repository that is not paused (on GitHub with the hive's credential, on another forge through that repository's forge adapter, audited as hive_news_rfc)."
	if current.envDecides() {
		return "Deferred widening: " + sessionsPublishEnvVar + " keeps the effective value " + onOff(current.effective) + " for now; once it is unset, " + what + " " + never
	}
	return "Widening: session publishing turns on: " + what + " " + never
}

func (sessionsPublishOp) ConfirmGuard(ctx context.Context, args map[string]any, provider Provider) (string, error) {
	if _, err := sessionsPublishParseArgs(args); err != nil {
		return "", err
	}
	current, err := sessionsPublishRead(ctx, provider)
	if err != nil {
		return "", err
	}
	return current.fingerprint(), nil
}

func (sessionsPublishOp) ConfirmResult(ctx context.Context, args map[string]any, provider Provider) (any, error) {
	if _, err := sessionsPublishParseArgs(args); err != nil {
		return nil, err
	}
	current, err := sessionsPublishRead(ctx, provider)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		sessionsPublishKey: current.saved,
		"effective":        current.effective,
		"source":           current.source,
	}, nil
}
