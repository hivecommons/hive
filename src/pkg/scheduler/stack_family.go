package scheduler

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// Active stacking, family mode (hivecommons/hive#22848, part of #22840).
//
// The outbound consolidator (workbundle.go, #22364) already turns same-file
// siblings of one decomposed root into ONE work package and ONE PR. The
// siblings it does not group - children citing different files, children
// of a root a maintainer marked `separate`, and a child held behind a
// sibling - still reach the agents as separate items: each becomes its own
// PR on the default branch, goes through PR CI and the merge queue alone,
// and the later ones are refreshed ("Merge main") as each earlier one lands,
// or wait for the earlier one to merge.
//
// With governor.stacked_prs.mode set to family those ungrouped siblings are
// dispatched as consecutive layers of ONE GitHub native stack, one layer at
// a time, in dependency and then issue-number order:
//
//   - no open layer yet: the first sibling is offered as the bottom layer,
//     on the default branch as usual; the other siblings wait;
//   - the family's top open layer has a PR: the next sibling is offered as
//     the layer above it (branch off its head, PR base = its head); the
//     other siblings wait for that layer's PR in turn;
//   - the stack is at max_layers: the next sibling opens the bottom of a new
//     stack, and the following siblings build on that one.
//
// One sibling per family is offered at a time, because two layers on the
// same top would fork the stack. A small ledger remembers the sibling just
// offered and to whom, until its PR is open (familyLayerPendingTTL at most),
// so a kick to another lane does not offer a second sibling on the same top.
//
// A family PR (a "layer") is an open, same-repo, never-fork PR that is the
// hive's own (App-authored, or a contributor-relay PR the relay stack record
// names, #22903) and that closes a sibling and names the root (`Part of #root`, the line
// the kick asks for) or closes the sibling the ledger is waiting on. The
// guards are planDependentLayer's: the native-stack probe, same repository,
// the hive's own PR only, top layer only, max_layers. Without stackEntry, or
// under mode off or dependent, nothing here runs and the kick is unchanged.

// familyLayerPendingTTL bounds how long a family waits on the sibling it
// last offered before it offers the next one anyway.
const familyLayerPendingTTL = 3 * time.Hour

// familyPending is the sibling a family last offered as its next layer.
type familyPending struct {
	member string // issueKey of the sibling
	number int
	holder string
	at     time.Time
}

// familyStackLedger remembers, per family (repo#root), the sibling offered
// as the next layer whose PR is not open yet. The zero value is ready; it
// guards itself, never with the scheduler's mu.
type familyStackLedger struct {
	mu      sync.Mutex
	pending map[string]familyPending
}

func (l *familyStackLedger) get(key string, now time.Time) (familyPending, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	p, ok := l.pending[key]
	if !ok {
		return familyPending{}, false
	}
	if now.Sub(p.at) > familyLayerPendingTTL {
		delete(l.pending, key)
		return familyPending{}, false
	}
	return p, true
}

func (l *familyStackLedger) set(key string, p familyPending) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.pending == nil {
		l.pending = map[string]familyPending{}
	}
	l.pending[key] = p
}

func (l *familyStackLedger) clear(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.pending, key)
}

// familyWait is a sibling held back this kick so the family's stack does
// not fork: it is offered once the layer it waits on has an open PR.
type familyWait struct {
	Issue github.Issue
	Root  int
	// On is the sibling whose PR the family waits for.
	On string
}

