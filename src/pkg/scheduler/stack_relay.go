package scheduler

import (
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// Active stacking for the contributor relay (hivecommons/hive#22903, part of
// #22840).
//
// The dependent (#22846), family (#22848) and red-main (#22889) planners
// run when a kick is built for the hive's own agents. Work that reaches
// contributor sessions goes through pkg/dashboard's relay selection instead,
// so on a relay-heavy hive none of it stacked. PlanRelayStacks runs the same
// planners, with the same guards, over one relay selection pass:
//
//   - a candidate held only by its open GitHub "blocked by" edges is offered
//     when planDependentLayer (or the family planner) gives it a layer, and
//     stays held otherwise;
//   - in family mode one sibling per family is offered at a time, as the
//     next layer above the family's top open layer (or the bottom of a
//     stack); the other siblings wait. The relay has no family ledger: a
//     sibling already being worked (a relay lease or an issue claim, the
//     caller's InFlight) without an open layer PR holds the whole family, so
//     two layers are never built on the same top;
//   - while main is red, a family's bottom layer opens as the layer above the
//     fix-main PR (as baseFamilyBottomsOnFixMain does for a kick), and a
//     candidate without a plan is offered as a layer on that PR.
//
// A prerequisite or layer counts as the hive's own when it is App-authored
// or when the relay's ownership record names it (github.RelayOpenedPR, the
// same record hive-open-pr's person's-PR base gate trusts, #22907). With
// every repository's mode off the result is empty and the native-stack probe
// is never asked, so the relay offer is byte-identical.

// StackLayerPlan is a stacked dispatch plan (stackLayerPlan), exported for
// the contributor relay.
type StackLayerPlan = stackLayerPlan

// Reasons PlanRelayStacks holds a candidate (log values), besides the
// planners' own.
const (
	StackHoldFamilyInFlight = "a family sibling is being worked and has no open layer PR yet"
	StackHoldFamilyWaits    = "family sibling waits for the layer below"
)

// StackActive reports whether mode asks the hive to build stacks.
func StackActive(mode string) bool { return stackActive(mode) }

// RelayInstruction is the plan's instruction for a contributor-relay task
// prompt: the kick line's wording, as one sentence block.
func (p stackLayerPlan) RelayInstruction() string {
	line := strings.TrimSpace(p.kickLine())
	line = strings.TrimSpace(strings.TrimPrefix(line, "↳"))
	r, size := utf8.DecodeRuneInString(line)
	if r == utf8.RuneError {
		return line
	}
	return string(unicode.ToUpper(r)) + line[size:]
}

// BaseBranch is the branch the new layer is built on and opened against,
// "" for a family bottom layer on the default branch (as without stacking).
// A family bottom moved onto the fix-main PR (#22913) is built on the fix.
func (p stackLayerPlan) BaseBranch() string {
	if p.Bottom && !p.FixesMain {
		return ""
	}
	return p.BaseRef
}

// RelayStackCandidate is one relay candidate for PlanRelayStacks.
type RelayStackCandidate struct {
	Issue github.Issue
	// Blocked is set for a candidate held only by its open GitHub blocked-by
	// edges: it may be offered only with a plan.
	Blocked bool
}

// RelayStackView is what PlanRelayStacks reads; every func may be nil.
type RelayStackView struct {
	// Policy is governor.stacked_prs for a repository.
	Policy func(repo string) config.StackedPRsPolicy
	// PRs are a repository's open PRs as the hub sees them.
	PRs func(repo string) []github.PullRequest
	// RedMain is a repository's red-main fact, nil while main is green.
	RedMain func(repo string) *github.RedMainFact
	// Native is the GitHub native-stack probe; asked at most once, and only
	// when some candidate's repository has stacking on.
	Native func() bool
	// RelayOpened is the relay's ownership record
	// (github.Client.RelayOpenedPR): a same-repo, non-fork PR it names is
	// the hive's own prerequisite or layer (#22907).
	RelayOpened func(repo string, number int) bool
	// InFlight lists the family siblings of repo#root that are being worked
	// right now (a relay lease or an issue claim).
	InFlight func(repo string, root int) []int
}

// RelayStackResult is PlanRelayStacks' answer, keyed by IssueKey.
type RelayStackResult struct {
	Plans map[string]StackLayerPlan
	// Held are candidates that must not be offered this pass, with why.
	Held map[string]string
}

// IssueKey is the key PlanRelayStacks' result uses for issue.
func IssueKey(issue github.Issue) string { return issueKey(issue) }

// PlanRelayStacks plans one relay selection pass. A blocked candidate
// that gets neither a plan nor a Held entry stays held as before.
func PlanRelayStacks(cands []RelayStackCandidate, v RelayStackView) RelayStackResult {
	var res RelayStackResult
	if len(cands) == 0 || v.Policy == nil {
		return res
	}
	active := false
	for _, c := range cands {
		if stackActive(v.Policy(c.Issue.Repo).Mode) {
			active = true
			break
		}
	}
	if !active {
		return res
	}
	native := v.Native != nil && v.Native()
	if !native {
		// Every planner holds without native stacks: blocked candidates stay
		// held, the rest are offered as before.
		return res
	}
	prsFor := func(repo string) []github.PullRequest {
		if v.PRs == nil {
			return nil
		}
		return v.PRs(repo)
	}
	plan := func(key string, p StackLayerPlan) {
		if res.Plans == nil {
			res.Plans = map[string]StackLayerPlan{}
		}
		res.Plans[key] = p
	}
	hold := func(key, reason string) {
		if res.Held == nil {
			res.Held = map[string]string{}
		}
		res.Held[key] = reason
	}

	// Family mode first: a sibling's place in its family's stack decides its
	// base.
	type family struct {
		repo    string
		root    int
		pol     config.StackedPRsPolicy
		members []github.Issue
	}
	families := map[string]*family{}
	var order []string
	for _, c := range cands {
		issue := c.Issue
		parent := github.ParseParentMarker(issue.Body)
		if parent <= 0 || parent == issue.Number {
			continue
		}
		pol := v.Policy(issue.Repo)
		if pol.Mode != config.StackModeFamily || pol.MaxLayers == 1 {
			continue
		}
		key := familyStackKey(issue.Repo, parent)
		f, ok := families[key]
		if !ok {
			f = &family{repo: issue.Repo, root: parent, pol: pol}
			families[key] = f
			order = append(order, key)
		}
		f.members = append(f.members, issue)
	}
	for _, key := range order {
		f := families[key]
		layers := familyLayerPRs(prsFor(f.repo), f.repo, f.root, nil, v.RelayOpened)
		closed := map[string]bool{}
		for _, pr := range layers {
			for _, li := range closingIssueLinks(pr) {
				if li.Repo == "" || sameRepoSpelling(li.Repo, f.repo) {
					closed[f.repo+"#"+strconv.Itoa(li.Number)] = true
				}
			}
		}
		eligible := familyEligible(f.members, closed)
		if len(eligible) == 0 {
			continue
		}
		sort.SliceStable(eligible, func(i, j int) bool { return eligible[i].Number < eligible[j].Number })
		seq := sequenceBundleChildren(eligible)
		next := seq[0]
		if blockedByRemaining(seq, next) {
			// A dependency cycle among the siblings: left as today.
			continue
		}
		busy := false
		if v.InFlight != nil {
			for _, n := range v.InFlight(f.repo, f.root) {
				if n > 0 && !closed[f.repo+"#"+strconv.Itoa(n)] {
					busy = true
					break
				}
			}
		}
		for _, m := range seq {
			switch {
			case busy:
				hold(issueKey(m), StackHoldFamilyInFlight)
			case issueKey(m) == issueKey(next):
				p := familyLayerPlan(f.root, layers, openRepoPRs(prsFor(f.repo), f.repo), f.pol)
				if p.Bottom && v.RedMain != nil {
					if fact := v.RedMain(f.repo); fact != nil {
						if red, reason := planRedMainLayer(m, fact, f.pol, prsFor(f.repo), native, v.RelayOpened); reason == "" {
							p.Prereq, p.BaseRef, p.Layer, p.FixesMain = red.Prereq, red.BaseRef, red.Layer, true
						}
					}
				}
				plan(issueKey(m), p)
			default:
				hold(issueKey(m), StackHoldFamilyWaits)
			}
		}
	}

	for _, c := range cands {
		key := issueKey(c.Issue)
		if _, ok := res.Plans[key]; ok {
			continue
		}
		if _, ok := res.Held[key]; ok {
			continue
		}
		pol := v.Policy(c.Issue.Repo)
		if !stackActive(pol.Mode) {
			continue
		}
		if c.Blocked {
			p, reason := planDependentLayer(c.Issue, pol, prsFor(c.Issue.Repo), native, v.RelayOpened)
			if reason != "" {
				hold(key, reason)
				continue
			}
			plan(key, p)
			continue
		}
		if v.RedMain == nil {
			continue
		}
		fact := v.RedMain(c.Issue.Repo)
		if fact == nil {
			continue
		}
		if p, reason := planRedMainLayer(c.Issue, fact, pol, prsFor(c.Issue.Repo), native, v.RelayOpened); reason == "" {
			plan(key, p)
		}
	}
	return res
}
