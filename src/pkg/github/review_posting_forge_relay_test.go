package github

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/review"
)

// Tests for the review-posting admission and the exported relay helpers of
// hivecommons/hive#22074: AuthorizeReviewPosting (the dispatch binding, the
// advisory rule and the author rule a review that posts to a forge passes),
// RecordAdmittedReviewVerdict, and the wrappers the forge request relay
// reads the GitHub relays' logic through.

// withVerdictAuditLog points the verdict writer's audit lookup at a file the
// test writes, so the author rule's audit fallback is exercised without
// /data.
func withVerdictAuditLog(t *testing.T, lines ...string) {
	t.Helper()
	prev := reviewVerdictAuditPath
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	reviewVerdictAuditPath = path
	t.Cleanup(func() { reviewVerdictAuditPath = prev })
}

// postingRequest is a review event that posts, for o/r#1.
func postingRequest(agent string) ReviewRequest {
	return ReviewRequest{Repo: "o/r", Number: 1, Event: "approve", Body: "clean", Agent: agent}
}

func TestAuthorizeReviewPosting(t *testing.T) {
	t.Run("bound to a dispatch row", func(t *testing.T) {
		withVerdictDispatchState(t, review.DispatchState{Pending: []review.PendingReview{
			{Repo: "o/r", Number: 1, HeadSHA: headMoveH2, Perspective: review.PerspectiveCorrectness, Agent: "reviewer", AuthorAgent: "worker"},
		}})
		withVerdictAuditLog(t)
		c := forgeVerdictClient(&fakeReviewedPRReader{pr: ReviewedPR{HeadSHA: headMoveH2}})

		if refusal, err := c.AuthorizeReviewPosting(context.Background(), postingRequest("reviewer")); refusal != "" || err != nil {
			t.Fatalf("refusal = %q, err = %v, want an admitted review", refusal, err)
		}
	})
	t.Run("bound through the reviewer role", func(t *testing.T) {
		withVerdictDispatchState(t, review.DispatchState{Pending: []review.PendingReview{
			{Repo: "o/r", Number: 1, HeadSHA: headMoveH2, Perspective: review.PerspectiveCorrectness, Agent: "another-reviewer", AuthorAgent: "worker"},
		}})
		withVerdictAuditLog(t)
		c := forgeVerdictClient(&fakeReviewedPRReader{pr: ReviewedPR{HeadSHA: headMoveH2}})

		if refusal, err := c.AuthorizeReviewPosting(context.Background(), postingRequest("reviewer")); refusal != "" || err != nil {
			t.Fatalf("refusal = %q, err = %v, want an admitted review via the reviewer role", refusal, err)
		}
	})
	t.Run("stale recent row is not a binding", func(t *testing.T) {
		withVerdictDispatchState(t, review.DispatchState{Recent: []review.RecentReview{
			{Repo: "o/r", Number: 1, HeadSHA: headMoveH2, Perspective: review.PerspectiveCorrectness, Agent: "another-reviewer", AuthorAgent: "worker", Confirmed: time.Now().UTC().Add(-3 * review.RecentDispatchTTL)},
		}})
		withVerdictAuditLog(t)
		c := forgeVerdictClient(&fakeReviewedPRReader{pr: ReviewedPR{HeadSHA: headMoveH2}})

		// No row binds, so the advisory rule applies: a reviewer lane with a
		// head is admitted.
		if refusal, err := c.AuthorizeReviewPosting(context.Background(), postingRequest("reviewer")); refusal != "" || err != nil {
			t.Fatalf("refusal = %q, err = %v, want the advisory admission", refusal, err)
		}
	})
	t.Run("the author's lane is refused on a row", func(t *testing.T) {
		withVerdictDispatchState(t, review.DispatchState{Pending: []review.PendingReview{
			{Repo: "o/r", Number: 1, HeadSHA: headMoveH2, Perspective: review.PerspectiveCorrectness, Agent: "reviewer", AuthorAgent: "reviewer"},
		}})
		withVerdictAuditLog(t)
		c := forgeVerdictClient(&fakeReviewedPRReader{pr: ReviewedPR{HeadSHA: headMoveH2}})

		refusal, err := c.AuthorizeReviewPosting(context.Background(), postingRequest("reviewer"))
		if err != nil {
			t.Fatalf("err = %v, want a refusal", err)
		}
		if !strings.Contains(refusal, "authored this pull request") {
			t.Fatalf("refusal = %q, want the author rule", refusal)
		}
	})
	t.Run("the author's lane is refused without a row", func(t *testing.T) {
		withVerdictDispatchState(t, review.DispatchState{})
		withVerdictAuditLog(t, `{"ts":"`+time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)+`","action":"agent_pr_created","agent":"reviewer","detail":"repo=o/r, number=1, url=u"}`)
		c := forgeVerdictClient(&fakeReviewedPRReader{pr: ReviewedPR{HeadSHA: headMoveH2}})

		refusal, err := c.AuthorizeReviewPosting(context.Background(), postingRequest("reviewer"))
		if err != nil {
			t.Fatalf("err = %v, want a refusal", err)
		}
		if !strings.Contains(refusal, "authored this pull request") {
			t.Fatalf("refusal = %q, want the author rule from the audit entry", refusal)
		}
	})
	t.Run("a non-reviewer without a row is refused", func(t *testing.T) {
		withVerdictDispatchState(t, review.DispatchState{})
		withVerdictAuditLog(t)
		c := forgeVerdictClient(&fakeReviewedPRReader{pr: ReviewedPR{HeadSHA: headMoveH2}})

		refusal, err := c.AuthorizeReviewPosting(context.Background(), postingRequest("docs-writer"))
		if err != nil {
			t.Fatalf("err = %v, want a refusal", err)
		}
		if !strings.Contains(refusal, "only a reviewer lane may review") {
			t.Fatalf("refusal = %q, want the advisory rule", refusal)
		}
	})
	t.Run("a headless pull request is refused", func(t *testing.T) {
		withVerdictDispatchState(t, review.DispatchState{})
		withVerdictAuditLog(t)
		c := forgeVerdictClient(&fakeReviewedPRReader{pr: ReviewedPR{}})

		refusal, err := c.AuthorizeReviewPosting(context.Background(), postingRequest("reviewer"))
		if err != nil {
			t.Fatalf("err = %v, want a refusal", err)
		}
		if !strings.Contains(refusal, "no head SHA") {
			t.Fatalf("refusal = %q, want the head requirement", refusal)
		}
	})
	t.Run("a failed pull request read is transient", func(t *testing.T) {
		withVerdictDispatchState(t, review.DispatchState{})
		withVerdictAuditLog(t)
		c := forgeVerdictClient(&erroringReviewedPRReader{err: errors.New("forge unavailable")})

		if refusal, err := c.AuthorizeReviewPosting(context.Background(), postingRequest("reviewer")); refusal != "" || err == nil {
			t.Fatalf("refusal = %q, err = %v, want a transient error", refusal, err)
		}
	})
	t.Run("no reader fails closed", func(t *testing.T) {
		withVerdictDispatchState(t, review.DispatchState{})
		withVerdictAuditLog(t)
		c := NewReviewVerdictClient(nil, testLogger())
		c.reviewerAgent = func(agent string) bool { return agent == "reviewer" }

		if _, err := c.AuthorizeReviewPosting(context.Background(), postingRequest("reviewer")); !errors.Is(err, ErrNoGitHubClient) {
			t.Fatalf("err = %v, want ErrNoGitHubClient", err)
		}
	})
	t.Run("a report for another pull request is refused", func(t *testing.T) {
		withVerdictDispatchState(t, review.DispatchState{})
		withVerdictAuditLog(t)
		c := forgeVerdictClient(&fakeReviewedPRReader{pr: ReviewedPR{HeadSHA: headMoveH2}})
		req := postingRequest("reviewer")
		req.Report = validVerdictJSONWithHead(t, "o/r", 2, "correctness", "approve", headMoveH2)

		refusal, err := c.AuthorizeReviewPosting(context.Background(), req)
		if err != nil {
			t.Fatalf("err = %v, want a refusal", err)
		}
		if !strings.Contains(refusal, "does not match the reviewed pull request") {
			t.Fatalf("refusal = %q, want the target match", refusal)
		}
	})
	t.Run("a report that does not validate is refused", func(t *testing.T) {
		withVerdictDispatchState(t, review.DispatchState{})
		withVerdictAuditLog(t)
		c := forgeVerdictClient(&fakeReviewedPRReader{pr: ReviewedPR{HeadSHA: headMoveH2}})
		req := postingRequest("reviewer")
		req.Report = `{"verdict":"approve"}`

		refusal, err := c.AuthorizeReviewPosting(context.Background(), req)
		if err != nil {
			t.Fatalf("err = %v, want a refusal", err)
		}
		if !strings.Contains(refusal, "does not validate") {
			t.Fatalf("refusal = %q, want the validation refusal", refusal)
		}
	})
	t.Run("a row for another lane does not bind a non-reviewer", func(t *testing.T) {
		withVerdictDispatchState(t, review.DispatchState{Pending: []review.PendingReview{
			{Repo: "o/r", Number: 1, HeadSHA: headMoveH2, Perspective: review.PerspectiveCorrectness, Agent: "reviewer", AuthorAgent: "worker"},
		}})
		withVerdictAuditLog(t)
		c := forgeVerdictClient(&fakeReviewedPRReader{pr: ReviewedPR{HeadSHA: headMoveH2}})

		refusal, err := c.AuthorizeReviewPosting(context.Background(), postingRequest("docs-writer"))
		if err != nil {
			t.Fatalf("err = %v, want a refusal", err)
		}
		if !strings.Contains(refusal, "only a reviewer lane may review") {
			t.Fatalf("refusal = %q, want the advisory rule", refusal)
		}
	})
	t.Run("a fresh recent row binds", func(t *testing.T) {
		withVerdictDispatchState(t, review.DispatchState{Recent: []review.RecentReview{
			{Repo: "o/r", Number: 1, HeadSHA: headMoveH2, Perspective: review.PerspectiveCorrectness, Agent: "reviewer", AuthorAgent: "worker", Confirmed: time.Now().UTC()},
			{Repo: "o/r", Number: 1, HeadSHA: headMoveH2, Perspective: review.PerspectiveCorrectness, Agent: "reviewer", AuthorAgent: "reviewer", Confirmed: time.Now().UTC()},
		}})
		withVerdictAuditLog(t)
		c := forgeVerdictClient(&fakeReviewedPRReader{pr: ReviewedPR{HeadSHA: headMoveH2}})

		// The first row binds and admits; the author row after it is never
		// considered, exactly as the verdict writer ranks rows.
		if refusal, err := c.AuthorizeReviewPosting(context.Background(), postingRequest("reviewer")); refusal != "" || err != nil {
			t.Fatalf("refusal = %q, err = %v, want an admitted review", refusal, err)
		}
	})
	t.Run("a row without an author falls back to the audit log", func(t *testing.T) {
		withVerdictDispatchState(t, review.DispatchState{Pending: []review.PendingReview{
			{Repo: "o/r", Number: 1, HeadSHA: headMoveH2, Perspective: review.PerspectiveCorrectness, Agent: "reviewer"},
		}})
		withVerdictAuditLog(t, `{"ts":"`+time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)+`","action":"agent_pr_created","agent":"reviewer","detail":"repo=o/r, number=1, url=u"}`)
		c := forgeVerdictClient(&fakeReviewedPRReader{pr: ReviewedPR{HeadSHA: headMoveH2}})

		refusal, err := c.AuthorizeReviewPosting(context.Background(), postingRequest("reviewer"))
		if err != nil {
			t.Fatalf("err = %v, want a refusal", err)
		}
		if !strings.Contains(refusal, "authored this pull request") {
			t.Fatalf("refusal = %q, want the author rule from the audit fallback", refusal)
		}
	})
	t.Run("an unreadable dispatch state is transient", func(t *testing.T) {
		prev := review.ReviewDispatchStatePath
		review.ReviewDispatchStatePath = filepath.Join(t.TempDir(), "not-a-file")
		if err := os.Mkdir(review.ReviewDispatchStatePath, 0o700); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { review.ReviewDispatchStatePath = prev })
		withVerdictAuditLog(t)
		c := forgeVerdictClient(&fakeReviewedPRReader{pr: ReviewedPR{HeadSHA: headMoveH2}})

		if refusal, err := c.AuthorizeReviewPosting(context.Background(), postingRequest("reviewer")); refusal != "" || err == nil {
			t.Fatalf("refusal = %q, err = %v, want a transient error", refusal, err)
		}
	})
}

