package review

import (
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/escalation"
)

// FixDispatchStatus is the fixer's standing on one PR head, read from the
// persisted dispatch state: is a fix job in flight, and if not, why the
// dispatcher refuses to start one (hivecommons/hive#15744). The stage engine
// and the tracker consult it so a 070 row never claims "the hive is fixing
// it" when the fixer has in fact given up or is otherwise excluded.
type FixDispatchStatus struct {
	// Active is true when a pending fix for this head is on the books.
	Active bool
	// Agent is the fixer holding the pending fix (Active only).
	Agent string
	// Reason is the FixDispatchExcluded* reason when no fix is active and the
	// dispatcher would refuse to start one; "" when a fix could be kicked.
	Reason string
	// Attempts is the highest attempt number recorded for the PR.
	Attempts int
	// LastDispatched is when the newest fix recorded for the PR (any head)
	// was kicked; zero when none is.
	LastDispatched time.Time
	// Rerouted counts the distinct attempts the reroute policy dispatched
	// for the PR (PendingFix.Reroute / FixAttempt.Reroute): attempts past
	// the cap that a direction or regression grant allowed are not counted.
	Rerouted int
}

// DirectionGrantOpen reports whether req, the person's answer standing on
// head, earns that head one fix attempt past the re-engagement cap
// (hivecommons/hive#23538): a direction recorded after the newest fix
// kicked for the PR, lastDispatched. The dashboard's "Give direction"
// promises a fix starting from the person's words; without the grant the
// dispatcher refused it as fix-attempts-exhausted and the PR re-parked at
// 085. The grant is spent by the kick it allows: that fix is dispatched
// after the direction, so the head reads exhausted again once it is done
// with no new head.
func DirectionGrantOpen(req HumanChangeRequest, head string, lastDispatched time.Time) bool {
	if req.IsApproval() || strings.TrimSpace(req.Body) == "" || !SameHeadSHA(req.HeadSHA, head) || req.RecordedAt.IsZero() {
		return false
	}
	return req.RecordedAt.After(lastDispatched)
}

// WithDirectionGrant clears an exhausted status's reason while a person's
// direction standing on head holds the grant DirectionGrantOpen describes,
// so the stage engine, the tracker and the overview cards all read the head
// as fixable until the granted fix is kicked (hivecommons/hive#23538).
func (s FixDispatchStatus) WithDirectionGrant(store HumanChangeRequestStore, repo string, number int, head string) FixDispatchStatus {
	if !s.Exhausted() {
		return s
	}
	if req, ok := DecisionAnswerFor(store, repo, number, head); ok && DirectionGrantOpen(req, head, s.LastDispatched) {
		s.Reason = ""
	}
	return s
}

// Exhausted reports whether the fixer has hit the re-engagement cap.
func (s FixDispatchStatus) Exhausted() bool {
	return !s.Active && s.Reason == FixDispatchExcludedAttemptsExhausted
}

// DecisionNoChange reports whether the fix run for a person's decision on
// the head ended with no new head, so the head waits on that person
// (hivecommons/hive#23273).
func (s FixDispatchStatus) DecisionNoChange() bool {
	return !s.Active && s.Reason == FixDispatchExcludedDecisionNoChange
}

// Excluded reports whether no fix is active and a reason bars dispatch.
func (s FixDispatchStatus) Excluded() bool {
	return !s.Active && s.Reason != ""
}

