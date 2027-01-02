package dashboard

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/agentaudit"
	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// The no-evidence bound on a claim kept alive by presence alone
// (hivecommons/hive#26491).
//
// Every other release rule for a contributor claim asks whether the holder is
// THERE: the disconnect release tears the connection down, the liveness reaper
// (claims_reaper.go) releases a claim whose holder is absent or connected but
// not working the item, and the rework call (claims_rework.go) releases a
// holder that ignores a rework offer. None of them asks the question the
// 20-hour claim on an alert issue exposed: the holder IS there, its current
// task IS the item, and the lease keeps renewing on task_progress — while
// nothing on the item shows work. No branch, no pull request, no comment; the
// claim's expiry kept moving forward for hours and every other producer stayed
// off the issue.
//
// This file is that bound. A KindContributor claim whose holder's own
// connection is working the item is released once it has outlived
// governor.claims.no_evidence_release_s (default 30m; negative turns the rule
// off) with no sign of work on the item inside that window — or, for an item
// whose assigned task wears a large size label (size/l, size/xl, size/xxl),
// governor.claims.no_evidence_release_large_s, which follows the plain window
// while unset (hivecommons/hive#29473):
//
//   - the claim carries pull-request evidence (PRStarted, or a PR hold), or
//   - the duplicate-PR ledger records an OPEN pull request by the holder that
//     covers the issue (the same read releaseClaimForLeaseRevision and the
//     rework rule make; no forge call), or
//   - the issue timeline shows a comment, commit or pull request by the holder
//     inside the window (hivecommons/hive#26654), or
//   - the holder pushed, inside the window, a branch whose name carries the
//     issue's number (hivecommons/hive#27695).
//
// The clock runs from the claim's ClaimedAt, which a renewal does not move, so
// progress pings cannot reset it — that is the point: pinging is presence, not
// progress. A comment or commit restarts the window; a pull request lifts the
// rule for good (PRStarted never clears, and an open covering PR converts the
// claim to a PR-held hold on release anyway).
//
// What the release does, mirroring the wedged-task backstop
// (reclaimExpiredLeases) rather than the reaper, because the relay is live and
// its task must not outlive the claim:
//
//   - the task slot is cleared and the assignment generation bumped, so the
//     worker is fenced off the item even if it never hears the revoke;
//   - the server-issued lease is revoked, so a later task_progress cannot
//     re-adopt the task (C4);
//   - the claim is released through releaseClaimForLeaseRevision with the
//     observed revision, so a renewal that landed meanwhile wins, and the
//     OnReleased hook posts the forge release marker, removes the claim labels
//     and emits the ClaimReleased stage fact exactly once;
//   - the short release cooldown (bookReleaseCooldownKey — let go, not
//     failed) closes the double-assign window, and the reclaim cooldown
//     (bookReclaimCooldownAt) keeps THIS holder off the item for
//     reclaim_cooldown_s, which is the "cooled down for that worker" half of
//     the rule; other contributors may take it at once;
//   - the relay is told with task_revoke and re-readies for other work.
//
// Deliberately out of scope: a paused or parked task (the pause and park
// clocks hold those to the hive's maximum hold and release them there), a
// PR-held claim (the PR sweep owns it), and a holder whose connection is
// not working the item (the liveness reaper owns that case). A hive agent's
// claim has the same window under a rule of its own (releaseQuietAgentClaim),
// and so has a person's (releaseQuietPersonClaim, claims_person_quiet.go).

// claimReleaseReasonNoEvidence is the ledger release reason recorded when the
// no-evidence window runs out. It is not an expiry, so OnReleased posts the
// release marker that ends the forge-visible 🔒 until=, and it is not a
// completion verdict, so completionKeepsClaim does not keep the claim.
const claimReleaseReasonNoEvidence = "claim held past the no-evidence window with no sign of work on the item"