// A review that posted records the verdict it carried, and nothing without
// one.
func TestRecordAdmittedReviewVerdict(t *testing.T) {
	t.Run("with a report", func(t *testing.T) {
		withVerdictDispatchState(t, review.DispatchState{})
		reportDir := withForgeVerdictReportDir(t)
		c := forgeVerdictClient(&fakeReviewedPRReader{pr: ReviewedPR{HeadSHA: headMoveH2, Title: "t", Body: "b"}})
		req := postingRequest("reviewer")
		req.Report = validVerdictJSONWithHead(t, "o/r", 1, "correctness", "approve", headMoveH2)

		c.RecordAdmittedReviewVerdict(context.Background(), req, forgeVerdictRelayNow)

		if got := recordedReports(t, reportDir); len(got) != 1 {
			t.Fatalf("recorded %d reports, want 1", len(got))
		}
	})
	t.Run("without a report", func(t *testing.T) {
		withVerdictDispatchState(t, review.DispatchState{})
		reportDir := withForgeVerdictReportDir(t)
		c := forgeVerdictClient(&fakeReviewedPRReader{pr: ReviewedPR{HeadSHA: headMoveH2}})

		c.RecordAdmittedReviewVerdict(context.Background(), postingRequest("reviewer"), forgeVerdictRelayNow)

		if got := recordedReports(t, reportDir); len(got) != 0 {
			t.Fatalf("recorded %d reports, want none", len(got))
		}
	})
}

