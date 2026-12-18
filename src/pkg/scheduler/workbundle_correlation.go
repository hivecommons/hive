package scheduler

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/github"
)

// Correlation-first dispatch (hivecommons/hive#22416).
//
// workbundle.go groups correlated children into one work package, but only
// for work that reaches the kick renderer. Correlated children still reached
// lanes one by one by three paths around it, and this file closes each:
//
//  1. A lane claiming a child directly (`hive-open-issue claim`) never saw
//     the grouping. ClaimWorkPackage is the claim-time gate: a claim on a
//     child whose bundle is formable now lands on the family root instead,
//     and the root claim covers the family. When the root or the siblings
//     are claimed, listed to someone else or parked, no bundle is formable
//     and the single claim proceeds: the gate holds work back for the
//     bundle, it never refuses it.
//  2. A claimed root leaves every kick list, so the bundler had no anchor
//     and offered the root's children as singles to every other lane, and a
//     child the scanner filed later entered the same per-child pool.
//     bundleHeldChildren keeps the correlated children of a held root (a
//     live claim, or an open bundle PR) out of every other holder's list:
//     they are born held for that bundle and reach its holder as the bundle's
//     delta (#22411), never as individual work.
//  3. A bundle sat wherever its root ranked, behind unrelated singles.
//     bundlesFirst moves work packages ahead of single issues, because one
//     bundle closes several issues per merge cycle.

// correlatedFamily is one decomposed root's children that would bundle
// together: the same grouping rule workbundle.go applies, read from the
// children's parent markers.
type correlatedFamily struct {
	repo     string
	root     int
	children []github.Issue
}

// correlatedFamilies groups the children in issues by their root and keeps
// the ones that would join a bundle: every child under a consolidate
// directive, none under separate, otherwise the children whose cited file set
// overlaps a sibling's (groupChildrenByFileOverlap). The root does not have to
// be in issues - a held root usually is not - and then the default overlap
// rule applies. Families come back in first-child order.
func correlatedFamilies(issues []github.Issue) []correlatedFamily {
	byKey := make(map[string]github.Issue, len(issues))
	for _, issue := range issues {
		if key := issueKey(issue); key != "" {
			byKey[key] = issue
		}
	}
	index := make(map[string]int)
	var families []correlatedFamily
	var members [][]github.Issue
	for _, issue := range issues {
		parent := github.ParseParentMarker(issue.Body)
		if parent <= 0 || issue.Number == parent {
			continue
		}
		key := issue.Repo + "#" + strconv.Itoa(parent)
		i, ok := index[key]
		if !ok {
			i = len(families)
			index[key] = i
			families = append(families, correlatedFamily{repo: issue.Repo, root: parent})
			members = append(members, nil)
		}
		members[i] = append(members[i], issue)
	}
	out := make([]correlatedFamily, 0, len(families))
	for i, family := range families {
		directive := ""
		if root, ok := byKey[family.repo+"#"+strconv.Itoa(family.root)]; ok {
			directive = github.ParseBundleDirective(root.Body)
		}
		switch directive {
		case github.BundleDirectiveSeparate:
			continue
		case github.BundleDirectiveConsolidate:
			family.children = members[i]
		default:
			for _, group := range groupChildrenByFileOverlap(members[i], false) {
				if len(group) >= 2 {
					family.children = append(family.children, group...)
				}
			}
		}
		if len(family.children) > 0 {
			out = append(out, family)
		}
	}
	return out
}

// BundleRootHold reports whether a family root is held for its bundle and by
// whom: holder is the short reason shown to whoever the children are withheld
// from. children are the root's correlated children in the list.
type BundleRootHold func(repo string, root int, children []github.Issue) (holder string, held bool)

// BundleHeldChildren returns the children in issues that are held for their
// family's bundle (hivecommons/hive#22416): the correlated children of every
// root that held reports as held. They are keyed by canonical issue key
// ("owner/repo#N") and valued by the reason to show. A child that would not
// bundle with a sibling is never held: it is still its own work.
//
// Pass the whole offer - siblings that are themselves in flight included -
// so a late child is correlated against everything the family still has open.
func BundleHeldChildren(issues []github.Issue, held BundleRootHold) map[string]string {
	if held == nil {
		return nil
	}
	var out map[string]string
	for _, family := range correlatedFamilies(issues) {
		holder, ok := held(family.repo, family.root, family.children)
		if !ok {
			continue
		}
		if out == nil {
			out = make(map[string]string)
		}
		why := fmt.Sprintf("held for the work bundle on %s#%d (%s); it joins that bundle, never individual work", family.repo, family.root, holder)
		for _, child := range family.children {
			if key := issueKey(child); key != "" {
				out[key] = why
			}
		}
	}
	return out
}

