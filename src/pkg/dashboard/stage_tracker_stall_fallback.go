package dashboard

import (
	"context"
	"fmt"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/delegatedecision"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/stallfallback"
)

// The stall-budget sweep (pkg/stallfallback).
//
// A stage pass can return an item between two stages on the same reason
// forever: hivecommons/crux#210 went 085-needs-decision -> 072-returned-to-
// contributor -> 085 five times over 29 hours on `author-permission-missing`
// while every move read as progress. The tracker now counts those cycles
// (`stall_cycles`) and pkg/stallfallback names a budget and a terminating
// action per reason. This sweep performs that action once per reason and
// head through the same machinery a person's row action uses:
//
//   - Adopt queues the adoption the row's Adopt does (the `adopt-supersede`
//     marker, so the adoption engine opens the hive's copy on its next pass);
//   - Reroute hands the work to any online clanker (rerouteRepoItem);
//   - NeedsHuman escalates to the operator and parks the item, which is the
//     table's default for an unmapped reason so nothing loops silently.
//
// The action is recorded in the store ledger (NoteStallFallback) and the
// audit trail with its cycle count, so a board refresh or the 2h age audit
// never performs it twice.

const (
	// stallFallbackInterval paces the sweep between published status
	// snapshots.
	stallFallbackInterval = 2 * time.Minute
	// stallFallbackMaxPerSweep bounds the GitHub writes one sweep may make.
	stallFallbackMaxPerSweep = 3
	// auditStallFallback is the audit action for a performed fallback.
	auditStallFallback = "stage_tracker_stall_fallback"
)

// maybeApplyStallFallbacks starts a sweep in the background when one is not
// already running and the last one is older than the interval.
func (s *Server) maybeApplyStallFallbacks(status *StatusPayload, now time.Time) bool {
	if s == nil || s.deps == nil || s.deps.GHClient == nil || status == nil {
		return false
	}
	s.stallFallbackMu.Lock()
	if s.stallFallbackRunning || (!s.stallFallbackLastAt.IsZero() && now.Sub(s.stallFallbackLastAt) < stallFallbackInterval) {
		s.stallFallbackMu.Unlock()
		return false
	}
	s.stallFallbackRunning = true
	s.stallFallbackLastAt = now
	s.stallFallbackMu.Unlock()
	ctx := context.Background()
	if s.deps.Ctx != nil {
		ctx = s.deps.Ctx
	}
	go func() {
		defer func() {
			s.stallFallbackMu.Lock()
			s.stallFallbackRunning = false
			s.stallFallbackMu.Unlock()
		}()
		s.applyStallFallbacks(ctx, status, now)
	}()
	return true
}

// stallFallbackAdoptionQueued reports whether an operator's adopt-now is
// queued for the item. It reads the stage record's fact, not only the
// payload's AdoptionQueued: the live-holder presentation pass clears that
// payload field on a row a worker holds (hivecommons/hive#25903), and a
// queued adoption must still keep the sweep from re-queueing adoption or
// rerouting the fix over the live worker.
func stallFallbackAdoptionQueued(it StageTrackerItem, rec stagelabels.Record) bool {
	if it.AdoptionQueued {
		return true
	}
	_, forced := rec.AdoptionForced()
	return forced
}

// applyStallFallbacks runs one sweep synchronously and returns how many
// fallbacks it performed. Label lifts (liftStallFallbackNeedsHuman) consume
// the sweep's write budget (stallFallbackMaxPerSweep) but are not counted as
// fallbacks.
func (s *Server) applyStallFallbacks(ctx context.Context, status *StatusPayload, now time.Time) int {
	// The stage pass re-runs CI that was cut off: it is told which heads to
	// look at, and the re-runs it started are recorded (simple_auto_action.go).
	s.publishCutOffHeads(status)
	s.recordCIHeadReruns()
	store := s.stageStoreOrShared()
	items := s.buildStageTracker(status, store, now).Items
	s.readNeedsHumanMarks(ctx, items, store)
	s.settleFixAttempts(items, store, now)
	return s.applyStallFallbackItems(ctx, items, store, now) + s.takeLoneAsks(ctx, items, store, now)
}

