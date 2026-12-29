package dashboard

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Lane rework for idle relays (hivecommons/hive#26249).
//
// Measured live (2026-12-22): 22 scanner relays were connected and 14 of them
// idle, answered no_matching_work every few seconds, while
// GET /api/contribute/role-work?role=scanner listed 53 unclaimed
// rework_author_owned rows. A relay is handed work from two places only: the
// actionable issues of the status snapshot (selectTaskPass) and the fix queue
// (selectFixTask). The lane's rework rows are by construction the returned
// PRs that are NOT in the fix queue (authorOwnedReworkLaneItems skips every
// key the queue holds), so they were visible to a lane worker polling the
// REST endpoint and invisible to every relay.
//
// This file is the missing third source. When selection found neither a queued
// fix nor an admissible issue, the relay is offered the rework rows its role's
// lane lists, in the lane's own order. A row it may take is put in the fix
// queue and handed out by the ordinary boundary dispatch, so nothing about
// delivery is new:
//
//   - one PR, one fixer: the dispatch is booked under fixerExclusionMu
//     (bookFixDispatch), which refuses a PR a lane worker claimed, and a lane
//     claim refuses a PR a relay holds (lockLaneFixClaim). A relay and a lane
//     worker, of one login or of two, cannot both be given the PR;
//   - what the lane offers is decided by the lane's own verdict, re-read at
//     hand-out time (claimInAuthorOwnedReworkLane): owner-authored PRs only,
//     a pushable head, not held, not settling, not judged to need no work;
//   - who may deliver the fix is decided by takeableFixes: the relay's
//     contributor can push the PR's branch with their own login, or the hive
//     lends the task a push key where hub.contribute_fix_lent_push allows it.
//     No other credential exists and none is added here.
//
// Another contributor's relay may take the rework too (the PR's author keeps
// no monopoly on it) unless contribute.rework_takeover is off. The author's
// own relays get first refusal: while one of them is online, a row returned
// less than contribute.rework_author_first_window ago is kept for them.
//
// Pacing is the stage record's ReworkRequeue, shared with the lost-delivery
// requeue (contribute_fix_recover.go): one head is handed out no more often
// than contribute.rework_requeue_interval and no more than
// contribute.relay_rework_max_handouts times in all.

// Filter names a refused `ready` carries for PR rework, beside the issue
// filters (task_unavailable.filtered). Each counts lane rework rows this relay
// was not handed, by the first rule that held the row back.
const (
	// filterReworkClaimed: a lane worker or another relay is fixing the PR.
	filterReworkClaimed = "rework_claimed"
	// filterReworkOutOfScope: the relay's acknowledged repository scope
	// excludes the PR's repository.
	filterReworkOutOfScope = "rework_repo_out_of_scope"
	// filterReworkDisabledRepo: the repository is in hub.disabled_repos.
	filterReworkDisabledRepo = "rework_disabled_repo"
	// filterReworkOperatorHold: the operator parked the PR
	// (hub.contribute_queue_hold).
	filterReworkOperatorHold = "rework_operator_hold"
	// filterReworkOtherAuthor: contribute.rework_takeover is off and the PR is
	// another contributor's.
	filterReworkOtherAuthor = "rework_other_author"
	// filterReworkAuthorFirst: the author's own relay is online and still has
	// first refusal (contribute.rework_author_first_window).
	filterReworkAuthorFirst = "rework_author_first"
	// filterReworkCooldown: this head was handed out less than
	// contribute.rework_requeue_interval ago.
	filterReworkCooldown = "rework_cooldown"
	// filterReworkHandoutsSpent: this head has had
	// contribute.relay_rework_max_handouts hand-outs.
	filterReworkHandoutsSpent = "rework_handouts_spent"
	// filterReworkNoRecord: the hive has no stage record to describe the ask.
	filterReworkNoRecord = "rework_no_stage_record"
	// filterReworkCannotPush: the relay's contributor cannot push the PR's
	// branch and the hive does not lend this relay a key for it, or the
	// relay is push-held from it. Also names a lane row or claim withheld
	// from a login that reported it cannot push the head.
	filterReworkCannotPush = "rework_cannot_push"
	// filterReworkNoLongerOffered: the lane withdrew the row since it was
	// listed (held, settling, owner working, judged to need no work).
	filterReworkNoLongerOffered = "rework_no_longer_offered"
	// filterReworkNotChecked: push access for the row was not read on this
	// `ready` (laneReworkMaxAccessReads), or the `ready` had already queued
	// laneReworkMaxHandouts rows; the next one looks again.
	filterReworkNotChecked = "rework_not_checked_yet"
	// filterReworkResidentFixer: the hive's resident fixer is working the PR
	// (a delivered fix kick on its current head, inside
	// the pending-fix TTL).
	filterReworkResidentFixer = "rework_resident_fixer"
	// filterReworkQueuedCannotPush: fixes waiting in the fix queue that this
	// relay may not take.
	filterReworkQueuedCannotPush = "rework_queued_cannot_push"
)

const (
	// laneReworkSnapshotWait bounds how long one `ready` waits for the role's
	// shared lane snapshot. A snapshot that is not there in time means no
	// lane rework on this `ready`; the relay asks again.
	laneReworkSnapshotWait = 2 * time.Second
	// laneReworkMaxAccessReads bounds the push-access reads one `ready` may
	// start for rows the access cache does not know yet. Cached answers cost
	// nothing and are not counted.
	laneReworkMaxAccessReads = 4
	// laneReworkMaxHandouts bounds how many rows one `ready` may put in the
	// fix queue when the dispatch that follows hands out nothing.
	laneReworkMaxHandouts = 2
	// laneReworkDropWait is how long a row waits after the fix queue dropped
	// its hand-out. The lane can list such a row until its stage record is
	// refreshed; without a wait it would take every relay's hand-outs from
	// the rows behind it.
	laneReworkDropWait = 2 * time.Minute
)

// relayLaneReworkEnabled resolves contribute.relay_lane_rework (default on).
// A hub with no config has no lane to read.
func (h *ContributeWSHub) relayLaneReworkEnabled() bool {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.Config == nil {
		return false
	}
	return h.server.deps.Config.Contribute.RelayLaneReworkEnabled()
}

// laneReworkAnswer reports whether a selection result is "nothing for this
// relay right now": the only answers lane rework may replace. A policy
// refusal (role, tier, rate, quota, failure streak, scope) is never answered
// with work.
func laneReworkAnswer(result *WSMessage) bool {
	return result != nil && result.Type == "task_unavailable" &&
		(result.Reason == taskUnavailableNoMatchingWork || result.Reason == taskUnavailableQueueEmpty)
}

// withLaneRework is the last step of selectTask: an idle relay is handed lane
// rework before it is told there is no work, and when it still gets none the
// answer names the rework that was filtered out.
func (h *ContributeWSHub) withLaneRework(c *ContributorConnection, result *WSMessage) *WSMessage {
	if !laneReworkAnswer(result) {
		return result
	}
	msg, filtered := h.selectLaneReworkTask(c, time.Now())
	if msg != nil {
		return msg
	}
	if len(filtered) == 0 {
		return result
	}
	if result.Filtered == nil {
		result.Filtered = map[string]int{}
	}
	for name, n := range filtered {
		result.Filtered[name] += n
	}
	// queue_empty says there is nothing listed at all, which is no longer
	// true once rework rows were counted.
	result.Reason = taskUnavailableNoMatchingWork
	return result
}

// laneReworkRole returns the role whose lane c may be handed rework from, or
// "" when c is not such a relay: it must understand fix-pr tasks, name a role
// the hive still permits it to run, and that role's lane must be an issue
// lane (the only kind that carries PR rework).
func (h *ContributeWSHub) laneReworkRole(c *ContributorConnection) string {
	if c == nil || c.profile == nil || !relaySupportsFixPR(c) {
		return ""
	}
	role := normalizeAgentRole(c.role)
	if role == "" {
		return ""
	}
	if ok, _ := h.roleClaimAllowedForRunner(c, role, c.clankerAgent); !ok {
		return ""
	}
	if resolveClankerLane(h.server.deps.Config, role).Kind != clankerLaneIssues {
		return ""
	}
	return role
}

// rolelessReworkRelay reports a relay that takes fix-pr tasks and names no
// agent role. It reads no lane, and under the simple workflow is handed only
// its own pull requests that another login reported it cannot push
// (hivecommons/hive#28233).
func (h *ContributeWSHub) rolelessReworkRelay(c *ContributorConnection) bool {
	return c != nil && c.profile != nil && !c.clankerAgent && relaySupportsFixPR(c) &&
		normalizeAgentRole(c.role) == ""
}

// fixAuthorCanTake reports whether a relay of author is connected that lane
// rework on repo#number can be handed to. A heartbeat alone is not enough: the
// owner is not asked only while the pull request is really offered
// (hivecommons/hive#28233).
func (h *ContributeWSHub) fixAuthorCanTake(author, repo string, number int, now time.Time) bool {
	if !h.fixHolderLiveAt(now, author) || !h.relayLaneReworkEnabled() {
		return false
	}
	conns, _ := h.liveConnectionsFor(author, now)
	for _, c := range conns {
		if h.laneReworkRole(c) == "" && !h.rolelessReworkRelay(c) {
			continue
		}
		if !laneReworkRepoInScope(h.server.deps.Config, acknowledgedRepoScope(c), repo) {
			continue
		}
		if relayLacksOwnGitHubCredential(c) && h.fixRepoOnGitHub(repo) {
			// It takes the fix only lent a key (hivecommons/hive#26397).
			switch h.fixLentPushRefusal(c, repo, number, now) {
			case "", "no-facts", "waiting-for-pusher":
			default:
				continue
			}
		}
		return true
	}
	return false
}

// ownCannotPushReworkRows are the lane rework rows of login's own pull
// requests that another login reported it cannot push.
func (h *ContributeWSHub) ownCannotPushReworkRows(login string, now time.Time) []clankerRoleWorkItem {
	s := h.server
	claims := s.clankerLaneClaims()
	// The tracker is read only while such a report stands somewhere.
	if claims == nil || !claims.hasCannotPushReport() {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), laneReworkSnapshotWait)
	defer cancel()
	tracker, ok := s.contributeTrackerItems(ctx)
	var own []StageTrackerItem
	for _, it := range tracker {
		if it.Kind != "pr" || !strings.EqualFold(it.Author, login) {
			continue
		}
		if rec, held := s.standingNoWork(claims, it.Repo, it.Number, it.Head); held && notWritableByAnother(rec, login) {
			own = append(own, it)
		}
	}
	rows, _ := s.authorOwnedReworkLaneItems(own, ok, "", map[string]bool{}, now)
	// A row with no role has no claim of its own: any role's fix claim holds it.
	live := claims.liveFixClaims()
	for i := range rows {
		if claim, held := laneFixClaimOn(live, rows[i].Repo, rows[i].Number); held {
			rows[i].ClaimedBy, rows[i].ClaimExpiresAt = claim.Holder, laneClaimWireTime(claim.ExpiresAt)
		}
	}
	s.markResidentFixerHolders(rows)
	return rows
}

