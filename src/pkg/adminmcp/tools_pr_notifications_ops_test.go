package adminmcp

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/prnotice"
)

// prNotificationsProvider answers settings_read section pr_notifications with
// one caller's view of the panel. It counts reads so a test can prove a
// preview only read.
type prNotificationsProvider struct {
	state map[string]any
	reads int
}

func (p *prNotificationsProvider) Read(_ context.Context, tool string, args map[string]any) (any, error) {
	if tool != ToolSettingsRead || stringArg(args, "section") != PRNotificationsSection {
		return nil, nil
	}
	p.reads++
	return p.state, nil
}

func prTestEventPref(fields map[string]any) map[string]any {
	out := map[string]any{
		"enabled":     false,
		"channels":    []any{},
		"repos":       []any{},
		"stages":      []any{},
		"authors":     []any{},
		"authorKinds": []any{},
		"digest":      false,
	}
	for k, v := range fields {
		out[k] = v
	}
	return out
}

// prTestSectionState is the section's answer for a read-write operator: every
// part present, the hive-wide switch off and no event enabled yet.
func prTestSectionState() map[string]any {
	events := map[string]any{}
	for _, name := range prnotice.AllEvents {
		events[name] = prTestEventPref(nil)
	}
	return map[string]any{
		"events": map[string]any{
			"enabled":             false,
			"settleWindowSeconds": float64(300),
			"burstThreshold":      float64(5),
			"burstPeriodSeconds":  float64(120),
			"allowedChannels":     []any{},
			"knownChannels":       []any{"ntfy", "slack", "discord", "push", "email_digest"},
		},
		"prefs": map[string]any{
			"user":    "alice",
			"events":  events,
			"watches": []any{},
			"options": map[string]any{
				"events":          []any{"merged", "closed", "sent_back", "stalled", "needs_decision", "ready_for_human_merge"},
				"channels":        []any{"ntfy", "slack", "discord", "push", "email_digest"},
				"allowedChannels": []any{"ntfy", "slack", "discord"},
				"stages":          []any{"needs-author", "stalled"},
				"authorKinds":     []any{"person", "clanker", "hive"},
				"repos":           []any{"acme/hive", "acme/docs"},
			},
		},
		"follows": map[string]any{"user": "alice", "watches": []any{}},
	}
}

func TestPRNotificationOpsRegistered(t *testing.T) {
	for _, name := range []string{WriteOpPREventsSet, WriteOpPRPrefsSet, WriteOpPRFollowSet} {
		if _, ok := DefaultWriteRegistry().Get(name); !ok {
			t.Fatalf("%s is not registered", name)
		}
	}
}

// pr_events_set: the preview reads the current switch, merges the change and
// sends the dashboard's PUT body. It writes nothing.
func TestPREventsSetPreviewMergesAndSendsDashboardPut(t *testing.T) {
	provider := &prNotificationsProvider{state: prTestSectionState()}
	op := prEventsSetOp{}
	pv, err := op.PreviewWithProvider(context.Background(), map[string]any{
		"enabled":               true,
		"settle_window_seconds": float64(60),
		"allowed_channels":      []any{"Slack", "slack"},
	}, provider)
	if err != nil {
		t.Fatal(err)
	}
	if provider.reads != 1 {
		t.Fatalf("preview reads = %d, want one settings_read", provider.reads)
	}
	if pv.Request.Method != http.MethodPut || pv.Request.Path != "/api/notifications/pr-events" {
		t.Fatalf("request = %+v, want the dashboard's PUT", pv.Request)
	}
	body, _ := pv.Request.Body.(map[string]any)
	if body["enabled"] != true || body["settleWindowSeconds"] != 60 {
		t.Fatalf("body = %v, want enabled and the 60s settle window", body)
	}
	channels, _ := body["allowedChannels"].([]string)
	if len(channels) != 1 || channels[0] != "slack" {
		t.Fatalf("allowedChannels = %v, want [slack]", body["allowedChannels"])
	}
	if _, ok := body["burstThreshold"]; ok {
		t.Fatalf("body = %v, want only the named fields", body)
	}
	if !strings.Contains(pv.WideningDisclosure, "Widening") || pv.StateFingerprint == "" {
		t.Fatalf("preview = %+v, want a widening disclosure and a fingerprint", pv)
	}

	// An unknown channel is refused before anything is sent.
	if _, err := op.PreviewWithProvider(context.Background(), map[string]any{"allowed_channels": []any{"pager"}}, provider); err == nil || !strings.Contains(err.Error(), "unknown channel") {
		t.Fatalf("unknown channel = %v, want a refusal", err)
	}
	// A change that reads back the same values changes nothing.
	if _, err := op.PreviewWithProvider(context.Background(), map[string]any{"enabled": false, "burst_threshold": float64(5)}, provider); err == nil || !strings.Contains(err.Error(), "changes nothing") {
		t.Fatalf("no-op = %v, want changes nothing", err)
	}
}

