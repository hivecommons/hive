package dashboard

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/delegatedecision"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/writeback"
)

// The hive does not ask a person for a step it may take itself.
//
// The owner pressed "Let hive decide" on three pull requests in a row, and
// each time the hive answered "send it back to get CI green". It had parked
// each of them for him first: a check was cut off or the branch conflicted, a
// worker reported that there was nothing it could change, and the simple
// workflow put needs-human on the pull request. The answer was the only step
// there was, and the hive already knew it.
//
// So before the simple workflow asks about a pull request
// (simpleParkUnmoved), it works out the plan "Let hive decide" would make:
// the same facts (gatherDelegatedInput) through the same pure planner
// (delegatedecision.Run). Where that plan is on the closed list of steps that
// approve nothing and can be undone (delegatedecision.AutoAction), the hive
// carries it out through the same executor the button uses
// (executeDelegatedDecision) and does not ask. Any other plan, and anything
// on a pull request a person holds, asks as before.
//
// Bounded: at most auto_merge.ci_rerun.max_per_head steps on one head, counted
// in the operator action ledger on disk before the step is taken, so neither a
// restart nor a failed write hands a head a fresh budget. After that the owner
// is asked, with the finding, as before.
//
// Recorded: every step is one let-hive-decide entry in the operator action
// ledger with the hive as its actor and a note that starts "auto-action:",
// and one audit entry (auditAutoAction). The row carries the newest one on
// its current head as `auto_action`. What the step posts on the pull request
// says the hive decided with nobody asked, and mentions nobody for it: the
// hive's ID is not a GitHub login.
//
// Gated: the step is a write nobody asked for, so the write-back gate decides
// (autoActionWriteAllowed), beside the repository's pause and the delegate's
// own switch. Where GitHub refuses the hive a workflow re-run and a worker
// said the head only needs one, nothing is sent back: a person re-runs it.
//
// The fourth step of the rule, re-running CI that ended without a verdict, is
// taken by the stage pass (pkg/github/automerge, ci_head_rerun.go). This file
// tells that pass which heads to look at (publishCutOffHeads) and records
// the re-runs it started (recordCIHeadReruns).
//
// Switch: the before_asking key of the auto_merge.ci_rerun block, on unless
// set to false.

const (
	// auditAutoAction is the audit action of a step the hive took by itself
	// instead of asking a person.
	auditAutoAction = "hive_auto_action"
	// autoActionNotePrefix opens the note of the ledger entry of such a step;
	// the step's kind follows it.
	autoActionNotePrefix = "auto-action:"
	// autoActionReasonPrefix opens the reason the row carries for it.
	autoActionReasonPrefix = "auto-action:"
	// autoActionKindCIRerun is the kind of a CI re-run, beside the kinds of
	// delegatedecision.AutoActionKinds.
	autoActionKindCIRerun = "ci-rerun"
)

// StageTrackerAutoAction is the newest step the hive took by itself on the
// row's current head instead of asking a person.
type StageTrackerAutoAction struct {
	// Kind is rebase, ci-green, fix-lane, ci-rerun, takeover or decided.
	Kind string `json:"kind"`
	// Reason is "auto-action:<kind>".
	Reason string `json:"reason"`
	// Text says what the hive did: "Hive: sent back to rebase onto the base".
	Text string `json:"text"`
	// Checks names the workflow runs a ci-rerun started again.
	Checks []string  `json:"checks,omitempty"`
	Head   string    `json:"head"`
	At     time.Time `json:"at"`
	// Count is how many send-backs the head has had and Max how many it may
	// have before the owner is asked; both are 0 for a ci-rerun, whose bound
	// is GitHub's run attempt.
	Count int `json:"count,omitempty"`
	Max   int `json:"max,omitempty"`
}

// autoActionText says in a few words what a step did.
func autoActionText(kind string, checks []string) string {
	switch kind {
	case string(delegatedecision.AutoActionRebase):
		return "Hive: sent back to rebase onto the base"
	case string(delegatedecision.AutoActionCIGreen):
		return "Hive: sent back to make CI green"
	case string(delegatedecision.AutoActionFixLane):
		return "Hive: handed back to the fix lane"
	case autoActionKindTakeover:
		return "Hive: offered to another worker"
	case autoActionKindDecided:
		return "Hive: took its own next step"
	case autoActionKindCIRerun:
		if len(checks) == 0 {
			return "Hive: re-ran the red CI runs"
		}
		return "Hive: re-ran " + strings.Join(checks, ", ")
	}
	return "Hive: " + kind
}

