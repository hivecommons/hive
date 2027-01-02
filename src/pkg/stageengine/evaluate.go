package stageengine

import (
	"fmt"
	"strings"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/workflowmodel"
)

// Evaluate computes the whole Verdict for an item from the workflow bundle,
// forge-neutral facts, and the ACMM/opener Cap. It performs no I/O.
func Evaluate(bundle *workflowmodel.Profile, facts EvalFacts, cap Cap) Verdict {
	return freezeVerdict(bundle, facts, evaluate(bundle, facts, cap))
}

// freezeVerdict keeps the item at the stage it carries while a freeze
// window is open, as the deriver does (modelDeriver.freeze): the hive
// waits, and a person's act still shows. The end of the window allows
// nothing the level does not: the verdict it gives back is the one the
// cap already produced.
func freezeVerdict(bundle *workflowmodel.Profile, facts EvalFacts, verdict Verdict) Verdict {
	if verdict.Stage.Abstain || !facts.Open || facts.Merged || verdict.Hold != nil || verdict.Ask != nil ||
		!canOverrideStage(verdict.Stage.Stage) {
		return verdict
	}
	window := bundle.Frozen(facts.Clock.Now)
	if window == "" {
		return verdict
	}
	current := stagelabels.Current(facts.Labels)
	if current == stagelabels.None || current.Number() == verdict.Stage.Stage.Number() {
		return verdict
	}
	why := frozenReason(bundle, window, current)
	info := resolveBundleStage(bundle, current, false)
	if info.Abstain {
		info = StageInfo{Stage: current}
	}
	verdict.Stage = info
	verdict.Ready = false
	verdict.Next = EvalAction{Kind: ActionWait, WaitFor: "freeze", Reason: why}
	verdict.Row.Stage = current.String()
	if info.Label != "" {
		verdict.Row.Stage = strings.TrimPrefix(info.Label, stagelabels.Prefix)
	}
	verdict.Row.Why = why
	return verdict
}

func evaluate(bundle *workflowmodel.Profile, facts EvalFacts, cap Cap) Verdict {
	if bundle == nil {
		return abstainVerdict("no workflow bundle")
	}
	if why := bundle.Stopped(); why != "" {
		return abstainVerdict(fmt.Sprintf("workflow %s@%s is stopped: %s", bundle.Name, bundle.Version, why))
	}
	cap.Level = clampACMMLevel(cap.Level)

	var verdict Verdict
	switch facts.Kind {
	case stagelabels.IssueItem:
		verdict = evaluateIssue(bundle, facts, cap)
	case stagelabels.PRItem:
		verdict = evaluatePR(bundle, facts, cap)
	default:
		return abstainVerdict("unknown item kind")
	}

	if bundle.Mode != workflowmodel.DerivationOverrides || verdict.Hold != nil || verdict.Ask != nil ||
		!canOverrideStage(verdict.Stage.Stage) || (!facts.Merged && (verdict.Stage.Terminal || facts.Draft)) {
		return verdict
	}
	rule, reason := matchRule(bundle, facts.Kind, func(p workflowmodel.Predicate) bool {
		return holdsEvalFactIn(bundle, facts, cap.Opener, p)
	})
	if rule == nil {
		return verdict
	}
	d := modelDeriver{p: bundle, kind: facts.Kind}
	override := d.decisionFor(rule.State, reason, Facts{})
	if override.Abstain {
		return verdict
	}
	// The workflow chooses the stage. Readiness, asks and actions remain
	// subject to the same technical, trust and ACMM checks.
	verdict.Stage = StageInfo{
		Stage: override.Stage, State: override.ModelState, Label: override.StageLabel,
		Terminal: verdict.Stage.Terminal,
	}
	verdict.Row.Stage = strings.TrimPrefix(override.Label(), stagelabels.Prefix)
	if verdict.Row.Stage == "" {
		verdict.Row.Stage = override.ModelState
	}
	verdict.Row.Why = reason
	return verdict
}

func abstainVerdict(reason string) Verdict {
	return Verdict{
		Stage: StageInfo{Abstain: true, AbstainReason: reason},
		Row:   RowText{Why: reason},
	}
}

