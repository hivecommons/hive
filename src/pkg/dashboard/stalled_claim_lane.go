package dashboard

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/worksource"
)

// Stalled-claim takeover: an issue whose stage says claimed (020) or PR in
// progress (030) but whose claim is no longer live is offered back to the
// scanner lane instead of staying parked.
//
// Measured live on the hivecommons/hive hub (2026-12-21): issues sat at
// stage/020-claimed with no live claim behind them — the claim had lapsed and
// nothing renewed it, and one row's holder had no relay on this hive at all —
// while the scanner lane offered only the board's actionable band, which a
// claimed row is not in. The work was invisible to every worker: the board drew
// a claimed row, and the lane drew nothing.
//
// The staleness test is the claim registry's own, not a second clock:
//
//   - the row's claimant, as the board derives it, is the worker ledger's live
//     claim (claims.Ledger.Lookup drops an expired one), else the claim marker
//     the enumerator read off the issue, else an assignee, else a busy hive
//     agent. No claimant at all means every claim source the hive reads has no
//     live holder: the claim lapsed.
//   - a claimant carrying an ExpiresAt (a ledger lease, a marker's until=)
//     reads stale once that time has passed.
//   - a clanker claimant whose login has no presence on this hive (neither a
//     live connection nor a registered profile, hub.Presence — the same
//     liveness the adoption engine reads) holds the work with nobody able to
//     act on it. A registered relay that is merely offline keeps its claim
//     until its lease lapses, which is the registry's own TTL: a reconnect
//     within the lease must not lose the issue.
//
// The exclusions are the shapes that are not scanner work whatever their
// claim: a hold, an advisory note, a row waiting on a person, a mirrored row
// (its covering PR owns it), and a row — 020 or 030 — whose work an open PR
// already carries (the PR owns the work; the fixing lane repairs it). The
// cover is read at 020 too: the tracker fills LinkedPR/LinkedPRs on an issue
// row whatever its stage, and a PR covering a still-"claimed" issue is the
// same race as one covering a 030 row.
//
// A lapsed claim is not an admission: a claimed-stage row is outside the
// board's actionable band, so the ONE admission ladder never classified it,
// and staleClaimAdmission applies the ladder's gates here. An umbrella, an
// owner-only issue, a tracker, a row in cooldown or under a live
// no_work_needed verdict, an issue the operator parked with #queue-hold, a
// row the live assign gate refused recently, and a row a contributor holds
// in flight right now are reported withheld, never offered.

// clankerLaneSourceStaleClaim is a claimed-stage issue offered back because its
// claim is no longer live.
const clankerLaneSourceStaleClaim = "stale_claim"

// staleClaimTakeover is the ONE staleness computation for a claimed-stage row.
// offer is true when the lane may hand the issue out again; why is the phrase
// a worker and an operator read. presence is the hub's live presence lookup
// (s.stageTrackerPresence); nil means presence is unknown and only the claim
// registry's expiry can make a row stale.
func staleClaimTakeover(it StageTrackerItem, presence func(login string) (automerge.ContributorPresence, bool), now time.Time) (offer bool, why string) {
	if it.Kind != "issue" {
		return false, ""
	}
	if it.Stage != trackerNumberClaimed && it.Stage != trackerNumberPRInProgress {
		return false, ""
	}
	if it.Mirrored {
		// A mirrored issue's stage is its covering PR's: the PR row owns it.
		return false, ""
	}
	if stageTrackerFixingHeld(it) {
		return false, ""
	}
	if it.Advisory != nil || it.NeedsHuman {
		return false, ""
	}
	if it.LinkedPR != 0 || len(it.LinkedPRs) > 0 {
		// An open PR carries the work, whatever the row's stage: the tracker
		// links a covering PR to its issue at 020 as well as 030. The fixing
		// lane repairs that PR, and handing the issue out again would
		// duplicate it.
		return false, ""
	}
	claim := it.Claimant
	if claim == nil {
		return true, "the claim lapsed and nothing renewed it: no live claim, marker, assignee or busy agent holds it"
	}
	if claim.ExpiresAt != nil && !now.Before(*claim.ExpiresAt) {
		return true, "its claim lapsed at " + claim.ExpiresAt.UTC().Format(time.RFC3339) + " and nothing renewed it"
	}
	if claim.Kind == claimantKindClanker && strings.TrimSpace(claim.Login) != "" && presence != nil {
		p, ok := presence(claim.Login)
		if !ok || (!p.Online && !p.Registered) {
			return true, "its holder @" + strings.TrimPrefix(claim.Login, "@") + " has no live relay on this hive"
		}
	}
	return false, ""
}

