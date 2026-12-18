package hub

import (
	"encoding/json"
	"log/slog"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/prnotice"
)

func TestDashboardHostSupplementalCases(t *testing.T) {
	tests := []struct {
		name   string
		rawURL string
		want   string
	}{
		{name: "host without scheme is not a URL host", rawURL: "hive.example.com", want: ""},
		{name: "whitespace only is empty", rawURL: "   ", want: ""},
		{name: "strips user info and port", rawURL: "https://operator@HIVE.EXAMPLE.COM:9443/dashboard", want: "hive.example.com"},
		{name: "ipv6 literal host", rawURL: "http://[2001:db8::1]:8080/api", want: "2001:db8::1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := dashboardHost(tt.rawURL); got != tt.want {
				t.Fatalf("dashboardHost(%q) = %q, want %q", tt.rawURL, got, tt.want)
			}
		})
	}
}

func TestHeartbeatPayloadRunsRoundTripOptional(t *testing.T) {
	raw, err := json.Marshal(HeartbeatPayload{HiveID: "legacy"})
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) == "" || !json.Valid(raw) {
		t.Fatalf("invalid json: %s", raw)
	}
	var legacy HeartbeatPayload
	if err := json.Unmarshal(raw, &legacy); err != nil {
		t.Fatal(err)
	}
	if legacy.Runs != nil {
		t.Fatalf("legacy runs = %+v, want nil", legacy.Runs)
	}

	active, waiting := 3, 2
	oldest := int64(7200)
	completed := "2026-09-22T10:00:00Z"
	withRuns := HeartbeatPayload{HiveID: "v6", Runs: &RunsSummary{
		Active: &active, WaitingOnHuman: &waiting, OldestWaitSeconds: &oldest, LastStageCompletedAt: &completed,
	}}
	raw, err = json.Marshal(withRuns)
	if err != nil {
		t.Fatal(err)
	}
	var got HeartbeatPayload
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Runs == nil || got.Runs.Active == nil || *got.Runs.Active != active ||
		got.Runs.WaitingOnHuman == nil || *got.Runs.WaitingOnHuman != waiting ||
		got.Runs.OldestWaitSeconds == nil || *got.Runs.OldestWaitSeconds != oldest ||
		got.Runs.LastStageCompletedAt == nil || *got.Runs.LastStageCompletedAt != completed {
		t.Fatalf("runs round trip = %+v", got.Runs)
	}
}

// TestHeartbeatApplyLeavesPRNotificationSettingsUntouched pins the boundary
// the operator-notice spec draws (hivecommons/hive#25216): the heartbeat is
// project and runtime telemetry, never settings. Applying a beat reconciles
// project.org/repos and the runtime summary, but neither the hub-to-spoke
// response nor the spoke-to-hub payload carries notifications.pr_events or
// the prnotice store's per-operator preferences and follows, and a reconcile
// leaves both exactly as they were. A future field that starts shipping them
// must fail here, not silently overwrite an operator's choices on every beat.
func TestHeartbeatApplyLeavesPRNotificationSettingsUntouched(t *testing.T) {
	cfg := &config.Config{
		Project: config.ProjectConfig{Org: "acme", Repos: []string{"hive"}},
	}
	cfg.Notifications.PREvents = config.PREventsConfig{
		Enabled:         true,
		SettleWindow:    3,
		BurstThreshold:  2,
		BurstPeriod:     4,
		AllowedChannels: []string{"ntfy"},
	}

	store := prnotice.OpenStore(filepath.Join(t.TempDir(), "pr-notices.json"), slog.Default())
	if err := store.SetPrefs(prnotice.UserPrefs{
		User: "alice",
		Events: map[string]*prnotice.EventPref{
			prnotice.EventMerged: {Enabled: true, Channels: []prnotice.ChannelRef{{Kind: prnotice.ChannelNtfy}}},
		},
	}); err != nil {
		t.Fatalf("seeding prefs: %v", err)
	}
	if err := store.Watch("alice", "acme/hive#7"); err != nil {
		t.Fatalf("seeding watch: %v", err)
	}

	// The wire bodies a heartbeat actually moves. Nothing in either may name
	// a PR notification setting.
	payload := HeartbeatPayload{HiveID: "h", Org: "acme", Repos: []string{"hive"}, PrimaryRepo: "hive"}
	payloadRaw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	responseRaw, err := json.Marshal(HeartbeatResponse{OK: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{
		"pr_events", "pr-prefs", "pr_prefs", "pr-follow", "prnotice", "watches", "allowed_channels",
	} {
		if strings.Contains(string(payloadRaw), forbidden) {
			t.Errorf("HeartbeatPayload carries %q: %s", forbidden, payloadRaw)
		}
		if strings.Contains(string(responseRaw), forbidden) {
			t.Errorf("HeartbeatResponse carries %q: %s", forbidden, responseRaw)
		}
	}

	// Round-trip the beat and apply the fields it does carry, the way a
	// spoke reconciles a pushed project.
	var beat HeartbeatPayload
	if err := json.Unmarshal(payloadRaw, &beat); err != nil {
		t.Fatal(err)
	}
	before := cfg.Notifications.PREvents
	beforePrefs, _ := store.Prefs("alice")
	beforeWatches := store.Watches("alice")

	applied := *cfg
	if beat.Org != "" {
		applied.Project.Org = beat.Org
	}
	if len(beat.Repos) > 0 {
		applied.Project.Repos = append([]string(nil), beat.Repos...)
	}

	if !reflect.DeepEqual(applied.Notifications.PREvents, before) {
		t.Fatalf("applying a heartbeat changed pr_events: %+v -> %+v", before, applied.Notifications.PREvents)
	}
	afterPrefs, ok := store.Prefs("alice")
	if !ok || !reflect.DeepEqual(afterPrefs, beforePrefs) {
		t.Fatalf("applying a heartbeat changed operator prefs: %+v -> %+v", beforePrefs, afterPrefs)
	}
	if afterWatches := store.Watches("alice"); !reflect.DeepEqual(afterWatches, beforeWatches) {
		t.Fatalf("applying a heartbeat changed operator follows: %v -> %v", beforeWatches, afterWatches)
	}
}
