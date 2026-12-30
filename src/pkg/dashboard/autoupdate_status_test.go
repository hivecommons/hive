package dashboard

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	spoke "github.com/hivecommons/hive/pkg/hub/spoke"
)

// TestBuildAutoUpdateStatusStates pins the classifier's state machine and the
// central #6963 invariant: an unknown or failed comparison is NEVER healthy.
func TestBuildAutoUpdateStatusStates(t *testing.T) {
	behind := func(n int) *int { return &n }

	cases := []struct {
		name        string
		in          autoUpdateInputs
		wantState   string
		wantHealthy bool
	}{
		{
			name:        "disabled",
			in:          autoUpdateInputs{Enabled: false},
			wantState:   autoUpdateStateDisabled,
			wantHealthy: true,
		},
		{
			name:        "up to date",
			in:          autoUpdateInputs{Enabled: true, TargetBranch: "v4", CommitsBehind: behind(0)},
			wantState:   autoUpdateStateUpToDate,
			wantHealthy: true,
		},
		{
			name:        "behind",
			in:          autoUpdateInputs{Enabled: true, TargetBranch: "v4", CommitsBehind: behind(5)},
			wantState:   autoUpdateStateBehind,
			wantHealthy: false,
		},
		{
			// The heart of #6963: a nil comparison must not read as healthy.
			name:        "unknown comparison is not healthy",
			in:          autoUpdateInputs{Enabled: true, TargetBranch: "v4", CommitsBehind: nil},
			wantState:   autoUpdateStateUnknown,
			wantHealthy: false,
		},
		{
			name: "retrying",
			in: autoUpdateInputs{Enabled: true, Marker: map[string]any{
				"target": "abc1234", "attempts": 2, "maxAttempts": 5, "failed": false,
			}},
			wantState:   autoUpdateStateRetrying,
			wantHealthy: false,
		},
		{
			name: "failed carries the reason",
			in: autoUpdateInputs{Enabled: true, Marker: map[string]any{
				"target": "abc1234", "attempts": 5, "maxAttempts": 5, "failed": true,
				"lastError": "patch own deployment: forbidden",
			}},
			wantState:   autoUpdateStateFailed,
			wantHealthy: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := buildAutoUpdateStatus(tc.in)
			if got.State != tc.wantState {
				t.Fatalf("state = %q, want %q", got.State, tc.wantState)
			}
			if got.Healthy != tc.wantHealthy {
				t.Fatalf("healthy = %v, want %v (state %q)", got.Healthy, tc.wantHealthy, got.State)
			}
			if got.Detail == "" {
				t.Fatalf("detail is empty for state %q — every state must explain itself", got.State)
			}
			if tc.wantState == autoUpdateStateFailed && got.LastError == "" {
				t.Fatalf("failed state dropped the reason: %+v", got)
			}
		})
	}
}

// TestBuildAutoUpdateStatusLastUpdatedAt pins #10038: when a landed upgrade has
// been recorded, the status answers "when was this hive last updated" both as a
// machine-readable lastUpdatedAt field and woven into the human detail, and it
// stays absent (not guessed) when no upgrade has ever landed.
func TestBuildAutoUpdateStatusLastUpdatedAt(t *testing.T) {
	landed := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	wantAt := landed.Format(time.RFC3339)

	t.Run("up to date surfaces the landed time", func(t *testing.T) {
		got := buildAutoUpdateStatus(autoUpdateInputs{
			Enabled:       true,
			TargetBranch:  "v5",
			CommitsBehind: func() *int { n := 0; return &n }(),
			LastUpdate:    &upgradeOutcome{TargetSHA: "abc1234", CompletedAt: landed},
		})
		if got.State != autoUpdateStateUpToDate {
			t.Fatalf("state = %q, want up_to_date", got.State)
		}
		if got.LastUpdatedAt != wantAt {
			t.Fatalf("lastUpdatedAt = %q, want %q", got.LastUpdatedAt, wantAt)
		}
		if !strings.Contains(got.Detail, wantAt) {
			t.Fatalf("detail %q does not mention the last-updated time %q", got.Detail, wantAt)
		}
	})

	t.Run("behind still reports when it was last updated", func(t *testing.T) {
		got := buildAutoUpdateStatus(autoUpdateInputs{
			Enabled:       true,
			TargetBranch:  "v5",
			CommitsBehind: func() *int { n := 7; return &n }(),
			LastUpdate:    &upgradeOutcome{TargetSHA: "abc1234", CompletedAt: landed},
		})
		if got.State != autoUpdateStateBehind {
			t.Fatalf("state = %q, want behind", got.State)
		}
		if got.LastUpdatedAt != wantAt || !strings.Contains(got.Detail, wantAt) {
			t.Fatalf("behind state dropped the last-updated time: %+v", got)
		}
	})

	t.Run("never updated stays absent", func(t *testing.T) {
		got := buildAutoUpdateStatus(autoUpdateInputs{
			Enabled:       true,
			TargetBranch:  "v5",
			CommitsBehind: func() *int { n := 0; return &n }(),
		})
		if got.LastUpdatedAt != "" {
			t.Fatalf("lastUpdatedAt = %q, want empty when nothing has landed", got.LastUpdatedAt)
		}
	})
}

