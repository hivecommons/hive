package dashboard

import (
	"slices"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

// Who is reviewing it now.
//
// "Review" is a column like "PR in progress": a row stays there while nobody
// reviews. `work.review` is the same answer for that chevron. A reviewer counts
// here and never in `work` itself, which is about who changes the PR.

// Why nobody counts as reviewing (StageTrackerWork.Idle on `work.review`).
const (
	workIdleNoReviewer = "no-reviewer" // waits for one, or for the one asked to start
	workIdlePerson     = "person"      // this hive asks no reviewer: a person must
	workIdleWaitsCI    = "ci"          // reviewers start once CI reports
	workIdleRedCheck   = "red-check"   // the review lane refuses a head with a red check
	workIdleReviewed   = "reviewed"    // the review is finished
	workIdleDecision   = "decision"    // a person's answer is what is owed
)

// reviewFinishedStates are the review states with nothing left to review.
var reviewFinishedStates = []string{reviewStateApproved, reviewStateChangesRequested, reviewStateHumanDecision}

// stageTrackerReviewersOf lists who is reviewing the PR's current head now: a
// contributor's reviewer (a review-lane claim, a presence heartbeat or a relay
// on the roster, each live by its own lease), the hive's own reviewer, then a
// person who left a review on this head inside stageTrackerPersonPushFresh. A
// claim that names no head counts when it was taken after the last push.
func (s *Server) stageTrackerReviewersOf(it StageTrackerItem, status *StatusPayload, workers map[string]stageTrackerWorker, now time.Time) []stageTrackerHolder {
	var out []stageTrackerHolder
	// live is true for what only this running process knows, not for a claim on
	// record.
	add := func(kind, via, login, head string, since time.Time, live bool) {
		login = strings.TrimSpace(login)
		onHead := since.IsZero() || !since.Before(it.lastPushAt)
		if strings.TrimSpace(head) != "" {
			onHead = review.SameHeadSHA(head, it.Head)
		}
		if login != "" && onHead {
			out = append(out, stageTrackerHolder{kind: kind, via: via, login: login, since: since, live: live})
		}
	}
	// A heartbeat names the head; the lane claim beside it does not.
	heads := map[string]string{}
	for _, rec := range s.workerPresence().reviewClaims(it.Repo, it.Number) {
		if !s.presenceClaimAuthorized(rec) {
			continue
		}
		for _, item := range rec.Items {
			if item.Number == it.Number && laneRepoMatches(item.Repo, it.Repo) && strings.EqualFold(strings.TrimSpace(item.Kind), trackerReviewPresenceKind) {
				since := item.Since
				if since.IsZero() {
					since = rec.Since
				}
				heads[strings.ToLower(rec.Login)] = item.HeadSHA
				add(workKindClanker, actorViaWorker, rec.Login, item.HeadSHA, since, true)
			}
		}
	}
	for _, c := range s.clankerLaneClaims().liveReviewClaims(it.Repo, it.Number) {
		login, instance := splitLaneClaimHolder(c.Holder)
		add(workKindClanker, s.stageTrackerLaneHolderVia(login, instance), login, heads[strings.ToLower(login)], c.ClaimedAt, false)
	}
	if status != nil {
		for _, a := range status.ClankerAgents {
			if a.NotAuthorized || !strings.EqualFold(strings.TrimSpace(a.Role), trackerReviewPresenceRole) {
				continue
			}
			for _, item := range a.Items {
				if item.Number != it.Number || !laneRepoMatches(item.Repo, it.Repo) || externalWorkerPresenceTerminalStates[strings.ToLower(strings.TrimSpace(item.State))] {
					continue
				}
				since, _ := time.Parse(time.RFC3339, nonEmpty(item.ClaimedAt, item.Since))
				add(workKindClanker, actorViaRelay, a.Login, item.HeadSHA, since, true)
			}
		}
	}
	// The dispatch ledger's reviewer, seen at work on this head.
	if a := it.ReviewActivity; a != nil && a.Active && strings.Contains(a.Source, "current-worker") {
		since := time.Time{}
		if a.Since != nil {
			since = *a.Since
		}
		add(workKindHive, actorViaAgent, a.Actor, a.Head, since, true)
	}
	if w, ok := stageTrackerWorkerOn(workers, it.Repo, it.Number); ok && strings.Contains(strings.ToLower(w.Agent), workReviewRole) {
		add(workKindHive, actorViaAgent, w.Agent, "", w.At, true)
	}
	if p := it.personReview; p.login != "" && !strings.EqualFold(p.login, it.Author) && !p.since.After(now) && now.Sub(p.since) <= stageTrackerPersonPushFresh {
		out = append(out, p)
	}
	return out
}

// stageTrackerPersonReview is the newest review a person left on the PR's
// current head, a plain comment included. GitHub shows a review somebody has
// started and not submitted to that person alone, so it cannot count.
func stageTrackerPersonReview(pr github.PullRequest) stageTrackerHolder {
	f := pr.Protection
	if f == nil || f.LastHumanReviewCommit == "" || !review.SameHeadSHA(f.LastHumanReviewCommit, pr.HeadSHA) {
		return stageTrackerHolder{}
	}
	return stageTrackerHolder{kind: workKindPerson, via: actorViaPerson, login: f.LastHumanReviewBy, since: f.LastHumanReviewAt}
}

// stageTrackerReviewWorkOf is `work.review` before the row is resolved: the
// first reviewer, or nobody yet.
func stageTrackerReviewWorkOf(reviewers []stageTrackerHolder) *StageTrackerWork {
	if len(reviewers) == 0 {
		return &StageTrackerWork{Idle: workIdleNoReviewer}
	}
	r := reviewers[0]
	return &StageTrackerWork{Active: true, Kind: r.kind, Login: r.login, Via: r.via, Since: timePtr(r.since), heartbeat: r.live}
}

// stageTrackerReviewIdle says why nobody is reviewing a resolved PR row.
func stageTrackerReviewIdle(it StageTrackerItem, simple StageTrackerSimple) {
	if it.Work == nil || it.Work.Review == nil || it.Work.Review.Active {
		return
	}
	a := StageTrackerActivity{}
	if stageTrackerHumanGateOnHead(it.ReviewActivity, it.Head) {
		a = *it.ReviewActivity
	}
	w := &StageTrackerWork{Idle: workIdleNoReviewer}
	finished := slices.Contains(reviewFinishedStates, a.State) || a.PerspectivesTotal > 0 && a.PerspectivesDone >= a.PerspectivesTotal
	if finished {
		w.Done, w.Total = a.PerspectivesDone, a.PerspectivesTotal
	}
	ciRuns := stageTrackerHumanGateOnHead(it.CIActivity, it.Head) && (it.CIActivity.State == "running" || it.CIActivity.State == "queued")
	switch {
	case simple.NeedsDecision:
		w.Idle, w.Finished = workIdleDecision, finished
	case finished:
		w.Idle, w.Finished, w.Why = workIdleReviewed, true, stageTrackerReviewedWaits(it, a, simple)
	case len(it.reviewRefusedChecks) > 0:
		w.Idle, w.Checks = workIdleRedCheck, it.reviewRefusedChecks
	case a.State == reviewStateWaitingCI || ciRuns:
		w.Idle = workIdleWaitsCI
	case it.reviewByPerson:
		w.Idle = workIdlePerson
	default:
		w.Since = a.Since
		if a.State == reviewClaimedStateAssigned {
			w.Login = strings.TrimSpace(a.Actor)
		}
	}
	it.Work.Review = w
}

// stageTrackerReviewedWaits is what a finished review leaves the row waiting
// on, "" when nothing on the row names it.
func stageTrackerReviewedWaits(it StageTrackerItem, a StageTrackerActivity, simple StageTrackerSimple) string {
	switch {
	case simple.Marker == simpleMarkerHold:
		return nonEmpty(simple.Why, "The pull request is on hold")
	case a.State == reviewStateChangesRequested:
		return "A fix is owed"
	case simple.Fact == simpleFactTrainSlot:
		return "Waiting for a merge train slot"
	case simple.Fact == simpleFactTestingInBatch:
		return simpleTestingInBatchWaits
	case simple.Why != "":
		return simple.Why
	case it.MergeBlocker != nil:
		return strings.TrimSpace(it.MergeBlocker.Text)
	}
	return ""
}

// stageTrackerInReviewUnreviewed is the consistency rule: the row reads
// "Review", no person is asked and nothing marks it, and nobody is reviewing. A
// finished review owes no reviewer: such a row waits for its merge.
func stageTrackerInReviewUnreviewed(it StageTrackerItem, simple StageTrackerSimple) bool {
	return it.Kind == "pr" && simple.Stage == simpleStageReview && !simple.NeedsDecision && !simple.parked() &&
		it.Work != nil && it.Work.Review != nil && !it.Work.Review.Active && !it.Work.Review.Finished
}

// stageTrackerWorkUnanswered names the rule a resolved row breaks when its lit
// chevron is one that says who is on it and the row has no answer. It must be
// zero: the chevron would then draw neither mark.
func stageTrackerWorkUnanswered(it StageTrackerItem) string {
	switch {
	case it.Simple == nil, it.Simple.parked(): // hold and blocked are their own states
	case it.Simple.Stage == simpleStagePR && it.Work == nil:
		return conflictRuleWorkUnanswered
	case it.Simple.Stage == simpleStageClaimed && it.Work == nil:
		return conflictRuleClaimUnanswered
	case it.Simple.Stage == simpleStageReview && (it.Work == nil || it.Work.Review == nil):
		return conflictRuleReviewUnanswered
	}
	return ""
}
