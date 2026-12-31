package dashboard

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/autobalance"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	spoke "github.com/hivecommons/hive/pkg/hub/spoke"
	"github.com/hivecommons/hive/pkg/releasenotes"
)

// The Flow panel's upgrade card (hivecommons/hive#28744): the state machine,
// the one button's rule, and the wiring into flowControl.

func flowUpgradeBehind(n int) *int { return &n }

func TestBuildFlowUpgradeStates(t *testing.T) {
	landed := func(ago time.Duration) *upgradeOutcome {
		return &upgradeOutcome{TargetSHA: "abc1234", CompletedAt: mergedTestNow.Add(-ago)}
	}
	for name, c := range map[string]struct {
		in        flowUpgradeInputs
		wantState string
	}{
		"behind": {
			flowUpgradeInputs{CommitsBehind: flowUpgradeBehind(14), LastUpdate: landed(5 * time.Hour)},
			autoUpdateStateBehind,
		},
		"up to date": {
			flowUpgradeInputs{CommitsBehind: flowUpgradeBehind(0)},
			autoUpdateStateUpToDate,
		},
		"unknown is never up to date": {
			flowUpgradeInputs{CommitsBehind: nil},
			autoUpdateStateUnknown,
		},
		"paused by the hub": {
			flowUpgradeInputs{CommitsBehind: flowUpgradeBehind(3), Policy: &spoke.HeartbeatUpgradePolicy{Paused: true}},
			autoUpdateStatePaused,
		},
		"an upgrade under way, from the marker": {
			flowUpgradeInputs{CommitsBehind: flowUpgradeBehind(3), Marker: map[string]any{"target": "abc1234", "attempts": 1, "failed": false}},
			flowUpgradeStateUpgrading,
		},
		"an upgrade under way, from the roll in flight": {
			flowUpgradeInputs{CommitsBehind: flowUpgradeBehind(3), Progress: &spoke.UpgradeProgress{State: spoke.UpgradeStateDraining}},
			flowUpgradeStateUpgrading,
		},
		"an upgrade under way, from the panel's own request": {
			flowUpgradeInputs{CommitsBehind: flowUpgradeBehind(3), Manual: &dashboardUpgradeState{State: dashboardUpgradeStateStarted}},
			flowUpgradeStateUpgrading,
		},
		"a failed upgrade is not under way": {
			flowUpgradeInputs{CommitsBehind: flowUpgradeBehind(3), Marker: map[string]any{"target": "abc1234", "attempts": 5, "failed": true}},
			autoUpdateStateFailed,
		},
	} {
		t.Run(name, func(t *testing.T) {
			got := buildFlowUpgrade(c.in)
			if got.State != c.wantState {
				t.Fatalf("state = %q, want %q", got.State, c.wantState)
			}
			if (got.CommitsBehind == nil) != (c.in.CommitsBehind == nil) || got.CommitsBehind != nil && *got.CommitsBehind != *c.in.CommitsBehind {
				t.Errorf("commits behind = %v, want %v", got.CommitsBehind, c.in.CommitsBehind)
			}
		})
	}
}

