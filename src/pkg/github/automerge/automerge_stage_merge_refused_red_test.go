package automerge

import (
	"context"
	"strings"
	"testing"
	"time"

	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A lane sends a merge or an enqueue only after its own CI gate passed on
// the head, and that gate reads required checks alone. When GitHub then
// refuses the merge for something a person has to do (an approving review,
// a merge method the repository does not allow, review conversations left
// open), a check that is red but not required is not what holds the PR: the
// lane merges past it as soon as the person's part is done. The stage used
// to say otherwise. A dependency bot's pull requests with every required
// check green and one optional check red were refused for the missing
// approvals and then labelled 070 fixing under check-failing:<that check>,
// so the approval was never asked for and nothing was fixing anything.

// mergeRefusedPersonReasons are the classified merge refusals that park a
// PR at 085 for a person's step. The last is an enqueue GitHub refused for
// a required check that failed on the head, which the App cannot re-run.
var mergeRefusedPersonReasons = []string{
	autoMergeReasonMergeRefusedReview,
	autoMergeReasonMergeRefusedMethod,
	autoMergeReasonUnresolvedReviewThreads,
	"merge-refused:required-check-failing:Smoke",
}

// redOptionalChecks is a head digest with one red check ("e2e") beside two
// green ones and a DCO pass. The digest does not say which checks are
// required; the lane's reason does.
func redOptionalChecks(context.Context, string, string, string) (hgithub.CommitChecksSummary, error) {
	return hgithub.CommitChecksSummary{Total: 3, Green: 2, Red: []string{"e2e"}, DCO: 1}, nil
}

// mergeRefusedRedSweep runs one stage pass over PR number, observed by lane
// under reason, with an approve verdict and the redOptionalChecks digest. It
// returns the record the pass stored and what it wrote.
func mergeRefusedRedSweep(t *testing.T, lane string, number int, reason string) (stagelabels.Record, *stageAPI) {
	t.Helper()
	api, closeAPI := seededStageAPI(t)
	defer closeAPI()
	clock := &contributorLaneClock{at: time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)}
	verdict := &ContributorLaneVerdict{Configured: true, Approved: true, Verdict: "approve"}
	e, store := humanStageEngine(t, api.url, clock, verdict, 0)
	e.checkSummary = redOptionalChecks
	role := stagelabels.RoleTrusted
	if lane == stageLaneContributor {
		role = stagelabels.RoleContributor
	}
	e.recordStage(lane, "acme/widget", "acme", "widget", stagePR(number), reason, false, nil)
	e.noteStageRole("acme", "widget", number, role)
	if _, err := e.ApplyStageLabels(context.Background()); err != nil {
		t.Fatal(err)
	}
	rec, ok := store.Get(stageKey("acme", "widget", number))
	if !ok {
		t.Fatalf("pr %d not tracked", number)
	}
	return rec, api
}

// TestMergeRefusedOutranksNonRequiredRedCheck: the PR parks at 085 under the
// lane's own refusal reason and gets the one entry comment that names what
// GitHub asks for. The red check stays visible in that comment's head
// digest. Each reason is checked on the self-authored lane (which also
// carries a trusted bot's PRs) and on the contributor lane, and so is the
// hive's own refusal to enqueue on a queue whose merge method would squash
// a mixed-authorship PR (native-merge-queue-method), whose entry names the
// lane's reason.
func TestMergeRefusedOutranksNonRequiredRedCheck(t *testing.T) {
	lanes := []struct {
		name string
		lane string
	}{
		{name: "self lane", lane: stageLaneSelf},
		{name: "contributor lane", lane: stageLaneContributor},
	}
	number := 40
	for _, reason := range append(append([]string(nil), mergeRefusedPersonReasons...), nativeQueueReasonMethod) {
		names := "GitHub refused the merge"
		if reason == nativeQueueReasonMethod {
			names = "`" + nativeQueueReasonMethod + "`"
		}
		if strings.HasPrefix(reason, "merge-refused:required-check-failing:") {
			names = "the required check `Smoke` failed on this head"
		}
		for _, l := range lanes {
			number++
			n := number
			t.Run(l.name+"/"+reason, func(t *testing.T) {
				rec, api := mergeRefusedRedSweep(t, l.lane, n, reason)
				if rec.Stage != stagelabels.NeedsDecision || rec.Reason != reason {
					t.Fatalf("stage=%v reason=%q, want 085 under %q: a red check the lane merges past must not outrank the step GitHub asks a person for", rec.Stage, rec.Reason, reason)
				}
				if !hasAdded(api, stagelabels.NeedsDecision.Label()) {
					t.Fatalf("added=%v, want the 085 label", api.added)
				}
				for _, repair := range []stagelabels.Stage{stagelabels.Fixing, stagelabels.NeedsAuthor, stagelabels.ReturnedToContributor} {
					if hasAdded(api, repair.Label()) {
						t.Fatalf("added=%v, want no repair stage: nobody has anything to fix", api.added)
					}
				}
				entries := decisionComments(api)
				if len(entries) != 1 {
					t.Fatalf("085 entry comments = %q, want exactly one", api.comments)
				}
				if !strings.Contains(entries[0], names) {
					t.Fatalf("085 entry does not name the refusal (%s): %q", names, entries[0])
				}
				if reason == autoMergeReasonMergeRefusedReview && !strings.Contains(entries[0], "approving review") {
					t.Fatalf("085 entry does not ask for the approving review: %q", entries[0])
				}
				// The person asked to act still sees the red check.
				if !strings.Contains(entries[0], "2/3 checks green, red: e2e") {
					t.Fatalf("085 entry's head digest does not show the red check: %q", entries[0])
				}
			})
		}
	}
}

