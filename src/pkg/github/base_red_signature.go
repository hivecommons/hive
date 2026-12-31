package github

import (
	"context"
	"sort"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
)

// Base-red signature fallback (hivecommons/hive#22655, proposal 3 of #22641).
//
// The tip rule in enrichBaseBranchRed needs the base to have a settled
// answer for the check. On a busy base every merge supersedes the previous
// post-merge run, so the tip often has none: the check is running or has no
// run at all. Without an answer a PR's failure cannot be called inherited.
//
// The fallback needs no base read. A check that fails with the same job and
// the same failed step on config.DefaultSharedCIIssuesMinPRs or more open
// PRs sharing one base SHA is red on that base, because the PRs differ in
// everything except the tree they share. It applies at once, without the
// 30 m settle the `[shared-ci]` incident path waits for. A check the base
// tip shows green or red is left to the tip rule, and a PR that touches a
// CI-owning path is never covered (baseRedCIOwningPath).

// signatureGroupKey is one repo + base SHA + failing check.
type signatureGroupKey struct{ repo, baseSHA, check string }

// enrichSignatureBaseRed adds the signature-matched checks to
// PullRequest.BaseRedChecks. baseOf returns the base's red set and tip
// states for a PR (states is nil when the base listing failed, which counts
// as no settled answer).
func (c *Client) enrichSignatureBaseRed(ctx context.Context, prs []PullRequest, baseOf func(*PullRequest) (map[string]bool, map[string]baseCheckState)) {
	minPRs := config.DefaultSharedCIIssuesMinPRs
	groups := map[signatureGroupKey][]int{}
	for i := range prs {
		pr := &prs[i]
		if pr.CIStatus != "failure" || pr.BaseSHA == "" || pr.BaseRef == "" || len(pr.FailingChecks) == 0 {
			continue
		}
		red, states := baseOf(pr)
		for j, check := range pr.FailingChecks {
			if j >= len(pr.FailingCheckRunIDs) || pr.FailingCheckRunIDs[j] <= 0 {
				continue
			}
			// A check only a rewrite of the commit messages clears is the
			// PR's own verdict: the base never ran it, so no count of PRs
			// shows it red there (hivecommons/hive#29016).
			if IsMessageRewriteCheck(check) {
				continue
			}
			if red[check] || states[check] == baseCheckGreen {
				continue // the tip has a settled answer
			}
			k := signatureGroupKey{strings.ToLower(pr.Repo), pr.BaseSHA, check}
			groups[k] = append(groups[k], i)
		}
	}
	for k, idxs := range groups {
		if len(idxs) < minPRs {
			continue
		}
		bySteps := map[string][]int{}
		for _, i := range idxs {
			pr := &prs[i]
			id := pr.FailingCheckRunIDs[indexOf(pr.FailingChecks, k.check)]
			job := c.DependencyBotRedJobSteps(ctx, pr.Repo, id)
			if len(job.Steps) == 0 {
				continue
			}
			sig := job.Job + "\x00" + job.Steps[0]
			bySteps[sig] = append(bySteps[sig], i)
		}
		for _, same := range bySteps {
			if len(same) < minPRs {
				continue
			}
			for _, i := range same {
				pr := &prs[i]
				owner, repoName := c.splitRepo(pr.Repo)
				files := pr.ChangedPaths
				if len(files) == 0 {
					var ok bool
					if files, ok = c.prChangedPaths(ctx, owner, repoName, pr.Number); !ok {
						continue
					}
					pr.ChangedPaths = files
				}
				if TouchesCIOwningPath(files) {
					continue
				}
				pr.BaseRedChecks = addBaseRedCheck(pr.BaseRedChecks, k.check)
			}
		}
	}
}

func indexOf(list []string, s string) int {
	for i, v := range list {
		if v == s {
			return i
		}
	}
	return 0
}

func addBaseRedCheck(list []string, check string) []string {
	for _, v := range list {
		if v == check {
			return list
		}
	}
	list = append(list, check)
	sort.Strings(list)
	return list
}