// claimNoEvidenceWindow is governor.claims.no_evidence_release_s with its
// default, read per tick so a config change applies without a restart. Zero
// means the rule is off.
func (h *ContributeWSHub) claimNoEvidenceWindow() time.Duration {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.Config == nil {
		return config.DefaultClaimNoEvidenceRelease
	}
	return h.server.deps.Config.Governor.Claims.EffectiveNoEvidenceRelease()
}

// claimLargeSizes are the size classes whose items count as large for the
// no-evidence window's per-size override: work that legitimately runs long
// heads-down before its first visible output (hivecommons/hive#29473).
var claimLargeSizes = map[string]bool{"l": true, "xl": true, "xxl": true}

// claimSizeLabelPrefix is the prefix the size classes wear on an item.
const claimSizeLabelPrefix = "size/"

// claimLabelsReadLarge reports whether an item's labels mark it size/l,
// size/xl or size/xxl.
func claimLabelsReadLarge(labels []string) bool {
	for _, raw := range labels {
		if size, ok := strings.CutPrefix(strings.ToLower(strings.TrimSpace(raw)), claimSizeLabelPrefix); ok && claimLargeSizes[size] {
			return true
		}
	}
	return false
}

// claimNoEvidenceLargeWindow is governor.claims.no_evidence_release_large_s,
// which follows no_evidence_release_s while unset, read per tick the same
// way. Zero means the rule is off — the plain window's off gates this one
// too, so a large override set while no_evidence_release_s is off promises
// nothing on the row.
func (h *ContributeWSHub) claimNoEvidenceLargeWindow() time.Duration {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.Config == nil {
		return config.DefaultClaimNoEvidenceRelease
	}
	return h.server.deps.Config.Governor.Claims.EffectiveNoEvidenceReleaseLarge()
}

// claimNoEvidenceWindowFor is the no-evidence window for one item, from the
// labels its assigned task carried at dispatch: an item marked size/l,
// size/xl or size/xxl may hold its claim longer before the first sign of
// work (governor.claims.no_evidence_release_large_s, following
// no_evidence_release_s while unset), because epic- and chain-link-scale
// work runs long heads-down (hivecommons/hive#28663 was taken back at
// exactly the default 30m while its session was actively writing). The row
// (stage_tracker_claim_progress.go) reads the same labels off the same task,
// so the caption it renders and the release this rule makes cannot disagree.
func (h *ContributeWSHub) claimNoEvidenceWindowFor(labels []string) time.Duration {
	if !claimLabelsReadLarge(labels) {
		return h.claimNoEvidenceWindow()
	}
	return h.claimNoEvidenceLargeWindow()
}

// claimTaskLabels is what the holder's assigned task knew about the item:
// its labels as of dispatch. Every target is the same holder working the
// same item (connectionsWorkingClaimItem keeps only connections whose
// current task is this claim's item), so the first target's task speaks for
// the item — its labels are a dispatch-time snapshot of the same issue's
// labels whichever target is read.
func claimTaskLabels(targets []evidencelessTarget) []string {
	if len(targets) == 0 {
		return nil
	}
	return targets[0].task.Labels
}

// claimQuietAfterFor is how long a worker's claim may show nothing before its
// row says "quiet" (governor.claims.quiet_after_fraction of the window it is
// measured against), so a claim on an item with its own window (a large one)
// goes quiet on the same fraction of it.
func (h *ContributeWSHub) claimQuietAfterFor(window time.Duration) time.Duration {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.Config == nil {
		return config.ClaimsConfig{}.QuietAfterFractionOf(window)
	}
	return h.server.deps.Config.Governor.Claims.QuietAfterFractionOf(window)
}

// claimEvidenceRetry is how long a claim is kept after the forge could not be
// asked about it: unknown is not a verdict.
const claimEvidenceRetry = 5 * time.Minute

