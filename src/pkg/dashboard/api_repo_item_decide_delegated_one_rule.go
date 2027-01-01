package dashboard

import (
	"strings"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/delegatedecision"
	"github.com/hivecommons/hive/pkg/stageengine"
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

// trackerRowOutcome is the row, with the one rule's answer, for repo#number as the last
// tracker build resolved it; nil when the board has no such row or the rule
// did not run for it.
func (s *Server) trackerRowOutcome(repoFull string, number int, kind string) *StageTrackerSimple {
	if s == nil {
		return nil
	}
	s.stageTrackerCacheMu.Lock()
	defer s.stageTrackerCacheMu.Unlock()
	for i := range s.stageTrackerCache.items {
		it := &s.stageTrackerCache.items[i]
		if it.Number == number && it.Kind == kind && strings.EqualFold(it.Repo, repoFull) && it.Simple != nil && it.Simple.Outcome != nil {
			row := *it.Simple
			return &row
		}
	}
	return nil
}

// trackerRowVerdict is the one verdict the last tracker build left on
// repo#number's row (hivecommons/hive#28657); nil when the board has no such
// row or decisions.board_verdict kept the legacy answer, in which case the
// dialog reads the one rule's outcome as before.
func trackerRowVerdict(s *Server, repoFull string, number int, kind string) *StageTrackerVerdict {
	if s == nil {
		return nil
	}
	s.stageTrackerCacheMu.Lock()
	defer s.stageTrackerCacheMu.Unlock()
	for i := range s.stageTrackerCache.items {
		it := &s.stageTrackerCache.items[i]
		if it.Number == number && it.Kind == kind && strings.EqualFold(it.Repo, repoFull) && it.Simple != nil && it.Simple.Verdict != nil {
			return it.Simple.Verdict
		}
	}
	return nil
}

// delegatedPlanFromVerdict is the plan for an item the one verdict does not
// ask a person about: there is then nothing to decide, and the dialog says
// what the verdict says the hive is doing. nil when the verdict asks, or the
// row carries none.
func delegatedPlanFromVerdict(s *Server, repoFull string, number int, itemType string) *delegatedDecisionPlan {
	v := trackerRowVerdict(s, repoFull, number, itemType)
	if v == nil || v.Ask != nil || v.abstained() {
		return nil
	}
	switch stageengine.ActionKind(v.Next.Kind) {
	case stageengine.ActionDone, stageengine.ActionLabel, stageengine.ActionMerge,
		stageengine.ActionHandToWorker, stageengine.ActionWait, stageengine.ActionStuck:
	default:
		return nil
	}
	return &delegatedDecisionPlan{
		Repo: repoFull, Number: number, Type: itemType,
		Would: delegatedWouldNothing, Rule: delegatedRuleVerdict,
		Summary: askpolicy.PlainLogins(delegatedNothingLead + v.Next.Reason),
		Why:     delegatedNothingWhy,
		// Nothing for the hive to do on a press: the dialog offers no
		// "Let hive do that".
		Cannot:       true,
		Consequences: []string{},
		Alternatives: []StageTrackerDecisionOption{},
	}
}

// delegatedRuleVerdict names the evaluator behind a nothing-to-decide plan.
const delegatedRuleVerdict = "verdict"

// delegatedPlanFromOutcome is the plan for an item the one rule does not ask
// a person about: the hive is taking a step, waits on something named, waits
// for something only the owner can do, or is stuck. There is then nothing to
// decide, and the dialog says what the row says. nil when the rule is
// off, the board has no answer for the item, or the item asks (or is
// still parked on GitHub): the delegate's own policy then runs as before.
func (s *Server) delegatedPlanFromOutcome(repoFull string, number int, itemType string) *delegatedDecisionPlan {
	// In report mode too: the row already says what the rule says there
	// (stageTrackerApplyAskPolicy), and the dialog must not say another thing.
	if s.oneRuleMode() == config.OneRuleModeOff {
		return nil
	}
	row := s.trackerRowOutcome(repoFull, number, itemType)
	if row == nil {
		return nil
	}
	if row.Rerun != nil {
		return delegatedRerunPlan(repoFull, number, itemType, row)
	}
	o, line := row.Outcome, strings.TrimSpace(row.Outcome.Line)
	if why := strings.TrimSpace(row.wholeWhy()); why != "" && row.Marker == simpleMarkerBlocked && o.State == string(askpolicy.StateOutsideWait) {
		// The row's own sentence names what the block waits for and who is on
		// it (stageTrackerSetBlockerWork).
		line = why
	}
	switch askpolicy.State(o.State) {
	case askpolicy.StateMoving, askpolicy.StateOutsideWait, askpolicy.StateOwnerWait, askpolicy.StateStuck:
	default:
		return nil
	}
	return &delegatedDecisionPlan{
		Repo: repoFull, Number: number, Type: itemType,
		Would: delegatedWouldNothing, Rule: delegatedRuleOneRule,
		Summary: askpolicy.PlainLogins(delegatedNothingLead + line),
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
// sentence is the preview's, naming the step the hive is on. While the row
// carries the one verdict, that is what is read (hivecommons/hive#28657):
// the same answer the page renders.
func (s *Server) delegatedDecideRefusal(repoFull string, number int, itemType string) (string, bool) {
	if plan := delegatedPlanFromVerdict(s, repoFull, number, itemType); plan != nil {
		return plan.Summary, true
	}
	plan := s.delegatedPlanFromOutcome(repoFull, number, itemType)
	if plan == nil || plan.Would == delegatedWouldRerun {
		return "", false
	}
	return plan.Summary, true
}

// approveRefusal is why an approval is not recorded on an item the row says the
// hive is moving by itself: nothing asks for one, and the sentence names the
// step the hive is on. A blocked, stuck or waiting item is not refused: there a
// person's approval is how it moves again.
func (s *Server) approveRefusal(repoFull string, number int, itemType string) (string, bool) {
	if v := trackerRowVerdict(s, repoFull, number, itemType); v != nil && !v.abstained() {
		// The one verdict has the answer: an item it does not ask about is
		// not approved while the hive moves it by itself. A blocked, stuck
		// or waiting item is not refused: there a person's approval is how
		// it moves again. An abstaining verdict answered nothing, so the
		// legacy row decides below, as delegatedDecideRefusal falls through.
		if v.Ask != nil || v.Next.Kind == string(stageengine.ActionStuck) || v.Next.Kind == string(stageengine.ActionWait) {
			return "", false
		}
		if plan := delegatedPlanFromVerdict(s, repoFull, number, itemType); plan != nil {
			return plan.Summary, true
		}
		return "", false
	}
	row := s.trackerRowOutcome(repoFull, number, itemType)
	if row == nil || row.NeedsDecision || row.Outcome.State != string(askpolicy.StateMoving) {
		return "", false
	}
	return s.delegatedDecideRefusal(repoFull, number, itemType)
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
	out.Question = strip(p.Question)
	if p.Choices != nil {
		out.Choices = make([]delegatedPlanChoice, len(p.Choices))
		for i, c := range p.Choices {
			c.Text, c.Evidence = strip(c.Text), strip(c.Evidence)
			out.Choices[i] = c
		}
	}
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