// staleClaimAdmission is the admission ladder's missing pass over a
// claimed-stage row. The issue lane runs the ONE ladder (classifyIssue,
// contribute_offerability.go) over the actionable band; a claimed-stage row
// sits OUTSIDE that band, so the board never classified it and this lane used
// to offer it on staleness alone. That is a hole a lapsed claim must not open:
// an umbrella, an owner-only issue, a tracker, a row in cooldown or under a
// live no_work_needed verdict, an issue the operator parked with #queue-hold,
// a row the live assign gate refused recently (#23488), or a row a
// contributor holds in flight (#23609) is not scanner work merely because
// nobody holds it.
//
// The coupling runs both ways: this function MIRRORS classifyIssue's
// per-issue gates (see the cross-reference on it) — a gate added there must
// be added here too, or the takeover offers a row the ladder refuses.
//
// It applies the repository-level refusal and the per-issue gates that do not
// need the enumeration envelope the tracker row no longer carries. The
// umbrella/owner-only/tracker classification is the same rule the ladder runs
// (contributorExclusion): the row already wears it, because
// stageTrackerOwnerFlags applies that function's rules when the board is
// built. The operator #queue-hold (gate 0) reads the ladder's own held set
// (queueHoldSet over hub.ContributeQueueHold) — the same park the fixing lane
// refuses to lift — and projects it onto a withheld row under
// filterOperatorHold, the code the issue lane uses for the ladder's Held
// items. Gate 5 (the contributor-neutral admission decision) and the
// contributor-filter half of gate 6 run here too, over a candidate built from
// the board row: this lane's REST claim endpoint is the hand-out for its
// items, and nothing behind it re-runs the ladder (issueLaneClaimAdmission
// classifies only the actionable band a claimed-stage row sits outside), so a
// lapsed claim must not be the one surface that opens a merged-PR claim, a
// churn hold, a dependency block, a workflow label or an operator's
// contribute filter. Only the per-connection gates (relay repo scope,
// declared capabilities, quotas) stay with the dispatcher — this lane is a
// connection-independent view, the same split clankerIssueLaneItems
// documents.
//
// offered is false and w names the reason when the row must not be offered.
// It runs on the listing path AND, through clankerStaleClaimItems, on the
// claim-time re-read, so listing and claiming cannot disagree.
func staleClaimAdmission(ladder *admissionLadder, hub *ContributeWSHub, it StageTrackerItem, now time.Time) (AdmissionWithheldItem, bool) {
	w := AdmissionWithheldItem{Repo: it.Repo, Number: it.Number, Title: it.Title, URL: it.URL}
	// The board's own ladder refusal, when it stamped one (a settled claim or
	// cooldown it could read): honor it rather than re-deciding.
	if it.Withheld != nil {
		w.Reason = it.Withheld.Reason
		w.Detail = it.Withheld.Detail
		return w, true
	}
	if ladder != nil {
		if refusal := ladder.repoRefusal(FrontendRepo{Full: it.Repo, Name: repoNameOf(it.Repo)}); refusal != nil {
			w.Reason = refusal.Reason
			if !refusal.Until.IsZero() {
				w.CooldownUntil = refusal.Until.UTC().Format(time.RFC3339)
			}
			return w, true
		}
	}
	key := worksource.Ref{Repo: it.Repo, Number: it.Number}.Key()
	// Gate 0, the operator hold (#queue-hold): a person's park is not opened
	// by a lapsed claim. The ladder surfaces a held issue as a Held item
	// rather than a withheld row; the issue lane projects that onto a withheld
	// row under filterOperatorHold (api_clanker_role_work.go), and so does the
	// takeover, so both lanes answer the same name for the same park.
	if ladder != nil && key != "" {
		if _, isHeld := ladder.held[key]; isHeld {
			w.Reason = filterOperatorHold
			w.Detail = withheldReasonLabel(filterOperatorHold)
			if note := ladder.holdReasons[key]; note != "" {
				w.Detail += ": " + note
			}
			return w, true
		}
	}
	// #19078: umbrella and owner-only issues are coordination or a person's
	// work, never a contributor's, whatever their claim says.
	if it.Umbrella != "" {
		w.Reason = withheldReasonUmbrella
		w.Detail = withheldReasonLabel(withheldReasonUmbrella) + ": " + it.Umbrella
		return w, true
	}
	if it.OwnerOnly != "" {
		w.Reason = withheldReasonHumanOnly
		w.Detail = withheldReasonLabel(withheldReasonHumanOnly) + ": " + it.OwnerOnly
		return w, true
	}
	// The tracker rule: a parent tracking open sub-issues, or the legacy
	// detector, is not the scanner's.
	if it.IsTracker || it.OpenChildren > 0 {
		w.Reason = withheldReasonTracker
		w.Detail = withheldReasonLabel(withheldReasonTracker)
		return w, true
	}
	if hub == nil || key == "" {
		return w, false
	}
	if detail, refused := hub.partialRemainderRefusal(it.Repo, it.Number, it.Labels); refused {
		w.Reason, w.Detail = withheldReasonPartiallyAddressed, detail
		return w, true
	}
	// Gate 2, the remembered live-gate refusal (#23488): the live assign gate
	// refused this issue on a recent forge read and the remembered refusal is
	// still in force, so the ladder skips it everywhere else and the takeover
	// must not be the one surface that hands it out.
	if gateReason, until, gateBlocked := hub.assignBlockedRefusal(key, now); gateBlocked {
		w.Reason = withheldReasonLiveGate
		w.Detail = withheldReasonLabel(withheldReasonLiveGate)
		if !until.IsZero() {
			w.CooldownUntil = until.UTC().Format(time.RFC3339)
			if gateReason != "" {
				w.Detail = fmt.Sprintf("%s until %s — %s", withheldReasonLabel(withheldReasonLiveGate), until.UTC().Format("15:04 MST"), gateReason)
			}
		}
		return w, true
	}
	if hub.isTaskInCooldownKey(key) {
		w.Reason = withheldReasonCooldown
		if until := hub.cooldownExpiryKey(key); !until.IsZero() {
			w.CooldownUntil = until.UTC().Format(time.RFC3339)
		}
		w.Detail = withheldReasonLabel(withheldReasonCooldown)
		return w, true
	}
	// #3987: a live no_work_needed verdict withholds the issue until it
	// changes again.
	if it.UpdatedAt != nil && hub.isSuppressedByNoWorkVerdictKey(key, *it.UpdatedAt) {
		w.Reason = withheldReasonNoWorkNeeded
		w.Detail = withheldReasonLabel(withheldReasonNoWorkNeeded)
		return w, true
	}
	if hub.isTaskInFailureCooldownKey(key) {
		w.Reason = withheldReasonFailureCooldown
		if hub.simpleWorkflow() {
			w.Detail = simpleTurnsSpentDetail
			return w, true
		}
		if until := hub.failureCooldownExpiryKey(key); !until.IsZero() {
			w.CooldownUntil = until.UTC().Format(time.RFC3339)
		}
		w.Detail = withheldReasonLabel(withheldReasonFailureCooldown)
		return w, true
	}
	// Gate 4, the live issue hold (#23609): a contributor is on it right now,
	// or a person claimed it (#25982),
	// whatever the cached board row says about its claim — the hold is read
	// from the ladder's own pass, the same read the queue and the dispatcher
	// skip the issue by.
	if ladder != nil {
		if hold, isActive := ladder.active[key]; isActive {
			held := withheldHoldItem(withheldCandidate{repoFull: it.Repo, ref: worksource.Ref{Repo: it.Repo, Number: it.Number}, title: it.Title, url: it.URL}, hold)
			return held, true
		}
	}
	// Gate 5, the contributor-neutral admission decision (classifyIssue step
	// 5, #25807 review): a lapsed claim must not open a merged-PR claim
	// (#8003), an open-PR link (#14799), issue churn (#7995), a dependency
	// block (#3845), a workflow label or an owner-grace window (#18898) the
	// ladder refuses on every other surface. The candidate is built from the
	// board row — the tracker payload is the only envelope a claimed-stage
	// row carries, and it holds the labels, author and creation age every
	// observer below reads. The envelope fields it cannot carry (the
	// self-closing workflow markers, the author association, the author-trust
	// flag, the GitHub-native blocked-by edges, which the tracker stamps only
	// below the claimed band) read as absent, exactly as an older enumeration
	// envelope would; the claim path's live forge read (claimInStaleClaimLane)
	// covers the open-PR window the snapshot cannot see.
	ref := worksource.Ref{Repo: it.Repo, Number: it.Number}
	cand := withheldCandidate{repoFull: it.Repo, ref: ref, title: it.Title, url: it.URL}
	candidate := contributorAdmissionCandidate{
		repoFull:    it.Repo,
		repoName:    repoNameOf(it.Repo),
		number:      it.Number,
		ref:         ref,
		labels:      it.Labels,
		directionAt: hub.standingDirectionAt(it.Repo, it.Number),
	}
	if it.CreatedAt != nil {
		candidate.createdAt = *it.CreatedAt
	}
	var sweep *contributorAdmissionSweep
	if ladder != nil {
		sweep = ladder.sweep
	}
	if decision := hub.evaluateContributorNeutralAdmission(sweep, candidate); !decision.admitted {
		return withheldFromAdmissionDecision(cand, decision), true
	}
	// Gate 6, the hub's title/author/label contribute filters, the half of
	// the ladder's step 6 a connection-independent view can read. The
	// skip-assigned half is not re-run here: an issue with an assignee
	// carries a claimant, and staleClaimTakeover already refuses every row
	// whose claimant is live — the assignee is one.
	if ladder != nil && ladder.cfg != nil {
		if decision := rejectingContributorFilter(ladder.cfg.HubView(), it.Repo, it.Title, it.Author, it.Labels, false); !decision.Admitted() {
			return withheldFilterItem(cand, decision), true
		}
	}
	// The one verdict's gate (#28659), the last rung of the ladder this lane
	// mirrors by hand (the coupling contract classifyIssue documents): an
	// issue the verdict hands to nobody or to another worker is not the
	// takeover's either — every other surface that offers work withholds it
	// under worker_verdict, and a lapsed claim must not be the one hand-out
	// that reopens it.
	if ladder != nil {
		if offer, withhold := ladder.verdict.withholdsOffered(hub, ref); withhold {
			w.Reason = withheldReasonVerdict
			w.Detail = workerVerdictDetail(offer)
			return w, true
		}
	}
	return w, false
}