// TestRequiredRedCheckStillRoutesToFixing: the same digest under a lane
// reason that says a required check is red is red CI as before. Only a
// refusal GitHub gave to a merge the lane sent sets the red check aside.
func TestRequiredRedCheckStillRoutesToFixing(t *testing.T) {
	const reason = "required-check-failing:e2e"
	rec, api := mergeRefusedRedSweep(t, stageLaneSelf, 60, reason)
	if rec.Stage != stagelabels.Fixing || rec.Reason != reason {
		t.Fatalf("stage=%v reason=%q, want 070 under %q", rec.Stage, rec.Reason, reason)
	}
	if !hasAdded(api, stagelabels.Fixing.Label()) || hasAdded(api, stagelabels.NeedsDecision.Label()) {
		t.Fatalf("added=%v, want the 070 label and no 085", api.added)
	}
	if entries := decisionComments(api); len(entries) != 0 {
		t.Fatalf("a red required check posted an 085 entry: %q", entries)
	}
}

// TestMergeRefusedRouteDerivesTheSameFromItsEvidence: the stage pass hands
// the evidence it routed on to the stage engine (PRPassFacts.Route), and the
// engine routes it again. Both must park the PR at 085 under the lane's
// refusal reason, or the label the pass writes and the stage the engine
// derives from the same facts disagree.
func TestMergeRefusedRouteDerivesTheSameFromItsEvidence(t *testing.T) {
	api, closeAPI := seededStageAPI(t)
	defer closeAPI()
	clock := &contributorLaneClock{at: time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)}
	verdict := &ContributorLaneVerdict{Configured: true, Approved: true, Verdict: "approve"}
	e, _ := humanStageEngine(t, api.url, clock, verdict, 0)
	e.checkSummary = redOptionalChecks
	for i, reason := range mergeRefusedPersonReasons {
		number := 70 + i
		obs := stageObservation{Lane: stageLaneSelf, Display: "acme/widget", Owner: "acme", Repo: "widget", Number: number, HeadSHA: "sha", Reason: reason}
		key := stageKey("acme", "widget", number)
		evidence := e.humanEvidence(context.Background(), e.stageTrackerOrShared(), key, obs, stagelabels.CauseDecision, clock.now())
		route := stagelabels.RouteHuman(evidence)
		if route.Stage != stagelabels.NeedsDecision || route.LaneReason != "" {
			t.Fatalf("%s: route = %+v, want 085 with the lane's reason kept", reason, route)
		}
		facts := factsFrom([]stageObservation{obs})
		facts.PR.Pass = &stageengine.PRPassFacts{Route: &evidence}
		got := stageengine.DerivePR(facts)
		if got.Abstain || got.Stage != route.Stage || got.Reason != reason || got.Human == nil {
			t.Fatalf("%s: engine derived %+v from the pass's evidence, want 085 under the lane's reason", reason, got)
		}
	}
}

// TestMergeQueueRequiredIsNotAPersonsStep: a base that only accepts merges
// through the merge queue is a classified refusal too, but nobody is asked
// for anything: the hive enqueues the PR itself, so it never takes the
// human route and its stage is left as it was.
func TestMergeQueueRequiredIsNotAPersonsStep(t *testing.T) {
	approve := stageDetail{Verdict: ContributorLaneVerdict{Configured: true, Approved: true, Verdict: "approve"}, VerdictKnown: true}
	for _, lane := range []string{stageLaneSelf, stageLaneTrusted, stageLaneContributor} {
		got := classifyStage(stageObservation{Lane: lane, HeadSHA: "sha", Reason: autoMergeReasonMergeQueueRequired, Detail: approve})
		if got.Stage != stagelabels.MergeQueue || got.Human {
			t.Fatalf("%s lane: merge-queue-required classified %+v, want 100 and no human route", lane, got)
		}
	}
}