// recentWorkSign reports whether the holder commented on the issue, referenced
// it from a commit, opened a pull request for it, pushed to the draft that
// covers it (draftCommitAt) or pushed a branch named for it (branchPushAt)
// within window. The last
// sign found is remembered, so the forge is asked again only once that sign
// has aged out of the window. A failed read keeps the claim by memoizing a
// synthetic timestamp rather than a sign of work — now plus
// claimEvidenceRetry minus the window, a value that can lie in the future —
// chosen so the claim is kept for exactly claimEvidenceRetry and the next
// read's since lands where no sign still inside the window can have been
// skipped, whatever the window is. With no client there is nothing to ask and
// only the local evidence counts.
func (h *ContributeWSHub) recentWorkSign(c claims.Claim, now time.Time, window time.Duration) bool {
	read := h.itemActivity
	if read == nil {
		if h.server == nil || h.server.deps == nil || h.server.deps.GHClient == nil {
			return false
		}
		read = h.server.deps.GHClient.IssueTimelineSince
	}
	key := workSignKey(c)
	h.workSignsMu.Lock()
	last, known := h.workSigns[key]
	h.workSignsMu.Unlock()
	if !known {
		last = c.ClaimedAt
	} else if now.Sub(last) < window {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), claimEvidenceReadTimeout)
	defer cancel()
	events, err := read(ctx, c.Repo, c.Issue, last)
	if err != nil {
		h.logger.Warn("[claims] could not read the issue for a sign of work, keeping the claim", "issue", c.Key(), "holder", c.Holder, "error", err)
		h.rememberWorkSign(key, now.Add(claimEvidenceRetry-window))
		return true
	}
	for _, e := range events {
		if !h.workSignBy(c, e) {
			continue
		}
		h.rememberWorkSeen(key, e.At, claimSignKindOf(e.Event))
		if e.At.After(last) {
			last = e.At
		}
	}
	if now.Sub(last) >= window {
		pushed, err := h.draftCommitAt(ctx, c)
		if err != nil {
			h.logger.Warn("[claims] could not read the draft's newest commit, keeping the claim", "issue", c.Key(), "holder", c.Holder, "error", err)
			h.rememberWorkSign(key, now.Add(claimEvidenceRetry-window))
			return true
		}
		if pushed.After(now) {
			pushed = now // a worker's clock may run ahead
		}
		h.rememberWorkSeen(key, pushed, claimSignPush)
		if pushed.After(last) {
			last = pushed
		}
	}
	if now.Sub(last) >= window {
		pushed, err := h.branchPushAt(ctx, c, now.Add(-window))
		if err != nil {
			h.logger.Warn("[claims] could not read the holder's pushes, keeping the claim", "issue", c.Key(), "holder", c.Holder, "error", err)
			h.rememberWorkSign(key, now.Add(claimEvidenceRetry-window))
			return true
		}
		if pushed.After(now) {
			pushed = now
		}
		h.rememberWorkSeen(key, pushed, claimSignPush)
		if pushed.After(last) {
			last = pushed
		}
	}
	h.rememberWorkSign(key, last)
	return now.Sub(last) < window
}

// claimEvidenceReadTimeout bounds one timeline read from the cleanup tick.
const claimEvidenceReadTimeout = 15 * time.Second

func isWorkSign(e ghpkg.IssueEvent, holder string) bool {
	if !strings.EqualFold(e.Actor, holder) {
		return false
	}
	switch e.Event {
	case "commented", "referenced":
		return true
	case "cross-referenced":
		return e.SourcePR > 0
	}
	return false
}

// workSignKey names one holder's one claim on one issue.
func workSignKey(c claims.Claim) string {
	return c.Key() + "|" + c.HolderID + "|" + c.ClaimedAt.UTC().Format(time.RFC3339Nano)
}

func (h *ContributeWSHub) rememberWorkSign(key string, at time.Time) {
	h.workSignsMu.Lock()
	defer h.workSignsMu.Unlock()
	if h.workSigns == nil {
		h.workSigns = map[string]time.Time{}
	}
	h.workSigns[key] = at
}

