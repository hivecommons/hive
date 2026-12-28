package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/hivecommons/hive/crux/proxy"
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
// A PR counts as the hive's only when its author is the App bot login or one
// of the configured hive bot logins (hiveBotLogins), or when the relay's own
// record says it opened that PR for a lane (SetRelayOpenedPRLookup: the
// audit trail's agent_pr_created rows, reused and duplicate PRs excluded).
// That is the ownership rule the proxy guard uses (src/crux/proxy,
// push_person_pr.go, after #20656).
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

// HasRelayOpenedPRLookup reports whether a relay record is installed.
func (c *Client) HasRelayOpenedPRLookup() bool {
	return c != nil && c.relayOpenedPR.Load() != nil
}

// RelayOpenedPR reports whether the installed relay record says the relay
// itself opened repo#number for a lane. With no lookup installed it is
// false. Active stacking reads it to trust a relay-opened prerequisite PR
// (#22907), the same proof this gate accepts.
func (c *Client) RelayOpenedPR(repo string, number int) bool {
	if c == nil || number <= 0 || strings.TrimSpace(repo) == "" {
		return false
	}
	fn := c.relayOpenedPR.Load()
	return fn != nil && *fn != nil && (*fn)(repo, number)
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
	lookup := func(u string) ([]byte, error) {
		request, err := c.client.NewRequest(http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		var body json.RawMessage
		_, err = c.client.Do(ctx, request, &body)
		return body, err
	}
	prs, err := proxy.BranchHeadPRs(lookup, strings.TrimRight(c.client.BaseURL.String(), "/"), owner+"/"+repo, base)
	if errors.Is(err, proxy.ErrBranchHeadPRPageFull) {
		return fmt.Sprintf("could not confirm that base %q is not a person's PR branch: %v. Base the PR on the default branch or on a hive branch", base, err), nil
	}
	if err != nil {
		return "", fmt.Errorf("person's-PR base check: lookup for head %s in %s/%s failed: %w", base, owner, repo, err)
	}
	for _, pr := range prs {
		if c.personPRBaseOwnedByHive(pr.Repo, pr.Number, pr.Login) {
			continue
		}
		if stagelabels.HasMergeCommitLabel(pr.Labels) {
			continue
		}
		return fmt.Sprintf("base %q is the head branch of %s#%d, opened by %s, and hive lanes may not stack work on a person's PR branch: once merged into it, a squash merge of #%d would land your work under %s's name. Base the PR on the default branch, or ask a maintainer to add the %s label to #%d so it merges with a merge commit", base, pr.Repo, pr.Number, pr.Login, pr.Number, pr.Login, stagelabels.MergeCommitLabel, pr.Number), nil
	}
	return "", nil
}
