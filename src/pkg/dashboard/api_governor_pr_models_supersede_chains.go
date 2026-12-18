package dashboard

import (
	"strings"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/modelfamily"
)

// A superseded PR and its replacement are one PR (hivecommons/hive#24969).
//
// When PR B declares "Supersedes #A" and A was closed without merging, B
// carries A's work forward: a re-route (#23077) or an adoption (#24968)
// finishing what A started. Counting A as a closed-unmerged loss for its
// model and B as a fresh, first-pass PR for its own model scores the move
// twice and credits the wrong model. The chain is counted the way rework
// pushed to A's own branch is:
//
//   - A is not a decided PR on its own; it is "moved", not closed.
//   - The chain's outcome is the last PR's outcome, credited once to A's
//     model and contributor (the original work). A merged chain is never
//     first pass, since it needed rework to land, and its time to merge
//     runs from A opening.
//   - B is not counted as a PR of its own model. A run that produced it is
//     still the run it was recorded as.
//   - A chain A → B → C is walked to C.
//
// Only "Supersedes #N" (PullRequest.Supersedes) links a chain. A genuinely
// new implementation says "Replaces #N" instead, which is not recorded as
// Supersedes, so it stays its own PR and A stays closed.

// foldGovernorPRModelSupersededChains folds every superseded chain in prs
// into one PR. lookup lists further PRs (the live queue's items) that can
// be a chain's replacement without being counted themselves. It returns the
// PRs to count, with each chain's first PR standing for the chain, and the
// moved PRs: every closed-unmerged PR of prs that a replacement superseded.
// prs is not modified.
func foldGovernorPRModelSupersededChains(prs []ghpkg.PullRequest, lookup ...[]ghpkg.PullRequest) (folded, moved []ghpkg.PullRequest) {
	byKey := map[string]ghpkg.PullRequest{}
	successor := map[string]ghpkg.PullRequest{}
	index := func(list []ghpkg.PullRequest, own bool) {
		for _, pr := range list {
			key := effectivePRKey(effectivePRRepo(pr), pr.Number)
			if _, seen := byKey[key]; !seen || own {
				byKey[key] = pr
			}
		}
	}
	index(prs, true)
	for _, list := range lookup {
		index(list, false)
	}
	for _, pr := range byKey {
		if pr.Supersedes <= 0 || pr.Supersedes == pr.Number {
			continue
		}
		key := effectivePRKey(effectivePRRepo(pr), pr.Supersedes)
		if cur, ok := successor[key]; !ok || governorPRModelBetterSuccessor(pr, cur) {
			successor[key] = pr
		}
	}
	// movedKey reports whether the PR at key is a link that moved: closed
	// without merging and superseded by a PR we can see.
	movedKey := func(key string) bool {
		pr, ok := byKey[key]
		if !ok || governorPRModelOutcome(pr) != "closed_unmerged" {
			return false
		}
		_, ok = successor[key]
		return ok
	}
	// A replacement of a moved PR in prs is counted through the chain's
	// first PR, never on its own.
	replaced := map[string]bool{}
	for _, pr := range prs {
		key := effectivePRKey(effectivePRRepo(pr), pr.Number)
		if movedKey(key) {
			s := successor[key]
			replaced[effectivePRKey(effectivePRRepo(s), s.Number)] = true
		}
	}
	if len(replaced) == 0 {
		return prs, nil
	}
	folded = make([]ghpkg.PullRequest, 0, len(prs))
	for _, pr := range prs {
		key := effectivePRKey(effectivePRRepo(pr), pr.Number)
		isMoved := movedKey(key)
		if isMoved {
			moved = append(moved, pr)
		}
		if replaced[key] {
			continue
		}
		if !isMoved {
			folded = append(folded, pr)
			continue
		}
		tail := pr
		seen := map[string]bool{key: true}
		for k := key; movedKey(k); {
			next := successor[k]
			k = effectivePRKey(effectivePRRepo(next), next.Number)
			if seen[k] {
				break
			}
			seen[k] = true
			tail = next
		}
		folded = append(folded, governorPRModelChainPR(pr, tail))
	}
	return folded, moved
}

// governorPRModelBetterSuccessor picks between two PRs that supersede the
// same PR: a merged one, then an open one, then the later one.
func governorPRModelBetterSuccessor(a, b ghpkg.PullRequest) bool {
	rank := func(pr ghpkg.PullRequest) int {
		switch governorPRModelOutcome(pr) {
		case "merged":
			return 2
		case "open":
			return 1
		}
		return 0
	}
	if ra, rb := rank(a), rank(b); ra != rb {
		return ra > rb
	}
	if !a.CreatedAt.Equal(b.CreatedAt) {
		return a.CreatedAt.After(b.CreatedAt)
	}
	return a.Number > b.Number
}

// governorPRModelChainPR is the chain from first to tail counted as one PR:
// first's identity, model and contributor with tail's outcome.
func governorPRModelChainPR(first, tail ghpkg.PullRequest) ghpkg.PullRequest {
	out := first
	out.State, out.ClosedAt, out.MergedAt = tail.State, tail.ClosedAt, tail.MergedAt
	out.Supersedes = 0
	out.Labels = make([]string, 0, len(first.Labels)+1)
	duplicate := false
	for _, l := range first.Labels {
		if strings.EqualFold(strings.TrimSpace(l), ghpkg.SupersededLabel) {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(l), governorPRDuplicateLabel) {
			duplicate = true
		}
		out.Labels = append(out.Labels, l)
	}
	// The chain was closed for the tail's reason.
	if !duplicate && governorPRModelOutcome(tail) == "closed_unmerged" {
		for _, l := range tail.Labels {
			if strings.EqualFold(strings.TrimSpace(l), governorPRDuplicateLabel) {
				out.Labels = append(out.Labels, l)
				break
			}
		}
	}
	out.Rework.FixerModels = append([]string(nil), first.Rework.FixerModels...)
	out.Rework.FixerBackends = append([]string(nil), first.Rework.FixerBackends...)
	out.Rework.FixCommitAuthors = append([]string(nil), first.Rework.FixCommitAuthors...)
	out.Rework.FirstPass = false
	out.Rework.TimeToMergeMinutes = 0
	if !out.MergedAt.IsZero() && !first.CreatedAt.IsZero() && out.MergedAt.After(first.CreatedAt) {
		out.Rework.TimeToMergeMinutes = int(out.MergedAt.Sub(first.CreatedAt) / time.Minute)
	}
	return out
}

// applyGovernorPRModelMovedPRs sets ClosedUnmergedReasons.Moved on each
// bucket: the bucket model's PRs in the window that moved into a
// replacement. They are not in closed_unmerged.
func applyGovernorPRModelMovedPRs(resp *governorPRModelsResponse, moved []ghpkg.PullRequest, now time.Time) {
	if resp == nil || len(resp.Buckets) == 0 || len(moved) == 0 {
		return
	}
	cutoff := governorPRModelsCutoff(resp.Window, now)
	counts := map[string]int{}
	for _, pr := range moved {
		if !pr.HiveAttributed {
			continue
		}
		if !cutoff.IsZero() && pr.CreatedAt.Before(cutoff) {
			continue
		}
		counts[modelfamily.Canonical(pr.HiveModel)]++
	}
	for i := range resp.Buckets {
		resp.Buckets[i].ClosedUnmergedReasons.Moved = counts[resp.Buckets[i].Model]
	}
}
