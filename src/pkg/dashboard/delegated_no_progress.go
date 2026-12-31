package dashboard

import (
	"context"
	"slices"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/delegatedecision"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/worksource"
)

// "Let hive decide" does not go round (hivecommons/hive#27810).
//
// hivecommons/forager#137 was decided the same way again and again: the park
// came off, a worker found the rest was something no agent may do, and the
// issue was back with its owner, who was never told why. A decision that came
// back without progress is not taken again: the hive says why workers stopped
// and what only a person can do, and the row waits for that instead of asking
// the same question.

const (
	// noProgressKind completes the rule of that answer
	// (delegatedecision.CannotDecideRule).
	noProgressKind = "no-progress"
	// noProgressMaxRounds is how often one decision may be taken on an issue
	// when pull requests did merge in between. Without one it is taken once.
	noProgressMaxRounds = 2
	// noProgressOwnerStep is what a person can do about it.
	noProgressOwnerStep = "Do that step, say what to do instead, or close it"
	// noProgressDay writes the days the decision was taken.
	noProgressDay = "2 Jan"
)

// delegatedRounds is when the hive took the decision text on the issue, since
// a person last gave it a direction of their own. Answers that only handed the
// choice back are not rounds. accepted tells the hive's own reply to a
// command, which quotes the direction it recorded, from a pasted marker. While
// the issue is parked a decision counts only where that reply followed it: one
// whose park never came off did not send the issue anywhere, and is repaired
// instead (GlossaryParkLabelStuck).
func delegatedRounds(comments []*gh.IssueComment, text string, parked bool, accepted func(*gh.IssueComment) bool) []time.Time {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	var directed, released time.Time
	for _, c := range comments {
		at := c.GetCreatedAt().Time
		switch {
		case !accepted(c):
		case !strings.Contains(c.GetBody(), text):
			if at.After(directed) {
				directed = at
			}
		case at.After(released):
			released = at
		}
	}
	var rounds []time.Time
	for _, c := range comments {
		body, at := c.GetBody(), c.GetCreatedAt().Time
		if delegatedecision.IsDelegatedComment(body) && !delegatedKeptChoice(body) && strings.Contains(body, text) && at.After(directed) && (!parked || !at.After(released)) {
			rounds = append(rounds, at)
		}
	}
	slices.SortFunc(rounds, func(a, b time.Time) int { return a.Compare(b) })
	return rounds
}

// delegatedKeptChoice reports a comment that left the choice to a person.
func delegatedKeptChoice(body string) bool {
	return delegatedecision.KeptParkComment(body) || strings.HasPrefix(body, delegatedecision.CapitalizeFirst(delegatedecision.CannotDecidePrefix))
}

// delegatedMovedSince reports a pull request that did part of the issue and
// merged after at: the round before did bring something.
func (s *Server) delegatedMovedSince(ref worksource.Ref, at time.Time) bool {
	return s.contributeHub != nil && s.contributeHub.partialMergedAt(ref).After(at)
}

// decideNoProgress answers an issue the policy would only decide as it did
// before. ok is false when there is something new to decide.
func (s *Server) decideNoProgress(row StageTrackerItem, in delegatedecision.Input, comments []*gh.IssueComment, now time.Time) (delegatedecision.Decision, bool) {
	if in.Kind != delegatedecision.KindIssue || in.VerifiedDone {
		return delegatedecision.Decision{}, false
	}
	policy := delegatedecision.Run(in)
	if policy.KeepsPark || policy.Verdict == delegatedecision.VerdictClose || !delegatedDecisionResolves(policy.Verdict) {
		return delegatedecision.Decision{}, false
	}
	rounds := delegatedRounds(comments, policy.Text, ghpkg.IssueHasParkingLabel(in.Labels), s.deps.GHClient.IsOwnAcceptedDecisionReply)
	if len(rounds) == 0 {
		return delegatedecision.Decision{}, false
	}
	last := rounds[len(rounds)-1]
	if now.Before(last.Add(s.delegatedEffectTimeout())) && !ghpkg.IssueHasParkingLabel(in.Labels) {
		return delegatedecision.Decision{}, false // the last one may still take effect
	}
	if len(rounds) < noProgressMaxRounds && s.delegatedMovedSince(s.noProgressRef(in.Repo, in.Number), last) {
		return delegatedecision.Decision{}, false
	}
	return delegatedecision.CannotDecide(noProgressKind, noProgressText(rounds, s.lastStallReason(row))), true
}

