package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

func TestSimpleBaseRedSays(t *testing.T) {
	for _, tc := range []struct {
		report string
		says   bool
		ref    string
	}{
		{"all five failing checks fail on v6 too, tracked in #27293; nothing in this diff can change them", true, "#27293"},
		{"the untagged-control ratchet also fails on `v6` (hivecommons/hive#27293)", true, "hivecommons/hive#27293"},
		{"Base-inherited: the identical assertion is red on the default branch", true, ""},
		{"runtime-tests is broken on the base branch itself", true, ""},
		{"the base branch is red", true, ""},
		{"v6 is failing: same test, same step", true, ""},
		{"the same check fails on the base branch", true, ""},
		{"the ratchet fails on the Default branch too", true, ""},
		{"the same assertion is red on `V6`", true, ""},
		{"fails on v6-only code paths too", false, ""},
		{"the ratchet is red on v6-based setups too", false, ""},
		{"fails on notv6 either", false, ""},
		{"nothing to change: the review notes are answered in #27290", false, ""},
		{"the check passes on v6, so the failure is this diff's", false, ""},
		{"it fails only on this head", false, ""},
		{"", false, ""},
	} {
		says, ref := simpleBaseRedSays(tc.report, "v6")
		if says != tc.says || ref != tc.ref {
			t.Errorf("simpleBaseRedSays(%q) = %v %q, want %v %q", tc.report, says, ref, tc.says, tc.ref)
		}
	}
}

func TestBaseRedCovers(t *testing.T) {
	base := []string{"runtime-tests", "test (dashboard 5/7)", "coverage"}
	for _, tc := range []struct {
		failing []string
		want    bool
	}{
		{[]string{"runtime-tests"}, true},
		{[]string{"Runtime-Tests", "coverage"}, true},
		{[]string{"runtime-tests", "golangci-lint"}, false},
		{nil, false},
	} {
		if got := baseRedCovers(tc.failing, base); got != tc.want {
			t.Errorf("baseRedCovers(%v) = %v, want %v", tc.failing, got, tc.want)
		}
	}
}

// baseRedPR is hivecommons/hive#27285 as the lane saw it: returned for red
// checks that fail on v6 too.
func baseRedPR(edit func(*StageTrackerItem)) StageTrackerItem {
	it := StageTrackerItem{Kind: "pr", Repo: "myorg/repo1", Number: 7, Head: "abc123", BaseRef: "v6",
		Stage: stagelabels.ReturnedToContributor.Number(), Reason: "check-failing:runtime-tests",
		CIActivity: &StageTrackerActivity{Head: "abc123", State: "failing", ChecksTotal: 90, ChecksPassed: 88, ChecksFailed: 2, ChecksFailing: []string{"runtime-tests", "test (dashboard 5/7)"}}}
	if edit != nil {
		edit(&it)
	}
	return it
}

