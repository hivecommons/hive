package hub

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/hub/spoke"
)

const scheduleActionHive = "schedule-action"
const scheduleTargetA = "aaaaaaa"
const scheduleTargetB = "bbbbbbb"

func scheduleActionFixture(t *testing.T, mode string, hour int) (*HubServer, *time.Time) {
	t.Helper()
	t.Cleanup(helperSetupTempDirs(t))
	// Signed cookies authenticate only registered hub users. Register the
	// non-owner too, so a forbidden response exercises the hive owner gate.
	mkUser(t, "alice")
	mkUser(t, "bob")
	useTempUpgradeHistoryDir(t)
	origScaleSettingsPath := scaleSettingsPath
	scaleSettingsPath = t.TempDir() + "/scale-settings.json"
	t.Cleanup(func() {
		scaleSettingsPath = origScaleSettingsPath
		resetScaleSettingsForTest()
	})
	disableUpgradeDebounceForTest(t)
	t.Setenv("HIVE_UPGRADE_SPREAD_MINUTES", "120")
	resetCommitOrderState(t)
	stubCommitCompare(func(base, head string, logger *slog.Logger) (string, error) { return "behind", nil })
	setLatestSHAForBranchForTest(t, "v6", scheduleTargetA)
	loc, err := autoUpgradeLocation()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 15, hour, 0, 0, 0, loc) // Tuesday
	previous := autoUpgradeHoldNow
	autoUpgradeHoldNow = func() time.Time { return now }
	t.Cleanup(func() { autoUpgradeHoldNow = previous })
	h := &SaaSHive{ID: scheduleActionHive, Owner: "alice", AutoUpgrade: true, AutoUpgradeMode: mode, Status: "running", ClusterID: "dc1"}
	if err := saveSaaSHive(h); err != nil {
		t.Fatal(err)
	}
	s := &HubServer{
		logger: slog.Default(), hubSecret: testHubSecret, upgradeHistory: newUpgradeHistoryStore(),
		heartbeatUpgrade: make(map[string]string),
		clusters:         map[string]ClusterConfig{"dc1": {ID: "dc1", InCluster: true}},
	}
	landScheduleTarget(s, "ccccccc")
	return s, &now
}

func landScheduleTarget(s *HubServer, sha string) {
	s.registry.Hives = []RegistryEntry{{ID: scheduleActionHive, GitBranch: "v6", GitHash: sha, LastHeartbeat: time.Now().UTC().Format(time.RFC3339)}}
	delete(s.heartbeatUpgrade, scheduleActionHive)
}

// scheduleImageProbe is the per-SHA image walk these tests drive. The monotonic
// target floor only ADVANCES on a verified resolution, so a test that promotes a
// channel and expects the target to follow must make the promotion verifiable:
// an unavailable listing is, correctly, held.
type scheduleImageProbe struct {
	commits  []branchSHAInfo
	exists   map[string]bool
	verified bool
}

func TestBulkUpgradeAtTargetLeavesScheduleAvailable(t *testing.T) {
	s, now := scheduleActionFixture(t, AutoUpgradeModeDaily, 13)
	t.Setenv(candidateRespectAutoUpgradeScheduleEnv, "1")
	revisions := map[string]string{ReleaseChannelCandidate: scheduleTargetA}
	stubChannelRevisions(t, revisions)
	probe := &scheduleImageProbe{
		commits:  []branchSHAInfo{{SHA: scheduleTargetA}},
		exists:   map[string]bool{scheduleTargetA: true},
		verified: true,
	}
	stubChannelImageProbe(t, &probe.commits, &probe.exists, &probe.verified)
	landScheduleTarget(s, scheduleTargetA)
	s.registry.Hives[0].ImageRef = "ghcr.io/hivecommons/hive:candidate"

	if result := s.applyBulkAction(bulkActionUpgrade, "", scheduleActionHive, "alice"); !result.Ok {
		t.Fatalf("bulk upgrade failed: %+v", result)
	}
	if got := loadSaaSHive(scheduleActionHive).AutoUpgradeLastFired; got != "" {
		t.Fatalf("already-current bulk upgrade spent the window on %s", got)
	}

	landScheduleTarget(s, scheduleTargetA)
	s.registry.Hives[0].ImageRef = "ghcr.io/hivecommons/hive:candidate"
	revisions[ReleaseChannelCandidate] = scheduleTargetB
	// The promotion is verifiable: B's image is published and B sits above A in
	// the branch window, so the channel target is allowed to advance.
	probe.commits = []branchSHAInfo{{SHA: scheduleTargetB}, {SHA: scheduleTargetA}}
	probe.exists = map[string]bool{scheduleTargetB: true, scheduleTargetA: true}
	resetChannelRevisionCache(t)
	*now = now.Add(4 * time.Hour)
	s.triggerAutoUpgrades()
	if got := s.heartbeatUpgrade[scheduleActionHive]; got != scheduleTargetB {
		t.Fatalf("scheduled upgrade armed %q, want %q", got, scheduleTargetB)
	}
}