func (s *Server) noProgressRef(repo string, number int) worksource.Ref {
	return worksource.Ref{Repo: s.canonicalLaneRepo(repo), Number: number}
}

// noProgressText says what was tried, why it stopped and what is left.
func noProgressText(rounds []time.Time, why string) string {
	var days []string
	for _, at := range rounds {
		if day := at.UTC().Format(noProgressDay); !slices.Contains(days, day) {
			days = append(days, day)
		}
	}
	on := days[len(days)-1]
	if len(days) > 1 {
		on = strings.Join(days[:len(days)-1], ", ") + " and " + on
	}
	text := "sending it back to workers on " + on + " did not move it"
	if why = strings.TrimSuffix(strings.TrimSpace(why), "."); why != "" {
		text += ". Why workers stopped: " + why
	}
	return text + ". " + noProgressOwnerStep
}

// lastStallReason is what the last worker on the issue reported, else the
// question the row holds, "" when neither says anything.
func (s *Server) lastStallReason(row StageTrackerItem) string {
	if s.contributeHub != nil {
		key := s.noProgressRef(row.Repo, row.Number).Key()
		if rec, ok := s.contributeHub.noWorkVerdictRecordKey(key); ok && !rec.RecordedAt.Before(s.contributeHub.simpleDecidedAtKey(key)) {
			if why := workerFindingText(rec.Reason); why != "" {
				return why
			}
		}
	}
	if d := row.DecisionNeeded; d != nil {
		return workerFindingText(d.Question)
	}
	return ""
}

// stageTrackerNoProgress is that answer on the row it was given for, "" once
// something newer holds the issue: another action, a holder, a stage it entered
// since.
func stageTrackerNoProgress(it StageTrackerItem) string {
	a := it.LastOperatorAction
	if it.Kind != "issue" || a == nil || a.Action != operatorActionLetHiveDecide || a.Outcome != operatorActionOutcomeApplied ||
		a.Rule != delegatedecision.CannotDecideRule(noProgressKind) || nextStepStageOutranAction(it, a.At) {
		return ""
	}
	if since := nextStepClaimantSince(it.Claimant); since != nil && since.After(a.At) {
		return ""
	}
	return delegatedecision.CapitalizeFirst(strings.TrimPrefix(a.Detail, delegatedecision.CannotDecidePrefix))
}

// stageTrackerApplyNoProgress makes the row wait for the owner in those words:
// no decision pill, and no button that would send it round once more.
func stageTrackerApplyNoProgress(it *StageTrackerItem, row *StageTrackerSimple) {
	it.noProgress = ""
	if row.Marker == simpleMarkerHold {
		return
	}
	if it.noProgress = stageTrackerNoProgress(*it); it.noProgress == "" {
		return
	}
	row.NeedsDecision, row.Approve, row.SendBack, row.WaitsFor = false, "", false, ""
	row.Answer, row.Actions, row.NoDelegate, row.nextStep = "", nil, true, nil
	row.Marker, row.Blocked, row.Fact = simpleMarkerBlocked, true, ""
	row.Why, row.WhyFull = it.noProgress, ""
}

// delegatedParkLabels are the labels that asked a person to decide and
// that a resolving delegated decision answers: the needs-human ask and the
// 085 needs-decision stage label (PR and issue forms). `hold` is never
// among them.
var delegatedParkLabels = []string{config.DefaultNeedsHumanLabel, stagelabels.NeedsDecision.Label(), ghpkg.NeedsDecisionStageLabel}

