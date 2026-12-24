package github

import (
	"context"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/prgate"
)

// prGateStatusesPerPage is one page of a head's combined status, enough for
// every context a PR head carries in practice.
const prGateStatusesPerPage = 100

// prGateOpenPRsPerPage is GitHub's largest page of pull requests.
const prGateOpenPRsPerPage = 100

// ListPRGateOpenPRs lists at most limit open PRs of repo, most recently
// updated first, for the PR gate's backstop sweep: full pages are followed
// until limit is reached, with no cache. A repository with fewer open PRs than
// one page costs one request.
func (c *Client) ListPRGateOpenPRs(ctx context.Context, repo string, limit int) ([]prgate.OpenPR, error) {
	if c == nil {
		return nil, ErrNoGitHubClient
	}
	owner, repoName := c.splitRepo(repo)
	perPage := min(limit, prGateOpenPRsPerPage)
	opts := &gh.PullRequestListOptions{State: "open", Sort: "updated", Direction: "desc", ListOptions: gh.ListOptions{PerPage: perPage}}
	var out []prgate.OpenPR
	for page := 1; len(out) < limit; page++ {
		if page > 1 {
			opts.Page = page
		}
		prs, _, err := c.client.PullRequests.List(WithRESTCaller(ctx, "hive:pr_gate_backstop_list"), owner, repoName, opts)
		if err != nil {
			return nil, err
		}
		for _, pr := range prs {
			if pr == nil || len(out) == limit {
				continue
			}
			out = append(out, prgate.OpenPR{Number: pr.GetNumber(), HeadSHA: pr.GetHead().GetSHA(), Title: pr.GetTitle(), Draft: pr.GetDraft()})
		}
		if len(prs) < perPage {
			break
		}
	}
	return out, nil
}

// ReadPRGateHeadStatuses returns the latest status of each allowlisted gate
// context on sha (the combined status holds the latest per context).
func (c *Client) ReadPRGateHeadStatuses(ctx context.Context, repo, sha string) (map[string]prgate.Status, error) {
	if c == nil {
		return nil, ErrNoGitHubClient
	}
	owner, repoName := c.splitRepo(repo)
	combined, _, err := c.client.Repositories.GetCombinedStatus(WithRESTCaller(ctx, "hive:pr_gate_backstop_statuses"), owner, repoName, sha, &gh.ListOptions{PerPage: prGateStatusesPerPage})
	if err != nil {
		return nil, err
	}
	out := map[string]prgate.Status{}
	if combined == nil {
		return out, nil
	}
	for _, st := range combined.Statuses {
		if st == nil || prgate.PostableContext(st.GetContext()) != nil {
			continue
		}
		if _, seen := out[st.GetContext()]; seen {
			continue
		}
		out[st.GetContext()] = prgate.Status{Context: st.GetContext(), State: st.GetState(), Description: st.GetDescription()}
	}
	return out, nil
}

// prGateBackstopAPI adapts the Client to prgate.BackstopAPI.
type prGateBackstopAPI struct{ c *Client }

func (a prGateBackstopAPI) ListOpenPRs(ctx context.Context, repo string, limit int) ([]prgate.OpenPR, error) {
	return a.c.ListPRGateOpenPRs(ctx, repo, limit)
}

func (a prGateBackstopAPI) HeadStatuses(ctx context.Context, repo, sha string) (map[string]prgate.Status, error) {
	return a.c.ReadPRGateHeadStatuses(ctx, repo, sha)
}

// HeadHasContext reports whether sha carries a commit status or a check run
// named name; the sweep reads it to tell whether a missing grant stalls merges.
func (a prGateBackstopAPI) HeadHasContext(ctx context.Context, repo, sha, name string) (bool, error) {
	if a.c == nil {
		return false, ErrNoGitHubClient
	}
	have, err := a.c.ReadPRGateHeadStatuses(ctx, repo, sha)
	if err != nil {
		return false, err
	}
	if _, ok := have[name]; ok {
		return true, nil
	}
	owner, repoName := a.c.splitRepo(repo)
	runs, _, err := a.c.client.Checks.ListCheckRunsForRef(WithRESTCaller(ctx, "hive:pr_gate_backstop_checks"), owner, repoName, sha,
		&gh.ListCheckRunsOptions{CheckName: gh.Ptr(name), ListOptions: gh.ListOptions{PerPage: 1}})
	if err != nil {
		return false, err
	}
	return runs != nil && runs.GetTotal() > 0, nil
}

// Sweep runs the gate's backstop over repos with c's reads: it posts the gate
// on every open, non-draft head that does not carry it yet.
func (p *PRGate) Sweep(ctx context.Context, c *Client, repos []string) prgate.SweepResult {
	if p == nil || c == nil {
		return prgate.SweepResult{}
	}
	return p.gate.Sweep(ctx, prGateBackstopAPI{c: c}, repos)
}
