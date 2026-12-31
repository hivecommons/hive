package hub

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// mustET returns a time in America/New_York. The clock is INJECTED into
// shouldAutoUpgradeNow, so none of these tests read the real wall clock and
// they behave identically regardless of the machine's TZ.
func mustET(t *testing.T, y int, mo time.Month, d, h, m int) time.Time {
	t.Helper()
	loc, err := time.LoadLocation(autoUpgradeTimezone)
	if err != nil {
		t.Fatalf("LoadLocation(%s): %v — tzdata should be embedded via time/tzdata", autoUpgradeTimezone, err)
	}
	return time.Date(y, mo, d, h, m, 0, 0, loc)
}

// TestTzdataIsEmbedded guards the Dockerfile.hub gap directly: alpine:3.21 does
// not ship the tzdata package, so without the `_ "time/tzdata"` import in
// upgrade_schedule.go this lookup fails in the container and every daily hive
// silently stops upgrading.
func TestTzdataIsEmbedded(t *testing.T) {
	loc, err := autoUpgradeLocation()
	if err != nil {
		t.Fatalf("autoUpgradeLocation() failed: %v", err)
	}
	if loc == nil || loc.String() != autoUpgradeTimezone {
		t.Fatalf("got location %v, want %s", loc, autoUpgradeTimezone)
	}
}

