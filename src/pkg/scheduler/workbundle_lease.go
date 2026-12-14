package scheduler

import (
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

// Dynamic work bundles (hivecommons/hive#22411).
//
// workbundle.go computes a bundle at dispatch time. Without this file the
// package was frozen there: a child of the root filed while the holder was
// already implementing could not join, so hive lanes formed a second batch
// (a second PR, a second CI and merge cycle) for every wave of scanner
// decomposition that landed mid-implementation.
//
// The bundle ledger makes a held bundle a living work package:
//
//  1. Re-evaluate at lease renewal. Every kick to the holder renews its
//     lease; the bundler re-runs over the root's children, including the
//     ones filed since dispatch, and the children already delivered take
//     part in the grouping so a late child joins when it overlaps them.
//  2. Deliver the delta. A child that joined is named to the holder as a
//     delta ("your bundle grew: #N, #M joined") instead of the package
//     silently changing under it.
//  3. Amend in flight. When the holder already has an open PR for the
//     bundle, the delta asks for one more commit on that PR plus the new
//     Fixes keywords - never a second PR.
//  4. Exit. The bundle stops growing when its PR closes (merged or not:
//     later children start a fresh batch), when the holder releases it
//     (ReleaseWorkBundle, or the lease lapsing unrenewed), or while a
//     maintainer's `<!-- hive:bundle freeze -->` marker is on the root.
//
// While a bundle grows, its late children are withheld from every OTHER
// holder: offering them elsewhere is exactly the second batch this exists
// to prevent. The holder is an opaque string, so a hive lane (its agent
// name) and a contributor bundle claim (#22408) renew through the same
// code: RenewWorkBundles.

// bundleLeaseTTL is how long a held bundle survives without a renewal. It
// matches the issue-claim lease (a claim lasts 30m without activity), so a
// bundle is released exactly when the claim on its root would lapse.
const bundleLeaseTTL = 30 * time.Minute

// heldBundle is one root's living work package in the ledger.
type heldBundle struct {
	Holder string
	Root   github.Issue
	// Members are the children delivered to the holder so far, keyed by
	// issueKey, with the snapshot the file-overlap grouping reads.
	Members map[string]github.Issue
	// PR is the holder's open bundle PR ("owner/repo#N"), "" until one is
	// seen. Once recorded, the PR closing ends the bundle.
	PR        string
	RenewedAt time.Time
}

// bundleLedger records the bundles held across kicks. The zero value is
// ready to use; it guards itself so it never needs the scheduler's mu
// (template substitution may run with that lock held).
type bundleLedger struct {
	mu   sync.Mutex
	held map[string]*heldBundle
}

// bundleLease is the renewal context a kick passes to the bundler: who is
// renewing, and the pull-request view used to find the bundle PR.
type bundleLease struct {
	holder string
	prs    []github.PullRequest
	now    time.Time
	// redMain is the kick's red-main facts (ActionableResult.RedMain), read
	// by active stacking on the fix-main PR (stack_redmain.go, #22889).
	redMain map[string]*github.RedMainFact
}

// RenewWorkBundles is the lease-renewal entry point for any bundle holder:
// a hive lane (its agent name) or a contributor's bundle claim (#22408). It
// re-runs the bundler over issues with the holder's held bundles in force,
// records the result, and returns the work packages; a held bundle's delta
// is its Joined children and the AmendPR they go into.
// prs is the open (and recently closed, e.g. ActionableResult.PRs.Attributed)
// pull-request view the bundle PR is read from.
func (s *Scheduler) RenewWorkBundles(holder string, issues []github.Issue, prs []github.PullRequest) (singles []github.Issue, bundles []WorkBundle) {
	if holder == "" {
		return s.bundleWorkPackages(issues)
	}
	return s.bundleWorkPackagesLeased(issues, &bundleLease{holder: holder, prs: prs, now: time.Now()})
}

// ReleaseWorkBundle ends the holder's bundle on root (the holder released
// its claim). Later children of the root start a fresh batch. A root held
// by a different holder is left alone.
func (s *Scheduler) ReleaseWorkBundle(holder, rootKey string) {
	s.bundleLedger.mu.Lock()
	defer s.bundleLedger.mu.Unlock()
	if h := s.bundleLedger.held[rootKey]; h != nil && h.Holder == holder {
		delete(s.bundleLedger.held, rootKey)
	}
}

// snapshot returns the live held bundles after applying the exit
// conditions that do not need the issue list: a lapsed lease, and a
// recorded bundle PR that has closed. The copies are safe to read without
// the lock.
func (l *bundleLedger) snapshot(lease *bundleLease) map[string]heldBundle {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make(map[string]heldBundle, len(l.held))
	for key, h := range l.held {
		if lease.now.Sub(h.RenewedAt) > bundleLeaseTTL {
			delete(l.held, key)
			continue
		}
		if h.PR != "" && bundlePRClosed(lease.prs, h.PR) {
			delete(l.held, key)
			continue
		}
		members := make(map[string]github.Issue, len(h.Members))
		for k, v := range h.Members {
			members[k] = v
		}
		cp := *h
		cp.Members = members
		out[key] = cp
	}
	return out
}

// record stores the holder's bundles on root after a renewal.
func (l *bundleLedger) record(holder string, root github.Issue, children []github.Issue, pr string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.held == nil {
		l.held = make(map[string]*heldBundle)
	}
	key := issueKey(root)
	h := l.held[key]
	if h == nil || h.Holder != holder {
		h = &heldBundle{Holder: holder, Members: make(map[string]github.Issue)}
		l.held[key] = h
	}
	h.Root = root
	for _, child := range children {
		h.Members[issueKey(child)] = child
	}
	if pr != "" {
		h.PR = pr
	}
	h.RenewedAt = now
}

// prRef is the "owner/repo#N" form the ledger stores a PR under.
func prRef(pr github.PullRequest) string {
	return pr.Repo + "#" + strconv.Itoa(pr.Number)
}

// prOpen reports whether a PR in the view is open: the open list carries no
// state, the attributed list does.
func prOpen(pr github.PullRequest) bool {
	return pr.MergedAt.IsZero() && (pr.State == "" || strings.EqualFold(pr.State, "open"))
}

// bundlePRClosed reports whether the recorded bundle PR is known to have
// closed (merged or closed unmerged). A PR missing from the view is NOT
// closed: the view can be partial, and guessing closed would start a second
// batch next to an open PR - the outcome this ledger exists to prevent. The
// lease lapsing is the backstop for a PR that is never seen again.
func bundlePRClosed(prs []github.PullRequest, ref string) bool {
	closed := false
	for _, pr := range prs {
		if prRef(pr) != ref {
			continue
		}
		if prOpen(pr) {
			return false
		}
		closed = true
	}
	return closed
}

// findBundlePR returns the open PR in the root's repo that closes or
// references the root or any of the given children, or "".
func findBundlePR(prs []github.PullRequest, root github.Issue, children []github.Issue) string {
	want := map[int]bool{root.Number: true}
	for _, child := range children {
		if child.Repo == root.Repo {
			want[child.Number] = true
		}
	}
	for _, pr := range prs {
		if pr.Repo != root.Repo || !prOpen(pr) {
			continue
		}
		for _, list := range [][]github.PRLinkedIssue{pr.LinkedIssues, pr.ReferencedIssues} {
			for _, linked := range list {
				if (linked.Repo == "" || linked.Repo == root.Repo) && want[linked.Number] {
					return prRef(pr)
				}
			}
		}
	}
	return ""
}

// overlapsHeld reports whether child would join the held bundle: under a
// consolidate directive every child does; otherwise it must pass the same
// file-overlap rule against at least one delivered member.
func overlapsHeld(child github.Issue, h heldBundle) bool {
	if github.ParseBundleDirective(h.Root.Body) == github.BundleDirectiveConsolidate {
		return true
	}
	set := github.IssueFileRefSet(child.Title + "\n" + child.Body)
	for _, member := range h.Members {
		if github.FileRefSetsOverlap(set, github.IssueFileRefSet(member.Title+"\n"+member.Body)) {
			return true
		}
	}
	return false
}

// bundleDeltaLines renders the holder's delta notice for one bundle, or ""
// when nothing joined and no freeze held anything back.
func bundleDeltaLines(w WorkBundle) string {
	var b strings.Builder
	if len(w.Joined) > 0 {
		refs := make([]string, 0, len(w.Joined))
		fixes := make([]string, 0, len(w.Joined))
		for _, child := range w.Joined {
			refs = append(refs, "#"+strconv.Itoa(child.Number))
			fixes = append(fixes, fmt.Sprintf("Fixes #%d", child.Number))
		}
		fmt.Fprintf(&b, "    ↳ your bundle grew: %s joined since dispatch - %s\n", strings.Join(refs, ", "), w.Reason)
		if w.AmendPR != "" {
			fmt.Fprintf(&b, "    ↳ AMEND the open bundle PR %s: push one more commit implementing %s and add %s to its body. Do NOT open a second PR\n",
				w.AmendPR, strings.Join(refs, ", "), strings.Join(fixes, ", "))
		}
	}
	if w.Frozen {
		b.WriteString("    ↳ bundle frozen by a maintainer (hive:bundle freeze): no further children join; children filed after the freeze are offered separately\n")
	}
	return b.String()
}
