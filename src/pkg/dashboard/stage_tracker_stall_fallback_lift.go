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
// (adjudicatorClearedHead, needsHumanRelabeledByOther) before lifting.
func stallFallbackLiftCandidate(it StageTrackerItem, rec stagelabels.Record) bool {
	if rec.StallAction != stagelabels.StallActionNeedsHuman {
		return false
	}
	if it.Reason != "label:"+config.DefaultNeedsHumanLabel || it.OnHold {
		return false
	}
	has := func(label string) bool { return hasLabelFold(it.Labels, label) }
	if !has(config.DefaultNeedsHumanLabel) || !has(ownershipLabelReviewerPassed) ||
		has(ownershipLabelReviewerHandoff) || has(ownershipLabelReviewerRecommendClose) {
		return false
	}
	ci := it.CIActivity
	return ci != nil && ci.State == "passing" && ci.Head != "" && ci.Head == it.Head
}

// adjudicatorClearedHead reports whether appLogin submitted a DE-ESCALATE or
// REPAIR adjudication on head after since (the stall fallback's own time). The
// marker must open the review body (the reviewer-lane policy puts it on the
// first line), so a relayed or external review that merely quotes it does not
// count. A hand-off, another author's review, an older head, or a review from
// before the stall does not count either. appLogins are the hive App
// identities a review can be posted under (author App, and the reviewer App
// when reviews are relayed as it); the review author must be a bot account
// named by one of them. Marker strings: ghpkg.AdjudicationClears.
func adjudicatorClearedHead(reviews []ghpkg.AdjudicationReview, appLogins []string, head string, since time.Time) bool {
	for _, r := range reviews {
		if !r.AuthorIsBot || r.CommitID != head || !r.SubmittedAt.After(since) {
			continue
		}
		isApp := false
		for _, l := range appLogins {
			if sameHiveLogin(r.Author, l) {
				isApp = true
				break
			}
		}
		if isApp && ghpkg.AdjudicationClears(r.Body) {
			return true
		}
	}
	return false
}

// sameHiveLogin reports whether two logins name the same account, ignoring
// case and a trailing "[bot]".
func sameHiveLogin(a, b string) bool {
	norm := func(l string) string {
		return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(l)), "[bot]")
	}
	return norm(a) != "" && norm(a) == norm(b)
}

// needsHumanRelabeledByOther reports whether anyone but appLogin labeled
// needs-human in events (the timeline after the stall fallback's StallAt). The
// actor must be a bot account named appLogin: a person whose login equals the
// App's slug is still someone else. The
// fallback's own labeling is the app's, so it is ignored whether or not
// GitHub's timestamp falls inside the window; an event with no named actor
// counts as someone else's, so the lift errs toward keeping the label.
func needsHumanRelabeledByOther(events []ghpkg.IssueEvent, appLogin string) bool {
	for _, e := range events {
		if e.Event == "labeled" && strings.EqualFold(e.Label, config.DefaultNeedsHumanLabel) && !(e.ActorIsBot && sameHiveLogin(e.Actor, appLogin)) {
			return true
		}
	}
	return false
}

// liftStallFallbackNeedsHuman removes the stall fallback's own needs-human
// from it when the adjudicator has cleared the current head and nobody but
// the hive labeled it since. It returns true when the label was removed and
// records the lift in the stall ledger so later sweeps do not repeat it. Any
// read failure or missing app login leaves the label in place.
func (s *Server) liftStallFallbackNeedsHuman(ctx context.Context, it StageTrackerItem, rec stagelabels.Record) bool {
	if !stallFallbackLiftCandidate(it, rec) || rec.StallAt.IsZero() {
		return false
	}
	gh := s.deps.GHClient
	appLogins := gh.AdjudicatorLogins()
	appLogin := strings.TrimSpace(gh.AppBotLogin())
	if appLogin == "" || len(appLogins) == 0 {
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
	if !adjudicatorClearedHead(reviews, appLogins, it.Head, rec.StallAt) {
		return false
	}
	events, err := gh.IssueTimelineSince(ctx, it.Repo, it.Number, rec.StallAt)
	if err != nil {
		s.logger.Warn("stall fallback lift: reading the timeline failed", "repo", it.Repo, "number", it.Number, "error", err)
		return false
	}
	// The fallback's needs-human is the author App's; the reviewer App never
	// labels it, so a label from any other actor keeps it.
	if needsHumanRelabeledByOther(events, appLogin) {
		return false
	}
	if err := gh.RemoveLabel(ctx, it.Repo, it.Number, config.DefaultNeedsHumanLabel); err != nil { // writeback:solicited lifts the stall fallback's own needs-human after the adjudicator cleared the head (#25831)
		s.logger.Warn("stall fallback lift: removing needs-human failed", "repo", it.Repo, "number", it.Number, "error", err)
		return false
	}
	s.stageStoreOrShared().NoteStallFallback(stagelabels.Key(it.Repo, it.Number), rec.StallReason, rec.StallHead,
		stagelabels.StallActionNeedsHumanLifted, rec.StallCycles, rec.StallAt)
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
