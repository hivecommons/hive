package github

import (
	"context"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#25950: the reviewer lane offered heads the external verdict
// route then refused, so the review was run in full, recorded nowhere and
// offered again on the next poll. The lane now withholds on
// ExternalVerdictHeadRefusal. These tests pin that it answers exactly what
// SubmitExternalVerdict answers for the same PR, caller and CI state, so the
// two cannot drift.

// headRefusalEntry builds the queue entry the lane would see for one PR, with
// the same author and failing checks the route is given.
func headRefusalEntry(t *testing.T, repo, author string, failing []string) ReviewQueueEntry {
	t.Helper()
	pr := PullRequest{
		Repo: repo, Number: 1, Title: "fix: something", Author: author,
		HeadSHA: externalTestHead, CIStatus: reviewCIStatusSuccess,
		CreatedAt: reviewQueueTestNow.Add(-time.Hour),
	}
	if len(failing) > 0 {
		pr.CIStatus = reviewCIStatusFailure
		pr.FailingChecks = failing
		pr.Protection = &ProtectionFacts{RequiredChecksKnown: true}
	}
	q := BuildReviewQueue([]PullRequest{pr}, ReviewQueueOptions{Now: reviewQueueTestNow})
	if len(q) != 1 {
		t.Fatalf("queue = %d entries, want 1", len(q))
	}
	return q[0]
}

func TestExternalVerdictHeadRefusalMatchesTheVerdictRoute(t *testing.T) {
	cases := []struct {
		name    string
		repo    string
		login   string
		author  string
		owner   bool
		failing []string
		want    ExternalVerdictStatus // "" = admitted
	}{
		{name: "green head, another author", repo: "o/r", login: "granted", author: "someone"},
		{name: "red gating check", repo: "o/r", login: "granted", author: "someone", failing: []string{"unit"}, want: ExternalVerdictRefusedRedCI},
		{name: "reviewer authored the PR", repo: "o/r", login: "granted", author: "Granted", want: ExternalVerdictRefusedAuthor},
		{name: "owner reviews its own PR", repo: "o/r", login: "granted", author: "granted", owner: true},
		{name: "owner's own PR is still refused when red", repo: "o/r", login: "granted", author: "granted", owner: true, failing: []string{"unit"}, want: ExternalVerdictRefusedRedCI},
		{name: "repository outside the grant", repo: "o/other", login: "granted", author: "someone", want: ExternalVerdictRefusedUnauthorized},
		{name: "no grant at all", repo: "o/r", login: "stranger", author: "someone", want: ExternalVerdictRefusedUnauthorized},
		{name: "ungranted repo outranks a red head", repo: "o/other", login: "granted", author: "someone", failing: []string{"unit"}, want: ExternalVerdictRefusedUnauthorized},
		{name: "own PR outranks a red head", repo: "o/r", login: "granted", author: "granted", failing: []string{"unit"}, want: ExternalVerdictRefusedAuthor},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newExternalVerdictTestClient(t, ReviewedPR{HeadSHA: externalTestHead, Author: tc.author, Base: "v6"})
			h.client.SetExternalVerdictOwnerFunc(func(string) bool { return tc.owner })
			stubExternalVerdictRed(t, tc.failing)

			entry := headRefusalEntry(t, tc.repo, tc.author, tc.failing)
			got, refused := h.client.ExternalVerdictHeadRefusal(tc.login, entry)
			if refused != (tc.want != "") || got != tc.want {
				t.Fatalf("ExternalVerdictHeadRefusal = %q refused=%v, want %q", got, refused, tc.want)
			}

			// The route itself, for the same PR, caller and CI state.
			out, err := h.client.SubmitExternalVerdict(context.Background(),
				externalRequest(tc.repo, 1, tc.login, externalReport(t, tc.repo, 1, "security", "approve", externalTestHead)))
			if err != nil {
				t.Fatalf("SubmitExternalVerdict error = %v", err)
			}
			if tc.want == "" {
				if !out.OK {
					t.Fatalf("the lane offers this head but the route refused it: %+v", out)
				}
				return
			}
			if out.OK || out.Status != tc.want {
				t.Fatalf("route outcome = %+v, want the %q refusal the lane withholds on", out, tc.want)
			}
		})
	}
}

// A caller with no identity is refused by the route before anything else, so
// the lane has nothing to offer it either.
func TestExternalVerdictHeadRefusalUnknownCaller(t *testing.T) {
	h := newExternalVerdictTestClient(t, ReviewedPR{HeadSHA: externalTestHead, Author: "someone"})
	got, refused := h.client.ExternalVerdictHeadRefusal("  ", headRefusalEntry(t, "o/r", "someone", nil))
	if !refused || got != ExternalVerdictRefusedUnauthorized {
		t.Fatalf("refusal = %q refused=%v, want unauthorized", got, refused)
	}
}

