package stagelabels

import (
	"slices"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/authorkind"
)

// derivedStages is RFC #25721 invariant 3's closed derived/marker set:
// 030-pr-in-progress, 040-covered-by-pr, 060-reviewed, 095-pre-merge-soak
// and 100-merge-queue. Their presence is a fact computed from other data
// (a claim marker's pr_started, an open covering PR, a verdict on the head,
// a soak clock, lane admission), so nothing may rest in one as a decision
// point: no ask names one as the waited-on party, and no ask surface (an
// entry comment, decision actions, an author push wait) attaches to one.
// The RFC answers its own open question by pinning this list in tests
// rather than adding a Derived column to Table; editing this list is
// editing the contract.
var derivedStages = []Stage{PRInProgress, CoveredByPR, Reviewed, PreMergeSoak, MergeQueue}

// routeHumanOutputs is every stage RouteHuman may return: the review-side
// states, the three author-return stages, the PR park and the human merge
// hand-off. The derived set's only member here is 060-reviewed, and a
// reviewed route is a wait (checks, soak), never an ask.
var routeHumanOutputs = []Stage{ReviewPending, Reviewed, Fixing, NeedsAuthor, ReturnedToContributor, NeedsDecision, ReadyForHumanMerge}

func isDerived(s Stage) bool { return slices.Contains(derivedStages, s) }

// TestDerivedSetIsTheRFCsClosedList pins the derived set against the Table:
// exactly the five labels the RFC names, each a real row, none of them a
// human park or an author-return stage. A stage moved into or out of the
// derived class is a contract change that must edit this list.
func TestDerivedSetIsTheRFCsClosedList(t *testing.T) {
	wantNumbers := map[Stage]int{PRInProgress: 30, CoveredByPR: 40, Reviewed: 60, PreMergeSoak: 95, MergeQueue: 100}
	if len(derivedStages) != len(wantNumbers) {
		t.Fatalf("derived set has %d stages, want %d", len(derivedStages), len(wantNumbers))
	}
	for s, n := range wantNumbers {
		if !isDerived(s) {
			t.Errorf("%s is not in the derived set", s.Label())
		}
		if !s.Known() || s.Number() != n {
			t.Errorf("derived stage %v = number %d, want %d and a Table row", s, s.Number(), n)
		}
	}
	// The derived set is disjoint from the stages that park an item on a
	// person or return it to its author: those are decision points, the
	// exact thing a derived label must never become.
	for _, s := range []Stage{TriageNeeded, PossiblyExisting, IssueNeedsDecision, NeedsDecision, ReadyForHumanMerge, Fixing, NeedsAuthor, ReturnedToContributor} {
		if isDerived(s) {
			t.Errorf("%s is both a decision point and derived; the classes are disjoint", s.Label())
		}
	}
}

// TestDerivedStagesCarryNoAskSurface is invariant 3 on the package's own
// ask surfaces: a derived stage has no entry comment, offers no decision
// actions, and never waits on the author's push. If one of these fails,
// a derived label has started asking somebody for something.
func TestDerivedStagesCarryNoAskSurface(t *testing.T) {
	for _, s := range derivedStages {
		if m := EntryCommentMarker(s); m != "" {
			t.Errorf("%s carries entry comment marker %q; derived stages never post an ask", s.Label(), m)
		}
		if a := DecisionActions(Route{Stage: s}); a != "" {
			t.Errorf("%s offers decision actions %q; derived stages never name a release step", s.Label(), a)
		}
		if s.WaitsOnPush() {
			t.Errorf("%s waits on a push; only 071/072 do", s.Label())
		}
	}
	// The author-return router only ever picks the three repair stages,
	// none of which is derived.
	for _, self := range []bool{false, true} {
		for _, kind := range []authorkind.Kind{authorkind.Human, authorkind.Clanker, authorkind.Hive, authorkind.Unknown} {
			if s := FixingStageFor(self, kind); isDerived(s) {
				t.Errorf("FixingStageFor(%v,%v) = %s, a derived stage", self, kind, s.Label())
			}
		}
	}
}

