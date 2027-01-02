package dashboard

import (
	"context"
	"regexp"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/blocker"
	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// laneWaitHoldTimeout bounds the detached GitHub work of a lane report's hold:
// one issue read, the marker scan, and at most one label, one label-off and
// one note.
const laneWaitHoldTimeout = 45 * time.Second

// The recording paths' direct hold (hivecommons/hive#29179, order-of-work step
// 2). A worker's "blocked" report that names a wait no open item can settle —
// a person's action, an outside event, a date or a missing file — is a hold,
// and the path that records the report writes it at once: the `hold` label,
// the wait recorded in the hold-source ledger with its reason and recheck, and
// one note, the same writes the blocked sweep's move (#29524, #29584) makes
// when it finds such a wait behind a `blocked` label. The item never wears
// `blocked` first, and the sweep's move stays only as the fallback for reports
// from relays older than this change.

// blockedReasonNamesTargetRE matches a report whose reason names a pull
// request or issue anywhere in it ("#12", "owner/repo#12", an /issues/ or
// /pull/ URL): the relay's BLOCKED_REASON_NAMES_TARGET, which keeps such a
// report off its held-wait note because a named item is a block the
// verdict-blocker path records (#15023), not a hold.
var blockedReasonNamesTargetRE = regexp.MustCompile(`#\d+|/(?:issues|pull)/\d+`)

// blockedVerdictOutsideRE matches a report whose words name a wait outside the
// project nobody in it can bring about: the outside-event vocabulary of the
// nothing-checkable tables (contribute_blocked_tooling.go) plus the
// upstream/release/publish wait its item table carries. Such a wait is looked
// at again at the latest hub.blocked_recheck (hivecommons/hive#29181), so its
// hold carries that recheck; every other unmarked wait is a person's to lift.
var blockedVerdictOutsideRE = regexp.MustCompile(`(?i)\b(?:outside|external|vendor(?:s|ed)?|third[-\s]party|upstream|release[sd]?|publish(?:es|ed|ing)?)\b`)

// blockedReasonRepoRE reads the owner/repository tokens a report's reason
// carries: the relay's managedSiblingRepo scan (bin/contributor-relay.js),
// which reads a reason like "waiting on foo/baz to publish" as naming that
// repository without naming an item in it. A reason that names an item
// (#N) never reaches the check that reads this.
var blockedReasonRepoRE = regexp.MustCompile(`\b([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)\b`)

// reasonNamesManagedSibling reports whether reason names a repository this
// hive manages other than repo itself: the relay's managedSiblingRepo
// (bin/contributor-relay.js), which keeps such a report on its `blocked` path
// because it files (or finds) a follow-up issue in that sibling whose closing
// lifts the block (hivecommons/hive#22573). The hub's relay-path hold must not
// swap that block for a hold: the follow-up's lift would be orphaned, and
// hive-internal work would read as an outside event. The task's own repository
// is not a sibling — no follow-up can be filed in it for the task's own issue.
// Keep in sync with managedSiblingRepo in bin/contributor-relay.js.
func reasonNamesManagedSibling(cfg *config.Config, repo, reason string) bool {
	if cfg == nil {
		return false
	}
	for _, m := range blockedReasonRepoRE.FindAllStringSubmatch(reason, -1) {
		name := strings.TrimSuffix(m[1], ".")
		if cfg.IsManagedRepo(name) && !sameLaneRepo(name, repo) {
			return true
		}
	}
	return false
}

// blockedVerdictWait classifies a blocked report's reason into the wait no
// open item can settle. The report's words are read first and the issue's own
// markers second — the same scan the sweep's move rests on, so what the
// markers settle here and the sweep's move are one answer. The report is the
// newer evidence: a marker an earlier block left behind (the relay posted an
// owner-action marker on every blocked report once) must not decide the kind
// and reason of a new wait, nor defeat the person-wait guard below, so the
// words class first and the markers only name a wait the words leave open.
// lane says which path is asking: a lane worker's person-wait has no relay to
// route it to needs-human (hivecommons/hive#12376), so the hold is its
// recording, while the relay path answers beside the relay's own writes and
// its two tables decide what the hub may hold — a report the relay routed to
// needs-human must not be held beside that label, and one naming a managed
// sibling repository keeps the relay's `blocked` path.
func (s *Server) blockedVerdictWait(ctx context.Context, repo string, number int, reason string, lane bool) (ghpkg.IssueWait, bool) {
	reason = strings.TrimSpace(reason)
	if reason == "" || s.deps == nil || s.deps.GHClient == nil || s.deps.Config == nil || !s.deps.Config.IsManagedRepo(repo) {
		return ghpkg.IssueWait{}, false
	}
	// One of the hive's own automatic steps is not a wait: the sweep takes it
	// itself (hivecommons/hive#27719), from the marker such an ask carries.
	if _, ok := blocker.HiveStepFor(reason); ok {
		return ghpkg.IssueWait{}, false
	}
	// A reason that names an issue or pull request names an open item: a
	// block the verdict-blocker path records, never a hold.
	if blockedReasonNamesTargetRE.MatchString(reason) {
		return ghpkg.IssueWait{}, false
	}
	if lane {
		// A lane worker's person-wait has no relay to route it to
		// needs-human, so the hold is its recording.
		if isPersonBlockedReason(reason) {
			return ghpkg.IssueWait{Kind: ghpkg.BlockedKindOwnerAction, Reason: reason}, true
		}
	} else {
		// The relay path mirrors the relay's own tables, not the hub's broader
		// person table: a report the relay routed to needs-human
		// (relayRoutedToNeedsHuman) must not be held beside that label, and
		// one naming a managed sibling repository keeps the relay's `blocked`
		// — the follow-up the relay files there lifts the block
		// (hivecommons/hive#22573), and a hold would orphan that lift. What
		// the relay holds anyway — owner-settings prose its table does not
		// read as a person's, a person-and-item wait — the hub holds beside
		// the relay's label, so the record is written and the sweep asks
		// nobody during the label-lag window.
		if relayRoutedToNeedsHuman(reason) || reasonNamesManagedSibling(s.deps.Config, repo, reason) {
			return ghpkg.IssueWait{}, false
		}
	}
	if blockedVerdictOutsideRE.MatchString(reason) {
		wait := ghpkg.IssueWait{Kind: ghpkg.BlockedKindOutsideEvent, Reason: reason}
		// The bounded look of hub.blocked_recheck (hivecommons/hive#29181):
		// zero ("off") leaves the wait to a person, exactly as the sweep's
		// move leaves a marker whose recheck it cannot bound.
		if every := s.deps.Config.Hub.EffectiveBlockedRecheck(); every > 0 {
			wait.Recheck = time.Now().Add(every)
		}
		return wait, true
	}
	// The words leave the wait open: the issue's own markers name it — an
	// artifact, a dated recheck or the outside-event marker a worker left on
	// its own comment (hivecommons/hive#26504) — the same scan the sweep's
	// move rests on.
	wait, ok := s.deps.GHClient.ClassifyIssueWait(ctx, repo, number)
	if ok {
		return wait, true
	}
	// A step request on the owner marker is the hive's own step, carried by
	// the marker rather than the words: the blocked sweep takes it
	// (hivecommons/hive#27719), so it is no wait to hold.
	if wait.StepAsk {
		return ghpkg.IssueWait{}, false
	}
	// The catch-all the relay's owner-action marker used to carry: a wait the
	// words name but no marker does. A person lifts it.
	return ghpkg.IssueWait{Kind: ghpkg.BlockedKindOwnerAction, Reason: reason}, true
}

// holdLaneIssueWait holds repo#number for the wait a lane worker's blocked
// report names, at once. It reports false when no holdable wait could be
// classified or the write failed; the caller then keeps today's booking.
func (s *Server) holdLaneIssueWait(repo string, number int, reason string) bool {
	if detail, paused := s.repoWritesPaused(repo); paused {
		s.logger.Info("lane blocked report: wait not held: repository writes paused", "repo", repo, "number", number, "reason", detail)
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), laneWaitHoldTimeout)
	defer cancel()
	wait, ok := s.blockedVerdictWait(ctx, repo, number, reason, true)
	if !ok {
		return false
	}
	held := s.deps.GHClient.HoldIssueOnWait(ctx, repo, number, wait)
	if held {
		s.logger.Info("lane blocked report: issue held for its wait", "repo", repo, "number", number, "kind", wait.Kind)
	}
	return held
}

