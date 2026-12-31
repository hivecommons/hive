package dashboard

import (
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/worksource"
)

// One answer to "is someone already fixing this pull request"
// (hivecommons/hive#28120).
//
// whoIsFixing is that answer, over every place a fixer leaves a trace. A
// caller asks in three steps, because the traces on disk must not be read
// under the exclusion lock:
//
//	e := s.fixerStores(repo, number, asker, now) // reads files; no lock held
//	fixerExclusionMu.Lock()                      // only a caller that decides
//	e.readLive()                                 // memory only
//	hold, held := e.whoIsFixing(repo, number, head)
//
// A caller that hands out, claims or kicks keeps fixerExclusionMu until its own
// record is written. A caller that only shows the answer takes no lock.
//
// Lock order is the one fixer_exclusivity.go documents. Under the exclusion
// lock readLive takes the lane store's mu, the scheduler's lock, and hub.mu then
// a connection's mu, and releases each before the next; whoIsFixing takes a
// connection's mu and the resident holds' leaf mutex the same way.
//
// Every hold has the time bound its source always had: a lane claim its TTL, a
// queued task its lease or the acceptance window, a relay the presence window,
// a task that left the queue fixHeldAfterLeaveTTL from the hand-out, an earlier
// hub's task leaseHandoverWindow from boot, the hive's own fixer the
// pending-fix TTL. A holder that is gone therefore frees the pull request.

// fixerSource says which trace named the holder.
type fixerSource string

const (
	// fixerSourceQueue: a fix-queue task with a live lease, or handed out
	// inside the acceptance window, whose holder has a live relay.
	fixerSourceQueue fixerSource = "fix_queue"
	// fixerSourceRelayTask: a connected relay still holds a task the queue no
	// longer has, because its pull request left stage 072.
	fixerSourceRelayTask fixerSource = "relay_task"
	// fixerSourceDraftIssue: a relay works the issue this draft covers.
	fixerSourceDraftIssue fixerSource = "draft_issue"
	// fixerSourceResident: the hive's own fixer.
	fixerSourceResident fixerSource = "resident_fixer"
	// fixerSourceLaneClaim: a fixing claim on the role-work lane.
	fixerSourceLaneClaim fixerSource = "lane_claim"
	// fixerSourceEarlierHub: a task handed out before the hive restarted,
	// whose relay may still come back for it.
	fixerSourceEarlierHub fixerSource = "earlier_hub_task"
	// fixerSourceHandout: a hand-out booked on the stage record moments ago.
	fixerSourceHandout fixerSource = "booked_handout"
)

// fixerHold is who is fixing the pull request, through which source, and (in
// the claim shape every refusal already answers with) since and until when.
type fixerHold struct {
	source fixerSource
	claim  clankerLaneClaim
}

// throughRelay reports a hold a refused lane claim explains as the fix queue's.
func (f fixerHold) throughRelay() bool {
	return f.source == fixerSourceQueue || f.source == fixerSourceRelayTask || f.source == fixerSourceEarlierHub
}

// fixerAsker is who asks: nobody is kept from a pull request by their own hold.
// These are the only exceptions there are.
type fixerAsker struct {
	// relay asks for work; the tasks it holds itself do not count. idle says
	// it runs nothing, so neither does a task its session had before a restart.
	relay *ContributorConnection
	idle  bool
	// taskID is the task being given back to its own relay.
	taskID string
	// role and laneHolder are a lane worker's. Its own live claim answers
	// "nobody": claiming again is its renewal. Another claim in the same role
	// is refused by the claim store, by name.
	role, laneHolder string
	// hiveFixer: the hive's own agents ask. Their own kick does not count, and
	// a booked hand-out does. For everybody else a booked hand-out does not: it
	// outlives the relay's report, so it would keep a pull request nobody is on.
	hiveFixer bool
	// forIssue: a relay is about to be given the issue behind this draft. A
	// relay on that issue is the one-issue rule's business, and the draft's
	// head, which bounds the hive's own fix, is not known there.
	forIssue bool
	// display: nothing is decided on the answer, so the files of an earlier
	// hub may be a few seconds old.
	display bool
}

// fixerRecordReuse is how old a display reader's copy of an earlier hub's task
// files may be. The lane listing is polled several times a second.
const fixerRecordReuse = 5 * time.Second

// fixHeldAfterLeaveTTL bounds how long a fix task a relay still holds keeps its
// pull request, counted from the hand-out, so a relay that never reports cannot
// keep it for good.
const fixHeldAfterLeaveTTL = time.Hour

