package dashboard

// Review progress from worker presence.
//
// The Review track used to read "in progress" only when the hub's own
// review-dispatch ledger held a pending entry whose agent the tracker could
// match against StatusPayload.Agents (trackerAssignedWorker). A reviewer farm
// steered per-PR out of band — each worker pod holds its own queue file — never
// appears in that ledger or in the agents list, so a PR a pod was actively
// reviewing read "Review queued · unassigned" with nobody visibly on it while
// the farm reported the PR as its working item. The operator could not tell
// progress from a stall (the HAM complaint this file answers).
//
// The live signal already exists: POST/GET /api/contribute/worker-presence
// stores heartbeat rows, and ContributeWSHub.ClankerAgents renders them with
// their reported items ({repo, number, kind, state}), role, login, instance,
// since and expiresAt. The tracker builds from the cached status snapshot,
// which carries no Clanker rows (they are stamped on served copies only), so
// encodeStageTracker stamps them on a copy for the build. That keeps this a
// read of the same joined structure the other tracker joins use: no second
// HTTP call, no new registry and no second source of truth.
//
// A presence row is a TTL lease, never authority: an expired heartbeat is not
// evidence of anything and never reads as in-progress. The state this file
// produces is display-only and only replaces a track that says nothing (or
// that the ledger itself calls queued). A ledger entry with a dispatched
// reviewer keeps its own words.

import (
	"fmt"
	"strings"
	"time"
)

const (
	// trackerReviewPresenceRole is the Clanker role a review worker
	// announces itself under. Only these rows can say a review is working.
	trackerReviewPresenceRole = "reviewer"
	// trackerReviewPresenceKind / State are the item words a review worker
	// reports while it is holding a PR: kind "review", state "working".
	trackerReviewPresenceKind         = "review"
	trackerReviewPresenceStateWorking = "working"
	// trackerReviewQueueAgeWarnAfter is how long a review may sit queued with
	// nobody on it before its caption names the queue age. Below it a short
	// wait is ordinary scheduling churn; above it the row is evidence of a
	// queue that is not draining, which the operator must be able to see.
	trackerReviewQueueAgeWarnAfter = 20 * time.Minute
	// trackerReviewPresenceSource is the Review track's evidence word for a
	// state read from a worker heartbeat rather than the dispatch ledger.
	trackerReviewPresenceSource = "worker-presence"
)

// stageTrackerStatusWithPresence returns status with the live Clanker rows
// (relay runs plus heartbeat-only presence workers) stamped on a copy. The
// tracker builds from the cached status snapshot, which never carries them —
// statusForDashboard stamps served copies only — so the Review track would
// otherwise have no presence to read. The caller's snapshot is not mutated:
// it is shared with every status reader.
func stageTrackerStatusWithPresence(s *Server, status *StatusPayload, now time.Time) *StatusPayload {
	if s == nil || status == nil {
		return status
	}
	rows := s.contributeHub.ClankerAgents(now)
	if len(rows) == 0 {
		return status
	}
	cp := *status
	cp.ClankerAgents = rows
	return &cp
}

// trackerPresenceReviewWorker returns the live external reviewer worker that
// reports this PR as a working review item, or nil. Transport must be
// "external": a relay row's liveness is its socket, and its work is already
// visible through the dispatch ledger. ExpiresAt must parse and be in the
// future — a lapsed heartbeat is a dead worker, not an in-progress review.
func trackerPresenceReviewWorker(status *StatusPayload, repo string, number int, now time.Time) *FrontendClankerAgent {
	if status == nil || number <= 0 || repo == "" {
		return nil
	}
	qualify := stageTrackerRepoQualifier(status)
	for i := range status.ClankerAgents {
		worker := &status.ClankerAgents[i]
		if worker.Transport != ClankerTransportExternal ||
			!strings.EqualFold(strings.TrimSpace(worker.Role), trackerReviewPresenceRole) {
			continue
		}
		expires, err := time.Parse(time.RFC3339, strings.TrimSpace(worker.ExpiresAt))
		if err != nil || !expires.After(now) {
			continue
		}
		for _, item := range worker.Items {
			if item.Number != number ||
				!strings.EqualFold(qualify(strings.TrimSpace(item.Repo)), repo) ||
				!strings.EqualFold(strings.TrimSpace(item.Kind), trackerReviewPresenceKind) ||
				!strings.EqualFold(strings.TrimSpace(item.State), trackerReviewPresenceStateWorking) {
				continue
			}
			return worker
		}
	}
	return nil
}