// hasCannotPushReport reports whether any "may not push" report stands.
func (st *clankerLaneClaimStore) hasCannotPushReport() bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.refreshIfChangedLocked()
	for _, rec := range st.noWork {
		if rec.Outcome == clankerLaneOutcomeNotWritable {
			return true
		}
	}
	return false
}

// selectLaneReworkTask hands c one lane rework row as a fix-pr task, or
// returns nil with the count of rows it was not handed, by reason.
func (h *ContributeWSHub) selectLaneReworkTask(c *ContributorConnection, now time.Time) (*WSMessage, map[string]int) {
	if !h.relayLaneReworkEnabled() {
		return nil, nil
	}
	role := h.laneReworkRole(c)
	if role == "" && !(h.rolelessReworkRelay(c) && h.simpleWorkflow()) {
		return nil, nil
	}
	// A contributor out of provider quota is offered nothing until it is
	// back; the pass answers that hold as no_matching_work.
	if _, held := h.contributorQuotaHoldActive(identityOf(c), now); held {
		return nil, nil
	}
	// A relay that already works a fix has no free slot for another.
	if h.connectionHeldFixes(c) > 0 {
		return nil, nil
	}
	s := h.server
	cfg := s.deps.Config
	login := c.profile.GitHubUsername
	sched := h.fixQueue()
	filtered := map[string]int{}

	// Fixes already waiting in the queue that this relay may not take are
	// rework it was not handed too: say so.
	if queued := sched.Queued(""); len(queued) > 0 {
		if n := len(queued) - len(h.takeableFixes(c, queued)); n > 0 {
			filtered[filterReworkQueuedCannotPush] = n
		}
	}

	var items []clankerRoleWorkItem
	if role == "" {
		items = h.ownCannotPushReworkRows(login, now)
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), laneReworkSnapshotWait)
		snap, ok := s.issueLaneSnapshot(ctx, role)
		cancel()
		if !ok {
			return nil, filtered
		}
		// ORDER: the rows are walked in the lane's own offer order and never in
		// an order of this file's own. clankerUnclaimedLane builds that order for
		// the REST lane and applies the shared priority arrangement to it
		// (arrangeLanePriority, hivecommons/hive#26224: a counted star, a listed
		// end user's item, a high-priority label, then the operator pin and
		// oldest first, with its ordinary-item guard), so a relay and a lane
		// worker are offered rework in one priority order.
		var laneWithheld []clankerRoleWorkWithheld
		items, laneWithheld = s.issueLanePage(snap, role, 0)
		// Rework the lane withholds because the hive's own fixer is on the head
		// is rework this relay was not handed: the idle answer names it
		// (hivecommons/hive#26253).
		if n := residentFixerWithheldRows(laneWithheld); n > 0 {
			filtered[filterReworkResidentFixer] += n
		}
	}

	inQueue := map[string]bool{}
	for _, it := range sched.Queued("") {
		inQueue[it.Key()] = true
	}
	for _, d := range sched.InFlight("") {
		for _, it := range d.Items {
			inQueue[it.Key()] = true
		}
	}
	scope := acknowledgedRepoScope(c)
	held := queueHoldSet(cfg.HubView().ContributeQueueHold)
	takeover := s.laneConfig().Contribute.ReworkTakeoverEnabled()
	store := h.stageStoreOrShared()
	accessReads, handouts := 0, 0

	for _, row := range items {
		if row.Source != clankerLaneSourceRework {
			continue
		}
		repo := h.canonicalRepoKey(row.Repo)
		key := fixqueue.Key(repo, row.Number)
		if inQueue[key] {
			// The fix queue carries it by now: the ordinary dispatch owns it.
			continue
		}
		if row.ClaimedBy != "" && row.ClaimExpiresAt.After(now) {
			if row.residentFixer {
				// The hive's own fixer is on this head: one worker per PR,
				// the fixer included (hivecommons/hive#26253).
				filtered[filterReworkResidentFixer]++
			} else {
				filtered[filterReworkClaimed]++
			}
			continue
		}
		// A relay already works the issue this pull request covers: one worker,
		// whoever's draft it is, and also when a do-not-merge label parks a
		// ready one (draft_worker_exclusivity.go).
		if _, worked := h.draftIssueWorker(repo, row.Number); worked {
			filtered[filterReworkClaimed]++
			continue
		}
		if repoSwitchedOff(cfg, repo, row.Repo, cfg.HubView().DisabledRepos) {
			filtered[filterReworkDisabledRepo]++
			continue
		}
		if !laneReworkRepoInScope(cfg, scope, repo) {
			filtered[filterReworkOutOfScope]++
			continue
		}
		if _, parked := held[fmt.Sprintf("%s#%d", repo, row.Number)]; parked {
			filtered[filterReworkOperatorHold]++
			continue
		}
		rec, hasRec := store.Get(stagelabels.Key(repo, row.Number))
		// The hive's own stale draft has no stage: its lane row says what the
		// job is, and its turns are counted in ownDraftTurns.
		if !hasRec && (!row.FinishDraft || strings.TrimSpace(row.HeadSHA) == "") {
			filtered[filterReworkNoRecord]++
			continue
		}
		since := rec.EnteredAt
		if !hasRec {
			since = now.Add(-time.Duration(row.AgeMinutes) * time.Minute)
		}
		author := nonEmpty(strings.TrimSpace(row.Author), rec.Author)
		own := author != "" && strings.EqualFold(author, login)
		// A hive-authored row has no author relay to keep it for: the hive
		// opened it, and any contributor's relay that holds the role and can
		// deliver the fix may take it (hivecommons/hive#26253). Neither
		// contribute.rework_takeover nor the author's first refusal applies.
		if !own && !row.HiveAuthored && !takeover {
			filtered[filterReworkOtherAuthor]++
			continue
		}
		if !own && !row.HiveAuthored && h.laneReworkAuthorFirst(author, rec, now) {
			filtered[filterReworkAuthorFirst]++
			continue
		}
		// Whose turn it is (hivecommons/hive#26265), asked before a hand-out
		// is spent on the head: the dispatch below asks again and books it.
		if turn := h.rotationRelayVerdict(c, s.rotationReworkItem(role, repo, row.Number, author, since, row.Priority), now); turn.Withheld {
			filtered[turn.Reason]++
			continue
		}
		head := nonEmpty(strings.TrimSpace(row.HeadSHA), rec.TakeoverClock().Head)
		if h.simpleWorkflow() {
			rec.ReworkRequeue = h.simpleCountSinceDecision(stagelabels.Key(repo, row.Number), rec.ReworkRequeue)
		}
		if why := h.laneReworkHandoutRefusal(rec.ReworkRequeue, head, now); why != "" {
			filtered[why]++
			continue
		}
		if laneReworkRecentlyDropped(rec.ReworkRequeue, head, now) || s.ownDraftTurns().recentlyDropped(s.canonicalLaneRepo(repo), row.Number, head, now) {
			filtered[filterReworkCooldown]++
			continue
		}
		checks, asks := automerge.ReasonDiagnosis(rec.Reason)
		item := fixqueue.Item{
			Repo: repo, Number: row.Number, HeadSHA: head, Title: row.Title, URL: row.URL,
			OpenedAt:  since,
			Cause:     fixqueue.Cause{Check: firstOf(checks), Signature: rec.Reason},
			Summary:   strings.Join(append(checks, asks...), "; "),
			Author:    author,
			HeadBound: true,
		}
		// A parked row's recorded reason is the person's question, never the
		// worker's job.
		switch {
		case row.FinishDraft:
			item.Cause, item.Summary = fixqueue.Cause{Signature: finishDraftReason}, finishDraftAsk
		case row.RebaseOnly:
			item.Cause.Check, item.Summary = "", rebaseOnlyAsk
		case row.CIOnly:
			item.Cause.Check, item.Summary = "", ciOnlyAsk
		case row.reworkAsk != "" && laneReworkReasonIsWait(rec.Reason):
			// The record still says what the PR waited for; the row knows
			// the defect it is offered for.
			item.Cause.Check, item.Summary = "", row.reworkAsk
		}
		if _, cached := h.fixCachedPushAccess(login, repo, row.Number); !cached && h.fixPushAccessHook == nil {
			if accessReads >= laneReworkMaxAccessReads {
				filtered[filterReworkNotChecked]++
				continue
			}
			accessReads++
		}
		if len(h.takeableFixes(c, []fixqueue.Item{item})) == 0 {
			filtered[filterReworkCannotPush]++
			continue
		}
		if handouts >= laneReworkMaxHandouts {
			filtered[filterReworkNotChecked]++
			continue
		}
		// The lane's own claim-time question, asked again now: the listing
		// is a snapshot, and a row that was held, pushed or taken by its
		// owner since must not go out.
		if _, offered, _ := s.claimInAuthorOwnedReworkLane(context.Background(), role, repo, row.Number); !offered {
			filtered[filterReworkNoLongerOffered]++
			continue
		}
		if !hasRec {
			// The lane's re-check above holds a draft's turn limit and idle
			// clock; booking restarts the clock.
			s.simpleBookOwnDraftTurn(repo, row.Number, head, now)
		} else if why := h.takeLaneReworkHandout(stagelabels.Key(repo, row.Number), head, now); why != "" {
			filtered[why]++
			continue
		}
		// giveBack returns the turn booked above: no worker had it.
		giveBack := func() {
			if !hasRec {
				s.ownDraftTurns().unbook(s.canonicalLaneRepo(repo), row.Number, head, now)
			} else {
				h.returnLaneReworkHandout(stagelabels.Key(repo, row.Number), head, now)
			}
		}
		handouts++
		if !sched.Enqueue("", item) {
			// Another relay queued the row after inQueue was read. That relay
			// booked the turn; this one hands out nothing.
			giveBack()
			continue
		}
		h.rememberFixOwner("", item.Key())
		h.logger.Info("[contribute-ws] lane rework queued for an idle relay",
			"username", login, "role", role, "pr", item.Key(), "author", author, "head", shortSHA(head), "reason", item.Cause.Signature)
		// The ordinary boundary dispatch decides from here: push access,
		// the one-fixer rule against the lane's claims, the PR's live state.
		msg, _ := h.dispatchFixesHeld([]*ContributorConnection{c}, true)
		if !h.fixQueueHolds(item.Key()) {
			// The dispatch dropped the row (its conflict cleared, its head
			// moved, it closed): no worker got it.
			giveBack()
		}
		if msg != nil {
			return msg, nil
		}
	}
	return nil, filtered
}