// TestRouteHumanNeverAsksInADerivedStage runs RouteHuman over a sweep of
// evidence (a base case plus one field changed at a time, so each branch of
// the router is exercised in isolation) and asserts the RFC's routing
// contract on every answer:
//
//   - the stage is one of routeHumanOutputs (RouteHuman never routes into
//     030/040/095/100 — those are the lane's and the reconciler's facts);
//   - when the stage IS derived (only 060-reviewed is reachable), the route
//     carries no ask: no entry comment, no decision actions, no manual
//     merge, no release steps. It is progress narration, nothing else.
func TestRouteHumanNeverAsksInADerivedStage(t *testing.T) {
	base := Evidence{
		Head:    "0123456789abcdef",
		Verdict: VerdictApproved,
		Checks:  CheckSummary{Known: true, Total: 4, Green: 4},
	}
	type mutation struct {
		name   string
		mutate func(*Evidence)
	}
	mutations := []mutation{
		{"verdict pending", func(e *Evidence) { e.Verdict = VerdictPending }},
		{"verdict changes requested", func(e *Evidence) { e.Verdict = VerdictChangesRequested }},
		{"verdict unavailable", func(e *Evidence) { e.Verdict = VerdictUnavailable }},
		{"verdict requires human", func(e *Evidence) { e.Verdict = VerdictRequiresHuman }},
		{"verdict advisory", func(e *Evidence) { e.Verdict = VerdictAdvisory }},
		{"head fresh", func(e *Evidence) { e.HeadFresh = true }},
		{"decision parked", func(e *Evidence) { e.DecisionParked = true }},
		{"workflow runs held", func(e *Evidence) { e.WorkflowRunsHeld = true }},
		{"checks pending", func(e *Evidence) { e.Checks = CheckSummary{Known: true, Total: 3, Green: 1, Pending: 2} }},
		{"checks red", func(e *Evidence) { e.Checks = CheckSummary{Known: true, Total: 3, Green: 2, Red: []string{"lint"}} }},
		{"checks unknown", func(e *Evidence) { e.Checks = CheckSummary{} }},
		{"required check missing", func(e *Evidence) {
			e.Checks = CheckSummary{Known: true, Total: 2, Green: 2, Missing: []string{"build"}}
		}},
		{"dco yes", func(e *Evidence) { e.DCO = DCOYes }},
		{"dco no", func(e *Evidence) { e.DCO = DCONo }},
		{"conflict", func(e *Evidence) { e.Conflict = true }},
		{"sentinel", func(e *Evidence) { e.Sentinel = true }},
		{"head dirty", func(e *Evidence) { e.HeadDirty = true }},
		{"merge refused", func(e *Evidence) { e.MergeRefused = true; e.CauseReason = "GitHub wants an approving review" }},
		{"review paused", func(e *Evidence) { e.Verdict = VerdictPending; e.ReviewPaused = true }},
		{"blocked label", func(e *Evidence) { e.Blocked = "the `blocked` label is set" }},
		{"decision question", func(e *Evidence) { e.Verdict = VerdictRequiresHuman; e.DecisionQuestion = "Should we take this?" }},
		{"hold label", func(e *Evidence) { e.Holds = []string{"hold"} }},
		{"ready-for-review label", func(e *Evidence) { e.Holds = []string{"ready-for-review"} }},
		{"needs-decision label", func(e *Evidence) { e.Holds = []string{"needs-decision"} }},
		{"decision cause", func(e *Evidence) { e.Cause = CauseDecision; e.CauseReason = "the lane never merges CI workflow edits" }},
		{"manual merge rule", func(e *Evidence) {
			e.Cause = CauseDecision
			e.CauseReason = "the lane never merges CI workflow edits"
			e.ManualMerge = true
			e.ManualMergeRule = true
		}},
		{"approved manual merge rule", func(e *Evidence) {
			e.Cause = CauseDecision
			e.CauseReason = "the lane never merges CI workflow edits"
			e.ManualMerge = true
			e.ManualMergeRule = true
			e.HumanApprover = "octocat"
		}},
		{"human approver", func(e *Evidence) { e.HumanApprover = "octocat" }},
		{"human change requester", func(e *Evidence) { e.HumanChangeRequester = "dana" }},
		{"self authored", func(e *Evidence) { e.SelfAuthored = true }},
		{"author human", func(e *Evidence) { e.AuthorKind = authorkind.Human }},
		{"author clanker", func(e *Evidence) { e.AuthorKind = authorkind.Clanker }},
		{"author hive", func(e *Evidence) { e.AuthorKind = authorkind.Hive }},
		{"changes requested clanker", func(e *Evidence) { e.Verdict = VerdictChangesRequested; e.AuthorKind = authorkind.Clanker }},
		{"fork guard", func(e *Evidence) { e.ForkGuard = []string{"fork-secrets-guard"} }},
		{"superseder requires human", func(e *Evidence) { e.HiveSuperseder = true; e.Verdict = VerdictRequiresHuman }},
		{"superseder sentinel hard stop", func(e *Evidence) { e.HiveSuperseder = true; e.HiveSupersederHardStop = HiveSupersederHardStopSentinel }},
		{"superseder hold hard stop", func(e *Evidence) { e.HiveSuperseder = true; e.HiveSupersederHardStop = HiveSupersederHardStopHold }},
		{"trusted author merges", func(e *Evidence) {
			e.Verdict = VerdictRequiresHuman
			e.TrustedAuthorMerges = true
			e.TrustedAuthorHoldLabel = "hold"
		}},
		{"soak running", func(e *Evidence) { e.Soak, e.SoakElapsed = 30*time.Minute, 5*time.Minute }},
		{"soak elapsed", func(e *Evidence) { e.Soak, e.SoakElapsed = 30*time.Minute, 30*time.Minute }},
	}
	cases := []Evidence{base}
	names := []string{"base"}
	for _, m := range mutations {
		e := base
		m.mutate(&e)
		cases = append(cases, e)
		names = append(names, m.name)
	}
	for i, e := range cases {
		r := RouteHuman(e)
		if !slices.Contains(routeHumanOutputs, r.Stage) {
			t.Errorf("%s: RouteHuman returned %v, outside its stage set", names[i], r.Stage)
		}
		if !isDerived(r.Stage) {
			continue
		}
		if m := EntryCommentMarker(r.Stage); m != "" {
			t.Errorf("%s: derived stage %s carries entry comment marker %q", names[i], r.Stage.Label(), m)
		}
		if a := DecisionActions(r); a != "" {
			t.Errorf("%s: derived stage %s offers decision actions %q", names[i], r.Stage.Label(), a)
		}
		if r.ManualMerge {
			t.Errorf("%s: derived stage %s is a manual merge", names[i], r.Stage.Label())
		}
		if len(r.Actions) > 0 {
			t.Errorf("%s: derived stage %s names release steps %v", names[i], r.Stage.Label(), r.Actions)
		}
	}
}

