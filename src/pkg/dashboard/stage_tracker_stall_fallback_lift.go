package dashboard

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// auditStallFallbackLift is the audit action for a lifted fallback label.
const auditStallFallbackLift = "stage_tracker_stall_fallback_lift"

// stallFallbackLiftCandidate reports whether an item is parked at 085 only
// by the stall fallback's own needs-human, after the adjudicator cleared it
// (reviewer-passed, no hand-off or close recommendation) with every required
// check green on the current head (hivecommons/hive#25831). It reads the row
// alone; liftStallFallbackNeedsHuman confirms the adjudicator's review on the
// head and that needs-human was not labeled again since
// (adjudicatorClearedHead, needsHumanRelabeledSince) before lifting.
func stallFallbackLiftCandidate(it StageTrackerItem, rec stagelabels.Record) bool {
	if rec.StallAction != stagelabels.StallActionNeedsHuman {
		return false
	}
	if it.Reason != "label:needs-human" || it.OnHold {
		return false
	}
	has := func(label string) bool { return hasLabelFold(it.Labels, label) }
	if !has("needs-human") || !has("reviewer-passed") || has("reviewer-handoff") || has("reviewer-recommend-close") {
		return false
	}
	ci := it.CIActivity
	return ci != nil && ci.State == "passing" && ci.Head != "" && ci.Head == it.Head
}

// adjudicatorClearedHead reports whether appLogin submitted a DE-ESCALATE or
// REPAIR adjudication on head after since (the stall fallback's own time). A
// hand-off, another author's review, an older head, or a review from before
// the stall does not count.
func adjudicatorClearedHead(reviews []ghpkg.AdjudicationReview, appLogin, head string, since time.Time) bool {
	for _, r := range reviews {
		if r.Author != appLogin || r.CommitID != head || !r.SubmittedAt.After(since) {
			continue
		}
		body := strings.ToUpper(r.Body)
		if strings.Contains(body, "REVIEWER ADJUDICATION: HAND-OFF") {
			continue
		}
		if strings.Contains(body, "REVIEWER ADJUDICATION: DE-ESCALATE") || strings.Contains(body, "REVIEWER ADJUDICATION: REPAIR") {
			return true
		}
	}
	return false
}

// needsHumanRelabeledSince reports whether needs-human was labeled more than
// once at or after since (the stall fallback's StallAt). The first labeling
// is the fallback's own write, however far GitHub's timestamp lags the hive's
// clock; any further labeling means someone re-asked for a human, so the lift
// leaves it alone. The actor is not distinguished.
func needsHumanRelabeledSince(events []ghpkg.IssueEvent, since time.Time) bool {
	seen := 0
	for _, e := range events {
		if e.Event == "labeled" && e.Label == "needs-human" && !e.At.Before(since) {
			seen++
		}
	}
	return seen > 1
}

// liftStallFallbackNeedsHuman removes the stall fallback's own needs-human
// from it when the adjudicator has cleared the current head and nobody
// re-added the label since. It returns true when the label was removed. Any
// read failure or missing app login leaves the label in place.
func (s *Server) liftStallFallbackNeedsHuman(ctx context.Context, it StageTrackerItem, rec stagelabels.Record) bool {
	if !stallFallbackLiftCandidate(it, rec) || rec.StallAt.IsZero() {
		return false
	}
	gh := s.deps.GHClient
	appLogin := strings.TrimSpace(gh.AppBotLogin())
	if appLogin == "" {
		return false
	}
	if detail, paused := s.repoWritesPaused(it.Repo); paused {
		s.logger.Info("stall fallback lift skipped: repository writes paused",
			"repo", it.Repo, "number", it.Number, "reason", detail)
		return false
	}
	reviews, err := gh.AdjudicationReviewsSince(ctx, it.Repo, it.Number, rec.StallAt)
	if err != nil {
		s.logger.Warn("stall fallback lift: reading reviews failed", "repo", it.Repo, "number", it.Number, "error", err)
		return false
	}
	if !adjudicatorClearedHead(reviews, appLogin, it.Head, rec.StallAt) {
		return false
	}
	events, err := gh.IssueTimelineSince(ctx, it.Repo, it.Number, rec.StallAt)
	if err != nil {
		s.logger.Warn("stall fallback lift: reading the timeline failed", "repo", it.Repo, "number", it.Number, "error", err)
		return false
	}
	if needsHumanRelabeledSince(events, rec.StallAt) {
		return false
	}
	if err := gh.RemoveLabel(ctx, it.Repo, it.Number, config.DefaultNeedsHumanLabel); err != nil { // writeback:solicited lifts the stall fallback's own needs-human after the adjudicator cleared the head (#25831)
		s.logger.Warn("stall fallback lift: removing needs-human failed", "repo", it.Repo, "number", it.Number, "error", err)
		return false
	}
	actor := s.delegateHiveID()
	if s.audit != nil {
		s.audit.LogRecord(actor, auditStallFallbackLift, auditDetail(
			"repo", it.Repo,
			"number", fmt.Sprint(it.Number),
			"head", it.Head,
		), "", it.Repo, it.Number)
	}
	s.logger.Info("stall fallback needs-human lifted after adjudication", "repo", it.Repo, "number", it.Number, "head", it.Head)
	return true
}
