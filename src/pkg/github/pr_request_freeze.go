package github

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/config"
)

// GateFreeze names the feature-freeze gate on the PR-open relay.
const GateFreeze = "freeze"

// Feature freeze at the PR-open choke point (hivecommons/hive#26399).
//
// A repository declares a feature freeze on a release line (on
// hivecommons/hive: the V5_FEATURE_FREEZE variable arming the v5-freeze-gate
// workflow, required check and all) and mirrors it in the hive's config as
// project.repo_policies[].frozen_branches. From that moment the line takes
// security and critical fixes only. The repository's own gate enforces that
// on every PR that exists — but an agent PR the hive opens for the fleet
// first passes through this relay, and refusing it HERE, before it exists,
// is the difference between one actionable refusal and a PR that fails its
// required check, lands `needs-human` and piles up parked for a person: the
// failure mode that made fleet retargeting same-day work at the v4 freeze
// (v4-freeze-runbook.md §3, #7693).
//
// Rule. A request whose effective base (req.Base, or the repository's
// default branch when unset) is a frozen line is refused unless one of the
// issues it references — the request's declared --issues or the same-repo
// issue references in its title and body — carries one of that line's exempt
// labels: security, agent/security, priority/critical-urgent or
// <branch>-freeze-exempt, the same set the repository's freeze gate accepts.
// A request that references no issue at all cannot show it is exempt, and is
// refused: the CI gate would refuse the PR for exactly the same reason.
//
// Error side. The freeze predicate is installed by the hive from live
// config; nil (the zero value, and what every test constructs) means
// nothing is frozen and the gate is inert. A failed default-branch or issue
// lookup is an infrastructure failure, not a policy verdict: the request is
// retried (failPRRequest) rather than refused, so a flaky API cannot
// silently widen or narrow the freeze. A referenced issue that answers 404
// is treated as not exempt — the claims gate ahead of this one already
// rejects nonexistent references permanently, so this only names the
// boundary.
func (c *Client) prRequestFreezeRefusal(ctx context.Context, req PRRequest) (string, error) {
	if c == nil || c.client == nil {
		return "", ErrNoGitHubClient
	}
	if c.freezePredicate() == nil {
		// No predicate installed: nothing is frozen anywhere, and the gate
		// spends no API call finding that out — an unset base must not cost
		// a default-branch lookup on a hive that never declared a freeze.
		return "", nil
	}
	freeze, ok := c.branchFreezeFor(req.Repo, req.Base)
	if !ok && strings.TrimSpace(req.Base) == "" {
		// An unset base means the repository's default branch; a default
		// branch can be frozen like any other line.
		owner, repo := c.prRequestRepo(req.Repo)
		resolved, err := c.DefaultBranch(ctx, owner, repo)
		if err != nil {
			return "", fmt.Errorf("freeze gate: resolving default branch of %s/%s: %w", owner, repo, err)
		}
		freeze, ok = c.branchFreezeFor(req.Repo, resolved)
	}
	if !ok {
		return "", nil
	}

	owner, repo := c.prRequestRepo(req.Repo)
	for _, n := range c.prRequestFreezeIssues(req) {
		issue, _, err := c.client.Issues.Get(ctx, owner, repo, n)
		if err != nil {
			if githubStatusError(err, http.StatusNotFound) {
				continue
			}
			return "", fmt.Errorf("freeze gate: reading issue %s/%s#%d: %w", owner, repo, n, err)
		}
		if issueCarriesFreezeExemptLabel(issue, freeze.ExemptLabels) {
			return "", nil
		}
	}
	return fmt.Sprintf(
		"branch %s of %s is feature-frozen (project.repo_policies[].frozen_branches) and takes security and critical fixes only. "+
			"No issue this PR references carries any of the labels that admit work on a frozen line (%s). "+
			"Re-cut the branch onto the repository's open development line — its CONTRIBUTING names the branch feature work targets — "+
			"and re-run hive-open-pr with that --base; a maintainer can also label the issue %s to admit this one fix.",
		freeze.Branch, strings.TrimSpace(req.Repo), strings.Join(freeze.ExemptLabels, ", "),
		freeze.Branch+"-freeze-exempt"), nil
}

// prRequestFreezeIssues returns the issue numbers whose labels may exempt
// this request from the freeze: the request's declared --issues plus the
// same-repo issue references parsed from its title and body, de-duplicated
// in a stable order. Cross-repo references are skipped: a security label on
// another repository's issue says nothing about this repository's frozen
// line, and the repository's own gate looks at the PR, not at foreign
// issues.
func (c *Client) prRequestFreezeIssues(req PRRequest) []int {
	owner, repo := c.prRequestRepo(req.Repo)
	defaultRepo := owner + "/" + repo
	seen := map[int]bool{}
	var out []int
	for _, n := range req.IssueN {
		if n > 0 && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	for _, ref := range ParseClaimedIssues(req.Title+"\n"+req.Body, defaultRepo) {
		refOwner, refRepo := c.prRequestRepo(ref.Repo)
		if !strings.EqualFold(refOwner, owner) || !strings.EqualFold(refRepo, repo) {
			continue
		}
		if ref.Issue > 0 && !seen[ref.Issue] {
			seen[ref.Issue] = true
			out = append(out, ref.Issue)
		}
	}
	return out
}

// issueCarriesFreezeExemptLabel reports whether issue carries one of labels,
// matched case-insensitively.
func issueCarriesFreezeExemptLabel(issue *gh.Issue, labels []string) bool {
	if issue == nil {
		return false
	}
	for _, l := range issue.Labels {
		if l == nil {
			continue
		}
		for _, want := range labels {
			if strings.EqualFold(strings.TrimSpace(l.GetName()), strings.TrimSpace(want)) {
				return true
			}
		}
	}
	return false
}

// freezePredicate returns the installed feature-freeze predicate, or nil.
func (c *Client) freezePredicate() func(repo, branch string) (config.BranchFreeze, bool) {
	if c == nil {
		return nil
	}
	c.reposMu.RLock()
	defer c.reposMu.RUnlock()
	return c.branchFreeze
}

// branchFreezeFor reports the freeze covering one branch of one repository
// through the predicate the hive installed. repo may be bare or
// org-qualified; the predicate normalizes both.
func (c *Client) branchFreezeFor(repo, branch string) (config.BranchFreeze, bool) {
	frozen := c.freezePredicate()
	if frozen == nil {
		return config.BranchFreeze{}, false
	}
	return frozen(repo, branch)
}

// SetBranchFreezeFunc installs the operator's feature-freeze predicate
// (hivecommons/hive#26399): given a repository and a branch, it reports the
// freeze covering that branch. The hive passes config's BranchFreezeFor, so
// a freeze recorded in the config is in force on the very next request with
// nothing to re-wire; passing nil clears it. Nil (the zero value) means
// nothing is frozen, so the relay behaves exactly as it did before.
func (c *Client) SetBranchFreezeFunc(fn func(repo, branch string) (config.BranchFreeze, bool)) {
	if c == nil {
		return
	}
	c.reposMu.Lock()
	defer c.reposMu.Unlock()
	c.branchFreeze = fn
}
