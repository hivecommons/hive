package dashboard

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/decisionpolicy"
	"github.com/hivecommons/hive/pkg/delegatedecision"
	"github.com/hivecommons/hive/pkg/escalation"
	"github.com/hivecommons/hive/pkg/gfi"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/worksource"
	"github.com/hivecommons/hive/pkg/writeback"
)

// A row whose only button would be "Let hive decide" does not ask
// (hivecommons/hive#28269). There is nothing for a person to approve and no
// question only a person can answer, so the hive takes the step it would
// recommend on its next sweep: the same facts through the same planner the
// button uses, executed the same way. It does so only where that step sends the
// item back to be worked on or takes the pull request over
// (delegatedecision.OwnStep), and again after a growing pause while the item
// comes back (prRetryPause). Any other answer is kept on the record and the row
// asks, with that answer.

const (
	// autoActionKindDecided is the kind of such a step.
	autoActionKindDecided = "decided"
	// loneAskIssueHead stands in for the head of an issue, which has none.
	loneAskIssueHead = "issue"
	// loneAskDeclinedLead opens the hive's own answer on a row that asks.
	loneAskDeclinedLead = " The hive would not do this by itself: "
	// loneAskNoAnswer is that answer where there is none to quote.
	loneAskNoAnswer = "it found no step it may take here"
)

// workerQuestionRE are the words with which a note leaves the next step to a
// person.
var workerQuestionRE = regexp.MustCompile(`(?i)\?|\b(?:needs?|requires?|awaits?|awaiting|waits? for|waiting for|waiting on|up to)\s+(?:an?\s+|the\s+)?(?:person|human|maintainer|owner|operator|admin|decision)\b`)

// workerNoteAsks reports a worker's note that asks something a person must
// answer, as opposed to one that says how far it got.
func workerNoteAsks(note string) bool {
	return decisionpolicy.IsOwnerAction(note) || workerQuestionRE.MatchString(note)
}

// personDecidedAt is itemDecidedAt without what the hive decided by itself, so
// the hive's own step never hands a head a fresh limit. The recorded directions
// are read through repoItemDecisionChangeRequests, the same store the dashboard
// writes them in.
func (s *Server) personDecidedAt(repo string, number int) time.Time {
	repo = s.canonicalLaneRepo(repo)
	at, hiveID := time.Time{}, s.delegateHiveID()
	if req, ok := repoItemDecisionChangeRequests().NewestByPerson(repo, number); ok {
		at = req.RecordedAt
	}
	for _, a := range s.operatorActions().List(repo, number) {
		if _, moved := nextStepMoves[a.Rule]; moved && a.Outcome == operatorActionOutcomeApplied && a.At.After(at) && !strings.EqualFold(a.Actor, hiveID) {
			at = a.At
		}
	}
	return at
}

// loneAskHead is the head a lone ask waits on: the pull request's own, or the
// loneAskIssueHead stand-in for an issue, which has no head of its own.
func loneAskHead(it StageTrackerItem) string {
	if it.Kind == "issue" {
		return loneAskIssueHead
	}
	return it.Head
}

// loneDelegate reports a row that would ask with "Let hive decide" as its only
// button.
func loneDelegate(row StageTrackerSimple) bool {
	return row.NeedsDecision && !row.NoDelegate && row.Approve == "" && row.Answer == "" && len(row.Actions) == 0 &&
		row.Marker == "" && row.WaitsFor == ""
}

