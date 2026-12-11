package scheduler

import (
	"strings"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// Active stacking on the fix-main PR (hivecommons/hive#22889, part of
// #22840).
//
// While a repository's default branch is red past its threshold, the
// red-main breaker (#13630, #22641, #22656) sends one fix-main task and
// refuses new PRs there, so new work queues behind the red base and pays a
// refresh and a full CI round once the fix lands. With
// governor.stacked_prs.mode dependent (or family), new hive work offered for
// that repository is told instead to branch off the open fix-main PR's head
// and open its PR as the next layer of that PR's GitHub native stack: its CI
// runs on a base where the red check is fixed, and it lands right after the
// fix, bottom-up. Existing held PRs are not restacked (that would be a
// force-push, which the #22715 rules avoid); they keep the single re-run
// once main is green.
//
// The guards are dependent mode's (planLayerOn), plus:
//   - the repository has a red-main fact with a primary fix PR that no stack
//     PR carries (a carried fix lands with its stack: #22656);
//   - that fix PR is open and in this kick's PR view;
//   - the issue is not the red-main tracking issue itself (that is the fix).
//
// Anything else leaves the kick exactly as without this file.

// Reasons planRedMainLayer does not stack (log values).
const (
	stackHoldMainNotRed  = "default branch is not red"
	stackHoldNoFixMainPR = "no open fix-main PR in view"
	stackHoldFixCarried  = "fix-main PR is carried by a stack PR"
	stackHoldIsTracking  = "issue is the red-main tracking issue"
)

// planRedMainLayer decides whether issue, offered while its repository's
// default branch is red (fact), is dispatched as the next layer on the
// fix-main PR. It returns the plan, or the reason the issue is offered as
// before.
func planRedMainLayer(issue github.Issue, fact *github.RedMainFact, pol config.StackedPRsPolicy, prs []github.PullRequest, native bool) (stackLayerPlan, string) {
	return planRedMainLayerOwned(issue, fact, pol, prs, native, nil)
}

// planRedMainLayerOwned is planRedMainLayer with the second ownership test
// for the fix-main PR (prereqOwned, #22903).
func planRedMainLayerOwned(issue github.Issue, fact *github.RedMainFact, pol config.StackedPRsPolicy, prs []github.PullRequest, native bool, owned func(github.PullRequest) bool) (stackLayerPlan, string) {
	if !stackActive(pol.Mode) {
		return stackHoldPlan(stackHoldModeOff)
	}
	if !native {
		return stackHoldPlan(stackHoldNoNativeStacks)
	}
	if fact == nil {
		return stackHoldPlan(stackHoldMainNotRed)
	}
	if fact.TrackingIssue > 0 && issue.Number == fact.TrackingIssue {
		return stackHoldPlan(stackHoldIsTracking)
	}
	fix := fact.PrimaryFix()
	if fix == nil || fix.Number <= 0 {
		return stackHoldPlan(stackHoldNoFixMainPR)
	}
	if fix.CarriedBy > 0 {
		return stackHoldPlan(stackHoldFixCarried)
	}
	var fixPR *github.PullRequest
	for i := range prs {
		pr := &prs[i]
		if pr.Number != fix.Number || !sameRepoSpelling(pr.Repo, fact.Repo) || !sameRepoSpelling(pr.Repo, issue.Repo) ||
			!pr.MergedAt.IsZero() || !pr.ClosedAt.IsZero() || (pr.State != "" && !strings.EqualFold(pr.State, github.PRStateOpen)) {
			continue
		}
		fixPR = pr
		break
	}
	if fixPR == nil {
		return stackHoldPlan(stackHoldNoFixMainPR)
	}
	plan, reason := planLayerOn(*fixPR, pol, owned)
	if reason != "" {
		return plan, reason
	}
	plan.FixesMain = true
	return plan, ""
}

// planRedMainStacks adds a fix-main layer plan for each ready issue that
// has no plan yet and whose repository is red with a stackable fix-main PR.
// With mode off for every repository, or no red repository, it returns
// plans unchanged and never asks the native-stack probe.
func (s *Scheduler) planRedMainStacks(ready []github.Issue, plans map[string]stackLayerPlan, lease *bundleLease) map[string]stackLayerPlan {
	if s == nil || s.cfg == nil || lease == nil || len(lease.redMain) == 0 {
		return plans
	}
	native, probed := false, false
	for _, issue := range ready {
		key := issueKey(issue)
		if _, ok := plans[key]; ok {
			continue
		}
		pol := s.cfg.Governor.StackedPRsPolicyFor(issue.Repo)
		if !stackActive(pol.Mode) {
			continue
		}
		fact := github.RedMainFactFor(lease.redMain, issue.Repo)
		if fact == nil {
			continue
		}
		if !probed {
			native, probed = s.nativeStacksAvailable(), true
		}
		plan, reason := planRedMainLayerOwned(issue, fact, pol, lease.prs, native, s.stackPrereqOwned())
		if reason != "" {
			if s.logger != nil {
				s.logger.Debug("active stacking: red-main issue not stacked on the fix", "issue", issueDisplayRef(issue), "reason", reason)
			}
			continue
		}
		if plans == nil {
			plans = map[string]stackLayerPlan{}
		}
		plans[key] = plan
		if s.logger != nil {
			s.logger.Info("active stacking: new work stacked on the fix-main PR",
				"issue", issueDisplayRef(issue), "fix", plan.Prereq, "base", plan.BaseRef, "layer", plan.Layer)
		}
	}
	return plans
}
