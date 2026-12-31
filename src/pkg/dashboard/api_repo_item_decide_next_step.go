package dashboard

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/blocker"
	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/delegatedecision"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/hooks"
	"github.com/hivecommons/hive/pkg/issueclaim"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/worksource"
)

// "Let hive decide" on an issue whose next step nobody is taking
// (stage_tracker_next_step.go). It ends in one of two ways, and the row shows
// which: the issue moved (its blocker is done, its stale claim is released,
// the verified work is closed, the proposal is accepted), or one sentence says
// what the owner must do. It never lifts a hold, merges or touches a pull
// request, and it moves no issue that asks for a credential or
// security change.

// nextStepSecurityAsk replaces a move on an issue that asks to grant, change or
// expose a credential or a security control (delegatedecision.TouchesSecurity).
const nextStepSecurityAsk = "it asks for a change to a credential or a security control, so read it and approve or close it yourself"

// nextStepAskMaxRunes bounds text quoted from the issue or a rule in an answer.
const nextStepAskMaxRunes = 300

// nextStepBlockersMax bounds the blockers one decision reads from GitHub.
const nextStepBlockersMax = 20

// nextStepSayButton is the preview's button when the hive cannot decide:
// pressing it posts the sentence shown and changes the row, nothing else.
const nextStepSayButton = "Say this on the issue"

// nextStepClaimRetries bounds the attempts to release a claim its holder
// renews at the same moment.
const nextStepClaimRetries = 3

// nextStepDecision is the decision with the two effects no decision action
// names: a claim to release, a `blocked` label to lift the sweep's way.
type nextStepDecision struct {
	delegatedecision.Decision
	claim       *claims.Claim
	liftBlocked bool
}

// nextStepRow is the board's row for an issue when the early-stage rule is
// what asks on it.
func (s *Server) nextStepRow(repoFull string, number int) (StageTrackerItem, bool) {
	s.statusMu.RLock()
	status := s.status
	s.statusMu.RUnlock()
	if status == nil {
		return StageTrackerItem{}, false
	}
	short := repoFull[strings.LastIndex(repoFull, "/")+1:]
	for _, it := range s.delegatedTrackerItems(status, time.Now().UTC(), delegatedPlanBoardTTL) {
		if it.Kind == "issue" && it.Number == number && (strings.EqualFold(it.Repo, repoFull) || strings.EqualFold(it.Repo, short)) {
			return it, it.Simple != nil && it.Simple.nextStep != nil
		}
	}
	return StageTrackerItem{}, false
}

// nextStepRowFor is the row for a decision on in, for the decision and its
// preview alike. A person's hold that landed since the board was built wins.
func (s *Server) nextStepRowFor(in delegatedecision.Input) (StageTrackerItem, bool) {
	if in.Kind != delegatedecision.KindIssue || personHoldLabel(in.Labels, s.configuredHiveID()) {
		return StageTrackerItem{}, false
	}
	return s.nextStepRow(in.Repo, in.Number)
}

// decideIssueStep is decideNextStep for a row the early-stage rule asks on, and
// before it, for any issue, the refusal to decide the same thing again
// (decideNoProgress).
func (s *Server) decideIssueStep(ctx context.Context, row StageTrackerItem, asks bool, in delegatedecision.Input, list delegatedCommentsFn, now time.Time) (nextStepDecision, bool, error) {
	if in.Kind == delegatedecision.KindIssue && !personHoldLabel(in.Labels, s.configuredHiveID()) {
		if row.Number == 0 {
			row.Repo, row.Number = in.Repo, in.Number
		}
		if comments, err := list(); err == nil {
			if d, ok := s.decideNoProgress(row, in, comments, now); ok {
				return nextStepDecision{Decision: d}, true, nil
			}
		}
	}
	if !asks {
		return nextStepDecision{}, false, nil
	}
	return s.decideNextStep(ctx, row, in, list, now)
}