// applyStallFallbackItems is applyStallFallbacks over a built item list.
func (s *Server) applyStallFallbackItems(ctx context.Context, items []StageTrackerItem, store *stagelabels.Store, now time.Time) int {
	acted, lifted := 0, 0 // acted bounds all writes; lifted is the subset that were label lifts
	if s.simpleWorkflow() {
		noteConflicts(s, items, store, now)
	}
	for _, it := range items {
		if ctx.Err() != nil || acted >= stallFallbackMaxPerSweep {
			break
		}
		if s.simpleWorkflow() {
			// No stall budget: a slow item keeps its stage, and its cycle count
			// stays on the row. Only the loop guard asks a person.
			// A needs-human the budget added earlier is still lifted here.
			if s.simpleParkUnmoved(ctx, it, store, now) {
				acted++
			} else if rec, ok := store.Get(stagelabels.Key(it.Repo, it.Number)); ok && it.Kind == "pr" &&
				(s.liftStallFallbackNeedsHuman(ctx, it, rec) || s.liftSettledSimplePark(ctx, it, rec, store, now)) {
				acted++
				lifted++
			}
			continue
		}
		if it.Kind != "pr" || it.OnHold || it.Adopted || it.AdoptionQueued || it.Number <= 0 {
			continue
		}
		reason := it.Reason
		if reason == "" {
			continue
		}
		rec, ok := store.Get(stagelabels.Key(it.Repo, it.Number))
		if !ok {
			continue
		}
		if s.liftStallFallbackNeedsHuman(ctx, it, rec) {
			// The label is off; its own write counts toward the sweep bound.
			acted++
			lifted++
			continue
		}
		if stallFallbackAdoptionQueued(it, rec) {
			continue
		}
		action, stall, ok := stallfallback.Next(rec, reason, it.Head)
		if !ok {
			continue
		}
		if action == stallfallback.NeedsHuman && stallFallbackAlreadyAsksPerson(it) {
			// Already asking a person (stallFallbackAlreadyAsksPerson): the
			// escalation would add only a label a person must remove.
			continue
		}
		if action == stallfallback.NeedsHuman && s.stallFallbackAnsweredByApproval(it, rec, stall.Class) {
			// A person approved this head with this reason on record. The
			// ledger entry keeps it answered after the history drops the hop.
			store.NoteStallFallback(stagelabels.Key(it.Repo, it.Number), reason, it.Head, stagelabels.StallActionNeedsHumanLifted, "", stall.Cycles, now)
			continue
		}
		if action == stallfallback.NeedsHuman && stallFallbackWaitsOnActiveCI(it, reason, now) {
			// CI on the current head is still running: wait for it
			// (stallFallbackWaitsOnActiveCI).
			continue
		}
		if (action == stallfallback.Adopt || action == stallfallback.Reroute) && !s.stageAdoptionEnabled() {
			continue
		}
		if detail, paused := s.repoWritesPaused(it.Repo); paused {
			s.logger.Info("stall fallback skipped: repository writes paused",
				"repo", it.Repo, "number", it.Number, "reason", detail)
			continue
		}
		if err := s.applyStallFallback(ctx, it, action, stall); err != nil {
			s.logger.Warn("stall fallback failed; leaving the item for the next pass",
				"repo", it.Repo, "number", it.Number, "action", string(action), "reason", reason, "error", err)
			continue
		}
		store.NoteStallFallback(stagelabels.Key(it.Repo, it.Number), reason, it.Head, string(action), "", stall.Cycles, now)
		acted++
	}
	return acted - lifted // fallbacks performed; lifts are not fallbacks
}

