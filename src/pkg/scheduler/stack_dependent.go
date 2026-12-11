package scheduler

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// Active stacking, dependent mode (hivecommons/hive#22846, part of #22840).
//
// An issue with an open "blocked by" dependency is held out of the kick
// list until its blocker closes (#9839). When the blocker already has an
// open hive PR, that hold costs the whole open-to-merge time of the PR.
// With governor.stacked_prs.mode set to dependent (or family) the hive
// dispatches such an issue at once instead, as the next layer of a GitHub
// native stack: the agent branches off the prerequisite PR's head and opens
// its PR with that head branch as the base. From then on the existing
// native-stack rules (#22715) apply unchanged: only the lowest red layer
// gets fixes, no layer is updated alone, and the stack merges bottom-up.
//
// Every guard falls back to today's hold:
//   - mode off (the default) never stacks;
//   - the GitHub serving the hive must expose PullRequest.stackEntry;
//   - exactly one open blocker, in the issue's own repository (a layer has
//     one parent, and native stacks cannot cross repositories);
//   - exactly one open, same-repo (never a fork) PR closes that blocker;
//   - that PR is the hive's own: authored by the App, or a contributor-relay
//     PR the hub verified and recorded with this head branch and author
//     (github.RelayStackRecord, #22903). Never a plain person's PR head (the
//     #20634 / #20635 rules): a hive-attributed PR opened on a person's
//     credentials without a record does not count;
//   - if it is already a native-stack layer it must be the top one, and the
//     stack with the new layer must stay within max_layers.

// Reasons planDependentLayer holds an issue (log values).
const (
	stackHoldModeOff        = "mode off"
	stackHoldNoNativeStacks = "native stacks unavailable"
	stackHoldBlockers       = "not exactly one open blocker"
	stackHoldCrossRepo      = "blocker in another repository"
	stackHoldNoPrereqPR     = "no open PR closes the blocker"
	stackHoldAmbiguous      = "several open PRs close the blocker"
	stackHoldFork           = "prerequisite PR is from a fork"
	stackHoldPersonHead     = "prerequisite PR is not the hive's"
	stackHoldNotTop         = "prerequisite PR is not the top layer of its stack"
	stackHoldMaxLayers      = "stack would exceed max_layers"
)

// stackLayerPlan is how a dependency-blocked issue is dispatched as the
// next layer of a native stack.
type stackLayerPlan struct {
	// Prereq is the open hive PR the new layer stacks on.
	Prereq int
	// BaseRef is the prerequisite's head branch: the new layer's base.
	BaseRef string
	// Blocker is the issue key the prerequisite PR closes.
	Blocker string
	// Layer is the new layer's position in the stack (2 for a first stack).
	Layer int
	// FixesMain is set when Prereq is the fix-main PR of a red default
	// branch (stack_redmain.go, #22889) rather than a blocker's PR.
	FixesMain bool
	// Family is the decomposed root of a family-mode layer (#22848), 0 for
	// a dependent layer.
	Family int
	// Bottom is a family sibling that opens the bottom layer of a stack, on
	// the default branch (Prereq and BaseRef are empty).
	Bottom bool
	// FullStack is the top layer of the family's stack that is already at
	// MaxLayers, when Bottom starts a new stack because of it.
	FullStack int
	// MaxLayers is the resolved max_layers, for the family kick line.
	MaxLayers int
}

// kickLine is the instruction rendered under the issue's offer line.
func (p stackLayerPlan) kickLine() string {
	if p.Family > 0 {
		return p.familyKickLine()
	}
	if p.FixesMain {
		return fmt.Sprintf("    ↳ stacked dispatch: main is red and open PR #%d fixes it. Branch off `%s` (not the default branch) and open your PR with base `%s`, as layer %d of #%d's GitHub native stack (`gh stack` when available), so its CI runs on the fixed base and it lands right after the fix; write `Stacked on #%d` in the body. Do not push to #%d's branch.\n",
			p.Prereq, p.BaseRef, p.BaseRef, p.Layer, p.Prereq, p.Prereq, p.Prereq)
	}
	return fmt.Sprintf("    ↳ stacked dispatch: its blocker %s is in open PR #%d. Branch off `%s` (not the default branch) and open your PR with base `%s`, as layer %d of #%d's GitHub native stack (`gh stack` when available); write `Stacked on #%d` in the body. Do not push to #%d's branch.\n",
		p.Blocker, p.Prereq, p.BaseRef, p.BaseRef, p.Layer, p.Prereq, p.Prereq, p.Prereq)
}

