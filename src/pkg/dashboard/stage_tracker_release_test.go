package dashboard

import (
	"strings"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#26488: returned pull requests nobody worked on for most of a
// day, while the row said the author's live worker had them.

// buzzsaw#329: returned for a conflict, author online, adoption due, and one
// worker's "nothing to change" that only meant it may not push to the branch.
func TestReturnedConflictingPRIsOfferedAgainAfterTheGrace(t *testing.T) {
	s := noWorkLaneTestServer(t)
	now := time.Date(2026, 12, 23, 4, 20, 0, 0, time.UTC)
	claims := s.clankerLaneClaims()
	claims.now = func() time.Time { return now }
	s.presenceLookup = func(string) (automerge.ContributorPresence, bool) {
		return automerge.ContributorPresence{Registered: true, Online: true, LastSeen: now}, true
	}
	status := listPR(s, ghpkg.PullRequest{Number: 25813, Title: "ci: publish the image after the tests", Author: "kellyaa", HeadSHA: "bbb",
		Labels: []string{"needs-rebase", "stage/072-returned-to-contributor", "author/clanker"}})
	s.stageStore.NoteAdoptionBlocked(stagelabels.Key("hivecommons/hive", 25813), "bbb", stagelabels.AdoptBlockedReleasedToWorkers, now)

	report := func() {
		t.Helper()
		if !claims.recordNoWork("hivecommons/hive", 25813, clankerLaneNoWork{HeadSHA: "bbb", Outcome: clankerLaneOutcomeNoWorkNeeded,
			Reason: "the PR is authored by kellyaa so no farm worker may push to its branch", Seen: &clankerLaneHeadSignals{Conflict: true}}) {
			t.Fatal("record refused")
		}
	}
	withheld := func() bool {
		t.Helper()
		_, held := s.laneNoWorkWithheld(claims, "hivecommons/hive", 25813, "bbb", "", "")
		return held
	}
	row := func() StageTrackerItem {
		t.Helper()
		return trackerItem(t, s.buildStageTracker(status, s.stageStore, now), "pr", 25813)
	}

	report()
	if !withheld() {
		t.Fatal("the report must withhold the head for the grace")
	}
	it := row()
	if it.Adoption == nil || it.Adoption.PoolOffered || it.Adoption.Pill != "no worker on it · offered again in 2h" {
		t.Fatalf("withheld row: adoption = %+v", it.Adoption)
	}
	for _, untrue := range []string{"author-owned", "live on its lane", "nobody else may take it"} {
		if strings.Contains(it.Caption, untrue) || strings.Contains(it.Adoption.Text, untrue) {
			t.Fatalf("row still says %q: caption %q text %q", untrue, it.Caption, it.Adoption.Text)
		}
	}
	if d := it.DecisionNeeded; d != nil && strings.HasPrefix(d.BlockerReason, "adoption:") {
		t.Fatalf("a row that releases itself asks a person: %+v", d)
	}

	now = now.Add(2 * time.Hour)
	if withheld() {
		t.Fatal("a conflicting head was still withheld after the grace")
	}
	if it = row(); it.Adoption == nil || !it.Adoption.PoolOffered || it.Adoption.Pill != stageTrackerReleasedPill || !strings.Contains(it.Caption, "any worker may take it") {
		t.Fatalf("released row: caption %q adoption %+v", it.Caption, it.Adoption)
	}

	// The next worker says the same: the wait doubles, it does not become
	// permanent and it does not repeat every two hours.
	report()
	now = now.Add(3 * time.Hour)
	if !withheld() {
		t.Fatal("the second report must hold for twice the grace")
	}
	now = now.Add(time.Hour)
	if withheld() {
		t.Fatal("the second report held past twice the grace")
	}
}

func TestNoWorkWindowIsCappedAndNeedsOwedWork(t *testing.T) {
	s := noWorkLaneTestServer(t)
	if got := s.noWorkWindow(clankerLaneNoWork{Reports: 50}); got != clankerLaneNoWorkWindowMax {
		t.Fatalf("window = %s, want the cap", got)
	}
	// A green, conflict-free head owes nothing: the report stands.
	listPR(s, ghpkg.PullRequest{Number: 25724, Author: "clubanderson", HeadSHA: "aaa", CIStatus: "success", MergeableState: "clean"})
	if _, owed := s.noWorkReleaseAt("hivecommons/hive", 25724, clankerLaneNoWork{HeadSHA: "aaa", Outcome: clankerLaneOutcomeNoWorkNeeded}); owed {
		t.Fatal("a green head was put back on offer")
	}
}

// An operator's Release to the fix queue outranks either outcome.
func TestOperatorReleaseLiftsTheReport(t *testing.T) {
	for _, outcome := range []string{clankerLaneOutcomeNoWorkNeeded, clankerLaneOutcomeSuperseded} {
		s := noWorkLaneTestServer(t)
		claims := s.clankerLaneClaims()
		if !claims.recordNoWork("hivecommons/hive", 25724, clankerLaneNoWork{HeadSHA: "aaa", Outcome: outcome}) {
			t.Fatal("record refused")
		}
		s.liftNoWorkForRelease("hivecommons/hive", 25724)
		if _, held := s.laneNoWorkWithheld(claims, "hivecommons/hive", 25724, "aaa", "", ""); held {
			t.Fatalf("%s still withholds a pull request the operator released", outcome)
		}
	}
}

// hive#26133: the worker looked while CI ran, and CI then finished red.
func TestReportWrittenWhileCIRanLiftsWhenItFinishesRed(t *testing.T) {
	s := noWorkLaneTestServer(t)
	running := ghpkg.PullRequest{Number: 25724, Author: "clubanderson", HeadSHA: "aaa", CIStatus: "pending", CIChecksRunning: true,
		Labels: []string{"stage/072-returned-to-contributor", "author/clanker"}}
	listPR(s, running)
	if noWork := noWorkRelease(t, s, 25724, map[string]any{"outcome": "no_work_needed", "reason": "no check is red at that head, remaining checks pending"}); noWork["withheld"] != true {
		t.Fatalf("no_work = %v", noWork)
	}
	red := running
	red.CIStatus, red.CIChecksRunning, red.FailingChecks = "failure", false, []string{"coverage", "test"}
	listPR(s, red)
	if _, held := s.laneNoWorkWithheld(s.clankerLaneClaims(), "hivecommons/hive", 25724, "aaa", "", ""); held {
		t.Fatal("a red the worker never saw is still withheld")
	}
}

func TestReturnedRowNamesTheFailedCheckNotTheReview(t *testing.T) {
	s := authorOwnedLaneTestServer(t)
	now := time.Date(2026, 12, 23, 13, 32, 0, 0, time.UTC)
	pushed := time.Date(2026, 12, 22, 19, 12, 6, 0, time.UTC)
	settled, returned := pushed.Add(3*time.Minute), pushed.Add(3*time.Minute+5*time.Second)
	const head = "123f739dfd6cfbfa6f48b1301a10a0b90c7dc0e6"
	it := &StageTrackerItem{
		Repo: "hivecommons/hive", Number: 26133, Kind: "pr", Author: "clubanderson", AuthorKind: authorKindClanker, Head: head,
		Stage: trackerNumberReturned, StageSince: &returned, Reason: "check-failure",
		Caption: "Returned to @clubanderson's clanker — CI failed — old words",
		CIActivity: &StageTrackerActivity{Head: head, State: "unknown", Since: &settled, Blocker: "coverage",
			ChecksPassed: 81, ChecksFailed: 3, ChecksTotal: 84, ChecksFailing: []string{"coverage", "test", "test (rest 1/4)"}},
		ReviewActivity: &StageTrackerActivity{Head: head, State: reviewStateNotStarted, Caption: "Review · not started · hive reviewer next"},
		Rework:         &StageTrackerRework{State: reworkStatePushed, Actor: "clubanderson", Evidence: reworkEvidenceCommit, Head: head, Since: &pushed, Reasked: true},
		Adoption:       &StageTrackerAdoption{Author: "clubanderson", Due: true, BlockedBy: stagelabels.AdoptBlockedReleasedToWorkers, AuthorOnline: true, AuthorClanker: true, Text: "old words"},
	}
	stageTrackerApplyCodeActivity(it, review.DispatchState{}, nil, now)
	stageTrackerApplyRemediation(it, review.DispatchState{}, nil, "scanner", now)
	if ca := it.CodeActivity; ca.Caption != "CI failed: coverage · fix owed by clubanderson's worker" || it.DisplayColumn != trackerNumberPRInProgress {
		t.Fatalf("caption %q column %d, want the failed check in the PR column", ca.Caption, it.DisplayColumn)
	}
	stageTrackerApplyReworkOwedBy(it)
	s.stageTrackerApplyRelease(it, "hivecommons/hive", now)
	if it.CodeActivity.Caption != "CI failed: coverage · any worker may take it" || it.Adoption.Pill != stageTrackerReleasedPill || !strings.Contains(it.Caption, "released") {
		t.Fatalf("released: activity %q pill %q caption %q", it.CodeActivity.Caption, it.Adoption.Pill, it.Caption)
	}

	// Checks still running on that push: it is not spent.
	it.CIActivity.ChecksTotal, it.CIActivity.ChecksPending = 85, []string{"lint"}
	stageTrackerApplyCodeActivity(it, review.DispatchState{}, nil, now)
	stageTrackerApplyRemediation(it, review.DispatchState{}, nil, "scanner", now)
	if got := it.CodeActivity.Caption; got != "Fix pushed 123f739 · CI pending" {
		t.Fatalf("unfinished CI: caption %q", got)
	}
}

// The CI-failed wording is not only for a row a worker's report released: a
// pool-offered row on the nudge clock (no adoption block) carries the same
// released pill, so its PR column must not still say the fix is owed to the
// worker whose push failed.
func TestPoolOfferedRowNamesTheFailedCheckWhateverOfferedIt(t *testing.T) {
	s := authorOwnedLaneTestServer(t)
	now := time.Date(2026, 12, 23, 13, 32, 0, 0, time.UTC)
	pushed := time.Date(2026, 12, 22, 19, 12, 6, 0, time.UTC)
	settled := pushed.Add(3 * time.Minute)
	returned := pushed.Add(3*time.Minute + 5*time.Second)
	const head = "123f739dfd6cfbfa6f48b1301a10a0b90c7dc0e6"
	it := &StageTrackerItem{
		Repo: "hivecommons/hive", Number: 26133, Kind: "pr", Author: "clubanderson", AuthorKind: authorKindClanker, Head: head,
		Stage: trackerNumberReturned, StageSince: &returned, Reason: "check-failure",
		Caption: "Returned to @clubanderson's clanker — CI failed — old words",
		CIActivity: &StageTrackerActivity{Head: head, State: "unknown", Since: &settled, Blocker: "coverage",
			ChecksPassed: 81, ChecksFailed: 3, ChecksTotal: 84, ChecksFailing: []string{"coverage", "test", "test (rest 1/4)"}},
		ReviewActivity: &StageTrackerActivity{Head: head, State: reviewStateNotStarted, Caption: "Review · not started · hive reviewer next"},
		Rework:         &StageTrackerRework{State: reworkStatePushed, Actor: "clubanderson", Evidence: reworkEvidenceCommit, Head: head, Since: &pushed, Reasked: true},
		Adoption:       &StageTrackerAdoption{Author: "clubanderson", Due: true, AuthorOnline: true, AuthorClanker: true, PoolOffered: true, Text: "old words"},
	}
	stageTrackerApplyCodeActivity(it, review.DispatchState{}, nil, now)
	stageTrackerApplyRemediation(it, review.DispatchState{}, nil, "scanner", now)
	if ca := it.CodeActivity; ca.Caption != "CI failed: coverage · fix owed by clubanderson's worker" {
		t.Fatalf("caption %q, want the failed check owed to the pusher first", ca.Caption)
	}
	s.stageTrackerApplyRelease(it, "hivecommons/hive", now)
	if it.CodeActivity.Caption != "CI failed: coverage · any worker may take it" || it.Adoption.Pill != stageTrackerReleasedPill {
		t.Fatalf("offered: activity %q pill %q, want the released pill and the takeable caption together", it.CodeActivity.Caption, it.Adoption.Pill)
	}
}

// A base whose protection names no check is not "unknown".
func TestCIActivityNamesABaseWithNoRequiredChecks(t *testing.T) {
	now := time.Date(2026, 12, 23, 13, 32, 0, 0, time.UTC)
	got := stageTrackerCIActivity(ghpkg.PullRequest{HeadSHA: "head", CIActivity: &ghpkg.PRCIActivity{Head: "head", Source: "github-check-runs", RequiredKnown: true, RequiredSource: "branch",
		Checks: []ghpkg.PRActivityCheck{{Name: "coverage", State: "completed", Conclusion: "failure", Head: "head"}}}}, now)
	if strings.Contains(got.Caption, "required set unknown") || !strings.Contains(got.Caption, "no required checks") {
		t.Fatalf("caption = %q", got.Caption)
	}
}

func TestDeferralEndsAndSaysWhenItsSuccessorIsNotMoving(t *testing.T) {
	now := time.Date(2026, 12, 23, 13, 25, 0, 0, time.UTC)
	const window = 2 * time.Hour
	deferral := func(age time.Duration) *StageTrackerDeferral {
		since := now.Add(-age)
		return &StageTrackerDeferral{Actor: "scanner", Since: &since, Head: "14ecafd", Reason: "Deferring to the next cycle.", Successors: []string{"#286"}}
	}
	moved := func(age time.Duration) map[string]time.Time {
		return map[string]time.Time{"hivecommons/buzzsaw#286": now.Add(-age)}
	}
	for _, tc := range []struct {
		name   string
		d      *StageTrackerDeferral
		moved  map[string]time.Time
		stands bool
		note   string
	}{
		{"fresh", deferral(time.Hour), moved(time.Minute), true, ""},
		{"fresh, successor stuck", deferral(time.Hour), moved(9 * time.Hour), true, "#286 has not moved for 9h"},
		{"nine hours old", deferral(9 * time.Hour), moved(20 * time.Hour), false, "the deferral by scanner ended after 2h; #286 has not moved for 20h"},
		{"nine hours old, successor moving", deferral(9 * time.Hour), moved(time.Minute), false, "the deferral by scanner ended after 2h (it waited on #286)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, note := stageTrackerReviewDeferral(tc.d, "hivecommons/buzzsaw", tc.moved, window, now)
			if (got != nil) != tc.stands || note != tc.note {
				t.Fatalf("stands=%v note=%q, want %v %q", got != nil, note, tc.stands, tc.note)
			}
		})
	}
	incident := deferral(9 * time.Hour)
	incident.Incident = 17463
	closable := deferral(9 * time.Hour)
	closable.CloseOK = true
	for _, d := range []*StageTrackerDeferral{incident, closable} {
		if got, note := stageTrackerReviewDeferral(d, "hivecommons/buzzsaw", nil, window, now); got == nil || note != "" {
			t.Fatalf("a deferral with its own end was expired: %+v %q", d, note)
		}
	}
}