// ValidateReviewReports answers the validator's verdict on a report, judged
// against the reporting repository's own perspective set.
func TestValidateReviewReports(t *testing.T) {
	c := forgeVerdictClient(&fakeReviewedPRReader{})
	if err := c.ValidateReviewReports("o/r", validVerdictJSONWithHead(t, "o/r", 1, "correctness", "approve", headMoveH2)); err != nil {
		t.Fatalf("valid report: %v", err)
	}
	if err := c.ValidateReviewReports("o/r", `{"verdict":"approve"}`); err == nil {
		t.Fatal("invalid report: want an error")
	}
	// A perspective only the repo's bound workflow defines is accepted when
	// the per-repo hook names it (#28661), while the hive-wide set would have
	// refused it as undispached.
	c.SetPerspectivesFor(func(repo string) review.PerspectiveSet {
		set, err := review.NewPerspectiveSet([]string{"my-constraints"}, map[string]string{"my-constraints": "focus"})
		if err != nil {
			t.Fatalf("perspective set: %v", err)
		}
		return set
	})
	// "my-constraints" is not a default perspective, so the fixture helper's
	// own validity check — the hive-wide set — would refuse it; build the
	// report from a default-perspective fixture with the name swapped, as
	// TestRecordReviewVerdictUsesTheHivesPerspectiveSet does.
	custom := strings.Replace(validVerdictJSONWithHead(t, "o/r", 1, "correctness", "approve", headMoveH2), `"correctness"`, `"my-constraints"`, 1)
	if err := c.ValidateReviewReports("o/r", custom); err != nil {
		t.Fatalf("workflow-defined perspective refused: %v", err)
	}
	if err := c.ValidateReviewReports("o/r", validVerdictJSONWithHead(t, "o/r", 1, "correctness", "approve", headMoveH2)); err == nil {
		t.Fatal("perspective outside the repo's set: want an error")
	}
}