// autoActionEnabled reports whether the hive takes the steps it may take
// itself instead of asking for them.
func (s *Server) autoActionEnabled() bool {
	return s != nil && s.deps != nil && s.deps.Config != nil && s.deps.Config.AutoMerge.CIRerun.ActsBeforeAsking()
}

// autoActionMaxPerHead is how many steps one head gets before the owner is
// asked: the re-run bound, so one number says how often the hive tries by
// itself.
func (s *Server) autoActionMaxPerHead() int {
	return s.deps.Config.AutoMerge.CIRerun.EffectiveMaxPerHead()
}

// autoActionKindOf reads the kind out of a ledger entry the hive wrote for a
// step it took by itself; ok is false for every other entry.
func autoActionKindOf(a OperatorAction) (string, bool) {
	rest, ok := strings.CutPrefix(a.Note, autoActionNotePrefix)
	if !ok || a.Action != operatorActionLetHiveDecide {
		return "", false
	}
	kind, _, _ := strings.Cut(rest, ":")
	return strings.TrimSpace(kind), true
}

// autoActionsOnHead lists the ledger entries of the steps the hive took by
// itself on repo#number at head, oldest first. A failed step counts: its
// comment may have been posted.
func autoActionsOnHead(actions []OperatorAction, head string) []OperatorAction {
	var out []OperatorAction
	for _, a := range actions {
		if _, ok := autoActionKindOf(a); ok && head != "" && strings.EqualFold(a.HeadSHA, head) {
			out = append(out, a)
		}
	}
	return out
}

// simpleActBeforeAsking takes, for a pull request the simple workflow is about
// to ask its owner about, the step "Let hive decide" would answer with, when
// that step is on the closed list. It reports whether it took one: the caller
// then does not ask. standing says whether rec is a worker's finding on the
// head.
func (s *Server) simpleActBeforeAsking(ctx context.Context, it StageTrackerItem, rec clankerLaneNoWork, standing bool, store *stagelabels.Store, now time.Time) bool {
	if !s.autoActionEnabled() || it.Kind != "pr" || it.Number <= 0 || it.Head == "" || s.deps.GHClient == nil || s.deps.GHClient.GoGitHub() == nil {
		return false
	}
	// Only a finding another turn can answer. "Somebody else's pull request
	// carries this" asks whether to close, and no worker can push to a branch
	// that is not writable.
	if standing && rec.Outcome != clankerLaneOutcomeNoWorkNeeded && rec.Outcome != clankerLaneOutcomeUnmoved {
		return false
	}
	// A person's hold, a person's question and a person-only park stay theirs.
	if it.OnHold || it.Hold != nil || stageTrackerOnHold(it) || it.SentinelAlert || delegatedecision.AutoActionHeld(it.Labels) ||
		parkedPersonOnly(it) || simpleParkOtherQuestion(it) {
		return false
	}
	repo := s.canonicalLaneRepo(it.Repo)
	if !strings.Contains(repo, "/") || !s.delegateDecisionEnabled(repo) {
		return false
	}
	if _, paused := s.repoWritesPaused(repo); paused {
		return false
	}
	ledger := s.operatorActions()
	taken, limit := len(autoActionsOnHead(ledger.List(repo, it.Number), it.Head)), s.autoActionMaxPerHead()
	if taken >= limit {
		return false
	}
	in, err := s.gatherDelegatedInput(ctx, repo, it.Number, "pr", delegatedDecisionRequest{Type: "pr", Reason: it.Reason, Caption: it.Caption, Head: it.Head})
	if err != nil {
		s.logger.Debug("simple workflow: no plan before asking: the pull request could not be read", "repo", repo, "number", it.Number, "error", err)
		return false
	}
	if in.Kind != delegatedecision.KindPR || !strings.EqualFold(strings.TrimSpace(in.HeadSHA), it.Head) {
		// The plan would be for another head than the one the row asks about.
		return false
	}
	plan := delegatedecision.Run(in)
	kind, ok := delegatedecision.AutoAction(in, plan)
	if !ok {
		return false
	}
	// The step writes to a pull request with nobody having asked for it, so
	// the write-back gate decides, as for the hive's other unasked notes.
	if !s.autoActionWriteAllowed(repo, in) {
		return false
	}
	// The worker said the head needs no change, only a re-run, and GitHub
	// refuses the hive that re-run: another worker's turn cannot make CI
	// green either. A person re-runs it, so the person is asked.
	if kind == delegatedecision.AutoActionCIGreen && standing && rec.Outcome == clankerLaneOutcomeNoWorkNeeded && s.ciRerunRefused(it, repo) {
		return false
	}
	hiveID := s.delegateHiveID()
	text := autoActionText(string(kind), nil)
	// The step is counted before it is taken, in the ledger on disk: a step
	// that cannot be counted is not taken, so no restart and no failed write
	// hands a head more steps than its bound.
	entry := OperatorAction{
		Action: operatorActionLetHiveDecide, Actor: hiveID, At: now, HeadSHA: it.Head, Stage: it.Stage,
		Note:    autoActionNotePrefix + string(kind) + ": " + text,
		Outcome: operatorActionOutcomePending, Detail: delegatedDecidedDetail(string(plan.Verdict), plan.Rule),
		Verdict: string(plan.Verdict), Rule: plan.Rule,
	}
	if err := ledger.Record(repo, it.Number, entry); err != nil {
		s.logger.Warn("simple workflow: step before asking not taken: the operator action ledger could not be written", "path", operatorActionsPath, "repo", repo, "number", it.Number, "error", err)
		return false
	}
	notes, execErr := s.executeDelegatedDecisionAs(ctx, in, plan, hiveID, false, true)
	auditAction := auditAutoAction
	detail := []string{"repo", repo, "number", strconv.Itoa(it.Number), "head", it.Head, "kind", string(kind), "what", text,
		"count", fmt.Sprintf("%d/%d", taken+1, limit), "rule", plan.Rule, "decision", plan.Text}
	outcome, outcomeDetail := operatorActionOutcomeApplied, entry.Detail
	if execErr != nil {
		outcome, outcomeDetail = operatorActionOutcomeFailed, execErr.Error()
		auditAction += "_failed"
		detail = append(detail, "error", execErr.Error())
	}
	if _, err := ledger.SettleDecision(repo, it.Number, operatorActionLetHiveDecide, outcome, outcomeDetail, string(plan.Verdict), plan.Rule); err != nil {
		s.logger.Warn("operator action ledger write failed", "path", operatorActionsPath, "error", err)
	}
	if s.audit != nil {
		s.audit.LogRecord(hiveID, auditAction, auditDetail(detail...), "", repo, it.Number)
	}
	s.delegatedJobs.plans.forget(repo, it.Number)
	s.invalidateStageTrackerCache()
	if execErr != nil {
		// Part of the step may be on GitHub already. It counted against the
		// head's bound, and the next sweep tries again or asks.
		s.logger.Warn("simple workflow: the step taken before asking failed", "repo", repo, "number", it.Number, "head", it.Head, "kind", string(kind), "error", execErr)
		return true
	}
	// The pull request starts over, as it does when its owner sends it back:
	// the finding is answered and the turns are counted anew.
	claims := s.clankerLaneClaims()
	if cur, ok := claims.noWorkAtHead(repo, it.Number, it.Head); ok {
		claims.liftNoWork(repo, it.Number, cur)
	}
	store.SetReworkRequeue(stagelabels.Key(repo, it.Number), stagelabels.ReworkRequeue{})
	s.logger.Info("simple workflow: step taken instead of asking", "repo", repo, "number", it.Number, "head", it.Head,
		"kind", string(kind), "rule", plan.Rule, "count", taken+1, "max", limit, "notes", strings.Join(notes, "; "))
	return true
}