// stageTrackerReviewPresenceState fills the Review track from live worker
// presence when the dispatch ledger has nothing to say about the head: either
// it has no entry at all, or its entry leaves the row queued (an unassigned
// pending review, or a wait record with no reviewer). A ledger entry that
// names a dispatched reviewer (assigned / reviewing / adjudicating) is left
// exactly as it is. It reports whether it changed the track.
//
// The caption carries the two things that separate progress from a stall: how
// long this worker has had the PR (from its presence row's since) and how many
// perspectives have posted a verdict for this head. The done/total counts are
// the caller's (stageTrackerCountPerspectives runs before this), so they are
// omitted rather than invented when unknown.
func stageTrackerReviewPresenceState(out *StageTrackerActivity, status *StatusPayload, repo string, number int, now time.Time) bool {
	if out == nil || (out.State != "unknown" && out.State != "unassigned") {
		return false
	}
	worker := trackerPresenceReviewWorker(status, repo, number, now)
	if worker == nil {
		return false
	}
	actor := strings.TrimSpace(worker.Login)
	if actor == "" {
		actor = strings.TrimSpace(worker.Instance)
	}
	since := now
	if at, err := time.Parse(time.RFC3339, strings.TrimSpace(worker.Since)); err == nil && !at.After(now) {
		since = at
	}
	heldFor := now.Sub(since)
	// Under a minute there is no elapsed worth printing; the row still reads
	// in-progress on the heartbeat alone.
	elapsed := ""
	if heldFor >= time.Minute {
		elapsed = stageTrackerShortAge(&since, now)
	}

	out.State = "reviewing"
	out.Caption = "Review in progress"
	if elapsed != "" {
		out.Caption += " · " + elapsed
	}
	if out.PerspectivesTotal > 0 {
		out.Caption += fmt.Sprintf(" · %d/%d perspectives", out.PerspectivesDone, out.PerspectivesTotal)
	}
	out.Detail = "A live reviewer worker reports this PR as its working review"
	if actor != "" {
		out.Detail += " (" + actor + ")"
	}
	if elapsed != "" {
		out.Detail += " and has held it for " + elapsed + ";"
	} else {
		out.Detail += " and picked it up just now;"
	}
	if out.PerspectivesTotal > 0 {
		out.Detail += fmt.Sprintf(" %d of %s have posted a verdict for this commit, so the review is not stalled.",
			out.PerspectivesDone, plural(out.PerspectivesTotal, "perspective"))
	} else {
		out.Detail += " the review is not stalled."
	}
	out.Actor = actor
	out.Source = trackerReviewPresenceSource
	out.Since = &since
	out.ObservedAt = &now
	// The queue's own blocker (no free reviewer, no parallel slot) is
	// contradicted by a worker holding the PR: leave it off the row.
	out.Blocker = ""
	out.Elapsed = elapsed
	out.Active = true
	return true
}

// stageTrackerReviewQueueAge appends how long a review has been queued to a
// row that is genuinely waiting with nobody on it. Only an unassigned track
// with a known wait start ages; a fresh wait and every other state are left
// alone. The age goes in the caption and in Elapsed, which is what the board
// chip prints, so a queue that is not draining reads as waiting rather than
// merely queued.
func stageTrackerReviewQueueAge(out *StageTrackerActivity, now time.Time) {
	if out == nil || out.State != "unassigned" || out.Since == nil {
		return
	}
	if now.Sub(*out.Since) < trackerReviewQueueAgeWarnAfter {
		return
	}
	age := stageTrackerShortAge(out.Since, now)
	if age == "" {
		return
	}
	out.Caption += " · " + age
	out.Elapsed = age
}