// The reporter-confirmation close gate over a forge issue read: the same
// human-filed-bug detection and markers as the GitHub path.
func TestReporterConfirmationCloseGateReasonFor(t *testing.T) {
	const gated = "reporter must confirm the fix"
	cases := []struct {
		name       string
		labels     []string
		body       string
		author     string
		authorHive bool
		defaultOn  bool
		want       string
	}{
		{"no bug label", nil, "body", "person", false, false, ""},
		{"hive-authored bug", []string{"kind/bug"}, "body", "hive-bot", true, true, ""},
		{"agent-filed bug with trailer", []string{"kind/bug"}, "finding\n-- hive: agent=worker", "hive-bot", true, false, ""},
		{"human bug, gate off", []string{"kind/bug"}, "body", "person", false, false, ""},
		{"human bug, gate on", []string{"kind/bug"}, "body", "person", false, true, gated},
		{"human bug, opted in", []string{"kind/bug"}, "body", "person", false, false, gated},
		{"human bug, confirmed", []string{"kind/bug"}, "hive: reporter-confirmed", "person", false, true, ""},
		{"human bug, close on merge", []string{"kind/bug"}, "hive: close-on-merge", "person", false, true, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := tc.body
			if tc.want == gated && body == "body" {
				body = "body\nhive: needs-confirmation"
			}
			got := ReporterConfirmationCloseGateReasonFor(tc.labels, body, tc.author, tc.authorHive, tc.defaultOn)
			switch {
			case tc.want == "":
				if got != "" {
					t.Fatalf("reason = %q, want none", got)
				}
			case tc.want == gated:
				if !strings.Contains(got, "reporter confirmation") {
					t.Fatalf("reason = %q, want the confirmation gate", got)
				}
			default:
				if !strings.Contains(got, tc.want) {
					t.Fatalf("reason = %q, want it to contain %q", got, tc.want)
				}
			}
		})
	}
	if marker := ReporterConfirmationRequestMarker(); !strings.HasPrefix(ReporterConfirmationRequestCommentFor("alice"), marker) {
		t.Errorf("the request comment does not start with the marker %q", marker)
	}
	if !strings.Contains(ReporterConfirmationRequestCommentFor("alice"), "@alice") {
		t.Errorf("the request comment does not name the reporter")
	}
	if NeedsReporterConfirmationLabel() == "" {
		t.Error("the confirmation label is empty")
	}
}

