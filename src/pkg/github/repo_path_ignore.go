package github

import (
	"context"
	"strings"

	gh "github.com/google/go-github/v72/github"
)

// GatePathIgnore is the refusal gate name recorded for a PR whose every
// changed path is out of scope (hivecommons/hive#21574).
const GatePathIgnore = "path-ignore"

// RepoPathIgnoredFunc reports whether path is out of scope in repo for the
// per-repo ignore list (hivecommons/hive#21574). It is a live callback so a
// dashboard edit applies on the next listing without rebuilding the client.
type RepoPathIgnoredFunc func(repo, path string) bool

// SetRepoPathIgnored installs (or, with nil, removes) the per-repo path
// ignore predicate. Every enumeration and relay check below asks this one
// seam, so a lane inherits the filter without its own config plumbing.
// Unset is the default and means nothing is ever ignored.
func (c *Client) SetRepoPathIgnored(fn RepoPathIgnoredFunc) {
	if c == nil {
		return
	}
	if fn == nil {
		c.repoPathIgnored.Store(nil)
		return
	}
	c.repoPathIgnored.Store(&fn)
}

// RepoPathIgnored reports whether path is out of scope in repo. A nil client
// or an unwired predicate answers false, preserving the default-off
// behaviour.
func (c *Client) RepoPathIgnored(repo, path string) bool {
	if c == nil {
		return false
	}
	fn := c.repoPathIgnored.Load()
	if fn == nil {
		return false
	}
	path = strings.TrimSpace(path)
	if path == "" {
		return false
	}
	return (*fn)(repo, path)
}

// AllRepoPathsIgnored reports whether paths is non-empty and EVERY path is
// out of scope in repo. An empty list is never "all ignored": a change with
// no file evidence (or an unreadable list) must not be refused on this gate.
func (c *Client) AllRepoPathsIgnored(repo string, paths []string) bool {
	if c == nil || len(paths) == 0 {
		return false
	}
	seen := 0
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		seen++
		if !c.RepoPathIgnored(repo, p) {
			return false
		}
	}
	return seen > 0
}

// compareFilesCap is where GitHub's compare API stops listing files. A
// response at the cap may be truncated, so the all-ignored gate declines to
// judge it: refusing on a partial list could block in-scope work.
const compareFilesCap = 300

// BranchChangedPaths lists the paths base...head would change, or known
// false when the compare was truncated or failed. Callers treat false as
// "cannot judge" and do not refuse.
func (c *Client) BranchChangedPaths(ctx context.Context, repo, base, head string) (paths []string, known bool) {
	if c == nil || c.client == nil {
		return nil, false
	}
	base, head = strings.TrimSpace(base), strings.TrimSpace(head)
	if base == "" || head == "" {
		return nil, false
	}
	owner, name := c.splitRepo(strings.TrimSpace(repo))
	cmp, _, err := c.client.Repositories.CompareCommits(WithRESTCaller(ctx, "hive:branch_changed_paths"), owner, name, base, head, &gh.ListOptions{PerPage: compareFilesCap})
	if err != nil || cmp == nil {
		return nil, false
	}
	files := cmp.Files
	if len(files) >= compareFilesCap {
		return nil, false
	}
	paths = make([]string, 0, len(files))
	for _, f := range files {
		if p := strings.TrimSpace(f.GetFilename()); p != "" {
			paths = append(paths, p)
		}
	}
	return paths, true
}

// PRPathIgnoreRefusal returns a refusal reason when every path the request's
// branch changes is out of scope in the repo, and "" otherwise. It is
// deliberately all-or-nothing: a PR that also touches in-scope paths is
// allowed, because refusing it would silently change an agent's claim or
// merge eligibility for work the owner did ask for. Any inability to read
// the diff is treated as "not all ignored" and leaves the request alone.
func (c *Client) PRPathIgnoreRefusal(ctx context.Context, repo, base, head string) string {
	if c == nil {
		return ""
	}
	// The cheap predicate check keeps the compare off the default-off path:
	// when no predicate is installed there is nothing to refuse.
	if c.repoPathIgnored.Load() == nil {
		return ""
	}
	if strings.TrimSpace(base) == "" {
		owner, name := c.splitRepo(strings.TrimSpace(repo))
		resolved, err := c.DefaultBranch(ctx, owner, name)
		if err != nil {
			return ""
		}
		base = resolved
	}
	paths, known := c.BranchChangedPaths(ctx, repo, base, head)
	if !known || len(paths) == 0 || !c.AllRepoPathsIgnored(repo, paths) {
		return ""
	}
	return "every path this pull request changes is on the repo's ignore_paths list (out of scope for this hive): " + summarizePaths(paths) +
		". Work an in-scope path instead, or ask an operator to remove the pattern."
}

// summarizePaths caps a refusal message at a readable number of paths.
func summarizePaths(paths []string) string {
	const cap = 5
	if len(paths) <= cap {
		return strings.Join(paths, ", ")
	}
	return strings.Join(paths[:cap], ", ") + " (+ more)"
}
