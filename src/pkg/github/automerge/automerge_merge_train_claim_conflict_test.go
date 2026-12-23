package automerge

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
)

func claimPR(n int, login, body string, at time.Time) *gh.PullRequest {
	return &gh.PullRequest{
		Number: gh.Int(n), Title: gh.String("t"), Body: gh.String(body), State: gh.String("open"),
		CreatedAt: &gh.Timestamp{Time: at}, MergeableState: gh.String("clean"),
		User: &gh.User{Login: gh.String(login)},
		Head: &gh.PullRequestBranch{SHA: gh.String("sha-" + login)},
		Base: &gh.PullRequestBranch{Ref: gh.String("v5")},
	}
}

// claimAtGate records the lane's "would merge" verdict for each PR's head
// on o/r: the merge gate the same-issue rules judge (hivecommons/hive#17439).
func claimAtGate(c *Engine, lane string, prs ...*gh.PullRequest) {
	for _, pr := range prs {
		c.noteMergeTrainOutcome(lane, "o", "r", pr.GetNumber(), pr.GetHead().GetSHA(), "")
	}
}

// hivecommons/hive#15810: the hive's own #15783 (self lane) and a trusted
// human's #15793 (trusted lane) both closed #15773 and both marched toward
// merge because each lane's one-PR-per-issue rule saw only its own PRs.
// Now any lane candidate whose issue another open PR of the repo claims is
// held as a claim conflict — in every lane, so neither is admitted — with
// the log line naming the pair.
func TestPlanClaimConflictsHoldsCrossLanePair(t *testing.T) {
	var logs bytes.Buffer
	c := &Engine{logger: slog.New(slog.NewTextHandler(&logs, nil))}
	t0 := time.Date(2026, 11, 3, 10, 25, 0, 0, time.UTC)
	hive, human := claimPR(15783, "hive-app[bot]", "Closes #15773", t0), claimPR(15793, "clubanderson", "Fixes #15773", t0.Add(28*time.Minute))
	prs := []*gh.PullRequest{hive, human}
	selfOnly := func(p *gh.PullRequest) string {
		if p.GetUser().GetLogin() != "hive-app[bot]" {
			return "author:not-self"
		}
		return ""
	}
	trustedOnly := func(p *gh.PullRequest) string {
		if p.GetUser().GetLogin() != "clubanderson" {
			return "author:not-trusted"
		}
		return ""
	}
	claimAtGate(c, stageLaneSelf, hive)
	claimAtGate(c, stageLaneTrusted, human)

	self := &mergeTrainPlan{lane: stageLaneSelf, displayRepo: "o/r"}
	kept := c.planDuplicateHolds(context.Background(), self, stageLaneSelf, "o", "r", "o/r", prs, selfOnly)
	if len(kept) != 1 || kept[0].GetNumber() != 15793 {
		t.Fatalf("self lane kept %v, want only the other lane's PR left (itself not a self candidate)", kept)
	}
	h, held := self.claimConflictOf(15783)
	if !held || h.Other != 15793 || h.Issue != 15773 {
		t.Fatalf("self hold = %+v held=%v", h, held)
	}
	if _, dup := self.duplicateOf(15783); dup {
		t.Fatal("a cross-lane pair is a claim conflict, not a same-lane duplicate pick")
	}

	trusted := &mergeTrainPlan{lane: stageLaneTrusted, displayRepo: "o/r"}
	c.planDuplicateHolds(context.Background(), trusted, stageLaneTrusted, "o", "r", "o/r", prs, trustedOnly)
	h, held = trusted.claimConflictOf(15793)
	if !held || h.Other != 15783 || h.Issue != 15773 {
		t.Fatalf("trusted hold = %+v held=%v", h, held)
	}
	if !strings.Contains(logs.String(), "same-issue claim conflict undecided: #15783 vs #15793") {
		t.Fatalf("log missing the pair:\n%s", logs.String())
	}

	reason := c.mergeTrainClaimConflictSkip(self, 15783)
	mt, ok := prstage.ParseMergeTrain(reason)
	if !ok || mt.State != prstage.MergeTrainStateClaimConflict || mt.Front != 15793 || mt.Position != 15773 {
		t.Fatalf("reason %q parsed %+v ok=%v", reason, mt, ok)
	}
	if !strings.HasPrefix(mt.Sentence(), "held · duplicate of #15793 · needs decision") {
		t.Fatalf("sentence = %q", mt.Sentence())
	}
}

