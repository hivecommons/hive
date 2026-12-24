package dashboard

import (
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#25460 (and the operator's 2026-12-21 report: #25820,
// #25866, #25896, #25842, #25815): an item the role-work lane or the worker
// presence registry reports holding was still drawn as waiting on its
// author, and the row offered "Adopt now" over a live worker. One rule fixes
// all three row elements together:
//
//  1. the chevron/state word is Remediating;
//  2. no author-owned / waiting chip or caption survives;
//  3. no takeover affordance (adopt / adopt-now) is offered.
//
// A row with no live holder keeps the author-owned wording, and an expired
// presence or released claim reverts all three together.

// liveHolderFixture builds a server whose one PR is at stage with a clanker
// author, and returns it with the store and status. adoptBlocked reproduces
// the "author-owned" 072 shape; holder installs the live evidence.
func liveHolderFixture(t *testing.T, now time.Time, number, stage int, adoptBlocked bool, holder func(*Server)) (*Server, *stagelabels.Store, *StatusPayload) {
	t.Helper()
	return liveHolderFixtureBy(t, now, liveHolderFixtureAuthor, number, stage, adoptBlocked, holder)
}

// liveHolderFixtureAuthor is the fixture PR's default author: the same login
// the holders below work under, as in the rows #25460 measured.
const liveHolderFixtureAuthor = "clubanderson"

// liveHolderFixtureBy is liveHolderFixture with the PR's author named, so a
// row can be held by a worker under a different login than its author
// (hivecommons/hive#25986).
func liveHolderFixtureBy(t *testing.T, now time.Time, author string, number, stage int, adoptBlocked bool, holder func(*Server)) (*Server, *stagelabels.Store, *StatusPayload) {
	t.Helper()
	return liveHolderFixtureAuthored(t, now, author, "author/clanker", number, stage, adoptBlocked, holder)
}

// liveHolderFixtureAuthored is liveHolderFixtureBy with the PR's author
// label named too, so a row can be human-authored (author/human) while a
// clanker holder works it — the shape the #25989 review asked about, where
// the row keeps its Needs-human count and its human ask must keep its
// owner. extraLabels ride the PR (e.g. "needs-human" to pin the ask on the
// row whatever its CI activity says).
func liveHolderFixtureAuthored(t *testing.T, now time.Time, author, authorLabel string, number, stage int, adoptBlocked bool, holder func(*Server), extraLabels ...string) (*Server, *stagelabels.Store, *StatusPayload) {
	t.Helper()
	s := newTestServer()
	clock := now
	store := stagelabels.NewStore("", func() time.Time { return clock })
	s.stageStore = store
	s.presenceLookup = offlinePresence(now.Add(-40 * time.Hour))
	s.deps = &Dependencies{Config: &config.Config{}}
	s.deps.Config.Governor.Labels.Stage.Adoption.MaintainerPolicy = config.AdoptionMaintainerPolicyAdopt
	key := stagelabels.Key("hivecommons/hive", number)
	clock = now.Add(-26 * time.Hour)
	reason := "reviewer-verdict:changes_requested"
	if stage == trackerNumberFixing {
		reason = "check-failing:ratchet"
	}
	store.Observe(key, stageByNumber(stage), reason)
	clock = now.Add(-25 * time.Hour)
	store.MarkNudged(key, "feed", 1, false, clock)
	if adoptBlocked {
		store.NoteAdoptionBlocked(key, "feed", stagelabels.AdoptBlockedAuthorPerson, now.Add(-24*time.Hour))
	}
	clock = now
	status := minimalPayload()
	status.HiveID = "hive"
	labels := append([]string{stageByNumber(stage).Label(), authorLabel, "role/contributor"}, extraLabels...)
	status.Repos = []FrontendRepo{{
		Name: "hive", Full: "hivecommons/hive",
		OpenPrs: []any{FrontendPR{PullRequest: github.PullRequest{
			Number: number, Title: "Reclassify work", Author: author, HeadSHA: "feed",
			Labels: labels,
		}}},
	}}
	s.UpdateStatus(status)
	if holder != nil {
		holder(s)
	}
	return s, store, status
}

func claimScannerHolder(repo string, number int) func(*Server) {
	return func(s *Server) {
		store := s.clankerLaneClaims()
		if _, _, blocked := store.Claim("scanner", repo, number, clankerLaneSourceFixCI, "clubanderson#clanker-scanner-farm-t7vmj"); blocked != nil {
			panic("scanner claim blocked")
		}
	}
}

func announceScannerHolder(repo string, number int, ttl time.Duration) func(*Server) {
	return func(s *Server) {
		s.workerPresence().Announce("clubanderson", "scanner", "clanker-scanner-farm-t7vmj",
			[]externalWorkerPresenceItem{{Repo: repo, Number: number, Kind: "fix-pr", State: "working"}}, true, ttl)
	}
}

func announceReviewerHolder(repo string, number int, ttl time.Duration) func(*Server) {
	return func(s *Server) {
		s.workerPresence().Announce("clubanderson", "reviewer", "clanker-review-farm-9x2kp",
			[]externalWorkerPresenceItem{{Repo: repo, Number: number, Kind: "review", State: "working"}}, true, ttl)
	}
}

// forbiddenHeldRowWords are the author-owned / waiting variants the row must
// not carry while it is being worked. "Waiting for" is legitimate on an
// unauthorized row, so it is checked only on this fixture's fields.
var forbiddenHeldRowWords = []string{"Waiting for", "Deferred", "author-owned", "waiting on"}

func assertRemediatingRow(t *testing.T, it StageTrackerItem) {
	t.Helper()
	if it.LiveHolder == nil {
		t.Fatalf("#%d: no live_holder on a held row", it.Number)
	}
	if it.Caption != stageTrackerRemediatingWord {
		t.Fatalf("#%d: caption = %q, want %q", it.Number, it.Caption, stageTrackerRemediatingWord)
	}
	if it.CodeActivity == nil || it.CodeActivity.State != codeStateRemediating || it.CodeActivity.Caption != stageTrackerRemediatingWord {
		t.Fatalf("#%d: code activity = %+v, want remediating", it.Number, it.CodeActivity)
	}
	for _, word := range forbiddenHeldRowWords {
		if strings.Contains(it.Caption, word) || strings.Contains(it.CodeActivity.Caption, word) || strings.Contains(it.CodeActivity.Detail, word) {
			t.Fatalf("#%d: held row still carries %q: caption=%q code=%+v", it.Number, word, it.Caption, it.CodeActivity)
		}
	}
	if it.Presence != nil {
		t.Fatalf("#%d: held row still carries a presence wait: %+v", it.Number, it.Presence)
	}
	if it.Adoption != nil || it.Takeover != nil || it.Adoptable || it.AdoptionQueued {
		t.Fatalf("#%d: held row still offers a takeover: adoption=%+v takeover=%+v adoptable=%v queued=%v",
			it.Number, it.Adoption, it.Takeover, it.Adoptable, it.AdoptionQueued)
	}
	if it.DecisionNeeded != nil {
		for _, opt := range it.DecisionNeeded.Options {
			if opt.Action == decisionActionAdopt || opt.Action == decisionActionAdoptNow {
				t.Fatalf("#%d: held row still offers %s in its decision park", it.Number, opt.Action)
			}
		}
	}
	if it.Deferral != nil {
		t.Fatalf("#%d: held row still carries a deferral", it.Number)
	}
}

// The exact measured shapes: 072 and 070 rows, claimed by a scanner or held
// by a scanner/reviewer presence heartbeat. Every one renders all three
// properties, so a future change cannot fix the chevron and silently leave
// the chip or the pill behind.
func TestStageTrackerLiveHolderReadsRemediatingNotAuthorOwned(t *testing.T) {
	now := time.Date(2026, 12, 21, 15, 0, 0, 0, time.UTC)
	cases := []struct {
		name   string
		number int
		stage  int
		holder func(*Server)
	}{
		{"25460 072 role-work scanner claim", 25460, trackerNumberReturned, claimScannerHolder("hivecommons/hive", 25460)},
		{"25820 070 worker-presence scanner", 25820, trackerNumberFixing, announceScannerHolder("hivecommons/hive", 25820, time.Hour)},
		{"25866 072 worker-presence scanner", 25866, trackerNumberReturned, announceScannerHolder("hivecommons/hive", 25866, time.Hour)},
		{"25896 072 reviewer presence", 25896, trackerNumberReturned, announceReviewerHolder("hivecommons/hive", 25896, time.Hour)},
		{"25842 070 role-work scanner claim", 25842, trackerNumberFixing, claimScannerHolder("hivecommons/hive", 25842)},
		{"25815 072 role-work scanner claim", 25815, trackerNumberReturned, claimScannerHolder("hivecommons/hive", 25815)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, store, status := liveHolderFixture(t, now, tc.number, tc.stage, tc.stage == trackerNumberReturned, tc.holder)
			it := trackerItem(t, s.buildStageTracker(status, store, now), "pr", tc.number)
			assertRemediatingRow(t, it)
			if it.LiveHolder.Role == "" {
				t.Fatalf("#%d: live holder does not name its role: %+v", tc.number, it.LiveHolder)
			}
			if it.LiveHolder.Source == "" {
				t.Fatalf("#%d: live holder does not name its evidence: %+v", tc.number, it.LiveHolder)
			}
		})
	}
}

