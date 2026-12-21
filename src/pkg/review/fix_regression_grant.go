package review

import (
	"strings"

	"github.com/hivecommons/hive/pkg/escalation"
)

// Regression grant (hivecommons/hive#23643): the re-engagement cap is spent
// the same way whether the fixer keeps failing on one finding or each of its
// attempts closes its finding and the next review finds something new. When
// the attempt that spent the cap closed every finding it was kicked for and
// the review of the head it pushed blocks only on findings the earlier head
// did not have, each with a concrete fix, that head earns one more attempt
// limited to those findings. A head whose review repeats an earlier finding
// parks as before, and so does the head the granted attempt pushes.

// RegressionGrantAttempts is how many fix attempts past
// escalation.MaxReEngagements a head earns under the regression grant.
const RegressionGrantAttempts = 1

// stillOpenSummaryTerms mark a blocking perspective's summary that says an
// earlier finding was not fixed; a head carrying one gets no grant.
var stillOpenSummaryTerms = []string{"still present", "still not", "not addressed", "not fixed", "unaddressed", "unresolved", "persists"}

// RegressionGrantFor returns the findings the regression grant limits head's
// next fix to, and whether head of repo#number earns that fix. It holds when
// the newest fix recorded for the PR spent the cap exactly
// (escalation.MaxReEngagements), it was kicked for another head, head's
// verdict is changes_requested, and regressionFindings finds head's blocking
// findings all new against the verdict on the head that fix was kicked for.
func RegressionGrantFor(state DispatchState, artifact Artifact, repo string, number int, head string) ([]PerspectiveFinding, bool) {
	last, ok := lastFixRecord(state, repo, number)
	if !ok || last.Attempts != escalation.MaxReEngagements {
		return nil, false
	}
	if strings.TrimSpace(head) == "" || strings.TrimSpace(last.HeadSHA) == "" || SameHeadSHA(last.HeadSHA, head) {
		return nil, false
	}
	cur, ok := artifact.AggregateFor(repo, number, head)
	if !ok || cur.Verdict != VerdictChangesRequested {
		return nil, false
	}
	prev, ok := artifact.AggregateFor(repo, number, last.HeadSHA)
	if !ok {
		return nil, false
	}
	return regressionFindings(cur, prev)
}

// WithRegressionGrant clears an exhausted status's reason while head holds
// the regression grant (RegressionGrantFor), so the stage engine keeps the
// PR fixing for the one attempt the dispatcher kicks on its next cycle
// instead of parking or re-authoring it.
func (s FixDispatchStatus) WithRegressionGrant(state DispatchState, artifact Artifact, repo string, number int, head string) FixDispatchStatus {
	if !s.Exhausted() {
		return s
	}
	if _, ok := RegressionGrantFor(state, artifact, repo, number, head); ok {
		s.Reason = ""
	}
	return s
}

// RegressionFixReason heads the granted fix's findings in its prompt.
const RegressionFixReason = "Regression grant: the previous fix attempt closed the findings it was kicked for, and the review of the head it pushed found only the new finding(s) below. Fix only these, as the review describes, and change nothing else."

// regressionFixAggregate is agg narrowed to the findings the regression
// grant's fix is limited to, for its prompt.
func regressionFixAggregate(agg Aggregate, findings []PerspectiveFinding) Aggregate {
	agg.Reasons = []string{RegressionFixReason}
	agg.Findings = findings
	return agg
}

// lastFixRecord is the fix with the highest attempt number recorded for
// repo#number, pending or delivered; the later kick wins a tie.
func lastFixRecord(state DispatchState, repo string, number int) (FixAttempt, bool) {
	var out FixAttempt
	found := false
	consider := func(f FixAttempt) {
		if f.Number != number || !sameRepoLoose(f.Repo, repo) {
			return
		}
		if !found || f.Attempts > out.Attempts || (f.Attempts == out.Attempts && f.Dispatched.After(out.Dispatched)) {
			out, found = f, true
		}
	}
	for _, f := range state.Fixes {
		consider(FixAttempt{Repo: f.Repo, Number: f.Number, HeadSHA: f.HeadSHA, Agent: f.Agent, Attempts: f.Attempts, Dispatched: f.Dispatched, Reroute: f.Reroute})
	}
	for _, f := range state.FixAttempts {
		consider(f)
	}
	return out, found
}

// regressionFindings returns cur's blocking findings when every one of them
// is new against prev (no blocking finding of prev carries its title), each
// names a concrete fix (ConcreteRemediationText), prev blocked on at least
// one finding (the fix had something to close), and no blocking
// perspective's summary on cur says an earlier finding is still open.
func regressionFindings(cur, prev Aggregate) ([]PerspectiveFinding, bool) {
	for _, s := range cur.BlockSummaries {
		q := strings.ToLower(s)
		for _, term := range stillOpenSummaryTerms {
			if strings.Contains(q, term) {
				return nil, false
			}
		}
	}
	earlier := map[string]bool{}
	for _, f := range prev.Findings {
		if blockingFinding(prev.HiveAuthored, f.Perspective, f.Finding) {
			earlier[findingIdentity(f)] = true
		}
	}
	if len(earlier) == 0 {
		return nil, false
	}
	var out []PerspectiveFinding
	for _, f := range cur.Findings {
		if !blockingFinding(cur.HiveAuthored, f.Perspective, f.Finding) {
			continue
		}
		if earlier[findingIdentity(f)] || !ConcreteRemediationText(f.Finding.Title+" "+f.Finding.Summary) {
			return nil, false
		}
		out = append(out, f)
	}
	return out, len(out) > 0
}

// findingIdentity is a finding's title (its summary when untitled),
// lower-cased with whitespace collapsed, so a re-review naming the same
// finding matches it.
func findingIdentity(f PerspectiveFinding) string {
	text := f.Finding.Title
	if strings.TrimSpace(text) == "" {
		text = f.Finding.Summary
	}
	return strings.Join(strings.Fields(strings.ToLower(text)), " ")
}