// umbrellaVerdict is the verdict of an umbrella issue: excluded from the
// pipeline, its children carry the work.
func umbrellaVerdict(label string) Verdict {
	why := "umbrella issue: " + label
	return Verdict{
		Stage: StageInfo{Stage: stagelabels.Excluded},
		Next:  EvalAction{Kind: ActionNone, Reason: why},
		Row:   RowText{Stage: stagelabels.Excluded.String(), Fact: "umbrella", Why: why},
	}
}

func resolveBundleStage(bundle *workflowmodel.Profile, stage stagelabels.Stage, terminal bool) StageInfo {
	info := StageInfo{Stage: stage, Terminal: terminal}
	if terminal || stage == stagelabels.None || stage == stagelabels.Excluded {
		return info
	}
	state, ok := bundle.StateForNumber(stage.Number())
	if !ok {
		return StageInfo{
			Abstain:       true,
			AbstainReason: fmt.Sprintf("%s: %s@%s has no state for stage %s", ReasonNotCovered, bundle.Name, bundle.Version, stage),
		}
	}
	if !bundle.BuiltIn {
		info.State = state
		if st := bundle.States[state]; st != nil {
			info.Label = st.Lifecycle.StageLabel
		}
	}
	return info
}

func evaluateIssue(bundle *workflowmodel.Profile, f EvalFacts, cap Cap) Verdict {
	if !f.Open || f.Merged {
		return Verdict{
			Stage: StageInfo{Stage: stagelabels.None, Terminal: true},
			Next:  EvalAction{Kind: ActionDone, Reason: reasonIssueClosed},
			Row:   RowText{Stage: "closed", Fact: "closed", Why: reasonIssueClosed},
		}
	}
	if f.Issue == nil {
		return abstainVerdict(reasonIssueNotIssue)
	}
	iss := f.Issue

	if iss.Bucket == BucketDependencyDashboard || iss.Bucket == BucketHiveAdvisory {
		why := reasonIssueStandingMeta + string(iss.Bucket)
		return Verdict{
			Stage: StageInfo{Stage: stagelabels.Excluded},
			Hold:  &EvalHold{By: "hive", Reason: why},
			Next:  EvalAction{Kind: ActionNone, Reason: why},
			Row:   RowText{Stage: stagelabels.Excluded.String(), Fact: "meta issue", Why: why},
		}
	}

	if f.HeldByPerson || f.HoldLabel != "" {
		why := strings.TrimSpace(f.HoldReason)
		if why == "" {
			if f.HoldLabel != "" {
				why = "held: " + f.HoldLabel
			} else {
				why = "held by a person"
			}
		}
		return Verdict{
			Stage: StageInfo{Stage: stagelabels.Excluded},
			Hold:  &EvalHold{By: "person", Reason: why, Label: f.HoldLabel},
			Next:  EvalAction{Kind: ActionWait, WaitFor: "unhold", Reason: why},
			Row:   RowText{Stage: stagelabels.Excluded.String(), Fact: "held", Why: why},
		}
	}

	if f.Blocked || f.BlockedReason != "" {
		why := strings.TrimSpace(f.BlockedReason)
		if why == "" {
			why = "blocked"
		}
		return Verdict{
			Stage: StageInfo{Stage: stagelabels.Excluded},
			Hold:  &EvalHold{By: "blocked", Reason: why},
			Next:  EvalAction{Kind: ActionWait, WaitFor: "blocker", Reason: why},
			Row:   RowText{Stage: stagelabels.Excluded.String(), Fact: "blocked", Why: why},
		}
	}

	// Operational alerts stay actionable and never park at 045.
	if !iss.OperationalAlert && (f.NeedsHuman || f.DecisionRequested || iss.PossiblyExists) {
		if iss.ApprovedDirection && !f.DecisionSuperseded && iss.Blocker == "" {
			why := reasonIssueDecidedHumanWork + strings.TrimSpace(f.NeedsHumanReason)
			return Verdict{
				Stage: StageInfo{Stage: stagelabels.Excluded},
				Hold:  &EvalHold{By: "person", Reason: why},
				Next:  EvalAction{Kind: ActionWait, WaitFor: "person", Reason: why},
				Row:   RowText{Stage: stagelabels.Excluded.String(), Fact: "decided", Why: why},
			}
		}
		why := strings.TrimSpace(f.NeedsHumanReason)
		if why == "" && iss.BlockerShort != "" {
			why = "blocked: " + iss.BlockerShort
		}
		if why == "" && f.DecisionQuestion != "" {
			why = f.DecisionQuestion
		}
		if why == "" {
			why = "needs a person"
		}
		stage := stagelabels.IssueNeedsDecision
		if iss.PossiblyExists {
			stage = stagelabels.PossiblyExisting
		}
		st := resolveBundleStage(bundle, stage, false)
		var ask *EvalAsk
		if f.OptionsCount > 0 || f.HasRecommendation || f.DecisionRequested {
			q := strings.TrimSpace(f.DecisionQuestion)
			if q == "" {
				q = askpolicy.ReasonChoice
			}
			ask = &EvalAsk{
				Kind:     askpolicy.AskIssueChoice,
				Who:      "maintainer",
				Question: q,
				Buttons:  []string{"Approve", "Hold", "Close"},
			}
		}
		next := EvalAction{Kind: ActionWait, WaitFor: "person", Reason: why}
		if ask != nil {
			next = EvalAction{Kind: ActionAsk, Reason: ask.Question}
		}
		return Verdict{
			Stage: st,
			Ask:   ask,
			Hold:  &EvalHold{By: "hive", Reason: why},
			Next:  next,
			Row:   RowText{Stage: stage.String(), Fact: "needs decision", Why: why},
		}
	}

	// Active covering PR (040) unless never-merges.
	if (iss.CoveredByPR || iss.Bucket == BucketCoveredByPR) && !iss.CoveringPRNeverMerges {
		why := reasonIssueOpenPR
		if iss.CoveringPRPartial {
			why = reasonIssueOpenPRPartial
		}
		if iss.CoveringPRNumber > 0 && iss.CoveringPRStage != stagelabels.None {
			if iss.CoveringPRPartial {
				why = fmt.Sprintf("open PR #%d addresses part of it (PR at %s)", iss.CoveringPRNumber, iss.CoveringPRStage)
			} else {
				why = fmt.Sprintf("open PR #%d covers it (PR at %s)", iss.CoveringPRNumber, iss.CoveringPRStage)
			}
		}
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.CoveredByPR, false),
			Next:  EvalAction{Kind: ActionWait, WaitFor: "covering-pr", Reason: why},
			Row:   RowText{Stage: stagelabels.CoveredByPR.String(), Fact: "covered by PR", Why: why},
		}
	}

	// Live claim: 030 (PR in progress) or 020 (claimed). Nothing asks a person in 030.
	if iss.Claimed || iss.Bucket == BucketClaimed || iss.Bucket == BucketInProgress {
		if iss.UmbrellaLabel != "" {
			return umbrellaVerdict(iss.UmbrellaLabel)
		}
		if iss.PRStarted {
			why := "live claim with a PR under way"
			return Verdict{
				Stage: resolveBundleStage(bundle, stagelabels.PRInProgress, false),
				Next:  EvalAction{Kind: ActionWait, WaitFor: "pr", Reason: why},
				Row:   RowText{Stage: stagelabels.PRInProgress.String(), Fact: "PR in progress", Why: why},
			}
		}
		why := "live issue claim"
		if iss.ClaimKind == claims.KindAgent {
			why = "live agent claim (no PR yet)"
		}
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.Claimed, false),
			Next:  EvalAction{Kind: ActionWait, WaitFor: "claimant", Reason: why},
			Row:   RowText{Stage: stagelabels.Claimed.String(), Fact: "claimed", Why: why},
		}
	}

	if iss.Bucket == BucketFiltered {
		why := "outside the pipeline: filtered"
		if iss.FilteredReason != "" {
			why = "outside the pipeline: " + iss.FilteredReason
		}
		return Verdict{
			Stage: StageInfo{Stage: stagelabels.Excluded},
			Next:  EvalAction{Kind: ActionNone, Reason: why},
			Row:   RowText{Stage: stagelabels.Excluded.String(), Fact: "filtered", Why: why},
		}
	}

	if iss.TriagePending || iss.Bucket == BucketReporterTriage {
		why := "triage needed"
		if iss.TriageReason != "" {
			why = "triage needed: " + iss.TriageReason
		}
		ask := &EvalAsk{
			Kind:     askpolicy.AskIssueTriage,
			Who:      "maintainer",
			Question: askpolicy.ReasonTriage,
			Buttons:  []string{"Accept triage", "Close"},
		}
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.TriageNeeded, false),
			Ask:   ask,
			Next:  EvalAction{Kind: ActionAsk, Reason: ask.Question},
			Row:   RowText{Stage: stagelabels.TriageNeeded.String(), Fact: "triage needed", Why: why},
		}
	}

	if iss.DiscussionLabel != "" {
		why := reasonIssueOpenForDiscussion + iss.DiscussionLabel
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.OpenForDiscussion, false),
			Next:  EvalAction{Kind: ActionWait, WaitFor: "discussion", Reason: why},
			Row:   RowText{Stage: stagelabels.OpenForDiscussion.String(), Fact: "open for discussion", Why: why},
		}
	}

	if iss.LikelyDone && !iss.StandingDirection {
		return Verdict{
			Stage: StageInfo{Stage: stagelabels.None},
			Next:  EvalAction{Kind: ActionWait, WaitFor: "confirmation", Reason: reasonIssueLikelyDone},
			Row:   RowText{Stage: "done", Fact: "likely done", Why: reasonIssueLikelyDone},
		}
	}

	if iss.RemainderCovered && !iss.StandingDirection {
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.CoveredByPR, false),
			Next:  EvalAction{Kind: ActionWait, WaitFor: "remainder", Reason: reasonIssueRemainderCovered},
			Row:   RowText{Stage: stagelabels.CoveredByPR.String(), Fact: "remainder covered", Why: reasonIssueRemainderCovered},
		}
	}

	if iss.UmbrellaLabel != "" {
		return umbrellaVerdict(iss.UmbrellaLabel)
	}

	// Actionable (010). Check cap level for whether agents can pick it up.
	why := reasonIssueActionable
	if iss.StandingDirection {
		why = reasonIssueOwnerDirection
	} else if iss.OperationalAlert {
		why = reasonIssueOperationalAlert
	}
	if iss.OpenChildren > 0 {
		why = fmt.Sprintf("%s; waiting on %d open child issue(s)", why, iss.OpenChildren)
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.Actionable, false),
			Next:  EvalAction{Kind: ActionWait, WaitFor: "child-issues", Reason: why},
			Row:   RowText{Stage: stagelabels.Actionable.String(), Fact: "actionable", Why: why},
		}
	}
	next := EvalAction{Kind: ActionHandToWorker, Worker: "contributor", Reason: why}
	if cap.Level < 3 {
		next = EvalAction{Kind: ActionWait, WaitFor: "person", Reason: fmt.Sprintf("actionable (repository at L%d: agents do not open PRs)", cap.Level)}
	}
	return Verdict{
		Stage: resolveBundleStage(bundle, stagelabels.Actionable, false),
		Next:  next,
		Row:   RowText{Stage: stagelabels.Actionable.String(), Fact: "actionable", Why: why},
	}
}