// The exported wrappers the forge relay reads the GitHub relays' logic
// through behave as the originals.
func TestForgeRelayExportedHelpers(t *testing.T) {
	t.Run("ReviewEventToAPI", func(t *testing.T) {
		for event, want := range map[string]string{"approve": "APPROVE", "APPROVED": "APPROVE", "request_changes": "REQUEST_CHANGES", "request-changes": "REQUEST_CHANGES", "comment": "COMMENT"} {
			apiEvent, _, ok := ReviewEventToAPI(event)
			if !ok || apiEvent != want {
				t.Errorf("ReviewEventToAPI(%q) = %q, %v, want %q", event, apiEvent, ok, want)
			}
		}
		if _, _, ok := ReviewEventToAPI("resolve_thread"); ok {
			t.Error("resolve_thread must not map to a review verb")
		}
	})
	t.Run("IsResolveThreadEvent", func(t *testing.T) {
		for _, event := range []string{"resolve_thread", "resolve-thread", "resolve", " RESOLVE "} {
			if !IsResolveThreadEvent(event) {
				t.Errorf("IsResolveThreadEvent(%q) = false, want true", event)
			}
		}
		if IsResolveThreadEvent("comment") {
			t.Error("IsResolveThreadEvent(comment) = true, want false")
		}
	})
	t.Run("FoldInlineComments and InlineCommentsShapeError", func(t *testing.T) {
		comments := []ReviewInlineComment{{Path: "a.go", Line: 3, Body: "first"}}
		got := FoldInlineComments("two findings", comments)
		if !strings.Contains(got, "two findings") || !strings.Contains(got, "a.go") || !strings.Contains(got, "first") {
			t.Errorf("folded body = %q, want the summary and the comment", got)
		}
		if FoldInlineComments("only body", nil) != "only body" {
			t.Error("folding without comments must not change the body")
		}
		if reason := InlineCommentsShapeError(comments); reason != "" {
			t.Errorf("shape error = %q, want none", reason)
		}
		if reason := InlineCommentsShapeError([]ReviewInlineComment{{Line: 3, Body: "x"}}); reason == "" {
			t.Error("a comment without a path must be refused")
		}
	})
	t.Run("RedactedQuoteRefusal", func(t *testing.T) {
		if reason := RedactedQuoteRefusal("the token is `[REDACTED]` in the config"); reason == "" {
			t.Error("a quoted redaction must be refused")
		}
		if reason := RedactedQuoteRefusal("plain body about redaction in prose"); reason != "" {
			t.Errorf("prose must pass, got %q", reason)
		}
	})
	t.Run("ReviewLabelGateAdmits", func(t *testing.T) {
		c := forgeVerdictClient(&fakeReviewedPRReader{pr: ReviewedPR{HeadSHA: headMoveH2, Labels: []string{"hive-review"}}})
		c.SetReviewRequireLabels(func() []string { return []string{"hive-review"} })
		if ok, err := c.ReviewLabelGateAdmits(context.Background(), "o/r", 1); err != nil || !ok {
			t.Fatalf("admits = %v, %v, want true", ok, err)
		}
		c.SetReviewRequireLabels(func() []string { return []string{"other"} })
		if ok, err := c.ReviewLabelGateAdmits(context.Background(), "o/r", 1); err != nil || ok {
			t.Fatalf("admits = %v, %v, want false", ok, err)
		}
	})
	t.Run("EditPRBodyDigest and ContributorCommentBody", func(t *testing.T) {
		if got := EditPRBodyDigest("body"); len(got) != 16 || got != EditPRBodyDigest("body") {
			t.Errorf("digest = %q, want a stable short digest", got)
		}
		if ContributorCommentBody("kept") != "kept" {
			t.Error("a non-empty body must pass through")
		}
		if ContributorCommentBody(" ") == " " {
			t.Error("an empty body must get the fallback text")
		}
	})
	t.Run("audit records", func(t *testing.T) {
		rec := AgentPRCreatedAuditRecord(InvocationMeta{Agent: "worker"}, "o/r", 7, "u", true)
		if rec.Action != AuditActionAgentPRCreated || rec.Agent != "worker" || rec.Target != 7 || !strings.Contains(rec.Detail, "repo=o/r") {
			t.Errorf("AgentPRCreatedAuditRecord = %+v", rec)
		}
		rec = IssueClaimedAuditRecord("worker", "o/r", 5)
		if rec.Action != AuditActionIssueClaimed || rec.Target != 5 {
			t.Errorf("IssueClaimedAuditRecord = %+v", rec)
		}
		rec = IssueClosedAuditRecord("worker", "o/r", 5, false)
		if rec.Action != AuditActionIssueClosed {
			t.Errorf("IssueClosedAuditRecord = %+v", rec)
		}
		rec = IssueClosedAuditRecord("worker", "o/r", 5, true)
		if rec.Action != AuditActionPRClosed || !strings.Contains(rec.Detail, "path=relay") {
			t.Errorf("IssueClosedAuditRecord(PR) = %+v", rec)
		}
		rec = AgentPREditedAuditRecord("worker", "o/r", 5, []string{"title", "body"}, "sha")
		if rec.Action != AuditActionAgentPREdited || !strings.Contains(rec.Detail, "edited=title body") || !strings.Contains(rec.Detail, "body_sha256=sha") {
			t.Errorf("AgentPREditedAuditRecord = %+v", rec)
		}
		rec = AgentPRReviewedAuditRecord("reviewer", "o/r", 7, "approved")
		if rec.Action != AuditActionPRReviewed || !strings.Contains(rec.Detail, "state=approved") {
			t.Errorf("AgentPRReviewedAuditRecord = %+v", rec)
		}
		rec = PRMergedByRelayAuditRecord("worker", "o/r", 7, "squash", "sha")
		if rec.Action != AuditActionPRMerged || !strings.Contains(rec.Detail, "path=relay") {
			t.Errorf("PRMergedByRelayAuditRecord = %+v", rec)
		}
		rec = ReviewLabelGateRefusedAuditRecord("reviewer", "o/r", 7, "approve", []string{"lgtm"})
		if rec.Action != AuditActionReviewLabelGateRefused || !strings.Contains(rec.Detail, "require_labels=lgtm") {
			t.Errorf("ReviewLabelGateRefusedAuditRecord = %+v", rec)
		}
	})
}
