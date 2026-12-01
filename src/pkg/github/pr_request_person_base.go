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
// {base-repo-owner}:{base} are looked up, in the base repository under its
// current name and, for a fork, in its parent and source (findPersonPRHead,
// the repositories the proxy's branchHeadPRs searches; #20746), and the
// request is refused when one was opened by a person and does not carry
// merge-method/merge (a merge commit keeps each commit's own author).
//
// A PR counts as the hive's only when its author is the App bot login or one
// of the configured hive bot logins (hiveBotLogins), or when the relay's own
// record says it opened that PR for a lane (SetRelayOpenedPRLookup: the
// audit trail's agent_pr_created rows, reused and duplicate PRs excluded).
// That is the ownership rule the proxy guard uses (src/crux/proxy,
// push_person_pr.go, after #20656); its helper lives in the crux module
// behind an *http.Request seam, so it is not called from here.
//
// isHiveAccount is deliberately NOT used: it also matches the token's own
// GET /user login and the configured ai_author. On a PAT-backed hive, or a
// remote repo written as the owner's account, that login is the owner's own
// person account, so a PR the owner opened by hand would count as the hive's
// and a lane could stack on it. It is also cache-dependent (allowed on one
// tick, refused on the next). A PAT hive's relay-opened PRs are still
// recognised through the relay's record; one the record no longer covers is
// refused, never allowed.
//
// Any other author counts as a person's, Bot accounts included: another
// organisation's bot (dependabot, renovate, a third-party App) is not the
// hive, and its PR is squash-merged under its name like a person's. Fail
// closed.
//
// An empty base and the repository's default branch are allowed without a
// lookup: neither is a PR head the hive could be stacking on. A lookup that
// errors is retried (the request is never opened blind); a full page of PRs
// is refused, since the unseen ones could be a person's.

// GatePersonPRBase is the gate name a pr-request refused for basing on a
// person's PR head carries in its result and log line.
const GatePersonPRBase = "person-pr-base"

// personPRBaseLookupPage bounds the PRs (any state) read for one base, in
// each repository searched. A full page refuses the request. It is the
// shared lookup's page (findPersonPRHead).
const personPRBaseLookupPage = personPRHeadLookupPage

// RelayOpenedPRLookup reports whether the relay itself opened repo#number
// ("owner/name") for a lane. Reused PRs must not count.
type RelayOpenedPRLookup func(repo string, number int) bool

// SetRelayOpenedPRLookup installs (or with nil, removes) the relay's record
// of the PRs it opened, read by the person's-PR base gate. Safe while the
// watcher goroutine runs.
func (c *Client) SetRelayOpenedPRLookup(fn RelayOpenedPRLookup) {
	if c == nil {
		return
	}
	if fn == nil {
		c.relayOpenedPR.Store(nil)
		return
	}
	c.relayOpenedPR.Store(&fn)
}

// personPRBaseOwnedByHive reports whether repo#number, authored by login,
// is the hive's own PR for the person's-PR base gate: the App bot login, a
// configured hive bot login, or a PR the relay opened. Never the token's
// resolved self login or ai_author (see the file comment).
func (c *Client) personPRBaseOwnedByHive(repo string, number int, login string) bool {
	login = strings.TrimSpace(login)
	if c == nil || login == "" {
		return false
	}
	if isHiveBotLogin(c.hiveBotLogins(), login) {
		return true
	}
	if fn := c.relayOpenedPR.Load(); fn != nil && *fn != nil && (*fn)(repo, number) {
		return true
	}
	return false
}

// personPRBaseRefusal decides whether req's base is the head branch of a
// person's PR. It returns a non-empty reason to refuse the request, or an
// error when the lookup failed and the request should be retried.
func (c *Client) personPRBaseRefusal(ctx context.Context, req PRRequest) (string, error) {
	// A fully qualified ref names the same branch; strip it so the default
	// branch comparison and the head lookup see the short name (otherwise a
	// "refs/heads/<person's branch>" base would match no PR and pass).
	base := strings.TrimPrefix(strings.TrimSpace(req.Base), "refs/heads/")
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
	// The same repositories the egress proxy searches (#20656, #20746): the
	// request's repository under its current name, and a fork's parent and
	// source, where a person's PR from {fork-owner}:{base} would live.
	requestedSlug := owner + "/" + repo
	owned := func(full string, requested bool, pr *gh.PullRequest) bool {
		login := pr.GetUser().GetLogin()
		if c.personPRBaseOwnedByHive(full, pr.GetNumber(), login) {
			return true
		}
		// The relay records the PRs it opened under the request's slug,
		// which a renamed repository no longer answers to.
		return requested && !strings.EqualFold(full, requestedSlug) && c.personPRBaseOwnedByHive(requestedSlug, pr.GetNumber(), login)
	}
	m, err := c.findPersonPRHead(ctx, owner, repo, base, owned)
	if err != nil {
		return "", fmt.Errorf("person's-PR base check for %s in %s: %w", base, requestedSlug, err)
	}
	if m == nil {
		return "", nil
	}
	if m.FullPage {
		return fmt.Sprintf("could not confirm that base %q is not a person's PR branch: %d or more PRs in %s have it as head, more than one page. Base the PR on the default branch or on a hive branch", base, personPRBaseLookupPage, m.Repo), nil
	}
	pr := m.PR
	login := strings.TrimSpace(pr.GetUser().GetLogin())
	where := ""
	if !strings.EqualFold(m.Repo, requestedSlug) {
		where = " in " + m.Repo
	}
	return fmt.Sprintf("base %q is the head branch of #%d%s, opened by %s, and hive lanes may not stack work on a person's PR branch: once merged into it, a squash merge of #%d would land your work under %s's name. Base the PR on the default branch, or ask a maintainer to add the %s label to #%d so it merges with a merge commit", base, pr.GetNumber(), where, login, pr.GetNumber(), login, stagelabels.MergeCommitLabel, pr.GetNumber()), nil
}