func TestManualUpgradeConsumesOnlyAnOpenSchedule(t *testing.T) {
	for _, tc := range []struct {
		name, mode, fireDate, nextTarget string
		hour                             int
		bulk                             bool
	}{
		{"daily open", AutoUpgradeModeDaily, "2026-12-15", "", 13, false},
		{"daily before window", AutoUpgradeModeDaily, "", scheduleTargetB, 12, false},
		{"weekly open", AutoUpgradeModeWeekly, "2026-12-15", "", 13, false},
		{"bulk daily open", AutoUpgradeModeDaily, "2026-12-15", "", 13, true},
		{"bulk daily before window", AutoUpgradeModeDaily, "", scheduleTargetB, 12, true},
		{"bulk weekly open", AutoUpgradeModeWeekly, "2026-12-15", "", 13, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, now := scheduleActionFixture(t, tc.mode, tc.hour)
			t.Setenv(candidateRespectAutoUpgradeScheduleEnv, "1")
			revisions := map[string]string{ReleaseChannelCandidate: scheduleTargetA}
			stubChannelRevisions(t, revisions)
			probe := &scheduleImageProbe{
				commits:  []branchSHAInfo{{SHA: scheduleTargetA}},
				exists:   map[string]bool{scheduleTargetA: true},
				verified: true,
			}
			stubChannelImageProbe(t, &probe.commits, &probe.exists, &probe.verified)
			s.registry.Hives[0].ImageRef = "ghcr.io/hivecommons/hive:candidate"
			s.triggerAutoUpgrades()
			if h := loadSaaSHive(scheduleActionHive); tc.hour == 13 && !strings.Contains(h.AutoUpgradeHoldReason, "staggered") {
				t.Fatalf("expected a stagger hold, got %q", h.AutoUpgradeHoldReason)
			}
			if tc.bulk {
				if result := s.applyBulkAction(bulkActionUpgrade, "", scheduleActionHive, "alice"); !result.Ok {
					t.Fatalf("bulk upgrade failed: %+v", result)
				}
			} else {
				rec := httptest.NewRecorder()
				s.handleUpgradeHive(rec, manualUpgradeReq(scheduleActionHive, "alice"))
				if rec.Code != http.StatusOK {
					t.Fatalf("manual upgrade failed: %d %s", rec.Code, rec.Body)
				}
			}
			if got := s.heartbeatUpgrade[scheduleActionHive]; got != scheduleTargetA {
				t.Fatalf("manual upgrade armed %q, want %q", got, scheduleTargetA)
			}
			h := loadSaaSHive(scheduleActionHive)
			if h.AutoUpgradeLastFired != tc.fireDate || h.AutoUpgradeHoldReason != "" {
				t.Errorf("after manual arm: fire date %q, hold %q; want %q and no hold", h.AutoUpgradeLastFired, h.AutoUpgradeHoldReason, tc.fireDate)
			}
			landScheduleTarget(s, scheduleTargetA)
			s.registry.Hives[0].ImageRef = "ghcr.io/hivecommons/hive:candidate"
			revisions[ReleaseChannelCandidate] = scheduleTargetB
			// The promotion must be verifiable for the floored target to follow
			// it: B published and above A in the branch window.
			probe.commits = []branchSHAInfo{{SHA: scheduleTargetB}, {SHA: scheduleTargetA}}
			probe.exists = map[string]bool{scheduleTargetB: true, scheduleTargetA: true}
			resetChannelRevisionCache(t)
			*now = now.Add(4 * time.Hour)
			s.triggerAutoUpgrades()
			if got := s.heartbeatUpgrade[scheduleActionHive]; got != tc.nextTarget {
				t.Errorf("after stagger slot armed %q, want %q", got, tc.nextTarget)
			}
		})
	}
}