// decideNextStep decides one such issue. ok is false when the ordinary policy
// answers it: a parked issue its rules resolve.
func (s *Server) decideNextStep(ctx context.Context, row StageTrackerItem, in delegatedecision.Input, list delegatedCommentsFn, now time.Time) (d nextStepDecision, ok bool, err error) {
	comments, err := list()
	if err != nil {
		return d, false, fmt.Errorf("reading the comments of %s#%d: %w", in.Repo, in.Number, err)
	}
	kind := row.Simple.nextStep.Kind
	cannot := func(ask string) nextStepDecision {
		return nextStepDecision{Decision: delegatedecision.CannotDecide(kind, ask)}
	}
	if b := row.Blocker; b != nil && (kind == nextStepParked || kind == nextStepBlocked) {
		// The hive recorded what it cannot do itself (a missing App
		// permission, a CLA). A lane that can push workflow files takes such a
		// change on the ordinary path; otherwise say exactly what is missing.
		if blocker.Kind(b.Kind) == blocker.CapabilityWorkflowsPermission {
			if lane, _ := s.workflowsHandoffState(ctx, in.Repo, in.Labels); lane != "" {
				return d, false, nil
			}
		}
		return cannot(ghpkg.PlainOneLine(strings.TrimPrefix(blocker.Kind(b.Kind).CantDo(), "Hive can't do this one: "), 0)), true, nil
	}
	bodies := make([]string, 0, len(comments))
	for _, c := range comments {
		// The hive's own answers quote what the issue waits for; read back,
		// they would stand in for it.
		if !delegatedecision.IsDelegatedComment(c.GetBody()) {
			bodies = append(bodies, c.GetBody())
		}
	}
	if in.VerifiedDone {
		return d, false, nil // the verified-done rule closes it
	}
	switch kind {
	case nextStepBlocked:
		d, err = s.decideNextStepBlocked(ctx, row, in, bodies, now, cannot)
	case nextStepClaim:
		d, err = s.decideNextStepClaim(ctx, row, in, comments, bodies, now, cannot)
	case nextStepProposal:
		d = decideNextStepProposal(in, cannot)
	case nextStepParked:
		policy := delegatedecision.Run(in)
		if delegatedDecisionResolves(policy.Verdict) {
			return d, false, nil
		}
		d = cannot(nextStepPolicyAsk(policy))
	default:
		d = cannot(nextStepAsk(row, kind))
	}
	if err != nil {
		return d, false, err
	}
	if !d.KeepsPark && (delegatedecision.TouchesSecurity(in) || strings.TrimSpace(in.HumanOnly) != "") {
		d = cannot(nextStepSecurityAsk)
	}
	return d, true, nil
}

// nextStepPolicyAsk is a policy answer that keeps the park, as the sentence
// after "the hive cannot decide this:".
func nextStepPolicyAsk(d delegatedecision.Decision) string {
	return ghpkg.PlainOneLine(delegatedecision.OwnerStep(d), nextStepAskMaxRunes)
}

// workerBlockedReport is the blocker the last worker reported on the issue, ""
// when none stands.
func (s *Server) workerBlockedReport(repo string, number int, now time.Time) string {
	if s.contributeHub == nil {
		return ""
	}
	key := worksource.Ref{Repo: s.canonicalLaneRepo(repo), Number: number}.Key()
	rec, ok := s.contributeHub.simpleIssueFinding(key, now)
	if !s.simpleWorkflow() {
		// Without the finding rule, a report counts for as long as it withholds
		// the issue.
		rec, ok = s.contributeHub.noWorkVerdictRecordKey(key)
		ok = ok && now.Sub(rec.RecordedAt) < rec.suppressWindow() && !rec.RecordedAt.Before(s.contributeHub.simpleDecidedAtKey(key))
	}
	if !ok || !rec.Blocked {
		return ""
	}
	return workerFindingText(rec.Reason)
}

// nextStepBlockedAnswer is a blocked sentence as the clause after "the hive
// cannot decide this:". The row shows it as the sentence it already had.
func nextStepBlockedAnswer(sentence string) string {
	if sentence = strings.TrimSuffix(sentence, "."); sentence == "" {
		sentence = strings.TrimSuffix(ghpkg.BlockedReasonUnknown, ".")
	}
	return strings.ToLower(sentence[:1]) + sentence[1:]
}