func TestShouldAutoUpgradeNow(t *testing.T) {
	tests := []struct {
		name        string
		mode        string
		lastFired   string
		now         time.Time
		wantAllowed bool
		wantFire    string
	}{
		{
			name:        "legacy record with empty mode is gated like daily outside the window",
			mode:        "",
			now:         mustET(t, 2026, time.July, 15, 3, 0),
			wantAllowed: false,
		},
		{
			name:        "legacy record with empty mode fires inside the daily window",
			mode:        "",
			now:         mustET(t, 2026, time.July, 15, autoUpgradeDailyHour, 0),
			wantAllowed: true,
			wantFire:    "2026-07-15",
		},
		{
			name:        "explicit instant is never gated, even at 3am",
			mode:        AutoUpgradeModeInstant,
			now:         mustET(t, 2026, time.July, 15, 3, 0),
			wantAllowed: true,
		},
		{
			name:        "instant ignores a stale fire date",
			mode:        AutoUpgradeModeInstant,
			lastFired:   "2026-07-15",
			now:         mustET(t, 2026, time.July, 15, 18, 0),
			wantAllowed: true,
		},
		{
			name:        "daily before the window does not fire",
			mode:        AutoUpgradeModeDaily,
			now:         mustET(t, 2026, time.July, 15, autoUpgradeDailyHour-1, 59),
			wantAllowed: false,
		},
		{
			name:        "daily exactly at the window hour fires",
			mode:        AutoUpgradeModeDaily,
			now:         mustET(t, 2026, time.July, 15, autoUpgradeDailyHour, 0),
			wantAllowed: true,
			wantFire:    "2026-07-15",
		},
		{
			name:        "daily after the window fires",
			mode:        AutoUpgradeModeDaily,
			now:         mustET(t, 2026, time.July, 15, autoUpgradeDailyHour, 2),
			wantAllowed: true,
			wantFire:    "2026-07-15",
		},
		{
			name:        "daily already fired today does not fire again minutes later",
			mode:        AutoUpgradeModeDaily,
			lastFired:   "2026-07-15",
			now:         mustET(t, 2026, time.July, 15, autoUpgradeDailyHour, 4),
			wantAllowed: false,
		},
		{
			name:        "daily already fired today stays held late at night",
			mode:        AutoUpgradeModeDaily,
			lastFired:   "2026-07-15",
			now:         mustET(t, 2026, time.July, 15, 23, 59),
			wantAllowed: false,
		},
		{
			name:        "daily fires again the next day",
			mode:        AutoUpgradeModeDaily,
			lastFired:   "2026-07-15",
			now:         mustET(t, 2026, time.July, 16, autoUpgradeDailyHour, 0),
			wantAllowed: true,
			wantFire:    "2026-07-16",
		},
		{
			name:        "next day before the window still does not fire",
			mode:        AutoUpgradeModeDaily,
			lastFired:   "2026-07-15",
			now:         mustET(t, 2026, time.July, 16, 9, 0),
			wantAllowed: false,
		},
		{
			name:        "missed window does not accumulate — fires on the next cycle seen",
			mode:        AutoUpgradeModeDaily,
			lastFired:   "2026-07-13",
			now:         mustET(t, 2026, time.July, 15, 21, 30),
			wantAllowed: true,
			wantFire:    "2026-07-15",
		},
		{
			name:        "weekly on Monday does not fire",
			mode:        AutoUpgradeModeWeekly,
			now:         mustET(t, 2026, time.July, 13, 15, 0),
			wantAllowed: false,
		},
		{
			name:        "weekly on Tuesday before the hour does not fire",
			mode:        AutoUpgradeModeWeekly,
			now:         mustET(t, 2026, time.July, 14, autoUpgradeDailyHour-1, 59),
			wantAllowed: false,
		},
		{
			name:        "weekly on Tuesday at the hour fires",
			mode:        AutoUpgradeModeWeekly,
			now:         mustET(t, 2026, time.July, 14, autoUpgradeDailyHour, 0),
			wantAllowed: true,
			wantFire:    "2026-07-14",
		},
		{
			name:        "weekly missed Tuesday fires later the same week",
			mode:        AutoUpgradeModeWeekly,
			lastFired:   "2026-07-07",
			now:         mustET(t, 2026, time.July, 16, 9, 0),
			wantAllowed: true,
			wantFire:    "2026-07-16",
		},
		{
			name:        "weekly already fired this week stays held",
			mode:        AutoUpgradeModeWeekly,
			lastFired:   "2026-07-14",
			now:         mustET(t, 2026, time.July, 16, 15, 0),
			wantAllowed: false,
		},
		{
			name:        "weekly Sunday belongs to the same ISO week — still held",
			mode:        AutoUpgradeModeWeekly,
			lastFired:   "2026-07-14",
			now:         mustET(t, 2026, time.July, 19, 15, 0),
			wantAllowed: false,
		},
		{
			name:        "weekly Sunday with last week's fire date is an open window",
			mode:        AutoUpgradeModeWeekly,
			lastFired:   "2026-07-07",
			now:         mustET(t, 2026, time.July, 19, 15, 0),
			wantAllowed: true,
			wantFire:    "2026-07-19",
		},
		{
			name:        "weekly fires again the following Tuesday",
			mode:        AutoUpgradeModeWeekly,
			lastFired:   "2026-07-14",
			now:         mustET(t, 2026, time.July, 21, autoUpgradeDailyHour, 0),
			wantAllowed: true,
			wantFire:    "2026-07-21",
		},
		{
			name:        "weekly with an unparseable fire record fails open inside the window",
			mode:        AutoUpgradeModeWeekly,
			lastFired:   "not-a-date",
			now:         mustET(t, 2026, time.July, 15, 15, 0),
			wantAllowed: true,
			wantFire:    "2026-07-15",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := shouldAutoUpgradeNow(tc.mode, tc.lastFired, tc.now)
			if got.Allowed != tc.wantAllowed {
				t.Fatalf("Allowed = %v, want %v (reason: %s)", got.Allowed, tc.wantAllowed, got.Reason)
			}
			if got.FireDate != tc.wantFire {
				t.Errorf("FireDate = %q, want %q", got.FireDate, tc.wantFire)
			}
			if got.Reason == "" {
				t.Error("Reason should always be populated")
			}
		})
	}
}

func TestCandidateChannelHonorsDailyCadenceByDefault(t *testing.T) {
	t.Setenv(candidateRespectAutoUpgradeScheduleEnv, "")
	decision := shouldAutoUpgradeNowForChannel(AutoUpgradeModeDaily, "2026-10-13", ReleaseChannelCandidate, mustET(t, 2026, time.October, 14, 12, 25))
	if decision.Allowed || decision.Reason != "before the daily window" {
		t.Fatalf("candidate decision = %+v, want daily schedule honored before 1pm ET", decision)
	}

	t.Setenv(candidateRespectAutoUpgradeScheduleEnv, "false")
	decision = shouldAutoUpgradeNowForChannel(AutoUpgradeModeDaily, "2026-10-13", ReleaseChannelCandidate, mustET(t, 2026, time.October, 14, 12, 25))
	if !decision.Allowed || decision.Reason != "candidate channel tracks each published image" {
		t.Fatalf("opt-out decision = %+v, want immediate candidate tracking", decision)
	}
}

