package stageengine

import (
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/authorkind"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// FactsFromPRObservations builds the engine's Facts from a PR's lane observations (the
// drained, precedence-sorted list ApplyStageLabels hands ResolveStage).
// Details the tracker shares across lanes (verdict, human approval, red
// checks, reviews, DCO) are folded once into PRFacts; per-lane evidence
// becomes one LaneFact each, in the list's order. An empty list yields
// Facts with no PR evidence; the adapter abstains on it. What the stage
// pass learns after ResolveStage (author kind, route evidence, DCO walk,
// adoption state) is added by ApplyStageLabels as PRFacts.Pass.
func FactsFromPRObservations(list []stageObservation) Facts {
	if len(list) == 0 {
		return Facts{Ref: Ref{Kind: stagelabels.PRItem}}
	}
	first := list[0]
	f := Facts{
		Ref:    Ref{Owner: first.Owner, Repo: first.Repo, Number: first.Number, Kind: stagelabels.PRItem},
		Labels: append([]string(nil), first.Labels...),
		Open:   true,
		Author: AuthorFacts{Login: first.Author, Role: stagelabels.RoleOf(first.Labels)},
		Park:   ParkFacts{Holds: stagelabels.Holds(first.Labels)},
		PR: &PRFacts{
			HeadSHA: first.HeadSHA,
			BaseRef: first.BaseRef,
		},
	}
	pr := f.PR
	var detail stageDetail
	haveDetail := false
	for _, o := range list {
		o.Detail = NormalizeStageDetail(o.Detail)
		if o.Merged {
			f.Merged = true
		}
		if o.Reason == "draft" {
			f.Draft = true
		}
		if pr.HeadSHA == "" {
			pr.HeadSHA = o.HeadSHA
		}
		if f.Author.Login == "" {
			f.Author.Login = o.Author
		}
		if f.Author.Kind == authorkind.Unknown {
			f.Author.Kind = o.AuthorKind
		}
		if o.Lane == stageLaneSelf {
			f.Author.SelfAuthored = true
		}
		if pr.SharedCIIncident == 0 {
			pr.SharedCIIncident = o.SharedCIIncident
		}
		pr.OneRuleEnforced = pr.OneRuleEnforced || o.OneRuleEnforced
		if len(pr.BaseRedChecks) == 0 {
			pr.BaseRedChecks = append([]string(nil), o.BaseRedChecks...)
		}
		if len(pr.ForkGuardChecks) == 0 {
			pr.ForkGuardChecks = append([]string(nil), o.ForkGuardChecks...)
		}
		if len(pr.HeldWorkflowRuns) == 0 {
			pr.HeldWorkflowRuns = append([]int64(nil), o.HeldWorkflowRuns...)
		}
		// After StageTracker.drain every lane carries the same shared
		// detail; the first lane that knows the verdict (or any detail at
		// all) is the one folded.
		if !haveDetail || (!detail.VerdictKnown && o.Detail.VerdictKnown) {
			detail, haveDetail = o.Detail, true
		}
		pr.Lanes = append(pr.Lanes, LaneFact{
			Lane:          o.Lane,
			Reason:        o.Reason,
			Err:           o.Err,
			Merged:        o.Merged,
			Role:          o.Detail.Role,
			RedChecks:     append([]string(nil), o.Detail.RedChecks...),
			RedChecksHead: o.Detail.RedChecksHead,
		})
	}
	pr.Review = ReviewFactsFrom(detail, pr.HeadSHA)
	pr.DCO = detail.DCO
	pr.DCOGate = detail.DCOGate && (detail.DCOGateHead == "" || pr.HeadSHA == "" || detail.DCOGateHead == pr.HeadSHA)
	return f
}

// ReviewFactsFrom folds the lane detail's verdict into the one ReviewFacts
// (ADR-0025 Decision §6). The folding is lossless for what ClassifyStage
// reads: Approved ↔ VerdictApproved, the raw verdict string, the decision
// request flag and a human approval that matches the head.
func ReviewFactsFrom(d stageDetail, head string) ReviewFacts {
	d = NormalizeStageDetail(d)
	r := ReviewFacts{
		ReviewPaused:      d.Verdict.ReviewPaused,
		Verdict:           d.Verdict.Verdict,
		VerdictKnown:      d.VerdictKnown,
		HumanReviews:      d.Reviews,
		HumanReviewsKnown: d.ReviewsKnown,
		DecisionRequested: d.VerdictKnown && d.Verdict.DecisionRequested,
		BundleHead:        d.Verdict.VerifiedBundleHead,
		BundleComplete:    d.Verdict.VerifiedBundleComplete,
		BundleVerdict:     d.Verdict.VerifiedBundleVerdict,
	}
	if approver := strings.TrimSpace(d.HumanApprover); approver != "" && strings.TrimSpace(d.HumanApprovalHead) != "" && strings.TrimSpace(d.HumanApprovalHead) == strings.TrimSpace(head) {
		r.HumanApprover = approver
	}
	if requester := strings.TrimSpace(d.HumanChangeRequester); requester != "" && strings.TrimSpace(d.HumanChangeRequestHead) != "" && strings.TrimSpace(d.HumanChangeRequestHead) == strings.TrimSpace(head) {
		r.HumanChangeRequester = requester
	}
	if v := d.Verdict; d.VerdictKnown && v.DecisionAnswered && strings.TrimSpace(v.DecisionAnsweredHead) == strings.TrimSpace(head) {
		r.DecisionAnswered, r.DecisionDirective = true, v.DecisionDirective
	}
	r.State = VerdictStateFrom(d)
	return r
}

func VerdictStateFrom(d stageDetail) stagelabels.VerdictState {
	if !d.VerdictKnown {
		return stagelabels.VerdictPending
	}
	switch {
	case d.Verdict.Approved:
		return stagelabels.VerdictApproved
	case !d.Verdict.Configured:
		return stagelabels.VerdictUnavailable
	case VerdictBlocks(d):
		return stagelabels.VerdictChangesRequested
	case VerdictNeedsHuman(d):
		return stagelabels.VerdictRequiresHuman
	}
	return stagelabels.VerdictPending
}

// VerdictFromReviewFacts is the inverse of ReviewFactsFrom for the fields ClassifyStage
// reads. The text fields the normalizer consults are empty: the detail was
// normalized before folding and normalization is idempotent, so the
// round-trip classifies identically.
func VerdictFromReviewFacts(r ReviewFacts) ContributorLaneVerdict {
	return ContributorLaneVerdict{
		ReviewPaused:           r.ReviewPaused,
		Configured:             r.State != stagelabels.VerdictUnavailable,
		Approved:               r.State == stagelabels.VerdictApproved,
		Verdict:                r.Verdict,
		DecisionRequested:      r.DecisionRequested,
		VerifiedBundleHead:     r.BundleHead,
		VerifiedBundleComplete: r.BundleComplete,
		VerifiedBundleVerdict:  r.BundleVerdict,
	}
}

// ObservationsFromPRFacts rebuilds the lane observations ResolveStage expects from
// Facts. Shared PR evidence is copied onto every lane's detail, exactly as
// StageTracker.drain does.
func ObservationsFromPRFacts(f Facts) []stageObservation {
	if f.PR == nil {
		return nil
	}
	pr := f.PR
	detail := stageDetail{
		Verdict:      VerdictFromReviewFacts(pr.Review),
		VerdictKnown: pr.Review.VerdictKnown,
		Reviews:      pr.Review.HumanReviews,
		ReviewsKnown: pr.Review.HumanReviewsKnown,
		DCO:          pr.DCO,
		DCOGate:      pr.DCOGate,
	}
	if pr.Review.HumanApprover != "" && pr.HeadSHA != "" {
		detail.HumanApprover, detail.HumanApprovalHead = pr.Review.HumanApprover, pr.HeadSHA
	}
	if pr.Review.HumanChangeRequester != "" && pr.HeadSHA != "" {
		detail.HumanChangeRequester, detail.HumanChangeRequestHead = pr.Review.HumanChangeRequester, pr.HeadSHA
	}
	if pr.Review.DecisionAnswered && pr.HeadSHA != "" {
		by := pr.Review.HumanChangeRequester
		if pr.Review.DecisionDirective == prstage.DecisionDirectiveApprove {
			by = pr.Review.HumanApprover
		}
		detail.Verdict = detail.Verdict.WithDecisionAnswer(by, pr.HeadSHA, pr.Review.DecisionDirective)
	}
	if pr.DCOGate {
		detail.DCOGateHead = pr.HeadSHA
	}
	out := make([]stageObservation, 0, len(pr.Lanes))
	for _, l := range pr.Lanes {
		d := detail
		d.Role = l.Role
		d.RedChecks = append([]string(nil), l.RedChecks...)
		d.RedChecksHead = l.RedChecksHead
		out = append(out, stageObservation{
			Lane:             l.Lane,
			Display:          f.Ref.FullRepo(),
			Owner:            f.Ref.Owner,
			Repo:             f.Ref.Repo,
			Number:           f.Ref.Number,
			HeadSHA:          pr.HeadSHA,
			Labels:           append([]string(nil), f.Labels...),
			Reason:           l.Reason,
			Merged:           l.Merged,
			Err:              l.Err,
			Detail:           d,
			Author:           f.Author.Login,
			AuthorKind:       f.Author.Kind,
			BaseRef:          pr.BaseRef,
			SharedCIIncident: pr.SharedCIIncident,
			OneRuleEnforced:  pr.OneRuleEnforced,
			BaseRedChecks:    append([]string(nil), pr.BaseRedChecks...),
			ForkGuardChecks:  append([]string(nil), pr.ForkGuardChecks...),
			HeldWorkflowRuns: append([]int64(nil), pr.HeldWorkflowRuns...),
		})
	}
	return out
}

func derivePR(f Facts) Decision {
	if f.Ref.Kind != stagelabels.PRItem {
		return Decision{Abstain: true, Reason: "stage facts: not a pull request"}
	}
	list := ObservationsFromPRFacts(f)
	if len(list) == 0 {
		if d, ok := adoptedPRDecision(f); ok {
			return d
		}
		if d, ok := parkedPRDecision(f); ok {
			return d
		}
		return Decision{Abstain: true, Reason: "stage facts: no lane observed the PR"}
	}
	verdict, role, obs := ResolveStage(list)
	if f.PR.Pass != nil && verdict.Rank != stageRankNone {
		return passDecision(verdict, role, obs, f)
	}
	if verdict.Rank == stageRankNone {
		if d, ok := entryRungPRDecision(f); ok {
			return d
		}
	}
	return decisionFrom(verdict, role, obs, f)
}

// passDecision applies the pure post-steps ApplyStageLabels runs on the
// resolved opinion, in its order, from the PRPassFacts the pass recorded:
// the 07x author-kind split, the normalized-fixing guard, the human route
// (stagelabels.RouteHuman over the gathered evidence), the DCO override and
// the 074 adoption yield / stalled-adoption escalation. The forge reads and
// store state behind them are inputs here, never re-done, so the Decision
// is the stage the legacy pass wrote for the same Facts.
func passDecision(verdict stageVerdict, role stagelabels.Role, obs stageObservation, f Facts) Decision {
	pass := f.PR.Pass
	obs.AuthorKind = pass.AuthorKind
	verdict = SplitByAuthorKind(verdict, obs, pass)
	if pass.AuthorUpdateLapsed && AuthorUpdateOwed(verdict) {
		verdict = AuthorUpdateLapsedStage()
	}
	obs.LaneReason = obs.Reason
	if verdict.Reason != "" {
		obs.Reason = verdict.Reason
	}
	var prev stagelabels.Record
	hadPrev := pass.Prior != nil
	if hadPrev {
		prev = stagelabels.Record{Stage: pass.Prior.Stage, Reason: pass.Prior.Reason, ActivityHead: pass.Prior.ActivityHead, AdmittedHead: pass.Prior.AdmittedHead}
	}
	if replacement, ok := PreserveNormalizedFixingStage(prev, hadPrev, obs, verdict); ok {
		verdict = replacement
		obs.Reason = replacement.Reason
	}
	if replacement, ok := PreserveStageOnStaleDecisionAnswer(prev, hadPrev, obs, verdict, pass.FixerExcluded); ok {
		verdict = replacement
		obs.Reason = replacement.Reason
	}
	if replacement, ok := PreserveNeedsDecisionOnSameHead(prev, hadPrev, obs, verdict); ok {
		verdict = replacement
		obs.Reason = replacement.Reason
	}
	var human *stagelabels.Route
	if verdict.Human && !verdict.Terminal && verdict.Reason != prstage.ReasonSupersessionPending {
		if pass.Route != nil {
			route := stagelabels.RouteHuman(*pass.Route)
			verdict.Stage = route.Stage
			if route.LaneReason != "" {
				obs.Reason = route.LaneReason
			}
			human = &route
		} else {
			human = &stagelabels.Route{Stage: verdict.Stage}
		}
	}
	dco := f.PR.DCO
	if !verdict.Terminal && verdict.Stage != stagelabels.None && pass.DCOKnown && verdict.Reason != prstage.ReasonSupersessionPending {
		dco = pass.DCO
		if pass.DCO == stagelabels.DCONo && pass.DCORequired && !strings.HasPrefix(verdict.Reason, prstage.FiledForHelpReasonPrefix) {
			verdict.Stage = FixingStage(obs)
			verdict.Rank = stageRankOwned
			obs.Reason = stagelabels.LaneReasonDCOMissing
		} else if pass.SquashUnsafeHive > 0 && !pass.AuthorIsApp && pass.MergeCommit != stagelabels.MergeCommitWanted {
			verdict.Stage = FixingStage(obs)
			if pass.SignoffHiveCaused {
				verdict.Stage = stagelabels.NeedsDecision
			}
			verdict.Rank = stageRankOwned
			obs.Reason = stagelabels.LaneReasonHiveSignoffAttribution
		}
	}
	if !verdict.Terminal && pass.AdoptionLive && verdict.Stage.YieldsToAdoptionFor(pass.Route) {
		verdict.Stage = stagelabels.AdoptedByHive
		// 085 yielded to the adoption: no decision is owed on this PR.
		human = nil
		if pass.EscalationReason != "" {
			verdict.Stage = stagelabels.NeedsDecision
			verdict.Rank = stageRankOwned
			obs.Reason = pass.EscalationReason
		}
	}
	if author := FixingStage(obs); !verdict.Terminal && pass.AuthorsTurn && !pass.AdoptionLive && verdict.Stage.YieldsToAdoptionFor(pass.Route) && (author == stagelabels.ReturnedToContributor || author == stagelabels.NeedsAuthor) {
		// A person returned a head the hive cannot push to its author:
		// the author's stage stands over the adoption pin, for the
		// decision's changes request whatever the lane read.
		verdict.Stage = author
		verdict.Rank = stageRankOwned
		verdict.Reason = autoMergeReasonHumanChangesRequested
		obs.Reason = autoMergeReasonHumanChangesRequested
		human = nil
	}
	if !pass.AdoptionLive && pass.ForkEscalationReason != "" && ForkEscalationApplies(verdict, true) {
		verdict.Stage = stagelabels.NeedsDecision
		verdict.Rank = stageRankOwned
		obs.Reason = pass.ForkEscalationReason
	}
	if !verdict.Terminal && !pass.AdoptionLive && pass.AuthorRepliedReason != "" && verdict.Stage != stagelabels.None {
		verdict.Stage = stagelabels.NeedsDecision
		verdict.Rank = stageRankOwned
		obs.Reason = pass.AuthorRepliedReason
	}
	if HoldsEscalation(verdict) {
		reason := pass.ForkEscalationReason
		if pass.AdoptionLive {
			reason = pass.EscalationReason
		}
		if reason != "" {
			verdict.Stage = stagelabels.NeedsDecision
			verdict.Rank = stageRankOwned
			obs.Reason = reason
		}
	}
	if !verdict.Terminal && pass.AdoptionRefusedReason != "" && verdict.Stage == FixingStage(obs) {
		obs.Reason = pass.AdoptionRefusedReason
	}
	if !verdict.Terminal && pass.RebaseFailedTwice && verdict.Stage == FixingStage(obs) {
		verdict.Stage = stagelabels.NeedsDecision
		verdict.Rank = stageRankOwned
		obs.Reason = stagelabels.LaneReasonRebaseFailedTwice
	}
	if !verdict.Terminal && pass.BotAuthorFinding != "" && verdict.Stage == FixingStage(obs) {
		verdict.Stage = stagelabels.NeedsDecision
		verdict.Rank = stageRankOwned
		obs.Reason = stagelabels.LaneReasonBotAuthorFinding
	}
	if pass.BotAuthorOptionalRed != "" && BotAuthorOptionalRedApplies(verdict, obs, pass.Route, BotAuthorOptionalRedKeep(prev, hadPrev, obs.HeadSHA)) {
		verdict.Stage = stagelabels.NeedsDecision
		verdict.Rank = stageRankOwned
		obs.Reason = pass.BotAuthorOptionalRed
	}
	if !verdict.Terminal && pass.Reauthoring > 0 && verdict.Stage == FixingStage(obs) {
		obs.Reason = stagelabels.ReauthoringReason(pass.Reauthoring)
	}
	if !verdict.Terminal && pass.HumanDecisionBlocked && verdict.Stage == FixingStage(obs) {
		// The fixer's spent attempts were on a PR already waiting on a
		// person's decision: they do not count, so the PR parks at 085 for
		// the decision instead of being re-authored or closed as
		// superseded (hivecommons/hive#21806).
		verdict.Stage = stagelabels.NeedsDecision
		verdict.Rank = stageRankOwned
		obs.Reason = StageReasonDecisionRequested
		human = &stagelabels.Route{Stage: stagelabels.NeedsDecision}
	}
	// The pass records FixerExhausted for the hive's own PR on its fixing
	// stage, and for a contributor's PR the hive adopted in place, pinned at
	// 074 above while the adoption is live: either way its fixer gave up.
	if !verdict.Terminal && pass.FixerExhausted > 0 && pass.Reauthoring == 0 && (verdict.Stage == FixingStage(obs) || (pass.AdoptionLive && verdict.Stage == stagelabels.AdoptedByHive)) {
		verdict.Stage = stagelabels.NeedsDecision
		verdict.Rank = stageRankOwned
		obs.Reason = stagelabels.FixerExhaustedReason(pass.FixerExhausted)
	}
	if pass.RecoveryUnauthorized != "" && RecoveryUnauthorizedOwnsStage(verdict, obs.Reason, obs.Detail) {
		verdict.Stage = stagelabels.NeedsDecision
		verdict.Rank = stageRankOwned
		obs.Reason = prstage.StageReasonUnauthorizedPrefix + pass.RecoveryUnauthorized
		human = &stagelabels.Route{Stage: stagelabels.NeedsDecision}
	}
	if pass.CIRerunParked != "" && CIRerunParkOwnsStage(verdict, obs.Reason, obs.Detail) {
		verdict.Stage = stagelabels.NeedsDecision
		verdict.Rank = stageRankOwned
		obs.Reason = pass.CIRerunParked
		human = &stagelabels.Route{Stage: stagelabels.NeedsDecision}
	}
	// Only re-park when the post-steps would leave 085: an adoption that
	// cleared it, or a fresher 085 reason, must stand.
	if verdict.Stage != stagelabels.NeedsDecision && !pass.AdoptionLive {
		if replacement, ok := PreserveNeedsDecisionOnSameHead(prev, hadPrev, obs, verdict); ok {
			verdict = replacement
			obs.Reason = replacement.Reason
			human = &stagelabels.Route{Stage: stagelabels.NeedsDecision}
		}
	}
	d := Decision{
		Stage:      verdict.Stage,
		Role:       role,
		Kind:       pass.AuthorKind,
		KindLabels: pass.KindLabels,
		Terminal:   verdict.Terminal,
		Reason:     obs.Reason,
		DCO:        dco,
	}
	if !verdict.Terminal && pass.DCOKnown {
		d.MergeCommit = pass.MergeCommit
	}
	if verdict.Terminal {
		// The pass writes a zero Desired on a terminal PR: every pipeline
		// label (stage, role, stalled) comes off; the author/<kind> label
		// stays (Kind unknown leaves it alone) as a fact about the PR.
		d.Stage, d.Role, d.Kind, d.KindLabels = stagelabels.None, stagelabels.RoleNone, authorkind.Unknown, authorkind.Names{}
	} else {
		d.Human = human
		d.Stalled = pass.Stalled
	}
	return d
}

// HoldsEscalation reports whether an active 085 escalation on the head (a
// stalled adoption or an unadoptable fork PR) outranks the pass's opinion:
// a weak one at or past the merge gate that neither yields to adoption nor
// is already 085. Such an opinion is not evidence the blocker cleared — an
// errored lane whose approved head looks author-side done reads 080 at role
// rank — and dropping the escalation on it flipped a parked PR 085 → 080 →
// 085 within one sweep pair on an unchanged head. The escalation holds for
// the pass; the next owned opinion is what re-evaluates it.
func HoldsEscalation(v stageVerdict) bool {
	return !v.Terminal && v.Rank != stageRankNone && v.Rank < stageRankOwned && v.Stage != stagelabels.None && v.Stage != stagelabels.NeedsDecision && !v.Stage.YieldsToAdoption()
}

// ForkEscalationApplies reports whether the refusal to re-home a fork PR
// decides the stage v reads. At 072 it always may. A head already parked on
// the refusal (parked) also keeps it on 085 and on every stage before the
// merge gate. An opinion at or past the gate (080, 090, 095, 100) means
// nothing is left for the author to fix, so the lane's own stage stands; a
// weak one is still held by HoldsEscalation. The stage pass and derivePR
// both use this rule, so they cannot answer differently for one head.
func ForkEscalationApplies(v stageVerdict, parked bool) bool {
	if v.Terminal {
		return false
	}
	if v.Stage == stagelabels.ReturnedToContributor {
		return true
	}
	return parked && (v.Stage == stagelabels.NeedsDecision || v.Stage.YieldsToAdoption())
}

// decisionFrom renders ResolveStage's answer as a Decision. The recorded
// reason is the verdict's own when it set one, else the owning lane's.
func decisionFrom(v stageVerdict, role stagelabels.Role, obs stageObservation, f Facts) Decision {
	if v.Rank == stageRankNone {
		return Decision{Abstain: true, Reason: obs.Reason}
	}
	d := Decision{
		Stage:    v.Stage,
		Role:     role,
		Kind:     f.Author.Kind,
		Terminal: v.Terminal,
		Reason:   v.Reason,
	}
	if f.PR != nil {
		d.DCO = f.PR.DCO
	}
	if d.Reason == "" {
		d.Reason = obs.Reason
	}
	if v.Human && !v.Terminal {
		d.Human = &stagelabels.Route{Stage: v.Stage}
	}
	return d
}

// parkedPRDecision is the opinion for a PR no lane has observed but whose
// Facts say a person parked it (an out-of-cycle Parked fact from the issue
// request relay, or a needs-decision label found on a fresh read): it sits
// at 085 on the human route with whatever role it already wears until the
// next sweep's lanes speak. An open PR with no park and no lanes stays an
// Abstain.
// adoptedPRDecision is the stage of an open PR a fact reports as adopted by
// the hive (Facts.Adoption live at the PR's head) when no lane observed
// it: 074 adopted-by-hive, ahead of the 085 park the labels may still
// carry — adoption is who owns the PR, and the owner answers the question
// on the superseding PR. A `needs-human` label keeps the park; a hold
// label or sentinel alert is a gate, not a stage (hivecommons/hive#17327),
// so it rides the adoption as a pill and the lane still refuses the merge.
func adoptedPRDecision(f Facts) (Decision, bool) {
	a := f.Adoption
	if !f.Open || !a.Adopted || !a.Live || a.Yielded {
		return Decision{}, false
	}
	if f.PR != nil && a.Head != "" && f.PR.HeadSHA != "" && a.Head != f.PR.HeadSHA {
		return Decision{}, false
	}
	if f.Park.NeedsHuman {
		// A `needs-human` label is an explicit park (hivecommons/hive#14471);
		// only the lane's own 085 yields.
		return Decision{}, false
	}
	reason := "adopted by the hive"
	if a.SupersededBy > 0 {
		reason += ": superseded by #" + strconv.Itoa(a.SupersededBy)
	}
	return Decision{
		Stage:  stagelabels.AdoptedByHive,
		Role:   stagelabels.RoleOf(f.Labels),
		Kind:   f.Author.Kind,
		Reason: reason,
	}, true
}

// entryRungPRDecision is the opinion for an OPEN pull request no lane has an
// opinion about that has never been staged: it is placed on the ladder's
// entry rung, 050 review pending, from facts the pass already holds
// (hivecommons/hive#25848). It is the stage the board's "New · waiting for
// the stage-label pass (→ 050 review pending)" caption already promises, so
// the promise becomes true on the first pass that sees the PR.
//
// The lanes hand such a PR off rather than judge it — the hive's own
// adoption and supersede PRs get "app-authored" from both the trusted-author
// and the contributor lane, which classify as no opinion (RankNone) — and
// the pass used to skip a RankNone item outright, leaving the PR with no
// stage and no board column. The rung moves nothing else about the ladder: a
// later pass's real lane opinion (RankRole and up) replaces it, and
// everything that is not an ordinary new PR is excluded here.
//
// It refuses a PR that is already staged (a stage/* label), already
// remembered (Pass.Prior: the store has a record, so a pass that lost its
// lane opinions must not re-place it), deliberately held (a hold label is
// the reason it is not staged), parked, a draft, or not open.
func entryRungPRDecision(f Facts) (Decision, bool) {
	if !f.Open || f.Merged || f.Draft {
		return Decision{}, false
	}
	if stagelabels.Current(f.Labels) != stagelabels.None {
		return Decision{}, false
	}
	if len(f.Park.Holds) > 0 {
		return Decision{}, false
	}
	// A lane that did not evaluate the head this pass ("mergeable_state
	// still unknown", "a merge to the destination was in flight") has said
	// nothing about the PR, not that it has no opinion to give: placing a
	// rung on that would stage a PR nobody looked at.
	for _, o := range ObservationsFromPRFacts(f) {
		if o.Reason == prstage.StageReasonMergeableUnknown || o.Reason == prstage.StageReasonBaseRefreshMergeGuard {
			return Decision{}, false
		}
	}
	if f.PR != nil && f.PR.Pass != nil && f.PR.Pass.Prior != nil {
		return Decision{}, false
	}
	return Decision{
		Stage:  stagelabels.ReviewPending,
		Role:   stagelabels.RoleOf(f.Labels),
		Kind:   f.Author.Kind,
		Reason: prstage.CauseEntryRung,
	}, true
}

func parkedPRDecision(f Facts) (Decision, bool) {
	if !f.Open || f.Park.ApprovedDirection {
		return Decision{}, false
	}
	label := strings.TrimSpace(f.Park.DecisionLabel)
	if label == "" && f.Park.NeedsHuman {
		label = NeedsHumanLabel
	}
	if label == "" {
		return Decision{}, false
	}
	return Decision{
		Stage:  stagelabels.NeedsDecision,
		Role:   stagelabels.RoleOf(f.Labels),
		Kind:   f.Author.Kind,
		Reason: "parked on a person: " + label,
		Human:  &stagelabels.Route{Stage: stagelabels.NeedsDecision},
	}, true
}