// repoNameOf is the short repository name half of an "owner/name" spelling.
func repoNameOf(full string) string {
	if i := strings.LastIndex(full, "/"); i >= 0 {
		return full[i+1:]
	}
	return full
}

// clankerStaleClaimItems offers the claimed-stage issues whose claim is no
// longer live, from the board's own rows. The scanner drains the board's
// actionable band, and a lapsed claim is the band's work with a stale label on
// it; other issue lanes keep their own filters and are not handed claimed work
// from another lane. A row the admission ladder refuses is reported in
// withheld rather than offered: the lane must not silently drop it, and the
// operator must be able to see why the board drew work the lane will not hand
// out.
func (s *Server) clankerStaleClaimItems(ctx context.Context, role string) ([]clankerRoleWorkItem, []clankerRoleWorkWithheld) {
	items := []clankerRoleWorkItem{}
	withheld := []clankerRoleWorkWithheld{}
	if s == nil || normalizeAgentRole(role) != clankerRoleScanner {
		return items, withheld
	}
	if ctx == nil {
		ctx = context.Background()
	}
	rows, ok := s.contributeTrackerItems(ctx)
	if !ok {
		return items, withheld
	}
	now := time.Now()
	presence := s.stageTrackerPresence()
	claims := s.clankerLaneClaims()
	hub := s.laneAdmissionHub()
	var ladder *admissionLadder
	s.statusMu.RLock()
	status := s.status
	s.statusMu.RUnlock()
	if hub != nil && status != nil {
		ladder = hub.newAdmissionLadder(now, status.Repos)
	}
	seen := map[string]bool{}
	for i := range rows {
		it := rows[i]
		offer, why := staleClaimTakeover(it, presence, now)
		if !offer {
			continue
		}
		key := clankerLaneClaimKey(role, it.Repo, it.Number)
		if seen[key] {
			continue
		}
		seen[key] = true
		if claims != nil && claims.settledFor(role, it.Repo, it.Number, "") {
			// Released after a push and still settling: CI owns it.
			continue
		}
		if refusal, refused := staleClaimAdmission(ladder, hub, it, now); refused {
			withheld = append(withheld, clankerWithheldRow(refusal))
			continue
		}
		age := clankerItemAgeMinutes(it, now)
		rank := trackerUnclaimedRank(it, age)
		// The row's labels feed the priority classifier
		// (arrangeLanePriority) the same way the board's own
		// stageTrackerApplyPriority reads them, so a priority-labelled
		// claimed-stage row is marked and lifted on the lane too.
		item := clankerRoleWorkItem{
			Source:         clankerLaneSourceStaleClaim,
			Role:           role,
			Repo:           it.Repo,
			Number:         it.Number,
			Title:          it.Title,
			URL:            it.URL,
			Author:         it.Author,
			Labels:         it.Labels,
			Lane:           it.Lane,
			Stage:          it.StageSlug,
			ClaimKey:       key,
			FailingReason:  why,
			EndUser:        rank.EndUser,
			AgeMinutes:     rank.AgeMinutes,
			PriorityTier:   rank.PriorityTier,
			PriorityLabel:  rank.PriorityLabel,
			PriorityRank:   rank.PriorityRank,
			priorityLabels: it.Labels,
		}
		if claims != nil {
			if claim, ok := claims.claimRecord(role, it.Repo, it.Number); ok {
				item.ClaimedBy = claim.Holder
				item.ClaimExpiresAt = claim.ExpiresAt
			}
		}
		items = append(items, item)
	}
	return items, withheld
}

