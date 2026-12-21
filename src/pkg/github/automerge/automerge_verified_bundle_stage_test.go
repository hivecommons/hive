package automerge

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#25460: a relay-authored PR whose verified review bundle
// was complete (5/5 perspectives) with an aggregate changes_requested sat at
// stage/050-review-pending with review-gate:awaiting-review-approval, and
// GitHub carried no stage label at all. The stage engine now advances the
// head to its author's fixing stage, and the label is written in the same
// pass: the record and the label can never disagree about where the PR is.
func TestCompleteChangesRequestedBundleWritesTheAuthorStageLabel(t *testing.T) {
	api := &stageAPI{labels: map[string]string{}}
	for _, d := range stagelabels.AllLabelDefs() {
		api.labels[d.Name] = d.Color
	}
	srv := newStageAPI(t, api)
	defer srv.Close()
	clock := &contributorLaneClock{at: time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)}
	e, _, store := newStageEngine(t, srv.URL, clock)
	ctx := context.Background()
	key := stageKey("acme", "widget", 25460)

	const head = "c83e46dc20faa9cd658d576dc36016a3c0e1a152"
	// relayPR is the #25460 shape: a relay-authored PR (the attribution
	// trailer) with no stage label on GitHub.
	relayPR := func(head string, labels ...string) *gh.PullRequest {
		pr := &gh.PullRequest{
			Number: gh.Ptr(25460),
			User:   &gh.User{Login: gh.Ptr("clubanderson")},
			Body:   gh.Ptr("Fix the thing.\n\n-- hive: agent=relay backend=claude model=claude-sonnet-5"),
			Head:   &gh.PullRequestBranch{SHA: gh.Ptr(head)},
			Base:   &gh.PullRequestBranch{Ref: gh.Ptr("main")},
		}
		for _, l := range labels {
			pr.Labels = append(pr.Labels, &gh.Label{Name: gh.Ptr(l)})
		}
		setStagePRTruth(25460, labels...)
		return pr
	}
	// bundle is the verified review bundle's reading of head: complete, and
	// changes_requested, while review-verdicts.json still lags as awaiting.
	bundle := func(bundleHead string, complete bool, verdict string) ContributorLaneVerdict {
		return ContributorLaneVerdict{
			Configured: true, Verdict: "approve",
			VerifiedBundleHead: bundleHead, VerifiedBundleComplete: complete, VerifiedBundleVerdict: verdict,
		}
	}
	pass := func(pr *gh.PullRequest, v ContributorLaneVerdict) stagelabels.Record {
		t.Helper()
		e.recordStage(stageLaneContributor, "acme/widget", "acme", "widget", pr,
			prstage.AutoMergeReasonReviewGatePrefix+prstage.ReviewGateOutcomeAwaiting, false, nil)
		e.noteStageVerdict("acme", "widget", 25460, v)
		e.noteStageRole("acme", "widget", 25460, stagelabels.RoleContributor)
		if _, err := e.ApplyStageLabels(ctx); err != nil {
			t.Fatal(err)
		}
		rec, _ := store.Get(key)
		return rec
	}

	// #25460: correct stage in the record and no stage label before the fix.
	rec := pass(relayPR(head), bundle(head, true, "changes_requested"))
	if rec.Stage != stagelabels.ReturnedToContributor || rec.Reason != stagelabels.LaneReasonChangesRequested {
		t.Fatalf("record = %s %q, want 072 %q", rec.Stage, rec.Reason, stagelabels.LaneReasonChangesRequested)
	}
	// The label is the record: an item can never sit at a stage with no
	// stage label (the #25460 shape).
	if got := addedStageLabels(api); !slices.Equal(got, []string{"stage/072-returned-to-contributor"}) {
		t.Fatalf("label and record disagree: record=%s added stage labels=%v", rec.Stage, got)
	}

	// A new head resets the advance: the old bundle no longer covers it, so
	// the PR waits at 050 under the gate reason and the label follows.
	api.reset()
	rec = pass(relayPR("newhead25460", "stage/072-returned-to-contributor"), bundle(head, true, "changes_requested"))
	if rec.Stage != stagelabels.ReviewPending || rec.Reason != prstage.AutoMergeReasonReviewGatePrefix+prstage.ReviewGateOutcomeAwaiting {
		t.Fatalf("new head record = %s %q, want 050 %q", rec.Stage, rec.Reason, prstage.AutoMergeReasonReviewGatePrefix+prstage.ReviewGateOutcomeAwaiting)
	}
	if got := addedStageLabels(api); !slices.Equal(got, []string{"stage/050-review-pending"}) || !slices.Contains(api.removed, "stage/072-returned-to-contributor") {
		t.Fatalf("new head: added stage labels=%v removed=%v, want 050 added and 072 removed", got, api.removed)
	}

	// Partial coverage keeps today's wait: the review is not a decision yet.
	api.reset()
	rec = pass(relayPR("newhead25460", "stage/050-review-pending"), bundle("newhead25460", false, "changes_requested"))
	if rec.Stage != stagelabels.ReviewPending || len(addedStageLabels(api)) != 0 {
		t.Fatalf("partial bundle advanced: record=%s added stage labels=%v", rec.Stage, addedStageLabels(api))
	}

	// A complete approve bundle keeps today's behaviour too.
	api.reset()
	rec = pass(relayPR("newhead25460", "stage/050-review-pending"), bundle("newhead25460", true, "approve"))
	if rec.Stage != stagelabels.ReviewPending || len(addedStageLabels(api)) != 0 {
		t.Fatalf("approve bundle changed the route: record=%s added stage labels=%v", rec.Stage, addedStageLabels(api))
	}
}

// addedStageLabels flattens and sorts the stage/* labels the fake API was
// asked to add this pass.
func addedStageLabels(api *stageAPI) []string {
	api.mu.Lock()
	defer api.mu.Unlock()
	var out []string
	for _, group := range api.added {
		for _, l := range group {
			if strings.HasPrefix(l, "stage/") {
				out = append(out, l)
			}
		}
	}
	slices.Sort(out)
	return out
}
