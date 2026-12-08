package scheduler

import (
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/github"
)

// Dispatch-time work bundling (hivecommons/hive#22364).
//
// The decomposition path splits a multi-part request into one issue per
// sub-feature, and the implementation path then offered every child as its
// own package: children overwhelmingly editing one file produced one PR
// each, and the PR-overlap guard serialized them into a slow merge train
// (the effective-models family: four roots, 28+ children, nearly all editing
// src/pkg/dashboard/contribute_effective_models.go). This file groups the
// children a kick offers BEFORE the list is rendered, so same-file siblings
// of one root reach the agent as ONE work package: one claim on the root,
// one PR carrying the Fixes keyword for every child in the bundle,
// sequenced by dependency.
//
// The grouping evidence is the same file-set computation the PR-overlap
// guard runs (github.IssueFileRefSet / github.FileRefSetsOverlap), and a
// maintainer's directive on the root (github.ParseBundleDirective) is the
// grouping instruction: consolidate bundles the whole family, separate keeps
// every child its own package. The default, with no directive, is the
// overlap rule. Decomposition itself is untouched - only the implementation
// grouping changes.
//
// Every decision - grouped or kept separate - is logged once per family so
// the lane log shows which issues grouped and why.

// WorkBundle is one dispatch-time work package: the decomposed root the
// agent claims, and the children it implements together in one PR.
type WorkBundle struct {
	// Root is the family's root issue: the ONE item claimed, never the
	// children.
	Root github.Issue
	// Children are the bundled sub-issues, sequenced so a child whose output
	// another child consumes comes first.
	Children []github.Issue
	// Reason is why the children grouped: the shared file evidence, or the
	// maintainer directive that ordered the consolidation.
	Reason string
	// Directive is the maintainer grouping instruction honored for this
	// bundle (github.BundleDirectiveConsolidate) or "" when the default
	// overlap rule grouped the children.
	Directive string
}

// maxBundleFilesNamed caps how many file names a bundle's reason carries, so
// a family whose children cite a dozen paths stays one readable line.
const maxBundleFilesNamed = 3

// bundleWorkPackages partitions a kick's issues into the singles still
// offered one by one and the bundles offered as one work package each. The
// singles keep the caller's order (priority-ranked upstream); a bundle
// replaces its root's entry and removes its children from the singles.
//
// A family bundles only when its root is itself in the offered list (the
// claim lands on the root) and at least two children are present. Children
// with an open blocker outside the bundle stay out of it, so the existing
// blocked partition keeps deferring them exactly as before; a child blocked
// only by a bundle sibling is IN the bundle, sequenced after it - deferring
// it would rebuild the merge train the bundle exists to avoid.
func (s *Scheduler) bundleWorkPackages(issues []github.Issue) (singles []github.Issue, bundles []WorkBundle) {
	byKey := make(map[string]int, len(issues))
	for i, issue := range issues {
		if key := issueKey(issue); key != "" {
			byKey[key] = i
		}
	}
	// Families are read from the children's own parent markers
	// (github.ParentMarker), so the relation survives a failed sub-issue
	// link. Only same-repo markers count: ParseParentMarker returns 0 for a
	// cross-repo parent, whose root is not in this repo's offer anyway.
	families := make(map[string][]github.Issue)
	var familyOrder []string
	for _, issue := range issues {
		parent := github.ParseParentMarker(issue.Body)
		if parent <= 0 || issue.Number == parent {
			continue
		}
		key := issue.Repo + "#" + strconv.Itoa(parent)
		if _, offered := byKey[key]; !offered {
			// The root is not offered (held in flight, filtered out, another
			// repo): there is no claimable anchor, so the children stay
			// singles.
			continue
		}
		if _, seen := families[key]; !seen {
			familyOrder = append(familyOrder, key)
		}
		families[key] = append(families[key], issue)
	}

	bundled := make(map[string]bool, len(issues))
	for _, key := range familyOrder {
		children := families[key]
		if len(children) < 2 {
			continue
		}
		root := issues[byKey[key]]
		if root.IsBlocked() {
			s.logBundleDecision("work bundle: family root blocked, children stay separate", key, children,
				"root has an open blocker outside the family")
			continue
		}
		directive := github.ParseBundleDirective(root.Body)
		if directive == github.BundleDirectiveSeparate {
			s.logBundleDecision("work bundle: maintainer directive keeps children separate", key, children,
				"dispatch directive on the root: separate")
			continue
		}
		for _, group := range groupChildrenByFileOverlap(children, directive == github.BundleDirectiveConsolidate) {
			group = internallyUnblocked(group)
			if len(group) < 2 {
				continue
			}
			bundle := WorkBundle{
				Root:      root,
				Children:  sequenceBundleChildren(group),
				Reason:    bundleReason(group, directive),
				Directive: directive,
			}
			bundles = append(bundles, bundle)
			// Only the children are consumed: the root stays in the singles
			// list as the bundle's anchor, because the package is offered at
			// the root's position in the priority order.
			for _, child := range group {
				bundled[issueKey(child)] = true
			}
			s.logBundleDecision("work bundle: same-file children grouped into one work package", key, bundle.Children, bundle.Reason)
		}
	}
	singles = make([]github.Issue, 0, len(issues))
	for _, issue := range issues {
		if bundled[issueKey(issue)] {
			continue
		}
		singles = append(singles, issue)
	}
	return singles, bundles
}

