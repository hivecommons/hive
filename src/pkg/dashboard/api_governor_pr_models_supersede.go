package dashboard

import (
	"strings"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// foldSupersededPRChains counts an original PR and the replacement that
// supersedes it as one PR (hivecommons/hive#24969).
//
// A replacement declares "Supersedes #N" (PullRequest.Supersedes, the line
// the hive's adoption, takeover and re-author flows write). When the original
// is closed without merging and its replacement is in the sample, the
// original keeps its own attribution (model, author, backend) and takes the
// chain's outcome: the last PR's merge or close, time to merge measured from
// the original opening, review rounds, fix attempts and follow-up commits
// added up, and never first pass, because the work needed another PR to land.
// The replacements are dropped, so their model and author get no PR of their
// own. Chains are followed to the end (A <- B <- C).
//
// Only chains whose replacement is in the sample are folded. An original
// whose replacement is outside it keeps today's treatment (closed, with the
// superseded close reason, #18719), every other closed PR stays closed, and
// an original that is still open is not folded.
func foldSupersededPRChains(prs []ghpkg.PullRequest) []ghpkg.PullRequest {
	if len(prs) == 0 {
		return prs
	}
	index := make(map[string]int, len(prs))
	for i, pr := range prs {
		index[effectivePRKey(effectivePRRepo(pr), pr.Number)] = i
	}
	// successor[i] is the replacement that supersedes prs[i], when both are in
	// the sample and prs[i] is closed without merging. A merged replacement
	// wins over an unmerged one; otherwise the newest.
	successor := make(map[int]int)
	hasPredecessor := make(map[int]bool)
	for j, pr := range prs {
		if pr.Supersedes <= 0 || pr.Supersedes == pr.Number {
			continue
		}
		i, ok := index[effectivePRKey(effectivePRRepo(pr), pr.Supersedes)]
		if !ok || i == j || governorPRModelOutcome(prs[i]) != "closed_unmerged" {
			continue
		}
		if prev, taken := successor[i]; taken && !betterSuccessor(prs[j], prs[prev]) {
			continue
		}
		successor[i] = j
	}
	for _, j := range successor {
		hasPredecessor[j] = true
	}

	drop := make(map[int]bool)
	folded := make(map[int]ghpkg.PullRequest)
	for i := range successor {
		if hasPredecessor[i] {
			continue // folded into the chain's first PR
		}
		root := prs[i]
		seen := map[int]bool{i: true}
		last := i
		for {
			next, ok := successor[last]
			if !ok || seen[next] {
				break
			}
			seen[next] = true
			drop[next] = true
			root = foldReplacement(root, prs[next])
			last = next
		}
		folded[i] = root
	}

	out := make([]ghpkg.PullRequest, 0, len(prs))
	for i, pr := range prs {
		if drop[i] {
			continue
		}
		if f, ok := folded[i]; ok {
			out = append(out, f)
			continue
		}
		out = append(out, pr)
	}
	return out
}

// betterSuccessor reports whether candidate should replace current as the PR
// that supersedes the same original: a merged one wins, then the newest.
func betterSuccessor(candidate, current ghpkg.PullRequest) bool {
	cm, pm := !candidate.MergedAt.IsZero(), !current.MergedAt.IsZero()
	if cm != pm {
		return cm
	}
	return candidate.CreatedAt.After(current.CreatedAt)
}

// foldReplacement gives the original the replacement's outcome and adds the
// replacement's rework to the original's. Attribution stays the original's.
func foldReplacement(original, replacement ghpkg.PullRequest) ghpkg.PullRequest {
	out := original
	out.State = replacement.State
	out.MergedAt = replacement.MergedAt
	out.ClosedAt = replacement.ClosedAt
	r := original.Rework
	rr := replacement.Rework
	r.ReviewRounds += rr.ReviewRounds
	r.HumanChangeRequests += rr.HumanChangeRequests
	r.FollowUpCommits += rr.FollowUpCommits
	// Moving the work to another PR is itself a fix attempt.
	r.FixAttempts += rr.FixAttempts + 1
	r.FixerModels = append(append([]string(nil), r.FixerModels...), rr.FixerModels...)
	r.FixerBackends = append(append([]string(nil), r.FixerBackends...), rr.FixerBackends...)
	r.FixCommitAuthors = append(append([]string(nil), r.FixCommitAuthors...), rr.FixCommitAuthors...)
	if m := strings.TrimSpace(replacement.HiveModel); m != "" {
		r.FixerModels = append(r.FixerModels, m)
	}
	r.FirstPass = false
	r.TimeToMergeMinutes = 0
	if !out.MergedAt.IsZero() && !original.CreatedAt.IsZero() && out.MergedAt.After(original.CreatedAt) {
		r.TimeToMergeMinutes = int(out.MergedAt.Sub(original.CreatedAt).Minutes())
	}
	out.Rework = r
	return out
}
