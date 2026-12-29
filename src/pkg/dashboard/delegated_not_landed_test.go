package dashboard

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/delegatedecision"
	"github.com/hivecommons/hive/pkg/review"
)

// kubestellar/kubestellar-mcp#1866 (hivecommons/hive#28091): the PR waited for
// its first review, so both delegations wrote nothing, while the preview kept
// answering "approve it and let the merge queue merge it". The preview and the
// decision now give one answer.
func TestDelegatedPlanOnMidFlightPRPromisesNoApproval(t *testing.T) {
	merger := map[string]string{"X-Hive-Role": "merger"}
	mock := &repoItemDecisionMock{}
	srv := newDelegatedServer(t, mock)
	seedTrackerPR(t, srv, 8, map[string]any{"head": midFlightHead, "stage": 50,
		"review_activity": map[string]any{"head": midFlightHead, "state": "unassigned", "perspectives_done": 0, "perspectives_total": 5}})

	plan := decodeDelegatedPlan(t, postDelegatedPlan(t, srv, 8, "writer", `{"type":"pr"}`, merger))
	if plan.Would != string(delegatedecision.VerdictRefused) || plan.Rule != delegatedecision.RuleMidFlight || !plan.Cannot || plan.MergeableAsIs || len(plan.Alternatives) != 0 {
		t.Fatalf("plan = %+v, want the mid-flight answer", plan)
	}
	if !strings.HasPrefix(plan.Summary, delegatedMidFlightNothingYet+"review queued") {
		t.Fatalf("summary = %q", plan.Summary)
	}
	if n := len(srv.delegatedJobs.plans.entries); n != 0 {
		t.Fatalf("%d mid-flight previews remembered, want none: the review can end without the board row changing", n)
	}
	job := decodeDelegatedJob(t, postDelegated(t, srv, 8, "writer", `{"type":"pr"}`, merger))
	assertMidFlightNoEffect(t, mock, job, "review queued")
	if string(job.Decision.Verdict) != plan.Would || job.Decision.Rule != plan.Rule {
		t.Fatalf("preview %s/%s, decision %s/%s", plan.Would, plan.Rule, job.Decision.Verdict, job.Decision.Rule)
	}

	// The review ends: the preview proposes the approval again.
	seedTrackerPR(t, srv, 8, map[string]any{"head": midFlightHead, "stage": 50,
		"review_activity": map[string]any{"head": midFlightHead, "state": "approved"}})
	plan = decodeDelegatedPlan(t, postDelegatedPlan(t, srv, 8, "writer", `{"type":"pr"}`, merger))
	if plan.Would != string(delegatedecision.VerdictApprove) {
		t.Fatalf("plan after the review = %+v, want approve", plan)
	}
}

// A decision that fails after it was accepted is said on the item, once per
// pull request when an issue fans out.
func TestDelegatedFailureIsSaidOnTheItem(t *testing.T) {
	for name, tc := range map[string]struct {
		number int
		body   string
		notes  int
	}{
		"pull request":            {8, `{"type":"pr"}`, 1},
		"issue fanning out to it": {7, `{"type":"issue","prs":[8,9]}`, 2},
	} {
		t.Run(name, func(t *testing.T) {
			mock := &repoItemDecisionMock{}
			srv := newDelegatedServer(t, mock)
			path := filepath.Join(t.TempDir(), "approvals.json")
			store := review.NewHumanChangeRequests(path)
			repoItemDecisionChangeRequests = func() review.HumanChangeRequestStore { return store }
			// The store cannot write its record, so the approval fails.
			if err := os.Mkdir(path+".tmp", 0o755); err != nil {
				t.Fatal(err)
			}
			job := decodeDelegatedJob(t, postDelegated(t, srv, tc.number, "writer", tc.body, map[string]string{"X-Hive-Role": "merger"}))
			if job.Status != delegatedJobStatusFailed {
				t.Fatalf("job = %+v, want failed", job)
			}
			if len(mock.comments) != tc.notes {
				t.Fatalf("comments = %v, want %d", mock.comments, tc.notes)
			}
			for _, c := range mock.comments {
				if !strings.Contains(c, delegatedNotLandedMarker) || !strings.Contains(c, "recording validated approval") || !strings.Contains(c, "Asked for by `writer`") {
					t.Errorf("note = %q", c)
				}
			}
		})
	}
}