// delegatedDecisionResolves reports whether verdict settles the park
// (approve / direction / adopt / close); recommend-only, owner-only and
// refused keep the item with the person.
func delegatedDecisionResolves(v delegatedecision.Verdict) bool {
	switch v {
	case delegatedecision.VerdictApprove, delegatedecision.VerdictDirection, delegatedecision.VerdictAdoptSupersede,
		delegatedecision.VerdictCloseDuplicate, delegatedecision.VerdictCloseSuperseded,
		delegatedecision.VerdictQuarantineFlaky, delegatedecision.VerdictAcceptRatchet, delegatedecision.VerdictAcceptProposal,
		delegatedecision.VerdictNotNow, delegatedecision.VerdictClose:
		return true
	}
	return false
}

// liftDelegatedParkLabels takes the delegatedParkLabels still on a PR off
// once the delegate has resolved it (hivecommons/hive#15096 N13: the
// decision landed, `needs-human` stayed, the label-derived pass re-parked
// the row in 085 and the popover re-asked). Returns the labels removed; a
// failed removal is logged, not returned — the decision record stands and
// the tracker projection ranks it above the stale label.
//
// The lift runs last, after the decision's own writes, so the caller's
// context (the request, or the bounded post-approval reporting window) is
// often spent by then; hivecommons/hive#19256 saw every lift fail with
// `context deadline exceeded` and the row re-park in 085. It therefore runs
// on its own bounded context detached from the caller's cancellation.
func (s *Server) liftDelegatedParkLabels(ctx context.Context, in delegatedecision.Input, d delegatedecision.Decision) []string {
	if in.Kind != delegatedecision.KindPR || !delegatedDecisionResolves(d.Verdict) {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), delegatedParkLiftTimeout)
	defer cancel()
	var lifted []string
	for _, label := range delegatedParkLabels {
		if !slices.ContainsFunc(in.Labels, func(l string) bool { return strings.EqualFold(l, label) }) {
			continue
		}
		if err := delegatedRemoveLabel(ctx, s.deps.GHClient, in.Repo, in.Number, label); err != nil {
			if s.deps.Logger != nil {
				s.deps.Logger.Warn("delegated decision: park label not lifted", "repo", in.Repo, "pr", in.Number, "label", label, "error", err)
			}
			continue
		}
		lifted = append(lifted, label)
	}
	return lifted
}

// delegatedRemoveLabel is the one label-removal write of the delegate: a
// solicited write (the operator chose Let hive decide), shared by the
// decision's own label actions and the park-label lift.
func delegatedRemoveLabel(ctx context.Context, client *ghpkg.Client, repo string, number int, label string) error {
	return client.RemoveLabel(ctx, repo, number, label) // writeback:solicited the operator chose Let hive decide on this row; this is that decision's own label action
}

func delegatedLabelMeta(label string) (color, description string) {
	switch strings.ToLower(label) {
	case delegatedecision.LabelNeedsOwner:
		return delegatedLabelColorNeedsOwner, "Only the hive owner can act on this (secrets, tokens, org permissions)"
	case delegatedecision.LabelFlakyTest:
		return delegatedLabelColorFlaky, "Quarantined flaky test: retried, deflake task filed"
	case delegatedecision.LabelTriageAccepted:
		return delegatedLabelColorTriage, "Triage accepted by a maintainer"
	}
	return "", ""
}

// delegatedDCOMissing reports whether the delegated decider must treat
// the PR's sign-off as owed: the park reason names DCO, or the stage
// store's cached commit check for this exact head counts an unsigned
// commit or a commit signed by neither its own author nor the PR author,
// which the contributor lane's DCO gate refuses as contributor-lane:no_dco
// whatever the row is parked for (hivecommons/hive#25730).
func delegatedDCOMissing(reason string, rec stagelabels.Record, recOK bool, head string) bool {
	if strings.Contains(strings.ToLower(reason), "dco") {
		return true
	}
	head = strings.TrimSpace(head)
	if !recOK || head == "" {
		return false
	}
	if _, unsigned, ok := rec.DCOFor(head); ok && unsigned > 0 {
		return true
	}
	if _, mismatched, ok := rec.DCOSignoffFor(head); ok && mismatched > 0 {
		return true
	}
	return false
}