func TestScheduledUpgradeStartNow(t *testing.T) {
	s, _ := scheduleActionFixture(t, AutoUpgradeModeDaily, 13)
	s.triggerAutoUpgrades()
	start := func(user string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		s.handleStartScheduledUpgrade(rec, manualUpgradeReq(scheduleActionHive, user))
		return rec
	}
	if rec := start("bob"); rec.Code != http.StatusForbidden {
		t.Fatalf("non-owner start: %d %s", rec.Code, rec.Body)
	}
	if rec := start("alice"); rec.Code != http.StatusOK || s.heartbeatUpgrade[scheduleActionHive] != scheduleTargetA {
		t.Fatalf("early start did not arm A: %d %s", rec.Code, rec.Body)
	}
	h := loadSaaSHive(scheduleActionHive)
	if h.AutoUpgradeLastFired != "2026-12-15" || h.AutoUpgradeHoldReason != "" {
		t.Errorf("early start: fire date %q, hold %q", h.AutoUpgradeLastFired, h.AutoUpgradeHoldReason)
	}
	if row, ok := s.upgradeHistory.open(scheduleActionHive); !ok || row.Trigger != spoke.UpgradeTriggerScheduled || row.StartedBy != "alice" {
		t.Errorf("early start history: %+v", row)
	}
	landScheduleTarget(s, scheduleTargetA)
	setLatestSHAForBranchForTest(t, "v6", scheduleTargetB)
	if rec := start("alice"); rec.Code != http.StatusOK || s.heartbeatUpgrade[scheduleActionHive] != "" {
		t.Fatalf("repeat start should not arm B: %d %s", rec.Code, rec.Body)
	}
}

func TestStartScheduledUpgradeKeepsOrdinaryGates(t *testing.T) {
	s, _ := scheduleActionFixture(t, AutoUpgradeModeDaily, 13)
	t.Setenv("HIVE_UPGRADE_WAVE_SIZE", "1")
	const inFlight = "schedule-other-hive"
	if err := saveSaaSHive(&SaaSHive{ID: inFlight, ClusterID: "dc1"}); err != nil {
		t.Fatal(err)
	}
	s.registry.Hives = append(s.registry.Hives, RegistryEntry{ID: inFlight, Upgrading: true})
	startBlocked := func(reason string) {
		t.Helper()
		rec := httptest.NewRecorder()
		s.handleStartScheduledUpgrade(rec, manualUpgradeReq(scheduleActionHive, "alice"))
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), reason) {
			t.Fatalf("want %q refusal, got %d %s", reason, rec.Code, rec.Body)
		}
		if s.heartbeatUpgrade[scheduleActionHive] != "" || loadSaaSHive(scheduleActionHive).AutoUpgradeLastFired != "" {
			t.Fatal("refused early start armed the upgrade or spent the window")
		}
	}
	startBlocked("wave is full")
	s.registry.Hives[1].Upgrading = false
	s.registry.Hives[0].LastHeartbeat = ""
	startBlocked("never heartbeated")
}

func TestCurrentHiveClearsStaggerHold(t *testing.T) {
	s, now := scheduleActionFixture(t, AutoUpgradeModeDaily, 13)
	s.triggerAutoUpgrades()
	landScheduleTarget(s, scheduleTargetA)
	s.triggerAutoUpgrades()
	h := loadSaaSHive(scheduleActionHive)
	p, _ := s.upgradeProgressForRow(&s.registry.Hives[0], h, "", *now)
	if h.AutoUpgradeHoldReason != "" || p.State == spoke.UpgradeStateDelayed {
		t.Fatalf("current hive still delayed: hold %q, progress %+v", h.AutoUpgradeHoldReason, p)
	}
}

func rescheduleRequest(s *HubServer, method, user, at string) *httptest.ResponseRecorder {
	req := setPathValue(reqWithUser(method, "/schedule", fmt.Sprintf(`{"at":%q}`, at), user), "id", scheduleActionHive)
	rec := httptest.NewRecorder()
	s.handleRescheduleUpgrade(rec, req)
	return rec
}

