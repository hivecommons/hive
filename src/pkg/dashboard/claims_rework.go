package dashboard

// The rework call (operator policy): an item whose PR has failed CI or had
// changes requested at its current head is offered back to its claim holder for
// a short acceptance window (hub.rework_accept_window_s, default 60s). A holder
// that does not take the call inside the window — by renewing or re-claiming the
// item through the ordinary claim paths — loses the claim and the item returns
// to the ready pool, WHATEVER its connection state. That last clause is the
// whole point: the existing disconnect releaser and the liveness reaper
// (claims_reaper.go) both need the holder to be gone, or at least to have no
// live socket. The measured failure this rule ends was a holder that was online
// and simply not acting: claims on CI-failing heads sat 12-36 hours while the
// board promised "hive adopts it in 1h26m", and a dead agent's claim was never
// released until a person force-released it.
//
// What makes an item "rework-blocked" (never anything else):
//
//   - the duplicate-PR ledger must name an OPEN pull request for the claimed
//     issue (Dependencies.IssueClaimed, the same ledger the PR-held claim sweep
//     reads), and that PR must be the holder's own — or, for a hive agent, a
//     hive-authored PR covering the issue (agentCoveringPR), because an agent's
//     claim is named after the agent while the PR carries the hive's App login;
//   - the stage store must hold that PR at a stage that hands the work back to
//     its author (072 returned-to-contributor, 071 needs-author), with a reason
//     whose stagelabels.NudgeReasonSlug is CI failure or reviewer
//     changes-requested. A conflicting head, a DCO repair, a pending check or a
//     healthy head is NOT a rework call: the claim stays exactly as today.
//
// The acceptance signal reuses what already exists: a claim holder renewing or
// re-claiming the item goes through claims.Ledger.Claim, which fires the
// ledger's OnClaimed hook (InstallClaimHooks). noteReworkAccepted is appended to
// that same hook, so the "renew", "re-claim" and relay claim-on-start paths all
// count. A connected contributor, whose only claim writes are hub upkeep, takes
// the call with the relay frame "rework_accept" (handleReworkAccept). The hub's own automatic upkeep is NOT an
// acceptance: the lease renewal that rides every progress, park and pause
// message (renewClaimForLease) and the PR-held sweep's HoldForPR re-hold both
// reach OnClaimed as OutcomeRenewed, so they run under
// withoutReworkAcceptance, which makes noteReworkAccepted ignore them. Without
// that an online holder would accept every call just by staying connected,
// which is the failure this rule exists to end.
//
// Expiry releases through claims.Ledger.ReleaseClaimRevision — the primitive the
// disconnect release and the liveness reaper end at — with the revision observed
// for this sweep. ReleaseClaimRevision only drops that exact revision, so a
// renewal that lands between the observation and the release wins: the release
// reports false and the holder keeps the claim. OnReleased then posts the forge
// release marker, removes the claim labels and emits the ClaimReleased stage
// fact exactly once, as for every other release.
//
// Humans: a person's claim follows the same rule, at the same window and with
// the same acceptance (a POST /api/claims renew/re-claim). The operator's
// "even if a contributor is online" reads as including people, and an item that
// failed CI or had changes requested is not being worked by an absent-by-choice
// holder in any productive sense; a person who is mid-rework can re-claim in
// one click and the window is configurable. External bots (KindExternal) are
// left out: they have no claim path to take the call with, so the rule could
// only ever release and never be accepted.

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// reworkOfferTickInterval is how often the rework-call sweep runs. It must be
// well under the configured floor (15s) so even the shortest window is checked
// more than once; 5s keeps a 60s window at 60-65s. It is a variable only so the
// test binary can park the background loop (see claims_rework_loop_test.go).
var reworkOfferTickInterval = 5 * time.Second

const (
	// claimReleaseReasonReworkNotAccepted is the ledger release reason recorded
	// when a rework call expires. It is not an expiry, so OnReleased posts the
	// release marker that ends the forge-visible 🔒 until=.
	claimReleaseReasonReworkNotAccepted = "rework call not accepted within the acceptance window"
)