// laneReworkRepoInScope applies the relay's acknowledged repository scope to
// a rework row, the way the issue pass applies it to an issue's repository.
func laneReworkRepoInScope(cfg *config.Config, scope *contributorRepoScope, repo string) bool {
	if !scope.restricts() {
		return true
	}
	if forge, host, _, eligible := contributorRepoIdentity(cfg, repo); eligible {
		return scope.allows(repoScopeID(forge, host, repo))
	}
	return scope.allows(repoScopeID(repoScopeDefaultForge, cfg.GitHub.Forge(), repo))
}

// laneReworkAuthorFirst reports whether a row is still kept for its author's
// own relays: one of them is online and the PR was returned less than
// contribute.rework_author_first_window ago. An author with no relay online
// has no first refusal to exercise, so nobody waits for one.
func (h *ContributeWSHub) laneReworkAuthorFirst(author string, rec stagelabels.Record, now time.Time) bool {
	if author == "" || rec.EnteredAt.IsZero() || h.simpleWorkflow() {
		return false
	}
	window := h.server.deps.Config.Contribute.EffectiveReworkAuthorFirstWindow()
	if now.Sub(rec.EnteredAt) >= window {
		return false
	}
	_, online := h.liveConnectionsFor(author, now)
	return online
}

// relayReworkMaxHandouts is contribute.relay_rework_max_handouts.
func (h *ContributeWSHub) relayReworkMaxHandouts() int {
	if h != nil && h.server != nil && h.server.deps != nil && h.server.deps.Config != nil {
		return h.server.deps.Config.Contribute.EffectiveRelayReworkMaxHandouts()
	}
	return config.DefaultRelayReworkMaxHandouts
}