func TestSimpleBaseRedWait(t *testing.T) {
	now := time.Now()
	baseRed := []string{"runtime-tests", "test (dashboard 5/7)", "coverage"}
	const says = "all failing checks fail on v6 too (#27293)"
	for _, tc := range []struct {
		name     string
		edit     func(*StageTrackerItem)
		baseRed  []string
		report   string
		reported time.Duration
		want     string
	}{
		{name: "every failing check is red on the base", baseRed: baseRed,
			want: "Waiting for v6 to be green again: runtime-tests, test (dashboard 5/7) fail there too. The hive updates this pull request when they pass there again."},
		{name: "the stage engine recorded the base's red", edit: func(it *StageTrackerItem) {
			it.Stage, it.Reason = stagelabels.ReviewPending.Number(), "base-branch-red:runtime-tests"
		}, want: "Waiting for v6 to be green again: runtime-tests fail there too. The hive updates this pull request when they pass there again."},
		{name: "a worker says so and names the issue", report: says, reported: time.Hour,
			want: "Waiting for v6 to be green again: a worker says the failing checks fail there too (#27293). The hive updates this pull request when they pass there again."},
		{name: "a worker's word runs out", report: says, reported: simpleBaseRedWorkerWait + time.Minute},
		{name: "one failing check is the pull request's own", baseRed: []string{"runtime-tests"}},
		{name: "the base's red set is empty and nobody said anything"},
		{name: "a worker reported something else", report: "the review notes are answered", reported: time.Hour},
		{name: "a conflict is a worker's job whatever the base does", baseRed: baseRed, edit: func(it *StageTrackerItem) { it.Modifiers = []string{modNeedsRebase} }},
		{name: "so is a change request", baseRed: baseRed, edit: func(it *StageTrackerItem) {
			it.ReviewActivity = &StageTrackerActivity{Head: "abc123", State: "changes_requested"}
		}},
		{name: "a green head waits for nothing", baseRed: baseRed, edit: func(it *StageTrackerItem) {
			it.Reason, it.CIActivity = "", &StageTrackerActivity{Head: "abc123", State: "passing", ChecksTotal: 90, ChecksPassed: 90}
		}},
		{name: "an issue", baseRed: baseRed, edit: func(it *StageTrackerItem) { it.Kind = "issue" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			at := time.Time{}
			if tc.report != "" {
				at = now.Add(-tc.reported)
			}
			got := simpleBaseRedWait(baseRedPR(tc.edit), tc.baseRed, tc.report, at, now)
			if got != tc.want {
				t.Fatalf("wait = %q, want %q", got, tc.want)
			}
			if strings.ContainsAny(got, "@\u2014\u2013") {
				t.Fatalf("wait = %q carries a mention or a long dash", got)
			}
		})
	}
}

// hivecommons/hive#27285: workers said the red was v6's, and the row asked the
// owner "Send it back, adopt it, or close it?". With the same report the head
// is now offered to nobody, the owner is not asked, and the row says what it
// waits for. A new head is offered again.
func TestAPullRequestRedOnItsBaseWaitsForTheBase(t *testing.T) {
	s := stallFallbackServer(t, &stallFallbackGH{})
	simpleMode(s, true)
	it, claims := baseRedPR(nil), s.clankerLaneClaims()
	if v := s.simpleReworkLaneVerdict(it, claims); !v.admitted {
		t.Fatalf("before any report = %+v, want on offer", v)
	}
	rec := clankerLaneNoWork{HeadSHA: it.Head, Outcome: clankerLaneOutcomeNoWorkNeeded, At: time.Now(),
		Reason: "all five failing checks trace to the untagged-control ratchet, which fails on v6 too (#27293); this diff changes no dashboard file"}
	if !claims.recordNoWork(it.Repo, it.Number, rec) {
		t.Fatal("not recorded")
	}
	v := s.simpleReworkLaneVerdict(it, claims)
	if v.admitted || v.withheldReason != fixingWithheldBaseRed || !strings.Contains(v.detail, "Waiting for v6 to be green again") || !strings.Contains(v.detail, "#27293") {
		t.Fatalf("after the report = %+v, want withheld for the base, naming #27293", v)
	}
	items := []StageTrackerItem{it}
	s.stageTrackerApplyWorkerFindings(items, time.Now())
	if items[0].workerFinding != "" || items[0].DecisionNeeded != nil {
		t.Fatalf("the owner is asked: finding %q decision %+v", items[0].workerFinding, items[0].DecisionNeeded)
	}
	resp := StageTrackerResponse{Items: items}
	s.stageTrackerApplyConsistency(&resp)
	row := resp.Items[0].Simple
	if row.NeedsDecision || row.Stage != simpleStagePR || row.Marker != simpleMarkerBlocked || row.Fact != simpleFactBlocked || !strings.HasPrefix(row.Why, "Waiting for v6 to be green again") {
		t.Fatalf("row = %+v, want PR in progress, blocked, waiting for v6", *row)
	}
	consistencyInvariants(t, "base red", resp.Items[0])
	if resp.WaitingOnHuman.Count != 0 {
		t.Fatalf("waiting on a person: %+v", resp.WaitingOnHuman.Items)
	}

	// The sweep that asks the owner after spent turns leaves it alone too.
	fake := &stallFallbackGH{}
	s2 := stallFallbackServer(t, fake)
	simpleMode(s2, true)
	s2.stageStore = stagelabels.NewStore("", nil)
	s2.clankerLaneClaims().recordNoWork(it.Repo, it.Number, rec)
	if s2.simpleParkUnmoved(t.Context(), it, s2.stageStore, time.Now()) || len(fake.record()) != 0 {
		t.Fatalf("the hive asked the owner about a head that waits for its base: %v", fake.record())
	}

	moved := it
	moved.Head, moved.CIActivity = "def456", &StageTrackerActivity{Head: "def456", State: "failing", ChecksTotal: 90, ChecksFailed: 1, ChecksFailing: []string{"unit"}}
	if v := s.simpleReworkLaneVerdict(moved, claims); !v.admitted {
		t.Fatalf("a new head = %+v, want on offer", v)
	}

	// Without the worker's sentence the same report asks, as before.
	s3 := stallFallbackServer(t, &stallFallbackGH{})
	simpleMode(s3, true)
	plain := rec
	plain.Reason = "nothing in this diff explains the failure"
	s3.clankerLaneClaims().recordNoWork(it.Repo, it.Number, plain)
	if v := s3.simpleReworkLaneVerdict(it, s3.clankerLaneClaims()); v.withheldReason != completionVerdictNeedsDecision {
		t.Fatalf("an ordinary report = %+v, want the owner asked", v)
	}
}

