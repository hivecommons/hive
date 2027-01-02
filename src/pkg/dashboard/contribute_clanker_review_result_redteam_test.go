package dashboard

// Red-team regression tests for the owner-assigned ClankeR review result
// (hivecommons/hive#25133, surface S11: worker trust).
//
// handleClankerReviewResult binds a relay's clanker_review_result to the
// offer the hub itself made: the reporting login, the repository AND the
// pull-request number must all match, and a matching result consumes the
// offer exactly once. The wrong-contributor case is pinned in
// contribute_clanker_review_test.go; these tests pin the other two legs a
// hostile reviewer would try:
//
//   - a result frame naming a pull request the relay was NOT offered (the
//     task id is real, the repo/number are not) must submit no verdict and
//     leave the offer standing;
//   - a replayed result for an offer already answered must not post a
//     second review.

import (
	"context"
	"testing"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// A result whose repo and number name a pull request other than the offered
// one is refused, however real its task id is.
func TestClankerReviewResultForUnofferedPRIsRefused(t *testing.T) {
	hub, _ := clankerReviewTestHub(t)
	setClankerReviewQueue(hub, reviewEntry(clankerReviewTestRepo, 11, "aaa111"))
	calls := 0
	hub.clankerReviewSubmit = func(context.Context, ghpkg.ExternalVerdictRequest) (ghpkg.ExternalVerdictResult, error) {
		calls++
		return ghpkg.ExternalVerdictResult{OK: true}, nil
	}
	hub.clankerReviewRun = func(f func()) { f() }
	conn := clankerReviewerConn(hub, "c1", "reviewer", true, capClankerReviewV1)
	offer := hub.selectTaskOrEval(conn)
	if offer == nil || offer.Type != clankerReviewAssignType {
		t.Fatalf("no offer: %+v", offer)
	}
	sess := &wsSession{h: hub, contributor: conn}
	// Same task id and login, but a pull request the hub never offered.
	sess.handleClankerReviewResult(WSMessage{
		Type: clankerReviewResultType, TaskID: offer.TaskID,
		Repo:   "myorg/repo2",
		Number: offer.Number + 1,
		Result: "completed", ReviewReport: `{"verdict":"approve"}`, ReviewBody: "looks right",
	})
	if calls != 0 {
		t.Fatalf("a result for a pull request the relay was not offered was submitted %d time(s)", calls)
	}
	hub.clankerReviewMu.Lock()
	_, still := hub.clankerReviewOffers[offer.TaskID]
	hub.clankerReviewMu.Unlock()
	if !still {
		t.Fatal("a refused result consumed the offer")
	}
}

// A result frame replayed for an offer already answered submits no second
// verdict: the offer was consumed by the first result.
func TestClankerReviewResultReplayIsRefused(t *testing.T) {
	hub, _ := clankerReviewTestHub(t)
	setClankerReviewQueue(hub, reviewEntry(clankerReviewTestRepo, 11, "aaa111"))
	var calls []ghpkg.ExternalVerdictRequest
	hub.clankerReviewSubmit = func(_ context.Context, req ghpkg.ExternalVerdictRequest) (ghpkg.ExternalVerdictResult, error) {
		calls = append(calls, req)
		return ghpkg.ExternalVerdictResult{OK: true}, nil
	}
	hub.clankerReviewRun = func(f func()) { f() }
	conn := clankerReviewerConn(hub, "c1", "reviewer", true, capClankerReviewV1)
	offer := hub.selectTaskOrEval(conn)
	if offer == nil || offer.Type != clankerReviewAssignType {
		t.Fatalf("no offer: %+v", offer)
	}
	sess := &wsSession{h: hub, contributor: conn}
	frame := WSMessage{
		Type: clankerReviewResultType, TaskID: offer.TaskID, Repo: offer.Repo, Number: offer.Number,
		Result: "completed", ReviewReport: `{"verdict":"approve"}`, ReviewBody: "first",
	}
	sess.handleClankerReviewResult(frame)
	if len(calls) != 1 {
		t.Fatalf("first result submitted %d time(s), want 1", len(calls))
	}
	// The same frame again: the offer is gone, so no second review may post.
	sess.handleClankerReviewResult(frame)
	if len(calls) != 1 {
		t.Fatalf("a replayed result submitted again: %d call(s), want 1", len(calls))
	}
	if calls[0].Body != "first" {
		t.Fatalf("submitted body %q, want the first frame's", calls[0].Body)
	}
}