// The route refuses only a DEFINITELY red head. Pending checks, and failures
// the merge policy ignores, must stay reviewable on the lane too.
func TestReworkRequiredOnlyForAGatingFailure(t *testing.T) {
	opened := reviewQueueTestNow.Add(-time.Hour)
	prs := []PullRequest{
		{Repo: "acme/app", Number: 1, Title: "red", Author: "a", HeadSHA: "h1", CIStatus: reviewCIStatusFailure,
			FailingChecks: []string{"unit"}, Protection: &ProtectionFacts{RequiredChecksKnown: true}, CreatedAt: opened},
		{Repo: "acme/app", Number: 2, Title: "pending", Author: "a", HeadSHA: "h2", CIStatus: "pending", CreatedAt: opened},
		{Repo: "acme/app", Number: 3, Title: "report only", Author: "a", HeadSHA: "h3", CIStatus: reviewCIStatusFailure,
			FailingChecks: []string{"dupl (report only)"}, Protection: &ProtectionFacts{RequiredChecksKnown: true}, CreatedAt: opened},
		{Repo: "acme/app", Number: 4, Title: "green", Author: "a", HeadSHA: "h4", CIStatus: reviewCIStatusSuccess, CreatedAt: opened},
	}
	want := map[int]bool{1: true, 2: false, 3: false, 4: false}
	q := BuildReviewQueue(prs, ReviewQueueOptions{Now: reviewQueueTestNow})
	if len(q) != len(prs) {
		t.Fatalf("queue = %d entries, want %d", len(q), len(prs))
	}
	for _, e := range q {
		if got := e.ReworkRequired(); got != want[e.Number] {
			t.Errorf("#%d (%s) ReworkRequired = %v, want %v", e.Number, e.Title, got, want[e.Number])
		}
	}
	if externalVerdictRedHead(nil) || externalVerdictRedHead([]string{}) || !externalVerdictRedHead([]string{"unit"}) {
		t.Fatal("externalVerdictRedHead must be true exactly when a gating check is named")
	}
}

// Every stage in the table is classified: the three author-must-act repair
// stages and the PR decision park are out of review, everything else (050
// review-pending above all) leaves the head with the reviewers.
func TestOutOfReviewStageCoversTheStageTable(t *testing.T) {
	out := map[stagelabels.Stage]bool{
		stagelabels.Fixing:                true,
		stagelabels.NeedsAuthor:           true,
		stagelabels.ReturnedToContributor: true,
		stagelabels.NeedsDecision:         true,
	}
	for _, d := range stagelabels.Table {
		entry := ReviewQueueEntry{Stage: &ReviewQueueStage{Stage: d.Stage.String()}}
		name, got := entry.OutOfReviewStage()
		if got != out[d.Stage] {
			t.Errorf("stage %s out of review = %v, want %v", d.Stage, got, out[d.Stage])
		}
		if name != d.Stage.String() {
			t.Errorf("stage %s reported as %q", d.Stage, name)
		}
	}
	padded := ReviewQueueEntry{Stage: &ReviewQueueStage{Stage: " " + stagelabels.ReturnedToContributor.String() + " "}}
	if _, got := padded.OutOfReviewStage(); !got {
		t.Error("a padded stage name must still match the table")
	}
}

// A PR the engine has not staged yet, and one whose recorded stage is no
// longer in the table, stay reviewable: withholding them would starve a PR
// of review on a hive with the stage engine off.
func TestOutOfReviewStageLeavesUnstagedPRsReviewable(t *testing.T) {
	for name, entry := range map[string]ReviewQueueEntry{
		"no stage record": {},
		"empty stage":     {Stage: &ReviewQueueStage{}},
		"unknown stage":   {Stage: &ReviewQueueStage{Stage: "999-retired"}},
		"the none stage":  {Stage: &ReviewQueueStage{Stage: stagelabels.None.String()}},
	} {
		if stage, out := entry.OutOfReviewStage(); out || stage != "" {
			t.Errorf("%s: out of review = %v (%q), want reviewable", name, out, stage)
		}
	}
}

// hivecommons/hive#27633: whose name is on a commit says nothing about the
// change, so the sign-off gate never takes a head out of review.
func TestSignoffGateDoesNotHoldTheReview(t *testing.T) {
	for _, stage := range []stagelabels.Stage{stagelabels.NeedsAuthor, stagelabels.ReturnedToContributor, stagelabels.NeedsDecision} {
		e := ReviewQueueEntry{Stage: &ReviewQueueStage{Stage: stage.String(), Reason: stagelabels.LaneReasonHiveSignoffAttribution}}
		if name, out := e.OutOfReviewStage(); out {
			t.Errorf("%s on the sign-off gate is withheld from review", name)
		}
		e.Stage.Reason = stagelabels.LaneReasonAdoptionStalledPrefix + stagelabels.LaneReasonHiveSignoffAttribution
		if name, out := e.OutOfReviewStage(); out {
			t.Errorf("%s on an adoption stalled on the sign-off gate is withheld from review", name)
		}
		e.Stage.Reason = stagelabels.LaneReasonDCOMissing
		if _, out := e.OutOfReviewStage(); !out {
			t.Errorf("%s for another reason is offered for review", stage)
		}
	}

	if e := headRefusalEntry(t, "o/r", "someone", []string{SquashSignoffCheck}); e.ReviewState == ReviewQueueStateReworkRequired {
		t.Errorf("a red %q check sent the head to rework", SquashSignoffCheck)
	}
	if e := headRefusalEntry(t, "o/r", "someone", []string{SquashSignoffCheck, "unit"}); e.ReviewState != ReviewQueueStateReworkRequired {
		t.Errorf("review state = %q, want rework for the red unit check", e.ReviewState)
	}
}
