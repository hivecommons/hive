package dashboard

import (
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/worksource"
)

// StageTrackerWithheld is the ONE admission ladder's refusal projected onto a
// board row (the 2026-12-20 role-work incident): the hive withholds this
// issue from
// every contributor right now, and this is why — while the row's own stage
// still reads as workable, because the stage labels lag the ledger.
type StageTrackerWithheld struct {
	// Reason is the ladder's refusal code (open_pr_claim, issue_claim,
	// tracker, in_flight, cooldown, …) — the same vocabulary the Withheld
	// panel and the role-work lane carry.
	Reason string `json:"reason"`
	// Filtered is the task_unavailable.filtered key the relay prints for the
	// same refusal ("claimed_by_pr", "excluded", "in_flight", …).
	Filtered string `json:"filtered"`
	// Short is the scannable phrase the row shows beside "Unassigned":
	// "covered by #152", "tracker", "claimed by @Karibhou".
	Short string `json:"short"`
	// Detail is the ladder's full one-line English for the refusal.
	Detail string `json:"detail,omitempty"`
	// Pill is what the row draws: what holds the issue, then what releases
	// it. Empty when the row already shows that, above all by drawing the
	// covering PR (hivecommons/hive#26485).
	Pill string `json:"pill,omitempty"`
	// Until is when an owner_grace refusal lapses — the issue's created_at
	// plus governor.claims.contributor_grace_s, the window the forge's
	// ContributorGraceGuard applies — as RFC3339 in UTC. Set only on
	// owner_grace rows, so a client can render the countdown without
	// duplicating the (configurable) window (hivecommons/hive#29462).
	Until string `json:"until,omitempty"`
}

// stageTrackerWithheldPill words the pill of a withheld issue in plain
// language, "" when the row says it elsewhere: its covering PR is drawn on it,
// or it wears the tracker, umbrella or owner-only badge.
func stageTrackerWithheldPill(it StageTrackerItem, w AdmissionWithheldItem) string {
	if it.LinkedPR > 0 || len(it.LinkedPRs) > 0 {
		return ""
	}
	short := withheldShortPhrase(w)
	switch w.Reason {
	case withheldReasonTracker, withheldReasonUmbrella, withheldReasonHumanOnly:
		if it.IsTracker || it.Umbrella != "" || it.OwnerOnly != "" {
			return ""
		}
	case contributorAdmissionReasonOpenPRClaim, contributorAdmissionReasonOpenPRLinked:
		if n := withheldClaimPRNumber(w.ClaimURL); n > 0 {
			return "waiting for PR #" + strconv.Itoa(n) + " to merge or close"
		}
		return "waiting for its open pull request to merge or close"
	case contributorAdmissionReasonMergedPRClaim, contributorAdmissionReasonMergedClaimStale:
		return short + " · close it, or say what is left"
	case contributorAdmissionReasonIssueClaim:
		return short + " · free again when they finish or release it"
	case withheldReasonInFlight:
		if w.ClaimedBy != "" {
			return short + " · free again when that session ends"
		}
		return "an agent is working on it · free again when that session ends"
	case withheldReasonOwnerWorking:
		return "the owner is working on it · free again when they release it"
	case withheldReasonCooldown, withheldReasonFailureCooldown:
		return "paused after the last attempt · handed out again when the pause ends"
	case filterOperatorHold:
		return "held by an operator · release the hold to hand it out"
	case withheldReasonAssignedToOther, filterAssignedToOthers:
		return short + " · unassign them to hand it out"
	case withheldReasonDisabledRepo:
		return "this repository is turned off in the hive · turn it on to hand it out"
	case filterCIPressure:
		return "CI is overloaded · handed out when it catches up"
	}
	return "not handed out to agents: " + short
}