func TestFlowUpgradeRequestButton(t *testing.T) {
	card := func(state string, fixes *int, lastUpgradeAgo time.Duration) *StageTrackerFlowUpgrade {
		u := &StageTrackerFlowUpgrade{State: state, FixesBehind: fixes}
		if lastUpgradeAgo > 0 {
			u.LastUpgradeAt = mergedTestNow.Add(-lastUpgradeAgo).Format(time.RFC3339)
		}
		return u
	}
	fixes := flowUpgradeBehind(3)
	for name, c := range map[string]struct {
		u    *StageTrackerFlowUpgrade
		say  string
		want bool
	}{
		"behind, fixes undeployed, long enough ago": {
			card(autoUpdateStateBehind, fixes, 7*time.Hour), "on-target", true,
		},
		"never upgraded": {
			card(autoUpdateStateBehind, fixes, 0), "on-target", true,
		},
		"up to date": {
			card(autoUpdateStateUpToDate, fixes, 7*time.Hour), "on-target", false,
		},
		"how far behind is not known, so no fix is known undeployed": {
			card(autoUpdateStateUnknown, nil, 7*time.Hour), "on-target", false,
		},
		"the count is not built yet": {
			card(autoUpdateStateBehind, nil, 7*time.Hour), "on-target", false,
		},
		"every fix is deployed": {
			card(autoUpdateStateBehind, flowUpgradeBehind(0), 7*time.Hour), "on-target", false,
		},
		"paused": {
			card(autoUpdateStatePaused, fixes, 7*time.Hour), "on-target", false,
		},
		"inside the minimum interval": {
			card(autoUpdateStateBehind, fixes, 5*time.Hour), "on-target", false,
		},
		"an upgrade is under way": {
			card(flowUpgradeStateUpgrading, fixes, 7*time.Hour), "on-target", false,
		},
		"the sentence names another problem": {
			card(autoUpdateStateBehind, fixes, 7*time.Hour), "too-much", false,
		},
	} {
		t.Run(name, func(t *testing.T) {
			if got := c.u.requestUpgrade(c.say, mergedTestNow); got != c.want {
				t.Fatalf("requestUpgrade(%q) = %v, want %v", c.say, got, c.want)
			}
		})
	}
}

// A fix is a merged change with a fixed or security changelog fragment: the
// count is the fixed and security entries of the changelog gap between the
// running build and its target, fragments not yet in a release included.
func TestFetchFlowFixesBehind(t *testing.T) {
	s, _, _ := flowPanelServer(t)
	resetReleaseNotesCache()
	f := &rnStubFetcher{
		files: map[string]string{
			"aaaaaaa1111111:CHANGELOG.md": "## 2026-10-07 (v5.144.0)\n### Added\n- old feature\n",
			"bbbbbbb2222222:CHANGELOG.md": "## 2026-10-08 (v5.145.0)\n### Fixed\n- one fix\n### Security\n- one security fix\n### Added\n- new feature\n\n" +
				"## 2026-10-07 (v5.144.0)\n### Added\n- old feature\n",
			"bbbbbbb2222222:changelog.d/fixed-28700-panel.md": "- The panel no longer hides its own button. (#28700)\n",
			"bbbbbbb2222222:changelog.d/added-28710-other.md": "- Something else. (#28710)\n",
		},
		dirs: map[string][]string{
			"aaaaaaa1111111:changelog.d": {},
			"bbbbbbb2222222:changelog.d": {"fixed-28700-panel.md", "added-28710-other.md"},
		},
	}
	prev := newReleaseNotesFetcher
	newReleaseNotesFetcher = func(*Server) releaseNotesFetcher { return f }
	t.Cleanup(func() { newReleaseNotesFetcher = prev })
	got := s.fetchFlowFixesBehind("aaaaaaa1111111", "bbbbbbb2222222")
	if got == nil || *got != 3 {
		t.Fatalf("fixes behind = %v, want 3 (one released fix, one security fix, one fragment)", got)
	}
	if s.fetchFlowFixesBehind("", "bbbbbbb2222222") != nil {
		t.Error("an empty running commit has no gap to read")
	}
}

func TestFetchFlowFixesBehindSaysUnknownOnFailure(t *testing.T) {
	s, _, _ := flowPanelServer(t)
	resetReleaseNotesCache()
	prev := newReleaseNotesFetcher
	newReleaseNotesFetcher = func(*Server) releaseNotesFetcher {
		return &rnStubFetcher{files: map[string]string{}, dirs: map[string][]string{}}
	}
	t.Cleanup(func() { newReleaseNotesFetcher = prev })
	if got := s.fetchFlowFixesBehind("aaaaaaa1111111", "bbbbbbb2222222"); got != nil {
		t.Fatalf("fixes behind = %v, want nil (an unreadable changelog is unknown, never zero)", got)
	}
}