// loneAskIsAPersons reports a row that asks something only a person can answer,
// or that a person keeps for themself.
func (s *Server) loneAskIsAPersons(it StageTrackerItem, row StageTrackerSimple) bool {
	if row.Security || row.reviewAsks || row.nextStep != nil || row.Checking || it.OnHold || it.Hold != nil || stageTrackerOnHold(it) ||
		stageTrackerSentinelHeld(it) || parkedPersonOnly(it) || simpleReviewAsksPerson(it) || slices.Contains(it.Modifiers, modUnauthorized) ||
		it.rerunRefused || it.BlockedOwnerReason != "" || it.noProgress != "" || it.ownerWillDo || stageTrackerSupersededAsks(it) {
		return true
	}
	if slices.ContainsFunc(it.Labels, func(l string) bool {
		l = strings.ToLower(strings.TrimSpace(l))
		return l == delegatedecision.LabelHold || l == delegatedecision.LabelDecisionNeeded || l == delegatedecision.LabelNeedsOwner || l == gfi.SkipHumanOnly ||
			l == ownershipLabelReviewerRecommendClose || l == prstage.SupersessionPendingLabel || strings.HasPrefix(l, stagelabels.DoNotMergeLabel)
	}) {
		return true
	}
	if m := it.needsHumanMark; escalation.HasNeedsHumanLabel(it.Labels) && it.Kind == "pr" && (m == nil || m.By != "") {
		return true // a person's, or not known yet not to be one's
	}
	if it.Kind == "issue" {
		if s.contributeHub == nil {
			return false
		}
		key := worksource.Ref{Repo: s.canonicalLaneRepo(it.Repo), Number: it.Number}.Key()
		rec, ok := s.contributeHub.simpleIssueFinding(key, time.Now())
		return ok && !rec.Unmoved && (rec.NeedsDecision || rec.Blocked || workerNoteAsks(rec.Reason))
	}
	if !it.hiveAuthored && !it.authorTrusted && !it.laneTakesAuthor {
		return true // an outside contributor's: the owner's sign-off
	}
	if req, stands := s.standingDirection(it); stands && !req.Delegated {
		return true
	}
	if s.simpleWorkflowsFinding(it) != "" {
		return true
	}
	rec, ok := s.standingNoWork(s.clankerLaneClaims(), it.Repo, it.Number, it.Head)
	return ok && (rec.Outcome == clankerLaneOutcomeSuperseded || rec.Outcome == clankerLaneOutcomeBlocked || workerNoteAsks(rec.Reason))
}

// loneAskComing reports a row that would show "Let hive decide" alone and whose
// next step the hive takes itself. Until its sweep comes round it asks nothing.
func (s *Server) loneAskComing(it StageTrackerItem, row StageTrackerSimple) bool {
	_, on := s.prTakeoverLimit()
	head := loneAskHead(it)
	if !loneDelegate(row) || !s.simpleWorkflow() || !on || head == "" || s.loneAskIsAPersons(it, row) || !s.autoActionEnabled() ||
		s.deps.GHClient == nil || s.deps.GHClient.GoGitHub() == nil {
		return false
	}
	if s.forkPushOwed(it) {
		if how, _ := s.forkStepFor(it, time.Now()); how == takeoverNone {
			return false // nobody connected can carry this fork on
		}
	}
	repo := s.canonicalLaneRepo(it.Repo)
	if !strings.Contains(repo, "/") || !s.delegateDecisionEnabled(repo) {
		return false
	}
	if _, paused := s.repoWritesPaused(repo); paused {
		return false
	}
	if s.oneRuleMode() != config.OneRuleModeOff {
		// The one rule knows an ask of its own (security, an untrusted author,
		// a kind the hive may not merge): that one is a person's.
		it.Simple = &row
		if o := s.oneRuleSettings().Resolve(stageTrackerAskFacts(it), stageTrackerAskTried(it)); o.Asks() || o.State == askpolicy.StateOwnerWait {
			return false
		}
	}
	rec, ok := s.stageStoreOrShared().Get(stagelabels.Key(repo, it.Number))
	t := rec.TakeoverOf(head, s.personDecidedAt(repo, it.Number))
	return ok && t.Declined == ""
}

// loneAskDueAt is when the hive takes its next own step on head, zero for at
// once.
func (s *Server) loneAskDueAt(t stagelabels.WorkerTakeover) time.Time {
	if limit, _ := s.prTakeoverLimit(); t.Count > 0 && t.Count >= limit {
		return t.At.Add(s.prRetryPause(t.Count - limit + 1))
	}
	return time.Time{}
}