// laneReworkHandoutRefusal says why head may not be handed out now under the
// stage record's pacing, or "" when it may: the same interval the
// lost-delivery requeue keeps (takeFixRecovery), and the lane's own cap on
// hand-outs per head. A count booked for another head, or before the
// push-access check, starts over, as it does there.
func (h *ContributeWSHub) laneReworkHandoutRefusal(st stagelabels.ReworkRequeue, head string, now time.Time) string {
	if h.simpleWorkflow() {
		// No wait between hand-outs, one cap on turns that moved nothing.
		if simpleTurnsSpent(stagelabels.Record{ReworkRequeue: st}, head) {
			return filterReworkHandoutsSpent
		}
		return ""
	}
	if !st.At.IsZero() && now.Sub(st.At) < h.reworkRequeueInterval() {
		return filterReworkCooldown
	}
	if st.Head == head && st.PushChecked && st.Count >= h.relayReworkMaxHandouts() {
		return filterReworkHandoutsSpent
	}
	return ""
}

// takeLaneReworkHandout books one lane hand-out of key at head on the stage
// record, or returns the filter that refuses it. It is takeFixRecovery's
// read-modify-write under the same lock, against the lane's cap.
func (h *ContributeWSHub) takeLaneReworkHandout(key, head string, now time.Time) string {
	h.fixQueueMu.Lock()
	defer h.fixQueueMu.Unlock()
	store := h.stageStoreOrShared()
	rec, ok := store.Get(key)
	if !ok {
		return filterReworkNoRecord
	}
	st := rec.ReworkRequeue
	if h.simpleWorkflow() {
		st = h.simpleCountSinceDecision(key, st)
	}
	if why := h.laneReworkHandoutRefusal(st, head, now); why != "" {
		return why
	}
	if st.Head != head || !st.PushChecked {
		st = stagelabels.ReworkRequeue{Head: head, PushChecked: true}
	}
	st.Count++
	st.At = now
	if !store.SetReworkRequeue(key, st) {
		return filterReworkNoRecord
	}
	return ""
}

