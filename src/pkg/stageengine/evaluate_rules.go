package stageengine

import (
	"slices"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/workflowmodel"
)

// workflowRuleObservations carries the observations that have no dedicated
// evaluator field. Other forge adapters may leave unreported facts unset.
func workflowRuleObservations(f Facts) map[string]string {
	out := map[string]string{"pipeline.status": pipelineStatus(f)}
	if f.PR != nil {
		out["pr.dco"] = dcoName(f.PR.DCO)
		out["pr.head_fresh"] = strconv.FormatBool(f.PR.HeadFresh)
		out["pr.base"] = f.PR.BaseRef
		out["pr.review"] = reviewName(f.PR.Review.State)
		out["pr.checks"] = checksName(f.PR.Checks)
	}
	if f.Issue != nil {
		out["issue.stalled"] = strconv.FormatBool(f.Issue.Stalled)
	}
	return out
}

// holdsEvalFactIn evaluates a rule predicate under bundle p: time facts
// read p's windows and f.Clock, every other fact goes to holdsEvalFact.
func holdsEvalFactIn(p *workflowmodel.Profile, f EvalFacts, opener Opener, pred workflowmodel.Predicate) bool {
	if workflowmodel.IsTimeFact(pred.Fact) {
		return p.HoldsTime(pred, f.Clock)
	}
	return holdsEvalFact(f, opener, pred)
}

func holdsEvalFact(f EvalFacts, opener Opener, p workflowmodel.Predicate) bool {
	if p.Fact == "labels" {
		if f.Labels == nil {
			return false
		}
		has := slices.ContainsFunc(f.Labels, func(label string) bool { return matchGlob(p.Value, label) })
		return (p.Op == workflowmodel.OpHas) == has
	}
	value, known := evalRuleValue(f, opener, p.Fact)
	if !known {
		return false
	}
	if workflowmodel.Facts[p.Fact] == workflowmodel.FactBool {
		return (p.Op == workflowmodel.OpTrue && value == "true") ||
			(p.Op == workflowmodel.OpFalse && value == "false")
	}
	equal := strings.EqualFold(value, p.Value)
	return (p.Op == workflowmodel.OpIs) == equal
}

func evalRuleValue(f EvalFacts, opener Opener, fact string) (string, bool) {
	switch fact {
	case "open":
		return strconv.FormatBool(f.Open), true
	case "merged":
		return strconv.FormatBool(f.Merged), true
	case "draft":
		return strconv.FormatBool(f.Draft), true
	case "hold":
		return strconv.FormatBool(f.HeldByPerson || f.HoldLabel != ""), true
	case "park":
		return strconv.FormatBool(f.NeedsHuman || f.DecisionRequested || (f.Issue != nil && f.Issue.PossiblyExists)), true
	case "origin":
		return f.Origin, f.Origin != ""
	case "author.kind":
		switch opener.Class {
		case OpenerHive:
			return "hive", true
		case OpenerContributor:
			return "clanker", true
		case OpenerPerson:
			return "human", true
		case OpenerAutomation:
			return "automation", true
		default:
			return "unknown", true
		}
	}
	if f.Issue != nil {
		switch fact {
		case "issue.bucket":
			return string(f.Issue.Bucket), f.Issue.Bucket != ""
		case "issue.claimed":
			return strconv.FormatBool(f.Issue.Claimed), true
		case "issue.covered":
			return strconv.FormatBool(f.Issue.CoveredByPR), true
		case "issue.open_children":
			return strconv.FormatBool(f.Issue.OpenChildren > 0), true
		}
	}
	if f.PR != nil {
		switch fact {
		case "pr.changes_requested":
			return strconv.FormatBool(f.PR.ChangesRequested), true
		case "pr.conflicting":
			if f.PR.Conflicting != TriUnknown {
				return strconv.FormatBool(f.PR.Conflicting == TriYes), true
			}
		}
	}
	if value, ok := f.RuleFacts[fact]; ok {
		return value, true
	}
	if f.PR != nil {
		switch fact {
		case "pr.checks":
			switch f.PR.Checks {
			case ChecksPassed:
				return "green", true
			case ChecksPending:
				return "pending", true
			case ChecksFailed, ChecksCancelled:
				return "red", true
			}
		case "pr.review":
			if f.PR.ChangesRequested {
				return "changes_requested", true
			}
			if f.PR.Approved == TriYes {
				return "approved", true
			}
		}
	}
	return "", false
}