// bundleHeldChildren is BundleHeldChildren for a lane kick: a root is held
// when the claim ledger holds it (a live claim, which a covering PR keeps
// held) or when an open PR in prs is the family's bundle PR. The lane holding
// the root's claim is exempt - those children are its bundle's delta - so
// only other lanes have them withheld.
func (s *Scheduler) bundleHeldChildren(agentName string, issues []github.Issue, prs []github.PullRequest) map[string]string {
	if s == nil || len(issues) == 0 {
		return nil
	}
	s.mu.RLock()
	lease := s.prLease
	s.mu.RUnlock()
	return BundleHeldChildren(issues, func(repo string, root int, children []github.Issue) (string, bool) {
		if lease != nil {
			if holder, holderAgent, ok := lease(repo, root); ok {
				if agentName != "" && strings.EqualFold(strings.TrimSpace(holderAgent), agentName) {
					return "", false
				}
				return "root claimed by " + holder, true
			}
		}
		if pr := openBundlePR(prs, repo, root, children); pr != "" {
			return "open bundle PR " + pr, true
		}
		return "", false
	})
}

// splitBundleHeld removes from list the children bundleHeldChildren holds for
// another holder's bundle and returns them as in-flight rows, so the kick
// names them in its In Flight note instead of silently dropping them. all is
// the kick's whole issue offer, the grouping input.
func (s *Scheduler) splitBundleHeld(agentName string, all, list []github.Issue, prs []github.PullRequest) (free []github.Issue, held []inflightHeld) {
	heldBy := s.bundleHeldChildren(agentName, all, prs)
	if len(heldBy) == 0 {
		return list, nil
	}
	free = make([]github.Issue, 0, len(list))
	for _, issue := range list {
		if why, ok := heldBy[issueKey(issue)]; ok {
			held = append(held, inflightHeld{Ref: issueDisplayRef(issue), Holder: why})
			continue
		}
		free = append(free, issue)
	}
	return free, held
}

// withoutBundleHeld is splitBundleHeld for the kick's listing refs: a child
// held for another holder's bundle is not offered, so it must not be listed
// to this lane either - a listing would withhold it from the bundle holder.
func (s *Scheduler) withoutBundleHeld(agentName string, issues []github.Issue, actionable *github.ActionableResult) []github.Issue {
	free, _ := s.splitBundleHeld(agentName, issues, issues, kickPRView(actionable))
	return free
}

// kickPRView is every PR a kick's snapshot carries: the actionable PRs, the
// App's draft-first drafts (hivecommons/hive#22937, so a draft layer is
// still a stack prerequisite) and the attributed ones (which include merged
// and closed PRs). Draft-first rows come before the attributed rows: every
// reader keeps the first row per PR number, and the draft-first row carries
// the head branch and stack position the attributed row lacks.
func kickPRView(actionable *github.ActionableResult) []github.PullRequest {
	if actionable == nil {
		return nil
	}
	prs := make([]github.PullRequest, 0, len(actionable.PRs.Items)+len(actionable.PRs.DraftFirst)+len(actionable.PRs.Attributed))
	prs = append(prs, actionable.PRs.Items...)
	prs = append(prs, actionable.PRs.DraftFirst...)
	return append(prs, actionable.PRs.Attributed...)
}

// openBundlePR names the open PR in prs that is the family's bundle PR, or
// "": one that closes the root itself, or that closes two or more of its
// correlated children. Only closing links count (closingIssueLinks): a soft
// mention - `Part of #root`, `Refs #root`, a title `(#N)` or a bare `#N` - is
// the line an agent writes in a PR that fixes a single child, and must not
// hold the rest of the family away from every other lane.
func openBundlePR(prs []github.PullRequest, repo string, root int, children []github.Issue) string {
	family := make(map[int]bool, len(children))
	for _, child := range children {
		if child.Repo == repo {
			family[child.Number] = true
		}
	}
	for _, pr := range prs {
		if pr.Repo != repo || !pr.MergedAt.IsZero() || (pr.State != "" && !strings.EqualFold(pr.State, github.PRStateOpen)) {
			continue
		}
		seen := make(map[int]bool)
		for _, linked := range closingIssueLinks(pr) {
			if linked.Repo != "" && linked.Repo != repo {
				continue
			}
			if linked.Number == root {
				return fmt.Sprintf("%s#%d", pr.Repo, pr.Number)
			}
			if family[linked.Number] {
				seen[linked.Number] = true
			}
		}
		if len(seen) >= 2 {
			return fmt.Sprintf("%s#%d", pr.Repo, pr.Number)
		}
	}
	return ""
}