func (s *Server) decideNextStepBlocked(ctx context.Context, row StageTrackerItem, in delegatedecision.Input, bodies []string, now time.Time, cannot func(string) nextStepDecision) (nextStepDecision, error) {
	if stageTrackerHasLabel(row.Labels, ghpkg.BlockedLabel) && !stageTrackerHasLabel(in.Labels, ghpkg.BlockedLabel) {
		return nextStepAlreadyUnblocked("the label is no longer on the issue"), nil
	}
	wait := ghpkg.ReadBlockedWait(in.Repo, in.Body, bodies, s.workerBlockedReport(in.Repo, in.Number, now))
	// The board's own blockers, GitHub's "blocked by" links among them, are
	// read live like the rest: the board can lag.
	for _, on := range row.BlockedOn {
		repo, number, _ := strings.Cut(on, "#")
		if n, err := strconv.Atoi(number); err == nil {
			wait.AddRef(in.Repo, ghpkg.BlockedRef{Repo: nonEmpty(repo, in.Repo), Number: n})
		}
	}
	if len(wait.Refs) > nextStepBlockersMax {
		// Anybody can name blockers in a comment, and each is one read.
		return cannot("it names " + strconv.Itoa(len(wait.Refs)) + " blockers, more than the hive reads for one decision; unblock it, or put it on hold"), nil
	}
	var open, unmerged, done []string
	var waiting []ghpkg.BlockedRef
	for _, ref := range wait.Refs {
		state, err := s.deps.GHClient.BlockedRefStateOf(ctx, ref)
		if err != nil {
			return nextStepDecision{}, err
		}
		switch state {
		case ghpkg.BlockedRefOpen:
			open, waiting = append(open, ref.From(in.Repo)), append(waiting, ref)
		case ghpkg.BlockedRefUnmerged:
			unmerged = append(unmerged, ref.From(in.Repo))
		default:
			done = append(done, ref.From(in.Repo))
		}
	}
	switch {
	case len(open) > 0:
		// The row's own sentence when it already names these: a chain says more.
		if named := stageTrackerBlockedRefs(row); row.Simple != nil && row.Simple.Blocked && len(open) == 1 && len(named) == 1 && named[0] == waiting[0] {
			return cannot(nextStepBlockedAnswer(row.Simple.wholeWhy())), nil
		}
		return cannot(nextStepBlockedAnswer(ghpkg.BlockedSentence(in.Repo, ghpkg.BlockedWait{Refs: waiting}, now))), nil
	case len(unmerged) > 0:
		return cannot("it waited for " + strings.Join(unmerged, " and ") + ", which closed without merging; unblock it if the work is still wanted"), nil
	case wait.Event != "":
		return cannot(nextStepBlockedAnswer(ghpkg.BlockedSentence(in.Repo, ghpkg.BlockedWait{Event: wait.Event, Owner: wait.Owner, Until: wait.Until}, now))), nil
	case len(done) == 0:
		return cannot(nextStepBlockedAnswer(ghpkg.BlockedReasonUnknown)), nil
	case !stageTrackerHasLabel(in.Labels, ghpkg.BlockedLabel):
		return nextStepAlreadyUnblocked("everything it waited on is done"), nil
	}
	doneVerb := " is"
	if len(done) > 1 {
		doneVerb = " are"
	}
	return nextStepDecision{liftBlocked: true, Decision: delegatedecision.MoveForward(delegatedecision.RuleBlockerResolved,
		"unblocked: "+strings.Join(done, " and ")+doneVerb+" done", "everything the issue waited on is done")}, nil
}

// nextStepAlreadyUnblocked answers a board that is behind GitHub: there is
// nothing left to lift, and nothing to post.
func nextStepAlreadyUnblocked(why string) nextStepDecision {
	d := delegatedecision.MoveForward(delegatedecision.RuleBlockerResolved, "already unblocked", why)
	d.Actions = nil
	return nextStepDecision{Decision: d}
}