// SetNativeStacksAvailable installs the probe for GitHub native stacks
// (github.Client.NativeStacksSupported). nil, the default, means
// unavailable: dependent work is held exactly as before.
func (s *Scheduler) SetNativeStacksAvailable(fn func() bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nativeStacks = fn
}

// SetStackPrereqOwned installs the second ownership test for stack
// prerequisites (#22903): a PR that is not App-authored counts as the
// hive's own when fn says so (github.RelayStackRecord.OwnsPR, the hub's
// record of verified contributor-relay PRs). nil, the default, keeps
// App-authored PRs only.
func (s *Scheduler) SetStackPrereqOwned(fn func(github.PullRequest) bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stackOwned = fn
}

func (s *Scheduler) stackPrereqOwned() func(github.PullRequest) bool {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.stackOwned
}

// prereqOwned is the ownership guard every stack prerequisite and family
// layer passes: App-authored, or owned says so. Callers have already
// refused a fork or empty head.
func prereqOwned(pr github.PullRequest, owned func(github.PullRequest) bool) bool {
	if pr.AppAuthored {
		return true
	}
	return owned != nil && owned(pr)
}

func (s *Scheduler) nativeStacksAvailable() bool {
	s.mu.RLock()
	fn := s.nativeStacks
	s.mu.RUnlock()
	return fn != nil && fn()
}

// stackActive reports whether mode asks the hive to build stacks.
func stackActive(mode string) bool {
	return mode == config.StackModeDependent || mode == config.StackModeFamily
}

// planDependentLayer decides whether blocked issue may be dispatched now as
// the next layer of a native stack, from the kick's PR view. It returns the
// plan, or the reason the issue stays held.
func planDependentLayer(issue github.Issue, pol config.StackedPRsPolicy, prs []github.PullRequest, native bool) (stackLayerPlan, string) {
	return planDependentLayerOwned(issue, pol, prs, native, nil)
}

// planDependentLayerOwned is planDependentLayer with the second ownership
// test for the prerequisite (prereqOwned).
func planDependentLayerOwned(issue github.Issue, pol config.StackedPRsPolicy, prs []github.PullRequest, native bool, owned func(github.PullRequest) bool) (stackLayerPlan, string) {
	if !stackActive(pol.Mode) {
		return stackLayerPlan{}, stackHoldModeOff
	}
	if !native {
		return stackLayerPlan{}, stackHoldNoNativeStacks
	}
	open := issue.OpenBlockers()
	if len(open) != 1 {
		return stackLayerPlan{}, stackHoldBlockers
	}
	blocker := open[0]
	hash := strings.LastIndex(blocker, "#")
	if hash <= 0 {
		return stackHoldPlan(stackHoldCrossRepo)
	}
	blockerRepo := blocker[:hash]
	blockerNum, err := strconv.Atoi(blocker[hash+1:])
	if err != nil || blockerNum <= 0 || !sameRepoSpelling(blockerRepo, issue.Repo) {
		return stackHoldPlan(stackHoldCrossRepo)
	}
	var prereq *github.PullRequest
	seen := map[int]bool{}
	for i := range prs {
		pr := &prs[i]
		if seen[pr.Number] || !sameRepoSpelling(pr.Repo, issue.Repo) || !pr.MergedAt.IsZero() || !pr.ClosedAt.IsZero() ||
			(pr.State != "" && !strings.EqualFold(pr.State, github.PRStateOpen)) {
			continue
		}
		closes := false
		for _, li := range closingIssueLinks(*pr) {
			if li.Number == blockerNum && (li.Repo == "" || sameRepoSpelling(li.Repo, issue.Repo)) {
				closes = true
				break
			}
		}
		if !closes {
			continue
		}
		seen[pr.Number] = true
		if prereq != nil {
			return stackHoldPlan(stackHoldAmbiguous)
		}
		prereq = pr
	}
	if prereq == nil {
		return stackHoldPlan(stackHoldNoPrereqPR)
	}
	plan, reason := planLayerOn(*prereq, pol, owned)
	if reason != "" {
		return plan, reason
	}
	plan.Blocker = blocker
	return plan, ""
}