// groupChildrenByFileOverlap clusters one family's children with the
// PR-overlap guard's rule: two children join a group when their
// file-reference sets are identical or one contains the other. With
// consolidateAll (a maintainer directive) every child lands in one group
// regardless of overlap evidence. Groups come back in first-member order
// with members in the caller's order, so the render is deterministic.
func groupChildrenByFileOverlap(children []github.Issue, consolidateAll bool) [][]github.Issue {
	if len(children) == 0 {
		return nil
	}
	if consolidateAll {
		return [][]github.Issue{children}
	}
	sets := make([]map[string]bool, len(children))
	for i, child := range children {
		sets[i] = github.IssueFileRefSet(child.Title + "\n" + child.Body)
	}
	parent := make([]int, len(children))
	for i := range parent {
		parent[i] = i
	}
	var find func(int) int
	find = func(i int) int {
		for parent[i] != i {
			parent[i] = parent[parent[i]]
			i = parent[i]
		}
		return i
	}
	for i := range children {
		for j := i + 1; j < len(children); j++ {
			if find(i) != find(j) && github.FileRefSetsOverlap(sets[i], sets[j]) {
				parent[find(j)] = find(i)
			}
		}
	}
	index := make(map[int]int, len(children)) // union root -> groups offset
	var groups [][]github.Issue
	for i, child := range children {
		root := find(i)
		g, ok := index[root]
		if !ok {
			g = len(groups)
			index[root] = g
			groups = append(groups, nil)
		}
		groups[g] = append(groups[g], child)
	}
	return groups
}

// internallyUnblocked drops the children whose open blockers are not all
// inside the group. A child blocked only by a sibling stays: the bundle
// sequences it after that sibling instead of deferring it.
func internallyUnblocked(group []github.Issue) []github.Issue {
	members := make(map[string]bool, len(group))
	for _, child := range group {
		members[issueKey(child)] = true
	}
	out := make([]github.Issue, 0, len(group))
	for _, child := range group {
		blockedOutside := false
		for _, blocker := range child.OpenBlockers() {
			if !members[blocker] {
				blockedOutside = true
				break
			}
		}
		if !blockedOutside {
			out = append(out, child)
		}
	}
	return out
}

// sequenceBundleChildren orders a bundle's children so a dependency comes
// before its dependent: a child whose output another child consumes is
// implemented first. The pick is stable (the kick list's original order,
// itself priority-ranked) and a cycle falls back to that order rather than
// dropping work.
func sequenceBundleChildren(children []github.Issue) []github.Issue {
	remaining := make([]github.Issue, len(children))
	copy(remaining, children)
	out := make([]github.Issue, 0, len(children))
	for len(remaining) > 0 {
		next := 0
		for i, child := range remaining {
			if !blockedByRemaining(remaining, child) {
				next = i
				break
			}
		}
		out = append(out, remaining[next])
		remaining = append(remaining[:next], remaining[next+1:]...)
	}
	return out
}

