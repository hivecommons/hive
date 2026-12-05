package github

import (
	"context"
	"errors"
	"slices"

	gh "github.com/google/go-github/v72/github"
)

// Default-branch build state (hivecommons/hive#21585).

// defaultBranchBuildMaxPages bounds each of the commit status and check-run
// listings (100 per page).
const defaultBranchBuildMaxPages = 3

// DefaultBranchBuild is the commit statuses and check runs on the tip of the
// primary repo's default branch, latest run per name and app, meta checks
// excluded.
type DefaultBranchBuild struct {
	Repo, Branch, SHA string
	// Failing names the red statuses and completed-red check runs, sorted.
	Failing []string
	// Pending and Passed count the unfinished and the non-red finished ones.
	Pending, Passed int
	// Truncated means there were more statuses or check runs than were read.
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
	// Statuses are read first so the check runs can be pinned to the same
	// commit, even if the branch moves in between.
	ref := branch
	statusOpts := &gh.ListOptions{PerPage: 100}
	statusTruncated := false
	for page := 0; page < defaultBranchBuildMaxPages; page++ {
		combined, resp, err := c.client.Repositories.GetCombinedStatus(ctx, owner, repo, ref, statusOpts)
		if err != nil {
			return out, err
		}
		if sha := combined.GetSHA(); sha != "" {
			out.SHA, ref = sha, sha
		}
		for _, s := range combined.Statuses {
			name := s.GetContext()
			if name == "" || isMetaCheck(name) {
				continue
			}
			switch s.GetState() {
			case "success":
				out.Passed++
			case "pending":
				out.Pending++
			default: // "failure", "error"
				out.Failing = append(out.Failing, name)
			}
		}
		statusTruncated = resp != nil && resp.NextPage != 0
		if !statusTruncated {
			break
		}
		statusOpts.Page = resp.NextPage
	}
	var all []*gh.CheckRun
	checksTruncated := false
	opts := &gh.ListCheckRunsOptions{ListOptions: gh.ListOptions{PerPage: 100}}
	for page := 0; page < defaultBranchBuildMaxPages; page++ {
		runs, resp, err := c.client.Checks.ListCheckRunsForRef(ctx, owner, repo, ref, opts)
		if err != nil {
			return out, err
		}
		all = append(all, runs.CheckRuns...)
		checksTruncated = resp != nil && resp.NextPage != 0
		if !checksTruncated {
			break
		}
		opts.Page = resp.NextPage
	}
	out.Truncated = statusTruncated || checksTruncated
	for _, cr := range latestCheckRunsByNameAndApp(all) {
		name := cr.GetName()
		if name == "" || isMetaCheck(name) {
			continue
		}
		if out.SHA == "" {
			out.SHA = cr.GetHeadSHA()
		}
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