// stageTrackerApplyWithheld runs the ONE admission ladder over the tracker's
// actionable issue rows and records each refusal on the row
// (measured live 2026-12-20, on a hosted hive): a contributor-claimed
// issue and an
// issue covered by an open PR sat at stage/010-actionable reading "waiting
// for the scanner" while the dispatcher refused both — the operator read the
// board as available work and could not tell why the scanners idled.
//
// The ladder is the same classification the ready-work queue and the
// role-work lanes run (contribute_offerability.go), so the three surfaces
// cannot disagree about what is offerable. A row that already tells its own
// story — a hold pill, a needs-human gate, an enumeration bucket, an advisory
// — keeps it; the withheld fact is for rows that would otherwise claim
// workability, and its pill for those that do not show the reason already.
func (s *Server) stageTrackerApplyWithheld(items []StageTrackerItem, status *StatusPayload, qualify func(string) string) {
	if s == nil || status == nil || len(items) == 0 {
		return
	}
	// The ONE pass (#26501): the same refusals the your-turn ownership
	// decision reads, plus the paused issues the lane skips without a
	// refusal (an operator hold, a settlement after a push), which only the
	// tracker's caption answers for.
	refusals, paused := admissionWithheldRefusals(s.laneAdmissionHub(), status.Repos, time.Now(), s.clankerLaneClaims())
	if len(refusals)+len(paused) == 0 {
		return
	}
	for i := range items {
		it := &items[i]
		if it.Kind != "issue" || it.Number <= 0 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(it.Repo)) + "#" + strconv.Itoa(it.Number)
		w, ok := refusals[key]
		if !ok && qualify != nil {
			w, ok = refusals[strings.ToLower(strings.TrimSpace(qualify(it.Repo)))+"#"+strconv.Itoa(it.Number)]
		}
		if !ok {
			if why := paused[key]; why != "" {
				stageTrackerNotOnOffer(it, why)
			}
			continue
		}
		why := nonEmpty(w.Detail, withheldReasonLabel(w.Reason))
		if isConvergenceWithheldReason(w.Reason) {
			why = "" // its caption already names the blockers
		}
		// A row that already says why it is parked keeps its own story: the
		// hold pill, the human gate, the enumeration bucket and the advisory
		// note are each a stronger, row-specific signal than the ladder's.
		// A dependency refusal is the convergence surface's own vocabulary —
		// its caption already names the blockers — so it is left to it.
		if it.Hold != nil || it.NeedsHuman || it.OnHold || it.Bucket != "" || it.Advisory != nil ||
			isConvergenceWithheldReason(w.Reason) || w.Reason == withheldReasonBlocked {
			// No row the lane withholds may promise a worker, not even one
			// that keeps its own story.
			stageTrackerNotOnOffer(it, why)
			continue
		}
		it.Withheld = &StageTrackerWithheld{
			Reason:   w.Reason,
			Filtered: withheldFilteredKey(w.Reason),
			Short:    withheldShortPhrase(w),
			Detail:   w.Detail,
			Pill:     stageTrackerWithheldPill(*it, w),
		}
		if w.Reason == contributorAdmissionReasonOwnerGrace {
			it.Withheld.Until = s.stageTrackerOwnerGraceUntil(it)
		}
		// The presentation rewrites the caption the not-on-offer pass below
		// would otherwise take first (#26501): it names what holds the row
		// and what releases it, and the actor with it. A row whose caption
		// never promised the scanner (an owner direction, a covered row)
		// keeps the ladder's own wording.
		stageTrackerWithheldPresentation(it, w)
		stageTrackerNotOnOffer(it, why)
	}
}

// admissionWithheldRefusals runs the ONE admission ladder once over every
// actionable issue of repos and keys each refusal by both the full and the
// short repository name ("owner/repo#N", "repo#N", lower-cased), so every
// surface that asks whether the hive withholds an issue — the tracker's
// withheld pass and the your-turn ownership decision — reads one
// classification (hivecommons/hive#26501). A nil hub yields two empty maps.
//
// laneClaims, when non-nil, also keys the issues the lane skips without a
// refusal — an operator hold, a settlement after a push — the same two ways
// in the second map, so the tracker's pass can caption them; a caller that
// asks only for refusals (the your-turn ownership decision) passes a nil
// store and ignores it.
func admissionWithheldRefusals(hub *ContributeWSHub, repos []FrontendRepo, now time.Time, laneClaims *clankerLaneClaimStore) (map[string]AdmissionWithheldItem, map[string]string) {
	refusals := map[string]AdmissionWithheldItem{}
	// paused are the issues the lane skips for a reason that asks nobody
	// anything: only their caption says so.
	paused := map[string]string{}
	if hub == nil {
		return refusals, paused
	}
	ladder := hub.newAdmissionLadder(now, repos)
	for _, repo := range repos {
		if len(repo.ActionableIssues) == 0 {
			continue
		}
		refusal := ladder.repoRefusal(repo)
		forEachActionableIssue(nil, "", repo.Full, repo.ActionableIssues, func(issue map[string]any, ref worksource.Ref) {
			// The same answer the lane's listing and claim read.
			res := ladder.issueOffer(repo, issue, ref, refusal)
			if res.withheld == nil {
				why := ""
				switch {
				case res.heldItem != nil:
					why = withheldReasonLabel(filterOperatorHold)
				case laneClaims.settledFor(clankerRoleScanner, repo.Full, ref.Number, ""):
					why = withheldReasonLabel(withheldReasonSettledAfterPush)
				default:
					return
				}
				paused[strings.ToLower(repo.Full)+"#"+strconv.Itoa(ref.Number)] = why
				if name := strings.ToLower(strings.TrimSpace(repo.Name)); name != "" {
					paused[name+"#"+strconv.Itoa(ref.Number)] = why
				}
				return
			}
			w := *res.withheld
			refusals[strings.ToLower(repo.Full)+"#"+strconv.Itoa(ref.Number)] = w
			if name := strings.ToLower(strings.TrimSpace(repo.Name)); name != "" && name != strings.ToLower(repo.Full) {
				refusals[name+"#"+strconv.Itoa(ref.Number)] = w
			}
		})
	}
	return refusals, paused
}