// pr_events_set is owner only: a caller whose role cannot read the switch is
// told so instead of being offered a confirm.
func TestPREventsSetRefusesWithoutTheOwnerPart(t *testing.T) {
	state := prTestSectionState()
	delete(state, "events")
	state["events_omitted"] = "your role on this hive cannot read this part: the dashboard endpoint answered 403, as it does for the same view in the dashboard"
	if _, err := (prEventsSetOp{}).PreviewWithProvider(context.Background(), map[string]any{"enabled": true}, &prNotificationsProvider{state: state}); err == nil || !strings.Contains(err.Error(), "owner only") {
		t.Fatalf("preview without the owner part = %v, want an owner-only refusal", err)
	}
}

// pr_prefs_set: the preview sends every event (the endpoint replaces the
// record) with the named event merged, so the confirmed body is exactly what
// the dashboard PUT sends.
func TestPRPrefsSetPreviewSendsMergedDashboardPut(t *testing.T) {
	provider := &prNotificationsProvider{state: prTestSectionState()}
	op := prPrefsSetOp{}
	pv, err := op.PreviewWithProvider(context.Background(), map[string]any{"events": map[string]any{
		"merged": map[string]any{
			"enabled":  true,
			"channels": []any{map[string]any{"kind": "Slack"}},
			"repos":    []any{"hive"},
		},
	}}, provider)
	if err != nil {
		t.Fatal(err)
	}
	if pv.Request.Method != http.MethodPut || pv.Request.Path != "/api/notifications/pr-prefs" {
		t.Fatalf("request = %+v, want the dashboard's PUT", pv.Request)
	}
	body, _ := pv.Request.Body.(map[string]any)
	events, _ := body["events"].(map[string]any)
	if len(events) != len(prnotice.AllEvents) {
		t.Fatalf("events = %d, want every event so the endpoint does not reset the others", len(events))
	}
	merged, _ := events["merged"].(map[string]any)
	if merged["enabled"] != true || merged["digest"] != false {
		t.Fatalf("merged = %v", merged)
	}
	repos, _ := merged["repos"].([]string)
	if len(repos) != 1 || repos[0] != "acme/hive" {
		t.Fatalf("merged repos = %v, want the qualified repository", merged["repos"])
	}
	channels, _ := merged["channels"].([]any)
	if len(channels) != 1 {
		t.Fatalf("merged channels = %v", merged["channels"])
	}
	channel, _ := channels[0].(map[string]any)
	if channel["kind"] != "slack" {
		t.Fatalf("channel = %v, want the lower-cased kind", channel)
	}
	closed, _ := events["closed"].(map[string]any)
	if closed["enabled"] != false {
		t.Fatalf("closed = %v, want the event not named left alone", closed)
	}
	if pv.StateFingerprint == "" {
		t.Fatal("preview has no fingerprint")
	}

	// A channel outside the hive's allowlist is refused.
	if _, err := op.PreviewWithProvider(context.Background(), map[string]any{"events": map[string]any{
		"merged": map[string]any{"channels": []any{map[string]any{"kind": "push"}}},
	}}, provider); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("disallowed channel = %v, want a refusal", err)
	}
	// Re-reading the stored settings changes nothing.
	if _, err := op.PreviewWithProvider(context.Background(), map[string]any{"events": map[string]any{
		"merged": map[string]any{"enabled": false},
	}}, provider); err == nil || !strings.Contains(err.Error(), "changes nothing") {
		t.Fatalf("no-op = %v, want changes nothing", err)
	}
}

