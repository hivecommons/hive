package dashboard

import (
	"strings"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/delegatedecision"
)

// The "Let hive decide" dialog and the row are built from one answer
// (hivecommons/hive#27736). The row carries the one rule's outcome
// (StageTrackerSimple.Outcome, set by stageTrackerApplyAskPolicy); this file
// makes the dialog read it before the delegate's own policy runs.

// The plan's vocabulary for an item the rule does not ask about.
const (
	// delegatedWouldNothing is the verdict of a plan with nothing to decide.
	delegatedWouldNothing = "nothing-to-decide"
	// delegatedRuleOneRule names the rule behind it.
	delegatedRuleOneRule = "one-rule"
	// delegatedNothingWhy is the plan's one plain reason.
	delegatedNothingWhy = "The hive does not ask a person about this: it is handling it."
	// delegatedNothingLead opens the plan's sentence.
	delegatedNothingLead = "Nothing to decide. "
)

// trackerRowOutcome is the one rule's answer for repo#number as the last
// tracker build resolved it; nil when the board has no such row or the rule
// did not run for it.
func (s *Server) trackerRowOutcome(repoFull string, number int, kind string) *StageTrackerOutcome {
	if s == nil {
		return nil
	}
	s.stageTrackerCacheMu.Lock()
	defer s.stageTrackerCacheMu.Unlock()
	for i := range s.stageTrackerCache.items {
		it := &s.stageTrackerCache.items[i]
		if it.Number == number && it.Kind == kind && strings.EqualFold(it.Repo, repoFull) && it.Simple != nil {
			return it.Simple.Outcome
		}
	}
	return nil
}

// delegatedPlanFromOutcome is the plan for an item the one rule does not ask
// a person about: the hive is taking a step, waits on something named, waits
// for something only the owner can do, or is stuck. There is then nothing to
// decide, and the dialog says what the row says. nil when the rule is not
// enforced, the board has no answer for the item, or the item asks (or is
// still parked on GitHub): the delegate's own policy then runs as before.
func (s *Server) delegatedPlanFromOutcome(repoFull string, number int, itemType string) *delegatedDecisionPlan {
	if s.oneRuleMode() != config.OneRuleModeEnforce {
		return nil
	}
	o := s.trackerRowOutcome(repoFull, number, itemType)
	if o == nil {
		return nil
	}
	switch askpolicy.State(o.State) {
	case askpolicy.StateMoving, askpolicy.StateOutsideWait, askpolicy.StateOwnerWait, askpolicy.StateStuck:
	default:
		return nil
	}
	return &delegatedDecisionPlan{
		Repo: repoFull, Number: number, Type: itemType,
		Would: delegatedWouldNothing, Rule: delegatedRuleOneRule,
		Summary: askpolicy.PlainLogins(delegatedNothingLead + strings.TrimSpace(o.Line)),
		Why:     delegatedNothingWhy,
		// Nothing for the hive to do on a press: the dialog offers no
		// "Let hive do that".
		Cannot:       true,
		Consequences: []string{},
		Alternatives: []StageTrackerDecisionOption{},
	}
}

// delegatedDecideRefusal is why "Let hive decide" is not run on an item: the
// one rule does not ask a person about it, so there is nothing to decide. The
// sentence is the preview's, naming the step the hive is on.
func (s *Server) delegatedDecideRefusal(repoFull string, number int, itemType string) (string, bool) {
	plan := s.delegatedPlanFromOutcome(repoFull, number, itemType)
	if plan == nil {
		return "", false
	}
	return plan.Summary, true
}

// plain is the plan as the dialog shows it: every sentence names people by
// their bare login, never with an at-mention (hivecommons/hive#27736). It
// returns a copy, so a cached plan is never written to.
func (p *delegatedDecisionPlan) plain() delegatedDecisionPlan {
	out := *p
	strip := askpolicy.PlainLogins
	each := func(in []string) []string {
		if in == nil {
			return nil
		}
		lines := make([]string, len(in))
		for i, line := range in {
			lines[i] = strip(line)
		}
		return lines
	}
	out.Summary, out.Why, out.Primary, out.Rationale = strip(p.Summary), strip(p.Why), strip(p.Primary), strip(p.Rationale)
	out.RulePlain, out.Unchecked, out.SentinelFinding = strip(p.RulePlain), strip(p.Unchecked), strip(p.SentinelFinding)
	out.Consequences, out.Notes = each(p.Consequences), each(p.Notes)
	if p.Ladder != nil {
		ladder := *p.Ladder
		ladder.Decision, ladder.Reason, ladder.RuledOut = strip(ladder.Decision), strip(ladder.Reason), each(ladder.RuledOut)
		out.Ladder = &ladder
	}
	if p.Saw != nil {
		out.Saw = make([]delegatedecision.Fact, len(p.Saw))
		for i, fact := range p.Saw {
			fact.Value = strip(fact.Value)
			out.Saw[i] = fact
		}
	}
	if p.WhyNot != nil {
		out.WhyNot = make([]delegatedecision.WhyNot, len(p.WhyNot))
		for i, why := range p.WhyNot {
			why.Because = strip(why.Because)
			out.WhyNot[i] = why
		}
	}
	return out
}
