package github

// The operator's per-repo pause (hivecommons/hive#6203), moved out of
// client.go so that file stays under its .go-file-size-ratchet.txt baseline:
// the predicate the hive installs, the pause check the relays make
// themselves, and the work-scope narrowing a pause applies.

// SetRepoPausedFunc installs the operator's per-repo pause predicate (#6203).
// The hive passes config's IsRepoPaused, so a pause taken in the dashboard is
// in force on the very next sweep with nothing to re-wire; passing nil clears
// it.
func (c *Client) SetRepoPausedFunc(fn func(repo string) bool) {
	if c == nil {
		return
	}
	c.reposMu.Lock()
	defer c.reposMu.Unlock()
	c.repoPaused = fn
}

// RepoIsPaused reports whether repo is under an operator pause (#6203). repo
// may be bare or "owner/repo" — the configured predicate normalizes both.
//
// The hive-mediated PR, merge, issue and review relays MUST check this
// themselves: they fulfil agent requests with the hive's credentials, without
// traversing the agent proxy. Proxy-only enforcement would leave agents able
// to open and merge PRs, file issues, comment, claim issues and submit reviews
// on a paused repo.
func (c *Client) RepoIsPaused(repo string) bool {
	if c == nil {
		return false
	}
	c.reposMu.RLock()
	paused := c.repoPaused
	c.reposMu.RUnlock()
	return paused != nil && paused(repo)
}

// RepoPausedReason is the operator-facing explanation written into a relay
// request's result file when the target repo is paused.
func RepoPausedReason(repo string) string {
	return "repository " + repo + " is paused by the operator, so the hive is deliberately quiet on it. Resume the repo to allow agent writes again."
}

// activeRepos is getRepos() minus the operator-paused repos: the set this
// client may act on.
//
// It is deliberately NOT folded into getRepos(). getRepos() also answers
// "which repos does this hive have" for things that are not work — primaryRepo()
// reads repos[0], and filtering there would silently re-point the hive's
// primary repo at a different repository the moment an operator paused the
// first one. Work scope and identity are different questions; only the former
// is narrowed by a pause.
func (c *Client) activeRepos() []string {
	if c == nil {
		return nil
	}
	repos := c.getRepos()
	c.reposMu.RLock()
	paused := c.repoPaused
	c.reposMu.RUnlock()
	if paused == nil {
		return repos
	}
	out := make([]string, 0, len(repos))
	for _, repo := range repos {
		if paused(repo) {
			continue
		}
		out = append(out, repo)
	}
	return out
}

// ActiveRepositories is Repositories() minus the repos under an operator pause
// (#6203). It satisfies the automerge sweep's optional pause-aware transport
// capability; Repositories() stays unfiltered because it is the configured
// list, not the actionable one.
func (c *Client) ActiveRepositories() []string {
	return c.activeRepos()
}
