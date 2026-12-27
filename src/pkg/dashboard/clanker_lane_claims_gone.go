package dashboard

import (
	"context"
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
//     longer finds the item either - positively: a lane that could not be
//     read keeps the claim (see laneClaimItemGone).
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

// heldClaims returns a copy of every unexpired claim, any role. The gone-item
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

// releaseGone releases claim because its item is gone, through the one path
// the hive gives a claim up by (releaseClaimsLedgerLocked, which records the
// release with clankerLaneReleaseItemGone and persists it). The decision was
// taken outside the lock, so the claim is released only if the ledger still
// holds the SAME claim (same holder, same take): a claim that was released
// and re-taken in between is a different worker's turn and is left alone.
// Nothing is settled and no dead-holder attempt is counted: a gone item has
// no head for CI or review to own, and nothing about it failed. It reports
// whether a claim was released.
func (st *clankerLaneClaimStore) releaseGone(claim clankerLaneClaim) bool {
	if st == nil {
		return false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	want := clankerLaneClaimKey(claim.Role, claim.Repo, claim.Number)
	released := st.releaseClaimsLedgerLocked(st.now(), func(key string, existing clankerLaneClaim) (string, bool) {
		same := key == want && strings.EqualFold(existing.Holder, claim.Holder) && existing.ClaimedAt.Equal(claim.ClaimedAt)
		return clankerLaneReleaseItemGone, same
	})
	return len(released) > 0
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
	// An item the enumeration withholds is still open: an issue that a claim or
	// a pull request covers leaves the actionable list and keeps a work-detail
	// row, so releasing its lane claim would take live work from its holder.
	for _, details := range actionable.WorkDetailsByRepo {
		for _, issue := range details.Issues {
			add(issue.Repo, issue.Number)
		}
		for _, pr := range details.PRs {
			add(pr.Repo, pr.Number)
		}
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
// reach (a work source without forge numbers, a tracker row), and it FAILS
// CLOSED: a lane that could not be read (a disconnected poll, a tracker
// build failure, an unreadable review queue) reads as still carrying the
// item, because releasing a live holder's claim on a failed read is the
// duplicate work this file exists to end. The lane is asked with a context
// the caller's own disconnect cannot cancel, so a worker that drops its
// connection mid-renew still gets its closed item's claim released.
func (s *Server) laneClaimItemGone(ctx context.Context, view clankerLaneOpenItems, claim clankerLaneClaim) bool {
	if s == nil || !view.positivelyLacks(claim) {
		return false
	}
	// The lane is asked as the claim's own holder: the reviewer lane's
	// admission depends on the caller, and the question is whether THIS
	// holder's item is still there.
	_, _, inLane, known, _ := s.claimInLane(context.WithoutCancel(ctx), laneClaimHolderLogin(claim.Holder), claim.Role, claim.Repo, claim.Number)
	return known && !inLane
}

// laneClaimHolderLogin is the verified login behind a claim holder: the
// holder itself, or the part before the worker instance ("login#instance").
// It is splitLaneClaimHolder's login half, shared with the presentation
// layer, so the holder format has one parser.
func laneClaimHolderLogin(holder string) string {
	login, _ := splitLaneClaimHolder(holder)
	return login
}

// releaseGoneClaimOnRenew releases holder's claim when its item is gone, and
// reports whether it did. A claim that is not the caller's, or whose item is
// still listed, is left to the ordinary renew. The claim is read as the
// ledger records it (claimRecord), not through the presence test: the caller
// renewing it is the holder, alive by definition.
func (s *Server) releaseGoneClaimOnRenew(ctx context.Context, claims *clankerLaneClaimStore, role, repo string, number int, holder string) bool {
	held, ok := claims.claimRecord(role, repo, number)
	if !ok || !strings.EqualFold(held.Holder, holder) || !claims.now().Before(held.ExpiresAt) {
		return false
	}
	if !s.laneClaimItemGone(ctx, clankerLaneOpenItemsFrom(s.lastActionableForPRModels()), held) {
		return false
	}
	if !claims.releaseGone(held) {
		return false
	}
	s.logClankerLaneGoneRelease(held, "renew")
	return true
}

// sweepGoneLaneClaims releases every claim, of any role, whose item is gone,
// whether or not its holder ever renews. It returns how many claims it
// released.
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
		s.logClankerLaneGoneRelease(claim, "sweep")
	}
	return released
}

// logClankerLaneGoneRelease names a claim the hive gave up because its item
// is gone, and which path saw it.
func (s *Server) logClankerLaneGoneRelease(claim clankerLaneClaim, via string) {
	if s == nil || s.logger == nil {
		return
	}
	s.logger.Info("[clanker-lane] released a claim whose item is no longer open",
		"role", claim.Role, "repo", claim.Repo, "number", claim.Number,
		"holder", claim.Holder, "reason", clankerLaneReleaseItemGone, "via", via)
}

// sweepLaneClaims is the ONE sweep of the lane claim registry, run where a
// lane page is served - the path every worker and every queue-depth scaler
// polls - and on the hub's cleanup tick. It applies both reasons the hive
// itself gives a claim up: the holder has no live presence
// (SweepStaleHolders, hivecommons/hive#25724) and the item is gone
// (sweepGoneLaneClaims, hivecommons/hive#25952). It returns how many claims
// it released.
func (s *Server) sweepLaneClaims(ctx context.Context, now time.Time) int {
	claims := s.clankerLaneClaims()
	if claims == nil {
		return 0
	}
	stale := claims.SweepStaleHolders(now)
	for _, rec := range stale {
		s.logClankerLaneStaleRelease(rec)
	}
	return len(stale) + s.sweepGoneLaneClaims(ctx)
}
