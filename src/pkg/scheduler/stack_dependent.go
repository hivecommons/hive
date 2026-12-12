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
//   - that PR is the hive's own: authored by the App, or recorded by the
//     relay as one it opened (the relay ownership record the person's-PR
//     base gate trusts, #22907). Never a person's PR head (the #20634 /
//     #20635 rules): a hive-attributed PR opened on a person's credentials
//     without a relay record does not count;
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
	if p.Blocker == "" {
		return fmt.Sprintf("    ↳ stacked dispatch: it depends on open PR #%d. Branch off `%s` (not the default branch) and open your PR with base `%s`, as layer %d of #%d's GitHub native stack (`gh stack` when available); write `Stacked on #%d` in the body. Do not push to #%d's branch.\n",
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

// SetRelayOpenedPRLookup installs the relay's ownership record
// (github.Client.RelayOpenedPR): a same-repo, non-fork PR it names counts as
// the hive's own stack prerequisite (#22907). nil, the default, trusts only
// App-authored PRs.
func (s *Scheduler) SetRelayOpenedPRLookup(fn func(repo string, number int) bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.relayOpened = fn
}

func (s *Scheduler) relayOpenedLookup() func(repo string, number int) bool {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.relayOpened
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
// the next layer of a native stack, from the kick's PR view. relayOpened is
// the relay ownership record (nil: none). It returns the plan, or the reason
// the issue stays held.
func planDependentLayer(issue github.Issue, pol config.StackedPRsPolicy, prs []github.PullRequest, native bool, relayOpened func(repo string, number int) bool) (stackLayerPlan, string) {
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
	plan, reason := planLayerOn(*prereq, pol, relayOpened)
	if reason != "" {
		return plan, reason
	}
	plan.Blocker = blocker
	return plan, ""
}

// planLayerOn applies the guards every new layer shares, whatever brought
// the hive to prereq: prereq is the hive's own same-repo PR (App-authored,
// or named by relayOpened, the relay ownership record), the top layer of its
// stack (if it is in one), and the stack with the new layer stays within
// max_layers.
func planLayerOn(prereq github.PullRequest, pol config.StackedPRsPolicy, relayOpened func(repo string, number int) bool) (stackLayerPlan, string) {
	if prereq.FromFork || strings.TrimSpace(prereq.HeadRef) == "" {
		return stackHoldPlan(stackHoldFork)
	}
	// Only an App-authored PR counts as the hive's own. HiveAttributed is
	// a body trailer that a PR opened on a person's credentials also
	// carries: hive-open-pr's person's-PR base gate
	// (pkg/github/pr_request_person_base.go) refuses a base on such a head,
	// so stacking on it would claim and work the issue only for the PR
	// request to be refused. Fail closed: a hive PR this view cannot prove
	// is the App's keeps today's hold.
	//
	// The one exception is a PR the relay's ownership record says the
	// relay opened (#22907): that gate counts it as the hive's too
	// (personPRBaseOwnedByHive), so a layer on it is not refused. The fork
	// and empty-head check above still applies to it.
	if !prereq.AppAuthored && !relayOpenedPrereq(prereq, relayOpened) {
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

// relayOpenedPrereq reports whether the relay ownership record names
// prereq. A PR without a number or repository is never looked up.
func relayOpenedPrereq(prereq github.PullRequest, relayOpened func(repo string, number int) bool) bool {
	if relayOpened == nil || prereq.Number <= 0 || strings.TrimSpace(prereq.Repo) == "" {
		return false
	}
	return relayOpened(strings.TrimSpace(prereq.Repo), prereq.Number)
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
	relayOpened := s.relayOpenedLookup()
	for _, issue := range blocked {
		pol := s.cfg.Governor.StackedPRsPolicyFor(issue.Repo)
		if !stackActive(pol.Mode) {
			held = append(held, issue)
			continue
		}
		if !probed {
			native, probed = s.nativeStacksAvailable(), true
		}
		plan, reason := planDependentLayer(issue, pol, prs, native, relayOpened)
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

// Reason planDependsOnLayer leaves an issue on the default branch when its
// body names no single prerequisite.
const stackSkipDependsOn = "not exactly one Depends-on prerequisite"

// planDependsOnLayer is planDependentLayer for the other prerequisite
// signal of #22846: a `Depends-on: #N` line in the issue body. No hold
// reads that line, so the issue is already ready work; this only decides
// whether it is dispatched on its prerequisite's head instead of the
// default branch. N is either an open hive PR itself, or an issue exactly
// one open hive PR closes. Every guard of planDependentLayer applies; when
// one fails the issue is dispatched exactly as before.
func planDependsOnLayer(issue github.Issue, pol config.StackedPRsPolicy, prs []github.PullRequest, native bool, relayOpened func(repo string, number int) bool) (stackLayerPlan, string) {
	if !stackActive(pol.Mode) {
		return stackLayerPlan{}, stackHoldModeOff
	}
	if !native {
		return stackLayerPlan{}, stackHoldNoNativeStacks
	}
	refs := github.ParseDependsOn(issue.Body, issue.Repo)
	if len(refs) != 1 {
		return stackHoldPlan(stackSkipDependsOn)
	}
	ref := refs[0]
	if !sameRepoSpelling(ref.Repo, issue.Repo) {
		return stackHoldPlan(stackHoldCrossRepo)
	}
	// N names a pull request: it is the prerequisite itself, open or not.
	for _, pr := range prs {
		if pr.Number != ref.Number || !sameRepoSpelling(pr.Repo, issue.Repo) {
			continue
		}
		if !pr.MergedAt.IsZero() || !pr.ClosedAt.IsZero() || (pr.State != "" && !strings.EqualFold(pr.State, github.PRStateOpen)) {
			return stackHoldPlan(stackHoldNoPrereqPR)
		}
		return planLayerOn(pr, pol, relayOpened)
	}
	// N names an issue: stack on the one open PR that closes it.
	asBlocked := issue
	asBlocked.DependsOn = []github.IssueDependency{{Key: issue.Repo + "#" + strconv.Itoa(ref.Number)}}
	return planDependentLayer(asBlocked, pol, prs, native, relayOpened)
}

// planDependsOnStacks adds a plan for each ready issue without one whose
// body's `Depends-on:` prerequisite planDependsOnLayer can stack on. With
// mode off for every repository it returns plans unchanged and never asks
// the native-stack probe.
func (s *Scheduler) planDependsOnStacks(ready []github.Issue, plans map[string]stackLayerPlan, prs []github.PullRequest) map[string]stackLayerPlan {
	if s == nil || s.cfg == nil {
		return plans
	}
	native, probed := false, false
	relayOpened := s.relayOpenedLookup()
	for _, issue := range ready {
		key := issueKey(issue)
		if _, ok := plans[key]; ok {
			continue
		}
		pol := s.cfg.Governor.StackedPRsPolicyFor(issue.Repo)
		if !stackActive(pol.Mode) || !strings.Contains(strings.ToLower(issue.Body), "depends") {
			continue
		}
		if !probed {
			native, probed = s.nativeStacksAvailable(), true
		}
		plan, reason := planDependsOnLayer(issue, pol, prs, native, relayOpened)
		if reason != "" {
			if s.logger != nil {
				s.logger.Debug("active stacking: Depends-on issue not stacked", "issue", issueDisplayRef(issue), "reason", reason)
			}
			continue
		}
		if plans == nil {
			plans = map[string]stackLayerPlan{}
		}
		plans[key] = plan
		if s.logger != nil {
			s.logger.Info("active stacking: Depends-on issue dispatched as the next stack layer",
				"issue", issueDisplayRef(issue), "prereq", plan.Prereq, "base", plan.BaseRef, "layer", plan.Layer)
		}
	}
	return plans
}