// autoActionWriteAllowed asks the write-back gate whether the hive may post a
// decision nobody asked for on this pull request. The hive's own pull request,
// and one it adopted in place, is its own item; any other needs what the gate
// asks of a needs-decision note (the level, and the review opt-in label unless
// the repository's mode is full). A repository whose mode allows no comment
// refuses it for every pull request.
func (s *Server) autoActionWriteAllowed(repo string, in delegatedecision.Input) bool {
	gh := s.deps.GHClient
	if gh == nil {
		return false
	}
	own := in.HiveAuthored || in.AdoptedByHive || (in.Author != "" && gh.IsHiveAuthorLogin(in.Author))
	item := writeback.Item{Number: in.Number, IsPR: true, Author: in.Author, HiveAuthored: own, Labels: in.Labels}
	return gh.WritebackGate().Decide(repo, item, writeback.KindNeedsDecisionComment).Allowed
}

// ciRerunRefused reports that GitHub refuses the hive a workflow re-run on the
// row's repository: the stage pass parked the head for it, or the client was
// refused within the last hour.
// A head whose checks failed again after a re-run is a worker's whatever the
// repository allows: another re-run would not answer it.
func (s *Server) ciRerunRefused(it StageTrackerItem, repo string) bool {
	if len(ghpkg.CIFailedAgainAt(repo, it.Number, it.Head)) > 0 {
		return false
	}
	if strings.TrimSpace(it.Reason) == prstage.StageReasonUnauthorizedPrefix+prstage.UnauthorizedStepRerunCI {
		return true
	}
	return s.deps.GHClient != nil && s.deps.GHClient.CIRerunRefused(repo)
}

