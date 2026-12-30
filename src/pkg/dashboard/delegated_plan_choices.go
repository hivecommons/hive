package dashboard

import (
	"strings"

	"github.com/hivecommons/hive/pkg/delegatedecision"
)

// Every ask is shown as a choice (hivecommons/hive#27736): the question, each
// way to answer it, the one the hive recommends, and what that rests on.

// delegatedPlanChoice is one way to answer the item's question.
type delegatedPlanChoice struct {
	Text string `json:"text"`
	// Recommended marks the one the hive would take; Evidence says why, on
	// that one alone.
	Recommended bool   `json:"recommended,omitempty"`
	Evidence    string `json:"evidence,omitempty"`
}

// delegatedChoiceDelegate names the button that takes the hive's own step.
const delegatedChoiceDelegate = "Let hive do that"

// delegatedPlanChoose fills the plan's question and choices. Where the item
// lists options of its own, those are the choices; otherwise they are the
// dialog's buttons. One way to answer is not a choice and lists nothing.
func (s *Server) delegatedPlanChoose(plan *delegatedDecisionPlan, in delegatedecision.Input, d delegatedecision.Decision) {
	plan.Question = strings.TrimSpace(in.Question)
	if plan.Question == "" {
		if row := s.trackerRowOutcome(in.Repo, in.Number, plan.Type); row != nil && row.NeedsDecision {
			plan.Question = strings.TrimSpace(row.wholeWhy())
		}
	}
	evidence := strings.TrimSpace(nonEmpty(plan.Rationale, nonEmpty(d.Rationale, plan.Why)))
	var choices []delegatedPlanChoice
	add := func(text string, recommended bool) {
		c := delegatedPlanChoice{Text: text, Recommended: recommended}
		if recommended {
			c.Evidence = evidence
		}
		choices = append(choices, c)
	}
	options, recommended := in.Options, in.RecommendedOption
	if len(options) == 0 && in.Kind == delegatedecision.KindPR && s.deps != nil && s.deps.GHClient != nil {
		// A reviewer's question to the owner may list its own options. They
		// are the reviewer's words, so they are quoted, never followed.
		options, recommended = s.deps.GHClient.IssueDecisionOptions(plan.Question, nil, nil)
	}
	if len(options) > 1 {
		// The option the decision takes; an owner-only or refused decision
		// takes none, and the one the item itself recommends is named.
		pick := recommended
		if d.Option != nil {
			pick = d.Option.Label
		} else if in.ConflictingRecommendation != "" {
			pick = "" // a later comment recommends another: no single one stands
		}
		for _, o := range options {
			name := delegatedPlanOptionName(o)
			add(delegatedecision.CapitalizeFirst(name), pick != "" && strings.EqualFold(o.Label, pick))
		}
	} else {
		if plan.OwnerAction != nil {
			add(plan.OwnerAction.Label, d.Rule != delegatedecision.RuleOwnerQuestion) // a question for the owner has no recommended answer
		} else if !plan.Cannot {
			add(nonEmpty(plan.Primary, delegatedChoiceDelegate), plan.Primary != nextStepSayButton) // saying why it cannot decide recommends nothing
		}
		for _, alt := range plan.Alternatives {
			if alt.Enabled {
				text := alt.Label
				if alt.Consequence != "" {
					text += ": " + alt.Consequence
				}
				add(text, false)
			}
		}
	}
	if len(choices) > 1 {
		plan.Choices = choices
	}
}
