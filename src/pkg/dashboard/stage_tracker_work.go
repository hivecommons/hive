package dashboard

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Who is working on it now.
//
// "PR in progress" is a column, not evidence: a row stays there after its
// worker leaves, or while a worker holds it and does nothing. The `work` field
// says whether somebody is on the item right now, who, and since when, so the
// chevron can show a false "in progress" at a glance. It is evidence for the
// board only and grants nothing.

const (
	// stageTrackerWorkIdleAfter is how long a worker may hold an item without
	// a push or other activity on it before it reads as idle.
	stageTrackerWorkIdleAfter = 2 * time.Hour
	// stageTrackerPersonPushFresh is how long a person's push counts as that
	// person working on the PR.
	stageTrackerPersonPushFresh = 2 * time.Hour
)

// The kinds of worker in StageTrackerWork.Kind.
const (
	workKindHive    = "hive"
	workKindClanker = "clanker"
	workKindPerson  = "person"
)

// Why nobody counts as working (StageTrackerWork.Idle).
const (
	workIdleNobody = "nobody"
	workIdleNoPush = "no-push"
)

// workReviewRole is the role word of a worker that reviews the item: its
// verdict is awaited in Review and it changes nothing on the PR.
const workReviewRole = "review"

// StageTrackerWork is the `work` field of a row.
type StageTrackerWork struct {
	// Active is true when somebody is verifiably on the item now.
	Active bool `json:"active"`
	// Kind (hive, clanker or person) and Login name the worker, or the one
	// that holds the item without moving it. Empty when nobody does.
	Kind  string `json:"kind,omitempty"`
	Login string `json:"login,omitempty"`
	// Via tells apart the ways one login can hold an item: agent, worker,
	// relay, session or person (stage_tracker_chevron_actor.go). Empty when
	// the hive has no record of it.
	Via string `json:"via,omitempty"`
	// Since is when the worker took the item, when known.
	Since *time.Time `json:"since,omitempty"`
	// Idle is why Active is false: nobody, or no-push.
	Idle string `json:"idle,omitempty"`
	// LastPushAt is when the head last changed, LastProgressAt the newest
	// push, comment, review or check change; absent when never recorded.
	LastPushAt     *time.Time `json:"last_push_at,omitempty"`
	LastProgressAt *time.Time `json:"last_progress_at,omitempty"`
	// Review is the same answer for the Review chevron
	// (stage_tracker_work_review.go). The fields below are set on it alone:
	// Finished with its Done of Total perspectives, the red Checks reviewers
	// refuse the head for, and Why, what a finished review still waits on.
	Review   *StageTrackerWork `json:"review,omitempty"`
	Finished bool              `json:"finished,omitempty"`
	Done     int               `json:"done,omitempty"`
	Total    int               `json:"total,omitempty"`
	Checks   []string          `json:"checks,omitempty"`
	Why      string            `json:"why,omitempty"`
	// WaitingFor is who or what a pull request in progress with nobody on
	// it waits for, to follow "Waiting for": "the author (sam) to mark this
	// draft ready for review" (stage_tracker_waiting_for.go). Empty when
	// nothing recorded names it.
	WaitingFor string `json:"waiting_for,omitempty"`
	// Next is what happens next on the row and when, as a sentence without
	// its full stop: "the hive takes it over in 3h if nothing is pushed".
	// Moving is why a pull request nobody holds is not idle: its checks or a
	// review are running, or it was just pushed (stage_tracker_work_next.go).
	Next   string `json:"next,omitempty"`
	Moving string `json:"moving,omitempty"`
	// Claim is, on a claimed issue with no pull request, what the holder has
	// shown since taking it (stage_tracker_claim_progress.go).
	Claim *StageTrackerClaimProgress `json:"claim,omitempty"`
	// heartbeat is true when the worker's own heartbeat or the hive's busy
	// agent names this item; listed when only the live roster does, which a
	// relay enters the moment it is handed a task (stage_tracker_claim_live.go).
	heartbeat, listed bool
}

// stageTrackerHolder is one candidate for the item's worker.
type stageTrackerHolder struct {
	kind, login, via string
	since            time.Time
	// live is true when a heartbeat says the worker has this item now.
	live bool
	// listed is true when that heartbeat is only the live roster's entry.
	listed bool
}