// recordVerdictBlockedOutcome dispatches a blocked verdict's two recordings
// off the read loop: the blocker its reason names (recordVerdictBlocker,
// hivecommons/hive#15023) and, beside it, the hold for the wait no open item
// can settle (recordVerdictWaitHold, hivecommons/hive#29179, order-of-work
// step 2). Only with no pull request beside the report: that pull request is
// itself what the hive can check (hivecommons/hive#27874), and the beside-PR
// booking owns the report. The ground is the relay's (`!!prURL`): a reported
// pull request that did not verify (one that predates the assignment) still
// keeps the relay's blocked path. Each recording takes its own copy of the
// assign, as the read loop copied it before: the goroutines must not race the
// loop's reuse of the task.
func (h *ContributeWSHub) recordVerdictBlockedOutcome(task *WSTaskAssign, reason string, reportedPR string) {
	if h == nil || task == nil {
		return
	}
	blockerTask := *task
	go h.recordVerdictBlocker(&blockerTask, reason)
	if reportedPR != "" {
		return
	}
	holdTask := *task
	go h.recordVerdictWaitHold(&holdTask, reason)
}

// recordVerdictWaitHold is the relay path's half of the same recording: a
// blocked verdict whose wait no open item can settle is held on the task issue
// at once, beside the booking the verdict already made. Runs detached from the
// read loop; callers `go` it. The lead-item ground is recordVerdictBlocker's
// (hivecommons/hive#15023) and is skipped here, so the two recordings are
// disjoint. A report standing beside a verified pull request is left to the
// beside-PR booking (hivecommons/hive#27874): the pull request is itself what
// the hive can check.
func (h *ContributeWSHub) recordVerdictWaitHold(task *WSTaskAssign, reason string) {
	if h == nil || task == nil || task.Kind != "issue" || task.Repo == "" || task.Number <= 0 || task.ExternalID != "" {
		return
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return
	}
	if _, ok := ghpkg.ParseVerdictBlocker(reason, task.Repo, task.Number); ok {
		return
	}
	if h.server == nil || h.server.deps == nil || h.server.deps.GHClient == nil || h.server.deps.Config == nil ||
		!h.server.deps.Config.IsManagedRepo(task.Repo) {
		return
	}
	if detail, paused := h.server.repoWritesPaused(task.Repo); paused {
		h.logger.Info("[contribute-ws] blocked verdict: wait not held: repository writes paused",
			"repo", task.Repo, "number", task.Number, "reason", detail)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), laneWaitHoldTimeout)
	defer cancel()
	wait, ok := h.server.blockedVerdictWait(ctx, task.Repo, task.Number, reason, false)
	if !ok {
		return
	}
	if !h.server.deps.GHClient.HoldIssueOnWait(ctx, task.Repo, task.Number, wait) {
		return
	}
	h.logger.Info("[contribute-ws] blocked verdict: issue held for its wait",
		"repo", task.Repo, "number", task.Number, "kind", wait.Kind)
	// The booking the verdict made stays; the hold is what parks the item, so
	// the unmoved sweep must not add its needs-human question on top
	// (holdsItsWait).
	h.editNoWorkVerdict(task.identityKey(), func(r *noWorkVerdictRecord) {
		if r.Blocked {
			r.HeldWait = true
		}
	})
}