func TestRescheduledUpgradeReplacesOnlyTodaysSlot(t *testing.T) {
	for _, hour := range []int{10, 17} {
		t.Run(fmt.Sprint(hour), func(t *testing.T) {
			s, now := scheduleActionFixture(t, AutoUpgradeModeDaily, 8)
			slot := now.Add(time.Duration(hour-8) * time.Hour)
			if rec := rescheduleRequest(s, http.MethodPut, "alice", slot.Format(rescheduleDateTimeFormat)); rec.Code != http.StatusOK {
				t.Fatalf("reschedule: %d %s", rec.Code, rec.Body)
			}
			*now = slot.Add(-time.Minute)
			s.triggerAutoUpgrades()
			h := loadSaaSHive(scheduleActionHive)
			p, _ := s.upgradeProgressForRow(&s.registry.Hives[0], h, "", *now)
			if s.heartbeatUpgrade[scheduleActionHive] != "" || p.State != spoke.UpgradeStateDelayed || p.Reason != fmt.Sprintf("rescheduled to %02d:00 ET today by alice", hour) {
				t.Fatalf("before rescheduled slot: progress %+v; armed %q", p, s.heartbeatUpgrade[scheduleActionHive])
			}
			*now = slot
			if hour == 17 { // A hub that missed the exact time catches up today.
				*now = now.Add(20 * time.Minute)
			}
			s.triggerAutoUpgrades()
			h = loadSaaSHive(scheduleActionHive)
			if s.heartbeatUpgrade[scheduleActionHive] != scheduleTargetA || h.AutoUpgradeLastFired != "2026-12-15" || h.AutoUpgradeReschedule != nil || h.AutoUpgradeMode != AutoUpgradeModeDaily {
				t.Fatalf("at rescheduled slot: hive %+v; armed %q", h, s.heartbeatUpgrade[scheduleActionHive])
			}
			landScheduleTarget(s, scheduleTargetA)
			setLatestSHAForBranchForTest(t, "v6", scheduleTargetB)
			*now = slot.Add(4 * time.Hour)
			s.triggerAutoUpgrades()
			if got := s.heartbeatUpgrade[scheduleActionHive]; got != "" {
				t.Fatalf("second roll armed today: %q", got)
			}
			*now = time.Date(2026, 12, 16, 13, 0, 0, 0, slot.Location())
			s.triggerAutoUpgrades()
			if got := loadSaaSHive(scheduleActionHive).AutoUpgradeHoldReason; !strings.Contains(got, "staggered") {
				t.Fatalf("tomorrow's normal stagger did not return: %q", got)
			}
			*now = now.Add(2 * time.Hour)
			s.triggerAutoUpgrades()
			if got := s.heartbeatUpgrade[scheduleActionHive]; got != scheduleTargetB {
				t.Fatalf("tomorrow's slot armed %q, want B", got)
			}
		})
	}
}

func TestUnfiredRescheduleExpiresAtEasternMidnight(t *testing.T) {
	s, now := scheduleActionFixture(t, AutoUpgradeModeWeekly, 15)
	if rec := rescheduleRequest(s, http.MethodPut, "alice", now.Add(2*time.Hour).Format(rescheduleDateTimeFormat)); rec.Code != http.StatusOK {
		t.Fatalf("set: %d %s", rec.Code, rec.Body)
	}
	s.triggerAutoUpgrades()
	// Miss the rest of Tuesday. Weekly catch-up resumes normally Wednesday,
	// without preserving Tuesday's one-off time or stagger.
	*now = now.Add(18 * time.Hour)
	s.triggerAutoUpgrades()
	h := loadSaaSHive(scheduleActionHive)
	if s.heartbeatUpgrade[scheduleActionHive] != scheduleTargetA || h.AutoUpgradeReschedule != nil || h.AutoUpgradeLastFired != "2026-12-16" {
		t.Fatalf("weekly catch-up after expiration: hive %+v; armed %q", h, s.heartbeatUpgrade[scheduleActionHive])
	}
}
func TestRescheduleValidationAndCancellation(t *testing.T) {
	s, now := scheduleActionFixture(t, AutoUpgradeModeDaily, 15)
	for _, invalid := range []time.Time{now.Add(-time.Minute), now.AddDate(0, 0, 1)} {
		if rec := rescheduleRequest(s, http.MethodPut, "alice", invalid.Format(rescheduleDateTimeFormat)); rec.Code != http.StatusBadRequest {
			t.Errorf("invalid time %s: %d %s", invalid, rec.Code, rec.Body)
		}
	}
	at := now.Add(2 * time.Hour).Format(rescheduleDateTimeFormat)
	if rec := rescheduleRequest(s, http.MethodPut, "bob", at); rec.Code != http.StatusForbidden {
		t.Fatalf("non-owner reschedule: %d %s", rec.Code, rec.Body)
	}
	if rec := rescheduleRequest(s, http.MethodPut, "alice", at); rec.Code != http.StatusOK {
		t.Fatalf("set: %d %s", rec.Code, rec.Body)
	}
	if rec := rescheduleRequest(s, http.MethodDelete, "alice", ""); rec.Code != http.StatusOK || !json.Valid(rec.Body.Bytes()) {
		t.Fatalf("cancel: %d %s", rec.Code, rec.Body)
	}
	s.triggerAutoUpgrades()
	if got := s.heartbeatUpgrade[scheduleActionHive]; got != scheduleTargetA {
		t.Fatalf("normal slot after cancel armed %q, want A", got)
	}
}

