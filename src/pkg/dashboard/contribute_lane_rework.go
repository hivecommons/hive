package dashboard

import (
	"context"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The relay hand-off of the role-work lane's PR rework
// (hivecommons/hive#26249).
//
// Measured live (2026-12-22, build 3780944): 22 scanner workers were
// connected over the websocket relay, 14 of them idle, while
// GET /api/contribute/role-work?role=scanner offered 67 rework rows (53
// unclaimed) — and the idle relays logged "no_matching_work" with issue
// filters only. A relay is handed work from two places: the actionable
// issues of the status snapshot (selectTaskPass) and the in-memory fix queue
// (selectFixTask). The lane's rework_author_owned rows are, by construction,
// the returned PRs that are NOT in the fix queue, so every such row was
// visible to a lane worker and invisible to a relay.
//
// This file closes that gap from the relay side. At each task boundary the
// hub lists the same rows the lane lists (authorOwnedReworkLaneItems — the
// ONE admission verdict the lane's listing and claim-time re-check share, so
// the owner-authored-only rule, the holds, the settlement window and the
// no-work verdict all stay exactly as they are) and hands the asking relay
// every row it is allowed to do:
//
//   - it holds an agent role whose lane offers the rows (a reviewer relay
//     never fixes, #25133);
//   - the author's first-refusal window has elapsed, or the relay IS the
//     author's — hub.rework_author_first_refusal_s, new in #26249;
//   - it can deliver the fix: its own push access, or the existing lent
//     push key (fixTakeFor, #25016/#25022);
//   - nobody else is on the PR: a live lane claim or a live fix dispatch
//     holds it, and the dispatch pass re-decides that under the one-fixer
//     rule's exclusion mutex (fixer_exclusivity.go, #25978).
//
// A row the relay may take is enqueued in the global fix queue and reaches
// it through the ordinary dispatch pass, so capacity, lease, backoff and
// attempt accounting are the queue's own. The hand-out does NOT spend the
// recovery requeue budget (contribute_fix_recover.go): the budget paces
// re-deliveries of work the queue already carried, while the lane offers
// these rows continuously, and a relay that fails a row keeps the queue's
// own give-up path (fixTaskMaxAttempts, then the stage engine's re-nudge).
// It only shares the budget's interval — a row is handed out at most once
// per fix_recover_interval per head — so a fleet of asking relays cannot
// hammer one PR.
//
// Rows seen but not handed are counted per reason and ride the idle
// answer's task_unavailable.filtered map, so an idle relay's log names the
// rework it was refused ("no_matching_work filtered={…, pr_rework_…:N}")
// instead of silently omitting it.

// Filter names carried in task_unavailable.filtered for PR rework the
// role-work lane offered and the relay was not handed (#26249). Additive,
// like the issue filters above them.
const (
	// filterPRReworkInFlight: a lane worker's claim or another relay's live
	// fix dispatch holds the PR (one PR, one fixer).
	filterPRReworkInFlight = "pr_rework_in_flight"
	// filterPRReworkAuthorFirstRefusal: the row is inside the author's
	// first-refusal window and the relay is not the author's.
	filterPRReworkAuthorFirstRefusal = "pr_rework_author_first_refusal"
	// filterPRReworkNoPushAccess: this relay's contributor cannot push the
	// PR's branch and the hive will not lend a push key for it.
	filterPRReworkNoPushAccess = "pr_rework_no_push_access"
	// filterPRReworkPaced: the row was handed to a relay inside the last
	// fix_recover_interval, so this ask re-offers nothing yet.
	filterPRReworkPaced = "pr_rework_recently_handed"
)

// reworkAuthorFirstRefusalSetting is hub.rework_author_first_refusal_s with
// its default applied. Zero means the window is off.
func (h *ContributeWSHub) reworkAuthorFirstRefusalSetting() time.Duration {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.Config == nil {
		return config.DefaultReworkAuthorFirstRefusal
	}
	return h.server.deps.Config.Hub.EffectiveReworkAuthorFirstRefusal()
}

// reworkFirstRefusalHeld reports whether the author's own workers still hold
// sole refusal on repo#number: the PR is returned (stage 072), its record
// knows the author, the asking login is neither the author nor the reroute
// target, and less than the configured window has passed since the PR
// entered the stage (#26249). Before this rule the takeover was decided by
// push access alone, with no ordering between the author's workers and
// everyone else's.
func (h *ContributeWSHub) reworkFirstRefusalHeld(login, repo string, number int, author string) bool {
	if h == nil {
		return false
	}
	window := h.reworkAuthorFirstRefusalSetting()
	if window <= 0 || login == "" {
		return false
	}
	if author != "" && strings.EqualFold(author, login) {
		return false
	}
	rec, ok := h.stageStoreOrShared().Get(fixqueue.Key(repo, number))
	if !ok || rec.Stage != stagelabels.ReturnedToContributor {
		return false
	}
	owner := rec.Author
	if owner == "" {
		owner = author
	}
	if owner == "" {
		// Nobody to give first refusal to: the record names no author, so
		// the window cannot order anyone and must not hold the row.
		return false
	}
	if strings.EqualFold(owner, login) {
		return false
	}
	// A reroute standing on this head is a person's choice of fixer: the
	// target takes the rework whenever it asks, window or not.
	if to := strings.TrimSpace(rec.RerouteTo); to != "" && strings.EqualFold(to, login) &&
		(rec.RerouteHead == "" || rec.RerouteHead == rec.NudgeHead) {
		return false
	}
	entered := rec.EnteredAt
	if entered.IsZero() || time.Since(entered) < window {
		return true
	}
	return false
}

// paceLaneRework records a lane hand-out of key for head on the same
// interval the recovery budget uses, WITHOUT spending the budget's count:
// the interval is shared so the two hand-out paths pace each other, while
// the count stays the budget path's own. fixQueueMu serialises the
// read-modify-write against the hub's other budget updates.
func (h *ContributeWSHub) paceLaneRework(key, head string, now time.Time) bool {
	h.fixQueueMu.Lock()
	defer h.fixQueueMu.Unlock()
	store := h.stageStoreOrShared()
	rec, ok := store.Get(key)
	if !ok {
		// No record to pace on: the tracker row came and went. Hand it out;
		// the dispatch pass re-reads the PR before any relay gets it.
		return true
	}
	st := rec.ReworkRequeue
	if st.Head == head && !st.At.IsZero() && now.Sub(st.At) < h.fixRecoverIntervalSetting() {
		return false
	}
	if st.Head != head {
		// A new head starts the interval over, exactly as it starts the
		// budget over.
		st = stagelabels.ReworkRequeue{Head: head}
	}
	st.Head = head
	st.At = now
	store.SetReworkRequeue(key, st)
	return true
}

// requeueLaneReworkFor hands the asking relay the PR rework the role-work
// lane offers its role: every author-owned returned row that is in no fix
// queue, that the relay holds the role for, that nobody else is fixing, that
// is past the author's first-refusal window (unless the relay IS the
// author's) and that the relay can deliver. Each such row is enqueued in the
// global fix queue for the ordinary dispatch pass; the counts name every row
// that was seen and not handed, by reason, for the idle answer's filtered
// map. It returns nil when the relay holds no agent role (the role-work lane
// is not its lane) or the hub cannot list the lane.
func (h *ContributeWSHub) requeueLaneReworkFor(c *ContributorConnection, login string, sched *fixqueue.Scheduler) map[string]int {
	if h == nil || h.server == nil || c == nil || c.profile == nil || sched == nil {
		return nil
	}
	// The relay's own role claim admitted it for this role
	// (roleClaimAllowedForRunner at auth); a reviewer relay takes
	// review-queue work only (#25133).
	c.mu.Lock()
	role := normalizeAgentRole(c.role)
	c.mu.Unlock()
	if role == "" || h.isClankerReviewer(c) {
		return nil
	}
	// What the fix queue already carries is already visible to relays; the
	// lane listing skips those keys, in flight included.
	queued := map[string]bool{}
	for _, it := range sched.Queued("") {
		queued[authorOwnedLaneItemKey(h.server.canonicalLaneRepo(it.Repo), it.Number)] = true
	}
	for _, d := range sched.InFlight("") {
		for _, it := range d.Items {
			queued[authorOwnedLaneItemKey(h.server.canonicalLaneRepo(it.Repo), it.Number)] = true
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), fixPRStateTimeout)
	defer cancel()
	items, _ := h.server.authorOwnedReworkLaneItems(ctx, role, queued, time.Now())
	if len(items) == 0 {
		return nil
	}
	filtered := map[string]int{}
	claims := h.liveLaneFixClaims()
	now := time.Now()
	for _, it := range items {
		repo := h.canonicalRepoKey(it.Repo)
		key := fixqueue.Key(repo, it.Number)
		// One PR, one fixer (#25978): a lane worker's live claim or another
		// relay's live dispatch holds the row. The dispatch pass re-decides
		// this under the exclusion mutex; this is the pass's early read.
		if _, held := laneFixClaimOn(claims, repo, it.Number); held {
			filtered[filterPRReworkInFlight]++
			continue
		}
		if _, held := h.liveFixDispatchFor(repo, it.Number, now); held {
			filtered[filterPRReworkInFlight]++
			continue
		}
		// The stage record is the authority on author and stage entry; the
		// tracker row's own fields fill in when it has no record.
		author := it.Author
		rec, hasRec := h.stageStoreOrShared().Get(key)
		if hasRec && rec.Author != "" {
			author = rec.Author
		}
		if h.reworkFirstRefusalHeld(login, repo, it.Number, author) {
			filtered[filterPRReworkAuthorFirstRefusal]++
			continue
		}
		if h.fixTakeFor(ctx, c, login, repo, it.Number, author) == fixTakeNo {
			filtered[filterPRReworkNoPushAccess]++
			continue
		}
		if !h.paceLaneRework(key, it.HeadSHA, now) {
			filtered[filterPRReworkPaced]++
			continue
		}
		// The reason in words, as the nudge path lists it: the bare code
		// ("fork-workflow-update") reached the prompt as a review ask
		// (hivecommons/hive#22742). The lane item carries no reason token;
		// the stage record's is the one the nudge path lists. Title, URL and
		// a missing head are filled at dispatch (sendFixTask).
		reason := ""
		if hasRec {
			reason = rec.Reason
		}
		checks, asks := automerge.ReasonDiagnosis(reason)
		item := fixqueue.Item{
			Repo: repo, Number: it.Number, HeadSHA: it.HeadSHA,
			Title: it.Title, URL: it.URL,
			Cause:   fixqueue.Cause{Check: firstOf(checks), Signature: reason},
			Summary: strings.Join(append(checks, asks...), "; "),
			// The stage record keeps the PR's author (#24967).
			Author: author,
		}
		if hasRec && !rec.EnteredAt.IsZero() {
			// The queue is kept oldest-first; the row's stage entry is its
			// age, as the budget requeue reads it.
			item.OpenedAt = rec.EnteredAt
		}
		if !sched.Enqueue("", item) {
			continue
		}
		h.rememberFixOwner("", item.Key())
		h.logger.Info("[contribute-ws] fix queue: handed the relay a rework row the role-work lane offers",
			"pr", item.Key(), "head", shortSHA(it.HeadSHA), "role", role, "reason", reason)
	}
	return filtered
}

// noteLaneRework stashes a lane pass's counts on the connection for the idle
// answer this same `ready` builds: selectTask reads them back (mergeLane...)
// when it answers no_matching_work, so the relay's log names the PR rework
// it was refused alongside the issue filters. Overwritten by every pass; the
// ready handler runs on the connection's read goroutine, so one ready's
// counts cannot interleave with another's.
func (h *ContributeWSHub) noteLaneRework(c *ContributorConnection, filtered map[string]int) {
	if c == nil || len(filtered) == 0 {
		return
	}
	c.mu.Lock()
	c.laneReworkFiltered = filtered
	c.mu.Unlock()
}

// resetLaneRework drops the connection's stashed lane-rework counts: a new
// `ready` starts with no counts, so a pass that ran nothing this time cannot
// answer with the previous ready's.
func (h *ContributeWSHub) resetLaneRework(c *ContributorConnection) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.laneReworkFiltered = nil
	c.mu.Unlock()
}

// mergeLaneReworkFiltered folds the connection's stashed lane-rework counts
// into msg's filtered map and clears the stash. Nothing when msg is not an
// idle answer or the pass counted nothing.
func (h *ContributeWSHub) mergeLaneReworkFiltered(c *ContributorConnection, msg *WSMessage) {
	if h == nil || c == nil || msg == nil || msg.Type != "task_unavailable" ||
		(msg.Reason != taskUnavailableNoMatchingWork && msg.Reason != taskUnavailableQueueEmpty && msg.Reason != taskUnavailableFixOnlyNoFix) {
		return
	}
	c.mu.Lock()
	filtered := c.laneReworkFiltered
	c.laneReworkFiltered = nil
	c.mu.Unlock()
	for reason, count := range filtered {
		if msg.Filtered == nil {
			msg.Filtered = map[string]int{}
		}
		msg.Filtered[reason] += count
	}
}
