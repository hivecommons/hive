package main

import (
	"context"
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

// The request kinds the forge relay serves since hivecommons/hive#22074:
// claim, close and edit_pr on the issue queue, the review events that post
// to the forge, and merge requests. Each harness follows the relay's
// fake-server pattern: the forge writes are recorded by fakeRelayWriter, the
// reads by fakeReadAPI.

// issueKindsHarness is a relay whose issue queue serves claim, close and
// edit_pr: the issue and change-request reads come from a fake Forgejo.
type issueKindsHarness struct {
	*relayHarness
	api *fakeReadAPI
	crs []forge.ChangeRequest
}

func newIssueKindsHarness(t *testing.T) *issueKindsHarness {
	t.Helper()
	h := &issueKindsHarness{relayHarness: newRelayHarness(t), api: &fakeReadAPI{
		issue: forge.IssueView{Number: 5, Title: "Broken widget rendering", Body: "Steps to reproduce.", State: "open", Author: "person"},
	}}
	prev := forgeReadAPIForRepo
	t.Cleanup(func() { forgeReadAPIForRepo = prev })
	forgeReadAPIForRepo = func(*config.Config, string) (forge.ReadAPI, error) { return h.api, nil }
	prevCRs := forgeRepoOpenChangeRequests
	t.Cleanup(func() { forgeRepoOpenChangeRequests = prevCRs })
	forgeRepoOpenChangeRequests = func(context.Context, *config.Config, string) ([]forge.ChangeRequest, error) {
		return h.crs, nil
	}
	return h
}

// openedByRelay records that the relay itself opened repo#number and lists
// it among the repo's open change requests.
func (h *issueKindsHarness) openedByRelay(t *testing.T, repo string, number int) {
	t.Helper()
	if err := recordForgeOpened(h.relay.openedPath, forgeOpenedKey(h.cfg, repo, number, "fix-1")); err != nil {
		t.Fatal(err)
	}
	h.crs = append(h.crs, forge.ChangeRequest{Number: number, SourceBranch: "fix-1", State: "open"})
}

func claimRequest() github.IssueRequest {
	return github.IssueRequest{Kind: "claim", Repo: "widgets", Number: 5, Agent: "worker"}
}

// A claim applies the lane's claimed-by label after the claim-target gates.
func TestForgeRelayClaim(t *testing.T) {
	t.Run("served", func(t *testing.T) {
		h := newIssueKindsHarness(t)
		path := writeRelayRequest(t, h.relay.issueDir, "c.json", claimRequest())
		h.relay.scanOnce(context.Background())

		var resp github.IssueResponse
		readRelayResult(t, path, &resp)
		if !resp.OK || resp.Number != 5 {
			t.Fatalf("resp = %+v, want a served claim", resp)
		}
		assertExists(t, path, false)
		if len(h.writer.labels) != 1 || h.writer.labels[0][0] != "hive/claimed-by-worker" {
			t.Errorf("labels written = %v, want the claim ownership label", h.writer.labels)
		}
	})
	t.Run("own lane re-claim is idempotent", func(t *testing.T) {
		h := newIssueKindsHarness(t)
		h.api.issue.Labels = []string{"hive/claimed-by-worker"}
		path := writeRelayRequest(t, h.relay.issueDir, "c.json", claimRequest())
		h.relay.scanOnce(context.Background())

		var resp github.IssueResponse
		readRelayResult(t, path, &resp)
		if !resp.OK {
			t.Fatalf("resp = %+v, want a served re-claim", resp)
		}
	})
	t.Run("reserved label refused", func(t *testing.T) {
		h := newIssueKindsHarness(t)
		req := claimRequest()
		req.Labels = []string{"lgtm"}
		path := writeRelayRequest(t, h.relay.issueDir, "c.json", req)
		h.relay.scanOnce(context.Background())

		var resp github.IssueResponse
		readRelayResult(t, path, &resp)
		if resp.OK || !strings.Contains(resp.Error, "hive-controlled") {
			t.Fatalf("resp = %+v, want a hive-controlled label refusal", resp)
		}
		assertExists(t, path+".bad", true)
		if len(h.writer.labels) != 0 {
			t.Errorf("a refused claim wrote labels: %v", h.writer.labels)
		}
	})
	t.Run("another lane holds the claim", func(t *testing.T) {
		h := newIssueKindsHarness(t)
		h.api.issue.Labels = []string{"hive/claimed-by-scanner"}
		path := writeRelayRequest(t, h.relay.issueDir, "c.json", claimRequest())
		h.relay.scanOnce(context.Background())

		var resp github.IssueResponse
		readRelayResult(t, path, &resp)
		if resp.OK || !strings.Contains(resp.Error, "already claimed by scanner") {
			t.Fatalf("resp = %+v, want a held-claim refusal", resp)
		}
		assertExists(t, path+".denied", true)
		if len(h.writer.labels) != 0 {
			t.Errorf("a refused claim wrote labels: %v", h.writer.labels)
		}
	})
	t.Run("closed issue", func(t *testing.T) {
		h := newIssueKindsHarness(t)
		h.api.issue.State = "closed"
		path := writeRelayRequest(t, h.relay.issueDir, "c.json", claimRequest())
		h.relay.scanOnce(context.Background())

		var resp github.IssueResponse
		readRelayResult(t, path, &resp)
		if resp.OK || !strings.Contains(resp.Error, "issue closed") {
			t.Fatalf("resp = %+v, want a closed-issue refusal", resp)
		}
		assertExists(t, path+".denied", true)
	})
	t.Run("pull request number", func(t *testing.T) {
		h := newIssueKindsHarness(t)
		h.api.issue.IsPull = true
		path := writeRelayRequest(t, h.relay.issueDir, "c.json", claimRequest())
		h.relay.scanOnce(context.Background())

		var resp github.IssueResponse
		readRelayResult(t, path, &resp)
		if resp.OK || !strings.Contains(resp.Error, "pull request") {
			t.Fatalf("resp = %+v, want a pull-request refusal", resp)
		}
		assertExists(t, path+".denied", true)
	})
}

// A close runs the reporter-confirmation gate over a forge issue read: a
// human-filed bug that opted in is not closed until the reporter confirms,
// the hive asks once, and an explicit override closes with a record.
func TestForgeRelayClose(t *testing.T) {
	gateOn := func(h *issueKindsHarness) {
		h.cfg.Issues.ReporterConfirmation = new(bool)
		*h.cfg.Issues.ReporterConfirmation = true
		h.api.issue.Labels = []string{"kind/bug"}
		h.api.issue.Author = "person"
	}
	t.Run("served on an agent-filed issue", func(t *testing.T) {
		h := newIssueKindsHarness(t)
		h.cfg.Project.AIAuthor = "hive-bot"
		h.api.issue.Author = "hive-bot"
		h.api.issue.Labels = []string{"kind/bug"}
		path := writeRelayRequest(t, h.relay.issueDir, "c.json", github.IssueRequest{Kind: "close", Repo: "widgets", Number: 5, Agent: "worker"})
		h.relay.scanOnce(context.Background())

		var resp github.IssueResponse
		readRelayResult(t, path, &resp)
		if !resp.OK {
			t.Fatalf("resp = %+v, want a served close", resp)
		}
		if len(h.writer.closed) != 1 || h.writer.closed[0] != 5 {
			t.Errorf("closed = %v, want issue 5", h.writer.closed)
		}
	})
	t.Run("reporter confirmation gate refuses and asks once", func(t *testing.T) {
		h := newIssueKindsHarness(t)
		gateOn(h)
		path := writeRelayRequest(t, h.relay.issueDir, "c.json", github.IssueRequest{Kind: "close", Repo: "widgets", Number: 5, Agent: "worker"})
		h.relay.scanOnce(context.Background())

		var resp github.IssueResponse
		readRelayResult(t, path, &resp)
		if resp.OK || !strings.Contains(resp.Error, "reporter confirmation") {
			t.Fatalf("resp = %+v, want a reporter-confirmation refusal", resp)
		}
		assertExists(t, path+".denied", true)
		if len(h.writer.closed) != 0 {
			t.Errorf("a gated close closed the issue: %v", h.writer.closed)
		}
		if len(h.writer.comments) != 1 || !strings.Contains(h.writer.comments[0], github.ReporterConfirmationRequestMarker()) {
			t.Errorf("comments = %v, want one confirmation request", h.writer.comments)
		}
		if len(h.writer.labels) != 1 || h.writer.labels[0][0] != github.NeedsReporterConfirmationLabel() {
			t.Errorf("labels = %v, want the confirmation label", h.writer.labels)
		}

		// The ask is not repeated once a comment carries the marker.
		h.api.comments = []forge.IssueComment{{ID: 9, Author: "hive-bot", Body: github.ReporterConfirmationRequestCommentFor("person")}}
		again := writeRelayRequest(t, h.relay.issueDir, "c2.json", github.IssueRequest{Kind: "close", Repo: "widgets", Number: 5, Agent: "worker"})
		h.relay.scanOnce(context.Background())
		var resp2 github.IssueResponse
		readRelayResult(t, again, &resp2)
		if resp2.OK || !strings.Contains(resp2.Error, "reporter confirmation") {
			t.Fatalf("resp = %+v, want the gate to keep refusing", resp2)
		}
		if len(h.writer.comments) != 1 {
			t.Errorf("comments = %v, want the ask posted once", h.writer.comments)
		}
	})
	t.Run("override closes with a record", func(t *testing.T) {
		h := newIssueKindsHarness(t)
		gateOn(h)
		path := writeRelayRequest(t, h.relay.issueDir, "c.json", github.IssueRequest{Kind: "close", Repo: "widgets", Number: 5, Agent: "worker", OverrideReason: "reporter asked to close in the thread"})
		h.relay.scanOnce(context.Background())

		var resp github.IssueResponse
		readRelayResult(t, path, &resp)
		if !resp.OK {
			t.Fatalf("resp = %+v, want a served override close", resp)
		}
		if len(h.writer.closed) != 1 {
			t.Errorf("closed = %v, want the issue closed", h.writer.closed)
		}
		if len(h.writer.comments) != 1 || !strings.Contains(h.writer.comments[0], "override") {
			t.Errorf("comments = %v, want the override record", h.writer.comments)
		}
	})
}

// edit_pr serves only a change request the relay itself opened, and only
// while it is open.
func TestForgeRelayEditPR(t *testing.T) {
	req := github.IssueRequest{Kind: "edit_pr", Repo: "widgets", Number: 5, Title: "Refreshed title", Body: "Updated body", Agent: "worker"}
	t.Run("served on a relay-opened change request", func(t *testing.T) {
		h := newIssueKindsHarness(t)
		h.openedByRelay(t, "widgets", 5)
		path := writeRelayRequest(t, h.relay.issueDir, "e.json", req)
		h.relay.scanOnce(context.Background())

		var resp github.IssueResponse
		readRelayResult(t, path, &resp)
		if !resp.OK {
			t.Fatalf("resp = %+v, want a served edit", resp)
		}
		if len(resp.Edited) != 2 || resp.Edited[0] != "title" || resp.Edited[1] != "body" {
			t.Errorf("edited = %v, want title and body", resp.Edited)
		}
		if len(h.writer.edits) != 1 || *h.writer.edits[0].title != "Refreshed title" || *h.writer.edits[0].body != "Updated body" {
			t.Errorf("edits = %+v, want the sanitized title and body", h.writer.edits)
		}
		assertExists(t, path, false)
	})
	t.Run("not opened by this relay", func(t *testing.T) {
		h := newIssueKindsHarness(t)
		path := writeRelayRequest(t, h.relay.issueDir, "e.json", req)
		h.relay.scanOnce(context.Background())

		var resp github.IssueResponse
		readRelayResult(t, path, &resp)
		if resp.OK || !strings.Contains(resp.Error, "was not opened by this hive's relay") {
			t.Fatalf("resp = %+v, want an authorship refusal", resp)
		}
		assertExists(t, path+".rejected", true)
		if len(h.writer.edits) != 0 {
			t.Errorf("a refused edit wrote: %+v", h.writer.edits)
		}
	})
	t.Run("closed or merged change request", func(t *testing.T) {
		h := newIssueKindsHarness(t)
		if err := recordForgeOpened(h.relay.openedPath, forgeOpenedKey(h.cfg, "widgets", 5, "fix-1")); err != nil {
			t.Fatal(err)
		}
		path := writeRelayRequest(t, h.relay.issueDir, "e.json", req)
		h.relay.scanOnce(context.Background())

		var resp github.IssueResponse
		readRelayResult(t, path, &resp)
		if resp.OK || !strings.Contains(resp.Error, "closed or merged") {
			t.Fatalf("resp = %+v, want a settled-change-request refusal", resp)
		}
		assertExists(t, path+".rejected", true)
	})
}

// newReviewPostingHarness is a forge-only relay whose review queue serves
// the events that post to the forge: "reviewer" is the hive's reviewer lane,
// the PR is read from a fake Forgejo, and the writes are recorded by the
// fake writer.
func newReviewPostingHarness(t *testing.T) *verdictHarness {
	return newVerdictHarness(t)
}

// openedPR records that the relay itself opened the harness's pull request,
// so a verdict on it is the hive's to adjudicate.
func (h *verdictHarness) openedPR(t *testing.T) {
	t.Helper()
	if err := recordForgeOpened(h.relay.openedPath, forgeOpenedKey(h.cfg, "acme/widgets", 7, "fix-1")); err != nil {
		t.Fatal(err)
	}
}

// A review that posts goes through the forge adapter with the verdict
// admission, and records the verdict it carried.
func TestForgeRelayReviewPosting(t *testing.T) {
	t.Run("approve served with its verdict", func(t *testing.T) {
		h := newReviewPostingHarness(t)
		h.openedPR(t)
		req := github.ReviewRequest{Repo: "acme/widgets", Number: 7, Event: "approve", Body: "clean", Agent: "reviewer",
			Report: forgeVerdictReport(t, "acme/widgets", 7, forgeVerdictHead)}
		path := writeRelayRequest(t, h.relay.reviewDir, "r.json", req)
		h.relay.scanOnce(context.Background())

		var rr github.ReviewResponse
		readRelayResult(t, path, &rr)
		if !rr.OK || rr.State != "approved" {
			t.Fatalf("resp = %+v, want a posted approval", rr)
		}
		assertExists(t, path, false)
		if len(h.writer.reviews) != 1 || h.writer.reviews[0].event != forge.ReviewEventApprove || h.writer.reviews[0].body != "clean" {
			t.Errorf("reviews = %+v, want one approval", h.writer.reviews)
		}
		if got := h.reports(t); len(got) != 1 || got[0].Verdict != review.VerdictApprove {
			t.Errorf("recorded %d reports, want the posted review's verdict", len(got))
		}
	})
	t.Run("approve on a person's change request is downgraded", func(t *testing.T) {
		h := newReviewPostingHarness(t)
		// No opened record: the pull request is a person's, so the verdict is
		// posted as a comment with a note, never an approval.
		path := writeRelayRequest(t, h.relay.reviewDir, "r.json", github.ReviewRequest{Repo: "acme/widgets", Number: 7, Event: "approve", Agent: "reviewer"})
		h.relay.scanOnce(context.Background())

		var rr github.ReviewResponse
		readRelayResult(t, path, &rr)
		if !rr.OK || rr.State != "commented" || !strings.Contains(rr.Note, "downgraded") {
			t.Fatalf("resp = %+v, want a downgraded comment with a note", rr)
		}
		if len(h.writer.reviews) != 1 || h.writer.reviews[0].event != forge.ReviewEventComment {
			t.Errorf("reviews = %+v, want one comment", h.writer.reviews)
		}
	})
	t.Run("author-agent review refused", func(t *testing.T) {
		h := newReviewPostingHarness(t)
		row := review.PendingReview{Repo: "acme/widgets", Number: 7, HeadSHA: forgeVerdictHead, Perspective: review.PerspectiveCorrectness,
			Agent: "reviewer", AuthorAgent: "reviewer", Dispatched: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)}
		if err := review.WriteDispatchState("", review.DispatchState{Pending: []review.PendingReview{row}}); err != nil {
			t.Fatal(err)
		}
		path := writeRelayRequest(t, h.relay.reviewDir, "r.json", github.ReviewRequest{Repo: "acme/widgets", Number: 7, Event: "approve", Body: "clean", Agent: "reviewer"})
		h.relay.scanOnce(context.Background())

		var rr github.ReviewResponse
		readRelayResult(t, path, &rr)
		if rr.OK || !strings.Contains(rr.Error, "authored this pull request") {
			t.Fatalf("resp = %+v, want an author refusal", rr)
		}
		assertExists(t, path+".denied", true)
		if len(h.writer.reviews)+len(h.writer.replies) != 0 {
			t.Errorf("an author's review was posted: %+v %+v", h.writer.reviews, h.writer.replies)
		}
	})
	t.Run("non-reviewer without a dispatch refused", func(t *testing.T) {
		h := newReviewPostingHarness(t)
		path := writeRelayRequest(t, h.relay.reviewDir, "r.json", github.ReviewRequest{Repo: "acme/widgets", Number: 7, Event: "comment", Body: "note", Agent: "worker"})
		h.relay.scanOnce(context.Background())

		var rr github.ReviewResponse
		readRelayResult(t, path, &rr)
		if rr.OK || !strings.Contains(rr.Error, "only a reviewer lane may review") {
			t.Fatalf("resp = %+v, want an advisory-rule refusal", rr)
		}
		assertExists(t, path+".denied", true)
	})
	t.Run("require_labels refuses", func(t *testing.T) {
		h := newReviewPostingHarness(t)
		h.cfg.Review.RequireLabels = []string{"approved-for-review"}
		path := writeRelayRequest(t, h.relay.reviewDir, "r.json", github.ReviewRequest{Repo: "acme/widgets", Number: 7, Event: "approve", Body: "clean", Agent: "reviewer"})
		h.relay.scanOnce(context.Background())

		var rr github.ReviewResponse
		readRelayResult(t, path, &rr)
		if rr.OK || !strings.Contains(rr.Error, "review.require_labels") {
			t.Fatalf("resp = %+v, want a require_labels refusal", rr)
		}
		assertExists(t, path+".denied", true)
	})
	t.Run("report target mismatch refused", func(t *testing.T) {
		h := newReviewPostingHarness(t)
		req := github.ReviewRequest{Repo: "acme/widgets", Number: 7, Event: "comment", Body: "note", Agent: "reviewer",
			Report: forgeVerdictReport(t, "acme/widgets", 8, forgeVerdictHead)}
		path := writeRelayRequest(t, h.relay.reviewDir, "r.json", req)
		h.relay.scanOnce(context.Background())

		var rr github.ReviewResponse
		readRelayResult(t, path, &rr)
		if rr.OK || !strings.Contains(rr.Error, "does not match the reviewed pull request") {
			t.Fatalf("resp = %+v, want a target-mismatch refusal", rr)
		}
		assertExists(t, path+".denied", true)
	})
	t.Run("thread reply served in a hive thread", func(t *testing.T) {
		h := newReviewPostingHarness(t)
		h.cfg.Project.AIAuthor = "hive-bot"
		h.api.reviews = []forge.Review{{ID: 3, Author: "hive-bot", State: "COMMENT", Comments: []forge.ReviewComment{{ID: 12, Author: "hive-bot", Body: "finding"}}}}
		path := writeRelayRequest(t, h.relay.reviewDir, "r.json", github.ReviewRequest{Repo: "acme/widgets", Number: 7, Event: "comment", Body: "addressed", ThreadID: "12", Agent: "reviewer"})
		h.relay.scanOnce(context.Background())

		var rr github.ReviewResponse
		readRelayResult(t, path, &rr)
		if !rr.OK || rr.State != "thread_replied" || rr.ThreadID != "12" {
			t.Fatalf("resp = %+v, want a served thread reply", rr)
		}
		if len(h.writer.replies) != 1 || h.writer.replies[0].commentID != 12 || h.writer.replies[0].body != "addressed" {
			t.Errorf("replies = %+v, want the reply in thread 12", h.writer.replies)
		}
	})
	t.Run("thread reply refused in a person's thread", func(t *testing.T) {
		h := newReviewPostingHarness(t)
		h.cfg.Project.AIAuthor = "hive-bot"
		h.api.reviews = []forge.Review{{ID: 3, Author: "person", State: "COMMENT", Comments: []forge.ReviewComment{{ID: 12, Author: "person", Body: "question"}}}}
		path := writeRelayRequest(t, h.relay.reviewDir, "r.json", github.ReviewRequest{Repo: "acme/widgets", Number: 7, Event: "comment", Body: "answer", ThreadID: "12", Agent: "reviewer"})
		h.relay.scanOnce(context.Background())

		var rr github.ReviewResponse
		readRelayResult(t, path, &rr)
		if rr.OK || !strings.Contains(rr.Error, "human threads") {
			t.Fatalf("resp = %+v, want a person's-thread refusal", rr)
		}
		assertExists(t, path+".rejected", true)
		if len(h.writer.replies) != 0 {
			t.Errorf("a person's thread was replied in: %+v", h.writer.replies)
		}
	})
	t.Run("inline comments accompany the review", func(t *testing.T) {
		h := newReviewPostingHarness(t)
		h.openedPR(t)
		req := github.ReviewRequest{Repo: "acme/widgets", Number: 7, Event: "request_changes", Body: "two findings", Agent: "reviewer",
			Comments: []github.ReviewInlineComment{{Path: "a.go", Line: 3, Body: "first"}, {Path: "b.go", Line: 9, Body: "second"}}}
		path := writeRelayRequest(t, h.relay.reviewDir, "r.json", req)
		h.relay.scanOnce(context.Background())

		var rr github.ReviewResponse
		readRelayResult(t, path, &rr)
		if !rr.OK || rr.State != "changes_requested" {
			t.Fatalf("resp = %+v, want a posted change request", rr)
		}
		want := []forge.ReviewInlineComment{
			{Path: "a.go", Line: 3, Body: "first"},
			{Path: "b.go", Line: 9, Body: "second"},
		}
		if len(h.writer.reviews) != 1 || h.writer.reviews[0].body != "two findings" || !slices.Equal(h.writer.reviews[0].comments, want) {
			t.Errorf("reviews = %+v, want the summary and both inline comments", h.writer.reviews)
		}
	})
}