// A recorded decision on the candidate's head is the answer the gate waits
// for: that PR is admitted (the other lane's still holds its own); an
// adoption pair (`Supersedes #N`) is one change in flight, not a conflict;
// a `Refs` line is not a claim.
func TestPlanClaimConflictsDecidedOrAdoptionAdmits(t *testing.T) {
	t0 := time.Date(2026, 11, 3, 10, 25, 0, 0, time.UTC)
	all := func(*gh.PullRequest) string { return "" }
	hiveOnly := func(p *gh.PullRequest) string {
		if p.GetUser().GetLogin() != "hive-app[bot]" {
			return "author:not-self"
		}
		return ""
	}

	store := review.NewHumanChangeRequests("")
	if err := store.Record(review.HumanChangeRequest{Repo: "o/r", Number: 15793, HeadSHA: "sha-clubanderson", Source: review.HumanChangeRequestSourceDecision, SourceID: 1, Actor: "clubanderson", Body: "approve"}); err != nil {
		t.Fatal(err)
	}
	c := &Engine{humanChangeRequests: store}
	prs := []*gh.PullRequest{claimPR(15783, "hive-app[bot]", "Closes #15773", t0), claimPR(15793, "clubanderson", "Fixes #15773", t0.Add(time.Hour))}
	claimAtGate(c, stageLaneSelf, prs[0])
	trusted := &mergeTrainPlan{lane: stageLaneTrusted}
	kept := c.planDuplicateHolds(context.Background(), trusted, stageLaneTrusted, "o", "r", "o/r", prs, func(p *gh.PullRequest) string {
		if p.GetUser().GetLogin() != "clubanderson" {
			return "author:not-trusted"
		}
		return ""
	})
	if _, held := trusted.claimConflictOf(15793); held || len(kept) != 2 {
		t.Fatalf("a decided head is admitted; held=%v kept=%d", held, len(kept))
	}
	self := &mergeTrainPlan{lane: stageLaneSelf}
	c.planDuplicateHolds(context.Background(), self, stageLaneSelf, "o", "r", "o/r", prs, hiveOnly)
	if _, held := self.claimConflictOf(15783); !held {
		t.Fatal("the undecided side stays held")
	}

	c = &Engine{}
	adoption := []*gh.PullRequest{claimPR(15783, "hive-app[bot]", "Closes #15773\n\nSupersedes #15793", t0), claimPR(15793, "clubanderson", "Fixes #15773", t0.Add(time.Hour))}
	plan := &mergeTrainPlan{lane: stageLaneSelf}
	c.planDuplicateHolds(context.Background(), plan, stageLaneSelf, "o", "r", "o/r", adoption, hiveOnly)
	if plan.claimConflicts != nil {
		t.Fatalf("an adoption pair is not a conflict: %+v", plan.claimConflicts)
	}

	refs := []*gh.PullRequest{claimPR(15783, "hive-app[bot]", "Closes #15773", t0), claimPR(15793, "clubanderson", "Refs #15773", t0.Add(time.Hour))}
	plan = &mergeTrainPlan{lane: stageLaneSelf}
	c.planDuplicateHolds(context.Background(), plan, stageLaneSelf, "o", "r", "o/r", refs, hiveOnly)
	if plan.claimConflicts != nil {
		t.Fatalf("a Refs line is not a claim: %+v", plan.claimConflicts)
	}

	// Two candidates of one lane stay with the one-PR-per-issue winner
	// rule, which already sees them both.
	claimAtGate(c, stageLaneSelf, prs...)
	plan = &mergeTrainPlan{lane: stageLaneSelf}
	c.planDuplicateHolds(context.Background(), plan, stageLaneSelf, "o", "r", "o/r", prs, all)
	if plan.claimConflicts != nil {
		t.Fatalf("same-lane pair is the duplicate rule's: %+v", plan.claimConflicts)
	}
	if _, dup := plan.duplicateOf(15793); !dup {
		t.Fatal("same-lane loser held as duplicate")
	}
}