// blockedByRemaining reports whether child has an unresolved dependency on
// another member of remaining.
func blockedByRemaining(remaining []github.Issue, child github.Issue) bool {
	self := issueKey(child)
	for _, dep := range child.OpenBlockers() {
		if dep == self {
			continue
		}
		for _, other := range remaining {
			if issueKey(other) == dep {
				return true
			}
		}
	}
	return false
}

// bundleReason explains one grouping: the maintainer directive when there
// was one, otherwise the file evidence the overlap rule matched on - the
// paths every child in the group cites, or the containment when no single
// path is shared by all.
func bundleReason(group []github.Issue, directive string) string {
	if directive == github.BundleDirectiveConsolidate {
		return "dispatch directive on the root: consolidate"
	}
	shared := github.IssueFileRefSet(group[0].Title + "\n" + group[0].Body)
	for _, child := range group[1:] {
		set := github.IssueFileRefSet(child.Title + "\n" + child.Body)
		for f := range shared {
			if !set[f] {
				delete(shared, f)
			}
		}
	}
	if len(shared) == 0 {
		return "file-set overlap: one child's cited file set contains another's"
	}
	files := make([]string, 0, len(shared))
	for f := range shared {
		files = append(files, f)
	}
	sort.Strings(files)
	if len(files) > maxBundleFilesNamed {
		files = append(files[:maxBundleFilesNamed], fmt.Sprintf("+%d more", len(files)-maxBundleFilesNamed))
	}
	return "children edit overlapping file sets (" + strings.Join(files, ", ") + ")"
}

// logBundleDecision records the grouping decision in the lane log: which
// issues the decision is about, and why (#22364 acceptance). One line per
// decision, at INFO, so the lane log answers "which issues grouped, why"
// without a dashboard round trip.
func (s *Scheduler) logBundleDecision(event, rootKey string, children []github.Issue, reason string) {
	if s == nil || s.logger == nil {
		return
	}
	refs := make([]string, 0, len(children))
	for _, child := range children {
		refs = append(refs, issueKey(child))
	}
	s.logger.Info(event,
		slog.String("root", rootKey),
		slog.String("children", strings.Join(refs, ",")),
		slog.String("reason", reason))
}

// workEntry is one offered row in a kick list: a single issue, or a whole
// work bundle sitting at its root's position (the root is what the agent
// claims, so that is where the package belongs in the priority order).
type workEntry struct {
	issue  github.Issue
	bundle *WorkBundle
}

// entryIssue is the issue the row is anchored on.
func (e workEntry) entryIssue() github.Issue {
	if e.bundle != nil {
		return e.bundle.Root
	}
	return e.issue
}

// bundleEntries interleaves the ready singles with the bundles at their
// roots' positions. Bundle children never appear here: they were consumed by
// their bundle. One root can anchor several bundles (a family whose children
// split into two file groups is two packages on one claim); they are offered
// together, in grouping order, where the root sat.
func bundleEntries(ready []github.Issue, bundles []WorkBundle) []workEntry {
	roots := make(map[string][]*WorkBundle, len(bundles))
	for i := range bundles {
		key := issueKey(bundles[i].Root)
		roots[key] = append(roots[key], &bundles[i])
	}
	out := make([]workEntry, 0, len(ready)+len(bundles))
	for _, issue := range ready {
		if group := roots[issueKey(issue)]; len(group) > 0 {
			for _, bundle := range group {
				out = append(out, workEntry{bundle: bundle})
			}
			continue
		}
		out = append(out, workEntry{issue: issue})
	}
	return out
}