// pruneWorkSigns forgets claims nobody holds any more.
func (h *ContributeWSHub) pruneWorkSigns(live []claims.Claim) {
	keep := make(map[string]bool, len(live))
	for _, c := range live {
		keep[workSignKey(c)] = true
	}
	h.workSignsMu.Lock()
	defer h.workSignsMu.Unlock()
	for key := range h.workSigns {
		if !keep[key] {
			delete(h.workSigns, key)
		}
	}
	for key := range h.workSeen {
		if !keep[key] {
			delete(h.workSeen, key)
		}
	}
	for key := range h.workLooked {
		if !keep[key] {
			delete(h.workLooked, key)
		}
	}
	for key := range h.workPRBehind {
		if !keep[key] {
			delete(h.workPRBehind, key)
		}
	}
}

// claimWorkEvidence reports whether the claim carries a sign of work on its
// item that the hub can read without a forge call: pull-request evidence
// recorded on the claim itself (an agent start marker naming a branch or pull
// request, or a PR hold), an open pull request by the holder that the
// duplicate-PR ledger records as covering the issue, or — with targets — the
// task-lent pull request of the assigned task (coveringTaskLentPR). A branch
// pushed moments ago or a comment posted with the relay's own scoped token
// are forge-side and reach this ledger only as the pull request does; the
// window (no_evidence_release_s, 30 minutes by default) is deliberately wider
// than that gap so "pushed" and "visible here" cannot release a working
// holder's claim.
func (h *ContributeWSHub) claimWorkEvidence(c claims.Claim) bool {
	return h.claimWorkEvidenceFor(c, nil)
}

// claimWorkEvidenceFor is claimWorkEvidence with the claim holder's live
// connections working the item, so the task-lent PR join can attribute a
// bot-authored pull request to the claim through its assigned task. Callers
// without targets (a person's or an agent's claim — no relay task behind
// them) get the plain evidence read.
func (h *ContributeWSHub) claimWorkEvidenceFor(c claims.Claim, targets []evidencelessTarget) bool {
	if c.PRStarted || c.PRNumber > 0 {
		return true
	}
	if _, covered := h.coveringPRByHolder(c); covered {
		return true
	}
	if _, lent := h.coveringTaskLentPR(c, targets); lent {
		return true
	}
	return false
}

// coveringTaskLentPR reports the open pull request that covers the claim's
// item and was opened under the hive's own login with a task-lent credential
// while the claim's holder was working the item through an assigned task
// (hivecommons/hive#29473). A relay session pushes with the token the hub
// minted, so GitHub names the hive's bot as the PR's author and
// coveringPRByHolder — which matches the holder's login — cannot see the
// holder's own completed work. The join is the assignment: only a claim whose
// holder holds a live task on the item adopts the pull request, and only one
// whose evidence (the PR's open instant, falling back to when the ledger
// first saw it) postdates the claim was taken, so an older bot PR is never
// credited to this claim. PRs the hive's own client opened for its agents are
// excluded the same way the completion path excludes them
// (acceptRelayAppTokenPR), so a hive lane's PR is never credited to a
// contributor.
func (h *ContributeWSHub) coveringTaskLentPR(c claims.Claim, targets []evidencelessTarget) (ghpkg.IssueClaim, bool) {
	if len(targets) == 0 || c.HolderID == "" {
		return ghpkg.IssueClaim{}, false
	}
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.GHClient == nil {
		return ghpkg.IssueClaim{}, false
	}
	name := c.Repo
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	pr, ok := h.issueClaimedByOpenPR(c.Repo, name, c.Issue)
	if !ok || !pr.CoversOpenIssue() {
		return ghpkg.IssueClaim{}, false
	}
	if !h.server.deps.GHClient.IsHiveAuthorLogin(strings.TrimSpace(pr.PRAuthor)) {
		return ghpkg.IssueClaim{}, false
	}
	if at := pr.EvidenceAt(); at.IsZero() || at.Before(c.ClaimedAt) {
		return ghpkg.IssueClaim{}, false
	}
	if ref, err := ghpkg.ParsePRURL(pr.PRURL); err == nil && h.server.deps.GHClient.RelayOpenedPR(ref.FullName(), ref.Number) {
		return ghpkg.IssueClaim{}, false
	}
	return pr, true
}