// planLayerOn applies the guards every new layer shares, whatever brought
// the hive to prereq: prereq is the hive's own same-repo PR, the top layer
// of its stack (if it is in one), and the stack with the new layer stays
// within max_layers.
func planLayerOn(prereq github.PullRequest, pol config.StackedPRsPolicy, owned func(github.PullRequest) bool) (stackLayerPlan, string) {
	if prereq.FromFork || strings.TrimSpace(prereq.HeadRef) == "" {
		return stackHoldPlan(stackHoldFork)
	}
	// Only an App-authored PR counts as the hive's own. HiveAttributed is
	// a body trailer that a PR opened on a person's credentials also
	// carries: hive-open-pr's person's-PR base gate
	// (pkg/github/pr_request_person_base.go) refuses a base on such a head,
	// so stacking on it would claim and work the issue only for the PR
	// request to be refused. Fail closed: a hive PR this view cannot prove
	// is the App's keeps today's hold. The one exception is a
	// contributor-relay PR the hub verified at task_complete and recorded
	// with this head branch and author (owned, #22903); the PR request gate
	// reads the same record, so it accepts that base.
	if !prereqOwned(prereq, owned) {
		return stackHoldPlan(stackHoldPersonHead)
	}
	layers := 1
	if ns := prereq.NativeStack; ns != nil && ns.OpenSize > 0 {
		if ns.OpenPosition != ns.OpenSize {
			return stackHoldPlan(stackHoldNotTop)
		}
		layers = ns.OpenSize
	}
	maxLayers := pol.MaxLayers
	if maxLayers < 1 {
		maxLayers = config.DefaultStackMaxLayers
	}
	if layers+1 > maxLayers {
		return stackHoldPlan(stackHoldMaxLayers)
	}
	return stackLayerPlan{Prereq: prereq.Number, BaseRef: strings.TrimSpace(prereq.HeadRef), Layer: layers + 1}, ""
}

func stackHoldPlan(reason string) (stackLayerPlan, string) {
	return stackLayerPlan{}, reason
}

// promoteStackableBlocked moves each blocked issue planDependentLayer can
// stack from blocked to ready, and returns the plans by issueKey. With
// mode off for every repository it returns its input unchanged and never
// asks the native-stack probe.
func (s *Scheduler) promoteStackableBlocked(ready, blocked []github.Issue, prs []github.PullRequest) ([]github.Issue, []github.Issue, map[string]stackLayerPlan) {
	if s == nil || s.cfg == nil || len(blocked) == 0 {
		return ready, blocked, nil
	}
	var plans map[string]stackLayerPlan
	var held []github.Issue
	native, probed := false, false
	owned := s.stackPrereqOwned()
	for _, issue := range blocked {
		pol := s.cfg.Governor.StackedPRsPolicyFor(issue.Repo)
		if !stackActive(pol.Mode) {
			held = append(held, issue)
			continue
		}
		if !probed {
			native, probed = s.nativeStacksAvailable(), true
		}
		plan, reason := planDependentLayerOwned(issue, pol, prs, native, owned)
		if reason != "" {
			if s.logger != nil {
				s.logger.Debug("active stacking: dependent issue held", "issue", issueDisplayRef(issue), "reason", reason)
			}
			held = append(held, issue)
			continue
		}
		if plans == nil {
			plans = map[string]stackLayerPlan{}
		}
		plans[issueKey(issue)] = plan
		ready = append(ready, issue)
		if s.logger != nil {
			s.logger.Info("active stacking: dependent issue dispatched as the next stack layer",
				"issue", issueDisplayRef(issue), "prereq", plan.Prereq, "base", plan.BaseRef, "layer", plan.Layer)
		}
	}
	return ready, held, plans
}