// mergeHarness is a relay whose merge queue is served through a fake forge
// merger with the manager-style binding the GitHub merge relay applies.
type mergeHarness struct {
	*relayHarness
	merges []string
	mergeF github.ForgeMergeFunc
}

func newMergeHarness(t *testing.T) *mergeHarness {
	t.Helper()
	h := &mergeHarness{relayHarness: newRelayHarness(t)}
	uid := os.Getuid()
	h.mergeF = func(_ context.Context, repo string, number int, method, expectSHA string) error {
		h.merges = append(h.merges, repo+"#"+strconv.Itoa(number)+":"+method+":"+expectSHA)
		return nil
	}
	h.relay.withMergeRelay(func(agent string, fileUID int, repo string, number int, expectSHA string) error {
		if agent != "worker" || fileUID != uid || repo != "widgets" || number != 8 || expectSHA != forgeVerdictHead {
			return errors.New("this merge is not authorized")
		}
		return nil
	}, func(repo string) github.ForgeMergeFunc {
		if repo != "widgets" {
			return nil
		}
		return h.mergeF
	})
	return h
}

// A merge request lands through the repo's forge merger with the GitHub
// merge relay's admission, and an unauthorized merge is refused.
func TestForgeRelayMerge(t *testing.T) {
	t.Run("served at the pinned head", func(t *testing.T) {
		h := newMergeHarness(t)
		path := writeRelayRequest(t, h.relay.mergeDir, "m.json", github.MergeRequest{Repo: "widgets", Number: 8, ExpectSHA: forgeVerdictHead, Agent: "worker"})
		h.relay.scanOnce(context.Background())

		var mr github.MergeResponse
		readRelayResult(t, path, &mr)
		if !mr.OK || mr.Number != 8 || mr.SHA != forgeVerdictHead {
			t.Fatalf("resp = %+v, want a served merge", mr)
		}
		assertExists(t, path, false)
		if len(h.merges) != 1 || !strings.Contains(h.merges[0], "squash") || !strings.Contains(h.merges[0], forgeVerdictHead) {
			t.Errorf("merges = %v, want one squash merge at the pinned head", h.merges)
		}
	})
	t.Run("unauthorized merge refused", func(t *testing.T) {
		h := newMergeHarness(t)
		path := writeRelayRequest(t, h.relay.mergeDir, "m.json", github.MergeRequest{Repo: "widgets", Number: 8, ExpectSHA: "deadbeef", Agent: "worker"})
		h.relay.scanOnce(context.Background())

		var mr github.MergeResponse
		readRelayResult(t, path, &mr)
		if mr.OK || !strings.Contains(mr.Error, "not authorized") {
			t.Fatalf("resp = %+v, want an unauthorized-merge refusal", mr)
		}
		assertExists(t, path+".denied", true)
		if len(h.merges) != 0 {
			t.Errorf("an unauthorized merge landed: %v", h.merges)
		}
	})
	t.Run("unpinned head refused", func(t *testing.T) {
		h := newMergeHarness(t)
		path := writeRelayRequest(t, h.relay.mergeDir, "m.json", github.MergeRequest{Repo: "widgets", Number: 8, Agent: "worker"})
		h.relay.scanOnce(context.Background())

		var mr github.MergeResponse
		readRelayResult(t, path, &mr)
		if mr.OK || !strings.Contains(mr.Error, "not authorized") {
			t.Fatalf("resp = %+v, want an unpinned-head refusal", mr)
		}
		assertExists(t, path+".denied", true)
		if len(h.merges) != 0 {
			t.Errorf("an unpinned merge landed: %v", h.merges)
		}
	})
	t.Run("human merge paths refused", func(t *testing.T) {
		h := newMergeHarness(t)
		h.cfg.AutoMerge.HumanMergePaths = map[string][]string{"acme/widgets": {"src/**"}}
		path := writeRelayRequest(t, h.relay.mergeDir, "m.json", github.MergeRequest{Repo: "widgets", Number: 8, ExpectSHA: forgeVerdictHead, Agent: "worker"})
		h.relay.scanOnce(context.Background())

		var mr github.MergeResponse
		readRelayResult(t, path, &mr)
		if mr.OK || !strings.Contains(mr.Error, "human_merge_paths") {
			t.Fatalf("resp = %+v, want a human-merge-path refusal", mr)
		}
		assertExists(t, path+".denied", true)
		if len(h.merges) != 0 {
			t.Errorf("a human-path merge landed: %v", h.merges)
		}
	})
}