func (s *Server) decideNextStepClaim(ctx context.Context, row StageTrackerItem, in delegatedecision.Input, comments []*gh.IssueComment, bodies []string, now time.Time, cannot func(string) nextStepDecision) (nextStepDecision, error) {
	for _, label := range []string{ghpkg.VerifyCloseLabel, ownershipLabelAlreadyDone} {
		if stageTrackerHasLabel(in.Labels, label) {
			return nextStepDecision{Decision: delegatedecision.CloseVerified("closed: the hive had already verified this is done", "the issue carries `"+label+"`")}, nil
		}
	}
	for i := len(bodies) - 1; i >= 0; i-- {
		if reason, ok := ghpkg.ParseBlockedOwnerMarker(bodies[i]); ok {
			return cannot("the worker is waiting for you: " + ghpkg.PlainOneLine(reason, nextStepAskMaxRunes)), nil
		}
	}
	held := formatSinceWords(now.Sub(nextStepClaimSince(row)))
	c := s.stageTrackerLedgerClaim(in.Repo, in.Number)
	if c == nil {
		return cannot(nextStepHolder(row) + " has held it for " + held + " and this hive did not record that claim; ask them to finish or release it, or unassign them"), nil
	}
	if c.Kind == claims.KindHuman {
		return cannot(c.Holder + " took it " + held + " ago and has no pull request yet; ask them to finish or release it"), nil
	}
	dwell := stagelabels.Dwell(stagelabels.Claimed, s.stageDwellOverrides())
	if c.PRNumber > 0 {
		// The claim outlives the pull request it was kept for
		// (hivecommons/hive#24247), so read that pull request live.
		ref := ghpkg.BlockedRef{Repo: nonEmpty(c.PRRepo, in.Repo), Number: c.PRNumber}
		state, err := s.deps.GHClient.BlockedRefStateOf(ctx, ref)
		if err != nil {
			return nextStepDecision{}, err
		}
		if state == ghpkg.BlockedRefOpen {
			return cannot("it waits for pull request " + ref.From(in.Repo) + "; finish or close that pull request"), nil
		}
		if at := row.StageSince; at != nil && now.Sub(*at) < dwell {
			return cannot("pull request " + ref.From(in.Repo) + " is no longer open, and " + c.Holder + "'s worker may still be working; give it time, or close the issue"), nil
		}
	}
	if at := nextStepHolderSpoke(comments, c.Holder); !at.IsZero() && now.Sub(at) < dwell {
		return cannot(c.Holder + "'s worker commented " + formatSinceWords(now.Sub(at)) + " ago and may still be working; give it time, or close the issue"), nil
	}
	return nextStepDecision{claim: c, Decision: delegatedecision.MoveForward(delegatedecision.RuleStaleClaim,
		"claim released: "+c.Holder+"'s worker held this for "+held+" and has no open pull request, so another worker may take it", "the claim showed no progress")}, nil
}

// nextStepHolderSpoke is when the claim's holder last wrote on the issue in
// their own words; the hive's bookkeeping comments do not count.
func nextStepHolderSpoke(comments []*gh.IssueComment, holder string) time.Time {
	var at time.Time
	for _, c := range comments {
		if strings.EqualFold(c.GetUser().GetLogin(), holder) && !strings.Contains(c.GetBody(), issueclaim.MarkerPrefix) &&
			!strings.Contains(c.GetBody(), claims.LedgerMarker) && c.GetCreatedAt().Time.After(at) {
			at = c.GetCreatedAt().Time
		}
	}
	return at
}

// decideNextStepProposal accepts a proposal the owner's policy accepts by
// name. The catch-all approval is not enough: a proposal is a question.
func decideNextStepProposal(in delegatedecision.Input, cannot func(string) nextStepDecision) nextStepDecision {
	policy := delegatedecision.Run(in)
	switch {
	case policy.Rule == "design-proposal" || policy.Rule == "proposal-approve-evidence":
		return nextStepDecision{Decision: delegatedecision.MoveForward(delegatedecision.RuleProposalAccepted, "accepted as written; a worker may take it", policy.Rationale,
			delegatedecision.Action{Kind: delegatedecision.ActionLabelsAdd, Labels: []string{ghpkg.HumanAckLabel, delegatedecision.LabelTriageAccepted}})}
	case policy.KeepsPark:
		return cannot(nextStepPolicyAsk(policy))
	}
	return cannot("it is an open proposal and does not say what done means; approve it as written, or close it")
}

// nextStepAsk is what the owner must do about a wait no rule moves.
func nextStepAsk(row StageTrackerItem, kind string) string {
	switch kind {
	case nextStepGate:
		return "a question is waiting for you in the comments; answer it there, then release the issue"
	case nextStepTracker:
		if c := row.Children; c != nil && c.Total > 0 {
			if c.AllClosed() {
				return "all " + strconv.Itoa(c.Total) + " child issues are done; close it, or say what is left"
			}
			return "it tracks " + strconv.Itoa(c.Total) + " child issues and " + strconv.Itoa(c.Open()) + " are still open; it moves when they close, or close it now"
		}
		return "it is a tracker that names no child issues, so nothing tells the hive when it is finished; close it, or put it on hold"
	case nextStepFiltered:
		why := ghpkg.PlainOneLine(row.BucketReason, nextStepAskMaxRunes)
		if why == "" {
			why = "its labels or its author"
		}
		return "the hive's filters leave it out (" + why + "); change that on GitHub, or close or hold it"
	case nextStepAuthor:
		return "its author has not said whether this already exists; approve it to go ahead, or close it"
	case nextStepTriage:
		return "a maintainer has not accepted it; approve it, or close it"
	case nextStepRemainder:
		return "nobody has said what is left of it; say what is left, approve it to hand it out as it is, or close it"
	case nextStepLikelyDone:
		return "a merged pull request may have finished it; close it, or approve it if work is left"
	case nextStepWithheld:
		if w := row.Withheld; w != nil {
			why := w.Short
			if w.Reason == withheldReasonHumanOnly {
				why = "it is marked as work only a person can do"
			}
			return "no agent is offered it (" + ghpkg.PlainOneLine(why, 0) + "); change that on GitHub, or close or hold it"
		}
	}
	return "nothing has placed it; approve it to hand it out, or close it"
}

