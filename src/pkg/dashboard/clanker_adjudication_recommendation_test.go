package dashboard

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/review"
)

// hivecommons/hive#28737: the adjudicator records a recommendation for every
// item that asks a person, and the server, not the adjudicator's text,
// decides whether an approval stands.

const recHead = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// recFacts is what the seams answer: the stage tracker's row, the hive's
// review of the head, the pull request's commits and an issue's text.
type recFacts struct {
	row         recommendationRow
	rowFound    bool
	verdict     string
	reviewFound bool
	commits     []string
	commitsErr  error
	issueTitle  string
	issueBody   string
}

func recAsking(kind string, changesBy ...string) recommendationRow {
	row := recommendationRow{Repo: adjTestRepo, Number: 70, Kind: kind, Head: recHead, ChangesRequestedBy: changesBy}
	row.Simple = &struct {
		NeedsDecision bool `json:"needs_decision"`
	}{NeedsDecision: true}
	return row
}

// recServer is the adjudication test server with every forge and tracker
// read replaced: a pull request #70 at recHead that asks a person, whose
// head the hive reviewed and approved, with one clean commit.
func recServer(t *testing.T) (*Server, *recFacts, *adjForge) {
	t.Helper()
	s, _ := adjudicationTestServer(t)
	f := &recFacts{row: recAsking("pr"), rowFound: true, verdict: string(review.VerdictApprove), reviewFound: true,
		commits: []string{"fix the cache key\n\nSigned-off-by: Alice <alice@example.com>"}, issueTitle: "t", issueBody: "b"}
	forge := adjSetForge(t, recHead)
	origRow, origReview, origCommits, origIssue := recommendationRowFunc, recommendationHeadReviewFunc, recommendationCommitMessagesFunc, recommendationIssueTextFunc
	t.Cleanup(func() {
		recommendationRowFunc, recommendationHeadReviewFunc = origRow, origReview
		recommendationCommitMessagesFunc, recommendationIssueTextFunc = origCommits, origIssue
	})
	recommendationRowFunc = func(context.Context, string, int) (recommendationRow, bool, error) { return f.row, f.rowFound, nil }
	recommendationHeadReviewFunc = func(string, int, string) (string, bool) { return f.verdict, f.reviewFound }
	recommendationCommitMessagesFunc = func(context.Context, string, int) ([]string, error) { return f.commits, f.commitsErr }
	recommendationIssueTextFunc = func(context.Context, string, int) (string, string, error) { return f.issueTitle, f.issueBody, nil }
	return s, f, forge
}

func recPost(t *testing.T, s *Server, user string, body map[string]any) (int, map[string]any) {
	t.Helper()
	req := map[string]any{"role": "adjudicator", "repo": adjTestRepo, "number": 70, "type": "pr",
		"recommendation": "approve", "reason": "Green on this head and the review approved it.", "head_sha": recHead}
	for k, v := range body {
		req[k] = v
	}
	rec := roleWorkPost(t, s, "/api/contribute/role-work/recommendation", user, req)
	return rec.Code, adjBody(t, rec)
}

// recStored posts an approval and returns what the hive stored.
func recStored(t *testing.T, s *Server, body map[string]any) adjudicationRecommendation {
	t.Helper()
	if code, out := recPost(t, s, "alice", body); code != http.StatusOK {
		t.Fatalf("recommendation = %d %v, want 200", code, out)
	}
	rec, ok := s.clankerLaneClaims().recommendationFor(s.canonicalLaneRepo(adjTestRepo), 70)
	if !ok {
		t.Fatal("no recommendation was stored")
	}
	return rec
}

func recWantRefused(t *testing.T, rec adjudicationRecommendation, code string) {
	t.Helper()
	if rec.Recommendation != recommendationNeedsOwner || rec.Requested != recommendationApprove || rec.RefusedCode != code || rec.Reason == "" {
		t.Fatalf("stored %+v, want approve refused as needs-owner with %s and a reason", rec, code)
	}
}

func recRow(head string, asks bool, verdict string) StageTrackerItem {
	return StageTrackerItem{Repo: adjTestRepo, Number: 70, Kind: "pr", Head: head,
		Simple: &StageTrackerSimple{NeedsDecision: asks}, headReviewVerdict: verdict}
}

func TestRecommendationApproveRecordedAndShown(t *testing.T) {
	s, _, _ := recServer(t)
	rec := recStored(t, s, map[string]any{"by": "mallory", "login": "mallory"})
	if rec.Recommendation != recommendationApprove || rec.RefusedCode != "" || rec.HeadSHA != recHead {
		t.Fatalf("stored %+v, want the approval as given", rec)
	}
	// The identity comes from the verified caller, never from the body.
	if rec.By != "adjudicator" || rec.Login != "alice" {
		t.Fatalf("by/login = %q/%q, want adjudicator/alice", rec.By, rec.Login)
	}
	items := []StageTrackerItem{recRow(recHead, true, string(review.VerdictApprove))}
	s.stageTrackerApplyRecommendations(items)
	if got := items[0].Recommendation; got == nil || got.Recommendation != recommendationApprove {
		t.Fatalf("row recommendation = %+v, want approve", got)
	}
}