// applyStallFallback performs one fallback and writes its audit line.
func (s *Server) applyStallFallback(ctx context.Context, it StageTrackerItem, action stallfallback.Action, stall stallfallback.Stall) error {
	gh := s.deps.GHClient
	actor := s.delegateHiveID()
	key := stagelabels.Key(it.Repo, it.Number)
	switch action {
	// Order: the idempotent writes (labels) run before the comment, and the
	// comment — the one write a retry would duplicate — runs last. The sweep
	// only writes its ledger entry (NoteStallFallback) when the whole
	// fallback succeeded, so a failed label call must leave nothing visible
	// behind: with the comment first, a persistent label failure re-posted
	// the stall comment on every 2-minute sweep (review of #25748).
	case stallfallback.Adopt:
		if err := gh.EnsureIssueLabel(ctx, it.Repo, delegatedecision.LabelAdoptSupersede, adoptRequestLabelColor, adoptRequestLabelDesc); err != nil {
			return fmt.Errorf("ensuring adoption request label: %w", err)
		}
		if err := gh.AddLabels(ctx, it.Repo, it.Number, []string{delegatedecision.LabelAdoptSupersede}); err != nil { // writeback:solicited the item's own spent stall budget (pkg/stallfallback)
			return fmt.Errorf("queuing adoption: %w", err)
		}
		comment := stallFallbackComment(stall, "the hive is adopting the head so the work keeps moving")
		if err := gh.CreateIssueComment(ctx, it.Repo, it.Number, renderRepoItemDecisionAdoptComment(actor, comment)); err != nil { // writeback:solicited the item's own spent stall budget (pkg/stallfallback)
			return fmt.Errorf("posting adoption note: %w", err)
		}
	case stallfallback.Reroute:
		if _, _, err := s.rerouteRepoItem(ctx, it.Repo, it.Number, actor, stallFallbackComment(stall, "the hive is rerouting the fix"), "any"); err != nil {
			return fmt.Errorf("rerouting: %w", err)
		}
	case stallfallback.NeedsHuman:
		// Same order as Adopt: the label write is idempotent, the comment is
		// not, so the comment goes last (see the note above the switch).
		// A spent stall budget is the stuck state, not a question
		// (hivecommons/hive#27691): the label takes the item out of the
		// lanes and the adjudicator sees it first.
		ctx = ghpkg.WithParkIntent(ctx, ghpkg.ParkIntent{Producer: "stall-fallback", Facts: stallFallbackFacts(it), Tried: askpolicy.StepsSpent()})
		if err := gh.AddLabels(ctx, it.Repo, it.Number, []string{config.DefaultNeedsHumanLabel}); err != nil { // writeback:solicited the item's own spent stall budget (pkg/stallfallback)
			return fmt.Errorf("adding the needs-human label: %w", err)
		}
		if err := gh.CreateIssueComment(ctx, it.Repo, it.Number, stallFallbackComment(stall, "a person decides the next step")); err != nil { // writeback:solicited the item's own spent stall budget (pkg/stallfallback)
			return fmt.Errorf("posting the escalation note: %w", err)
		}
	default:
		return fmt.Errorf("unknown stall action %q", action)
	}
	if s.audit != nil {
		s.audit.LogRecord(actor, auditStallFallback, auditDetail(
			"repo", it.Repo,
			"number", fmt.Sprint(it.Number),
			"type", it.Kind,
			"action", string(action),
			"actor_kind", stall.Actor,
			"reason", stall.Class,
			"head", stall.Head,
			"cycles", fmt.Sprint(stall.Cycles),
			"budget", fmt.Sprint(stall.Budget),
			"outcome", stall.Outcome,
		), "", it.Repo, it.Number)
	}
	s.logger.Info("stall fallback performed",
		"repo", it.Repo, "number", it.Number, "key", key,
		"action", string(action), "actor", stall.Actor,
		"reason", stall.Class, "cycles", stall.Cycles, "budget", stall.Budget)
	return nil
}

// stallFallbackComment is the item comment the fallback leaves: what
// happened, how many cycles brought it there, and who acts now.
func stallFallbackComment(stall stallfallback.Stall, what string) string {
	if stall.Class == simpleUnmovedReason {
		return simpleUnmovedComment(stall.Outcome)
	}
	return fmt.Sprintf(
		"Stalled on `%s` for %d cycle(s) (budget %d): %s. %s, and this item will not return to the same stage on the same reason again.",
		stall.Class, stall.Cycles, stall.Budget, stall.Outcome, what)
}

// stallFallbackFacts is what the park gate is told about an item whose stall
// budget is spent: a worker could not move it.
func stallFallbackFacts(it StageTrackerItem) askpolicy.Facts {
	kind := askpolicy.KindIssue
	if it.Kind == "pr" {
		kind = askpolicy.KindPR
	}
	return askpolicy.Facts{Kind: kind, Author: askpolicy.TrustHive, CI: askpolicy.CIRed, WorkerFailed: true}
}
