package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/adjudication"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

// hivecommons/hive#28820: a merge, a close and a maintainer command made on
// the forge count as that person's decision in the adjudicator's track
// record; the hive's own automatic merge does not, and a revert of a merged
// change marks the case taken back.

// forgeReport reads the track record the API serves.
func forgeReport(t *testing.T, s *Server) adjudication.Report {
	t.Helper()
	rr := httptest.NewRecorder()
	s.handleAdjudicatorTrackRecord(rr, httptest.NewRequest(http.MethodGet, "/api/adjudicator/track-record?days=1", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("track record = %d %s", rr.Code, rr.Body.String())
	}
	var out adjudicatorTrackRecord
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.Report
}

// forgeIssueServer is the recommendation server with its row an issue, whose
// text the test reads fix; the issue's revision is that text's digest.
func forgeIssueServer(t *testing.T) (*Server, string) {
	t.Helper()
	s, f := recServer(t)
	f.row = recAsking("issue")
	return s, review.PullRequestBodyDigest(f.issueTitle, f.issueBody)
}

// A merge on the forge is the merger's approval; the hive's own automatic
// merge, and another bot's, end the case as no decision to compare.
func TestForgeMergeCountsAsDecision(t *testing.T) {
	s, _ := recServer(t)
	ytBoard(s, ytItem(70, "pr", recHead, true), ytItem(71, "pr", "h2", true), ytItem(72, "pr", "h3", true))
	recStored(t, s, nil)
	recStored(t, s, map[string]any{"id": "71", "revision": "h2", "recommendation": "close", "reason": "Superseded by #70."})
	recStored(t, s, map[string]any{"id": "72", "revision": "h3", "recommendation": "close", "reason": "Superseded by #70."})
	at := time.Now().UTC()
	s.noteAdjudicatorForgeMerge(MergedLedgerEntry{Repo: adjTestRepo, Number: 70, MergedBy: "sam", MergedAt: at})
	s.noteAdjudicatorForgeMerge(MergedLedgerEntry{Repo: adjTestRepo, Number: 71, MergedBy: MergedByHive, MergedAt: at})
	s.noteAdjudicatorForgeMerge(MergedLedgerEntry{Repo: adjTestRepo, Number: 72, MergedBy: "dependabot[bot]", MergedAt: at})
	// A merge of an item the record holds nothing for changes nothing.
	s.noteAdjudicatorForgeMerge(MergedLedgerEntry{Repo: adjTestRepo, Number: 999, MergedBy: "sam", MergedAt: at})
	got := forgeReport(t, s)
	if got.Total.Made != 3 || got.Total.Accepted != 1 || got.Total.Overridden != 0 || got.Total.NoDecision != 2 || got.Total.Pending != 0 {
		t.Fatalf("totals = %+v, want sam's merge accepted, the hive's and the bot's not a person agreeing", got.Total)
	}
	if got.Days[0].Unanswered != 0 {
		t.Fatalf("an item that never asked counted as unanswered: %+v", got.Days[0])
	}
}

// A close on the forge is that person's decision to close.
func TestForgeCloseCountsAsDecision(t *testing.T) {
	s, rev := forgeIssueServer(t)
	ytBoard(s, ytItem(70, "issue", rev, true))
	recStored(t, s, map[string]any{"type": "issue", "revision": rev, "recommendation": "close", "reason": "The report names no reproducer."})
	at := time.Now().UTC().Add(-time.Minute)
	s.adjudicatorNoteForgeClosed(github.WebhookClosed{Repo: adjTestRepo, Number: 70, By: "sam", At: at})
	if got := forgeReport(t, s).Total; got.Made != 1 || got.Accepted != 1 || got.NoDecision != 0 {
		t.Fatalf("totals = %+v, want sam's close accepted", got)
	}
}

// A maintainer's `/hive` command read off the forge is their decision, with
// their name and the time the hive answered it.
func TestForgeCommandCountsAsDecision(t *testing.T) {
	s, rev := forgeIssueServer(t)
	ytBoard(s, ytItem(70, "issue", rev, true))
	recStored(t, s, map[string]any{"type": "issue", "revision": rev, "recommendation": "approve", "reason": "The plan is agreed."})
	at := time.Now().UTC()
	s.AdjudicatorNoteForgeCommand(github.IssueUnparkEvent{Repo: adjTestRepo, Number: 70, Actor: "sam", Decision: "ship it", Command: "approve"}, at)
	// A decision made through the dashboard names no command and is left to
	// the operator action it already is.
	s.AdjudicatorNoteForgeCommand(github.IssueUnparkEvent{Repo: adjTestRepo, Number: 70, Actor: "sam", Decision: "x"}, at)
	if got := forgeReport(t, s).Total; got.Made != 1 || got.Accepted != 1 {
		t.Fatalf("totals = %+v, want the maintainer's approval accepted", got)
	}
	// A command the record holds nothing for changes nothing.
	s.AdjudicatorNoteForgeCommand(github.IssueUnparkEvent{Repo: adjTestRepo, Number: 999, Actor: "sam", Command: "approve"}, at)
	if got := forgeReport(t, s).Total; got.Made != 1 {
		t.Fatalf("totals = %+v", got)
	}
}

// A maintainer's answer recorded against a pull request head — a review, a
// `/hive decision`, a `/hive approve` release — counts the same way. A
// delegated record is the hive's own direction, not the person's answer.
func TestForgeChangeRequestCountsAsDecision(t *testing.T) {
	s, _ := recServer(t)
	ytBoard(s, ytItem(70, "pr", recHead, true), ytItem(71, "pr", "h2", true))
	recStored(t, s, nil)
	recStored(t, s, map[string]any{"id": "71", "revision": "h2", "recommendation": "close", "reason": "Superseded by #70."})
	at := time.Now().UTC()
	s.AdjudicatorNoteForgeChangeRequest(review.HumanChangeRequest{Repo: adjTestRepo, Number: 70, Actor: "sam", Kind: review.HumanChangeRequestKindApprove, Source: review.HumanChangeRequestSourceDecision, RecordedAt: at})
	s.AdjudicatorNoteForgeChangeRequest(review.HumanChangeRequest{Repo: adjTestRepo, Number: 71, Actor: "sam", Source: review.HumanChangeRequestSourceReview, RecordedAt: at})
	s.AdjudicatorNoteForgeChangeRequest(review.HumanChangeRequest{Repo: adjTestRepo, Number: 71, Actor: "sam", Delegated: true, Source: review.HumanChangeRequestSourceDecision, RecordedAt: at})
	got := forgeReport(t, s).Total
	if got.Made != 2 || got.Accepted != 1 || got.Overridden != 1 {
		t.Fatalf("totals = %+v, want the approval accepted and the change request an override", got)
	}
}

// A revert of a merged change marks the case taken back, from the merge's
// own title and from a delivery that carries the body.
func TestForgeRevertMarksCaseTakenBack(t *testing.T) {
	s, _ := recServer(t)
	ytBoard(s, ytItem(70, "pr", recHead, true))
	recStored(t, s, nil)
	at := time.Now().UTC()
	s.noteAdjudicatorForgeMerge(MergedLedgerEntry{Repo: adjTestRepo, Number: 70, MergedBy: "sam", MergedAt: at.Add(-time.Hour), Title: "Fix the cache key (#70)"})
	s.noteAdjudicatorForgeMerge(MergedLedgerEntry{Repo: adjTestRepo, Number: 71, MergedBy: "sam", MergedAt: at, Title: `Revert "Fix the cache key (#70)"`})
	s.adjudicatorNoteForgeRevert(github.WebhookRevert{Repo: adjTestRepo, Number: 72, Targets: []int{70}, At: at})
	if got := forgeReport(t, s).Total; got.Reversed != 1 || got.Accepted != 1 {
		t.Fatalf("totals = %+v, want the merged case taken back once and still accepted", got)
	}
}