func hivePauseRequest(s *HubServer, method, user string, minutes int) *httptest.ResponseRecorder {
	req := setPathValue(reqWithUser(method, "/hive-pause", fmt.Sprintf(`{"minutes":%d}`, minutes), user), "id", scheduleActionHive)
	rec := httptest.NewRecorder()
	s.handleHiveUpgradePause(rec, req)
	return rec
}

func TestHiveUpgradePauseHoldsUntilItEnds(t *testing.T) {
	s, now := scheduleActionFixture(t, AutoUpgradeModeDaily, 17) // past the stagger slot: due now
	if rec := hivePauseRequest(s, http.MethodPut, "alice", 60); rec.Code != http.StatusOK {
		t.Fatalf("pause: %d %s", rec.Code, rec.Body)
	}
	s.triggerAutoUpgrades()
	h := loadSaaSHive(scheduleActionHive)
	if s.heartbeatUpgrade[scheduleActionHive] != "" || h.AutoUpgradeLastFired != "" || h.AutoUpgradeHoldReason != "paused by alice until 2026-12-15 18:00 ET" {
		t.Fatalf("while paused: armed %q, fired %q, hold %q", s.heartbeatUpgrade[scheduleActionHive], h.AutoUpgradeLastFired, h.AutoUpgradeHoldReason)
	}
	rec := httptest.NewRecorder()
	s.handleStartScheduledUpgrade(rec, manualUpgradeReq(scheduleActionHive, "alice"))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "paused by alice") {
		t.Fatalf("Start now while paused: %d %s", rec.Code, rec.Body)
	}
	*now = now.Add(time.Hour)
	s.triggerAutoUpgrades()
	h = loadSaaSHive(scheduleActionHive)
	if s.heartbeatUpgrade[scheduleActionHive] != scheduleTargetA || h.AutoUpgradeLastFired != "2026-12-15" || h.AutoUpgradePause != nil {
		t.Fatalf("after the pause: armed %q, hive %+v", s.heartbeatUpgrade[scheduleActionHive], h)
	}
}

func TestHiveUpgradePauseHoldsInstantModeAndResumes(t *testing.T) {
	s, _ := scheduleActionFixture(t, AutoUpgradeModeDaily, 8)
	if rec := hivePauseRequest(s, http.MethodPut, "alice", 60); rec.Code != http.StatusOK {
		t.Fatalf("pause: %d %s", rec.Code, rec.Body)
	}
	req := setPathValue(reqWithUser(http.MethodPut, "/auto-upgrade", `{"auto_upgrade":true,"auto_upgrade_mode":"instant"}`, "alice"), "id", scheduleActionHive)
	rec := httptest.NewRecorder()
	s.handleToggleAutoUpgrade(rec, req)
	s.triggerAutoUpgrades()
	if rec.Code != http.StatusOK || s.registry.Hives[0].Upgrading || s.heartbeatUpgrade[scheduleActionHive] != "" {
		t.Fatalf("switching to instant ignored the pause: %d %s, hive %+v", rec.Code, rec.Body, s.registry.Hives[0])
	}
	if rec := hivePauseRequest(s, http.MethodDelete, "alice", 0); rec.Code != http.StatusOK {
		t.Fatalf("resume: %d %s", rec.Code, rec.Body)
	}
	s.triggerAutoUpgrades()
	if got := s.heartbeatUpgrade[scheduleActionHive]; got != scheduleTargetA {
		t.Fatalf("after resume armed %q, want %q", got, scheduleTargetA)
	}
}

func TestHiveUpgradePauseValidation(t *testing.T) {
	s, _ := scheduleActionFixture(t, AutoUpgradeModeDaily, 17)
	for _, minutes := range []int{-1, 0, maxUpgradePauseMinutes + 1} {
		if rec := hivePauseRequest(s, http.MethodPut, "alice", minutes); rec.Code != http.StatusBadRequest {
			t.Errorf("%d minutes: %d %s", minutes, rec.Code, rec.Body)
		}
	}
	if rec := hivePauseRequest(s, http.MethodPut, "bob", 60); rec.Code != http.StatusForbidden {
		t.Fatalf("non-owner pause: %d %s", rec.Code, rec.Body)
	}
	if loadSaaSHive(scheduleActionHive).AutoUpgradePause != nil {
		t.Fatal("a refused request saved a pause")
	}
	h := loadSaaSHive(scheduleActionHive)
	h.AutoUpgrade = false
	if err := saveSaaSHive(h); err != nil {
		t.Fatal(err)
	}
	if rec := hivePauseRequest(s, http.MethodPut, "alice", 60); rec.Code != http.StatusConflict {
		t.Fatalf("pause with automatic upgrades off: %d %s", rec.Code, rec.Body)
	}
}
