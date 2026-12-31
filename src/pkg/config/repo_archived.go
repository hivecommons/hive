package config

import (
	"strings"
	"time"
)

// An archived repository is read-only on GitHub, so work handed out on it can
// never land. The hive treats one as paused for as long as GitHub reports it
// archived. Unlike an operator pause this is observed state, not a decision:
// it is held in memory only, never written to paused_repos, and re-read from
// GitHub each eval cycle, so unarchiving the repo resumes it.
const (
	// ArchivedPauseBy is the By recorded on a pause that comes from the
	// repository being archived.
	ArchivedPauseBy = "hive"
	// ArchivedPauseReason is the Reason recorded on that pause.
	ArchivedPauseReason = "repository is archived on GitHub; it resumes by itself when unarchived"
)

// SetRepoArchived records whether repo is archived and reports whether that
// changed. repo may be given bare or org-qualified.
func (c *Config) SetRepoArchived(repo string, archived bool) bool {
	if c == nil {
		return false
	}
	key := repoPauseKey(c.Project.Org, repo)
	if key == "" {
		return false
	}
	repoPauseMu.Lock()
	defer repoPauseMu.Unlock()
	if _, was := c.archivedRepos[key]; was == archived {
		return false
	}
	// Copy on write: shallow copies of Config (OfferView) share the map.
	next := make(map[string]time.Time, len(c.archivedRepos)+1)
	for k, at := range c.archivedRepos {
		next[k] = at
	}
	if archived {
		next[key] = time.Now().UTC()
	} else {
		delete(next, key)
	}
	c.archivedRepos = next
	return true
}

// PruneArchivedRepos forgets archived repos that are no longer in
// project.repos, which nothing would ever check again.
func (c *Config) PruneArchivedRepos() {
	if c == nil {
		return
	}
	repoPauseMu.Lock()
	defer repoPauseMu.Unlock()
	if len(c.archivedRepos) == 0 {
		return
	}
	next := make(map[string]time.Time, len(c.archivedRepos))
	for _, repo := range c.Project.Repos {
		key := repoPauseKey(c.Project.Org, repo)
		if at, archived := c.archivedRepos[key]; archived {
			next[key] = at
		}
	}
	c.archivedRepos = next
}

// IsRepoArchived reports whether repo was last seen archived.
func (c *Config) IsRepoArchived(repo string) bool {
	if c == nil {
		return false
	}
	key := repoPauseKey(c.Project.Org, repo)
	repoPauseMu.RLock()
	defer repoPauseMu.RUnlock()
	_, archived := c.archivedRepos[key]
	return archived
}

// OperatorRepoPauseFor returns the paused_repos entry covering repo, ignoring
// the pause an archived repository gets. Use it when the question is what the
// operator has asked for, not whether the repo is quiet.
func (c *Config) OperatorRepoPauseFor(repo string) (RepoPause, bool) {
	if c == nil {
		return RepoPause{}, false
	}
	key := repoPauseKey(c.Project.Org, repo)
	if key == "" {
		return RepoPause{}, false
	}
	repoPauseMu.RLock()
	defer repoPauseMu.RUnlock()
	return c.operatorRepoPauseLocked(key)
}

// operatorRepoPauseLocked requires repoPauseMu to be held.
func (c *Config) operatorRepoPauseLocked(key string) (RepoPause, bool) {
	for _, rp := range c.Project.PausedRepos {
		if repoPauseKey(c.Project.Org, rp.Repo) == key {
			return rp, true
		}
	}
	return RepoPause{}, false
}

// archivedUnpausedReposLocked returns the archived entries of project.repos
// that have no operator pause, as project.repos spells them. It requires
// repoPauseMu to be held.
func (c *Config) archivedUnpausedReposLocked() []string {
	if len(c.archivedRepos) == 0 {
		return nil
	}
	var out []string
	for _, repo := range c.Project.Repos {
		key := repoPauseKey(c.Project.Org, repo)
		if _, archived := c.archivedRepos[key]; !archived {
			continue
		}
		if _, paused := c.operatorRepoPauseLocked(key); paused {
			continue
		}
		out = append(out, strings.TrimSpace(repo))
	}
	return out
}