// relayFixTask is one pull request of a fix task a connected relay holds.
type relayFixTask struct {
	conn   *ContributorConnection
	taskID string
	pr     WSFixPR
	holder string
	at     time.Time
}

// draftIssueHold is a draft pull request and the relay on the issue it covers.
type draftIssueHold struct {
	repo   string
	number int
	worker clankerLaneClaim
}

// fixerEvidence is every trace of a fixer, read once for a whole pass.
type fixerEvidence struct {
	s     *Server
	hub   *ContributeWSHub
	asker fixerAsker
	now   time.Time

	// Read by fixerStores.
	resident      review.DispatchState
	residentTTL   time.Duration
	earlier       []fixTaskRecord
	earlierUntil  time.Time
	handout       *clankerLaneClaim
	handoutNumber int

	// Read by readLive.
	lane        []clankerLaneClaim
	queued      []fixqueue.Dispatch
	relayTasks  []relayFixTask
	draftIssues []draftIssueHold
}

// fixerStores reads the traces that live in files and stores of their own.
// Callers do not hold fixerExclusionMu. repo and number are only needed for the
// hive's own fixer, whose booked hand-out is one record per pull request.
func (s *Server) fixerStores(repo string, number int, asker fixerAsker, now time.Time) *fixerEvidence {
	return s.fixerStoresOn(s.contributeHub, repo, number, asker, now)
}

// fixerStores is the server's, for the hub that asks.
func (h *ContributeWSHub) fixerStores(asker fixerAsker, now time.Time) *fixerEvidence {
	return h.server.fixerStoresOn(h, "", 0, asker, now)
}

func (s *Server) fixerStoresOn(hub *ContributeWSHub, repo string, number int, asker fixerAsker, now time.Time) *fixerEvidence {
	e := &fixerEvidence{s: s, hub: hub, asker: asker, now: now}
	if !asker.hiveFixer && !asker.forIssue {
		e.resident, e.residentTTL = s.residentFixState(), s.residentFixTTL()
	}
	if hub == nil {
		return e
	}
	reuse := time.Duration(0)
	if asker.display || asker.forIssue {
		reuse = fixerRecordReuse
	}
	e.earlier, e.earlierUntil = hub.earlierHubFixTasks(now, reuse)
	if asker.hiveFixer {
		if holder, at, booked := hub.bookedHandout(repo, number, now); booked {
			e.handoutNumber = number
			e.handout = &clankerLaneClaim{Repo: repo, Number: number, Holder: holder, ClaimedAt: at, ExpiresAt: at.Add(hub.reworkRequeueInterval())}
		}
	}
	return e
}

// readLive reads the traces that live in memory. A caller that decides holds
// fixerExclusionMu, and keeps it until its decision is written.
func (e *fixerEvidence) readLive() {
	e.lane = e.s.clankerLaneClaims().liveFixClaims()
	hub := e.hub
	if hub == nil {
		return
	}
	e.queued = hub.liveFixDispatches(e.now)
	e.relayTasks = hub.heldFixTasks(e.now)
	if !e.asker.forIssue {
		e.draftIssues = hub.draftIssueWorkers()
	}
}

