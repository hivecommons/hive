package github

import (
	"context"
	"fmt"
	"strings"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hive-open-pr requests based on a person's PR head (#20634, the PR-request
// half of item 5 of #20598).
//
// A lane can ask the relay to open a PR whose base is the head branch of a
// person's PR. If that stacked PR merges, the lane's commits land on the
// person's branch and ship under the person's name when the person's PR is
// squash-merged. The egress proxy's person's-PR rule (src/crux/proxy,
// push_person_pr.go, #20590) never sees this: the relay opens the PR, not
// the lane, and the eventual write is a merge, not a push. So the relay
// applies the same rule to the base: PRs in any state whose head is
// {base-repo-owner}:{base} are looked up, and the request is refused when one
// was opened by a person and does not carry merge-method/merge (a merge
// commit keeps each commit's own author).
//
// A PR counts as the hive's when its author is one of the hive's own
// accounts (isHiveAccount: the App bot, the configured ai_author, the extra
// hive bot logins, or the client's own resolved login). That is the same
// ownership question the proxy guard asks; the proxy's helper lives in the
// crux module behind an *http.Request seam, so it is not called from here.
//
// An empty base and the repository's default branch are allowed without a
// lookup: neither is a PR head the hive could be stacking on. A lookup that
// errors is retried (the request is never opened blind); a full page of PRs
// is refused, since the unseen ones could be a person's.

// GatePersonPRBase is the gate name a pr-request refused for basing on a
// person's PR head carries in its result and log line.
const GatePersonPRBase = "person-pr-base"

// personPRBaseLookupPage bounds the PRs (any state) read for one base. A
// full page refuses the request.
const personPRBaseLookupPage = 30

// personPRBaseRefusal decides whether req's base is the head branch of a
// person's PR. It returns a non-empty reason to refuse the request, or an
// error when the lookup failed and the request should be retried.
func (c *Client) personPRBaseRefusal(ctx context.Context, req PRRequest) (string, error) {
	base := strings.TrimSpace(req.Base)
	if base == "" {
		return "", nil
	}
	if c == nil || c.client == nil {
		return "", ErrNoGitHubClient
	}
	owner, repo := c.splitRepo(strings.TrimSpace(req.Repo))
	def, err := c.DefaultBranch(ctx, owner, repo)
	if err != nil {
		return "", fmt.Errorf("person's-PR base check: could not resolve the default branch of %s/%s: %w", owner, repo, err)
	}
	if base == def {
		return "", nil
	}
	prs, _, err := c.client.PullRequests.List(ctx, owner, repo, &gh.PullRequestListOptions{
		State:       "all",
		Head:        owner + ":" + base,
		ListOptions: gh.ListOptions{PerPage: personPRBaseLookupPage},
	})
	if err != nil {
		return "", fmt.Errorf("person's-PR base check: PR lookup for head %s:%s in %s/%s failed: %w", owner, base, owner, repo, err)
	}
	if len(prs) >= personPRBaseLookupPage {
		return fmt.Sprintf("could not confirm that base %q is not a person's PR branch: %d or more PRs in %s/%s have it as head, more than one page. Base the PR on the default branch or on a hive branch", base, personPRBaseLookupPage, owner, repo), nil
	}
	for _, pr := range prs {
		user := pr.GetUser()
		if user.GetLogin() == "" || pr.GetNumber() <= 0 {
			return "", fmt.Errorf("person's-PR base check: PR list entry for head %s:%s without a number or author", owner, base)
		}
		if c.isHiveAccount(user) {
			continue
		}
		var labels []string
		for _, l := range pr.Labels {
			labels = append(labels, l.GetName())
		}
		if stagelabels.HasMergeCommitLabel(labels) {
			continue
		}
		login := user.GetLogin()
		return fmt.Sprintf("base %q is the head branch of #%d, opened by %s, and hive lanes may not stack work on a person's PR branch: once merged into it, a squash merge of #%d would land your work under %s's name. Base the PR on the default branch, or ask a maintainer to add the %s label to #%d so it merges with a merge commit", base, pr.GetNumber(), login, pr.GetNumber(), login, stagelabels.MergeCommitLabel, pr.GetNumber()), nil
	}
	return "", nil
}