func TestNormalizeAutoUpdatePeriod(t *testing.T) {
	for in, want := range map[string]string{
		"instant":  "instant",
		"daily":    "daily",
		"weekly":   "weekly",
		"interval": "interval",
		"":         "daily",
		"  ":       "daily",
		"bogus":    autoUpdatePeriodUnknown,
	} {
		if got := normalizeAutoUpdatePeriod(in); got != want {
			t.Errorf("normalizeAutoUpdatePeriod(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestHandleVersionAutoUpdateFailedNotHealthy drives the REAL /api/version
// handler with a terminal upgrade marker on the PVC and asserts the emitted
// autoUpdate object is state=failed / healthy=false and carries the reason.
// This is the load-bearing #6963 assertion: it goes through the same handler
// the dashboard fetches, not the classifier in isolation.
func TestHandleVersionAutoUpdateFailedNotHealthy(t *testing.T) {
	origHash, origShort := versionHash, versionShort
	versionHash, versionShort = "old11112222", "old1111"
	t.Cleanup(func() { versionHash, versionShort = origHash, origShort })

	orig := upgradeMarkerPath
	upgradeMarkerPath = filepath.Join(t.TempDir(), "upgrade-requested")
	t.Cleanup(func() { upgradeMarkerPath = orig })
	if err := os.WriteFile(upgradeMarkerPath,
		[]byte(`{"target_sha":"abc1234","current_sha":"old1111","attempts":5,"last_error":"patch own deployment: forbidden"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	au := versionAutoUpdate(t, true, "daily")
	if au["state"] != autoUpdateStateFailed {
		t.Fatalf("state = %v, want failed", au["state"])
	}
	if au["healthy"] != false {
		t.Fatalf("healthy = %v, want false — a failed auto-update must never render healthy (#6963)", au["healthy"])
	}
	if au["lastError"] != "patch own deployment: forbidden" {
		t.Fatalf("lastError = %v, want the failure reason surfaced (#6963)", au["lastError"])
	}
	if au["period"] != "daily" {
		t.Fatalf("period = %v, want daily", au["period"])
	}
}

// TestHandleVersionAutoUpdateUnknownNotHealthy drives the REAL handler with an
// enabled hive whose stable tip has no built image, so commitsBehind is absent
// (unknown). The autoUpdate object must be state=unknown / healthy=false — an
// unknown comparison rendered as healthy is exactly #6963.
func TestHandleVersionAutoUpdateUnknownNotHealthy(t *testing.T) {
	origHash, origShort := versionHash, versionShort
	versionHash, versionShort = "old11112222", "old1111"
	t.Cleanup(func() { versionHash, versionShort = origHash, origShort })
	// No marker present.
	orig := upgradeMarkerPath
	upgradeMarkerPath = filepath.Join(t.TempDir(), "no-such-marker")
	t.Cleanup(func() { upgradeMarkerPath = orig })
	// Tip image does NOT exist → no compare → commitsBehind absent → unknown.
	ghcrCacheMu.Lock()
	ghcrCacheResult["abc1234"] = false
	ghcrCacheExpiry["abc1234"] = time.Now().Add(time.Hour)
	ghcrCacheMu.Unlock()
	t.Cleanup(func() {
		ghcrCacheMu.Lock()
		delete(ghcrCacheResult, "abc1234")
		delete(ghcrCacheExpiry, "abc1234")
		ghcrCacheMu.Unlock()
	})

	au := versionAutoUpdate(t, true, "daily")
	if au["state"] != autoUpdateStateUnknown {
		t.Fatalf("state = %v, want unknown", au["state"])
	}
	if au["healthy"] != false {
		t.Fatalf("healthy = %v, want false — unknown must never render healthy (#6963)", au["healthy"])
	}
}

// versionAutoUpdate builds a Server with the given auto-upgrade config, hits
// the real /api/version route, and returns the autoUpdate sub-object.
func versionAutoUpdate(t *testing.T, enabled bool, mode string) map[string]any {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/hivecommons/hive/git/ref/heads/v4", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ref":    "refs/heads/v4",
			"object": map[string]any{"sha": "abc1234567890abcdef1234567890abcdef123456"},
		})
	})
	mux.HandleFunc("/repos/hivecommons/hive/commits/abc1234567890abcdef1234567890abcdef123456", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"commit": map[string]any{"message": "tip"}})
	})
	ghSrv := httptest.NewServer(mux)
	t.Cleanup(ghSrv.Close)

	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	s := NewServer(0, logger)
	deps := testDeps(t)
	deps.Config.Hub.AutoUpgrade = enabled
	deps.Config.Hub.AutoUpgradeMode = mode
	deps.GHClient = ghpkg.NewClientForTest(ghSrv.URL, "myorg", []string{"repo1"}, logger)
	s.RegisterAPI(deps)

	rec := doGet(s, "/api/version")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	au, ok := body["autoUpdate"].(map[string]any)
	if !ok {
		t.Fatalf("response missing autoUpdate object: %s", rec.Body.String())
	}
	return au
}

// TestIndexHTMLHasAutoUpdateSection pins the findable dashboard section (#6962):
// the governor Settings overlay Hub tab must render an Auto-update section and
// its live-status wiring.
func TestIndexHTMLHasAutoUpdateSection(t *testing.T) {
	html := indexHTML(t)
	for _, snippet := range []string{
		`id="hub-autoupdate-status"`,
		"function fetchAutoUpdateStatus()",
		"fetchAutoUpdateStatus();",
		"autoUpdatePeriodLabel(hub.auto_upgrade_mode)",
	} {
		if !strings.Contains(html, snippet) {
			t.Errorf("index.html missing %q — the Auto-update section the reporter searched for is gone (#6962)", snippet)
		}
	}
}

// #10257: the hub's next-update ETA is relayed additively, and stays absent
// when unknown or when updates are disabled or paused.
func TestBuildAutoUpdateStatusNextUpdateAt(t *testing.T) {
	behind := 2
	const eta = "2026-10-03T13:00:00Z"
	policy := func(p spoke.HeartbeatUpgradePolicy) autoUpdateInputs {
		p.NextUpdateAt = eta
		return autoUpdateInputs{Policy: &p, CommitsBehind: &behind}
	}

	if got := buildAutoUpdateStatus(policy(spoke.HeartbeatUpgradePolicy{HubManaged: true, Channel: "stable", TargetResolved: true, NextUpdateStatus: "queued"})); got.NextUpdateAt != eta || got.NextUpdateStatus != "queued" {
		t.Fatalf("next update = %q/%q, want %q/queued", got.NextUpdateAt, got.NextUpdateStatus, eta)
	}
	if got := buildAutoUpdateStatus(autoUpdateInputs{Policy: &spoke.HeartbeatUpgradePolicy{HubManaged: true, Channel: "stable", TargetResolved: true, NextUpdateStatus: "none"}, CommitsBehind: &behind}); got.NextUpdateAt != "" || got.NextUpdateStatus != "none" {
		t.Fatalf("none queued next update = %q/%q, want empty/none", got.NextUpdateAt, got.NextUpdateStatus)
	}
	if got := buildAutoUpdateStatus(policy(spoke.HeartbeatUpgradePolicy{HubManaged: true, Paused: true, NextUpdateStatus: "queued"})); got.NextUpdateAt != "" || got.NextUpdateStatus != "" {
		t.Fatalf("paused next update = %q/%q, want empty", got.NextUpdateAt, got.NextUpdateStatus)
	}
	if got := buildAutoUpdateStatus(policy(spoke.HeartbeatUpgradePolicy{})); got.NextUpdateAt != "" {
		t.Fatalf("disabled nextUpdateAt = %q, want empty", got.NextUpdateAt)
	}
	if got := buildAutoUpdateStatus(autoUpdateInputs{Policy: &spoke.HeartbeatUpgradePolicy{HubManaged: true}, CommitsBehind: &behind}); got.NextUpdateAt != "" {
		t.Fatalf("older hub nextUpdateAt = %q, want empty", got.NextUpdateAt)
	}
	raw, err := json.Marshal(buildAutoUpdateStatus(autoUpdateInputs{}))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "nextUpdateAt") {
		t.Fatalf("nextUpdateAt serialized while unknown: %s", raw)
	}
}

// #28744: the hub's relayed minimum between automatic upgrades — an instant
// hive's cooldown, an interval hive's own minimum — and the time the hive is
// next eligible travel on the heartbeat policy's cooldown fields, and the
// spoke must surface both on /api/version's autoUpdate object so its Hub tab
// can say when an interval hive may next upgrade. An older hub that sends
// neither leaves both empty (unknown), never a zero minimum.
func TestBuildAutoUpdateStatusRelaysCooldown(t *testing.T) {
	behind := 2
	got := buildAutoUpdateStatus(autoUpdateInputs{Policy: &spoke.HeartbeatUpgradePolicy{
		HubManaged: true, Schedule: "interval", Channel: "stable", TargetResolved: true,
		CooldownSeconds: 43200, NextEligibleAt: "2026-10-03T19:00:00Z",
	}, CommitsBehind: &behind})
	if got.CooldownSeconds != 43200 {
		t.Fatalf("cooldownSeconds = %d, want 43200 (the interval minimum)", got.CooldownSeconds)
	}
	if got.NextEligibleAt != "2026-10-03T19:00:00Z" {
		t.Fatalf("nextEligibleAt = %q, want the relayed time", got.NextEligibleAt)
	}
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"cooldownSeconds":43200`, `"nextEligibleAt":"2026-10-03T19:00:00Z"`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("autoUpdate JSON lacks %s: %s", want, raw)
		}
	}

	older := buildAutoUpdateStatus(autoUpdateInputs{Policy: &spoke.HeartbeatUpgradePolicy{
		HubManaged: true, Schedule: "instant", Channel: "stable", TargetResolved: true,
	}, CommitsBehind: &behind})
	if older.CooldownSeconds != 0 || older.NextEligibleAt != "" {
		t.Fatalf("older hub cooldown = %d/%q, want empty (unknown, never a zero minimum)", older.CooldownSeconds, older.NextEligibleAt)
	}
	raw, err = json.Marshal(older)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "cooldownSeconds") || strings.Contains(string(raw), "nextEligibleAt") {
		t.Fatalf("cooldown fields serialized while unknown: %s", raw)
	}
}

// #11196: when the hub held a scheduled upgrade while the window was open, the
// status must say so — and why — instead of only showing the previous upgrade.
func TestBuildAutoUpdateStatusScheduledHold(t *testing.T) {
	const reason = "the cluster's upgrade wave is full; the hive boards a later wave"
	const at = "2026-10-14T17:00:00Z"
	held := func(behind int, p spoke.HeartbeatUpgradePolicy) AutoUpdateStatus {
		p.ScheduledHoldReason = reason
		p.ScheduledHoldAt = at
		return buildAutoUpdateStatus(autoUpdateInputs{Policy: &p, CommitsBehind: &behind, TargetChannel: "stable"})
	}

	got := held(3, spoke.HeartbeatUpgradePolicy{HubManaged: true, Schedule: "daily", Channel: "stable", TargetResolved: true})
	if got.State != autoUpdateStateBehind {
		t.Fatalf("state = %q, want behind", got.State)
	}
	if got.HeldReason != reason || got.HeldAt != at {
		t.Errorf("held = %q/%q, want %q/%q", got.HeldReason, got.HeldAt, reason, at)
	}
	if !strings.Contains(got.Detail, "held the upgrade at "+at) || !strings.Contains(got.Detail, "upgrade wave is full") {
		t.Errorf("detail %q does not explain the held window", got.Detail)
	}

	if got := held(0, spoke.HeartbeatUpgradePolicy{HubManaged: true, Schedule: "daily", Channel: "stable", TargetResolved: true}); got.HeldReason != "" || strings.Contains(got.Detail, "held") {
		t.Errorf("up-to-date hive still reports a hold: %q / %q", got.HeldReason, got.Detail)
	}
	if got := held(3, spoke.HeartbeatUpgradePolicy{HubManaged: true, Schedule: "daily", Paused: true}); got.HeldReason != "" {
		t.Errorf("paused hive reports hold %q, want none (the pause is the reason)", got.HeldReason)
	}
	if got := held(3, spoke.HeartbeatUpgradePolicy{}); got.HeldReason != "" {
		t.Errorf("disabled hive reports hold %q, want none", got.HeldReason)
	}

	var raw map[string]any
	b, _ := json.Marshal(held(3, spoke.HeartbeatUpgradePolicy{HubManaged: true, Schedule: "daily", Channel: "stable", TargetResolved: true}))
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	if raw["heldReason"] != reason || raw["heldAt"] != at {
		t.Errorf("JSON heldReason/heldAt = %v/%v, want %q/%q", raw["heldReason"], raw["heldAt"], reason, at)
	}
}

func TestIndexHTMLRendersScheduledHold(t *testing.T) {
	raw, err := staticFS.ReadFile("static/index.html")
	if err != nil {
		t.Fatalf("reading embedded static/index.html: %v", err)
	}
	html := string(raw)
	for _, want := range []string{
		"if (au.heldReason) rows += '<div class=\"text-warn\">Scheduled update held'",
		"if (au.heldReason) html += row('Held',",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html does not render the scheduled hold: missing %q", want)
		}
	}
}