// TestShouldAutoUpgradeNowDST is the reason autoUpgradeTimezone is a ZONE NAME
// and not a fixed offset. On these dates a hardcoded UTC-5 or UTC-4 would put
// the daily boundary an hour off, firing early or holding a hive an extra day.
// Each case asserts on a wall-clock ET time that is only correct if the offset
// is resolved from tzdata.
func TestShouldAutoUpgradeNowDST(t *testing.T) {
	tests := []struct {
		name        string
		now         time.Time
		wantOffset  int // seconds east of UTC, proving which side of DST we are on
		wantAllowed bool
	}{
		{
			// Spring forward 2026: DST begins Sunday March 8. The day before is
			// still EST (UTC-5).
			name:        "day before spring forward is EST, the minute before holds",
			now:         mustET(t, 2026, time.March, 7, autoUpgradeDailyHour-1, 59),
			wantOffset:  -5 * 60 * 60,
			wantAllowed: false,
		},
		{
			name:        "day before spring forward is EST, the window fires",
			now:         mustET(t, 2026, time.March, 7, autoUpgradeDailyHour, 0),
			wantOffset:  -5 * 60 * 60,
			wantAllowed: true,
		},
		{
			// After the transition the same wall-clock hour is EDT (UTC-4).
			// A hardcoded -5 offset would treat this instant as 16:00 and hold.
			name:        "day after spring forward is EDT, the window still fires",
			now:         mustET(t, 2026, time.March, 9, autoUpgradeDailyHour, 0),
			wantOffset:  -4 * 60 * 60,
			wantAllowed: true,
		},
		{
			name:        "day after spring forward is EDT, the minute before still holds",
			now:         mustET(t, 2026, time.March, 9, autoUpgradeDailyHour-1, 59),
			wantOffset:  -4 * 60 * 60,
			wantAllowed: false,
		},
		{
			// Fall back 2026: DST ends Sunday November 1. The day before is EDT.
			name:        "day before fall back is EDT, the window fires",
			now:         mustET(t, 2026, time.October, 31, autoUpgradeDailyHour, 0),
			wantOffset:  -4 * 60 * 60,
			wantAllowed: true,
		},
		{
			// After the transition the window hour is EST again. A hardcoded -4 offset
			// would treat this as an hour later — still firing, but the minute-before case
			// below is what a wrong offset actually breaks.
			name:        "day after fall back is EST, the window fires",
			now:         mustET(t, 2026, time.November, 2, autoUpgradeDailyHour, 0),
			wantOffset:  -5 * 60 * 60,
			wantAllowed: true,
		},
		{
			name:        "day after fall back is EST, the minute before holds",
			now:         mustET(t, 2026, time.November, 2, autoUpgradeDailyHour-1, 59),
			wantOffset:  -5 * 60 * 60,
			wantAllowed: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, off := tc.now.Zone(); off != tc.wantOffset {
				t.Fatalf("zone offset = %d, want %d — tzdata disagrees about DST on this date", off, tc.wantOffset)
			}
			got := shouldAutoUpgradeNow(AutoUpgradeModeDaily, "", tc.now)
			if got.Allowed != tc.wantAllowed {
				t.Errorf("Allowed = %v, want %v (reason: %s)", got.Allowed, tc.wantAllowed, got.Reason)
			}
		})
	}
}