func TestRecommendationSendBackNeedsNote(t *testing.T) {
	s, _, _ := recServer(t)
	if code, _ := recPost(t, s, "alice", map[string]any{"recommendation": "send-back"}); code != http.StatusBadRequest {
		t.Fatalf("send-back without a note = %d, want 400", code)
	}
	rec := recStored(t, s, map[string]any{"recommendation": "send-back", "note": "Please add a test for the empty key."})
	if rec.Recommendation != recommendationSendBack || rec.Note == "" {
		t.Fatalf("stored %+v, want the send-back with its note", rec)
	}
}

func TestRecommendationApproveRefusedWhenReviewBlocks(t *testing.T) {
	s, f, _ := recServer(t)
	f.verdict = string(review.VerdictChangesRequested)
	recWantRefused(t, recStored(t, s, nil), recommendationRefusedReviewBlocks)
}

func TestRecommendationApproveRefusedWhenReviewNamesFinding(t *testing.T) {
	s, f, _ := recServer(t)
	f.verdict = string(review.VerdictRequiresHuman)
	recWantRefused(t, recStored(t, s, nil), recommendationRefusedReviewBlocks)
}

func TestRecommendationApproveRefusedWhenPersonRequestedChanges(t *testing.T) {
	s, f, _ := recServer(t)
	f.row = recAsking("pr", "bob")
	recWantRefused(t, recStored(t, s, nil), recommendationRefusedPersonChanges)
}

func TestRecommendationApproveRefusedWithoutFinishedReview(t *testing.T) {
	s, f, _ := recServer(t)
	f.verdict, f.reviewFound = "", false
	recWantRefused(t, recStored(t, s, nil), recommendationRefusedNoReview)
	f.verdict, f.reviewFound = string(review.VerdictIncomplete), true
	recWantRefused(t, recStored(t, s, nil), recommendationRefusedNoReview)
}

func TestRecommendationApproveRefusedOnAICreditCommit(t *testing.T) {
	s, f, _ := recServer(t)
	f.commits = append(f.commits, "tidy\n\nCo-authored-by: Claude Haiku 4 <claude@example.com>")
	recWantRefused(t, recStored(t, s, nil), recommendationRefusedAICredit)
}

func TestRecommendationApproveRefusedWhenHeadUnreadable(t *testing.T) {
	s, _, forge := recServer(t)
	forge.err = errors.New("forge down")
	recWantRefused(t, recStored(t, s, nil), recommendationRefusedHeadUnreadable)
}

func TestRecommendationApproveRefusedWhenCommitsUnreadable(t *testing.T) {
	s, f, _ := recServer(t)
	f.commitsErr = errors.New("forge down")
	recWantRefused(t, recStored(t, s, nil), recommendationRefusedHeadUnreadable)
}

func TestRecommendationApproveRefusedWhenHeadNotJudged(t *testing.T) {
	s, _, forge := recServer(t)
	forge.head = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	recWantRefused(t, recStored(t, s, nil), recommendationRefusedHeadMoved)
}

// The checks run again when the tracker reads the record: a review that
// turned against the head after the approval was recorded refuses it there.
func TestRecommendationApproveRecheckedOnRead(t *testing.T) {
	s, _, _ := recServer(t)
	recStored(t, s, nil)
	items := []StageTrackerItem{recRow(recHead, true, string(review.VerdictChangesRequested))}
	s.stageTrackerApplyRecommendations(items)
	if got := items[0].Recommendation; got == nil || got.Recommendation != recommendationNeedsOwner || got.RefusedCode != recommendationRefusedReviewBlocks {
		t.Fatalf("row recommendation = %+v, want needs-owner refused for the review", got)
	}
	items = []StageTrackerItem{recRow(recHead, true, string(review.VerdictApprove))}
	items[0].ChangesRequestedBy = []string{"bob"}
	s.stageTrackerApplyRecommendations(items)
	if got := items[0].Recommendation; got == nil || got.RefusedCode != recommendationRefusedPersonChanges {
		t.Fatalf("row recommendation = %+v, want needs-owner refused for bob's change request", got)
	}
}

func TestRecommendationVoidAfterPush(t *testing.T) {
	s, _, _ := recServer(t)
	recStored(t, s, nil)
	items := []StageTrackerItem{recRow("cccccccccccccccccccccccccccccccccccccccc", true, string(review.VerdictApprove))}
	s.stageTrackerApplyRecommendations(items)
	if items[0].Recommendation != nil {
		t.Fatalf("a record on the old head is shown after a push: %+v", items[0].Recommendation)
	}
}