func evaluatePR(bundle *workflowmodel.Profile, f EvalFacts, cap Cap) Verdict {
	if f.Merged || !f.Open {
		why := "closed"
		if f.Merged {
			why = "merged"
		}
		return Verdict{
			Stage: StageInfo{Stage: stagelabels.None, Terminal: true},
			Next:  EvalAction{Kind: ActionDone, Reason: why},
			Row:   RowText{Stage: why, Fact: why, Why: why},
		}
	}
	if f.PR == nil {
		return abstainVerdict("stage facts: not a pull request")
	}
	pr := f.PR

	if pr.Superseded {
		why := "superseded"
		if pr.SupersededBy > 0 {
			why = fmt.Sprintf("superseded by #%d", pr.SupersededBy)
		}
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.NeedsDecision, false),
			Next:  EvalAction{Kind: ActionHandToWorker, Worker: "closer", Reason: why},
			Row:   RowText{Stage: stagelabels.NeedsDecision.String(), Fact: "superseded", Why: why},
		}
	}

	if f.HeldByPerson {
		why := strings.TrimSpace(f.HoldReason)
		if why == "" {
			why = "held by a person"
		}
		return Verdict{
			Stage: StageInfo{Stage: stagelabels.None},
			Hold:  &EvalHold{By: "person", Reason: why, Label: f.HoldLabel},
			Next:  EvalAction{Kind: ActionWait, WaitFor: "unhold", Reason: why},
			Row:   RowText{Stage: "hold", Fact: "held", Why: why},
		}
	}

	if f.Draft && !pr.DraftTakeover {
		return Verdict{
			Stage: StageInfo{Stage: stagelabels.None},
			Next:  EvalAction{Kind: ActionWait, WaitFor: "author-ready", Reason: "draft"},
			Row:   RowText{Stage: "draft", Fact: "draft", Why: "draft"},
		}
	}

	// Held CI workflow run requiring maintainer approval (only ahead of readiness).
	if pr.WorkflowRunNeedsApproval && ((cap.Opener.Class != OpenerHive && !cap.Opener.Trusted) || pr.WorkflowRunIsPersons) {
		ask := &EvalAsk{
			Kind:        askpolicy.AskPRUntrustedAuthor,
			Who:         "maintainer",
			Question:    askpolicy.ReasonRunApproval,
			Buttons:     []string{"Allow CI"},
			RunApproval: true,
		}
		if cap.Opener.Trusted {
			ask.Kind = askpolicy.AskPRSecurity
		}
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.NeedsDecision, false),
			Ask:   ask,
			Hold:  &EvalHold{By: "hive", Reason: "workflow approval required"},
			Next:  EvalAction{Kind: ActionAsk, Reason: ask.Question},
			Row:   RowText{Stage: stagelabels.NeedsDecision.String(), Fact: "CI approval needed", Why: ask.Question},
		}
	}

	// Explicit security / unreadable failure.
	security := f.SentinelFlag || f.SecurityReviewRequiresPerson
	if what := strings.TrimSpace(f.Unreadable); what != "" && (security || f.SecurityUnknown) {
		q := askpolicy.ReasonUnreadableLead + what + askpolicy.ReasonUnreadableTail
		ask := &EvalAsk{Kind: askpolicy.AskPRSecurity, Who: "maintainer", Question: q, Buttons: []string{"Approve", "Hold"}}
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.NeedsDecision, false),
			Ask:   ask,
			Hold:  &EvalHold{By: "sentinel", Reason: q},
			Next:  EvalAction{Kind: ActionAsk, Reason: q},
			Row:   RowText{Stage: stagelabels.NeedsDecision.String(), Fact: "unreadable", Why: q},
		}
	}

	// Determine fixing stage by opener / adoption.
	fixingStage := prFixingStage(cap.Opener, pr)
	fixingWorker := prFixingWorker(cap.Opener, pr)

	if pr.FiledForHelpReason != "" {
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.NeedsDecision, false),
			Hold:  &EvalHold{By: "hive", Reason: pr.FiledForHelpReason},
			Next:  EvalAction{Kind: ActionStuck, Reason: pr.FiledForHelpReason},
			Row:   RowText{Stage: stagelabels.NeedsDecision.String(), Fact: "stuck", Why: pr.FiledForHelpReason},
		}
	}

	if pr.AuthorRepliedReason != "" {
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.NeedsDecision, false),
			Hold:  &EvalHold{By: "hive", Reason: pr.AuthorRepliedReason},
			Next:  EvalAction{Kind: ActionWait, WaitFor: "person", Reason: pr.AuthorRepliedReason},
			Row:   RowText{Stage: stagelabels.NeedsDecision.String(), Fact: "author replied", Why: pr.AuthorRepliedReason},
		}
	}

	// Conflict, failing CI, changes requested, or base-branch/fork guard.
	if pr.Conflicting == TriYes {
		if pr.FixExhausted {
			why := "merge conflict: fix attempts exhausted"
			return Verdict{
				Stage: resolveBundleStage(bundle, stagelabels.NeedsDecision, false),
				Hold:  &EvalHold{By: "hive", Reason: why},
				Next:  EvalAction{Kind: ActionStuck, Reason: why},
				Row:   RowText{Stage: stagelabels.NeedsDecision.String(), Fact: "conflicting", Why: why},
			}
		}
		why := "merge conflict"
		return Verdict{
			Stage: resolveBundleStage(bundle, fixingStage, false),
			Next:  EvalAction{Kind: ActionHandToWorker, Worker: fixingWorker, Reason: why},
			Row:   RowText{Stage: fixingStage.String(), Fact: "conflicting", Why: why},
		}
	}

	if pr.ForkGuard {
		why := "fork guard: failing checks require repository permissions"
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.NeedsDecision, false),
			Hold:  &EvalHold{By: "hive", Reason: why},
			Next:  EvalAction{Kind: ActionWait, WaitFor: "person", Reason: why},
			Row:   RowText{Stage: stagelabels.NeedsDecision.String(), Fact: "fork guard", Why: why},
		}
	}

	if pr.BaseBranchRed {
		why := "base branch is red"
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.ReviewPending, false),
			Next:  EvalAction{Kind: ActionWait, WaitFor: "base-ci", Reason: why},
			Row:   RowText{Stage: stagelabels.ReviewPending.String(), Fact: "base red", Why: why},
		}
	}

	if pr.SharedCIIncident {
		why := "shared CI incident"
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.ReviewPending, false),
			Next:  EvalAction{Kind: ActionWait, WaitFor: "ci-incident", Reason: why},
			Row:   RowText{Stage: stagelabels.ReviewPending.String(), Fact: "CI incident", Why: why},
		}
	}

	if pr.Checks == ChecksFailed || pr.Checks == ChecksCancelled {
		if pr.AuthorUpdateLapsed {
			why := "author update lapsed"
			return Verdict{
				Stage: resolveBundleStage(bundle, stagelabels.NeedsDecision, false),
				Hold:  &EvalHold{By: "hive", Reason: why},
				Next:  EvalAction{Kind: ActionWait, WaitFor: "person", Reason: why},
				Row:   RowText{Stage: stagelabels.NeedsDecision.String(), Fact: "update lapsed", Why: why},
			}
		}
		why := "checks failing"
		if pr.Checks == ChecksCancelled {
			why = "checks cancelled"
		}
		return Verdict{
			Stage: resolveBundleStage(bundle, fixingStage, false),
			Next:  EvalAction{Kind: ActionHandToWorker, Worker: fixingWorker, Reason: why},
			Row:   RowText{Stage: fixingStage.String(), Fact: why, Why: why},
		}
	}

	if pr.ChangesRequested || (pr.HumanChangesRequested && !pr.PushedSinceChangeRequest) {
		why := "changes requested"
		return Verdict{
			Stage: resolveBundleStage(bundle, fixingStage, false),
			Next:  EvalAction{Kind: ActionHandToWorker, Worker: fixingWorker, Reason: why},
			Row:   RowText{Stage: fixingStage.String(), Fact: "changes requested", Why: why},
		}
	}

	if pr.Checks == ChecksPending || pr.Checks == ChecksUnknown {
		why := "checks pending"
		if pr.Checks == ChecksUnknown {
			why = "checks unknown"
		}
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.ReviewPending, false),
			Next:  EvalAction{Kind: ActionWait, WaitFor: "checks", Reason: why},
			Row:   RowText{Stage: stagelabels.ReviewPending.String(), Fact: why, Why: why},
		}
	}

	// Checks passed, no conflicts, no standing change request. Check review.
	// Unknown review never counts as approved.
	if pr.Approved != TriYes && !pr.HumanApproved {
		// Owner question from review when review finished with a question.
		if f.DecisionRequested && strings.TrimSpace(f.DecisionQuestion) != "" {
			q := strings.TrimSpace(f.DecisionQuestion)
			ask := &EvalAsk{Kind: askpolicy.AskIssueChoice, Who: "owner", Question: q, Buttons: []string{"Approve", "Request changes"}}
			return Verdict{
				Stage: resolveBundleStage(bundle, stagelabels.NeedsDecision, false),
				Ask:   ask,
				Next:  EvalAction{Kind: ActionAsk, Reason: q},
				Row:   RowText{Stage: stagelabels.NeedsDecision.String(), Fact: "review question", Why: q},
			}
		}
		if f.SecurityReviewRequiresPerson {
			q := askpolicy.ReasonSecurityReview
			ask := &EvalAsk{Kind: askpolicy.AskPRSecurity, Who: "maintainer", Question: q, Buttons: []string{"Approve", "Request changes"}}
			return Verdict{
				Stage: resolveBundleStage(bundle, stagelabels.NeedsDecision, false),
				Ask:   ask,
				Hold:  &EvalHold{By: "sentinel", Reason: q},
				Next:  EvalAction{Kind: ActionAsk, Reason: q},
				Row:   RowText{Stage: stagelabels.NeedsDecision.String(), Fact: "security review", Why: q},
			}
		}
		why := "awaiting review"
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.ReviewPending, false),
			Next:  EvalAction{Kind: ActionHandToWorker, Worker: "reviewer", Reason: why},
			Row:   RowText{Stage: stagelabels.ReviewPending.String(), Fact: "awaiting review", Why: why},
		}
	}

	// Checks passed AND approved. If conflicting or mergeable is unknown,
	// unknown never counts as mergeable.
	if pr.Conflicting == TriUnknown || pr.Mergeable == TriNo || pr.Mergeable == TriUnknown {
		why := "mergeability unknown"
		if pr.Mergeable == TriNo {
			why = "not mergeable"
		}
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.Reviewed, false),
			Next:  EvalAction{Kind: ActionWait, WaitFor: "mergeability", Reason: why},
			Row:   RowText{Stage: stagelabels.Reviewed.String(), Fact: why, Why: why},
		}
	}

	if pr.BehindBase == TriYes && !f.SentinelFlag {
		why := "behind base branch"
		if pr.BaseRefresh && pr.BaseRefreshReason != "" {
			why = pr.BaseRefreshReason
		}
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.ReviewPending, false),
			Next:  EvalAction{Kind: ActionHandToWorker, Worker: "rebase", Reason: why},
			Row:   RowText{Stage: stagelabels.ReviewPending.String(), Fact: "behind base", Why: why},
		}
	}

	if pr.SoakRemaining {
		why := "soaking before merge"
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.Reviewed, false),
			Next:  EvalAction{Kind: ActionWait, WaitFor: "soak", Reason: why},
			Row:   RowText{Stage: stagelabels.Reviewed.String(), Fact: "soaking", Why: why},
		}
	}

	// Every technical gate is green and reviewed: Ready is true.
	// Now apply security, trust, human-only, and Cap gates.
	if security && !pr.HumanApproved {
		q := askpolicy.ReasonSentinel
		if f.SecurityReviewRequiresPerson {
			q = askpolicy.ReasonSecurityReview
		}
		ask := &EvalAsk{Kind: askpolicy.AskPRSecurity, Who: "maintainer", Question: q, Buttons: []string{"Approve", "Hold"}}
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.NeedsDecision, false),
			Ask:   ask,
			Hold:  &EvalHold{By: "sentinel", Reason: q},
			Ready: true,
			Next:  EvalAction{Kind: ActionAsk, Reason: q},
			Row:   RowText{Stage: stagelabels.NeedsDecision.String(), Fact: "security gate", Why: q},
		}
	}

	// Cap: opener hold (L3-L5 agent PR, redteam, cross-repo outreach) when not yet human-approved.
	if why := openerHoldWhy(cap); why != "" && !pr.HumanApproved {
		ask := &EvalAsk{
			Kind:      askpolicy.AskPRHiveMayNotMerge,
			Who:       "maintainer",
			Question:  why,
			Buttons:   []string{"Approve", "Merge"},
			MergeKind: askpolicy.MergeKindLevelGate,
		}
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.ReadyForHumanMerge, false),
			Ask:   ask,
			Hold:  &EvalHold{By: "cap", Reason: why},
			Ready: true,
			Next:  EvalAction{Kind: ActionAsk, Reason: why},
			Row:   RowText{Stage: stagelabels.ReadyForHumanMerge.String(), Fact: "ready for human merge", Why: why},
		}
	}

	// Untrusted opener (outside contributor or unknown) when not yet human-approved.
	if !pr.HumanApproved && cap.Opener.Class != OpenerHive && !cap.Opener.Trusted {
		q := askpolicy.ReasonUntrusted
		ask := &EvalAsk{
			Kind:     askpolicy.AskPRUntrustedAuthor,
			Who:      "maintainer",
			Question: q,
			Buttons:  []string{"Approve", "Let hive decide"},
		}
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.ReadyForHumanMerge, false),
			Ask:   ask,
			Ready: true,
			Next:  EvalAction{Kind: ActionAsk, Reason: q},
			Row:   RowText{Stage: stagelabels.ReadyForHumanMerge.String(), Fact: "ready for human merge", Why: q},
		}
	}

	// Human-only merge kind (workflow files, tests removed, human-merge-path, etc.).
	if pr.MergeKind != "" && !pr.HumanApproved {
		q := askpolicy.ReasonMayNotMergeLead + string(pr.MergeKind) + askpolicy.ReasonMayNotMergeTail
		ask := &EvalAsk{
			Kind:      askpolicy.AskPRHiveMayNotMerge,
			Who:       "maintainer",
			Question:  q,
			Buttons:   []string{"Approve", "Merge"},
			MergeKind: pr.MergeKind,
		}
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.ReadyForHumanMerge, false),
			Ask:   ask,
			Ready: true,
			Next:  EvalAction{Kind: ActionAsk, Reason: q},
			Row:   RowText{Stage: stagelabels.ReadyForHumanMerge.String(), Fact: "ready for human merge", Why: q},
		}
	}

	// Cap: repository ACMM level < 6 or repo auto-merge off -> a person merges it.
	if cap.Level < 6 || (cap.RepoAutoMergeKnown && !cap.RepoAutoMerge) {
		why := askpolicy.ReasonPersonMerges
		ask := &EvalAsk{
			Kind:      askpolicy.AskPRHiveMayNotMerge,
			Who:       "maintainer",
			Question:  why,
			Buttons:   []string{"Merge"},
			MergeKind: askpolicy.MergeKindAutoMergeOff,
		}
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.ReadyForHumanMerge, false),
			Ask:   ask,
			Ready: true,
			Next:  EvalAction{Kind: ActionAsk, Reason: why},
			Row:   RowText{Stage: stagelabels.ReadyForHumanMerge.String(), Fact: "ready for human merge", Why: why},
		}
	}

	// L6 + auto-merge allowed: either queued in merge queue or awaiting merge admission.
	if pr.MergeQueued {
		why := "in merge queue"
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.MergeQueue, false),
			Ready: true,
			Next:  EvalAction{Kind: ActionWait, WaitFor: "merge-queue", Reason: why},
			Row:   RowText{Stage: stagelabels.MergeQueue.String(), Fact: "merge queue", Why: why},
		}
	}

	why := "ready to merge"
	return Verdict{
		Stage: resolveBundleStage(bundle, stagelabels.AwaitingMergeAdmission, false),
		Ready: true,
		Next:  EvalAction{Kind: ActionMerge, Reason: why},
		Row:   RowText{Stage: stagelabels.AwaitingMergeAdmission.String(), Fact: "ready", Why: why},
	}
}

func prFixingStage(opener Opener, pr *EvalPRFacts) stagelabels.Stage {
	if pr != nil && pr.AdoptionLive {
		return stagelabels.AdoptedByHive
	}
	switch opener.Class {
	case OpenerHive:
		return stagelabels.Fixing
	case OpenerContributor:
		return stagelabels.ReturnedToContributor
	default:
		return stagelabels.NeedsAuthor
	}
}

func prFixingWorker(opener Opener, pr *EvalPRFacts) string {
	if pr != nil && pr.FixingWorker != "" {
		return pr.FixingWorker
	}
	if pr != nil && pr.AdoptionLive {
		return WorkerFixer
	}
	switch opener.Class {
	case OpenerHive:
		return WorkerFixer
	case OpenerContributor:
		return WorkerContributor
	default:
		return "author"
	}
}