// familyKickLine is stackLayerPlan.kickLine for a family layer.
func (p stackLayerPlan) familyKickLine() string {
	if p.Bottom {
		why := "it opens the bottom layer of the family's stack"
		if p.FullStack > 0 {
			why = fmt.Sprintf("the family's stack under #%d is at max_layers (%d), so it opens the bottom layer of a new stack", p.FullStack, p.MaxLayers)
		}
		if p.FixesMain {
			return fmt.Sprintf("    ↳ family stack: sibling of #%d; %s. Main is red and open PR #%d fixes it, so the family's stack starts on that fix: branch off `%s` (not the default branch) and open your PR with base `%s`, as layer %d of #%d's GitHub native stack (`gh stack` when available); write `Part of #%d` and `Stacked on #%d` in the body. Do not push to #%d's branch. The next sibling is offered as the layer above your PR once it is open.\n",
				p.Family, why, p.Prereq, p.BaseRef, p.BaseRef, p.Layer, p.Prereq, p.Family, p.Prereq, p.Prereq)
		}
		return fmt.Sprintf("    ↳ family stack: sibling of #%d; %s. Branch off the default branch as usual and write `Part of #%d` in the PR body; the next sibling is offered as the layer above your PR once it is open.\n",
			p.Family, why, p.Family)
	}
	return fmt.Sprintf("    ↳ family stack: sibling of #%d, whose top open layer is PR #%d. Branch off `%s` (not the default branch) and open your PR with base `%s`, as layer %d of #%d's GitHub native stack (`gh stack` when available); write `Part of #%d` and `Stacked on #%d` in the body. Do not push to #%d's branch.\n",
		p.Family, p.Prereq, p.BaseRef, p.BaseRef, p.Layer, p.Prereq, p.Family, p.Prereq, p.Prereq)
}

// refsLine is the refs-only kick row for a stacked issue.
func (p stackLayerPlan) refsLine(ref string) string {
	if p.Family > 0 && p.Bottom && !p.FixesMain {
		return fmt.Sprintf("  %s (family stack bottom, Part of #%d)\n", ref, p.Family)
	}
	return fmt.Sprintf("  %s (stack on #%d, base %s)\n", ref, p.Prereq, p.BaseRef)
}

// formatFamilyWaitNote renders the siblings held for the family's stack,
// or "" when none were.
func formatFamilyWaitNote(waiting []familyWait) string {
	if len(waiting) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(fmt.Sprintf("\nWaiting to stack (family mode, %d, not ready: do NOT start these; each is offered as the next layer of its family's native stack once the layer below it has an open PR):\n", len(waiting)))
	for i, w := range waiting {
		if i >= maxBlockedIssuesNamed {
			b.WriteString(fmt.Sprintf("  … and %d more\n", len(waiting)-i))
			break
		}
		b.WriteString(fmt.Sprintf("  %s waits for the PR of %s (sibling of #%d)\n", issueDisplayRef(w.Issue), w.On, w.Root))
	}
	return b.String()
}

// familyStackKey names a family for the ledger: the root's repo#number.
func familyStackKey(repo string, root int) string {
	return repo + "#" + strconv.Itoa(root)
}