// whoIsFixing names who is fixing repo#number, or answers false. head is the
// pull request's current head, "" when the caller does not know it: only the
// hive's own fixer is bound to a head.
func (e *fixerEvidence) whoIsFixing(repo string, number int, head string) (fixerHold, bool) {
	if number <= 0 || strings.TrimSpace(repo) == "" {
		return fixerHold{}, false
	}
	hub, ask := e.hub, e.asker
	var others []clankerLaneClaim
	for _, claim := range e.lane {
		if claim.Number != number || !sameLaneRepo(claim.Repo, repo) {
			continue
		}
		switch {
		case ask.role == "" || claim.Role != ask.role:
			others = append(others, claim)
		case strings.EqualFold(claim.Holder, ask.laneHolder):
			return fixerHold{}, false
		}
	}
	for _, d := range e.queued {
		if d.ID == ask.taskID || ask.relay.holdsFixTask(d.ID) {
			continue
		}
		if carriesFix(d.Items, repo, number) {
			return fixerHold{fixerSourceQueue, hub.fixDispatchHolderClaim(d, repo, number)}, true
		}
	}
	for _, t := range e.relayTasks {
		if t.conn == ask.relay || t.taskID == ask.taskID || t.pr.Number != number || !sameLaneRepo(t.pr.Repo, repo) {
			continue
		}
		return fixerHold{fixerSourceRelayTask, clankerLaneClaim{
			Repo: normalizeClankerLaneRepo(repo), Number: number, Source: fixerHolderSourceFixQueue,
			Holder: laneClaimHolder(t.holder, t.conn.connID), ClaimedAt: t.at, ExpiresAt: t.at.Add(fixHeldAfterLeaveTTL),
		}}, true
	}
	for _, d := range e.draftIssues {
		if d.number == number && sameRepoSpelling(d.repo, repo) {
			return fixerHold{fixerSourceDraftIssue, d.worker}, true
		}
	}
	if !ask.hiveFixer && !ask.forIssue {
		if fix, on := e.s.residentFixerOn(e.resident, repo, number, head, e.residentTTL, e.now); on {
			return fixerHold{fixerSourceResident, e.s.residentFixHolderClaim(fix, repo, number)}, true
		}
	}
	if claim, held := laneFixClaimOn(others, repo, number); held {
		return fixerHold{fixerSourceLaneClaim, claim}, true
	}
	for _, rec := range e.earlier {
		if rec.ID == ask.taskID || ask.idle && ask.relay.isRecordedHolder(rec) {
			continue
		}
		if carriesFix(rec.Items, repo, number) {
			return fixerHold{fixerSourceEarlierHub, clankerLaneClaim{
				Repo: normalizeClankerLaneRepo(repo), Number: number, Source: fixerHolderSourceFixQueue,
				Holder: laneClaimHolder(rec.Holder, rec.Session), ClaimedAt: rec.At, ExpiresAt: e.earlierUntil,
			}}, true
		}
	}
	if e.handout != nil && e.handoutNumber == number && sameLaneRepo(e.handout.Repo, repo) {
		return fixerHold{fixerSourceHandout, *e.handout}, true
	}
	return fixerHold{}, false
}

// holdsFixTask reports whether c, which may be nil, holds fix task id.
func (c *ContributorConnection) holdsFixTask(id string) bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.fixTasks[id] != nil
}

// isRecordedHolder reports whether c, which may be nil, is the relay session an
// earlier hub handed rec to.
func (c *ContributorConnection) isRecordedHolder(rec fixTaskRecord) bool {
	return c != nil && c.profile != nil && c.session == rec.Session && strings.EqualFold(c.profile.GitHubUsername, rec.Holder)
}

// heldFixTasks lists the pull requests of the fix tasks connected relays hold,
// whether or not the queue still has them. A relay outside the presence window
// holds nothing, and a task is held for at most fixHeldAfterLeaveTTL.
func (h *ContributeWSHub) heldFixTasks(now time.Time) []relayFixTask {
	window := h.presenceWindow()
	var out []relayFixTask
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, c := range h.connections {
		c.mu.Lock()
		if !c.lastPong.IsZero() && now.Sub(c.lastPong) <= window {
			holder := ""
			if c.profile != nil {
				holder = c.profile.GitHubUsername
			}
			for id, task := range c.fixTasks {
				if task == nil || now.Sub(c.fixTasksAt[id]) >= fixHeldAfterLeaveTTL {
					continue
				}
				for _, pr := range task.FixPRs {
					out = append(out, relayFixTask{conn: c, taskID: id, pr: pr, holder: holder, at: c.fixTasksAt[id]})
				}
			}
		}
		c.mu.Unlock()
	}
	return out
}

// draftIssueWorkers lists the drafts whose issue a relay is working.
func (h *ContributeWSHub) draftIssueWorkers() []draftIssueHold {
	var out []draftIssueHold
	for key, worker := range h.relayIssueHolders() {
		ref, ok := worksource.ParseKey(key)
		if !ok || ref.Number <= 0 {
			continue
		}
		if claim, ok := h.neverMergePRClaim(ref.Repo, ref.Number); ok {
			out = append(out, draftIssueHold{repo: ref.Repo, number: claim.PRNumber, worker: worker})
		}
	}
	return out
}

// bookedHandout is the relay hand-out the stage record booked less than
// contribute.rework_requeue_interval ago. After a restart it stands in for a
// relay the fix queue has forgotten. Callers do not hold fixerExclusionMu.
func (h *ContributeWSHub) bookedHandout(repo string, number int, now time.Time) (holder string, at time.Time, booked bool) {
	store := h.stageStoreOrShared()
	if store == nil {
		return "", time.Time{}, false
	}
	rec, ok := store.Get(stagelabels.Key(h.canonicalRepoKey(repo), number))
	if !ok {
		return "", time.Time{}, false
	}
	age, ok := reworkHandoutAge(rec, now)
	if !ok || age >= h.reworkRequeueInterval() {
		return "", time.Time{}, false
	}
	return reviewFixerHeldHandout, now.Add(-age), true
}
