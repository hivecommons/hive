package automerge

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The workflow-path fence on a head whose required checks are green and
// whose optional checks are red (hivecommons/hive#29149,
// Danathar/arch-bootc#923): the lane refuses the merge for the owner's
// approval of the workflow change, a red optional check often cannot pass
// before the merge at all, and the stage used to read that check as the
// author's to fix — 070 "the hive fixing this head" with nobody working it
// and no ask in the owner's inbox. The approval ask must keep the PR, with
// the red check named in the head digest for the owner to weigh.

// requireChecks makes the base's protection endpoint answer required for main;
// nil leaves the branch unprotected.
func requireChecks(api *stageAPI, required []string) {
	if required == nil {
		return
	}
	api.extra = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodGet || r.URL.Path != "/repos/acme/widget/branches/main/protection/required_status_checks" {
			return false
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"contexts": required})
		return true
	}
}

// workflowFenceRedSweep runs one stage pass over PR number, observed by lane
// under contributor-lane:workflow-path, with an approve verdict, the
// redOptionalChecks digest (one red check "e2e") and a PR whose base branch
// is main and requires the checks in required (nil: none by name, so every red
// check counts). It returns the record the pass stored and
// the fake API.
func workflowFenceRedSweep(t *testing.T, lane string, number int, required []string) (stagelabels.Record, *stageAPI) {
	t.Helper()
	api, closeAPI := seededStageAPI(t)
	defer closeAPI()
	requireChecks(api, required)
	clock := &contributorLaneClock{at: time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)}
	verdict := &ContributorLaneVerdict{Configured: true, Approved: true, Verdict: "approve"}
	e, store := humanStageEngine(t, api.url, clock, verdict, 0)
	releaseWorkflowFence(e)
	e.checkSummary = redOptionalChecks
	role := stagelabels.RoleTrusted
	if lane == stageLaneContributor {
		role = stagelabels.RoleContributor
	}
	pr := stagePR(number)
	pr.Base = &gh.PullRequestBranch{Ref: gh.Ptr("main")}
	e.recordStage(lane, "acme/widget", "acme", "widget", pr, contributorLaneReasonWorkflowPath, false, nil)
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

// TestWorkflowFenceApprovalKeepsAskOverOptionalRedCheck: the PR parks at
// 085 under the lane's own workflow-path reason, the entry comment asks for
// the approval that releases the fence, and the red check stays in that
// comment's head digest. Checked on the self-authored lane (the incident's,
// the hive's own pull requests since #28413) and on the contributor lane
// (where the fence is read before the lane's CI gate, so the required set,
// not the lane's order, decides).
func TestWorkflowFenceApprovalKeepsAskOverOptionalRedCheck(t *testing.T) {
	for _, lane := range []string{stageLaneSelf, stageLaneContributor} {
		t.Run(lane, func(t *testing.T) {
			rec, api := workflowFenceRedSweep(t, lane, 90, []string{"unit"})
			if rec.Stage != stagelabels.NeedsDecision || rec.Reason != contributorLaneReasonWorkflowPath {
				t.Fatalf("stage=%v reason=%q, want 085 under %q: a red optional check must not hide the approval the lane waits for", rec.Stage, rec.Reason, contributorLaneReasonWorkflowPath)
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
			for _, want := range []string{
				"awaiting owner approval",
				"**What to do:** a trusted merger approves this head (`sha`) with a GitHub **Approve** review",
				"2/3 checks green, red: e2e",
			} {
				if !strings.Contains(entries[0], want) {
					t.Fatalf("085 entry missing %q:\n%s", want, entries[0])
				}
			}
		})
	}
}

// TestWorkflowFenceRequiredRedCheckStillRoutesToFixing: the same digest
// under the same fence, with the base's required set holding the red check,
// is red CI as before — the owner's approval cannot lead to a merge the
// required check refuses, so the head is its author's to fix.
//
// So is any red check where the base requires none by name
// (hivecommons/hive#29135).
func TestWorkflowFenceRequiredRedCheckStillRoutesToFixing(t *testing.T) {
	if rec, _ := workflowFenceRedSweep(t, stageLaneSelf, 97, nil); rec.Stage != stagelabels.Fixing || rec.Reason != "check-failing:e2e" {
		t.Fatalf("nothing required by name: stage=%v reason=%q, want 070 under check-failing:e2e", rec.Stage, rec.Reason)
	}
	rec, api := workflowFenceRedSweep(t, stageLaneSelf, 95, []string{"e2e"})
	if rec.Stage != stagelabels.Fixing || rec.Reason != "check-failing:e2e" {
		t.Fatalf("stage=%v reason=%q, want 070 under check-failing:e2e", rec.Stage, rec.Reason)
	}
	if !hasAdded(api, stagelabels.Fixing.Label()) || hasAdded(api, stagelabels.NeedsDecision.Label()) {
		t.Fatalf("added=%v, want the 070 label and no 085", api.added)
	}
	if entries := decisionComments(api); len(entries) != 0 {
		t.Fatalf("a red required check posted an 085 entry: %q", entries)
	}
}

// TestWorkflowFenceApprovalRouteDerivesTheSameFromItsEvidence: the stage
// pass hands the evidence it routed on to the stage engine
// (PRPassFacts.Route), and the engine routes it again. Both must park the
// PR at 085 under the lane's workflow-path reason, or the label the pass
// writes and the stage the engine derives from the same facts disagree.
func TestWorkflowFenceApprovalRouteDerivesTheSameFromItsEvidence(t *testing.T) {
	api, closeAPI := seededStageAPI(t)
	defer closeAPI()
	clock := &contributorLaneClock{at: time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)}
	verdict := &ContributorLaneVerdict{Configured: true, Approved: true, Verdict: "approve"}
	requireChecks(api, []string{"unit"})
	e, _ := humanStageEngine(t, api.url, clock, verdict, 0)
	releaseWorkflowFence(e)
	e.checkSummary = redOptionalChecks
	obs := stageObservation{Lane: stageLaneSelf, Display: "acme/widget", Owner: "acme", Repo: "widget", Number: 96, HeadSHA: "sha", BaseRef: "main", Reason: contributorLaneReasonWorkflowPath}
	key := stageKey("acme", "widget", 96)
	evidence := e.humanEvidence(context.Background(), e.stageTrackerOrShared(), key, obs, stagelabels.CauseDecision, clock.now())
	if !evidence.ApprovalOverOptionalRed {
		t.Fatalf("evidence = %+v, want the approval ask to outrank the red optional check", evidence)
	}
	route := stagelabels.RouteHuman(evidence)
	if route.Stage != stagelabels.NeedsDecision || route.LaneReason != "" {
		t.Fatalf("route = %+v, want 085 with the lane's reason kept", route)
	}
	facts := factsFrom([]stageObservation{obs})
	facts.PR.Pass = &stageengine.PRPassFacts{Route: &evidence}
	got := stageengine.DerivePR(facts)
	if got.Abstain || got.Stage != route.Stage || got.Reason != contributorLaneReasonWorkflowPath || got.Human == nil {
		t.Fatalf("engine derived %+v from the pass's evidence, want 085 under the lane's reason", got)
	}
}
