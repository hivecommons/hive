package dashboard

import (
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The hive's own stale draft is unfinished work (hivecommons/hive#27329).
//
// A draft pull request was offered to nobody: the simple workflow's lane
// skipped every draft, and the enumeration listed one as stale only when the
// App bot opened it more than 48 hours ago. A draft a hive worker opened under
// an owner's account that then conflicted sat for four days as "PR waiting"
// while two merged pull requests had already done its work. A worker would
// have found that in minutes.
//
// A draft opened by the hive or under one of its owners' accounts that nothing
// has moved for hub.pr_wait_own_draft_idle is therefore offered to workers like
// any other rework, with the job in its title: finish it and mark it ready, or
// close it when its work is already merged. A contributor's draft is never
// offered this way: the adoption clock is what takes that over
// (pkg/github/automerge/automerge_draft_takeover.go), and the hive's copy of it
// is then a draft of the hive's own.

// finishDraftAsk is the whole job, put before the title because every worker,
// farm or relay, is shown the title.
const finishDraftAsk = "Finish this draft: read what is on its branch, bring it up to date with its base, finish the work and mark it ready for review; or close it with a comment naming the merged pull request that already did its work"

// finishDraftReason is the fix-queue reason of such a draft handed to a relay:
// a draft has no stage record, so no recorded reason describes it.
const finishDraftReason = "own-draft-idle"

// finishDraftTitle is the title a worker is given for such a draft.
func finishDraftTitle(title string) string {
	return strings.TrimSpace(finishDraftAsk + ". " + title)
}

// simpleOwnDraft reports a draft pull request that is the hive's own
// unfinished work: opened by one of the hive's posting identities or under
// one of its owners' accounts.
func (s *Server) simpleOwnDraft(it StageTrackerItem) bool {
	if it.Kind != "pr" || !slices.Contains(it.Modifiers, modDraft) {
		return false
	}
	// Only a draft the hive's own App opened is the hive's to finish once it
	// rests. A draft under a person's login (an owner's account, a
	// maintainer's relay) is that author's: it waits for the author and
	// follows the takeover clock every contributor's pull request does
	// (stageTrackerPRWaitContributor), and no row says a worker takes it
	// (hivecommons/hive#27691).
	return s.hiveAuthoredReworkItem(it)
}

// ownDraftIdleAfter resolves hub.pr_wait_own_draft_idle. ok is false when the
// setting is off.
func (s *Server) ownDraftIdleAfter() (time.Duration, bool) {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return config.DefaultPRWaitOwnDraftIdle, true
	}
	return s.deps.Config.HubView().PRWaitOwnDraftIdleAfter()
}

// stageTrackerQuietSince is when the row last moved: the newest of its last
// recorded progress, its last update and its creation. Zero when the row
// carries none of them.
func stageTrackerQuietSince(it StageTrackerItem) time.Time {
	var at time.Time
	note := func(t *time.Time) {
		if t != nil && t.After(at) {
			at = *t
		}
	}
	if it.Work != nil {
		note(it.Work.LastProgressAt)
		note(it.Work.LastPushAt)
	}
	note(it.UpdatedAt)
	note(it.CreatedAt)
	return at
}

// simpleOwnDraftOfferAt is when the hive's own draft goes on offer: its idle
// limit after it last moved, and after the last worker's turn on this head.
// ok is false when the row is not the hive's own draft, the setting is off, or
// the row does not say when it last moved (an unknown age offers nothing).
func (s *Server) simpleOwnDraftOfferAt(it StageTrackerItem) (at time.Time, ok bool) {
	idle, on := s.ownDraftIdleAfter()
	if !on || !s.simpleOwnDraft(it) {
		return time.Time{}, false
	}
	quiet := stageTrackerQuietSince(it)
	if quiet.IsZero() {
		return time.Time{}, false
	}
	if turn, taken := s.ownDraftTurns().last(s.canonicalLaneRepo(it.Repo), it.Number, it.Head); taken && turn.At.After(quiet) {
		quiet = turn.At
	}
	return quiet.Add(idle), true
}