// reworkOfferState is one open (or accepted-for-this-blocker) rework call.
type reworkOfferState struct {
	Holder   string
	HolderID string
	Kind     claims.Kind
	// Blocker is the fingerprint of the rework state this call was made for
	// (PR, head and reason class). An accepted call is not repeated for the same
	// fingerprint; a new head or a different reason is a fresh call.
	Blocker string
	PRKey   string
	Head    string
	Reason  string
	// OfferedAt / ExpiresAt bound the acceptance window.
	OfferedAt time.Time
	ExpiresAt time.Time
	// Accepted records that the holder took the call (a claim renew or re-claim
	// inside the window). The claim then stays for this blocker.
	Accepted bool
}

// reworkBlocker is what makes one claim rework-blocked.
type reworkBlocker struct {
	// Reason is the nudge reason class: stagelabels.NudgeReasonCIFailure or
	// NudgeReasonChangesRequested.
	Reason string
	// PRKey is the stagelabels key ("owner/repo#N") of the PR that needs rework.
	PRKey string
	// Head is the PR head the stage pass evaluated.
	Head string
}

func (b reworkBlocker) fingerprint() string {
	return b.PRKey + "|" + b.Head + "|" + b.Reason
}

// reworkAcceptWindow is hub.rework_accept_window_s with its default applied.
// Zero means the rule is off.
func (h *ContributeWSHub) reworkAcceptWindow() time.Duration {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.Config == nil {
		return config.DefaultReworkAcceptWindow
	}
	return h.server.deps.Config.HubView().EffectiveReworkAcceptWindow()
}

// claimReworkEligible reports whether c is a claim kind the rework call may
// ever be made to. See the file comment for why external bots are excluded and
// humans are included.
func claimReworkEligible(c claims.Claim) bool {
	switch c.Kind {
	case claims.KindContributor, claims.KindAgent, claims.KindHuman:
		return true
	}
	return false
}

// reworkBlockerFor reports the rework state blocking c, if any. It reads only
// the duplicate-PR ledger and the stage store; it never calls GitHub.
func (h *ContributeWSHub) reworkBlockerFor(c claims.Claim) (reworkBlocker, bool) {
	pr, ok := h.reworkBlockingPR(c)
	if !ok {
		return reworkBlocker{}, false
	}
	store := h.stageStoreOrShared()
	if store == nil {
		return reworkBlocker{}, false
	}
	repo := coveringPRRepo(pr)
	prKey := stagelabels.Key(repo, pr.PRNumber)
	rec, ok := store.Get(prKey)
	if !ok {
		return reworkBlocker{}, false
	}
	if rec.DuplicateHold.Winner > 0 {
		// No repair lifts a duplicate hold (hivecommons/hive#29023).
		return reworkBlocker{}, false
	}
	// 072 hands a clanker's PR back to its author; 071 hands a person's or a
	// trusted author's PR back. Both mean "work owed by the author", which is
	// what the rework call is about; the hive's own fix lane (070/074) is
	// already someone's job and is left alone.
	if rec.Stage != stagelabels.ReturnedToContributor && rec.Stage != stagelabels.NeedsAuthor {
		return reworkBlocker{}, false
	}
	reason := stagelabels.NudgeReasonSlug(rec.Reason)
	if reason != stagelabels.NudgeReasonCIFailure && reason != stagelabels.NudgeReasonChangesRequested {
		return reworkBlocker{}, false
	}
	head := strings.TrimSpace(rec.ActivityHead)
	if head == "" {
		// The store only carries the evaluated head once an activity read has
		// stamped it; the duplicate-PR ledger's PRHead is the same PR's head and
		// keeps the offer's fingerprint stable across that gap.
		head = strings.TrimSpace(pr.PRHead)
	}
	return reworkBlocker{Reason: reason, PRKey: prKey, Head: head}, true
}

