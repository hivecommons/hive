package github

import (
	"context"
	"fmt"
	"slices"
	"strings"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The person's-PR rule in the control plane (hivecommons/hive#20631,
// #20635; umbrella #20598).
//
// A squash merge lands every commit on a PR under the PR author, so a hive
// write onto the head branch of a PR a person opened ships the hive's work
// under that person's name. The egress proxy refuses in-pod lane writes of
// that kind (src/crux/proxy, push_person_pr.go, #20590), but the push relay,
// the merge relay and the automerge sweep run here, with a hive-minted
// token, and never pass through it. They ask PersonPRHeadRefusal instead:
// PRs in every state whose head is {owner}:{branch} are listed, and the
// write is refused when one was opened by a person and does not carry
// merge-method/merge (a merge commit keeps each commit's own author).
//
// A PR counts as the hive's when its author is one of the hive's own
// accounts (isHiveAccount: the App bot, the configured ai_author, the extra
// hive bot logins, or the client's own resolved login). Any other Bot,
// such as a coding agent a person assigned, counts as a person, the same
// narrowing the proxy guard applies.
//
// A lookup that errors is returned as an error, never read as "no PR"; each
// caller retries (or, in the sweep, skips the PR this pass). A full page of
// PRs is a refusal, since the unseen ones could be a person's.

// personPRHeadLookupPage bounds the PRs (any state) read for one branch. A
// full page refuses the write.
const personPRHeadLookupPage = 30

// personPRHeadCheck is the lookup behind PersonPRHeadRefusal. It is a
// variable only so this package's older relay tests, whose GitHub fakes
// predate the check and do not serve the PR listing, can run without it;
// the check's own tests restore the real lookup.
var personPRHeadCheck = (*Client).personPRHeadLookup

// stackedOnPersonPRCheck is the lookup behind StackedOnPersonPRRefusal, a
// variable for the same reason as personPRHeadCheck: it also reads the
// default branch, which the older merge-relay fakes do not all serve.
var stackedOnPersonPRCheck = (*Client).stackedOnPersonPRLookup

// PersonPRHeadRefusal reports whether branch of owner/repo is the head of a
// PR a person opened that does not carry merge-method/merge. It returns a
// reason naming that PR (or a full-page refusal), "" when the branch is
// free to write, or an error when the lookup failed and the caller must
// retry. sameAuthor, when set, is the login of the PR being merged into
// branch: a person's PR it also opened is that person stacking on their own
// branch, which moves no work under another name, so it is not refused.
func (c *Client) PersonPRHeadRefusal(ctx context.Context, owner, repo, branch, sameAuthor string) (string, error) {
	return personPRHeadCheck(c, ctx, owner, repo, branch, sameAuthor)
}

func (c *Client) personPRHeadLookup(ctx context.Context, owner, repo, branch, sameAuthor string) (string, error) {
	branch = strings.TrimPrefix(strings.TrimSpace(branch), "refs/heads/")
	if branch == "" {
		return "", fmt.Errorf("person's-PR check: no branch to check in %s/%s", owner, repo)
	}
	hive := func(_ string, _ bool, pr *gh.PullRequest) bool {
		if c.isHiveAccount(pr.GetUser()) {
			return true
		}
		return sameAuthor != "" && strings.EqualFold(strings.TrimSpace(pr.GetUser().GetLogin()), strings.TrimSpace(sameAuthor))
	}
	m, err := c.findPersonPRHead(ctx, owner, repo, branch, hive)
	if err != nil || m == nil {
		return "", err
	}
	if m.FullPage {
		return fmt.Sprintf("could not confirm that %s is not a person's PR branch: %d or more PRs in %s have it as head, more than one page", branch, personPRHeadLookupPage, m.Repo), nil
	}
	return personPRHeadRefusalText(branch, m.PR.GetNumber(), strings.TrimSpace(m.PR.GetUser().GetLogin())), nil
}

// personPRHeadOwnedFunc reports whether pr, listed in repo ("owner/name"),
// is not a person's for the caller (the hive's own, or otherwise allowed).
// requested is true when repo is the checked repository itself under its
// canonical slug, false for a fork's parent or source. Each caller brings
// its own ownership rule: the pr-request base gate deliberately narrows
// it (pr_request_person_base.go).
type personPRHeadOwnedFunc func(repo string, requested bool, pr *gh.PullRequest) bool

// personPRHeadMatch is what findPersonPRHead found: a person's PR in Repo
// without merge-method/merge, or (FullPage) a listing in Repo that filled a
// whole page, whose unseen entries could be a person's.
type personPRHeadMatch struct {
	Repo     string
	PR       *gh.PullRequest
	FullPage bool
}

// findPersonPRHead lists the PRs, in every state, whose head is branch of
// owner/repo: in the repository under its canonical slug (a renamed or
// transferred repository answers under its current name) and, for a fork,
// in its parent and source from {canonical-fork-owner}:{branch}, the same
// repositories the egress proxy searches (branchHeadPRs, #20656). It
// returns the first PR that owned does not claim and that does not carry
// merge-method/merge, a full-page match, nil when there is none, or an
// error when a lookup failed (never read as "no PR").
func (c *Client) findPersonPRHead(ctx context.Context, owner, repo, branch string, owned personPRHeadOwnedFunc) (*personPRHeadMatch, error) {
	if c == nil || c.client == nil {
		return nil, ErrNoGitHubClient
	}
	repos, err := c.personPRHeadRepos(ctx, owner, repo)
	if err != nil {
		return nil, err
	}
	canonOwner, _, _ := strings.Cut(repos[0], "/")
	head := canonOwner + ":" + branch
	for i, full := range repos {
		o, r, _ := strings.Cut(full, "/")
		m, err := c.personPRHeadIn(ctx, o, r, head, i == 0, owned)
		if err != nil || m != nil {
			return m, err
		}
	}
	return nil, nil
}

// personPRHeadRepos canonicalizes owner/repo with GET /repos (a renamed or
// transferred repository answers under its current full_name) and returns
// the canonical slug followed by the repositories a PR from it may live
// in: for a fork, its parent and, when different, its source. The same
// lookup the egress proxy makes (#20629). A failed read is an error.
func (c *Client) personPRHeadRepos(ctx context.Context, owner, repo string) ([]string, error) {
	r, _, err := c.client.Repositories.Get(WithRESTCaller(ctx, "hive:person_pr_head"), owner, repo)
	if err != nil {
		return nil, fmt.Errorf("person's-PR check: repository lookup for %s/%s failed: %w", owner, repo, err)
	}
	full := r.GetFullName()
	if o, n, ok := strings.Cut(full, "/"); !ok || o == "" || n == "" {
		return nil, fmt.Errorf("person's-PR check: the repository answer for %s/%s has no full_name", owner, repo)
	}
	repos := []string{full}
	if !r.GetFork() {
		return repos, nil
	}
	parent := r.GetParent().GetFullName()
	if !strings.Contains(parent, "/") {
		return nil, fmt.Errorf("person's-PR check: %s is a fork but its parent could not be read", full)
	}
	for _, base := range []string{parent, r.GetSource().GetFullName()} {
		if !strings.Contains(base, "/") || slices.ContainsFunc(repos, func(x string) bool { return strings.EqualFold(x, base) }) {
			continue
		}
		repos = append(repos, base)
	}
	return repos, nil
}

// personPRHeadIn applies the rule to the PRs of owner/repo whose head is
// head ("owner:branch"). requested is passed through to owned.
func (c *Client) personPRHeadIn(ctx context.Context, owner, repo, head string, requested bool, owned personPRHeadOwnedFunc) (*personPRHeadMatch, error) {
	full := owner + "/" + repo
	prs, _, err := c.client.PullRequests.List(WithRESTCaller(ctx, "hive:person_pr_head"), owner, repo, &gh.PullRequestListOptions{
		State:       "all",
		Head:        head,
		ListOptions: gh.ListOptions{PerPage: personPRHeadLookupPage},
	})
	if err != nil {
		return nil, fmt.Errorf("person's-PR check: PR lookup for head %s in %s failed: %w", head, full, err)
	}
	if len(prs) >= personPRHeadLookupPage {
		return &personPRHeadMatch{Repo: full, FullPage: true}, nil
	}
	for _, pr := range prs {
		login := strings.TrimSpace(pr.GetUser().GetLogin())
		if login == "" || pr.GetNumber() <= 0 {
			return nil, fmt.Errorf("person's-PR check: PR list entry for head %s in %s without a number or author", head, full)
		}
		if owned != nil && owned(full, requested, pr) {
			continue
		}
		labels := make([]string, 0, len(pr.Labels))
		for _, l := range pr.Labels {
			labels = append(labels, l.GetName())
		}
		if stagelabels.HasMergeCommitLabel(labels) {
			continue
		}
		return &personPRHeadMatch{Repo: full, PR: pr}, nil
	}
	return nil, nil
}

// personPRHeadRefusalText names the person's PR whose head branch is
// written, and what the writer can do instead.
func personPRHeadRefusalText(branch string, number int, login string) string {
	return fmt.Sprintf("%s is the head branch of #%d, opened by %s, and the hive may not write to a person's PR branch: a squash merge of #%d would land the work under %s's name. Push to a new branch and open your own PR, or ask a maintainer to add the %s label to #%d so it merges with a merge commit", branch, number, login, number, login, stagelabels.MergeCommitLabel, number)
}

// StackedOnPersonPRRefusal reports whether merging pr (or enabling
// auto-merge on it) would write onto a person's PR branch: its base is the
// head of a PR a person opened without merge-method/merge. A base that is
// the repository's default branch needs no lookup. The same-author
// exemption of PersonPRHeadRefusal applies only when sameAuthorOK is set;
// a merge a lane asked for is refused whoever opened the stacked PR.
func (c *Client) StackedOnPersonPRRefusal(ctx context.Context, owner, repo string, pr *gh.PullRequest, sameAuthorOK bool) (string, error) {
	return stackedOnPersonPRCheck(c, ctx, owner, repo, pr, sameAuthorOK)
}

func (c *Client) stackedOnPersonPRLookup(ctx context.Context, owner, repo string, pr *gh.PullRequest, sameAuthorOK bool) (string, error) {
	if pr == nil {
		return "", fmt.Errorf("person's-PR check: no PR to check in %s/%s", owner, repo)
	}
	base := strings.TrimSpace(pr.GetBase().GetRef())
	if base == "" {
		return "", fmt.Errorf("person's-PR check: #%d in %s/%s has no base branch", pr.GetNumber(), owner, repo)
	}
	// The base lives in the PR's base repository, which is owner/repo for
	// every PR the hive merges; read it from the PR when it is there.
	baseOwner, baseRepo := owner, repo
	if full := pr.GetBase().GetRepo().GetFullName(); full != "" {
		if o, r, ok := strings.Cut(full, "/"); ok && o != "" && r != "" {
			baseOwner, baseRepo = o, r
		}
	}
	def, err := c.DefaultBranch(ctx, baseOwner, baseRepo)
	if err != nil {
		return "", fmt.Errorf("person's-PR check: could not resolve the default branch of %s/%s: %w", baseOwner, baseRepo, err)
	}
	if base == def {
		return "", nil
	}
	sameAuthor := ""
	if sameAuthorOK {
		sameAuthor = SafeGetLogin(pr.GetUser())
	}
	reason, err := c.personPRHeadLookup(ctx, baseOwner, baseRepo, base, sameAuthor)
	if err != nil || reason == "" {
		return "", err
	}
	return fmt.Sprintf("#%d is based on %s; %s", pr.GetNumber(), base, reason), nil
}