// claimInStaleClaimLane re-reads the stale-claim rows at CLAIM time, so a
// claim cannot land on an issue whose holder came back, whose stage left the
// claimed band, or which the admission ladder refuses since it was listed.
//
// The board payload it re-reads is memoised, so a holder who renewed their
// ledger lease after that payload was built would still look lapsed here and
// the lane would hand the issue to a second worker. The worker ledger is read
// FRESH on the claim path (claims.Ledger.Lookup is in-process and drops an
// expired claim), closing that window: a live ledger claim refuses the claim
// whatever the cached row says.
//
// The claim then runs the SAME live reads an issue-lane claim makes: the
// forge cover read (issueLaneCoverRefusal, the dispatch gate a relay's fresh
// ledger claim runs) and then the unfinished-draft rule
// (issueLaneDraftRefusal, #27863). The tracker payload links only OPEN pull
// requests, so a cover that merged since the payload was built is invisible to
// both staleClaimTakeover and the gate-5 ledger read above. A refused cover
// read is remembered (markAssignBlocked), so the next listing withholds the
// row as live_gate exactly as the issue lane's would (#25807 review); a draft
// refusal is not, so a relay can still be handed the draft. A row this role
// already holds skips both reads: the holder's re-claim is its renewal (the
// open pull request covering the issue by then may be the holder's own, the
// same carve-out issueLaneClaimAdmission gives), and a foreign holder is
// refused by name by the claim store, which is the better answer for a second
// worker.
func (s *Server) claimInStaleClaimLane(ctx context.Context, login, role, repo string, number int) (string, bool) {
	want := normalizeClankerLaneRepo(repo)
	items, _ := s.clankerStaleClaimItems(ctx, role)
	for _, it := range items {
		if it.Number != number || !laneRepoMatches(it.Repo, want) {
			continue
		}
		if s.stageTrackerLedgerClaim(it.Repo, number) != nil {
			// Someone renewed after the tracker payload was built: the
			// registry, not the cache, says the claim is live.
			return "", false
		}
		hub := s.laneAdmissionHub()
		if hub.closeCapabilityRequired(it.priorityLabels, it.OwnerDirection, hub.standingDirectionAt(it.Repo, number)) {
			if allowed, _ := hub.contributorCanCloseIssue(ctx, it.Repo, login); !allowed {
				return "", false
			}
		}
		if _, held := s.clankerLaneClaims().liveClaim(role, it.Repo, number); !held {
			if reason := s.issueLaneCoverRefusal(ctx, hub, it.Repo, number,
				worksource.Ref{Repo: it.Repo, Number: number}.Key()); reason != "" {
				// The forge says an open pull request already carries
				// this issue, or it is held or untriaged: not the lane's
				// to hand out, whatever the cached board row says.
				return "", false
			}
			if s.issueLaneDraftRefusal(ctx, hub, it.Repo, number) != "" {
				return "", false
			}
		}
		return it.Repo, true
	}
	return "", false
}