// A gap the release-notes builder truncates is an undercount: presented as a
// known number it could wrongly hide the button, so it is unknown too.
func TestFetchFlowFixesBehindSaysUnknownWhenTruncated(t *testing.T) {
	s, _, _ := flowPanelServer(t)
	resetReleaseNotesCache()
	var to strings.Builder
	to.WriteString("## 2026-10-08 (v5.145.0)\n### Fixed\n")
	for i := 0; i < releasenotes.DefaultMaxEntries+1; i++ {
		fmt.Fprintf(&to, "- fix %d (#%d)\n", i, 28000+i)
	}
	f := &rnStubFetcher{
		files: map[string]string{
			"aaaaaaa1111111:CHANGELOG.md": "## 2026-10-07 (v5.144.0)\n### Added\n- old feature\n",
			"bbbbbbb2222222:CHANGELOG.md": to.String(),
		},
		dirs: map[string][]string{
			"aaaaaaa1111111:changelog.d": {},
			"bbbbbbb2222222:changelog.d": {},
		},
	}
	prev := newReleaseNotesFetcher
	newReleaseNotesFetcher = func(*Server) releaseNotesFetcher { return f }
	t.Cleanup(func() { newReleaseNotesFetcher = prev })
	if got := s.fetchFlowFixesBehind("aaaaaaa1111111", "bbbbbbb2222222"); got != nil {
		t.Fatalf("fixes behind = %v, want nil (a truncated changelog gap is an undercount, never a known number)", got)
	}
}

