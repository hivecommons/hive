package dashboard

import (
	"slices"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/worksource"
)

// One definition of "held" for the Ready-work queue and the assigner
// (hivecommons/hive#23609). The queue used to treat only the live relay tasks
// as in flight while selectTask also honoured leases, ledger claims and bundle
// holds, and neither read a person's claim before the commit-time admission
// check refused it. The queue listed issues nobody would be handed, and a
// relay whose top candidate a person held got no_matching_work although other
// ready work existed.

// Hold names, the first part of the reason issueHolds gives for a key. They
// appear in the queue's withheld detail and in the in-flight skip log.
const (
	issueHoldRelayTask       = "relay task held by "
	issueHoldLease           = "unexpired lease"
	issueHoldClaim           = "claim"
	issueHoldBundle          = "bundle: "
	issueHoldRefusedAtCommit = "claim refused at commit: "
)

// humanClaimHoldPrefix starts the hold name of every person's claim: a human
// claim in the ledger (ledgerHoldName) and the ledger-less label hold
// (issueHoldHumanLabel). The ladder reports such a hold as human_claim rather
// than in_flight (hivecommons/hive#25982).
const humanClaimHoldPrefix = claims.ReasonHumanClaim + ": "

// withheldHoldItem is the withheld row for an issue the live hold set names:
// the ONE reading of a hold name, shared by the admission ladder and the
// stale-claim takeover that mirrors it. A person's claim is its own reason
// (hivecommons/hive#25982): the hold is theirs to release, and no agent is
// working the issue. Any other hold is in_flight.
func withheldHoldItem(cand withheldCandidate, hold string) AdmissionWithheldItem {
	reason := withheldReasonInFlight
	var by string
	if strings.HasPrefix(hold, humanClaimHoldPrefix) {
		reason = withheldReasonHumanClaim
		// The holder, when the hold names one (the label of a hub with no
		// ledger does not).
		by, _ = claims.ParseHumanClaimReason(hold)
	}
	w := newWithheldItem(cand, reason)
	w.Detail = withheldReasonLabel(reason) + ": " + hold
	w.ClaimedBy = by
	return w
}

// issueHoldHumanLabel is the reason for an issue that wears the
// hive/claimed-by-human label with no ledger claim of the requester behind it.
var issueHoldHumanLabel = humanClaimHoldPrefix + claims.ClaimedByHumanLabel + " label"

// issueHolds returns every issue key held against a new hand-out, mapped to
// the name of the hold. The answer is the same whoever asks: the Ready-work
// queue and every contributor's ask read one set.
//   - a live relay task on any connection, bundled children included;
//   - an unexpired lease, the requester's own included (#7773, #29086);
//   - a live claims-ledger claim (#8380), a person's claim among them (a kick
//     listing is not a hold), and the requester's own claim too
//     (hivecommons/hive#29114): one contributor identity runs several relay
//     connections (#24315), so its claim says nothing about which of them is
//     working the issue, and a second connection asking must not be handed
//     it. Rework of the identity's own pull request and contributor
//     continuity hand an item back through the fix queue and the lane rework
//     path, which never read this set;
//   - a person's claim on the forge the enumerator carries: the
//     hive/claimed-by-human label — but only on a hub with no claims ledger,
//     where the label is the only claim signal there is. With a ledger
//     installed the ledger decides (hivecommons/hive#24141);
//   - the correlated children of any root held above (#22416).
//
// The first hold found for a key names it. Both admissionQueueSnapshot and
// selectTaskPass read this, so the queue never offers what the assigner skips.
func (h *ContributeWSHub) issueHolds(repos []FrontendRepo, now time.Time) map[string]string {
	holds := map[string]string{}
	if h == nil {
		return holds
	}
	add := func(key, name string) {
		if key == "" {
			return
		}
		if _, ok := holds[key]; !ok {
			holds[key] = name
		}
	}

	h.mu.RLock()
	for _, conn := range h.connections {
		conn.mu.Lock()
		if conn.currentTask != nil {
			for _, key := range conn.currentTask.heldKeys() {
				add(key, issueHoldRelayTask+accountOf(conn))
			}
		}
		conn.mu.Unlock()
	}
	h.mu.RUnlock()

	for key := range h.leasedIssueKeys(now) {
		add(key, issueHoldLease)
	}

	ledger := h.claimsLedger()
	for key, hold := range ledger.Holds("") {
		add(key, ledgerHoldName(hold))
	}

	for _, repo := range repos {
		if len(repo.ActionableIssues) == 0 {
			continue
		}
		forEachActionableIssue(h.logger, "[contribute-ws]", repo.Full, repo.ActionableIssues, func(issue map[string]any, ref worksource.Ref) {
			key := ref.Key()
			if _, held := holds[key]; held || !hasClaimedByHumanLabel(issue) {
				return
			}
			// With a claims ledger installed it — not the label — is the
			// authority for "is it held": a live claim on this issue was
			// already added above (ledger.Holds), so a label with no live
			// ledger claim behind it is debris from a claim that ended and
			// must not withhold the item (hivecommons/hive#24141, #24407).
			// The hive labels a contributor's own claim the same way; with a
			// ledger that claim is a ledger hold above, the requester's own
			// included (hivecommons/hive#29114).
			// Without a ledger there is nothing to compare the label with, so
			// it still holds exactly as before.
			if ledger != nil {
				return
			}
			add(key, issueHoldHumanLabel)
		})
	}

	if len(holds) > 0 {
		active := make(map[string]bool, len(holds))
		for key := range holds {
			active[key] = true
		}
		for key, why := range bundleHeldIssueKeys(h.logger, repos, active) {
			add(key, issueHoldBundle+why)
		}
	}
	return holds
}