// closingIssueLinks is the issues pr closes: GitHub's closing references
// (LinkedIssues with an empty or fixes Via) and the closing keywords GitHub
// did not derive (ReferencedIssues with Via fixes). Soft references - refs,
// title and mention Vias - are left out.
func closingIssueLinks(pr github.PullRequest) []github.PRLinkedIssue {
	var out []github.PRLinkedIssue
	for _, li := range pr.LinkedIssues {
		if li.Via == "" || li.Via == github.PRLinkViaFixes {
			out = append(out, li)
		}
	}
	for _, li := range pr.ReferencedIssues {
		if li.Via == github.PRLinkViaFixes {
			out = append(out, li)
		}
	}
	return out
}

// ClaimWorkPackage is the claim-time correlation gate (hivecommons/hive#22416):
// the work package a lane's claim of repo#number lands on, from the last
// actionable snapshot. For a child whose bundle is formable now it returns
// that bundle's root claim; for a root it returns the packages the root
// anchors, so the claimant learns what its claim covers. For a correlated
// child of a root another holder holds (bundleHeldChildren) it returns
// HeldFor: the family's lease covers that child already. It reports false -
// claim the issue as asked - when no bundle is formable: the issue is not in
// the snapshot or has no family, the root is blocked, absent or unavailable,
// a separate directive is on the root, or fewer than two of the target's
// correlated siblings are available.
//
// available reports whether an issue is free for agent to take (not claimed
// by, or listed to, anyone else); a nil func treats every issue as free. The
// scanner lane is exempt exactly as it is from kick bundling: it files and
// decomposes work rather than implementing it.
func (s *Scheduler) ClaimWorkPackage(agent, repo string, number int, available func(github.Issue) bool) (github.ClaimBundle, bool) {
	if s == nil || number <= 0 {
		return github.ClaimBundle{}, false
	}
	lane := agent
	if s.cfg != nil {
		lane = s.cfg.BaseAgentName(agent)
	}
	if lane == "scanner" {
		return github.ClaimBundle{}, false
	}
	actionable := s.GetLastActionable()
	if actionable == nil {
		return github.ClaimBundle{}, false
	}
	// A child the family's lease already covers is held for that bundle,
	// whichever lane asks: the claim is refused, never started alone.
	for _, issue := range actionable.Issues.Items {
		if issue.Number != number || !claimRepoMatches(issue.Repo, repo) {
			continue
		}
		if why, held := s.bundleHeldChildren(agent, actionable.Issues.Items, kickPRView(actionable))[issueKey(issue)]; held {
			return github.ClaimBundle{HeldFor: issueDisplayRef(issue) + " is " + why}, true
		}
		break
	}
	issues := actionable.Issues.Items
	if lane != "" {
		issues = filterByLane(issues, lane)
	}
	return s.claimWorkPackage(issues, repo, number, available)
}

// claimWorkPackage is ClaimWorkPackage over an explicit offer.
func (s *Scheduler) claimWorkPackage(issues []github.Issue, repo string, number int, available func(github.Issue) bool) (github.ClaimBundle, bool) {
	if available == nil {
		available = func(github.Issue) bool { return true }
	}
	var target github.Issue
	found := false
	for _, issue := range issues {
		if issue.Number == number && claimRepoMatches(issue.Repo, repo) {
			target, found = issue, true
			break
		}
	}
	if !found || !available(target) {
		return github.ClaimBundle{}, false
	}
	root := target.Number
	if parent := github.ParseParentMarker(target.Body); parent > 0 && parent != target.Number {
		root = parent
	}
	// The family as the bundler reads it: the root and its children that are
	// free to take now, in the offer's (priority) order.
	var family []github.Issue
	rootSeen := false
	for _, issue := range issues {
		if issue.Repo != target.Repo {
			continue
		}
		switch {
		case issue.Number == root:
			if !available(issue) {
				return github.ClaimBundle{}, false
			}
			rootSeen = true
		case github.ParseParentMarker(issue.Body) == root && issue.Number != root:
			if !available(issue) {
				continue
			}
		default:
			continue
		}
		family = append(family, issue)
	}
	if !rootSeen {
		return github.ClaimBundle{}, false
	}
	_, bundles := s.bundleWorkPackages(family)
	var covered []WorkBundle
	for _, bundle := range bundles {
		if target.Number == root || bundleHasChild(bundle, target.Number) {
			covered = append(covered, bundle)
		}
	}
	if len(covered) == 0 {
		return github.ClaimBundle{}, false
	}
	claim := github.ClaimBundle{Root: root}
	for _, bundle := range covered {
		for _, child := range bundle.Children {
			claim.Children = append(claim.Children, child.Number)
		}
	}
	claim.Note = claimWorkPackageNote(target, covered)
	return claim, true
}