// nextStepOutcome decides, acts and reports such an issue. ok is false when
// the ordinary path answers the click.
func (s *Server) nextStepOutcome(ctx context.Context, in delegatedecision.Input, user string) (delegatedOutcome, bool) {
	row, asks := s.nextStepRowFor(in)
	list := s.delegatedCommentsOnce(ctx, in.Repo, in.Number)
	d, ok, err := s.decideIssueStep(ctx, row, asks, in, list, time.Now())
	if err == nil && !ok {
		return delegatedOutcome{}, false
	}
	var notes []string
	if err == nil {
		notes, err = s.executeNextStep(ctx, in, d, list, user)
	}
	audit, detail := auditRepoItemDecisionDelegated, auditDetail("repo", in.Repo, "number", strconv.Itoa(in.Number), "type", "issue",
		"verdict", string(d.Verdict), "rule", d.Rule, "policy", delegatedecision.PolicyName, "decision", d.Text)
	if err != nil {
		audit, detail = audit+"_failed", auditDetail("repo", in.Repo, "number", strconv.Itoa(in.Number), "rule", d.Rule, "error", err.Error())
	}
	s.audit.LogRecord(user, audit, detail, "", in.Repo, in.Number)
	if err != nil {
		return delegatedOutcome{Err: err}, true
	}
	result := nextStepResult(in, d.Decision)
	if row.Simple != nil && row.Simple.blockerWork != "" && d.KeepsPark {
		result.Next = row.Simple.blockerWork + " " + result.Next
	}
	return delegatedOutcome{Decision: &d.Decision, Notes: notes, Result: &result}, true
}

// executeNextStep moves the issue first and says so after, so a comment never
// claims what did not happen. An answer already on the issue in the same words
// is not posted twice.
func (s *Server) executeNextStep(ctx context.Context, in delegatedecision.Input, d nextStepDecision, list delegatedCommentsFn, user string) ([]string, error) {
	var notes []string
	if d.claim != nil {
		if err := s.releaseStaleClaim(ctx, *d.claim, user, delegatedecision.RulePlain(d.Rule)); err != nil {
			return nil, err
		}
		notes = append(notes, "claim released")
	}
	if d.liftBlocked {
		if err := s.deps.GHClient.LiftBlocked(ctx, in.Repo, in.Number); err != nil {
			return nil, fmt.Errorf("lifting `%s`: %w", ghpkg.BlockedLabel, err)
		}
		notes = append(notes, "`"+ghpkg.BlockedLabel+"` lifted")
	}
	act := d.Decision
	if comments, err := list(); err == nil && d.KeepsPark && slices.ContainsFunc(comments, func(c *gh.IssueComment) bool {
		return delegatedecision.IsDelegatedComment(c.GetBody()) && strings.HasPrefix(c.GetBody(), delegatedecision.CapitalizeFirst(d.Text)+".")
	}) {
		act.Actions = nil
		notes = append(notes, "already said on the issue; not repeated")
	}
	more, err := s.executeDelegatedDecision(ctx, in, act, user, false)
	return append(notes, more...), err
}