// A targeted (webhook-nudged) pass hands the lane only the nudged PR; the
// gate still groups against the full list the legacy /pulls listing
// returned for the repo this pass, so a CI-green nudge for the human's PR
// alone does not slip past the undecided conflict with the hive's.
func TestPlanClaimConflictsSeesClaimantsOutsideNarrowedList(t *testing.T) {
	t0 := time.Date(2026, 11, 3, 10, 25, 0, 0, time.UTC)
	hive, human := claimPR(15783, "hive-app[bot]", "Closes #15773", t0), claimPR(15793, "clubanderson", "Fixes #15773", t0.Add(time.Hour))
	c := &Engine{}
	c.rememberClaimants("o/r", []*gh.PullRequest{hive, human})
	claimAtGate(c, stageLaneTrusted, human)
	plan := &mergeTrainPlan{lane: stageLaneTrusted}
	kept := c.planDuplicateHolds(context.Background(), plan, stageLaneTrusted, "o", "r", "o/r", []*gh.PullRequest{human}, func(*gh.PullRequest) string { return "" })
	if h, held := plan.claimConflictOf(15793); !held || h.Other != 15783 || h.Issue != 15773 || len(kept) != 0 {
		t.Fatalf("narrowed pass: hold=%+v held=%v kept=%d", h, held, len(kept))
	}
	// Another repo's memory does not leak in.
	plan = &mergeTrainPlan{lane: stageLaneTrusted}
	c.planDuplicateHolds(context.Background(), plan, stageLaneTrusted, "o", "other", "o/other", []*gh.PullRequest{human}, func(*gh.PullRequest) string { return "" })
	if plan.claimConflicts != nil {
		t.Fatalf("other repo held: %+v", plan.claimConflicts)
	}
}

// hivecommons/hive#17439: a claimant whose CI is still running is not
// held for a decision — the lane evaluates it, so its row reads CI running
// — but the merge point holds it all the same; once its head is at the
// gate it is held for the decision.
func TestPlanClaimConflictsDefersHeadShortOfTheGate(t *testing.T) {
	t0 := time.Date(2026, 11, 3, 10, 25, 0, 0, time.UTC)
	hive, human := claimPR(15783, "hive-app[bot]", "Closes #15773", t0), claimPR(15793, "clubanderson", "Fixes #15773", t0.Add(time.Hour))
	trustedOnly := func(p *gh.PullRequest) string {
		if p.GetUser().GetLogin() != "clubanderson" {
			return "author:not-trusted"
		}
		return ""
	}
	c := &Engine{}
	c.noteMergeTrainOutcome(stageLaneTrusted, "o", "r", 15793, human.GetHead().GetSHA(), "required-check-pending:build")
	plan := &mergeTrainPlan{lane: stageLaneTrusted, displayRepo: "o/r", owner: "o", repo: "r"}
	kept := c.planDuplicateHolds(context.Background(), plan, stageLaneTrusted, "o", "r", "o/r", []*gh.PullRequest{hive, human}, trustedOnly)
	if _, held := plan.claimConflictOf(15793); held {
		t.Fatal("held for a decision while its CI runs")
	}
	if len(kept) != 1 || kept[0].GetNumber() != 15783 {
		t.Fatalf("kept %v, want the claimant out of the trains", kept)
	}
	reason := mergeTrainCandidateHold(c.mergeTrainEvalContext(context.Background(), plan, 15793))
	mt, ok := prstage.ParseMergeTrain(reason)
	if !ok || mt.State != prstage.MergeTrainStateClaimConflict || mt.Front != 15783 || mt.Position != 15773 {
		t.Fatalf("merge point = %q", reason)
	}

	c.noteMergeTrainOutcome(stageLaneTrusted, "o", "r", 15793, human.GetHead().GetSHA(), reason)
	plan = &mergeTrainPlan{lane: stageLaneTrusted, displayRepo: "o/r", owner: "o", repo: "r"}
	c.planDuplicateHolds(context.Background(), plan, stageLaneTrusted, "o", "r", "o/r", []*gh.PullRequest{hive, human}, trustedOnly)
	if h, held := plan.claimConflictOf(15793); !held || h.Other != 15783 || h.Issue != 15773 {
		t.Fatalf("at the gate: hold=%+v held=%v", h, held)
	}
}

