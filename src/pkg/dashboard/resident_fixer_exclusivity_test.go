package dashboard

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/review"
)

// hivecommons/hive#26253: the resident fixer joins the one-fixer rule. The
// rule already kept the role-work lane and the fix queue apart
// (fixer_exclusivity_test.go); these pin the third channel — the hive's own
// fix kick, recorded as a pending fix in the review dispatch state — in both
// directions: a PR with a pending resident fix is withheld from the fix
// queue's dispatch pass and a lane claim on it is refused as held naming the
// fixer, and the lane row names that holder instead of offering what the
// claim refuses.

// residentFixerTestState points the review dispatch state at a temp file and
// writes pending fixes to it, the way the eval cycle persists a planned fix
// kick.
func residentFixerTestState(t *testing.T, fixes ...review.PendingFix) {
	t.Helper()
	orig := review.ReviewDispatchStatePath
	review.ReviewDispatchStatePath = filepath.Join(t.TempDir(), "review-dispatch-state.json")
	t.Cleanup(func() { review.ReviewDispatchStatePath = orig })
	if err := review.WriteDispatchState("", review.DispatchState{GeneratedAt: time.Now(), Fixes: fixes}); err != nil {
		t.Fatal(err)
	}
}

// residentFixerHead is the head the tracker lists for oneFixerPR
// (authorOwnedLaneTestServer): a pending fix holds a PR only for its current
// head.
const residentFixerHead = "aaa"

// residentFixerPending is a fix kick delivered a minute ago for number's
// current head on the board.
func residentFixerPending(number int, agent string) review.PendingFix {
	return residentFixerPendingAt(number, agent, residentFixerHead)
}

// residentFixerPendingAt is residentFixerPending for a given head: the fix
// queue's items carry their own (oneFixerEnqueue).
func residentFixerPendingAt(number int, agent, head string) review.PendingFix {
	return review.PendingFix{
		Repo: oneFixerRepo, Number: number, HeadSHA: head, Agent: agent,
		Attempts: 1, Dispatched: time.Now().Add(-time.Minute),
	}
}

// A lane claim on a PR the resident fixer holds a pending fix on is refused
// as held, in the existing answer shape, naming the fixer agent; the other
// row stays claimable; and nothing was written to the claim ledger.
func TestResidentFixerHoldsLaneClaim(t *testing.T) {
	s, _ := oneFixerTestServer(t)
	residentFixerTestState(t, residentFixerPending(oneFixerPR, "scanner"))

	code, body := oneFixerLaneClaim(t, s, oneFixerWorker, oneFixerPR)
	if code != http.StatusConflict || body["status"] != "held" || body["ok"] != false {
		t.Fatalf("lane claim = %d %v, want 409 held", code, body)
	}
	if body["held_by"] != "scanner" {
		t.Fatalf("held_by = %v, want the resident fixer agent", body["held_by"])
	}
	reason, _ := body["reason"].(string)
	if !strings.Contains(reason, "resident fixer") || !strings.Contains(reason, "scanner") {
		t.Fatalf("reason = %q, want it to name the resident fixer and its agent", reason)
	}
	if _, ok := body["expires_at"]; !ok {
		t.Fatalf("held answer carries no expires_at: %v", body)
	}
	if _, held := s.clankerLaneClaims().liveClaim("scanner", oneFixerRepo, oneFixerPR); held {
		t.Fatal("a refused lane claim was written to the ledger")
	}

	// The PR with no pending resident fix is still claimable.
	if code, body := oneFixerLaneClaim(t, s, oneFixerWorker, oneFixerOther); code != http.StatusOK || body["status"] != "claimed" {
		t.Fatalf("claim on the free PR = %d %v, want claimed", code, body)
	}
}

// Once the pending fix is off the books (it landed a head, expired or was
// re-planned elsewhere), the lane claim succeeds again: the refusal is
// backpressure, not a park.
func TestResidentFixerLaneClaimFreesWhenFixGoes(t *testing.T) {
	s, _ := oneFixerTestServer(t)
	residentFixerTestState(t, residentFixerPending(oneFixerPR, "scanner"))
	if code, _ := oneFixerLaneClaim(t, s, oneFixerWorker, oneFixerPR); code != http.StatusConflict {
		t.Fatalf("claim while the resident fix is pending = %d, want 409", code)
	}
	residentFixerTestState(t)
	if code, body := oneFixerLaneClaim(t, s, oneFixerWorker, oneFixerPR); code != http.StatusOK || body["status"] != "claimed" {
		t.Fatalf("claim after the pending fix went = %d %v, want claimed", code, body)
	}
}