// prRedOnlyCutOff reports a listed pull request whose checks all finished,
// with at least one red and every red one ended without a verdict (cancelled,
// timed out, stale): none failed, none waits for a maintainer's approval and
// none failed to start. The check needs-human itself keeps red is left out.
func prRedOnlyCutOff(pr ghpkg.PullRequest) bool {
	a := pr.CIActivity
	if pr.HeadSHA == "" || pr.CIChecksRunning || a == nil || !strings.EqualFold(a.Head, pr.HeadSHA) {
		return false
	}
	cut := 0
	for _, c := range a.Checks {
		if c.State != "completed" {
			return false
		}
		if !ghpkg.CheckConclusionIsRed(c.Conclusion) || ghpkg.IsHeldPolicyCheck(pr.Labels, c.Name) {
			continue
		}
		switch c.Conclusion {
		case "cancelled", "timed_out", "stale":
			cut++
		default:
			return false
		}
	}
	return cut > 0
}

// publishCutOffHeads hands the stage pass the heads whose red checks were all
// cut off, read off the pull request listing. The pass judges the runs
// themselves before it re-runs anything (github.Client.RerunCutOffHead); this
// only keeps it from listing the runs of every red head. With the re-run
// switched off the set is empty.
func (s *Server) publishCutOffHeads(status *StatusPayload) {
	heads := map[string]string{}
	if status != nil && s.autoActionEnabled() && s.deps.Config.AutoMerge.CIRerun.CutOffIsEnabled() {
		for _, r := range status.Repos {
			for _, held := range []bool{true, false} {
				for _, fp := range frontendRepoPRs(r, held) {
					if prRedOnlyCutOff(fp.pr) {
						heads[s.canonicalLaneRepo(r.Full)+"#"+strconv.Itoa(fp.pr.Number)] = fp.pr.HeadSHA
					}
				}
			}
		}
	}
	ghpkg.PublishCutOffHeads(heads)
}

// recordCIHeadReruns writes one audit entry for every bounded CI re-run the
// stage pass started since the last call, on the pull request it was for.
func (s *Server) recordCIHeadReruns() {
	events := ghpkg.TakeCIHeadRerunEvents()
	if len(events) == 0 {
		return
	}
	hiveID := s.delegateHiveID()
	for _, e := range events {
		if s.audit != nil {
			s.audit.LogRecordAt(e.At.UTC().Format(time.RFC3339), hiveID, auditAutoAction, auditDetail(
				"repo", e.Repo, "number", strconv.Itoa(e.Number), "head", e.HeadSHA, "kind", autoActionKindCIRerun,
				"what", autoActionText(autoActionKindCIRerun, e.Runs()), "cause", e.Cause,
			), "", e.Repo, e.Number)
		}
	}
	s.invalidateStageTrackerCache()
}

// applyAutoActions puts on every pull request row the newest step the hive
// took by itself on the row's current head: a send-back from the operator
// action ledger, or a CI re-run the stage pass started since this process
// began. It reads only what the hive already holds.
func (s *Server) applyAutoActions(items []StageTrackerItem) {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return
	}
	have := map[string]bool{}
	st := s.operatorActions()
	for _, k := range st.Keys() {
		have[k] = true
	}
	limit := s.autoActionMaxPerHead()
	for i := range items {
		it := &items[i]
		if it.Kind != "pr" || it.Head == "" {
			continue
		}
		repo := s.canonicalLaneRepo(it.Repo)
		var newest *StageTrackerAutoAction
		if have[operatorActionKey(repo, it.Number)] {
			if taken := autoActionsOnHead(st.List(repo, it.Number), it.Head); len(taken) > 0 {
				last := taken[len(taken)-1]
				kind, _ := autoActionKindOf(last)
				newest = &StageTrackerAutoAction{Kind: kind, Reason: autoActionReasonPrefix + kind, Text: autoActionText(kind, nil),
					Head: it.Head, At: last.At, Count: len(taken), Max: limit}
			}
		}
		if e, ok := ghpkg.LastCIHeadRerun(repo, it.Number, it.Head); ok && (newest == nil || e.At.After(newest.At)) {
			newest = &StageTrackerAutoAction{Kind: autoActionKindCIRerun, Reason: autoActionReasonPrefix + autoActionKindCIRerun,
				Text: autoActionText(autoActionKindCIRerun, e.Runs()), Checks: e.Runs(), Head: it.Head, At: e.At}
		}
		it.AutoAction = newest
	}
}