// TestReviewedRoutesAreWaitsNotAsks covers every 060-reviewed entry path of
// RouteHuman (the one derived stage the router reaches): a pending check, a
// required check that has not reported, checks that could not be read, a
// soak window still running and a fresh approved head. Each is a machine
// wait narrated in Reasons — CI or the lane owns the move, nobody is asked.
func TestReviewedRoutesAreWaitsNotAsks(t *testing.T) {
	head := "0123456789abcdef"
	cases := map[string]Evidence{
		"checks pending": {
			Head: head, Verdict: VerdictApproved,
			Checks: CheckSummary{Known: true, Total: 3, Green: 1, Pending: 2},
		},
		"required check not reported": {
			Head: head, Verdict: VerdictApproved,
			Checks: CheckSummary{Known: true, Total: 2, Green: 2, Missing: []string{"build"}},
		},
		"checks could not be read": {
			Head: head, Verdict: VerdictApproved,
			Checks: CheckSummary{},
		},
		"soak running": {
			Head: head, Verdict: VerdictApproved,
			Checks:      CheckSummary{Known: true, Total: 4, Green: 4},
			Soak:        30 * time.Minute,
			SoakElapsed: 5 * time.Minute,
		},
		"fresh approved head": {
			Head: head, Verdict: VerdictApproved, HeadFresh: true,
			Checks: CheckSummary{Known: true},
		},
	}
	for name, e := range cases {
		r := RouteHuman(e)
		if r.Stage != Reviewed {
			t.Errorf("%s: stage = %v (reasons %v), want %s", name, r.Stage, r.Reasons, Reviewed)
			continue
		}
		if len(r.Reasons) == 0 {
			t.Errorf("%s: reviewed route narrates no wait reason", name)
		}
		if a := DecisionActions(r); a != "" {
			t.Errorf("%s: reviewed route offers decision actions %q", name, a)
		}
		if m := EntryCommentMarker(r.Stage); m != "" {
			t.Errorf("%s: reviewed route carries entry comment marker %q", name, m)
		}
	}
}