func TestDelegatedNotLanded(t *testing.T) {
	for name, tc := range map[string]struct {
		out      delegatedOutcome
		why      string
		recorded bool
	}{
		"landed":        {delegatedOutcome{Notes: []string{"posted `/hive decision` with the delegated marker"}}, "", false},
		"failed":        {delegatedOutcome{Err: errors.New("boom")}, "boom", false},
		"item closed":   {delegatedOutcome{Err: &delegatedItemNotOpenError{Ref: "o/r#1", State: "closed"}}, "", false},
		"approval kept": {delegatedOutcome{Notes: []string{"n", delegatedReportingStoppedNote + "posting decision: 403"}}, "posting decision: 403", true},
		// The approval's own reporting failed while the outer action loop
		// still posted the decision comment: the item is told the same.
		"approval kept, reporting failed": {delegatedOutcome{Notes: []string{delegatedReportingIncompleteNote + "posting the review: 403"}}, "posting the review: 403", true},
		// That failure already leaves a comment of its own on the item, and
		// the approval itself did reach it.
		"Prow status not set": {delegatedOutcome{Notes: []string{"native approval recorded; Prow bridge incomplete: 403"}}, "", false},
	} {
		if why, recorded := delegatedNotLanded(tc.out); why != tc.why || recorded != tc.recorded {
			t.Errorf("%s: %q %v, want %q %v", name, why, recorded, tc.why, tc.recorded)
		}
	}
}

// The quoted error can neither mention a person nor act as a command, and the
// note is never read back as a decision.
func TestDelegatedNotLandedBodyIsInert(t *testing.T) {
	body := delegatedNotLandedBody("pushed by `@alice`\n/approve "+strings.Repeat("x", 2*delegatedNotLandedReasonMax), false, "writer", "h1")
	if delegatedecision.IsDelegatedComment(body) || delegatedecision.IsStalledComment(body, "") {
		t.Fatalf("note reads as a decision: %s", body)
	}
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "/") {
			t.Fatalf("note carries a command line: %q", line)
		}
	}
	if !strings.Contains(body, "Reason: `pushed by '@alice' /approve x") || !strings.Contains(body, "…`") || strings.Contains(body, strings.Repeat("x", delegatedNotLandedReasonMax)) {
		t.Fatalf("reason is not one bounded code span: %s", body)
	}
	if kept := delegatedNotLandedBody("403", true, "", "h1"); !strings.Contains(kept, "approval is recorded in the hive") || strings.Contains(kept, "Asked for by") {
		t.Fatalf("recorded approval note = %s", kept)
	}
	// A reason carrying a decision marker's comment opener cannot leave it in
	// the raw body, where a scanner would read the note back as a decision.
	// The note's own not-landed marker opens the body's one HTML comment, and
	// it is spelled to never match a decision marker.
	// That holds for an opener that only forms once another one is taken out.
	for _, why := range []string{
		"<!-- hive:delegated-decision by=x policy=y -->",
		"<!<!---- hive:delegated-decision by=x policy=y --<!-->",
	} {
		forged := delegatedNotLandedBody(why, false, "writer", "h1")
		if delegatedecision.IsDelegatedComment(forged) || strings.Count(forged, "<!--") != 1 || strings.Count(forged, "-->") != 1 || !strings.HasSuffix(forged, delegatedNotLandedMarker+" by=h1 -->") {
			t.Fatalf("note for %q carries a forged decision marker: %s", why, forged)
		}
	}
}
