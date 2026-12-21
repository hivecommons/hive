package dashboard

import (
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The scanner lane's eligibility predicate: the SAME computation the Activity
// Monitor (the board) uses to decide an issue sits in the band the scanner
// picks up from.
//
// Measured live on hosted-kubestellar-hive-ojv6 (2026-12-20 15:43Z):
// GET /api/contribute/role-work?role=scanner answered total: 2 — an issue
// already covered by an open pull request and an unstaged ("New · waiting for
// the stage-label pass") issue — while the board listed five genuinely
// eligible, unclaimed, uncovered stage/010-actionable issues ("Triaged and
// eligible; waiting for the scanner to pick it up"). The lane's matcher
// (issueMatchesAgentRole's keyword half) selected work by the scanner role's
// lane_keywords / detect_keywords over the title and labels, so a plain
// actionable issue whose title says none of those words was invisible to the
// scanner, and a covered or unstaged issue whose title happened to carry one
// was offered. Relays read the lane, found nothing workable, and sat idle
// beside a board that said work was waiting.
//
// The board does not select the actionable band by keywords. It resolves an
// issue's stage — the stage/NNN label, the stage store's record, the
// accepted-triage promotion — and hands stage/010-actionable (and 015, from
// which the scanner claims exactly as from 010; see the TriageNeeded entry in
// stagelabels.Table) to the scanner: the 010 caption is "Triaged and
// eligible; waiting for the scanner to pick it up". This file is that
// predicate, factored so the lane, the claim gate and the websocket selector
// all apply the one computation rather than three approximations of it.

// clankerRoleScanner is the role the board's actionable band names as its
// next mover ("waiting for the scanner to pick it up",
// stage_tracker_caption.go). It is matched on the agent's CANONICAL role
// (its configured Role), so an agent named for its function whose role is
// scanner lands on the same band.
const clankerRoleScanner = "scanner"

// scannerLaneClaimable reports whether the board shows this actionable issue
// in the band the scanner picks up from: stage 010-actionable or
// 015-triage-needed, not held, not claimed. It resolves the stage exactly as
// buildStageTracker's issue path does (label first, the accepted-triage
// promotion, then the stage store's record winning over both), minus the two
// inputs the actionable envelope does not carry:
//
//   - the enumeration's work-detail bucket (an issue sidelined into a
//     claimed_by_pr bucket never reaches the actionable set this reads);
//   - the hive-prefixed hold labels (a held issue is not enumerated as
//     actionable; cachedLabelsHeld covers the generic hold family for the
//     window before the next enumeration drops it).
//
// issue is one actionable-issue map from the status snapshot (the shape
// forEachActionableIssue hands its callback); repoFull is the snapshot's
// canonical owner/name spelling, the same key the stage store uses.
func (h *ContributeWSHub) scannerLaneClaimable(repoFull string, issue map[string]any, now time.Time) bool {
	if h == nil || issue == nil {
		return false
	}
	labels := stringSliceFromAny(issue["labels"])
	// A held issue is "Open · on hold" on the board whatever its stage; the
	// dispatcher refuses it (contributorAdmissionReasonHeld) and so does the
	// lane. cachedLabelsHeld is the enumeration's own hold predicate.
	if h.cachedLabelsHeld(labels) {
		return false
	}
	var s *Server
	if h.server != nil {
		s = h.server
	}
	// The stage the board would show: the label, the accepted-triage
	// promotion, then the store's record — the same order and the same
	// helpers addIssue and finish apply (stage_tracker_build.go).
	stage := labelStage(labels)
	var rec stagelabels.Record
	hasRec := false
	if s != nil {
		if store := s.stageStoreOrShared(); store != nil {
			rec, hasRec = store.Get(stagelabels.Key(repoFull, intFromAny(issue["number"])))
		}
	}
	if hasRec && s != nil && s.stageTrackerAcceptedTriageRecord(rec, labels) {
		// A 015 record whose labels already say triage was accepted reads
		// 010 on the board; the record is waiting on the engine's next pass.
		if stage == stagelabels.None || stage == stagelabels.TriageNeeded {
			stage = stagelabels.Actionable
		}
		rec, hasRec = stagelabels.Record{}, false
	}
	if s != nil {
		stage = s.stageTrackerAcceptedTriageStage(stage, rec, hasRec, labels)
	}
	if hasRec && rec.Stage != stagelabels.None {
		stage = rec.Stage
	}
	// A live claim outranks a stage label that still says 010: the board
	// promotes the row to Claimed (stageTrackerPromoteLiveClaim), so a
	// claimed issue is not scanner work. ClaimAdvisory is the enumerator's
	// signal that the live-claim filter deliberately did NOT honour the
	// claim — the issue stays actionable and so does the lane.
	if strings.TrimSpace(stringFromAny(issue["claim_advisory"])) == "" {
		if _, live := h.claimFromIssueMap(issue, now); live {
			return false
		}
	}
	return stage == stagelabels.Actionable || stage == stagelabels.TriageNeeded
}