// stageTrackerWorkOf judges the holders of one item, in order of preference.
// The first that has moved it (or taken it) inside stageTrackerWorkIdleAfter
// is at work; with none, the first holder is named as idle. A person's live
// claim counts as work for as long as it lives, except on a claimed issue with
// no pull request: there the claim itself is what may have stalled, so a person
// too must have moved it, while a worker's heartbeat on it is a sign of work.
func stageTrackerWorkOf(it StageTrackerItem, holders []stageTrackerHolder, now time.Time) *StageTrackerWork {
	progress := stageTrackerLatest(now, it.lastPushAt, it.lastProgressAt)
	push := stageTrackerLatest(now, it.lastPushAt)
	out := &StageTrackerWork{LastPushAt: timePtr(push), LastProgressAt: timePtr(progress)}
	name := func(h stageTrackerHolder) *StageTrackerWork {
		out.Kind, out.Login, out.Via, out.Since = h.kind, h.login, h.via, timePtr(h.since)
		out.heartbeat, out.listed = h.live && !h.listed, h.live && h.listed
		return out
	}
	claimed := stageTrackerIssueWithoutPR(it)
	for _, h := range holders {
		moved := stageTrackerLatest(now, h.since, progress)
		if (claimed && h.live) || (!claimed && h.kind == workKindPerson) || moved.IsZero() || now.Sub(moved) <= stageTrackerWorkIdleAfter {
			out.Active = true
			return name(h)
		}
	}
	if len(holders) > 0 {
		out.Idle = workIdleNoPush
		return name(holders[0])
	}
	if stageTrackerPersonPushed(it) && !push.IsZero() && now.Sub(push) <= stageTrackerPersonPushFresh {
		out.Active = true
		return name(stageTrackerHolder{kind: workKindPerson, via: actorViaPerson, login: strings.TrimSpace(it.Author), since: push})
	}
	out.Idle = workIdleNobody
	return out
}

// stageTrackerIssueWithoutPR reports whether an issue is before PR in progress,
// where a claim is all there is to go by.
func stageTrackerIssueWithoutPR(it StageTrackerItem) bool {
	return it.Kind == "issue" && it.Stage != stagelabels.PRInProgress.Number() && it.Stage != stagelabels.CoveredByPR.Number()
}

// stageTrackerLatest is the newest of the times that are not in the future.
func stageTrackerLatest(now time.Time, times ...time.Time) time.Time {
	var out time.Time
	for _, t := range times {
		if t.After(out) && !t.After(now) {
			out = t
		}
	}
	return out
}

// stageTrackerPersonPushed reports whether a new head on this PR is its human
// author's: not once the hive adopted it or rebases it.
func stageTrackerPersonPushed(it StageTrackerItem) bool {
	return it.Kind == "pr" && it.AuthorKind == authorKindHuman && strings.TrimSpace(it.Author) != "" &&
		it.Stage != trackerNumberAdopted && it.Rebase == nil && it.RebaseMerge == nil
}

// stageTrackerHoldersOf lists who holds a PR (or the issue it closes) now: a
// live clanker, the hive's own busy agent, a contributor's fix task, then the
// claim ledger. A reviewer is not one of them.
func (s *Server) stageTrackerHoldersOf(it StageTrackerItem, status *StatusPayload, workers map[string]stageTrackerWorker) []stageTrackerHolder {
	numbers := []int{it.Number}
	// An issue answers for the pull request it waits on, listed or not.
	for _, lp := range it.LinkedPRs {
		if it.Kind == "issue" && stageTrackerHumanGateOpenLinkedPR(lp) {
			numbers = append(numbers, lp.Number)
		}
	}
	for _, li := range it.LinkedIssues {
		if li.Via == "" && li.Number > 0 {
			numbers = append(numbers, li.Number)
		}
	}
	var out []stageTrackerHolder
	add := func(kind, via, login string, since *time.Time, live bool) {
		login = strings.TrimSpace(login)
		if login == "" || slices.ContainsFunc(out, func(h stageTrackerHolder) bool { return strings.EqualFold(h.login, login) }) {
			return
		}
		h := stageTrackerHolder{kind: kind, via: via, login: login, live: live}
		if since != nil {
			h.since = *since
		}
		out = append(out, h)
	}
	reviews := func(role string) bool { return strings.Contains(strings.ToLower(role), workReviewRole) }
	for _, n := range numbers {
		if h := s.stageTrackerLiveHolderOn(it.Repo, n, status); h != nil && !reviews(h.Role) && !reviews(h.Kind) {
			before := len(out)
			add(workKindClanker, s.stageTrackerLiveHolderVia(h), h.Login, h.Since, true)
			if len(out) > before {
				out[before].listed = h.Source == stageTrackerLiveHolderRosterSource
			}
		}
		if w, ok := stageTrackerWorkerOn(workers, it.Repo, n); ok && !reviews(w.Agent) {
			add(workKindHive, actorViaAgent, w.Agent, timePtr(w.At), true)
		}
	}
	if r := it.Rework; r != nil && r.State == reworkStateInProgress {
		add(workKindClanker, "", r.Actor, r.Since, false)
	}
	for _, n := range numbers {
		c := s.stageTrackerLedgerClaim(it.Repo, n)
		if c == nil {
			continue
		}
		kind := workKindPerson
		switch c.Kind {
		case claims.KindAgent:
			kind = workKindHive
		case claims.KindContributor, claims.KindExternal:
			kind = workKindClanker
		}
		// Only an agent's holder is a role word; a contributor's or a person's
		// is their login, whatever it spells.
		if kind != workKindHive || !reviews(c.Holder) {
			add(kind, stageTrackerClaimVia(c.Kind), c.Holder, timePtr(c.ClaimedAt), false)
		}
	}
	// A claim only GitHub knows (a comment, an assignee) still names a holder,
	// until there is a pull request: an assignee is not somebody working on that.
	if c := it.Claimant; c != nil && stageTrackerIssueWithoutPR(it) {
		kind := map[string]string{claimantKindHiveAgent: workKindHive, claimantKindClanker: workKindClanker}[c.Kind]
		if kind != workKindHive || !reviews(c.Agent) {
			add(nonEmpty(kind, workKindPerson), stageTrackerClaimantActorKind(c), nonEmpty(c.Login, c.Agent), c.Since, false)
		}
	}
	return out
}