// TestShouldAutoUpgradeNowDayIdentityIsET pins day identity to ET rather than
// UTC. At 22:00 ET the UTC date has already rolled over to the next day; if the
// day key were computed in UTC, a hive that fired at 18:00 ET would be allowed
// to fire again four hours later.
func TestShouldAutoUpgradeNowDayIdentityIsET(t *testing.T) {
	now := mustET(t, 2026, time.July, 15, 22, 0)
	if now.UTC().Format(autoUpgradeDateFormat) == now.Format(autoUpgradeDateFormat) {
		t.Fatal("test precondition: expected the UTC date to differ from the ET date at 22:00 ET")
	}
	got := shouldAutoUpgradeNow(AutoUpgradeModeDaily, "2026-07-15", now)
	if got.Allowed {
		t.Errorf("Allowed = true, want false — day identity must be evaluated in ET, not UTC")
	}
}

func TestAutoUpgradeModeValidation(t *testing.T) {
	tests := []struct {
		mode      string
		wantValid bool
		wantNorm  string
	}{
		{mode: "", wantValid: true, wantNorm: AutoUpgradeModeDaily},
		{mode: "  ", wantValid: false, wantNorm: AutoUpgradeModeDaily},
		{mode: AutoUpgradeModeInstant, wantValid: true, wantNorm: AutoUpgradeModeInstant},
		{mode: AutoUpgradeModeDaily, wantValid: true, wantNorm: AutoUpgradeModeDaily},
		{mode: AutoUpgradeModeWeekly, wantValid: true, wantNorm: AutoUpgradeModeWeekly},
		{mode: AutoUpgradeModeInterval, wantValid: true, wantNorm: AutoUpgradeModeInterval},
		{mode: "Daily", wantValid: false, wantNorm: AutoUpgradeModeInstant},
		{mode: "Weekly", wantValid: false, wantNorm: AutoUpgradeModeInstant},
		{mode: "hourly", wantValid: false, wantNorm: AutoUpgradeModeInstant},
		{mode: "instant ", wantValid: false, wantNorm: AutoUpgradeModeInstant},
		{mode: "off", wantValid: false, wantNorm: AutoUpgradeModeInstant},
	}
	for _, tc := range tests {
		t.Run("mode="+tc.mode, func(t *testing.T) {
			if got := isValidAutoUpgradeMode(tc.mode); got != tc.wantValid {
				t.Errorf("isValidAutoUpgradeMode(%q) = %v, want %v", tc.mode, got, tc.wantValid)
			}
			if got := normalizeAutoUpgradeMode(tc.mode); got != tc.wantNorm {
				t.Errorf("normalizeAutoUpgradeMode(%q) = %q, want %q", tc.mode, got, tc.wantNorm)
			}
		})
	}
}