func TestRecommendationVoidWhenItemStopsAsking(t *testing.T) {
	s, f, _ := recServer(t)
	recStored(t, s, nil)
	items := []StageTrackerItem{recRow(recHead, false, string(review.VerdictApprove))}
	s.stageTrackerApplyRecommendations(items)
	if items[0].Recommendation != nil {
		t.Fatalf("a row that no longer asks shows a recommendation: %+v", items[0].Recommendation)
	}
	// A new recommendation on an item that does not ask is not recorded.
	f.row.Simple.NeedsDecision = false
	if code, out := recPost(t, s, "alice", map[string]any{"recommendation": "hold"}); code != http.StatusConflict || out["status"] != "not_asking" {
		t.Fatalf("recommendation on a non-asking item = %d %v, want 409 not_asking", code, out)
	}
}

func TestRecommendationIssueVoidWhenTextChanges(t *testing.T) {
	s, f, _ := recServer(t)
	f.row = recAsking("issue")
	digest := review.PullRequestBodyDigest(f.issueTitle, f.issueBody)
	rec := recStored(t, s, map[string]any{"type": "issue", "head_sha": "", "body_digest": digest})
	if rec.Recommendation != recommendationApprove || rec.BodyDigest != digest || rec.HeadSHA != "" {
		t.Fatalf("stored %+v, want the approval on the issue's digest", rec)
	}
	issue := StageTrackerItem{Repo: adjTestRepo, Number: 70, Kind: "issue", Simple: &StageTrackerSimple{NeedsDecision: true}, bodyDigest: digest}
	items := []StageTrackerItem{issue}
	s.stageTrackerApplyRecommendations(items)
	if items[0].Recommendation == nil {
		t.Fatal("the issue's recommendation is not shown on its unchanged text")
	}
	issue.bodyDigest = review.PullRequestBodyDigest(f.issueTitle, "edited")
	items = []StageTrackerItem{issue}
	s.stageTrackerApplyRecommendations(items)
	if items[0].Recommendation != nil {
		t.Fatalf("a record on the old text is shown after an edit: %+v", items[0].Recommendation)
	}
	// An approval of text that is no longer the issue's is refused.
	f.issueBody = "edited again"
	recWantRefused(t, recStored(t, s, map[string]any{"type": "issue", "head_sha": "", "body_digest": digest}), recommendationRefusedHeadMoved)
}

func TestRecommendationRefusedForCallerNotAdjudicator(t *testing.T) {
	s, _, _ := recServer(t)
	cfg := s.deps.Config
	cfg.Hub.ClankerAgentGrants = append(cfg.Hub.ClankerAgentGrants, config.ClankerAgentGrant{Login: "alice", Role: "reviewer"})
	if code, out := recPost(t, s, "alice", map[string]any{"role": "reviewer"}); code != http.StatusForbidden {
		t.Fatalf("a reviewer's recommendation = %d %v, want 403", code, out)
	}
	if code, out := recPost(t, s, "mallory", nil); code != http.StatusForbidden && code != http.StatusUnauthorized {
		t.Fatalf("an ungranted caller's recommendation = %d %v, want 401 or 403", code, out)
	}
	if _, ok := s.clankerLaneClaims().recommendationFor(s.canonicalLaneRepo(adjTestRepo), 70); ok {
		t.Fatal("a refused caller's recommendation was stored")
	}
}

func TestRecommendationRefusedBelowLevelFive(t *testing.T) {
	s, _, _ := recServer(t)
	level := adjTestLevel - 1
	s.deps.Config.ACMMLevel = &level
	if code, out := recPost(t, s, "alice", nil); code != http.StatusConflict {
		t.Fatalf("recommendation below the lane's level = %d %v, want 409", code, out)
	}
	if _, ok := s.clankerLaneClaims().recommendationFor(s.canonicalLaneRepo(adjTestRepo), 70); ok {
		t.Fatal("a recommendation was stored on a dormant lane")
	}
}

// Stored with the rulings: a restarted hive reads the same record, and the
// newest record on an item wins.
func TestRecommendationSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "claims.json")
	first := newClankerLaneClaimStore()
	first.setLedgerPath(path)
	first.recordRecommendation(adjudicationRecommendation{Repo: adjTestRepo, Number: 70, Type: "pr", Recommendation: recommendationHold, Reason: "older", HeadSHA: recHead, By: "adjudicator"})
	if !first.recordRecommendation(adjudicationRecommendation{Repo: adjTestRepo, Number: 70, Type: "pr", Recommendation: recommendationApprove, Reason: "newer", HeadSHA: recHead, By: "adjudicator"}) {
		t.Fatal("the recommendation was not written durably")
	}
	second := newClankerLaneClaimStore()
	second.setLedgerPath(path)
	got, ok := second.recommendationFor(adjTestRepo, 70)
	if !ok || got.Recommendation != recommendationApprove || got.Reason != "newer" {
		t.Fatalf("after restart = %+v %v, want the newest record", got, ok)
	}
}
