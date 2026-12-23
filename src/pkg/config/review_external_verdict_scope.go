package config

import (
	"strings"
)

// Scope patterns for external review verdict grants.
//
// A grant's repos list may name repositories exactly (owner/name), by owner
// (owner/*), or by the set the hive itself manages (@managed), and a
// single-tenant hive may admit every repository it is asked about (*). The
// grant model is unchanged: a login still needs its own grant with the
// reviewer role, and only how that grant's repos are matched is wider. This
// keeps review delivery working when the hive starts covering another
// repository, instead of refusing a completed review at delivery because the
// new owner/name was never enumerated on the grant.
const (
	// ExternalVerdictScopeManagedRepos admits every repository this hive
	// manages: project.repos qualified with project.org. It is resolved at
	// request time, so adding a repository to the hive extends verdict
	// delivery and removing one revokes it, with no grant edit.
	ExternalVerdictScopeManagedRepos = "@managed"
	// ExternalVerdictScopeAllRepos admits every repository. It is intended
	// only for a single-tenant hive that reviews on behalf of nobody else;
	// a shared hive should use owner/* or @managed instead.
	ExternalVerdictScopeAllRepos = "*"
	// externalVerdictScopeOwnerWildcard is the second segment of owner/*.
	externalVerdictScopeOwnerWildcard = "*"
)

// ManagedRepos returns the repositories this hive manages as owner/repo,
// qualifying a bare project.repos entry with project.org. Entries that cannot
// be qualified are left out. It is the set an @managed grant resolves against
// and the same set the board lists for the hive, so a repository the hive
// serves is exactly a repository an @managed verdict grant covers.
func (c *Config) ManagedRepos() []string {
	if c == nil {
		return nil
	}
	var out []string
	for _, r := range c.Project.Repos {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		if !strings.Contains(r, "/") {
			org := strings.TrimSpace(c.Project.Org)
			if org == "" {
				continue
			}
			r = org + "/" + r
		}
		out = append(out, r)
	}
	return out
}

// ExternalVerdictRepoPatternValid reports whether pattern is an accepted grant
// repo scope: owner/name, owner/*, @managed, or *. It is the single shape rule
// shared by the config loader (ExternalVerdictsConfig.Validate) and the
// dashboard's PUT validator, so the two can never disagree about what a grant
// may name.
func ExternalVerdictRepoPatternValid(pattern string) bool {
	p := normalizeExternalVerdictRepo(pattern)
	if p == "" {
		return false
	}
	if p == ExternalVerdictScopeAllRepos || p == ExternalVerdictScopeManagedRepos {
		return true
	}
	if strings.ContainsAny(p, " \t\r\n") {
		return false
	}
	owner, name, ok := strings.Cut(p, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return false
	}
	// A wildcard or sentinel belongs in the position it means: "owner/*" for
	// an owner, "@managed" or "*" alone. Anywhere else it is a typo, not a
	// pattern, so it is refused rather than matching something surprising.
	if strings.ContainsAny(owner, "*@") {
		return false
	}
	if name == externalVerdictScopeOwnerWildcard {
		return true
	}
	return !strings.ContainsAny(name, "*@")
}

// externalVerdictOwnerWildcard returns the owner of an owner/* pattern.
func externalVerdictOwnerWildcard(pattern string) (string, bool) {
	owner, name, ok := strings.Cut(normalizeExternalVerdictRepo(pattern), "/")
	if !ok || owner == "" || name != externalVerdictScopeOwnerWildcard {
		return "", false
	}
	return owner, true
}

// externalVerdictRepoOwner returns the owner segment of an owner/name repo.
// A value with no slash has no owner: without this, a bare name equal to an
// owner would look like a repository under that owner and an owner/* scope
// would admit it.
func externalVerdictRepoOwner(repo string) string {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" {
		return ""
	}
	return owner
}

// ExternalVerdictRepoScope resolves repo against one grant's repo patterns and
// returns the pattern that admitted it. The resolution order is exact match,
// then owner/*, then @managed, then *: the most specific pattern wins, so a
// refusal message can name what was consulted. managedRepos is the set an
// @managed pattern resolves against (Config.ManagedRepos); an empty set admits
// nothing. Matching is case-insensitive on the repository, and a malformed
// pattern (which Validate refuses) simply never matches.
func ExternalVerdictRepoScope(patterns []string, repo string, managedRepos []string) (string, bool) {
	repo = normalizeExternalVerdictRepo(repo)
	if repo == "" {
		return "", false
	}
	for _, pattern := range patterns {
		if normalizeExternalVerdictRepo(pattern) == repo {
			return pattern, true
		}
	}
	owner := externalVerdictRepoOwner(repo)
	for _, pattern := range patterns {
		if patternOwner, ok := externalVerdictOwnerWildcard(pattern); ok && patternOwner == owner {
			return pattern, true
		}
	}
	for _, pattern := range patterns {
		if normalizeExternalVerdictRepo(pattern) != ExternalVerdictScopeManagedRepos {
			continue
		}
		if externalVerdictRepoInList(managedRepos, repo) {
			return pattern, true
		}
	}
	for _, pattern := range patterns {
		if normalizeExternalVerdictRepo(pattern) == ExternalVerdictScopeAllRepos {
			return pattern, true
		}
	}
	return "", false
}

// externalVerdictGrantCarries reports whether a grant's repos carry pattern.
func externalVerdictGrantCarries(repos []string, pattern string) bool {
	for _, repo := range repos {
		if normalizeExternalVerdictRepo(repo) == pattern {
			return true
		}
	}
	return false
}