// claimWorkPackageNote is the instruction a claim's result carries when the
// claim landed on (or is) a work package's root: what the one claim covers,
// why it grouped, the one-PR rule with a Fixes keyword per child and the
// implementation order - the same package a kick renders (renderWorkBundle).
func claimWorkPackageNote(target github.Issue, bundles []WorkBundle) string {
	root := bundles[0].Root
	var b strings.Builder
	if target.Number != root.Number {
		fmt.Fprintf(&b, "claim redirected from %s to its work bundle's root %s (correlation-first dispatch, hivecommons/hive#22416): correlated siblings are implemented together, never one by one. ",
			issueDisplayRef(target), issueDisplayRef(root))
	} else {
		fmt.Fprintf(&b, "%s anchors a work package (hivecommons/hive#22416). ", issueDisplayRef(root))
	}
	fmt.Fprintf(&b, "The claim on the root %s covers the whole family; do NOT claim the children separately.", issueDisplayRef(root))
	for _, w := range bundles {
		fmt.Fprintf(&b, " Bundle %s - why bundled: %s; ONE PR for the whole bundle, its body must carry: %s; sequence: %s.",
			bundleChildRefs(w), w.Reason, bundleFixesKeywords(w), bundleSequenceNote(w))
	}
	return b.String()
}

// bundleHasChild reports whether number is one of the bundle's children.
func bundleHasChild(w WorkBundle, number int) bool {
	for _, child := range w.Children {
		if child.Number == number {
			return true
		}
	}
	return false
}

// claimRepoMatches compares an offered issue's repo with a claim request's,
// which may name the repo bare ("hive") or qualified ("owner/hive").
func claimRepoMatches(issueRepo, repo string) bool {
	issueRepo, repo = strings.TrimSpace(issueRepo), strings.TrimSpace(repo)
	if strings.EqualFold(issueRepo, repo) {
		return true
	}
	if !strings.Contains(repo, "/") {
		if i := strings.LastIndex(issueRepo, "/"); i >= 0 {
			return strings.EqualFold(issueRepo[i+1:], repo)
		}
	}
	return false
}

// bundlesFirst orders a kick's rows so the work packages come ahead of the
// single issues (hivecommons/hive#22416): correlated work goes first because
// one bundle closes several issues per merge cycle. The partition is stable -
// bundles keep their priority order among themselves, and so do singles.
// The rows that stay ahead of every bundle are the explicitly prioritised
// ones (an end-user customer's issue, or a human-filed and priority-labelled
// issue: the top of github.RankActionableIssues). Those are a person
// ordering that issue first, and issuePriorityNote promises they are listed
// first.
func bundlesFirst(entries []workEntry) []workEntry {
	out := make([]workEntry, 0, len(entries))
	var bundles, singles []workEntry
	for _, e := range entries {
		switch {
		case explicitlyPrioritised(e.entryIssue()):
			out = append(out, e)
		case e.bundle != nil:
			bundles = append(bundles, e)
		default:
			singles = append(singles, e)
		}
	}
	out = append(out, bundles...)
	return append(out, singles...)
}

// explicitlyPrioritised reports an end-user customer's issue, or an issue a
// person filed and priority-labelled.
func explicitlyPrioritised(issue github.Issue) bool {
	return issue.EndUser || (issue.AuthorIsHuman && github.ActionableIssuePriorityLabel(issue) != "")
}

// hasBundleEntry reports whether any shown row is a work package.
func hasBundleEntry(entries []workEntry) bool {
	for _, e := range entries {
		if e.bundle != nil {
			return true
		}
	}
	return false
}

// bundlePriorityNote follows issuePriorityNote when the list offers a work
// package, so the agent reads the order the way it was meant.
const bundlePriorityNote = "Work packages are listed ahead of single issues (only an end-user customer's issue, or a human-filed priority-labelled issue, precedes them): take a work package first, because one bundle closes several issues in one merge cycle.\n"