// TestHandleToggleAutoUpgradeModePersistence covers the API end of the feature:
// a valid mode is stored, an unknown one is rejected with 400 and changes
// nothing, and a request that omits the field (an older client) lands as
// instant.
func TestHandleToggleAutoUpgradeModePersistence(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		wantStatus int
		wantMode   string
		wantOn     bool
	}{
		{
			name:       "daily mode is stored",
			body:       `{"auto_upgrade":true,"auto_upgrade_mode":"daily"}`,
			wantStatus: http.StatusOK,
			wantMode:   AutoUpgradeModeDaily,
			wantOn:     true,
		},
		{
			name:       "instant mode is stored",
			body:       `{"auto_upgrade":true,"auto_upgrade_mode":"instant"}`,
			wantStatus: http.StatusOK,
			wantMode:   AutoUpgradeModeInstant,
			wantOn:     true,
		},
		{
			name:       "omitted mode from an older client reads as instant",
			body:       `{"auto_upgrade":true}`,
			wantStatus: http.StatusOK,
			wantMode:   "",
			wantOn:     true,
		},
		{
			name:       "unknown mode is rejected with 400",
			body:       `{"auto_upgrade":true,"auto_upgrade_mode":"fortnightly"}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "weekly mode is accepted and stored",
			body:       `{"auto_upgrade":true,"auto_upgrade_mode":"weekly"}`,
			wantStatus: http.StatusOK,
			wantMode:   AutoUpgradeModeWeekly,
			wantOn:     true,
		},
		{
			name:       "interval mode is accepted and stored",
			body:       `{"auto_upgrade":true,"auto_upgrade_mode":"interval"}`,
			wantStatus: http.StatusOK,
			wantMode:   AutoUpgradeModeInterval,
			wantOn:     true,
		},
		{
			name:       "off with a mode still stores the mode",
			body:       `{"auto_upgrade":false,"auto_upgrade_mode":"daily"}`,
			wantStatus: http.StatusOK,
			wantMode:   AutoUpgradeModeDaily,
			wantOn:     false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cleanup := helperSetupTempDirs(t)
			defer cleanup()
			mkUser(t, "alice")
			saveSaaSHive(&SaaSHive{ID: "h1", Owner: "alice"})
			s := &HubServer{logger: slog.Default(), hubSecret: testHubSecret, heartbeatUpgrade: make(map[string]string)}

			rec := httptest.NewRecorder()
			req := setPathValue(reqWithUser(http.MethodPut, "/au", tc.body, "alice"), "id", "h1")
			s.handleToggleAutoUpgrade(rec, req)

			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body: %s)", rec.Code, tc.wantStatus, rec.Body.String())
			}
			got := loadSaaSHive("h1")
			if got == nil {
				t.Fatal("hive record disappeared")
			}
			if tc.wantStatus != http.StatusOK {
				// A rejected request must not have mutated anything.
				if got.AutoUpgrade || got.AutoUpgradeMode != "" {
					t.Errorf("rejected request mutated the record: %+v", got)
				}
				return
			}
			if got.AutoUpgrade != tc.wantOn {
				t.Errorf("AutoUpgrade = %v, want %v", got.AutoUpgrade, tc.wantOn)
			}
			if got.AutoUpgradeMode != tc.wantMode {
				t.Errorf("AutoUpgradeMode = %q, want %q", got.AutoUpgradeMode, tc.wantMode)
			}
		})
	}
}

// TestHandleToggleAutoUpgradeClearsLastFired verifies that changing mode resets
// the day's fire record, so a hive switched to daily after an instant upgrade
// earlier the same day is not held until tomorrow, while re-saving the same
// setting keeps it, so a no-op save cannot reopen a window already used today.
func TestHandleToggleAutoUpgradeClearsLastFired(t *testing.T) {
	cases := []struct {
		name       string
		storedMode string
		want       string
	}{
		{name: "mode change clears", storedMode: AutoUpgradeModeInstant, want: ""},
		{name: "same setting keeps", storedMode: AutoUpgradeModeDaily, want: "2026-07-15"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cleanup := helperSetupTempDirs(t)
			defer cleanup()
			mkUser(t, "alice")
			saveSaaSHive(&SaaSHive{
				ID: "h1", Owner: "alice",
				AutoUpgrade:          true,
				AutoUpgradeMode:      tc.storedMode,
				AutoUpgradeLastFired: "2026-07-15",
			})
			s := &HubServer{logger: slog.Default(), hubSecret: testHubSecret, heartbeatUpgrade: make(map[string]string)}

			rec := httptest.NewRecorder()
			req := setPathValue(reqWithUser(http.MethodPut,
				"/au", `{"auto_upgrade":true,"auto_upgrade_mode":"daily"}`, "alice"), "id", "h1")
			s.handleToggleAutoUpgrade(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
			}
			got := loadSaaSHive("h1")
			if got == nil {
				t.Fatal("hive record disappeared")
			}
			if got.AutoUpgradeLastFired != tc.want {
				t.Errorf("AutoUpgradeLastFired = %q, want %q", got.AutoUpgradeLastFired, tc.want)
			}
		})
	}
}

// TestManualUpgradeUnaffectedByMode pins the rule that the schedule gates ONLY
// the automatic path. handleUpgradeHive is the manual button's handler; it must
// never consult AutoUpgradeMode. A daily-mode hive that is being held by the
// scheduler must still be manually upgradable at any hour.
func TestManualUpgradeUnaffectedByMode(t *testing.T) {
	// The scheduler holds this hive: daily mode, 09:00 ET, before the window.
	held := shouldAutoUpgradeNow(AutoUpgradeModeDaily, "", mustET(t, 2026, time.July, 15, 9, 0))
	if held.Allowed {
		t.Fatal("test precondition: expected the scheduler to hold this hive")
	}

	cleanup := helperSetupTempDirs(t)
	defer cleanup()
	mkUser(t, "alice")
	saveSaaSHive(&SaaSHive{
		ID: "h1", Owner: "alice", Status: "running",
		AutoUpgrade:     true,
		AutoUpgradeMode: AutoUpgradeModeDaily,
	})
	s := &HubServer{logger: slog.Default(), hubSecret: testHubSecret, heartbeatUpgrade: make(map[string]string)}
	// This hive must be COLLECTIBLE, so that the only candidate reason for a
	// refusal below is the schedule — which is what this test is about. The
	// manual path refuses a hive that cannot collect an upgrade (it is pull-only
	// delivery; see pullonly_upgrade.go), and that gate is deliberately
	// independent of AutoUpgradeMode.
	s.registry.Hives = []RegistryEntry{{
		ID: "h1", LastHeartbeat: time.Now().UTC().Format(time.RFC3339),
	}}

	rec := httptest.NewRecorder()
	req := setPathValue(reqWithUser(http.MethodPost, "/upgrade", `{}`, "alice"), "id", "h1")
	s.handleUpgradeHive(rec, req)

	// The manual path may fail for environmental reasons in a unit test (no
	// cluster to kubectl against), but it must NOT be refused on account of the
	// hive's schedule: a 403/409-style "not allowed" is the failure this guards.
	if rec.Code == http.StatusForbidden || rec.Code == http.StatusConflict {
		t.Errorf("manual upgrade was refused for a daily-mode hive: %d %s", rec.Code, rec.Body.String())
	}
	// The stored mode must be untouched by a manual upgrade.
	if got := loadSaaSHive("h1"); got == nil || got.AutoUpgradeMode != AutoUpgradeModeDaily {
		t.Errorf("manual upgrade changed the schedule: %+v", got)
	}
}

func TestEffectiveAutoUpgradeSchedule(t *testing.T) {
	tests := []struct {
		name    string
		env     string
		mode    string
		channel string
		want    string
	}{
		{"candidate honors daily by default", "", AutoUpgradeModeDaily, ReleaseChannelCandidate, AutoUpgradeModeDaily},
		{"candidate opt-out bypasses daily", "false", AutoUpgradeModeDaily, ReleaseChannelCandidate, autoUpgradeScheduleCandidateBypass},
		{"candidate opt-out bypasses weekly", "false", AutoUpgradeModeWeekly, ReleaseChannelCandidate, autoUpgradeScheduleCandidateBypass},
		{"stable keeps daily when env opts out", "false", AutoUpgradeModeDaily, ReleaseChannelStable, AutoUpgradeModeDaily},
		{"plain branch keeps daily when env opts out", "false", AutoUpgradeModeDaily, "", AutoUpgradeModeDaily},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(candidateRespectAutoUpgradeScheduleEnv, tc.env)
			if got := effectiveAutoUpgradeSchedule(tc.mode, tc.channel); got != tc.want {
				t.Errorf("effectiveAutoUpgradeSchedule(%q, %q) = %q, want %q", tc.mode, tc.channel, got, tc.want)
			}
		})
	}
}

// The audit line pairs the effective schedule with the decision reason so a
// candidate bypass is distinguishable from an in-window daily fire.
func TestAutoUpgradeAuditFieldsBypassVsDailyWindow(t *testing.T) {
	t.Setenv(candidateRespectAutoUpgradeScheduleEnv, "false")
	now := mustET(t, 2026, time.October, 14, 12, 48)

	bypass := shouldAutoUpgradeNowForChannel(AutoUpgradeModeDaily, "2026-10-13", ReleaseChannelCandidate, now)
	if !bypass.Allowed || bypass.Reason != "candidate channel tracks each published image" ||
		effectiveAutoUpgradeSchedule(AutoUpgradeModeDaily, ReleaseChannelCandidate) != autoUpgradeScheduleCandidateBypass {
		t.Errorf("candidate bypass = %+v, want allowed with bypass reason and schedule", bypass)
	}

	inWindow := shouldAutoUpgradeNowForChannel(AutoUpgradeModeDaily, "2026-10-13", ReleaseChannelStable, mustET(t, 2026, time.October, 14, 13, 5))
	if !inWindow.Allowed || inWindow.Reason != "daily window open" ||
		effectiveAutoUpgradeSchedule(AutoUpgradeModeDaily, ReleaseChannelStable) != AutoUpgradeModeDaily {
		t.Errorf("in-window daily = %+v, want allowed with daily window reason and schedule", inWindow)
	}
}

func TestMyHiveEntryExposesEffectiveSchedule(t *testing.T) {
	b, err := json.Marshal(MyHiveEntry{AutoUpgradeSchedule: autoUpgradeScheduleCandidateBypass})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"autoUpgradeSchedule":"candidate-bypass"`) {
		t.Errorf("payload %s missing autoUpgradeSchedule", b)
	}
}