// reworkBlockingPR reports the open PR that carries the holder's rework.
func (h *ContributeWSHub) reworkBlockingPR(c claims.Claim) (ghpkg.IssueClaim, bool) {
	if c.Kind == claims.KindAgent {
		// An agent claim is named after the agent; the hive's App authored the
		// PR, so authorship cannot be compared to the holder.
		return h.agentCoveringPR(c)
	}
	for _, pr := range h.coveringClaimsFor(c) {
		if pr.PRNumber <= 0 || issueClaimMerged(pr) {
			continue
		}
		if state := strings.TrimSpace(pr.PRState); state != "" && !strings.EqualFold(state, ghpkg.PRStateOpen) {
			continue
		}
		// Only the holder's own PR is their rework. Another author's PR covering
		// the issue is not a call this claim holder can take.
		if !strings.EqualFold(strings.TrimSpace(pr.PRAuthor), strings.TrimSpace(c.Holder)) {
			continue
		}
		return pr, true
	}
	return ghpkg.IssueClaim{}, false
}

// noteReworkAccepted marks an open rework call for c accepted. It is called
// from the ledger's OnClaimed hook (InstallClaimHooks) for every claim renew and
// re-claim, so the acceptance mechanism is the one already in use.
func (h *ContributeWSHub) noteReworkAccepted(c claims.Claim, outcome claims.Outcome) {
	if h == nil || !outcome.Changed() {
		return
	}
	key := c.Key()
	prKey, reason, ok := h.acceptReworkOffer(key, c)
	if !ok {
		return
	}
	h.logger.Info("[claims] rework call accepted: claim renewed inside the acceptance window",
		"issue", key, "holder", c.Holder, "kind", c.Kind, "pr", prKey, "reason", reason)
}

// acceptReworkOffer marks the open call on key accepted when c is the holder it
// was made to, and returns the call's PR and reason. ok is false when there is
// no open call, it is already accepted, hub upkeep is in flight, or c is not
// the holder.
func (h *ContributeWSHub) acceptReworkOffer(key string, c claims.Claim) (prKey, reason string, ok bool) {
	h.reworkMu.Lock()
	defer h.reworkMu.Unlock()
	if h.reworkUpkeep[key] > 0 {
		return "", "", false
	}
	offer := h.reworkOffers[key]
	if offer == nil || offer.Accepted {
		return "", "", false
	}
	if offer.HolderID != "" && c.HolderID != offer.HolderID {
		return "", "", false
	}
	if !strings.EqualFold(c.Holder, offer.Holder) {
		return "", "", false
	}
	offer.Accepted = true
	return offer.PRKey, offer.Reason, true
}

// handleReworkAccept is the connected contributor's explicit acceptance of an
// open rework call (relay frame "rework_accept", repo + number, defaulting to
// the connection's current task). Hub upkeep is not an acceptance and a human's
// POST /api/claims is a takeover, so without this frame a relay holder had no
// way to take the call and every call ended in a release. The frame only counts
// for a claim this connection holds; anything else is ignored.
func (s *wsSession) handleReworkAccept(msg WSMessage) {
	h, c := s.h, s.contributor
	if h == nil || c == nil {
		return
	}
	repo, number := msg.Repo, msg.Number
	if repo == "" || number <= 0 {
		c.mu.Lock()
		if t := c.currentTask; t != nil {
			repo, number = t.Repo, t.Number
		}
		c.mu.Unlock()
	}
	if repo == "" || number <= 0 {
		return
	}
	accepted := h.acceptReworkForHolder(identityOf(c), repo, number)
	if c.ws != nil {
		_ = c.send(WSMessage{Type: "rework_accepted", Seq: msg.Seq, Repo: repo, Number: number,
			Stage: map[bool]string{true: "accepted", false: "no_open_call"}[accepted]})
	}
}

// acceptReworkForHolder accepts the open call on repo#number when the ledger's
// claim there is held by identity.
func (h *ContributeWSHub) acceptReworkForHolder(identity, repo string, number int) bool {
	l := h.claimsLedger()
	if l == nil || identity == "" {
		return false
	}
	c, ok := l.LookupKey(claims.Key(repo, number))
	if !ok || c.HolderID != identity {
		return false
	}
	prKey, reason, ok := h.acceptReworkOffer(c.Key(), c)
	if !ok {
		return false
	}
	h.logger.Info("[claims] rework call accepted: holder confirmed over the relay",
		"issue", c.Key(), "holder", c.Holder, "kind", c.Kind, "pr", prKey, "reason", reason)
	return true
}