// stageTrackerApplyWork sets `work` on every open PR, on the nested mirror of
// a PR the board does not list, and on every issue that is claimed or at "PR in
// progress" (one whose pull request is not linked yet, is elsewhere or is gone).
// stageTrackerRidePR copies a PR's answer to the issue it is drawn under.
func (s *Server) stageTrackerApplyWork(items []StageTrackerItem, status *StatusPayload, now time.Time) {
	workers := stageTrackerWorkersFromStatus(status)
	work := func(it StageTrackerItem) *StageTrackerWork {
		out := stageTrackerWorkOf(it, s.stageTrackerHoldersOf(it, status, workers), now)
		if it.Kind == "pr" {
			out.Review = stageTrackerReviewWorkOf(s.stageTrackerReviewersOf(it, status, workers, now))
		}
		return out
	}
	listed := map[string]bool{}
	key := func(repo string, number int) string { return strings.ToLower(repo) + "#" + strconv.Itoa(number) }
	for i := range items {
		if items[i].Kind == "pr" {
			listed[key(items[i].Repo, items[i].Number)] = true
		}
	}
	for i := range items {
		it := &items[i]
		if it.Stage >= stageTrackerHumanGateTerminal {
			continue
		}
		if stageTrackerCoverMerged(*it) && it.Claimant == nil {
			it.Claimant = stageTrackerIssueClaimant(stageTrackerClaimInputs{Ledger: s.stageTrackerLedgerClaim(it.Repo, it.Number), HiveID: s.configuredHiveID()})
		}
		if it.Kind == "pr" || it.LiveHolder != nil || it.Claimant != nil || it.Stage == stagelabels.Claimed.Number() || it.Stage == stagelabels.PRInProgress.Number() || it.Stage == stagelabels.CoveredByPR.Number() {
			it.Work = work(*it)
			s.stageTrackerApplyClaimProgress(it, now)
		}
		for j := range it.LinkedPRs {
			if lp := &it.LinkedPRs[j]; it.Kind == "issue" && stageTrackerHumanGateOpenLinkedPR(*lp) && !listed[key(it.Repo, lp.Number)] {
				lp.Work = work(stageTrackerLinkedPRRow(it.Repo, *lp))
			}
		}
	}
}

// stageTrackerLinkedPRRow is a nested pull request as the row it would be: what
// the resolver reads of one the board does not list.
func stageTrackerLinkedPRRow(repo string, lp StageTrackerLinkedPR) StageTrackerItem {
	return StageTrackerItem{Repo: repo, Number: lp.Number, Kind: "pr", Stage: lp.Stage, Head: lp.Head, Modifiers: lp.Modifiers,
		Author: lp.Author, AuthorKind: lp.AuthorKind,
		CIActivity: lp.CIActivity, ReviewActivity: lp.ReviewActivity, CodeActivity: lp.CodeActivity, MergeBlocker: lp.MergeBlocker,
		MidFlight: lp.MidFlight, DecisionNeeded: lp.DecisionNeeded, HumanGate: lp.HumanGate, Work: lp.Work}
}

// stageTrackerCoverMerged reports an issue left at 040 with nothing in
// progress: every item it lists was answered by a merged pull request, none is
// open, and the issue is still open. Its stage label keeps it from being
// offered as new work; the row must not claim a pull request is under way.
func stageTrackerCoverMerged(it StageTrackerItem) bool {
	return it.Kind == "issue" && it.Stage == stagelabels.CoveredByPR.Number() && stageengine.ReasonIsRemainderCovered(it.Reason) &&
		it.BlockedOnPR == nil && !it.WaitingOnPR && !it.Mirrored && !slices.ContainsFunc(it.LinkedPRs, stageTrackerHumanGateOpenLinkedPR)
}

// stageTrackerInProgressUnworked is the consistency rule: the row reads "PR in
// progress" and nobody is working on it. A draft is expected to rest.
func stageTrackerInProgressUnworked(it StageTrackerItem, simple StageTrackerSimple) bool {
	return it.Kind == "pr" && simple.Stage == simpleStagePR && !simple.parked() && it.Work != nil && !it.Work.Active && !slices.Contains(it.Modifiers, modDraft)
}
