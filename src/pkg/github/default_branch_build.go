package github

import (
	"context"
	"errors"
	"slices"

	gh "github.com/google/go-github/v72/github"
)

// Default-branch build state (hivecommons/hive#21585).

// defaultBranchBuildMaxPages bounds the check-run listing (100 per page).
const defaultBranchBuildMaxPages = 3

// DefaultBranchBuild is the check runs on the tip of the primary repo's
// default branch, latest run per name and app, meta checks excluded.
type DefaultBranchBuild struct {
	Repo, Branch, SHA string
	// Failing names the completed-red check runs, sorted.
	Failing []string
	// Pending and Passed count the unfinished and the non-red finished runs.
	Pending, Passed int
	// Truncated means there were more check runs than were read.
	Truncated bool
}

// PrimaryDefaultBranchBuild reads the DefaultBranchBuild. Repo (and Branch,
// once resolved) are set even when it returns an error.
func (c *Client) PrimaryDefaultBranchBuild(ctx context.Context) (DefaultBranchBuild, error) {
	var out DefaultBranchBuild
	if c == nil || c.client == nil {
		return out, ErrNoGitHubClient
	}
	if len(c.getRepos()) == 0 {
		return out, errors.New("PrimaryDefaultBranchBuild: no repository configured")
	}
	owner, repo := c.splitRepo(c.primaryRepo())
	out.Repo = owner + "/" + repo
	branch, err := c.DefaultBranch(ctx, owner, repo)
	if err != nil {
		return out, err
	}
	out.Branch = branch
	ctx = WithRESTCaller(ctx, "hive:default_branch_build")
	var all []*gh.CheckRun
	opts := &gh.ListCheckRunsOptions{ListOptions: gh.ListOptions{PerPage: 100}}
	for page := 0; page < defaultBranchBuildMaxPages; page++ {
		runs, resp, err := c.client.Checks.ListCheckRunsForRef(ctx, owner, repo, branch, opts)
		if err != nil {
			return out, err
		}
		all = append(all, runs.CheckRuns...)
		out.Truncated = resp != nil && resp.NextPage != 0
		if !out.Truncated {
			break
		}
		opts.Page = resp.NextPage
	}
	for _, cr := range latestCheckRunsByNameAndApp(all) {
		name := cr.GetName()
		if name == "" || isMetaCheck(name) {
			continue
		}
		out.SHA = cr.GetHeadSHA()
		switch {
		case cr.GetStatus() != "completed":
			out.Pending++
		case checkConclusionIsRed(cr.GetConclusion()):
			out.Failing = append(out.Failing, name)
		default:
			out.Passed++
		}
	}
	slices.Sort(out.Failing)
	return out, nil
}