// hivecommons/hive#26261: the claimants a conflict is grouped from are a
// forge-state snapshot or a remembered listing, and one that still
// carries a PR that closed keeps the hold alive past its cause — an open
// PR stayed parked on a claim conflict whose other PR had closed. Before
// holding, the gate re-reads the other PR with the same single-PR read
// the lane makes for a train member: a closed other ends the conflict
// and the candidate is left on its normal path, where the lane's next
// stage record rewrites the claim-conflict reason; an open one still
// holds.
func TestPlanClaimConflictsOtherClosedEndsHold(t *testing.T) {
	t0 := time.Date(2026, 12, 22, 19, 10, 0, 0, time.UTC)
	hive, human := claimPR(15783, "hive-app[bot]", "Closes #15773", t0), claimPR(15793, "clubanderson", "Fixes #15773", t0.Add(time.Hour))
	// The single-PR read answers closed for the hive's PR even though the
	// remembered listing still carries it as open.
	api := &mergeTrainAPI{closed: map[int]bool{15783: true}}
	srv := newMergeTrainServer(t, api)
	defer srv.Close()
	c, logs := newMergeTrainEngine(t, srv.URL, DefaultMergeTrainPolicy, nil)
	c.rememberClaimants("acme/widget", []*gh.PullRequest{hive, human})
	c.noteMergeTrainOutcome(stageLaneTrusted, "acme", "widget", human.GetNumber(), human.GetHead().GetSHA(), "")
	plan := &mergeTrainPlan{lane: stageLaneTrusted, displayRepo: "acme/widget"}
	kept := c.planDuplicateHolds(context.Background(), plan, stageLaneTrusted, "acme", "widget", "acme/widget", []*gh.PullRequest{human}, func(*gh.PullRequest) string { return "" })
	if plan.claimConflicts != nil {
		t.Fatalf("a claimants list still carrying a closed PR must not hold: %+v", plan.claimConflicts)
	}
	if len(kept) != 1 || kept[0].GetNumber() != 15793 {
		t.Fatalf("kept %v, want the candidate left on its normal path", kept)
	}
	if !strings.Contains(logs.String(), "same-issue claim conflict ended") {
		t.Fatalf("log missing the ended conflict:\n%s", logs.String())
	}

	// The negative case: an other the read confirms open still holds.
	api.mu.Lock()
	delete(api.closed, 15783)
	api.mu.Unlock()
	plan = &mergeTrainPlan{lane: stageLaneTrusted, displayRepo: "acme/widget"}
	kept = c.planDuplicateHolds(context.Background(), plan, stageLaneTrusted, "acme", "widget", "acme/widget", []*gh.PullRequest{human}, func(*gh.PullRequest) string { return "" })
	if h, held := plan.claimConflictOf(15793); !held || h.Other != 15783 || h.Issue != 15773 {
		t.Fatalf("an open other still holds: hold=%+v held=%v", h, held)
	}
	if len(kept) != 0 {
		t.Fatalf("kept %v, want the held candidate out of the trains", kept)
	}
}

// Once the duplicate-fix sweep holds one side of the pair, the other side is
// decided and goes on without a person (hivecommons/hive#26367).
func TestPlanClaimConflictsSkipsHeldDuplicate(t *testing.T) {
	t0 := time.Date(2026, 12, 22, 13, 37, 0, 0, time.UTC)
	survivor, duplicate := claimPR(26161, "hive-app[bot]", "Closes #26064", t0), claimPR(26145, "clubanderson", "Fixes #26064", t0)
	duplicate.Labels = []*gh.Label{{Name: gh.String(hgithub.DuplicatePRLabel)}}
	c := &Engine{}
	claimAtGate(c, stageLaneSelf, survivor)
	plan := &mergeTrainPlan{lane: stageLaneSelf, displayRepo: "o/r"}
	c.planDuplicateHolds(context.Background(), plan, stageLaneSelf, "o", "r", "o/r", []*gh.PullRequest{survivor, duplicate}, func(p *gh.PullRequest) string {
		if p.GetNumber() != 26161 {
			return "label:hold"
		}
		return ""
	})
	if h, held := plan.claimConflictOf(26161); held {
		t.Fatalf("survivor held behind a decided duplicate: %+v", h)
	}
}