// stageTrackerSettleLoneAsk takes the ask off a row the hive goes on with, and
// puts the hive's own answer on one it does not.
func (s *Server) stageTrackerSettleLoneAsk(it *StageTrackerItem, row *StageTrackerSimple) {
	it.loneAsk, it.retryAt = false, time.Time{}
	if !loneDelegate(*row) || !s.simpleWorkflow() {
		return
	}
	repo := s.canonicalLaneRepo(it.Repo)
	rec, _ := s.stageStoreOrShared().Get(stagelabels.Key(repo, it.Number))
	t := rec.TakeoverOf(loneAskHead(*it), s.personDecidedAt(repo, it.Number))
	if s.loneAskComing(*it, *row) {
		it.retryAt = s.loneAskDueAt(t)
		it.loneAsk, it.takeoverDue, it.DecisionNeeded, it.workerFinding = true, true, nil, ""
		it.NeedsHuman, it.NeedsHumanWhy = false, nil
		row.NeedsDecision, row.SendBack, row.Why, row.WhyFull = false, false, simpleHeldTakeover+".", ""
		if row.Fact == simpleFactStuck {
			row.Fact = row.stuckOn
		}
		if row.Fact == simpleFactPassed || row.Fact == simpleFactNotStarted || row.Fact == simpleFactNotFinished {
			row.Fact = "" // the row is work in progress, not a review
		}
		return
	}
	if why := t.Declined; why != "" && !strings.Contains(row.Why, loneAskDeclinedLead) {
		row.Why = strings.TrimSpace(row.Why) + loneAskDeclinedLead + why
	}
}

// takeLoneAsks carries out the hive's own step on the rows
// stageTrackerSettleLoneAsk marked, and returns how many it acted on.
func (s *Server) takeLoneAsks(ctx context.Context, items []StageTrackerItem, store *stagelabels.Store, now time.Time) int {
	acted := 0
	for _, it := range items {
		if ctx.Err() != nil || acted >= stallFallbackMaxPerSweep {
			break
		}
		if !it.loneAsk || it.Simple == nil || it.Simple.Checking || it.Simple.Unread || !s.simpleReworkUnheld(it, now) {
			continue
		}
		rec, ok := store.Get(stagelabels.Key(s.canonicalLaneRepo(it.Repo), it.Number))
		if t := rec.TakeoverOf(loneAskHead(it), s.personDecidedAt(it.Repo, it.Number)); !ok || t.Declined != "" || t.At.Equal(now) || now.Before(s.loneAskDueAt(t)) {
			continue // not due, or this sweep went on with it already
		}
		if s.takeLoneAsk(ctx, it, store, now) {
			acted++
		}
	}
	return acted
}