// withheldRefusalAt reads one issue's refusal out of an
// admissionWithheldRefusals map by repository and number.
func withheldRefusalAt(refusals map[string]AdmissionWithheldItem, repo string, number int) (AdmissionWithheldItem, bool) {
	if len(refusals) == 0 || number <= 0 {
		return AdmissionWithheldItem{}, false
	}
	w, ok := refusals[strings.ToLower(strings.TrimSpace(repo))+"#"+strconv.Itoa(number)]
	return w, ok
}

// reposHaveActionableIssues reports whether any repository of the snapshot
// lists an actionable issue the admission ladder could classify.
func reposHaveActionableIssues(repos []FrontendRepo) bool {
	for _, repo := range repos {
		if len(repo.ActionableIssues) > 0 {
			return true
		}
	}
	return false
}

// stageTrackerWithheldPresentation rewrites a withheld issue row whose
// caption still says it waits for the scanner (the stage-010 default): no
// scanner will ever take it while the ladder refuses the issue, so the
// caption, the chevron's actor and the next-move line each name what holds
// the issue and what releases it instead (hivecommons/hive#26501). Rows that
// already tell their own story (an issue_churn caption, a covered row) do not
// carry the scanner wait and are left alone. The row must already carry its
// Withheld pill (it.Withheld is set by the caller before this runs).
func stageTrackerWithheldPresentation(it *StageTrackerItem, w AdmissionWithheldItem) {
	if it == nil || it.Withheld == nil || it.Kind != "issue" {
		return
	}
	if !strings.HasPrefix(it.Caption, stageTrackerOnOfferCaption) {
		return
	}
	// The pill is exactly "what holds it · what releases it"; a row that
	// shows the reason elsewhere (its covering PR, a badge) has none, and
	// the ladder's own one-line English stands in.
	release := it.Withheld.Pill
	if release == "" {
		release = withheldReasonLabel(w.Reason)
	}
	it.Caption = "Withheld from agents — " + release
	it.Actor = stageTrackerWithheldActor(w.Reason)
	kind := StageActorHive
	if it.Actor == "maintainer" {
		kind = StageActorHuman
	}
	it.StageActor = &StageTrackerActor{Since: it.StageSince, Kind: kind, Why: release}
}

// stageTrackerOwnerGraceUntil computes when an owner-grace refusal lapses:
// the issue's created_at plus the contributor grace window the forge's
// ContributorGraceGuard applies (governor.claims.contributor_grace_s, 15m by
// default), as RFC3339 in UTC. The deadline is stamped on the row rather
// than left for a client to derive, because the window is configurable and
// the row must not duplicate it (hivecommons/hive#29462). "" when nothing
// says: no created_at on the row, no config to read, or the grace off.
func (s *Server) stageTrackerOwnerGraceUntil(it *StageTrackerItem) string {
	if it == nil || it.CreatedAt == nil || it.CreatedAt.IsZero() {
		return ""
	}
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return ""
	}
	grace := s.deps.Config.Governor.Claims.EffectiveContributorGrace()
	if grace <= 0 {
		return ""
	}
	return it.CreatedAt.Add(grace).UTC().Format(time.RFC3339)
}

// stageTrackerWithheldActor names who moves a withheld issue, for the
// chevron's next-move word: the ladder's reason says whose move it is, and
// "scanner" — the stage-010 default — is wrong for every one of them.
func stageTrackerWithheldActor(reason string) string {
	switch reason {
	case contributorAdmissionReasonMergedPRClaim, contributorAdmissionReasonMergedClaimStale, contributorAdmissionReasonIssueChurn,
		contributorAdmissionReasonCoveringPRStalled, contributorAdmissionReasonAwaitingTriage, withheldReasonHumanOnly:
		return "maintainer"
	case contributorAdmissionReasonOpenPRClaim, contributorAdmissionReasonOpenPRLinked:
		return "its PR"
	case contributorAdmissionReasonIssueClaim, withheldReasonInFlight:
		return "claimant"
	case withheldReasonOwnerWorking:
		return "the owner"
	case contributorAdmissionReasonClosesOnNextRun:
		return "the repository's workflow"
	case withheldReasonDisabledRepo, filterOperatorHold:
		return "an operator"
	}
	return "hive"
}

// stageTrackerCoveredIssueWord names the issues a PR row's own "Unassigned"
// chevron is holding back: "covers #25244, #25245". The operator reading
// "Unassigned · next: …" beside a non-empty role-work lane concluded the work
// was available; naming the covered issues says why it is not.
// "" when the PR closes no listed issues.
func stageTrackerCoveredIssueWord(it *StageTrackerItem) string {
	if it == nil || len(it.LinkedIssues) == 0 {
		return ""
	}
	const maxNamed = 2
	numbers := make([]string, 0, len(it.LinkedIssues))
	for _, li := range it.LinkedIssues {
		if li.Number <= 0 || li.State == "closed" {
			continue
		}
		numbers = append(numbers, "#"+strconv.Itoa(li.Number))
	}
	switch {
	case len(numbers) == 0:
		return ""
	case len(numbers) <= maxNamed:
		return "covers " + strings.Join(numbers, ", ")
	default:
		return "covers " + strings.Join(numbers[:maxNamed], ", ") + " +" + strconv.Itoa(len(numbers)-maxNamed)
	}
}