// simpleOwnDraftSpent reports a draft head that had its full number of worker
// turns and is still a draft at the same head, until it is due for another round
// (hub.pr_takeover_limit, prRetryPause).
func (s *Server) simpleOwnDraftSpent(it StageTrackerItem) bool {
	turn, taken := s.ownDraftTurns().last(s.canonicalLaneRepo(it.Repo), it.Number, it.Head)
	rounds := turn.Count / config.SimpleWorkflowMaxUnmovedTurns
	_, on := s.prTakeoverLimit()
	if !taken || rounds == 0 || on && turn.Count%config.SimpleWorkflowMaxUnmovedTurns != 0 {
		return false // with the retries on, a round is under way
	}
	return !on || time.Now().Before(s.simpleOwnDraftRetryAt(it))
}

// simpleOwnDraftRetryAt is when a spent draft head is due for its next round,
// zero when that has no pause.
func (s *Server) simpleOwnDraftRetryAt(it StageTrackerItem) time.Time {
	turn, _ := s.ownDraftTurns().last(s.canonicalLaneRepo(it.Repo), it.Number, it.Head)
	rounds := turn.Count / config.SimpleWorkflowMaxUnmovedTurns
	limit, on := s.prTakeoverLimit()
	if !on || rounds <= limit {
		return time.Time{}
	}
	return turn.At.Add(s.prRetryPause(rounds - limit))
}

// The loop guard for a draft. A pull request's turns are counted on its stage
// record (stagelabels.ReworkRequeue); a draft has none, so its turns are
// counted here, per head, in memory. A restart forgets them, which costs at
// most one more round of turns.

type ownDraftTurn struct {
	Head  string
	Count int
	At    time.Time
	// prevAt is At before the last booked turn, and droppedAt when the fix
	// queue dropped a hand-out no worker got (unbook).
	prevAt, droppedAt time.Time
}

type ownDraftTurnBook struct {
	mu    sync.Mutex
	turns map[string]ownDraftTurn
}

// ownDraftTurnBooks is keyed by server so that Server needs no new field (its
// line numbers are cited by the API reference). One hive runs one.
var ownDraftTurnBooks sync.Map

func (s *Server) ownDraftTurns() *ownDraftTurnBook {
	v, _ := ownDraftTurnBooks.LoadOrStore(s, &ownDraftTurnBook{turns: map[string]ownDraftTurn{}})
	return v.(*ownDraftTurnBook)
}

func (b *ownDraftTurnBook) last(repo string, number int, head string) (ownDraftTurn, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	turn, ok := b.turns[authorOwnedLaneItemKey(repo, number)]
	if !ok || !strings.EqualFold(turn.Head, head) {
		return ownDraftTurn{}, false
	}
	return turn, true
}

// book counts one worker's turn on head; a new head starts the count over.
func (b *ownDraftTurnBook) book(repo string, number int, head string, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	key := authorOwnedLaneItemKey(repo, number)
	turn := b.turns[key]
	if !strings.EqualFold(turn.Head, head) {
		turn = ownDraftTurn{Head: head}
	}
	turn.Count++
	turn.prevAt, turn.At = turn.At, now
	b.turns[key] = turn
}

// unbook takes back the last turn on head: the fix queue dropped the hand-out
// before a worker got it. The draft's idle clock stands where it stood, and the
// row rests for laneReworkDropWait (recentlyDropped).
func (b *ownDraftTurnBook) unbook(repo string, number int, head string, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	key := authorOwnedLaneItemKey(repo, number)
	turn, ok := b.turns[key]
	if !ok || !strings.EqualFold(turn.Head, head) || turn.Count <= 0 {
		return
	}
	turn.Count--
	turn.At, turn.droppedAt = turn.prevAt, now
	b.turns[key] = turn
}

func (b *ownDraftTurnBook) recentlyDropped(repo string, number int, head string, now time.Time) bool {
	turn, ok := b.last(repo, number, head)
	return ok && !turn.droppedAt.IsZero() && now.Sub(turn.droppedAt) < laneReworkDropWait
}

// simpleBookOwnDraftTurn books the turn a lane claim starts on a pull request
// that has no stage record, which is how a draft is told here.
func (s *Server) simpleBookOwnDraftTurn(repo string, number int, head string, now time.Time) {
	if head == "" {
		return
	}
	if _, recorded := s.stageStoreOrShared().Get(stagelabels.Key(s.canonicalLaneRepo(repo), number)); recorded {
		return
	}
	s.ownDraftTurns().book(s.canonicalLaneRepo(repo), number, head, now)
}