// Negative: no live holder at all keeps the author-owned / waiting wording.
func TestStageTrackerNoLiveHolderKeepsAuthorOwnedWording(t *testing.T) {
	now := time.Date(2026, 12, 21, 15, 0, 0, 0, time.UTC)
	s, store, status := liveHolderFixture(t, now, 25460, trackerNumberReturned, true, nil)
	it := trackerItem(t, s.buildStageTracker(status, store, now), "pr", 25460)
	if it.LiveHolder != nil {
		t.Fatalf("live_holder on a row nobody holds: %+v", it.LiveHolder)
	}
	if it.Adoption == nil || it.Adoption.BlockedBy != stagelabels.AdoptBlockedAuthorPerson {
		t.Fatalf("author-owned adoption line lost: %+v", it.Adoption)
	}
	if !strings.Contains(it.Caption, "waiting on @clubanderson to push") {
		t.Fatalf("caption = %q, want the waiting wording", it.Caption)
	}
	if it.CodeActivity == nil || strings.HasPrefix(it.CodeActivity.Caption, stageTrackerRemediatingWord) {
		t.Fatalf("unheld 072 row reads remediating: %+v", it.CodeActivity)
	}
}

// Negative: the holder's presence expires (and no claim remains), so all
// three properties revert together: no live holder, the author-owned
// adoption line returns, and the chevron is no longer Remediating.
func TestStageTrackerExpiredHolderFallsBackToWaiting(t *testing.T) {
	now := time.Date(2026, 12, 21, 15, 0, 0, 0, time.UTC)
	// The presence store's clock is the test seam (the same one
	// clanker_role_lanes_test.go drives): the holder announces under it and
	// the test then moves it past the lease, so the record is pruned on
	// read — deterministically, with no wall-clock sleep (TestSleepRatchet).
	presenceClock := now
	expiredHolder := func(s *Server) {
		st := s.workerPresence()
		st.now = func() time.Time { return presenceClock }
		st.Announce("clubanderson", "scanner", "clanker-scanner-farm-t7vmj",
			[]externalWorkerPresenceItem{{Repo: "hivecommons/hive", Number: 25866, Kind: "fix-pr", State: "working"}}, true, time.Hour)
		presenceClock = now.Add(2 * time.Hour)
	}
	s, store, status := liveHolderFixture(t, now, 25866, trackerNumberReturned, true, expiredHolder)
	it := trackerItem(t, s.buildStageTracker(status, store, now), "pr", 25866)
	if it.LiveHolder != nil {
		t.Fatalf("expired presence still reads as a live holder: %+v", it.LiveHolder)
	}
	if it.Adoption == nil {
		t.Fatal("author-owned adoption line did not return after the presence expired")
	}
	if strings.HasPrefix(it.CodeActivity.Caption, stageTrackerRemediatingWord) {
		t.Fatalf("expired holder still reads Remediating: %+v", it.CodeActivity)
	}
}

