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
	// Joined are the children that joined this held bundle since it was
	// last delivered (#22411): the delta its holder is told about.
	Joined []github.Issue
	// AmendPR is the holder's open bundle PR ("owner/repo#N") the joined
	// children amend, "" when the bundle is not in a PR yet.
	AmendPR string
	// Frozen is true when a maintainer freeze marker on the root stopped the
	// bundle growing.
	Frozen bool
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
//
// This is the stateless form: no bundle is held, so nothing grows. A kick
// renews through bundleWorkPackagesLeased (workbundle_lease.go, #22411).
func (s *Scheduler) bundleWorkPackages(issues []github.Issue) (singles []github.Issue, bundles []WorkBundle) {
	return s.bundleWorkPackagesLeased(issues, nil)
}

// bundleWorkPackagesLeased is bundleWorkPackages with the renewing holder's
// held bundles in force (hivecommons/hive#22411). With a lease:
//
//   - a root the holder already holds anchors its family even when the root
//     itself is no longer offered (held in flight), and the children
//     delivered earlier take part in the grouping, so a late child that
//     overlaps them joins the held bundle (one late child is enough) and is
//     reported in the bundle's Joined delta;
//   - a maintainer freeze on the root keeps the bundle to the children
//     already delivered; later children stay singles;
//   - a late child of a root another holder is growing is withheld from
//     this list: it is that holder's delta, not a second batch;
//   - the result is recorded in the ledger, which renews the lease.
//
// A nil lease is the stateless dispatch-time bundling.
func (s *Scheduler) bundleWorkPackagesLeased(issues []github.Issue, lease *bundleLease) (singles []github.Issue, bundles []WorkBundle) {
	var held map[string]heldBundle
	if lease != nil {
		held = s.bundleLedger.snapshot(lease)
	}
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
	anchors := make(map[string]github.Issue)
	withheld := make(map[string]bool)
	var familyOrder []string
	for _, issue := range issues {
		parent := github.ParseParentMarker(issue.Body)
		if parent <= 0 || issue.Number == parent {
			continue
		}
		key := issue.Repo + "#" + strconv.Itoa(parent)
		h, isHeld := held[key]
		if isHeld && h.Holder != lease.holder {
			// Another holder's living bundle: a child it already holds, or
			// a late child that would join it, is that holder's delta.
			_, delivered := h.Members[issueKey(issue)]
			if delivered || (!github.ParseBundleFreeze(h.Root.Body) && overlapsHeld(issue, h)) {
				withheld[issueKey(issue)] = true
				s.logBundleDecision("work bundle: child withheld for another holder's growing bundle", key,
					[]github.Issue{issue}, "bundle held by "+h.Holder)
			}
			continue
		}
		if i, offered := byKey[key]; offered {
			anchors[key] = issues[i]
		} else if isHeld {
			// The root is held in flight by this holder: its ledger
			// snapshot anchors the family so late children still join.
			anchors[key] = h.Root
		} else {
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
	renewed := make(map[string]bool, len(held))
	for _, key := range familyOrder {
		children := families[key]
		h, mine := held[key]
		_, rootOffered := byKey[key]
		if !mine && len(children) < 2 {
			continue
		}
		root := anchors[key]
		if root.IsBlocked() {
			s.logBundleDecision("work bundle: family root blocked, children stay separate", key, children,
				"root has an open blocker outside the family")
			s.auditBundleDecision(github.AuditActionConsolidatorBundleSkipped, bundleDecisionRootBlocked, key, children,
				"root has an open blocker outside the family")
			continue
		}
		directive := github.ParseBundleDirective(root.Body)
		if directive == github.BundleDirectiveSeparate {
			s.logBundleDecision("work bundle: maintainer directive keeps children separate", key, children,
				"dispatch directive on the root: separate")
			s.auditBundleDecision(github.AuditActionConsolidatorBundleSkipped, bundleDecisionSeparate, key, children,
				"dispatch directive on the root: separate")
			continue
		}
		candidates := children
		frozen := false
		if mine {
			candidates, frozen = heldCandidates(root, children, h)
		}
		var recorded []github.Issue
		// The bundle PR is read only for a bundle already delivered: it is
		// the open PR closing or referencing the root or a delivered child.
		// A fresh bundle never adopts a PR, so a stranger's `Refs #child`
		// can never become the PR a delta asks to amend.
		pr := ""
		if mine {
			pr = findBundlePR(lease.prs, root, heldMembers(h))
			if pr == "" {
				pr = h.PR
			}
		}
		for _, group := range groupChildrenByFileOverlap(candidates, directive == github.BundleDirectiveConsolidate) {
			group = internallyUnblocked(group)
			delivered := 0
			for _, child := range group {
				if _, ok := h.Members[issueKey(child)]; mine && ok {
					delivered++
				}
			}
			if len(group) == 0 || (delivered == 0 && len(group) < 2) {
				continue
			}
			bundle := WorkBundle{
				Root:      root,
				Children:  sequenceBundleChildren(group),
				Reason:    bundleReason(group, directive),
				Directive: directive,
				Frozen:    frozen,
			}
			if mine {
				for _, child := range bundle.Children {
					if _, ok := h.Members[issueKey(child)]; !ok {
						bundle.Joined = append(bundle.Joined, child)
					}
				}
			}
			recorded = append(recorded, bundle.Children...)
			// Only the children are consumed: the root stays in the singles
			// list as the bundle's anchor, because the package is offered at
			// the root's position in the priority order.
			for _, child := range group {
				bundled[issueKey(child)] = true
			}
			if len(bundle.Joined) > 0 {
				bundle.AmendPR = pr
			}
			// The audit row is written once per decision (deduped by
			// event_key); the lane-log line below is written on every render.
			if len(bundle.Joined) > 0 {
				s.auditBundleDecision(github.AuditActionConsolidatorBundleGrouped, bundleDecisionJoined, key, bundle.Joined, bundle.Reason)
			} else if !mine {
				s.auditBundleDecision(github.AuditActionConsolidatorBundleGrouped, bundleDecisionGrouped, key, bundle.Children, bundle.Reason)
			}
			// A held bundle whose root is no longer offered is renewed but
			// only re-offered when it has news for the holder.
			offered := !mine || rootOffered || len(bundle.Joined) > 0
			// Every render logs the package it built, renewals included
			// (hivecommons/hive#25196): a renewal that logged nothing left
			// the delivered kick with no lane-log trace of its bundle.
			switch {
			case len(bundle.Joined) > 0:
				s.logBundleDelivery("work bundle: late children joined the held bundle", key, bundle, offered)
			case mine:
				s.logBundleDelivery("work bundle: held bundle renewed", key, bundle, offered)
			default:
				s.logBundleDelivery("work bundle: same-file children grouped into one work package", key, bundle, offered)
			}
			if !offered {
				continue
			}
			bundles = append(bundles, bundle)
		}
		if lease != nil && len(recorded) > 0 {
			s.bundleLedger.record(lease.holder, root, recorded, pr, lease.now)
			renewed[key] = true
		}
	}
	if lease != nil {
		s.renewIdleHeldBundles(lease, held, issues, byKey, renewed)
	}
	singles = make([]github.Issue, 0, len(issues))
	for _, issue := range issues {
		if bundled[issueKey(issue)] || withheld[issueKey(issue)] {
			continue
		}
		singles = append(singles, issue)
	}
	return singles, bundles
}

// renewIdleHeldBundles renews the holder's held bundles that the grouping
// pass did not record: a kick whose list carries the root but none of its
// children (they are in flight under the bundle PR), or neither. Every kick
// to the holder renews its lease, and the renewal is where the bundle PR is
// first seen, so a later close of that PR ends the bundle and its later
// children start a fresh batch instead of amending a merged PR.
func (s *Scheduler) renewIdleHeldBundles(lease *bundleLease, held map[string]heldBundle, issues []github.Issue, byKey map[string]int, renewed map[string]bool) {
	keys := make([]string, 0, len(held))
	for key, h := range held {
		if h.Holder == lease.holder && !renewed[key] {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	for _, key := range keys {
		h := held[key]
		root := h.Root
		if i, offered := byKey[key]; offered {
			root = issues[i]
		}
		pr := findBundlePR(lease.prs, root, heldMembers(h))
		if pr == "" {
			pr = h.PR
		}
		s.bundleLedger.record(lease.holder, root, nil, pr, lease.now)
		// The renewal is a render of the held bundle too (#25196): it is
		// withheld from the list because its children are in flight, and
		// the lane log says so instead of going silent.
		s.logBundleDelivery("work bundle: held bundle renewed", key,
			WorkBundle{Root: root, Children: heldMembers(h), Reason: "children in flight under the bundle PR; nothing new to offer"}, false)
	}
}

// heldMembers lists a held bundle's delivered children in key order.
func heldMembers(h heldBundle) []github.Issue {
	keys := make([]string, 0, len(h.Members))
	for key := range h.Members {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]github.Issue, 0, len(keys))
	for _, key := range keys {
		out = append(out, h.Members[key])
	}
	return out
}

// heldCandidates is the grouping input for a root this holder already
// holds: the present children (only the delivered ones while a maintainer
// freeze is on the root) plus the delivered children no longer in the list,
// so a late child is grouped against what the bundle already contains.
func heldCandidates(root github.Issue, children []github.Issue, h heldBundle) ([]github.Issue, bool) {
	frozen := github.ParseBundleFreeze(root.Body)
	present := make(map[string]bool, len(children))
	out := make([]github.Issue, 0, len(children)+len(h.Members))
	for _, child := range children {
		key := issueKey(child)
		if _, delivered := h.Members[key]; frozen && !delivered {
			continue
		}
		present[key] = true
		out = append(out, child)
	}
	missing := make([]string, 0, len(h.Members))
	for key := range h.Members {
		if !present[key] {
			missing = append(missing, key)
		}
	}
	sort.Strings(missing)
	for _, key := range missing {
		out = append(out, h.Members[key])
	}
	return out, frozen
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

// Delivery states a work bundle's lane-log line carries (#25196): whether
// the package built on this render goes into the kick list or is only
// renewed in the ledger.
const (
	bundleDeliveryDelivered = "delivered"
	bundleDeliveryWithheld  = "withheld"
)

// logBundleDelivery is logBundleDecision for a bundle the render built: one
// line per bundle per render, renewals included, naming the root, every
// child, the joined delta, the reason and whether the package is delivered
// in this kick or withheld as a ledger-only renewal (#25196). Without the
// renewal line a delivered kick could carry a bundle that no lane-log line
// mentioned, because the grouping was only logged the first time.
func (s *Scheduler) logBundleDelivery(event, rootKey string, w WorkBundle, delivered bool) {
	if s == nil || s.logger == nil {
		return
	}
	state := bundleDeliveryWithheld
	if delivered {
		state = bundleDeliveryDelivered
	}
	s.logger.Info(event,
		slog.String("root", rootKey),
		slog.String("children", strings.Join(w.ChildKeys(), ",")),
		slog.String("joined", strings.Join(issueKeys(w.Joined), ",")),
		slog.String("reason", w.Reason),
		slog.String("delivery", state))
}

// issueKeys lists the canonical keys of issues in order.
func issueKeys(issues []github.Issue) []string {
	keys := make([]string, 0, len(issues))
	for _, issue := range issues {
		keys = append(keys, issueKey(issue))
	}
	return keys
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
	// A held bundle whose root is no longer offered (it is in flight with
	// its holder, #22411) has no position in the list: it is work already
	// under way, so it goes first.
	inList := make(map[string]bool, len(ready))
	for _, issue := range ready {
		inList[issueKey(issue)] = true
	}
	for i := range bundles {
		if !inList[issueKey(bundles[i].Root)] {
			out = append(out, workEntry{bundle: &bundles[i]})
		}
	}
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

// bundleCreditMarker renders the growing credit marker the bundle's one PR
// carries (hivecommons/hive#23634): every credit the root and its children
// already hold (spektacular, decomposer:<agent>) in order, then
// consolidator:bundle appended. Nothing earlier is dropped.
func bundleCreditMarker(w WorkBundle) string {
	var list []string
	list = append(list, github.ParseCreditMarker(w.Root.Body)...)
	for _, child := range w.Children {
		list = append(list, github.ParseCreditMarker(child.Body)...)
	}
	list = append(list, github.CreditConsolidator+":bundle")
	return github.CreditMarker(list)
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
	if decisionLine, decisionFailClosed := s.unparkDecisionKickLine(root); decisionLine != "" || decisionFailClosed {
		failClosed = failClosed || decisionFailClosed
		b.WriteString(decisionLine)
	}
	fmt.Fprintf(&b, "    ↳ WORK PACKAGE (%d children bundled at dispatch): implement the bundled children together - claim the ROOT %s (one claim covers the family), NOT the children\n",
		len(w.Children), issueDisplayRef(root))
	fmt.Fprintf(&b, "    ↳ why bundled: %s\n", w.Reason)
	b.WriteString(bundleDeltaLines(w))
	fmt.Fprintf(&b, "    ↳ ONE PR for the whole bundle; its body must carry a closing keyword for EVERY child: %s\n",
		bundleFixesKeywords(w))
	if marker := bundleCreditMarker(w); marker != "" {
		fmt.Fprintf(&b, "    ↳ credit: put this marker in the PR body unchanged: %s\n", marker)
	}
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
