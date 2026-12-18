package dashboard

import (
	"context"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A PR parked at 085-needs-decision with a direction for its author
// (hivecommons/hive#24343).
//
// The fix queue only carries stage-072 rework (requeueLostRework), and a
// delegated direction on a person's or owner's PR is deliberately not adopted
// by the hive (delegatedecision.DirectionCarrier, hivecommons/hive#15202).
// Before this, the direction lived only in a PR comment: the fix queue had no
// entry, the stage record no claim, and there was no expiry or return path.
// Observed 2026-12-16 on hivecommons/hive#24343: the owner's relay pushed the
// review follow-ups, the review swarm parked the head at requires_human while
// the relay was offline, and when it came back it asked for work, found no
// queue entry, and reported "no work" while the direction sat unread.
//
// The delegated decision now keeps the direction on the stage record for a PR
// with no contributor hive to carry it (recordAuthorDirection), and at every
// task boundary the hub puts such a PR back in the author's fix queue from that
// record, or from a changes-requested review in the review store. Deliveries
// are bounded per head by the store's AuthorDirection budget: a relay that
// already has the work is not handed it twice, and a spent budget leaves the
// row to the human path.

const (
	// authorDirectionReason is the fixqueue cause signature for a fix that
	// carries a recorded direction rather than a failing check or a
	// conflict. fixPRStateOf treats it like a check reason and drops the
	// item when the head moved.
	authorDirectionReason = "author-direction"
	// authorDirectionClaimTTL is how old a direction may be and still be
	// offered to the author's relay. Past it the direction is stale: the row
	// stays at needs-decision for a person instead of resurfacing after a
	// long outage. A working day.
	authorDirectionClaimTTL = 24 * time.Hour
	// authorDirectionMaxClaims is how many times one head's direction is
	// handed out before the row is left to the human path. It mirrors
	// fixTaskMaxAttempts: a relay that keeps coming back without pushing is
	// not handed the same direction forever.
	authorDirectionMaxClaims = 3
	// authorDirectionClaimInterval spaces those claims, so a completion
	// that pushed nothing is not interrupted straight back into the same
	// relay before the stage pass has seen the head.
	authorDirectionClaimInterval = 15 * time.Minute
)

// recordAuthorDirection keeps text as the author direction for repo#number at
// head on the item's stage record. The delegated decision calls it for a PR
// with no contributor hive to carry the direction (a person's or owner's PR),
// so the author's own relay can claim it on its next ready. It reports whether
// the record was written.
func (s *Server) recordAuthorDirection(repoFull string, number int, head, text, actor string) bool {
	head, text = strings.TrimSpace(head), strings.TrimSpace(text)
	if head == "" || text == "" || number <= 0 {
		return false
	}
	store := s.stageStoreOrShared()
	if store == nil {
		return false
	}
	key := stagelabels.Key(repoFull, number)
	if _, ok := store.Get(key); !ok {
		// The stage pass has not recorded the row yet. Creating one here could
		// put it in the wrong stage, so the direction stays in the PR comment;
		// the un-park sweep records that comment in the review store, which
		// requeueDirectedWork reads once the row exists.
		return false
	}
	return store.SetAuthorDirection(key, stagelabels.AuthorDirection{
		Head: head, Text: text, Actor: strings.TrimSpace(actor), At: time.Now(),
	})
}

// directionRequestsStore is the recorded-review store the hub reads when the
// stage record holds no direction of its own.
func (h *ContributeWSHub) directionRequestsStore() review.HumanChangeRequestStore {
	if h.directionRequests != nil {
		return h.directionRequests()
	}
	return review.DefaultHumanChangeRequests()
}

// claimAuthorDirection books one delivery of key's direction for head and
// enqueues item as one step: the budget is spent only when the scheduler
// accepts the item, so a queue race cannot starve a direction. The budget is
// never spent within authorDirectionClaimInterval of the last delivery (or of
// a completion hold) and at most authorDirectionMaxClaims per head. A PR with
// no stage record has no budget to book and is refused. fixQueueMu serialises
// the read-modify-write against the hub's other budget updates; the scheduler
// is taken under it and takes no hub lock of its own.
func (h *ContributeWSHub) claimAuthorDirection(user string, sched *fixqueue.Scheduler, key, head string, item fixqueue.Item, now time.Time) bool {
	h.fixQueueMu.Lock()
	defer h.fixQueueMu.Unlock()
	store := h.stageStoreOrShared()
	if store == nil {
		return false
	}
	rec, ok := store.Get(key)
	if !ok {
		return false
	}
	before := rec.AuthorDirection
	st := before
	if !st.ClaimedAt.IsZero() && now.Sub(st.ClaimedAt) < authorDirectionClaimInterval {
		return false
	}
	if st.Head != head {
		// A new head is a new direction: its delivery budget starts over.
		// A review-store direction has no stage-record text, so the reset
		// also clears nothing the caller needs (the ask is re-read from the
		// review store each time).
		st = stagelabels.AuthorDirection{Head: head}
	}
	if st.Count >= authorDirectionMaxClaims {
		return false
	}
	st.Count++
	st.ClaimedAt = now
	if !store.SetAuthorDirection(key, st) {
		return false
	}
	if !sched.Enqueue(user, item) {
		// Nothing was delivered: hand the budget back.
		store.SetAuthorDirection(key, before)
		return false
	}
	return true
}

// holdAuthorDirection restarts key's delivery interval: the relay just
// finished, declined or gave up a task on the PR, and the stage pass has yet
// to see whatever it pushed. Without it a long fix would let the very next
// ready book a fresh claim, and three claims could burn in minutes.
func (h *ContributeWSHub) holdAuthorDirection(key string, now time.Time) {
	h.fixQueueMu.Lock()
	defer h.fixQueueMu.Unlock()
	store := h.stageStoreOrShared()
	if store == nil {
		return
	}
	rec, ok := store.Get(key)
	if !ok || rec.AuthorDirection.Head == "" {
		return
	}
	st := rec.AuthorDirection
	st.ClaimedAt = now
	store.SetAuthorDirection(key, st)
}

// authorDirectionOwed re-checks, at dispatch time, the direction an
// author-direction item was queued from, and returns the direction text the
// trusted source holds now. The queued Summary is a copy taken at the ready
// that enqueued it; between then and the dispatch the row can leave
// 085-needs-decision (a human merges, approves or re-decides it on the same
// head) or the direction can be cleared, replaced or expire, and none of
// those moves the PR's head, so the head-moved check in fixPRStateOf alone
// kept the item queued and the relay was sent a fix for a direction that was
// already settled (hivecommons/hive#24372). dropClosedFixes calls this right
// before the fix-pr goes out. The precedence matches requeueDirectedWork:
// the stage record's own direction for the head first, else a non-approval
// changes request in the review store.
func (h *ContributeWSHub) authorDirectionOwed(it fixqueue.Item, now time.Time) (string, bool) {
	store := h.stageStoreOrShared()
	if store == nil {
		return "", false
	}
	repo := h.canonicalRepoKey(it.Repo)
	key := stagelabels.Key(repo, it.Number)
	rec, ok := store.Get(key)
	if !ok || rec.Stage != stagelabels.NeedsDecision {
		// The row left 085: the direction was settled by a person, and the
		// stage engine owns the row from here.
		return "", false
	}
	if dir := rec.AuthorDirection; dir.Head == it.HeadSHA && strings.TrimSpace(dir.Text) != "" &&
		!dir.At.IsZero() && now.Sub(dir.At) <= authorDirectionClaimTTL {
		return strings.TrimSpace(dir.Text), true
	}
	if req, ok := h.directionRequestsStore().For(repo, it.Number, it.HeadSHA); ok && !req.IsApproval() {
		at := req.RecordedAt
		if at.IsZero() {
			at = req.CommentedAt
		}
		if !at.IsZero() && now.Sub(at) <= authorDirectionClaimTTL {
			return strings.TrimSpace(req.Body), true
		}
	}
	return "", false
}

// requeueDirectedWork puts back in user's fix queue every open PR of theirs
// the stage store holds at 085-needs-decision whose current head carries a
// direction younger than authorDirectionClaimTTL and not already queued or in
// flight. The stage record's own direction (written by the delegated decision)
// wins; else a non-approval changes request in the review store is used. It
// returns how many PRs were requeued.
func (h *ContributeWSHub) requeueDirectedWork(user string, sched *fixqueue.Scheduler) int {
	store := h.stageStoreOrShared()
	if store == nil || sched == nil || strings.TrimSpace(user) == "" {
		return 0
	}
	owed := store.ByAuthor(user, stagelabels.NeedsDecision)
	if len(owed) == 0 {
		return 0
	}
	held := map[string]bool{}
	for _, it := range sched.Queued(user) {
		held[it.Key()] = true
	}
	for _, d := range sched.InFlight(user) {
		for _, it := range d.Items {
			held[it.Key()] = true
		}
	}
	requests := h.directionRequestsStore()
	open := h.openPRIndex()
	h.warmReworkPRStatesForUsers([]string{user}, open)
	now := time.Now()
	n := 0
	for _, ai := range owed {
		if held[ai.Key] {
			continue
		}
		repo, number := splitStageKey(ai.Key)
		if repo == "" || number == 0 {
			continue
		}
		if gone := h.reworkCandidateGone(open, repo, number, ai.Record, true, time.Time{}, now); gone != "" {
			if gone == fleetReworkGoneForgeClosed || gone == fleetReworkGoneLookupClosed {
				h.forgetClosedStageRecord(repo, number)
			}
			continue
		}
		if h.repoArchived(repo) {
			continue
		}
		if _, pushHeld := h.contributorRepoPushHeldLogin(user, h.canonicalRepoKey(repo), now); pushHeld {
			// The contributor cannot push there: the stage engine hands the
			// PR to a person instead (hivecommons/hive#23927).
			continue
		}
		// The direction is keyed by the head it was written on, so read the
		// PR's current head before using it: a moved head is a different
		// direction and the stage pass restages the row.
		title, url, head := h.fixPRMeta(context.Background(), repo, number)
		head = strings.TrimSpace(head)
		if head == "" {
			continue
		}
		ask, at := "", time.Time{}
		if dir := ai.Record.AuthorDirection; dir.Head == head && strings.TrimSpace(dir.Text) != "" &&
			!dir.At.IsZero() && now.Sub(dir.At) <= authorDirectionClaimTTL {
			ask, at = strings.TrimSpace(dir.Text), dir.At
		} else if req, ok := requests.For(repo, number, head); ok && !req.IsApproval() {
			ask = strings.TrimSpace(req.Body)
			at = req.RecordedAt
			if at.IsZero() {
				at = req.CommentedAt
			}
		}
		if ask == "" {
			continue
		}
		if at.IsZero() || now.Sub(at) > authorDirectionClaimTTL {
			continue
		}
		item := fixqueue.Item{
			Repo: h.canonicalRepoKey(repo), Number: number, HeadSHA: head, OpenedAt: at,
			Title: title, URL: url,
			Cause:                 fixqueue.Cause{Signature: authorDirectionReason},
			Summary:               ask,
			HumanChangesRequested: true,
			// Bind the direction to its author so the global queue's
			// dispatch filter offers it to the author's relay only
			// (hivecommons/hive#24343).
			Owner: user,
			// The direction is for the PR's author, so the PR is theirs
			// (hivecommons/hive#24967).
			Author: user,
		}
		if !h.claimAuthorDirection(user, sched, ai.Key, head, item, now) {
			continue
		}
		h.rememberFixOwner(user, item.Key())
		h.logger.Info("[contribute-ws] fix queue: requeued a parked direction for its author",
			"username", user, "pr", item.Key(), "head", shortSHA(head), "direction_age", now.Sub(at).Round(time.Minute).String())
		n++
	}
	return n
}
