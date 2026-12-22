package dashboard

import (
	"context"
	"log/slog"
	"strings"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// ── releasing a claim whose item is gone (hivecommons/hive#25952) ──────────
//
// A lane claim used to end only by TTL expiry, the store's size cap or the
// holder's own release. Nothing ended it when the claimed pull request or
// issue closed or merged, and renew moved the expiry without looking at the
// item, so a worker that kept its heartbeat going held a claim on a closed PR
// for as long as its turn ran - counted against its own capacity and its
// login's max_runners while open work had no worker. With the durable ledger
// the claim outlived a hive restart too.
//
// The rule here is deliberately narrow. A claim is released as gone only when
// BOTH of these hold:
//
//  1. the last enumeration is authoritative for the item (it ran after the
//     claim was taken, is not the copy a restarted process read back from
//     disk, is not a last-good copy for the item's repository, and lists at
//     least one open item) and it does not list the item as open; and
//  2. the lane-membership check the claim endpoint applies (claimInLane) no
//     longer finds the item either.
//
// An item the enumeration still lists - a head whose review is settled, a PR
// whose pushed head is still running checks, an issue the admission ladder
// withholds - is NOT gone: its holder may be mid-turn on it, a reviewer's
// verdict is checked against the live claim, and releasing it would hand the
// same item to a second worker. Those claims keep renewing and end with the
// holder's own release or the TTL, exactly as before.

const (
	// clankerLaneStatusItemGone is the renew refusal for a claim whose item
	// the hive no longer lists as open work: it closed or merged (or left the
	// enumeration altogether). The claim is released by the same answer.
	clankerLaneStatusItemGone = "item_gone"
	// clankerLaneReleaseItemGone is the release-audit reason the hive records
	// when IT releases a claim because the item is gone, on renew or on the
	// lane sweep. No relay sends it; it never settles the item.
	clankerLaneReleaseItemGone = "item_gone"
)

// heldClaims returns a copy of every live claim, any role. The gone-item
// sweep reads it and decides OUTSIDE the store lock, because the lane
// membership check reads the store itself (settledFor).
func (st *clankerLaneClaimStore) heldClaims() []clankerLaneClaim {
	if st == nil {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.refreshIfChangedLocked()
	st.pruneLocked(st.now())
	out := make([]clankerLaneClaim, 0, len(st.claims))
	for _, claim := range st.claims {
		out = append(out, claim)
	}
	return out
}

// releaseGone releases claim because its item is gone, and records the
// release with clankerLaneReleaseItemGone. The decision was taken outside the
// lock, so the claim is released only if the ledger still holds the SAME
// claim (same holder, same take): a claim that was released and re-taken in
// between is a different worker's turn and is left alone. Nothing is settled:
// a gone item has no head for CI or review to own. It reports whether a claim
// was released.
func (st *clankerLaneClaimStore) releaseGone(claim clankerLaneClaim) bool {
	if st == nil {
		return false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	unlockLedger := st.lockLedgerLocked()
	if unlockLedger != nil {
		defer unlockLedger()
	}
	now := st.now()
	st.pruneLocked(now)
	key := clankerLaneClaimKey(claim.Role, claim.Repo, claim.Number)
	existing, ok := st.claims[key]
	if !ok || !strings.EqualFold(existing.Holder, claim.Holder) || !existing.ClaimedAt.Equal(claim.ClaimedAt) {
		return false
	}
	delete(st.claims, key)
	st.recordReleaseLocked(clankerLaneReleaseRecord{
		Role: existing.Role, Repo: existing.Repo, Number: existing.Number,
		Holder: existing.Holder, Reason: clankerLaneReleaseItemGone, At: now,
	})
	st.persistLocked()
	return true
}

// clankerLaneOpenItems is what the last enumeration says is open, with the
// markers that decide whether its silence about an item means anything.
type clankerLaneOpenItems struct {
	// authoritative is false when the snapshot cannot prove absence: there is
	// none yet, it is the copy restored from disk at startup, it carries a
	// stale share it cannot attribute to named repositories, or it lists
	// nothing open at all (an empty enumeration is far more often a failed or
	// not-yet-run one than a hive whose every item closed at once).
	authoritative bool
	// generatedAt is when the enumeration ran.
	generatedAt time.Time
	// staleRepos are the repositories whose share is a last-good copy.
	staleRepos []string
	// open maps an item number to the repositories that list it open.
	open map[int][]string
}

// laneRepoSpellingsMatch reports whether two repository spellings can name
// the same repository, short or qualified on either side. It errs toward a
// match: a match keeps a claim, so a spelling difference never releases one.
func laneRepoSpellingsMatch(a, b string) bool {
	a, b = normalizeClankerLaneRepo(a), normalizeClankerLaneRepo(b)
	return laneRepoMatches(a, b) || laneRepoMatches(b, a)
}

// clankerLaneOpenItemsFrom indexes one enumeration snapshot: every issue and
// pull request it carries as open, in any list. Drafts and held items count as
// open - they are - so only an item no list carries reads as gone.
func clankerLaneOpenItemsFrom(actionable *ghpkg.ActionableResult) clankerLaneOpenItems {
	view := clankerLaneOpenItems{open: map[int][]string{}}
	if actionable == nil {
		return view
	}
	view.generatedAt = actionable.GeneratedAt
	view.staleRepos = actionable.StaleRepos
	add := func(repo string, number int) {
		if number > 0 {
			view.open[number] = append(view.open[number], repo)
		}
	}
	for _, issue := range actionable.Issues.Items {
		add(issue.Repo, issue.Number)
	}
	for _, prs := range [][]ghpkg.PullRequest{actionable.PRs.Items, actionable.PRs.Held, actionable.PRs.StaleDrafts, actionable.PRs.DraftFirst} {
		for _, pr := range prs {
			add(pr.Repo, pr.Number)
		}
	}
	for _, held := range actionable.Hold.Items {
		add(held.Repo, held.Number)
	}
	unattributedStale := !actionable.StaleSince.IsZero() && len(actionable.StaleRepos) == 0
	view.authoritative = !actionable.GeneratedAt.IsZero() && actionable.RestoredAt.IsZero() && !unattributedStale && len(view.open) > 0
	return view
}

// positivelyLacks reports whether the enumeration is evidence that claim's
// item is no longer open: it is authoritative, it ran AFTER the claim was
// taken (the claim was accepted from an enumeration that listed the item, so
// only a later one can have seen it go), the item's repository was read for
// real, and no list carries the item.
func (v clankerLaneOpenItems) positivelyLacks(claim clankerLaneClaim) bool {
	if !v.authoritative || !v.generatedAt.After(claim.ClaimedAt) {
		return false
	}
	for _, stale := range v.staleRepos {
		if laneRepoSpellingsMatch(stale, claim.Repo) {
			return false
		}
	}
	for _, repo := range v.open[claim.Number] {
		if laneRepoSpellingsMatch(repo, claim.Repo) {
			return false
		}
	}
	return true
}

// laneClaimItemGone is the ONE gone decision renew and the sweep share: the
// enumeration positively lacks the item AND the claim endpoint's own
// lane-membership check no longer finds it. The second half keeps the claim
// of an item the lane serves from somewhere the enumeration lists do not
// reach (a work source without forge numbers, a tracker row).
func (s *Server) laneClaimItemGone(ctx context.Context, view clankerLaneOpenItems, claim clankerLaneClaim) bool {
	if s == nil || !view.positivelyLacks(claim) {
		return false
	}
	_, inLane := s.claimInLane(ctx, claim.Role, claim.Repo, claim.Number)
	return !inLane
}

// releaseGoneClaimOnRenew releases holder's claim when its item is gone, and
// reports whether it did. A claim that is not the caller's, or whose item is
// still listed, is left to the ordinary renew.
func (s *Server) releaseGoneClaimOnRenew(ctx context.Context, claims *clankerLaneClaimStore, role, repo string, number int, holder string) bool {
	held, ok := claims.liveClaim(role, repo, number)
	if !ok || !strings.EqualFold(held.Holder, holder) {
		return false
	}
	if !s.laneClaimItemGone(ctx, clankerLaneOpenItemsFrom(s.lastActionableForPRModels()), held) {
		return false
	}
	if !claims.releaseGone(held) {
		return false
	}
	slog.Info("lane claim released on renew: item is gone", "role", held.Role, "repo", held.Repo, "number", held.Number, "holder", held.Holder)
	return true
}

// sweepGoneLaneClaims releases every claim, of any role, whose item is gone,
// whether or not its holder ever renews. It runs when a lane page is served -
// the path every worker and every queue-depth scaler polls - so a claim on a
// closed item ends no later than the first lane read after the enumeration
// that saw it go. It returns how many claims it released.
func (s *Server) sweepGoneLaneClaims(ctx context.Context) int {
	claims := s.clankerLaneClaims()
	if claims == nil {
		return 0
	}
	held := claims.heldClaims()
	if len(held) == 0 {
		return 0
	}
	view := clankerLaneOpenItemsFrom(s.lastActionableForPRModels())
	if !view.authoritative {
		return 0
	}
	released := 0
	for _, claim := range held {
		if !s.laneClaimItemGone(ctx, view, claim) || !claims.releaseGone(claim) {
			continue
		}
		released++
		slog.Info("lane claim released by sweep: item is gone", "role", claim.Role, "repo", claim.Repo, "number", claim.Number, "holder", claim.Holder)
	}
	return released
}