// laneReworkRecentlyDropped reports whether the fix queue dropped head less
// than laneReworkDropWait ago, before any worker was assigned to it.
func laneReworkRecentlyDropped(st stagelabels.ReworkRequeue, head string, now time.Time) bool {
	return !st.DroppedAt.IsZero() && st.Head == head && now.Sub(st.DroppedAt) < laneReworkDropWait
}

// returnLaneReworkHandout takes back the hand-out takeLaneReworkHandout booked
// for key at head, because the fix queue dropped the row before any worker was
// assigned to it: no worker had a turn, so none is counted. At stays, so
// contribute.rework_requeue_interval still applies in detailed mode.
func (h *ContributeWSHub) returnLaneReworkHandout(key, head string, now time.Time) {
	h.fixQueueMu.Lock()
	defer h.fixQueueMu.Unlock()
	store := h.stageStoreOrShared()
	rec, ok := store.Get(key)
	if !ok || rec.ReworkRequeue.Head != head || rec.ReworkRequeue.Count <= 0 {
		return
	}
	st := rec.ReworkRequeue
	st.Count--
	st.DroppedAt = now
	store.SetReworkRequeue(key, st)
}

// fixQueueHolds reports whether the fix queue has key (fixqueue.Item.Key)
// queued or in flight.
func (h *ContributeWSHub) fixQueueHolds(key string) bool {
	sched := h.fixQueue()
	for _, it := range sched.Queued("") {
		if it.Key() == key {
			return true
		}
	}
	for _, d := range sched.InFlight("") {
		for _, it := range d.Items {
			if it.Key() == key {
				return true
			}
		}
	}
	return false
}