// withoutReworkAcceptance runs fn, a hub-initiated claim write (lease upkeep or
// the PR-held re-hold), so that the OnClaimed hook it fires does not count as
// the holder accepting a rework call on key. The suppression is per claim key
// and lasts only for fn; an explicit renew or re-claim that lands on the same
// key inside that instant is also ignored, which costs the holder at most one
// retry inside a window of at least 15s.
func (h *ContributeWSHub) withoutReworkAcceptance(key string, fn func()) {
	if h == nil {
		fn()
		return
	}
	h.reworkMu.Lock()
	if h.reworkUpkeep == nil {
		h.reworkUpkeep = make(map[string]int)
	}
	h.reworkUpkeep[key]++
	h.reworkMu.Unlock()
	defer func() {
		h.reworkMu.Lock()
		h.reworkUpkeep[key]--
		if h.reworkUpkeep[key] <= 0 {
			delete(h.reworkUpkeep, key)
		}
		h.reworkMu.Unlock()
	}()
	fn()
}

// sweepReworkOffers makes or expires the rework calls for this pass and reports
// how many it offered and how many claims it released by expiry.
//
// It never looks at liveness: an online holder that does not accept is treated
// exactly like an offline one, which is the policy.
func (h *ContributeWSHub) sweepReworkOffers(now time.Time) (offered, released int) {
	if h == nil {
		return 0, 0
	}
	window := h.reworkAcceptWindow()
	ledger := h.claimsLedger()
	if ledger == nil || window <= 0 {
		h.forgetReworkOffers()
		return 0, 0
	}

	keep := make(map[string]bool)
	for _, c := range ledger.List() {
		if !claimReworkEligible(c) {
			continue
		}
		key := c.Key()
		blocker, blocked := h.reworkBlockerFor(c)
		if !blocked {
			// The rework landed, merged or was adopted: the call is over and the
			// claim keeps running exactly as before.
			h.dropReworkOffer(key)
			continue
		}
		fp := blocker.fingerprint()
		keep[key] = true

		h.reworkMu.Lock()
		offer := h.reworkOffers[key]
		if offer != nil && offer.Blocker == fp {
			if offer.HolderID != "" && c.HolderID != offer.HolderID || !strings.EqualFold(c.Holder, offer.Holder) {
				// The claim changed hands: the new holder gets a fresh call on the
				// next observation, and the old offer must not release it. This is
				// checked before Accepted so a previous holder's acceptance cannot
				// exempt the new holder from the rule.
				delete(h.reworkOffers, key)
				h.reworkMu.Unlock()
				continue
			}
			if offer.Accepted {
				h.reworkMu.Unlock()
				continue
			}
			if now.Before(offer.ExpiresAt) {
				h.reworkMu.Unlock()
				continue
			}
			// Expired and not accepted. Remove the offer before releasing so a
			// concurrent acceptance cannot be marked into a call already being
			// settled; if the holder renews anyway, ReleaseClaimRevision's
			// revision guard refuses the release below.
			delete(h.reworkOffers, key)
			state := *offer
			h.reworkMu.Unlock()
			if h.expireReworkOffer(c, state) {
				released++
				h.countReworkUnclaimed()
			}
			continue
		}
		// A new blocker (or the first sight of one): make the call.
		if h.reworkOffers == nil {
			h.reworkOffers = make(map[string]*reworkOfferState)
		}
		h.reworkOffers[key] = &reworkOfferState{
			Holder: c.Holder, HolderID: c.HolderID, Kind: c.Kind,
			Blocker: fp, PRKey: blocker.PRKey, Head: blocker.Head, Reason: blocker.Reason,
			OfferedAt: now, ExpiresAt: now.Add(window),
		}
		h.reworkMu.Unlock()
		offered++
		h.logger.Info("[claims] rework call offered: CI or review sent the PR back to its author",
			"issue", key, "holder", c.Holder, "kind", c.Kind, "pr", blocker.PRKey,
			"head", blocker.Head, "reason", blocker.Reason, "window", window.String())
	}
	h.forgetReworkOffersExcept(keep)
	return offered, released
}