// The base going red under a live holder is the #27293 scenario itself: the
// holder is remediating the row, so the wait for the base is not put on it —
// a row that reads both remediating and blocked asks two things at once. Once
// nobody holds the head, the same report waits for the base as above.
func TestTheBaseRedWaitIsNotPutOnALiveHeldPullRequest(t *testing.T) {
	s := stallFallbackServer(t, &stallFallbackGH{})
	simpleMode(s, true)
	it, claims := baseRedPR(nil), s.clankerLaneClaims()
	rec := clankerLaneNoWork{HeadSHA: it.Head, Outcome: clankerLaneOutcomeNoWorkNeeded, At: time.Now(),
		Reason: "all five failing checks trace to the untagged-control ratchet, which fails on v6 too (#27293); this diff changes no dashboard file"}
	if !claims.recordNoWork(it.Repo, it.Number, rec) {
		t.Fatal("not recorded")
	}
	if v := s.simpleReworkLaneVerdict(it, claims); v.withheldReason != fixingWithheldBaseRed {
		t.Fatalf("verdict = %+v, want withheld for the base", v)
	}
	// The live-holder pass runs before this one and names the holder on the
	// row; the wait must not override it.
	held := it
	held.LiveHolder = &StageTrackerLiveHolder{Login: "clubanderson", Role: "scanner", Source: stageTrackerLiveHolderClaimSource}
	items := []StageTrackerItem{held}
	s.stageTrackerApplyWorkerFindings(items, time.Now())
	if items[0].baseRedWait != "" {
		t.Fatalf("a live-held row waits for the base: %q", items[0].baseRedWait)
	}
	resp := StageTrackerResponse{Items: items}
	s.stageTrackerApplyConsistency(&resp)
	if row := resp.Items[0].Simple; row.Marker == simpleMarkerBlocked || strings.HasPrefix(row.Why, "Waiting for v6") {
		t.Fatalf("a live-held row says it waits for the base: %+v", *row)
	}
	consistencyInvariants(t, "base red, held", resp.Items[0])

	// The holder gone, the same head waits for the base.
	items = []StageTrackerItem{it}
	s.stageTrackerApplyWorkerFindings(items, time.Now())
	if items[0].baseRedWait == "" {
		t.Fatal("an unheld row does not wait for the base")
	}
}