// The pass itself clears the exact 070 "Deferred" + "Adopt now" shape the
// operator reported, and leaves an unheld row untouched.
func TestStageTrackerLiveHolderPassClearsDeferredAndTakeover(t *testing.T) {
	now := time.Date(2026, 12, 21, 15, 0, 0, 0, time.UTC)
	s := newTestServer()
	held := StageTrackerItem{
		Kind: "pr", Repo: "hivecommons/hive", Number: 25820, Stage: trackerNumberFixing, Head: "abc1234",
		Caption:   prProgressDeferredWord + " · by scanner",
		Deferral:  &StageTrackerDeferral{Head: "abc1234"},
		Adoption:  &StageTrackerAdoption{Author: "clubanderson", Due: true, Action: decisionActionAdopt},
		Takeover:  &StageTrackerTakeover{AdoptNow: true},
		Adoptable: true,
		DecisionNeeded: &StageTrackerDecision{
			Question: "take it over?",
			Options: []StageTrackerDecisionOption{
				{Action: decisionActionAdoptNow, Label: "Adopt now", Enabled: true},
				{Action: decisionActionHold, Label: "Hold", Enabled: true},
			},
		},
	}
	unheld := held
	unheld.Number = 25999
	unheld.Caption = prProgressDeferredWord + " · by scanner"
	unheld.Adoption = nil
	s.workerPresence().Announce("clubanderson", "scanner", "t7vmj",
		[]externalWorkerPresenceItem{{Repo: "hivecommons/hive", Number: 25820, Kind: "fix-pr", State: "working"}}, true, time.Hour)
	items := []StageTrackerItem{held, unheld}
	s.stageTrackerApplyLiveHolderPresentation(items, nil, now)
	assertRemediatingRow(t, items[0])
	if items[0].DecisionNeeded == nil || len(items[0].DecisionNeeded.Options) != 1 || items[0].DecisionNeeded.Options[0].Action != decisionActionHold {
		t.Fatalf("non-adopt decision options should survive: %+v", items[0].DecisionNeeded)
	}
	if items[1].LiveHolder != nil || items[1].Caption != unheld.Caption || items[1].Deferral == nil {
		t.Fatalf("unheld row was changed: %+v", items[1])
	}
}

