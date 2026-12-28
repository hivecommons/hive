package review

import "strings"

// NonSecurityPersonVerdictReason is the reason a "requires a person" verdict
// carries once the one rule routed it to the fixer.
const NonSecurityPersonVerdictReason = "a reviewer asked for a person on a matter that is not a security one: sent back to be changed (hivecommons/hive#27691)"

// sendBackNonSecurityPersonVerdict applies the one rule for asking a person
// (hivecommons/hive#27691, pkg/askpolicy) to an aggregate: a head is parked
// on a person by its review only when the security perspective asked, or a
// security finding stands behind the question. Any other perspective's
// "requires a person" is a change request, sent back with that perspective's
// reason, which the reasons already carry.
//
// It leaves alone an aggregate that carries a question for the owner, one
// whose fix cycle is spent (the hive's steps on
// the head are exhausted: that is the stuck state, not a fix), one with no
// perspective behind the verdict (no reports, a set that did not agree), and
// every aggregate when opts does not ask for the rule.
func sendBackNonSecurityPersonVerdict(agg Aggregate, reports []PerspectiveReport, opts AggregateOptions) Aggregate {
	if !opts.SendBackNonSecurityPersonVerdict || agg.Verdict != VerdictRequiresHuman {
		return agg
	}
	if agg.SecurityRoutedToPerson || strings.TrimSpace(agg.DecisionFinding) != "" {
		return agg
	}
	// A question the review put to the owner (the reviewer's decision
	// question) is a choice the owner owes. No author can answer it, so it is
	// never turned into a change request.
	if strings.TrimSpace(agg.DecisionQuestion) != "" {
		return agg
	}
	for _, r := range reports {
		if r.DecisionRequested && strings.TrimSpace(r.DecisionQuestion) != "" {
			return agg
		}
	}
	// A perspective other than security can still be the one that saw the
	// security matter: it marked the change high-risk, or its words or its
	// finding flag insecure behaviour or a sensitive path. On a pull request
	// the hive wrote, the aggregate records no DecisionFinding for that, so
	// the same predicate a contributor's pull request is held on is asked
	// here (IsSecuritySensitiveFinding): anything it flags stays a person's.
	if _, backed := securityFindingAcross(ScopeEffectiveReportsAt(reports, opts.BlockAt), SecuritySensitivePaths(opts.SensitivePaths)); backed {
		return agg
	}
	maxFix := opts.MaxFixAttempts
	if maxFix <= 0 {
		maxFix = DefaultFixCycleCap
	}
	if opts.FixAttempts >= maxFix {
		return agg
	}
	asked := false
	for _, r := range ScopeEffectiveReportsAt(reports, opts.BlockAt) {
		if r.NotApplicable || (r.Verdict != VerdictRequiresHuman && !r.DecisionRequested) {
			continue
		}
		if r.Perspective == PerspectiveSecurity {
			return agg
		}
		asked = true
	}
	if !asked {
		return agg
	}
	agg.Verdict = VerdictChangesRequested
	agg.FixCycle = true
	markRequiresHumanPerspectivesAsChangesRequested(&agg)
	agg.RequiresHuman = false
	agg.DecisionRequested = false
	agg.DecisionQuestion = ""
	agg.Reasons = append(append([]string{}, agg.Reasons...), NonSecurityPersonVerdictReason)
	sortReasons(agg.Reasons)
	return agg
}
