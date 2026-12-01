package github

import (
	"context"
	"fmt"
	"strings"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// exemptPushHeadCheck is separate from the squash guard because only pushes
// need to inspect identities on merge-commit-exempt heads.
var exemptPushHeadCheck = (*Client).exemptPushHeadLookup

func (c *Client) exemptPushHeadLookup(ctx context.Context, owner, repo, branch string) (bool, error) {
	repos, err := c.personPRHeadRepos(ctx, owner, repo)
	if err != nil {
		return false, err
	}
	canonOwner, _, _ := strings.Cut(repos[0], "/")
	head := canonOwner + ":" + branch
	found := false
	for _, full := range repos {
		o, r, _ := strings.Cut(full, "/")
		prs, _, err := c.client.PullRequests.List(WithRESTCaller(ctx, "hive:person_pr_head"), o, r, &gh.PullRequestListOptions{
			State: "all", Head: head, ListOptions: gh.ListOptions{PerPage: personPRHeadLookupPage},
		})
		if err != nil {
			return false, fmt.Errorf("exempt person's-PR check: PR lookup for head %s in %s failed: %w", head, full, err)
		}
		if len(prs) >= personPRHeadLookupPage {
			return false, fmt.Errorf("exempt person's-PR check: PR list for head %s in %s is truncated", head, full)
		}
		for _, pr := range prs {
			user := pr.GetUser()
			if strings.TrimSpace(user.GetLogin()) == "" || pr.GetNumber() <= 0 {
				return false, fmt.Errorf("exempt person's-PR check: PR list entry for head %s in %s without a number or author", head, full)
			}
			if c.isHiveAccount(user) {
				continue
			}
			labels := make([]string, 0, len(pr.Labels))
			for _, label := range pr.Labels {
				labels = append(labels, label.GetName())
			}
			if !stagelabels.HasMergeCommitLabel(labels) {
				return false, fmt.Errorf("%s", personPRHeadRefusalText(branch, pr.GetNumber(), user.GetLogin()))
			}
			found = true
		}
	}
	return found, nil
}
