package dashboard

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/review"
)

// hivecommons/hive#25953: the reviewer lane counted a head the review swarm
// was already reviewing (pending_since on the queue) as offerable, while the
// local reviewer farm and the relay both pass such a head over. The lane is
// the autoscaler's demand signal, so it asked for workers that then idled.
// The tests below pin the one rule on listing, offerable_total and claiming.

// reviewerLanePendingMinutes is how long ago the seeded dispatch went out.
const reviewerLanePendingMinutes = 4

// seedReviewerLanePendingDispatch points the dispatch state at a temp file
// carrying one still-pending review for repo1#number at head.
func seedReviewerLanePendingDispatch(t *testing.T, number int, head string) {
	t.Helper()
	statePath := filepath.Join(t.TempDir(), "review-dispatch-state.json")
	t.Cleanup(review.SetDispatchStatePathForTest(statePath))
	now := time.Now().UTC()
	if err := review.WriteDispatchState(statePath, review.DispatchState{
		GeneratedAt: now,
		Pending: []review.PendingReview{{
			Repo: "myorg/repo1", Number: number, HeadSHA: head,
			Perspective: review.PerspectiveCorrectness,
			Dispatched:  now.Add(-reviewerLanePendingMinutes * time.Minute),
		}},
	}); err != nil {
		t.Fatalf("WriteDispatchState: %v", err)
	}
}

func TestReviewerLaneWithholdsHeadWithPendingDispatch(t *testing.T) {
	// #3 is the unreviewed head the lane would otherwise offer.
	seedReviewerLanePendingDispatch(t, 3, "h3")
	s := reviewerLaneJudgedTestServer(t)
	resp := decodeReviewerRoleWork(t, s)

	for _, item := range resp.Items {
		if item.Number == 3 {
			t.Fatalf("head #3 has a swarm review in flight and was still offered: %+v", resp.Items)
		}
	}
	// Only the partial head #2 is left for a worker to take, and the count
	// the autoscaler reads says exactly that.
	if len(resp.Items) != 1 || resp.Items[0].Number != 2 {
		t.Fatalf("items = %+v, want only the partial head #2", resp.Items)
	}
	if resp.OfferableTotal != 1 {
		t.Fatalf("offerable_total = %d, want 1: a pending head is not demand", resp.OfferableTotal)
	}
	// Withheld, never dropped: the lane still accounts for all four heads.
	if resp.LaneTotal != 4 || resp.Total != 4 {
		t.Fatalf("lane_total/total = %d/%d, want 4/4", resp.LaneTotal, resp.Total)
	}
	var pending *clankerRoleWorkWithheld
	for i := range resp.Withheld {
		if resp.Withheld[i].Number == 3 {
			pending = &resp.Withheld[i]
		}
	}
	if pending == nil {
		t.Fatalf("head #3 is in neither items nor withheld: %+v", resp.Withheld)
	}
	if pending.Reason != withheldReasonInFlight {
		t.Errorf("withheld #3 reason = %q, want %q", pending.Reason, withheldReasonInFlight)
	}
	if pending.Filtered != filterInFlight {
		t.Errorf("withheld #3 filtered = %q, want %q", pending.Filtered, filterInFlight)
	}
	if pending.Detail != reviewerLaneDispatchPendingDetail || pending.Short == "" {
		t.Errorf("withheld #3 carries no explanation: %+v", *pending)
	}
	if pending.Repo != "myorg/repo1" || pending.Title != "unreviewed head" {
		t.Errorf("withheld #3 does not name its head: %+v", *pending)
	}
}

func TestClaimInReviewQueueLaneRefusesHeadWithPendingDispatch(t *testing.T) {
	seedReviewerLanePendingDispatch(t, 3, "h3")
	s := reviewerLaneJudgedTestServer(t)

	rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "reviewer", "repo": "repo1", "number": 3})
	if rec.Code != http.StatusConflict {
		t.Fatalf("claim of pending head #3 = %d, want 409: %s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out["status"] != "not_in_lane" || out["ok"] != false {
		t.Fatalf("claim of pending head #3 = %+v, want not_in_lane", out)
	}

	// The rule is about THIS head's dispatch only: the partial head beside
	// it has nothing pending and is still handed out.
	rec = roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "reviewer", "repo": "repo1", "number": 2})
	if rec.Code != http.StatusOK {
		t.Fatalf("claim of head #2 = %d, want 200: %s", rec.Code, rec.Body.String())
	}
}

func TestReviewerLaneOffersHeadAfterConfiguredPendingTTL(t *testing.T) {
	seedReviewerLanePendingDispatch(t, 3, "h3")
	s := reviewerLaneJudgedTestServer(t)
	s.deps.Config.Review.PendingTTL = "2m"
	resp := decodeReviewerRoleWork(t, s)

	if resp.OfferableTotal != 2 {
		t.Fatalf("offerable_total = %d, want 2 after the pending row expired", resp.OfferableTotal)
	}
	rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "reviewer", "repo": "repo1", "number": 3})
	if rec.Code != http.StatusOK {
		t.Fatalf("claim after pending TTL = %d, want 200: %s", rec.Code, rec.Body.String())
	}
}

// A dispatch pending for an OLDER head says nothing about the current one:
// the head moved, so the review in flight is for code that is gone.
func TestReviewerLaneOffersHeadWhosePendingDispatchIsForAnOlderHead(t *testing.T) {
	seedReviewerLanePendingDispatch(t, 3, "h3-superseded")
	s := reviewerLaneJudgedTestServer(t)
	resp := decodeReviewerRoleWork(t, s)

	if resp.OfferableTotal != 2 {
		t.Fatalf("offerable_total = %d, want 2 (#2 and #3)", resp.OfferableTotal)
	}
	rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "reviewer", "repo": "repo1", "number": 3})
	if rec.Code != http.StatusOK {
		t.Fatalf("claim of head #3 = %d, want 200: %s", rec.Code, rec.Body.String())
	}
}

// The local reviewer farm now selects from this lane, and it skips a head its
// own login authored, so every offered row must name its author.
func TestReviewerLaneItemsCarryTheAuthor(t *testing.T) {
	s := reviewerLaneJudgedTestServer(t)
	resp := decodeReviewerRoleWork(t, s)
	if len(resp.Items) == 0 {
		t.Fatal("the lane offered nothing")
	}
	for _, item := range resp.Items {
		if item.Author != "alice" {
			t.Errorf("item #%d author = %q, want alice", item.Number, item.Author)
		}
		if item.HeadSHA == "" || item.Repo == "" {
			t.Errorf("item #%d is missing its repo or head: %+v", item.Number, item)
		}
	}
}