// TestStageTrackerLiveHolderJS runs the render proof under node: the
// chevron, the adoption chip and the Adopt-now predicate are asserted
// together for every measured row shape, and the no-holder / expired-holder
// payloads keep the truthful waiting wording.
func TestStageTrackerLiveHolderJS(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable")
	}
	if out, err := exec.Command(node, "--test", "stage_tracker_live_holder.test.js").CombinedOutput(); err != nil {
		t.Fatalf("live-holder JavaScript: %v\n%s", err, out)
	}
}

// The live-holder pass clears the payload's AdoptionQueued on a held row, but
// the stall-fallback sweep (which writes to GitHub) must still see the queued
// adoption and skip the row: otherwise a spent stall budget would re-queue
// adoption or reroute the fix over the live worker (review of #25903).
func TestStallFallbackSkipsHeldRowWithQueuedAdoption(t *testing.T) {
	now := time.Date(2026, 12, 21, 15, 0, 0, 0, time.UTC)
	s, store, status := liveHolderFixture(t, now, 25460, trackerNumberReturned, false, claimScannerHolder("hivecommons/hive", 25460))
	key := stagelabels.Key("hivecommons/hive", 25460)
	store.NoteAdoptionForced(key, "operator", now)
	it := trackerItem(t, s.buildStageTracker(status, store, now), "pr", 25460)
	if it.LiveHolder == nil {
		t.Fatal("fixture row is not held")
	}
	rec, ok := store.Get(key)
	if !ok {
		t.Fatal("no stage record for the fixture row")
	}
	if !stallFallbackAdoptionQueued(it, rec) {
		t.Fatalf("held row with a forced adoption is not skipped by the stall sweep (payload adoption_queued=%v)", it.AdoptionQueued)
	}
	if stallFallbackAdoptionQueued(StageTrackerItem{}, stagelabels.Record{}) {
		t.Fatal("a row with no queued adoption is skipped")
	}
}

// holderFor normalizes the repo it is asked for, the way the claim and roster
// reads do, so a mixed-case repo still finds the heartbeat.
func TestWorkerPresenceHolderForNormalizesRepo(t *testing.T) {
	s := newTestServer()
	s.workerPresence().Announce("clubanderson", "scanner", "t7vmj",
		[]externalWorkerPresenceItem{{Repo: "hivecommons/hive", Number: 25820, Kind: "fix-pr", State: "working"}}, true, time.Hour)
	if _, _, ok := s.workerPresence().holderFor("HiveCommons/Hive", 25820); !ok {
		t.Fatal("holderFor missed the heartbeat for a mixed-case repo")
	}
}