// evidencelessTarget is one connection whose task slot the no-evidence release
// clears: the claim holder's own live connection, working the claim's item.
type evidencelessTarget struct {
	conn *ContributorConnection
	task WSTaskAssign
}

// connectionsWorkingClaimItem returns the claim holder's own live connections
// whose current task is the claim's item, with each task's pause and park
// state already judged: a task paused in the slot or parked out of it is
// reported as parked=true, because those holds run on their own clocks (the
// pause maximum, sweepPausedTasks) and this rule must not cut them short.
func (h *ContributeWSHub) connectionsWorkingClaimItem(c claims.Claim, now time.Time) (targets []evidencelessTarget, parked bool) {
	if h == nil || c.HolderID == "" {
		return nil, false
	}
	key := c.Key()
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, conn := range h.connections {
		if conn == nil || conn.profile == nil || identityOf(conn) != c.HolderID {
			continue
		}
		conn.mu.Lock()
		fresh := conn.lastPong.IsZero() || !now.After(conn.lastPong.Add(wsHeartbeatTimeout))
		if fresh && conn.currentTask != nil && conn.currentTask.identityKey() == key {
			if conn.pausedLocked() {
				conn.mu.Unlock()
				return nil, true
			}
			targets = append(targets, evidencelessTarget{conn: conn, task: *conn.currentTask})
		}
		for _, slot := range conn.parked {
			if slot != nil && slot.task.identityKey() == key {
				conn.mu.Unlock()
				return nil, true
			}
		}
		conn.mu.Unlock()
	}
	return targets, false
}