// planFamilyStacks applies family mode to a kick's ready and blocked
// issues: per family, the next sibling is planned as a stack layer (and
// moved to ready if it was blocked only by its family), the other siblings
// are taken out of both lists as waiting. Siblings blocked by anything
// outside the family are left where they are. Families in a repository
// whose mode is not family, and every family when native stacks are
// unavailable, are untouched, so with no family-mode repository the input
// comes back as it went in and the native-stack probe is never asked.
func (s *Scheduler) planFamilyStacks(ready, blocked []github.Issue, prs []github.PullRequest, holder string, now time.Time) ([]github.Issue, []github.Issue, map[string]stackLayerPlan, []familyWait) {
	if s == nil || s.cfg == nil || len(ready)+len(blocked) == 0 {
		return ready, blocked, nil, nil
	}
	type family struct {
		repo    string
		root    int
		members []github.Issue
		pol     config.StackedPRsPolicy
	}
	families := map[string]*family{}
	var order []string
	for _, list := range [][]github.Issue{ready, blocked} {
		for _, issue := range list {
			parent := github.ParseParentMarker(issue.Body)
			if parent <= 0 || parent == issue.Number {
				continue
			}
			pol := s.cfg.Governor.StackedPRsPolicyFor(issue.Repo)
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
	}
	if len(order) == 0 || !s.nativeStacksAvailable() {
		return ready, blocked, nil, nil
	}
	owned := s.stackPrereqOwned()
	plans := map[string]stackLayerPlan{}
	promote := map[string]bool{}
	waitKeys := map[string]bool{}
	var waiting []familyWait
	for _, key := range order {
		f := families[key]
		pending, hasPending := s.familyStacks.get(key, now)
		extra := map[int]bool{}
		if hasPending {
			extra[pending.number] = true
		}
		layers := familyLayerPRsOwned(prs, f.repo, f.root, extra, owned)
		closed := map[string]bool{}
		for _, pr := range layers {
			for _, li := range closingIssueLinks(pr) {
				if li.Repo == "" || sameRepoSpelling(li.Repo, f.repo) {
					closed[f.repo+"#"+strconv.Itoa(li.Number)] = true
					if hasPending && li.Number == pending.number {
						hasPending = false
					}
				}
			}
		}
		if _, still := s.familyStacks.get(key, now); still && !hasPending {
			s.familyStacks.clear(key)
		}
		// Only a sibling whose open blockers are all family work (an offered
		// sibling that can itself join, or one an open layer closes) can
		// join the stack; narrowed until no sibling depends on one that left.
		eligible := familyEligible(f.members, closed)
		if len(eligible) == 0 {
			continue
		}
		sort.SliceStable(eligible, func(i, j int) bool { return eligible[i].Number < eligible[j].Number })
		seq := sequenceBundleChildren(eligible)
		next := seq[0]
		if blockedByRemaining(seq, next) {
			// A dependency cycle among the siblings: leave them as today.
			continue
		}
		on := ""
		if hasPending {
			mine := false
			if pending.holder == holder {
				for _, m := range seq {
					if issueKey(m) == pending.member {
						next, mine = m, true
						break
					}
				}
			}
			if !mine {
				on = pending.member
			}
		}
		if on == "" {
			plan := familyLayerPlan(f.root, layers, openRepoPRs(prs, f.repo), f.pol)
			plans[issueKey(next)] = plan
			promote[issueKey(next)] = true
			on = issueDisplayRef(next)
			if s.logger != nil {
				s.logger.Info("active stacking: family sibling dispatched as the next stack layer",
					"issue", issueDisplayRef(next), "root", f.root, "prereq", plan.Prereq, "base", plan.BaseRef,
					"layer", plan.Layer, "new_stack", plan.Bottom)
			}
		}
		for _, m := range seq {
			if promote[issueKey(m)] {
				continue
			}
			waitKeys[issueKey(m)] = true
			waiting = append(waiting, familyWait{Issue: m, Root: f.root, On: on})
			if s.logger != nil {
				s.logger.Debug("active stacking: family sibling waits for the layer below", "issue", issueDisplayRef(m), "root", f.root, "waits_for", on)
			}
		}
	}
	if len(plans) == 0 && len(waiting) == 0 {
		return ready, blocked, nil, nil
	}
	outReady := make([]github.Issue, 0, len(ready)+len(promote))
	for _, issue := range ready {
		if !waitKeys[issueKey(issue)] {
			outReady = append(outReady, issue)
		}
	}
	var outBlocked []github.Issue
	for _, issue := range blocked {
		k := issueKey(issue)
		switch {
		case waitKeys[k]:
		case promote[k]:
			outReady = append(outReady, issue)
		default:
			outBlocked = append(outBlocked, issue)
		}
	}
	if len(plans) == 0 {
		plans = nil
	}
	return outReady, outBlocked, plans, waiting
}

// familyEligible narrows a family's members to those that can join its
// stack: every open blocker is another eligible member or an issue an open
// layer closes (closed), repeated until no member depends on one that left.
func familyEligible(members []github.Issue, closed map[string]bool) []github.Issue {
	eligible := members
	for {
		keys := make(map[string]bool, len(eligible))
		for _, m := range eligible {
			keys[issueKey(m)] = true
		}
		var kept []github.Issue
		for _, m := range eligible {
			inside := true
			for _, blocker := range m.OpenBlockers() {
				if !keys[blocker] && !closed[blocker] {
					inside = false
					break
				}
			}
			if inside {
				kept = append(kept, m)
			}
		}
		if len(kept) == len(eligible) {
			return eligible
		}
		eligible = kept
	}
}

// recordFamilyLayers notes, for each family sibling a kick actually shows,
// that the family now waits on that sibling's PR.
func (s *Scheduler) recordFamilyLayers(shown []workEntry, plans map[string]stackLayerPlan, lease *bundleLease) {
	if s == nil || lease == nil || len(plans) == 0 {
		return
	}
	for _, e := range shown {
		if e.bundle != nil {
			continue
		}
		issue := e.issue
		plan, ok := plans[issueKey(issue)]
		if !ok || plan.Family <= 0 {
			continue
		}
		s.familyStacks.set(familyStackKey(issue.Repo, plan.Family), familyPending{
			member: issueKey(issue), number: issue.Number, holder: lease.holder, at: lease.now,
		})
	}
}

// baseFamilyBottomsOnFixMain moves each family bottom-layer plan in plans
// onto the open fix-main PR while the sibling's repository is red
// (hivecommons/hive#22889): the bottom opens as the layer above the fix
// instead of on the red default branch, so its CI runs on the fixed base.
// The family plan stays the plan of record (Family, Bottom, the ledger
// entry recordFamilyLayers writes); only Prereq, BaseRef and Layer come
// from planRedMainLayer, with its guards. Upper family layers already
// stack on a family layer and are left alone. With no red repository, or
// no bottom plan, plans is unchanged and the native-stack probe is not
// asked.
func (s *Scheduler) baseFamilyBottomsOnFixMain(ready []github.Issue, plans map[string]stackLayerPlan, lease *bundleLease) {
	if s == nil || s.cfg == nil || lease == nil || len(lease.redMain) == 0 || len(plans) == 0 {
		return
	}
	native, probed := false, false
	for _, issue := range ready {
		key := issueKey(issue)
		plan, ok := plans[key]
		if !ok || plan.Family <= 0 || !plan.Bottom || plan.FixesMain {
			continue
		}
		fact := github.RedMainFactFor(lease.redMain, issue.Repo)
		if fact == nil {
			continue
		}
		if !probed {
			native, probed = s.nativeStacksAvailable(), true
		}
		red, reason := planRedMainLayerOwned(issue, fact, s.cfg.Governor.StackedPRsPolicyFor(issue.Repo), lease.prs, native, s.stackPrereqOwned())
		if reason != "" {
			if s.logger != nil {
				s.logger.Debug("active stacking: family bottom not stacked on the fix-main PR", "issue", issueDisplayRef(issue), "reason", reason)
			}
			continue
		}
		plan.Prereq, plan.BaseRef, plan.Layer, plan.FixesMain = red.Prereq, red.BaseRef, red.Layer, true
		plans[key] = plan
		if s.logger != nil {
			s.logger.Info("active stacking: family bottom stacked on the fix-main PR",
				"issue", issueDisplayRef(issue), "root", plan.Family, "fix", plan.Prereq, "base", plan.BaseRef, "layer", plan.Layer)
		}
	}
}

// familyLayerPlan is the plan for a family's next sibling given its open
// layers: above the top layer, or the bottom of a new stack when there is
// none or the top layer's stack is at max_layers.
func familyLayerPlan(root int, layers, open []github.PullRequest, pol config.StackedPRsPolicy) stackLayerPlan {
	maxLayers := pol.MaxLayers
	if maxLayers < 1 {
		maxLayers = config.DefaultStackMaxLayers
	}
	plan := stackLayerPlan{Family: root, MaxLayers: maxLayers}
	top, depth, ok := familyTop(layers, open)
	if !ok {
		plan.Bottom, plan.Layer = true, 1
		return plan
	}
	if depth+1 > maxLayers {
		plan.Bottom, plan.Layer, plan.FullStack = true, 1, top.Number
		return plan
	}
	plan.Prereq = top.Number
	plan.BaseRef = strings.TrimSpace(top.HeadRef)
	plan.Layer = depth + 1
	return plan
}

// familyLayerPRs lists the family's open layers in prs: open, same-repo,
// never-fork, App-authored PRs with a head branch that close an issue other
// than the root and either name the root (a closing link or a `Part of` /
// `Refs` / title reference) or close a sibling in extra.
func familyLayerPRs(prs []github.PullRequest, repo string, root int, extra map[int]bool) []github.PullRequest {
	return familyLayerPRsOwned(prs, repo, root, extra, nil)
}

// familyLayerPRsOwned is familyLayerPRs with the second ownership test for a
// layer (prereqOwned): a contributor-relay layer the relay stack record
// names counts too (#22903).
func familyLayerPRsOwned(prs []github.PullRequest, repo string, root int, extra map[int]bool, owned func(github.PullRequest) bool) []github.PullRequest {
	var out []github.PullRequest
	seen := map[int]bool{}
	for _, pr := range prs {
		if seen[pr.Number] || !sameRepoSpelling(pr.Repo, repo) || !pr.MergedAt.IsZero() || !pr.ClosedAt.IsZero() ||
			(pr.State != "" && !strings.EqualFold(pr.State, github.PRStateOpen)) {
			continue
		}
		if pr.FromFork || strings.TrimSpace(pr.HeadRef) == "" || !prereqOwned(pr, owned) {
			continue
		}
		closesSibling, inFamily := false, false
		for _, li := range closingIssueLinks(pr) {
			if li.Repo != "" && !sameRepoSpelling(li.Repo, repo) {
				continue
			}
			if li.Number == root {
				inFamily = true
				continue
			}
			closesSibling = true
			if extra[li.Number] {
				inFamily = true
			}
		}
		if !closesSibling {
			continue
		}
		if !inFamily {
			for _, list := range [][]github.PRLinkedIssue{pr.LinkedIssues, pr.ReferencedIssues} {
				for _, li := range list {
					if li.Number == root && (li.Repo == "" || sameRepoSpelling(li.Repo, repo)) &&
						(li.Via == github.PRLinkViaRefs || li.Via == github.PRLinkViaTitle) {
						inFamily = true
					}
				}
			}
		}
		if !inFamily {
			continue
		}
		seen[pr.Number] = true
		out = append(out, pr)
	}
	return out
}

// familyTop picks the layer the next sibling stacks on: a layer no other
// layer is based on and, when GitHub reports it in a native stack, the top
// open layer of that stack; the newest (highest number) when several
// stacks qualify, so a family that started a new stack builds on it. depth
// is the top's stack size: GitHub's open size when known, otherwise the
// chain of open PRs below it by base branch (open), which counts a
// fix-main PR the family's bottom stacked on (#22889).
func familyTop(layers, open []github.PullRequest) (github.PullRequest, int, bool) {
	based := map[string]bool{}
	for _, l := range layers {
		if b := strings.TrimSpace(l.BaseRef); b != "" {
			based[b] = true
		}
	}
	var top github.PullRequest
	found := false
	for _, l := range layers {
		if based[strings.TrimSpace(l.HeadRef)] {
			continue
		}
		if ns := l.NativeStack; ns != nil && ns.OpenSize > 0 && ns.OpenPosition != ns.OpenSize {
			continue
		}
		if !found || l.Number > top.Number {
			top, found = l, true
		}
	}
	if !found {
		return github.PullRequest{}, 0, false
	}
	if ns := top.NativeStack; ns != nil && ns.OpenSize > 0 {
		return top, ns.OpenSize, true
	}
	depth, cur := 1, top
	for i := 0; i < len(open); i++ {
		base := strings.TrimSpace(cur.BaseRef)
		next := -1
		for j, l := range open {
			if base != "" && strings.TrimSpace(l.HeadRef) == base && l.Number != cur.Number {
				next = j
				break
			}
		}
		if next < 0 {
			break
		}
		depth++
		cur = open[next]
	}
	return top, depth, true
}

// openRepoPRs is the open, same-repo, never-fork PRs in prs, each once.
func openRepoPRs(prs []github.PullRequest, repo string) []github.PullRequest {
	var out []github.PullRequest
	seen := map[int]bool{}
	for _, pr := range prs {
		if seen[pr.Number] || !sameRepoSpelling(pr.Repo, repo) || pr.FromFork || !pr.MergedAt.IsZero() || !pr.ClosedAt.IsZero() ||
			(pr.State != "" && !strings.EqualFold(pr.State, github.PRStateOpen)) {
			continue
		}
		seen[pr.Number] = true
		out = append(out, pr)
	}
	return out
}