// expireReworkOffer settles one expired call. The release is the ledger's
// revision-guarded ReleaseClaimRevision on the revision this pass observed, so a
// claim renewal that landed since that observation is not clobbered.
func (h *ContributeWSHub) expireReworkOffer(c claims.Claim, offer reworkOfferState) bool {
	ledger := h.claimsLedger()
	if ledger == nil {
		return false
	}
	reason := claimReleaseReasonReworkNotAccepted

	// A relay task still live on the item must end first, or its own renewal
	// re-records the claim we are about to drop. That release goes through the
	// ordinary preempt/lease-revoke machinery (which also yanks the relay onto
	// other work); it may keep the claim for a covering PR, which the
	// revision-guarded release below then drops.
	if c.Kind == claims.KindContributor && c.HolderID != "" {
		n, _ := h.PreemptContributorIssue(c.HolderID, c.Repo, c.Issue, reason)
		taskEnded := n > 0
		if !taskEnded {
			taskEnded = h.revokeLeaseForKeyWithReason(c.HolderID, c.Key(), reason)
		}
		if taskEnded {
			// The holder's own task release may have dropped or re-held the claim.
			// Re-read what it left and release that; the observed revision is stale
			// by design here, because ending the task is the operator's decision.
			latest, ok := ledger.LookupKey(c.Key())
			if !ok {
				h.logger.Info("[claims] rework call expired: claim released with the holder's task",
					"issue", c.Key(), "holder", c.Holder, "kind", c.Kind, "pr", offer.PRKey, "reason", offer.Reason)
				return true
			}
			if latest.HolderID != c.HolderID || latest.Kind != c.Kind {
				return false
			}
			c = latest
		}
	}

	if !ledger.ReleaseClaimRevision(c, reason) {
		h.logger.Info("[claims] rework call expired but the claim was renewed before release; kept",
			"issue", c.Key(), "holder", c.Holder, "kind", c.Kind, "pr", offer.PRKey, "reason", offer.Reason)
		return false
	}
	h.logger.Info("[claims] rework call expired: unclaimed and returned to the ready pool",
		"issue", c.Key(), "holder", c.Holder, "kind", c.Kind, "pr", offer.PRKey,
		"head", offer.Head, "reason", offer.Reason, "window", offer.ExpiresAt.Sub(offer.OfferedAt).String(),
		"release_reason", reason)
	return true
}

// reworkOfferLoop drives sweepReworkOffers on its own clock, finer than the
// cleanup tick so the configured floor (15s) still gets several checks.
func (h *ContributeWSHub) reworkOfferLoop(interval time.Duration) {
	if h == nil || interval <= 0 {
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-h.stopCh:
			return
		case <-ticker.C:
			if _, released := h.sweepReworkOffers(time.Now()); released > 0 {
				h.logger.Info("[claims] rework calls expired without acceptance", "released", released)
			}
		}
	}
}

// forgetReworkOffers clears all offers (the rule is off or the ledger is gone).
func (h *ContributeWSHub) forgetReworkOffers() {
	h.reworkMu.Lock()
	defer h.reworkMu.Unlock()
	h.reworkOffers = nil
}

// forgetReworkOffersExcept drops offers whose item is no longer rework-blocked.
func (h *ContributeWSHub) forgetReworkOffersExcept(keep map[string]bool) {
	h.reworkMu.Lock()
	defer h.reworkMu.Unlock()
	for k := range h.reworkOffers {
		if !keep[k] {
			delete(h.reworkOffers, k)
		}
	}
}

// dropReworkOffer ends the call for one item.
func (h *ContributeWSHub) dropReworkOffer(key string) {
	h.reworkMu.Lock()
	defer h.reworkMu.Unlock()
	delete(h.reworkOffers, key)
}