// FixDispatchStatusFor derives the fixer's standing on repo#number at head
// from state. Repo names are matched loosely (bare vs owner/name) because the
// dispatch state records the org-qualified form while callers may hold
// either. A head of "" matches any head of the PR.
func FixDispatchStatusFor(state DispatchState, repo string, number int, head string) FixDispatchStatus {
	var out FixDispatchStatus
	if number <= 0 {
		return out
	}
	rerouted := map[int]bool{}
	headMatches := func(sha string) bool {
		return strings.TrimSpace(head) == "" || SameHeadSHA(sha, head)
	}
	for _, f := range state.Fixes {
		if f.Number != number || !sameRepoLoose(f.Repo, repo) {
			continue
		}
		if f.Attempts > out.Attempts {
			out.Attempts = f.Attempts
		}
		if f.Dispatched.After(out.LastDispatched) {
			out.LastDispatched = f.Dispatched
		}
		if f.Reroute {
			rerouted[f.Attempts] = true
		}
		if headMatches(f.HeadSHA) {
			out.Active, out.Agent = true, f.Agent
		}
	}
	for _, f := range state.FixAttempts {
		if f.Number != number || !sameRepoLoose(f.Repo, repo) {
			continue
		}
		if f.Attempts > out.Attempts {
			out.Attempts = f.Attempts
		}
		if f.Dispatched.After(out.LastDispatched) {
			out.LastDispatched = f.Dispatched
		}
		if f.Reroute {
			rerouted[f.Attempts] = true
		}
	}
	out.Rerouted = len(rerouted)
	if out.Active {
		return out
	}
	// Ahead of the attempt cap: a decision that needed no change goes back
	// to its person, never to the re-author a spent cap leads to.
	for _, h := range state.Human {
		if h.Number == number && sameRepoLoose(h.Repo, repo) && headMatches(h.HeadSHA) && strings.HasPrefix(h.Reason, DecisionNoChangeHumanDecisionReason+":") {
			out.Reason = FixDispatchExcludedDecisionNoChange
			return out
		}
	}
	if out.Attempts >= escalation.MaxReEngagements {
		out.Reason = FixDispatchExcludedAttemptsExhausted
		return out
	}
	for _, h := range state.Human {
		if h.Number != number || !sameRepoLoose(h.Repo, repo) || !headMatches(h.HeadSHA) {
			continue
		}
		switch {
		case h.Reason == FixAttemptsExhaustedHumanDecisionReason:
			out.Reason = FixDispatchExcludedAttemptsExhausted
			if out.Attempts < escalation.MaxReEngagements {
				out.Attempts = escalation.MaxReEngagements
			}
			return out
		case h.Reason == NoPushCapableFixerHumanDecisionReason:
			out.Reason = FixDispatchExcludedNoPushCapableFixer
			return out
		case strings.Contains(h.Reason, "no enabled kick-capable fixer"):
			out.Reason = FixDispatchExcludedNoEnabledFixer
			return out
		}
	}
	for _, w := range state.Withheld {
		if w.Number == number && sameRepoLoose(w.Repo, repo) && headMatches(w.HeadSHA) {
			out.Reason = w.Excluded
			if out.Reason == "" { // written before the field existed
				out.Reason = FixDispatchExcludedNotHiveAuthored
			}
			return out
		}
	}
	return out
}

// FixAttemptsFromState is AggregateOptions.FixAttemptsFor read from the
// dispatch state: the attempts FixDispatchStatusFor counts for the PR (the
// count dispatchFix refuses another fix at, escalation.MaxReEngagements,
// which is also DefaultFixCycleCap) while no fix is pending on the head
// being judged, and zero while one is, so a fix still running cannot hand
// the head to a person before the head it pushes is reviewed. include names
// the PRs it answers for; nil answers for none.
func FixAttemptsFromState(state DispatchState, include func(repo string, number int) bool) func(repo string, number int, headSHA string) int {
	if include == nil {
		return nil
	}
	return func(repo string, number int, headSHA string) int {
		if !include(repo, number) {
			return 0
		}
		status := FixDispatchStatusFor(state, repo, number, headSHA)
		if status.Active {
			return 0
		}
		return status.Attempts
	}
}

// FixDispatchExclusionText renders a dispatch exclusion reason as the short
// phrase the tracker caption and the 085 decision comment use.
func FixDispatchExclusionText(s FixDispatchStatus) string {
	switch s.Reason {
	case FixDispatchExcludedAttemptsExhausted:
		return "fixer gave up after " + strconv.Itoa(s.Attempts) + " attempts"
	case FixDispatchExcludedNoEnabledFixer:
		return "no enabled fixer agent"
	case FixDispatchExcludedNoPushCapableFixer:
		return "no fixer agent can push to the PR branch"
	case FixDispatchExcludedNotHiveAuthored, FixDispatchExcludedNotHiveAuthoredDCO:
		return "not hive-authored — the hive does not push to it"
	case FixDispatchExcludedDuplicateHeld:
		return "held as a duplicate of another pull request"
	case FixDispatchExcludedSupersededByHive:
		return "the hive's own copy of this pull request takes the fixes"
	case FixDispatchExcludedOtherBotAuthor:
		return "another bot owns the branch and would overwrite a fix"
	case FixDispatchExcludedPending:
		return "fix already dispatched"
	case FixDispatchExcludedDecisionNoChange:
		return "the fix run for the decision pushed no new head"
	case "":
		return ""
	}
	return s.Reason
}