// flowUpgradeServer wires a server whose running build is five commits behind
// a hub-resolved target, with the fixes count already built, so the wiring
// through flowControl is observable without a network.
func flowUpgradeServer(t *testing.T, marker map[string]any, landedAgo time.Duration) (*Server, time.Time) {
	t.Helper()
	s, _, now := flowPanelServer(t)

	origHash, origShort := versionHash, versionShort
	versionHash, versionShort = "old11112222", "old1111"
	t.Cleanup(func() { versionHash, versionShort = origHash, origShort })

	s.versionMu.Lock()
	s.hubUpgradePolicy = &spoke.HeartbeatUpgradePolicy{HubManaged: true, TargetResolved: true, TargetSHA: "abc1234567890abcdef1234567890abcdef123456"}
	s.versionMu.Unlock()

	// The target's image is published (#4804): cached positive so the card's
	// image-ready gate passes without a registry call.
	seedGhcrTag(t, "abc1234", true)

	mux := http.NewServeMux()
	mux.HandleFunc("/repos/hivecommons/hive/compare/old1111...abc1234", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"ahead_by": 5})
	})
	ghSrv := httptest.NewServer(mux)
	t.Cleanup(ghSrv.Close)
	s.deps.GHClient = ghpkg.NewClientForTest(ghSrv.URL, "myorg", []string{"repo1"}, s.logger)

	// The panel's own upgrade-request record is reconciled on the card's
	// reading now, so the state file must be the test's own, never /data.
	origState := dashboardUpgradeStatePath
	dashboardUpgradeStatePath = filepath.Join(t.TempDir(), "dashboard-upgrade-state.json")
	t.Cleanup(func() { dashboardUpgradeStatePath = origState })

	if marker != nil {
		origMarker := upgradeMarkerPath
		upgradeMarkerPath = filepath.Join(t.TempDir(), "upgrade-requested")
		t.Cleanup(func() { upgradeMarkerPath = origMarker })
		data, _ := json.Marshal(map[string]any{"target_sha": marker["target"], "attempts": marker["attempts"], "failed": marker["failed"]})
		if err := os.WriteFile(upgradeMarkerPath, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	origOutcome := upgradeOutcomePath
	upgradeOutcomePath = filepath.Join(t.TempDir(), "last-upgrade-outcome")
	t.Cleanup(func() { upgradeOutcomePath = origOutcome })
	if landedAgo > 0 {
		outcome := upgradeOutcome{TargetSHA: "abc1234567890", CurrentSHA: "old11112222", CompletedAt: now.Add(-landedAgo)}
		data, _ := json.Marshal(outcome)
		if err := os.WriteFile(upgradeOutcomePath, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// The changelog gap is a background build; seed the cache the way the
	// goroutine would, so the reading under test is synchronous.
	fixes := 3
	s.flowUpgrade.mu.Lock()
	s.flowUpgrade.fixesKey, s.flowUpgrade.fixesAt, s.flowUpgrade.fixes = "old1111...abc1234", now, &fixes
	s.flowUpgrade.mu.Unlock()
	return s, now
}

// seedGhcrTag pins one tag's published answer in the GHCR cache so no test
// reaches the registry.
func seedGhcrTag(t *testing.T, tag string, exists bool) {
	t.Helper()
	ghcrCacheMu.Lock()
	ghcrCacheResult[tag] = exists
	ghcrCacheExpiry[tag] = time.Now().Add(time.Hour)
	ghcrCacheMu.Unlock()
	t.Cleanup(func() {
		ghcrCacheMu.Lock()
		delete(ghcrCacheResult, tag)
		delete(ghcrCacheExpiry, tag)
		ghcrCacheMu.Unlock()
	})
}

func TestFlowControlCarriesTheUpgradeCard(t *testing.T) {
	s, now := flowUpgradeServer(t, nil, 7*time.Hour)
	// Twenty merges in the last hour: the sentence is on target, so the
	// upgrade card's button is the panel's one suggestion. The board carries
	// a health line (the one rule on), so what is in work is counted.
	for i := 0; i < 20; i++ {
		s.merged.Record(mergedEntry("acme/console", 200+i, now.Add(-5*time.Minute)), now)
	}
	resp := &StageTrackerResponse{OpenIssues: 2, OpenPRs: 6, Health: &askpolicy.Health{Moving: 8}}
	status := minimalPayload()
	status.Governor.Mode = "BUSY"
	got := s.flowControl(resp, status, nil, now)
	up := got.Upgrade
	if up == nil {
		t.Fatal("the control block carries no upgrade card")
	}
	if up.State != autoUpdateStateBehind || up.CommitsBehind == nil || *up.CommitsBehind != 5 {
		t.Fatalf("state = %q, commits behind = %v, want behind by 5", up.State, up.CommitsBehind)
	}
	if up.FixesBehind == nil || *up.FixesBehind != 3 {
		t.Fatalf("fixes behind = %v, want 3", up.FixesBehind)
	}
	if up.LastUpgradeAt != now.Add(-7*time.Hour).UTC().Format(time.RFC3339) {
		t.Errorf("last upgrade = %q, want seven hours ago", up.LastUpgradeAt)
	}
	if got.Say.About != autobalance.FlowSayOnTarget {
		t.Fatalf("sentence is about %q, want on target", got.Say.About)
	}
	if !up.Request {
		t.Error("the Request upgrade button may show: no other suggestion, fixes undeployed, last upgrade long enough ago")
	}

	// Inside the minimum interval the button waits.
	s2, _ := flowUpgradeServer(t, nil, 5*time.Hour)
	for i := 0; i < 20; i++ {
		s2.merged.Record(mergedEntry("acme/console", 300+i, now.Add(-5*time.Minute)), now)
	}
	got2 := s2.flowControl(resp, status, nil, now)
	if got2.Upgrade == nil || got2.Upgrade.Request {
		t.Error("five hours after the last upgrade is inside the minimum interval, so the button waits")
	}

	// While an upgrade runs the sentence says so, third in the order, and the
	// button does not compete with it.
	s3, _ := flowUpgradeServer(t, map[string]any{"target": "abc1234567890abcdef1234567890abcdef123456", "attempts": 1, "failed": false}, 7*time.Hour)
	got3 := s3.flowControl(resp, status, nil, now)
	if got3.Say.About != autobalance.FlowSayUpgrade {
		t.Fatalf("sentence is about %q, want the upgrade under way", got3.Say.About)
	}
	if got3.Upgrade == nil || got3.Upgrade.State != flowUpgradeStateUpgrading || got3.Upgrade.Request {
		t.Fatalf("upgrade card = %+v, want a roll under way and no button", got3.Upgrade)
	}
}

// The card measures the running build exactly the way /api/version does
// (#4804's contract): a target whose image is not published yet is a known
// state with no distance to report, so the card says unknown — never behind —
// and never offers the button for an image that cannot be pulled yet.
func TestFlowControlUnbuiltTargetImageIsUnknown(t *testing.T) {
	s, now := flowUpgradeServer(t, nil, 7*time.Hour)
	seedGhcrTag(t, "abc1234", false)
	resp := &StageTrackerResponse{OpenIssues: 2, OpenPRs: 6}
	status := minimalPayload()
	status.Governor.Mode = "BUSY"
	got := s.flowControl(resp, status, nil, now)
	up := got.Upgrade
	if up == nil {
		t.Fatal("the control block carries no upgrade card")
	}
	if up.State != autoUpdateStateUnknown {
		t.Fatalf("state = %q, want unknown while the target image is not published", up.State)
	}
	if up.CommitsBehind != nil {
		t.Errorf("commits behind = %v, want nil (the compare must not run for an unbuilt target)", up.CommitsBehind)
	}
	if up.Request {
		t.Error("the Request upgrade button may not show for a target that cannot be pulled yet")
	}
}

// The card settles the panel's own upgrade request before classifying it —
// the same reconciliation /api/version performs — so a request whose upgrade
// has landed does not pin the card on "upgrading" on a hive where nothing
// polls that endpoint (#28744 review).
func TestFlowControlSettlesLandedManualRequest(t *testing.T) {
	s, now := flowUpgradeServer(t, nil, 7*time.Hour)
	// A request for the commit this hive already runs: it has landed.
	st := dashboardUpgradeState{State: dashboardUpgradeStateStarted, Target: "old11112222", StartedFrom: "old11112222", StartedAt: now.Add(-10 * time.Minute), UpdatedAt: now.Add(-10 * time.Minute)}
	if err := writeDashboardUpgradeState(st); err != nil {
		t.Fatal(err)
	}
	resp := &StageTrackerResponse{OpenIssues: 2, OpenPRs: 6}
	status := minimalPayload()
	status.Governor.Mode = "BUSY"
	got := s.flowControl(resp, status, nil, now)
	up := got.Upgrade
	if up == nil {
		t.Fatal("the control block carries no upgrade card")
	}
	if up.State == flowUpgradeStateUpgrading {
		t.Fatal("the card is pinned on upgrading: a request whose target already runs must be settled as done")
	}
	if up.State != autoUpdateStateBehind || up.CommitsBehind == nil || *up.CommitsBehind != 5 {
		t.Fatalf("state = %q, commits behind = %v, want behind by 5 once the request is settled", up.State, up.CommitsBehind)
	}
	if got.Say.About == autobalance.FlowSayUpgrade {
		t.Errorf("sentence is about %q, want the upgrade no longer said to be under way", got.Say.About)
	}
	settled := readDashboardUpgradeState()
	if settled == nil || settled.State != dashboardUpgradeStateDone {
		t.Fatalf("persisted manual record = %+v, want settled to done", settled)
	}
}

// #28744 review: the card's reading reconciles the manual-upgrade record on
// every board build, so several builds can settle the same outstanding
// request at once (and /api/version reconciles it beside them). The state
// file's write is serialised and atomic — a temp file beside it, renamed over
// it — so a reader between two builds never sees a torn JSON record: that
// would make readDashboardUpgradeState drop a live upgrade request as
// undecodable, and the card would lose the roll it is waiting for.
func TestFlowUpgradeConcurrentReconcilesKeepStateFileWhole(t *testing.T) {
	origState := dashboardUpgradeStatePath
	dir := t.TempDir()
	dashboardUpgradeStatePath = filepath.Join(dir, "dashboard-upgrade-state.json")
	t.Cleanup(func() { dashboardUpgradeStatePath = origState })

	now := time.Now().UTC()
	st := dashboardUpgradeState{State: dashboardUpgradeStateStarted, Target: "abc1234", StartedFrom: "old11112222", StartedAt: now.Add(-time.Minute), UpdatedAt: now.Add(-time.Minute)}
	if err := writeDashboardUpgradeState(st); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_ = writeDashboardUpgradeState(st)
		}()
		go func() {
			defer wg.Done()
			if got := readDashboardUpgradeState(); got == nil {
				t.Error("a concurrent read saw no record: the state file was torn or empty mid-write")
			}
		}()
	}
	wg.Wait()

	if got := readDashboardUpgradeState(); got == nil || got.State != dashboardUpgradeStateStarted {
		t.Fatalf("persisted record = %+v, want the started request intact", got)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Fatalf("temp file %s left behind by the atomic write", e.Name())
		}
	}
}