// releaseStaleClaim drops a worker's claim and stops the worker, then keeps
// the issue off the queue for the usual short pause after a release.
func (s *Server) releaseStaleClaim(ctx context.Context, c claims.Claim, user, why string) error {
	l := s.claimsLedger()
	if l == nil {
		return errors.New("issue claims are not enabled on this hive")
	}
	reason := "released for " + user + ": " + why
	released := false
	for try := 0; try < nextStepClaimRetries && !released; try++ {
		cur, held := l.Lookup(c.Repo, c.Issue)
		if !held {
			return nil // it ended by itself: the issue is free either way
		}
		if cur.Holder != c.Holder || cur.Kind != c.Kind || !cur.ClaimedAt.Equal(c.ClaimedAt) {
			return errors.New("another worker took the issue meanwhile; nothing was released")
		}
		released = l.ForceReleaseClaim(cur, "", reason)
	}
	if !released {
		return errors.New("the worker keeps renewing its claim; try again")
	}
	if h := s.contributeHub; h != nil {
		if c.Kind == claims.KindContributor && c.HolderID != "" {
			if yanked, _ := h.PreemptContributorIssue(c.HolderID, c.Repo, c.Issue, reason); yanked == 0 {
				h.revokeLeaseForKey(c.HolderID, c.Key())
			}
		}
		h.bookReleaseCooldown(c.Repo, c.Issue)
	}
	s.AuditLog(user, "claim_release", claimReleaseAuditDetail(c, reason), "")
	if s.deps.HookFire != nil {
		s.deps.HookFire(ctx, hooks.Payload{Transition: hooks.TransitionIssueReleased, Repo: c.Repo, Actor: user,
			Attrs: map[string]string{"issue": strconv.Itoa(c.Issue), "holder": c.Holder, "kind": string(c.Kind)}})
	}
	return nil
}

// nextStepResult is the toast: the outcome sentence and what happens next.
func nextStepResult(in delegatedecision.Input, d delegatedecision.Decision) RowActionResult {
	out := RowActionResult{Target: rowActionTarget(in.Repo, rowActionTargetIssue, in.Number), Rule: d.Rule, Verdict: string(d.Verdict),
		Outcome: delegatedecision.CapitalizeFirst(d.Text) + "."}
	switch {
	case d.Rule == delegatedecision.CannotDecideRule(noProgressKind):
		// Said at once, not only in the history: this press changed nothing.
		out.Action, out.Next = rowActionRecommended, "Nothing was sent to workers. The row now waits for you, with this reason."
		out.Outcome = "Nothing changed. " + delegatedecision.CapitalizeFirst(strings.TrimPrefix(d.Text, delegatedecision.CannotDecidePrefix)) + "."
	case d.KeepsPark:
		out.Action, out.Next = rowActionRecommended, "The row now offers what you can do."
	case d.Verdict == delegatedecision.VerdictClose:
		out.Action, out.Next = rowActionClosed, "The row leaves the board on its next refresh."
	default:
		out.Action, out.Next = rowActionReleased, "A worker may take it on the next pass."
	}
	return out
}

// nextStepPlan is the preview of nextStepOutcome; ok is false when the
// ordinary preview applies.
func (s *Server) nextStepPlan(ctx context.Context, plan *delegatedDecisionPlan, in delegatedecision.Input, list delegatedCommentsFn) bool {
	row, asks := s.nextStepRowFor(in)
	d, ok, err := s.decideIssueStep(ctx, row, asks, in, list, time.Now())
	switch {
	case err != nil:
		// The board stood in for GitHub, or a blocker could not be read.
		plan.Would = string(delegatedecision.VerdictRecommendOnly)
		plan.Summary = "Read the issue, then move it forward or say what you must do."
		plan.Why = row.Simple.wholeWhy() + "."
		return true
	case !ok:
		return false
	}
	plan.Would, plan.Rule = string(d.Verdict), d.Rule
	plan.Summary = delegatedecision.CapitalizeFirst(d.Text) + "."
	if row.Simple != nil {
		plan.Why = strings.TrimSpace(strings.TrimSuffix(row.Simple.wholeWhy(), ".") + ". " + row.Simple.blockerWork)
	}
	if row.DecisionNeeded != nil {
		// What the owner can press on the row instead: listed as the other
		// ways to answer (delegatedPlanChoose).
		for _, o := range row.DecisionNeeded.Options {
			if o.Enabled && o.Action != decisionActionDelegate {
				plan.Alternatives = append(plan.Alternatives, o)
			}
		}
	}
	if d.KeepsPark {
		plan.Primary = nextStepSayButton
		plan.Consequences = []string{"The hive says this on the issue, and the row offers what you can do."}
	} else {
		plan.Consequences = []string{"The hive does this now and says so on the issue."}
	}
	return true
}
