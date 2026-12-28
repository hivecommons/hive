package config

import "strings"

// ReadSurfaceConfig narrows what an agent's lane may READ from GitHub through
// the hive's proxy (hivecommons/hive#26696). It is the read counterpart of
// WriteSurfaceConfig: the policy files tell an agent to work only the items its
// kick lists, and this block lets an operator make the proxy hold it to that.
// See docs/policy-enforcement.md.
type ReadSurfaceConfig struct {
	// BlockIssueListing lists the lanes whose requests that enumerate open
	// issues are refused by the GitHub proxy, whichever client sends them
	// (gh issue list, gh api, curl). Reading one issue by number, closed
	// issues, pull requests and a search with search terms still work.
	// Default empty: no lane is restricted. A replica follows its base
	// agent; "*" covers every lane.
	BlockIssueListing []string `yaml:"block_issue_listing,omitempty" json:"block_issue_listing,omitempty"`
	// BlockPRListing lists the lanes whose requests that enumerate open pull
	// requests are refused by the GitHub proxy, whichever client sends them
	// (gh pr list, gh search prs, gh api, curl). Reading one pull request by
	// number, closed pull requests and a search with search terms still work,
	// and so does the exact open-PR lookup hive-baseline-check.sh makes.
	// Default empty: no lane is restricted. A replica follows its base
	// agent; "*" covers every lane.
	BlockPRListing []string `yaml:"block_pr_listing,omitempty" json:"block_pr_listing,omitempty"`
	// BlockUnlistedRepos lists the lanes whose reads of a repository that is
	// in neither project.repos nor project.reference_repos are refused by the
	// GitHub proxy (hivecommons/hive#27484): REST paths under
	// /repos/<owner>/<repo>, git fetch and clone, repo: qualifiers in REST
	// search, and GraphQL `repository` fields and `search` queries. To let
	// such a lane read a repository, list it under project.reference_repos.
	// Default empty: no lane is restricted. A replica follows its base
	// agent; "*" covers every lane.
	BlockUnlistedRepos []string `yaml:"block_unlisted_repos,omitempty" json:"block_unlisted_repos,omitempty"`
}

// IssueListingBlocked reports whether the named agent's lane is listed under
// read_surface.block_issue_listing. It is the single predicate the proxy asks.
// Like WriteSurfaceEnforced it is strictly opt-in per lane: a nil config, an
// unnamed agent and an unlisted lane all answer false.
func (c *Config) IssueListingBlocked(agent string) bool {
	if c == nil {
		return false
	}
	agent = strings.TrimSpace(agent)
	if agent == "" {
		return false
	}
	writeSurfaceMu.RLock()
	defer writeSurfaceMu.RUnlock()
	return c.writeSurfaceLaneListed(c.ReadSurface.BlockIssueListing, agent)
}

// PRListingBlocked reports whether the named agent's lane is listed under
// read_surface.block_pr_listing. It is the single predicate the proxy asks.
// Like IssueListingBlocked it is strictly opt-in per lane and independent of
// block_issue_listing: a nil config, an unnamed agent and an unlisted lane
// all answer false.
func (c *Config) PRListingBlocked(agent string) bool {
	if c == nil {
		return false
	}
	agent = strings.TrimSpace(agent)
	if agent == "" {
		return false
	}
	writeSurfaceMu.RLock()
	defer writeSurfaceMu.RUnlock()
	return c.writeSurfaceLaneListed(c.ReadSurface.BlockPRListing, agent)
}

// UnlistedRepoReadsBlocked reports whether the named agent's lane is listed
// under read_surface.block_unlisted_repos (#27484). Like IssueListingBlocked
// it is strictly opt-in per lane: a nil config, an unnamed agent and an
// unlisted lane all answer false.
func (c *Config) UnlistedRepoReadsBlocked(agent string) bool {
	if c == nil {
		return false
	}
	agent = strings.TrimSpace(agent)
	if agent == "" {
		return false
	}
	writeSurfaceMu.RLock()
	defer writeSurfaceMu.RUnlock()
	return c.writeSurfaceLaneListed(c.ReadSurface.BlockUnlistedRepos, agent)
}

// RepoListedForReads reports whether slug ("owner/repo", case ignored) is in
// project.repos or project.reference_repos: the repositories a lane under
// read_surface.block_unlisted_repos may still read (#27484).
func (c *Config) RepoListedForReads(slug string) bool {
	if c == nil {
		return false
	}
	if c.IsManagedRepo(slug) {
		return true
	}
	slug = strings.TrimSpace(slug)
	if slug == "" {
		return false
	}
	for _, r := range c.Project.ReferenceRepos {
		if strings.EqualFold(strings.TrimSpace(r.Repo), slug) {
			return true
		}
	}
	return false
}