// The fix queue's dispatch pass hands a relay the NEXT candidate while a
// pending resident fix holds the first one, keeps the held PR queued, and
// offers it again once the fix is off the books.
func TestResidentFixerHoldsFixQueueDispatch(t *testing.T) {
	_, hub := oneFixerTestServer(t)
	residentFixerTestState(t, residentFixerPendingAt(oneFixerPR, "scanner", fmt.Sprintf("head-%d", oneFixerPR)))
	now := time.Now()
	a := fixConn(hub, oneFixerRelay, fixCaps(capFixPRInterrupt), now)
	b := fixConn(hub, oneFixerRelay, fixCaps(capFixPRInterrupt), now.Add(time.Second))
	oneFixerEnqueue(t, hub, oneFixerPR)
	oneFixerEnqueue(t, hub, oneFixerOther)

	first := hub.dispatchFixes([]*ContributorConnection{a}, false)
	if first == nil || first.Number != oneFixerOther {
		t.Fatalf("relay got %+v, want the next candidate #%d (not the resident-held #%d)", first, oneFixerOther, oneFixerPR)
	}
	if got := oneFixerDispatchesFor(hub, oneFixerPR); got != 0 {
		t.Fatalf("resident-held PR has %d dispatches, want 0", got)
	}
	if !oneFixerQueued(hub, oneFixerPR) {
		t.Fatal("the resident-held PR must stay queued, not be dropped")
	}

	// The pending fix is gone: the PR is the queue's to hand out again.
	residentFixerTestState(t)
	after := hub.dispatchFixes([]*ContributorConnection{b}, false)
	if after == nil || after.Number != oneFixerPR {
		t.Fatalf("after the pending fix went, relay got %+v, want #%d", after, oneFixerPR)
	}
}

// The booking half: a previewed item with a pending resident fix is not
// booked, exactly as a lane-held one is not.
func TestResidentFixerRefusesBooking(t *testing.T) {
	_, hub := oneFixerTestServer(t)
	residentFixerTestState(t, residentFixerPendingAt(oneFixerPR, "scanner", "head-resident"))
	unlock, free := hub.lockFixersForDispatch([]fixqueue.Item{{Repo: oneFixerRepo, Number: oneFixerPR, HeadSHA: "head-resident"}})
	unlock()
	if free {
		t.Fatal("a previewed PR with a pending resident fix was reported free to book")
	}
	// The same kick does not hold a head that moved since: the queue's item
	// is for a newer head, which the fixer is not working.
	unlock, free = hub.lockFixersForDispatch([]fixqueue.Item{{Repo: oneFixerRepo, Number: oneFixerPR, HeadSHA: "a-newer-head"}})
	unlock()
	if !free {
		t.Fatal("a pending fix for an older head refused the booking of the PR's new head")
	}
}

// The lane row names the resident fixer as its holder through the row's own
// claimed_by / claim_expires_at fields, and leaves a row the ledger names a
// live holder for alone.
func TestResidentFixerListingNamesHolder(t *testing.T) {
	s, _ := oneFixerTestServer(t)
	residentFixerTestState(t, residentFixerPending(oneFixerPR, "scanner"))
	future := time.Now().Add(time.Hour)
	rows := []clankerRoleWorkItem{
		{Repo: oneFixerRepo, Number: oneFixerPR},
		{Repo: oneFixerRepo, Number: oneFixerPR, ClaimedBy: "ledger#live", ClaimExpiresAt: future},
		{Repo: oneFixerRepo, Number: oneFixerOther},
	}
	s.markResidentFixerHolders(rows)
	if rows[0].ClaimedBy != "scanner" || !rows[0].ClaimExpiresAt.After(time.Now()) {
		t.Fatalf("resident-held row = %q until %v, want the fixer agent", rows[0].ClaimedBy, rows[0].ClaimExpiresAt)
	}
	if rows[1].ClaimedBy != "ledger#live" || !rows[1].ClaimExpiresAt.Equal(future) {
		t.Fatalf("a live ledger holder was overwritten: %+v", rows[1])
	}
	if rows[2].ClaimedBy != "" {
		t.Fatalf("a PR with no pending fix names %q", rows[2].ClaimedBy)
	}

	// The whole listing agrees: the row is on the page named, not offered
	// bare, and the claim on it is refused as held.
	items, _, _, _, _ := s.clankerUnclaimedItems(context.Background(), "scanner", 0)
	found := false
	for _, it := range items {
		if it.Number != oneFixerPR {
			continue
		}
		found = true
		if it.ClaimedBy != "scanner" || !it.ClaimExpiresAt.After(time.Now()) {
			t.Fatalf("lane row = claimed_by %q until %v, want the resident fixer", it.ClaimedBy, it.ClaimExpiresAt)
		}
	}
	if !found {
		t.Fatalf("#%d is not on the lane page: %+v", oneFixerPR, items)
	}
}

// ReviewFixerHeld — the planner's read — names a live lane claim's holder,
// and stops holding once the claim is released. A bare hub answers nothing.
func TestReviewFixerHeldReadsLaneClaim(t *testing.T) {
	s, _ := oneFixerTestServer(t)
	if _, held := s.ReviewFixerHeld(oneFixerRepo, oneFixerPR); held {
		t.Fatal("a PR nobody holds reads as held")
	}
	if code, _ := oneFixerLaneClaim(t, s, oneFixerWorker, oneFixerPR); code != http.StatusOK {
		t.Fatalf("lane claim status %d", code)
	}
	holder, held := s.ReviewFixerHeld(oneFixerRepo, oneFixerPR)
	if !held || holder != oneFixerFarm+"#"+oneFixerWorker {
		t.Fatalf("ReviewFixerHeld = %q, %v; want the lane claim holder", holder, held)
	}
	if _, held := s.ReviewFixerHeld(oneFixerRepo, oneFixerOther); held {
		t.Fatal("the other PR reads as held with no claim on it")
	}
	var none *Server
	if _, held := none.ReviewFixerHeld(oneFixerRepo, oneFixerPR); held {
		t.Fatal("a nil server answers held")
	}
}