// bundleChildRefs is the compact child list for a refs-only render:
// "#101+#102".
func bundleChildRefs(w WorkBundle) string {
	refs := make([]string, 0, len(w.Children))
	for _, child := range w.Children {
		refs = append(refs, "#"+strconv.Itoa(child.Number))
	}
	return strings.Join(refs, "+")
}

// bundleFixesKeywords renders the PR-body closing keywords one bundled PR
// must carry: a Fixes keyword for EVERY child, so the one PR closes the
// whole bundle instead of leaving siblings to re-serialize behind it.
func bundleFixesKeywords(w WorkBundle) string {
	refs := make([]string, 0, len(w.Children))
	for _, child := range w.Children {
		refs = append(refs, fmt.Sprintf("Fixes #%d", child.Number))
	}
	return strings.Join(refs, ", ")
}

// bundleSequenceNote names the implementation order inside a bundle and why:
// dependencies first, because a child whose output another child consumes
// must land before its consumer.
func bundleSequenceNote(w WorkBundle) string {
	refs := make([]string, 0, len(w.Children))
	for _, child := range w.Children {
		refs = append(refs, issueDisplayRef(child))
	}
	return strings.Join(refs, " -> ") + " (dependencies first: a child whose output another consumes goes before its consumer)"
}

// renderWorkBundle renders one dispatch-time work package for a full kick
// list: the root row the agent claims, why the children grouped, the ONE-PR
// instruction with a closing keyword per child, and the dependency
// sequence. The root's title and labels pass the same ioscan gates a single
// issue's do; the returned bool is the fail-closed verdict of those gates.
func (s *Scheduler) renderWorkBundle(w WorkBundle) (string, bool) {
	root := w.Root
	src := issueSource(root)
	title, verdict := s.enforceTextFrom(root.Title, src)
	failClosed := s.ioscanFailClosed() && verdict.HasCriticalInjection()
	const maxTitleRunes = 60
	if runes := []rune(title); len(runes) > maxTitleRunes {
		title = string(runes[:maxTitleRunes])
	}
	labels, labelsFailClosed := s.enforceLabelsWithPolicy(root.Labels, src)
	failClosed = failClosed || labelsFailClosed

	var b strings.Builder
	fmt.Fprintf(&b, "  %dm %s %s [%s] %s\n",
		root.AgeMinutes, issueDisplayRef(root), issuePriorityMarker(root),
		strings.Join(labels, ","), title)
	fmt.Fprintf(&b, "    ↳ WORK PACKAGE (%d children bundled at dispatch): implement the bundled children together - claim the ROOT %s (one claim covers the family), NOT the children\n",
		len(w.Children), issueDisplayRef(root))
	fmt.Fprintf(&b, "    ↳ why bundled: %s\n", w.Reason)
	fmt.Fprintf(&b, "    ↳ ONE PR for the whole bundle; its body must carry a closing keyword for EVERY child: %s\n",
		bundleFixesKeywords(w))
	fmt.Fprintf(&b, "    ↳ sequence: %s\n", bundleSequenceNote(w))
	return b.String(), failClosed
}

// BundleWorkPackages is the dispatch-time grouping for callers outside the
// scheduler's own kicks: the contributor relay hands a clanker claiming a
// decomposed root the same work package the hive's implementing lanes get
// (hivecommons/hive#22408). Same rule, same input shape; decisions are not
// logged here because the caller logs the one it acts on.
func BundleWorkPackages(issues []github.Issue) (singles []github.Issue, bundles []WorkBundle) {
	var s *Scheduler
	return s.bundleWorkPackages(issues)
}

// ChildKeys are the canonical keys ("owner/repo#N") of the bundled children,
// in implementation order.
func (w WorkBundle) ChildKeys() []string {
	keys := make([]string, 0, len(w.Children))
	for _, child := range w.Children {
		keys = append(keys, issueKey(child))
	}
	return keys
}

// FixesKeywords is the closing-keyword list the bundle's one PR must carry:
// "Fixes #101, Fixes #102".
func (w WorkBundle) FixesKeywords() string {
	return bundleFixesKeywords(w)
}