// releaseEvidencelessClaims releases a contributor claim that its holder's
// presence has kept alive past the no-evidence window with no sign of work on
// the item, and a hive agent's claim (releaseQuietAgentClaim) and a person's
// (releaseQuietPersonClaim) past the same window, and returns how many it released. Safe to call every cleanup tick:
// a claim inside the window, with evidence, paused or parked, or whose holder
// is not working the item is skipped, and the release only ever drops the
// exact claim revision that was observed.
func (h *ContributeWSHub) releaseEvidencelessClaims(now time.Time) int {
	if h == nil {
		return 0
	}
	window := h.claimNoEvidenceWindow()
	ledger := h.claimsLedger()
	if window <= 0 {
		// Off: switching the rule on again later is a new start for the
		// person's claims held then (claims.Ledger.PersonRuleStart).
		ledger.ClearPersonRuleStart()
		return 0
	}
	if ledger == nil {
		return 0
	}
	released := 0
	held := ledger.List()
	h.pruneWorkSigns(append(slices.Clone(held), h.laneIssueClaims()...))
	h.pruneWorkQuestions(held, now)
	for _, c := range held {
		if c.Kind == claims.KindAgent && h.releaseQuietAgentClaim(ledger, c, window, now) {
			released++
			continue
		}
		if c.Kind == claims.KindHuman && h.releaseQuietPersonClaim(ledger, c, window, now) {
			released++
			continue
		}
		if c.Kind != claims.KindContributor || c.HolderID == "" || c.PRNumber != 0 {
			continue
		}
		// For the row only: it releases nothing (stage_tracker_claim_progress.go).
		h.lookForWorkSign(c, now)
		// Only a claim its holder is demonstrably on falls under this rule:
		// the absent and connected-idle cases belong to the liveness reaper.
		targets, parked := h.connectionsWorkingClaimItem(c, now)
		if parked || len(targets) == 0 {
			continue
		}
		// The item's own window: a task marked size/l, size/xl or size/xxl
		// runs on no_evidence_release_large_s when the operator set one,
		// because such work legitimately goes longer heads-down before its
		// first visible output.
		itemWindow := h.claimNoEvidenceWindowFor(claimTaskLabels(targets))
		// The clock runs from ClaimedAt, which a renewal does not move, so a
		// claim kept alive by pings cannot reset it. A claim younger than the
		// window is a working holder's ordinary quiet stretch.
		if now.Sub(c.ClaimedAt) < itemWindow {
			continue
		}
		if h.claimWorkEvidenceFor(c, targets) || h.recentWorkSign(c, now, itemWindow) || h.recentTaskSessionActivity(c, now, itemWindow) {
			h.forgetWorkQuestion(c)
			continue
		}
		// Ask the worker before taking its task away (work_question.go).
		if h.keepForWorkAnswer(c, targets, itemWindow, now) {
			continue
		}
		// Re-check the exact revision immediately before releasing: a renewal
		// or takeover that landed since List() must win, exactly as in the
		// liveness reaper. The release below re-checks under the ledger's own
		// lock and reports 0 when the revision moved, so the task slot is
		// only ever cleared for a claim that was actually released.
		current, ok := ledger.LookupKey(c.Key())
		if !ok || current != c {
			continue
		}
		key := c.Key()
		// The claim goes first, with the observed revision and this rule's
		// reason: revokeLease below also releases the claim of the lease it
		// drops, and by then there is nothing left to release under the
		// generic lease reason.
		h.clearLeaseClaimsForKey(c.HolderID, key)
		if h.releaseClaimForLeaseRevision(c.HolderID, key, claimReleaseReasonNoEvidence, &c) == 0 {
			continue
		}
		h.keepWorkNote(c, now)
		// "Let go, not failed": the short release cooldown closes the
		// double-assign window without advancing the issue's failure count,
		// and the reclaim cooldown keeps this holder off the item while every
		// other contributor may take it at once.
		h.bookReleaseCooldownKey(key)
		// In the simple workflow this counts the turn instead.
		h.bookReclaimCooldownAt(c.HolderID, key, now)
		for _, tgt := range targets {
			// Clear the task slot and bump the assignment generation under
			// the connection lock, so the worker is fenced off the item even
			// if it never hears the revoke below.
			tgt.conn.mu.Lock()
			if tgt.conn.currentTask != nil && tgt.conn.currentTask.TaskID == tgt.task.TaskID {
				tgt.conn.currentTask = nil
				tgt.conn.currentPrompt = ""
				tgt.conn.currentLabels = nil
				tgt.conn.tokenMintedAt = time.Time{}
				tgt.conn.pendingToken = ""
				tgt.conn.credentialDelivered = false
				tgt.conn.currentTaskGen = h.nextTaskGen()
				tgt.conn.lastLeaseRenew = time.Time{}
			}
			tgt.conn.mu.Unlock()
			h.revokeLease(c.HolderID, tgt.task.TaskID)
			username := ""
			if tgt.conn.profile != nil {
				username = tgt.conn.profile.GitHubUsername
			}
			h.logger.Info("[claims] no-evidence claim released: the holder's task is revoked and the item cooled down for that worker",
				"issue", key, "holder", c.Holder, "holder_id", c.HolderID,
				"task", tgt.task.TaskID, "claimed_for", now.Sub(c.ClaimedAt).String(), "window", itemWindow.String())
			h.recordTaskDecision(username, decisionNoEvidenceRelease, &tgt.task,
				"claim held "+now.Sub(c.ClaimedAt).String()+" with no sign of work on the item; task released and the item cooled down for this contributor")
			h.addActivity(username, "released: no sign of work on the item", tgt.conn.role, tgt.conn.cliBackend, tgt.conn.model, tgt.conn.reasoningEffort, tgt.conn.reasoningEffortSource, tgt.task.TaskID, tgt.conn.modelSourceInfo())
			h.auditRelay(tgt.conn, agentaudit.AuditRelayTaskRevoked, &tgt.task, "reason", auditRelayText(claimReleaseReasonNoEvidence))
			if tgt.conn.ws != nil {
				_ = tgt.conn.send(WSMessage{
					Type:   "task_revoke",
					Seq:    h.nextSeq(),
					TaskID: tgt.task.TaskID,
					Reason: claimReleaseReasonNoEvidence,
				})
			}
		}
		released++
	}
	return released
}