// fixHandoutGrace is how long a pull request in the fix queue counts as a
// hand-out under way. Past it nobody is coming for it, and the loop guard may
// ask a person. Relays ask for work every few seconds, so a hand-out that can be
// taken is taken well inside it.
const fixHandoutGrace = 10 * time.Minute

// fixHandoutOpen reports whether repo#number is on its way to a relay: it waits
// in the fix queue, or it was handed out after now, which a pass that started
// earlier passes in. A worker turn is booked before either
// (takeLaneReworkHandout), so a turn in this state is counted and not yet had.
// The queue is read before the tasks: a pull request that moves from one to the
// other between the two reads is still seen.
func (h *ContributeWSHub) fixHandoutOpen(repo string, number int, now time.Time) bool {
	if h == nil || number <= 0 {
		return false
	}
	sched := h.fixQueue()
	for _, it := range sched.Queued("") {
		if it.Number == number && sameLaneRepo(it.Repo, repo) && now.Sub(it.EnqueuedAt) <= fixHandoutGrace {
			return true
		}
	}
	for _, d := range sched.InFlight("") {
		if !d.At.After(now) {
			continue // liveFixDispatchFor judges it
		}
		for _, it := range d.Items {
			if it.Number == number && sameLaneRepo(it.Repo, repo) {
				return true
			}
		}
	}
	return false
}