// TestShouldAutoUpgradeNowEmptyModeIsDaily pins #11822: a legacy record with no
// auto_upgrade_mode is gated like daily and gets a FireDate, not instant.
func TestShouldAutoUpgradeNowEmptyModeIsDaily(t *testing.T) {
	now := mustET(t, 2026, time.July, 15, 9, 0)
	if got := shouldAutoUpgradeNow("", "", now); got.Allowed || got.FireDate != "" {
		t.Errorf("empty mode before the window: %+v, want not allowed", got)
	}
	now = mustET(t, 2026, time.July, 15, 13, 5)
	if got := shouldAutoUpgradeNow("", "", now); !got.Allowed || got.FireDate != "2026-07-15" {
		t.Errorf("empty mode in the window: %+v, want allowed with FireDate 2026-07-15", got)
	}
}

// TestShouldAutoUpgradeNowInterval pins the interval mode's timing
// (hivecommons/hive#28744): the gate is the time since the hive's last
// automatic upgrade, not a calendar-day window, so whatever the clock says a
// hive inside the minimum waits and one past it fires.
func TestShouldAutoUpgradeNowInterval(t *testing.T) {
	now := mustET(t, 2026, time.December, 30, 3, 0) // any hour, no window
	t.Setenv("HIVE_UPGRADE_INTERVAL_HOURS", "")
	cases := []struct {
		name        string
		lastAt      time.Time
		wantAllowed bool
		wantReason  string
	}{
		{"never upgraded", time.Time{}, true, "interval elapsed"},
		{"inside the minimum", now.Add(-5 * time.Hour), false, "inside the minimum interval"},
		{"exactly at the minimum", now.Add(-12 * time.Hour), true, "interval elapsed"},
		{"past the minimum", now.Add(-13 * time.Hour), true, "interval elapsed"},
	}
	for _, c := range cases {
		got := shouldAutoUpgradeNowSince(AutoUpgradeModeInterval, "", c.lastAt, now)
		if got.Allowed != c.wantAllowed || !strings.Contains(got.Reason, c.wantReason) {
			t.Errorf("%s: %+v, want allowed=%v reason containing %q", c.name, got, c.wantAllowed, c.wantReason)
		}
		if got.FireDate != "" {
			t.Errorf("%s: FireDate = %q, want none — the gate is AutoUpgradeLastAt, not a fire date", c.name, got.FireDate)
		}
	}
	// The minimum is tunable in hours, and a negative value disables it.
	t.Setenv("HIVE_UPGRADE_INTERVAL_HOURS", "1")
	if got := shouldAutoUpgradeNowSince(AutoUpgradeModeInterval, "", now.Add(-5*time.Hour), now); !got.Allowed {
		t.Errorf("one-hour minimum: %+v, want a five-hour-old upgrade to be eligible", got)
	}
	t.Setenv("HIVE_UPGRADE_INTERVAL_HOURS", "-1")
	if got := shouldAutoUpgradeNowSince(AutoUpgradeModeInterval, "", now.Add(-time.Minute), now); !got.Allowed {
		t.Errorf("disabled minimum: %+v, want eligible at once", got)
	}
	// An interval hive is never staggered into the daily window's spread.
	if got := autoUpgradeStaggerRemaining("hive-1", AutoUpgradeModeInterval, mustET(t, 2026, time.December, 30, 13, 30), 2*time.Hour); got != 0 {
		t.Errorf("stagger = %v, want none: interval has no shared hour to stagger inside", got)
	}
}