// humanClaimViaLedger is the via phrase of a person's claim read from the
// ledger, here and in the forge client's claim gate.
const humanClaimViaLedger = "claimed in the ledger"

// ledgerHoldName describes a claim.
func ledgerHoldName(hold claims.Hold) string {
	if strings.TrimSpace(hold.Holder) == "" {
		return issueHoldClaim
	}
	if hold.Kind == claims.KindHuman {
		return claims.HumanClaimReason(humanClaimViaLedger, hold.Holder)
	}
	return string(hold.Kind) + " " + issueHoldClaim + " by " + hold.Holder
}

// hasClaimedByHumanLabel reports whether the issue wears hive/claimed-by-human.
func hasClaimedByHumanLabel(issue map[string]any) bool {
	for _, label := range stringSliceFromAny(issue["labels"]) {
		if claims.IsClaimedByHumanLabel(strings.TrimSpace(label)) {
			return true
		}
	}
	return false
}

// inFlightSkipChanged reports whether selectTask should log an in-flight skip:
// the first time an item is skipped for a hold, and again only when the hold
// changes, the same dedupe the admission skips use (admissionSkipChanged).
func (h *ContributeWSHub) inFlightSkipChanged(itemKey, hold string) bool {
	return h.admissionSkipChanged(itemKey, contributorAdmissionDecision{reason: withheldReasonInFlight + "\x00" + hold})
}

// recordRefusedHumanClaim records in the ledger the person's claim that the
// claim gate refused a contributor for (hivecommons/hive#23609). The forge
// can carry a claim the enumerator does not, such as a maintainer's fresh
// assignment; without a ledger claim the Ready-work queue kept listing the
// issue as offerable and every later ready offered it again. Once recorded,
// issueHolds reads it as a ledger hold, so both surfaces skip the issue until
// the person's claim lapses or is released. An issue that already has a live
// ledger claim is left as it is, and so is a refusal that names the ledger as
// its source while the ledger holds no claim: that verdict is a moment old, the
// claim it read has ended since (released by hand or by the no-evidence rule),
// and recording it would claim the issue back for the person who just lost it.
func (h *ContributeWSHub) recordRefusedHumanClaim(repoFull string, number int, reason string) {
	login, ok := claims.ParseHumanClaimReason(reason)
	l := h.claimsLedger()
	if !ok || l == nil || strings.Contains(reason, humanClaimViaLedger) {
		return
	}
	if _, held := l.Lookup(repoFull, number); held {
		return
	}
	// A claim of this person's on this issue was ended moments ago: the
	// verdict may have been read before that, and recording it would date the
	// old signal as a claim taken now, to be released and announced again.
	if l.HandedBackSince(repoFull, number, login, time.Now().Add(-personClaimRecordGuard)) {
		return
	}
	if _, err := l.Claim(claims.Request{Repo: repoFull, Issue: number, Holder: login, Kind: claims.KindHuman}); err != nil {
		h.logger.Warn("[claims] human claim not recorded after refusing a contributor",
			"repo", repoFull, "number", number, "by", login, "error", err)
	}
}

// ContributorIssueActive reports a connected task or resumable lease, including
// bundle members. The forge's claim marker can expire before these holds do.
func (h *ContributeWSHub) ContributorIssueActive(repo string, number int, now time.Time) bool {
	if h == nil {
		return false
	}
	key := claims.Key(h.canonicalRepoKey(repo), number)
	h.mu.RLock()
	for _, conn := range h.connections {
		conn.mu.Lock()
		held := slices.Contains(conn.currentTask.heldKeys(), key)
		conn.mu.Unlock()
		if held {
			h.mu.RUnlock()
			return true
		}
	}
	h.mu.RUnlock()
	return h.leasedIssueKeys(now)[key]
}
