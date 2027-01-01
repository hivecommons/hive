package dashboard

import (
	"strings"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/evidence"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

func trackerReviewAgentBlocked(status *StatusPayload, agent string) bool {
	if status == nil || strings.TrimSpace(agent) == "" {
		return false
	}
	for _, row := range status.Agents {
		if !strings.EqualFold(strings.TrimSpace(row.Name), strings.TrimSpace(agent)) {
			continue
		}
		return row.Paused || row.NeedsLogin || row.QuotaExhausted ||
			strings.EqualFold(row.State, string(crux.StatePaused)) ||
			strings.EqualFold(row.StructuredStatus, "BLOCKED")
	}
	return false
}

// stageTrackerApplyReviewerLaneWithhold joins the review queue's farm-facing
// admission result onto the Review track. A live native dispatch explains the
// row first; external-verdict grants matter only when that farm is enabled.
func stageTrackerApplyReviewerLaneWithhold(out *StageTrackerActivity, cfg *config.Config, stage int, entry github.ReviewQueueEntry, found bool) {
	if out == nil || !found || stage != trackerNumberReviewPending ||
		strings.Contains(out.Source, "current-worker") {
		return
	}
	switch out.State {
	case "approved", "changes_requested", "human_decision", "adjudicating", reviewStateUnverified:
		return
	}
	reason := ""
	detail := ""
	switch {
	case reviewerLaneDispatchPending(entry):
		reason = withheldReasonInFlight
		detail = reviewerLaneDispatchPendingDetail
	case cfg != nil && cfg.Review.ExternalVerdicts.Enabled &&
		!reviewerGrantsCoverRepo(cfg, entry.Repo):
		reason = withheldReasonReviewNotGranted
		detail = withheldReasonLabel(reason)
	default:
		return
	}
	out.Blocker = detail
	out.Detail = detail
	out.Active = false
	if out.Source != "" {
		out.Source += "+"
	}
	out.Source += "reviewer-lane-" + reason
	switch reason {
	case withheldReasonReviewNotGranted:
		out.State = "unassigned"
		out.Caption = "Review queued · reviewer-farm grant does not cover this repository"
	case withheldReasonInFlight:
		out.Caption = "Review queued · native review dispatch is still in flight"
	}
}

// reviewerGrantsCoverRepo reports whether at least one enabled reviewer-role
// external-verdict grant admits a verdict for repo.
func reviewerGrantsCoverRepo(cfg *config.Config, repo string) bool {
	if cfg == nil || !cfg.Review.ExternalVerdicts.Enabled {
		return false
	}
	managed := cfg.ManagedRepos()
	for _, grant := range cfg.Review.ExternalVerdicts.Grants {
		if !strings.EqualFold(strings.TrimSpace(grant.Role), config.ExternalVerdictRoleReviewer) {
			continue
		}
		if _, ok := config.ExternalVerdictRepoScope(grant.EffectiveRepos(), repo, managed); ok {
			return true
		}
	}
	return false
}

// reviewerLaneEntriesFor indexes the review queue's farm-facing admission by
// PR so each stage-tracker row can join its own entry. Off the reviewer lane
// it is empty and the join is a no-op.
func (s *Server) reviewerLaneEntriesFor(reviewerLane bool, verdictArtifact *review.Artifact, dispatchState review.DispatchState, now time.Time) map[string]github.ReviewQueueEntry {
	entries := map[string]github.ReviewQueueEntry{}
	if !reviewerLane {
		return entries
	}
	artifact := review.Artifact{}
	if verdictArtifact != nil {
		artifact = *verdictArtifact
	}
	for _, entry := range s.reviewQueueSnapshotFrom(now, artifact, dispatchState).Queue {
		entries[github.ReviewQueueKey(entry.Repo, entry.Number)] = entry
	}
	return entries
}

// stageTrackerRowReviewActivity derives a row's Review track from the verdict
// and dispatch ledger and then joins the reviewer lane's admission result, so
// both buildStageTracker call sites share one path. pr carries the row's
// qualified repo and head; the fallback inputs read only draft/state fields,
// which a qualified copy preserves.
func stageTrackerRowReviewActivity(it *StageTrackerItem, pr github.PullRequest, bundle *evidence.Bundle, agg *review.Aggregate, dispatchState review.DispatchState, status *StatusPayload, cfg *config.Config, reviewerLane bool, reviewLaneEntries map[string]github.ReviewQueueEntry, expectedPerspectives []review.Perspective, now time.Time) {
	pendingTTL := config.DefaultPendingReviewTTL
	if cfg != nil {
		pendingTTL = cfg.Review.PendingReviewTTL()
	}
	it.ReviewActivity = stageTrackerReviewActivity(pr, bundle, agg, dispatchState, status, now, pendingTTL)
	stageTrackerCountPerspectives(it.ReviewActivity, pr, bundle, agg, dispatchState, stageTrackerRepoQualifier(status), expectedPerspectives)
	stageTrackerReviewPresenceState(it.ReviewActivity, status, pr.Repo, pr.Number, now)
	stageTrackerReviewPendingState(it.ReviewActivity, it.Stage, it.StageSince, reviewerLane)
	stageTrackerReviewFallbackState(it.ReviewActivity, stageTrackerReviewFallbackInputsFor(it, pr, reviewerLane))
	laneEntry, laneFound := reviewLaneEntries[github.ReviewQueueKey(pr.Repo, pr.Number)]
	stageTrackerApplyReviewerLaneWithhold(it.ReviewActivity, cfg, it.Stage, laneEntry, laneFound)
}