// countReworkUnclaimed books one release by this path for the board counter.
func (h *ContributeWSHub) countReworkUnclaimed() {
	h.reworkMu.Lock()
	h.reworkUnclaimed++
	h.reworkMu.Unlock()
}

// reworkUnclaimedCount is the number of claims this rule has released since the
// hub started.
func (h *ContributeWSHub) reworkUnclaimedCount() int {
	h.reworkMu.Lock()
	defer h.reworkMu.Unlock()
	return h.reworkUnclaimed
}

// reworkOfferView is the inspectable board view of one open call:
// "rework offered to @x, 43s left".
type reworkOfferView struct {
	Repo        string `json:"repo"`
	Issue       int    `json:"issue"`
	Holder      string `json:"holder"`
	HolderID    string `json:"holder_id,omitempty"`
	Kind        string `json:"kind"`
	PR          string `json:"pr"`
	Head        string `json:"head,omitempty"`
	Reason      string `json:"reason"`
	OfferedAt   string `json:"offered_at"`
	SecondsLeft int    `json:"seconds_left"`
	Accepted    bool   `json:"accepted,omitempty"`
}

// reworkOffersForView renders the open calls, closest to expiry first. An
// accepted call is shown too, with accepted=true, so the board can say the
// holder took it rather than silently dropping the row.
func (h *ContributeWSHub) reworkOffersForView(now time.Time) []reworkOfferView {
	h.reworkMu.Lock()
	defer h.reworkMu.Unlock()
	out := make([]reworkOfferView, 0, len(h.reworkOffers))
	for key, o := range h.reworkOffers {
		if o == nil {
			continue
		}
		out = append(out, reworkOfferViewOf(key, o, now))
	}
	sortReworkOffers(out)
	return out
}

// reworkOfferViewOf renders one call. The caller holds reworkMu.
func reworkOfferViewOf(key string, o *reworkOfferState, now time.Time) reworkOfferView {
	repo, issue := splitClaimKey(key)
	left := 0
	if !o.Accepted && o.ExpiresAt.After(now) {
		left = int(o.ExpiresAt.Sub(now).Round(time.Second) / time.Second)
	}
	return reworkOfferView{
		Repo: repo, Issue: issue, Holder: o.Holder, HolderID: o.HolderID, Kind: string(o.Kind),
		PR: o.PRKey, Head: o.Head, Reason: o.Reason,
		OfferedAt: o.OfferedAt.UTC().Format(time.RFC3339), SecondsLeft: left, Accepted: o.Accepted,
	}
}

// reworkOfferForKey is the per-item view used by GET /api/claims/{owner}/{repo}/{n}.
func (h *ContributeWSHub) reworkOfferForKey(key string, now time.Time) (reworkOfferView, bool) {
	h.reworkMu.Lock()
	defer h.reworkMu.Unlock()
	key = strings.TrimSpace(key)
	o := h.reworkOffers[key]
	if o == nil {
		return reworkOfferView{}, false
	}
	return reworkOfferViewOf(key, o, now), true
}

// splitClaimKey splits "owner/repo#N" into its parts. The key is built by
// claims.Key, so the split never fails for a ledger claim; a malformed key
// yields zero parts rather than panicking.
func splitClaimKey(key string) (string, int) {
	i := strings.LastIndex(key, "#")
	if i <= 0 {
		return key, 0
	}
	n, err := strconv.Atoi(key[i+1:])
	if err != nil || n < 0 {
		return key, 0
	}
	return key[:i], n
}

// sortReworkOffers orders by expiry (soonest first), then holder and item, so
// the board's list is stable and the most urgent call leads.
func sortReworkOffers(v []reworkOfferView) {
	slices.SortFunc(v, func(a, b reworkOfferView) int {
		if a.Accepted != b.Accepted {
			if a.Accepted {
				return 1
			}
			return -1
		}
		if c := cmp.Compare(a.SecondsLeft, b.SecondsLeft); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Repo, b.Repo); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Issue, b.Issue); c != 0 {
			return c
		}
		return cmp.Compare(a.Holder, b.Holder)
	})
}