// takeLoneAsk works out what "Let hive decide" would do for one row and does
// it. It reports whether it wrote to the forge.
func (s *Server) takeLoneAsk(ctx context.Context, it StageTrackerItem, store *stagelabels.Store, now time.Time) bool {
	repo, head := s.canonicalLaneRepo(it.Repo), loneAskHead(it)
	key, since := stagelabels.Key(repo, it.Number), s.personDecidedAt(repo, it.Number)
	if s.forkPushOwed(it) {
		// A direction reaches nobody on a branch no worker may push to.
		if how, _ := s.forkStepFor(it, now); how != takeoverNone {
			report, _ := s.standingNoWork(s.clankerLaneClaims(), repo, it.Number, it.Head)
			return s.simpleTakeOver(ctx, it, report, how, store, now)
		}
	}
	// A read that fails is tried again on the next sweeps, not for ever.
	failed := func(what string, err error) bool {
		s.logger.Warn("simple workflow: "+what, "repo", repo, "number", it.Number, "error", err)
		if first := store.NoteTakeoverTried(key, head, since, now); !first.IsZero() && now.Sub(first) >= s.simpleTakeoverWait() {
			store.NoteTakeoverDeclined(key, head, loneAskNoAnswer, since, now)
		}
		return false
	}
	in, err := s.gatherDelegatedInput(ctx, repo, it.Number, it.Kind, delegatedDecisionRequest{Type: it.Kind, Reason: it.Reason, Caption: it.Caption, Head: it.Head})
	if err != nil {
		return failed("the item could not be read for the hive's own decision", err)
	}
	if string(in.Kind) != it.Kind || it.Kind == "pr" && !strings.EqualFold(strings.TrimSpace(in.HeadSHA), it.Head) {
		return false // the row is about another head: the next build reads it
	}
	plan := delegatedecision.Run(in)
	adopts := plan.Verdict == delegatedecision.VerdictAdoptSupersede
	if !delegatedecision.OwnStep(in, plan) || !s.loneAskWriteAllowed(repo, in) ||
		adopts && (!s.stageAdoptionEnabled() || s.stageTrackerMaintainerPolicy() != config.AdoptionMaintainerPolicyAdopt) {
		why := workerFindingText(plan.Text)
		if why == "" {
			why = loneAskNoAnswer
		}
		store.NoteTakeoverDeclined(key, head, why, since, now)
		s.invalidateStageTrackerCache()
		s.logger.Info("simple workflow: the hive has no step of its own here, its owner is asked", "repo", repo, "number", it.Number, "head", it.Head, "rule", plan.Rule, "verdict", string(plan.Verdict))
		return false
	}
	// Counted before it is taken, so no failed write hands out a second one.
	count, ok := store.NoteWorkerTakeover(key, head, since, now)
	if !ok {
		return false
	}
	hiveID, ledger, what := s.delegateHiveID(), s.operatorActions(), workerFindingText(plan.Text)
	if err := ledger.Record(repo, it.Number, OperatorAction{
		Action: operatorActionLetHiveDecide, Actor: hiveID, At: now, HeadSHA: it.Head, Stage: it.Stage,
		Note:    autoActionNotePrefix + autoActionKindDecided + ": " + what,
		Outcome: operatorActionOutcomePending, Detail: delegatedDecidedDetail(string(plan.Verdict), plan.Rule), Verdict: string(plan.Verdict), Rule: plan.Rule,
	}); err != nil {
		return failed("the hive's own decision was not taken: the operator action ledger could not be written", err)
	}
	notes, execErr := s.executeDelegatedDecisionAs(ctx, in, plan, hiveID, false, true)
	outcome, detail, action := operatorActionOutcomeApplied, delegatedDecidedDetail(string(plan.Verdict), plan.Rule), auditAutoAction
	if execErr != nil {
		outcome, detail, action = operatorActionOutcomeFailed, execErr.Error(), auditAutoAction+"_failed"
	}
	if _, err := ledger.SettleDecision(repo, it.Number, operatorActionLetHiveDecide, outcome, detail, string(plan.Verdict), plan.Rule); err != nil {
		s.logger.Warn("operator action ledger write failed", "path", operatorActionsPath, "error", err)
	}
	if s.audit != nil {
		s.audit.LogRecord(hiveID, action, auditDetail("repo", repo, "number", strconv.Itoa(it.Number), "head", it.Head, "kind", autoActionKindDecided, "what", what,
			"count", strconv.Itoa(count), "rule", plan.Rule, "decision", plan.Text), "", repo, it.Number)
	}
	s.delegatedJobs.plans.forget(repo, it.Number)
	s.invalidateStageTrackerCache()
	if execErr != nil {
		s.logger.Warn("simple workflow: the hive's own decision failed", "repo", repo, "number", it.Number, "error", execErr)
		return true
	}
	if it.Kind == "pr" {
		// The item starts over, as it does when its owner sends it back.
		if rec, standing := s.clankerLaneClaims().noWorkAtHead(repo, it.Number, it.Head); standing {
			s.clankerLaneClaims().takeOverNoWork(repo, it.Number, rec)
		}
		store.SetReworkRequeue(key, stagelabels.ReworkRequeue{})
	} else if s.contributeHub != nil {
		s.contributeHub.simpleForgetIssueTurns(worksource.Ref{Repo: repo, Number: it.Number}.Key())
	}
	s.logger.Info("simple workflow: the hive decided by itself", "repo", repo, "number", it.Number, "head", it.Head, "rule", plan.Rule, "verdict", string(plan.Verdict), "count", count, "notes", strings.Join(notes, "; "))
	return true
}

// loneAskWriteAllowed asks the write-back gate, as autoActionWriteAllowed does,
// for a pull request or an issue.
func (s *Server) loneAskWriteAllowed(repo string, in delegatedecision.Input) bool {
	if in.Kind == delegatedecision.KindPR {
		return s.autoActionWriteAllowed(repo, in)
	}
	item := writeback.Item{Number: in.Number, Author: in.Author, HiveAuthored: in.HiveAuthored, Labels: in.Labels}
	return s.deps.GHClient.WritebackGate().Decide(repo, item, writeback.KindNeedsDecisionComment).Allowed
}