// pr_follow_set: the preview reads the caller's watch list and sends the
// dashboard's POST; nothing changes until it is confirmed.
func TestPRFollowSetPreviewSendsDashboardPost(t *testing.T) {
	state := prTestSectionState()
	state["follows"] = map[string]any{"user": "alice", "watches": []any{"acme/docs#3"}}
	provider := &prNotificationsProvider{state: state}
	op := prFollowSetOp{}
	pv, err := op.PreviewWithProvider(context.Background(), map[string]any{"repo": "hive", "number": float64(7), "watching": true}, provider)
	if err != nil {
		t.Fatal(err)
	}
	if pv.Request.Method != http.MethodPost || pv.Request.Path != "/api/pr-follow" {
		t.Fatalf("request = %+v, want the dashboard's POST", pv.Request)
	}
	body, _ := pv.Request.Body.(map[string]any)
	if body["repo"] != "acme/hive" || body["number"] != 7 || body["watching"] != true {
		t.Fatalf("body = %v", body)
	}
	if pv.Target != "acme/hive#7" || pv.StateFingerprint == "" {
		t.Fatalf("preview = %+v", pv)
	}
	if _, err := op.PreviewWithProvider(context.Background(), map[string]any{"repo": "docs", "number": float64(3), "watching": true}, provider); err == nil || !strings.Contains(err.Error(), "already watch") {
		t.Fatalf("already watched = %v, want a refusal", err)
	}
	if _, err := op.PreviewWithProvider(context.Background(), map[string]any{"repo": "elsewhere/hive", "number": float64(7), "watching": true}, provider); err == nil || !strings.Contains(err.Error(), "not one of this hive's repositories") {
		t.Fatalf("unknown repo = %v, want a refusal", err)
	}
}

// The no-provider Preview every ConfirmWrite runs builds the same method and
// path as the live preview, so a confirm is not refused as a changed preview.
func TestPRNotificationOpsConfirmReplayMatchesPreview(t *testing.T) {
	provider := &prNotificationsProvider{state: prTestSectionState()}
	for _, tc := range []struct {
		op   WriteOp
		args map[string]any
	}{
		{prEventsSetOp{}, map[string]any{"enabled": true}},
		{prPrefsSetOp{}, map[string]any{"events": map[string]any{"merged": map[string]any{"enabled": true, "channels": []any{map[string]any{"kind": "ntfy"}}}}}},
		{prFollowSetOp{}, map[string]any{"repo": "hive", "number": float64(7), "watching": true}},
	} {
		live, err := tc.op.(providerPreviewOp).PreviewWithProvider(context.Background(), tc.args, provider)
		if err != nil {
			t.Fatalf("%s live preview: %v", tc.op.Name(), err)
		}
		replay, err := tc.op.Preview(context.Background(), tc.args)
		if err != nil {
			t.Fatalf("%s replay: %v", tc.op.Name(), err)
		}
		if live.Request.Method != replay.Request.Method || live.Request.Path != replay.Request.Path {
			t.Fatalf("%s replay = %s %s, want %s %s", tc.op.Name(), replay.Request.Method, replay.Request.Path, live.Request.Method, live.Request.Path)
		}
	}
}

// The operator guide documents each operation and the settings section.
func TestPRNotificationOpsDocumented(t *testing.T) {
	doc, err := os.ReadFile("../../docs/admin-mcp.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"`pr_events_set`", "`pr_prefs_set`", "`pr_follow_set`", "`" + PRNotificationsSection + "`", "notify_pr_*"} {
		if !strings.Contains(string(doc), want) {
			t.Errorf("docs/admin-mcp.md does not mention %s", want)
		}
	}
}
