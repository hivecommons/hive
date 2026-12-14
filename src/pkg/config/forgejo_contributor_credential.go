package config

import (
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// ValidateForgejoContributorRepo checks the operator-controlled scope and
// transport inputs shared by every Forgejo contributor task credential for
// repo, whoever the contributor is: the repository is on Forgejo, its forge
// URL is a root HTTPS URL, the forge token stays on the configured host, and
// forgejo.integration and forgejo.login are valid for contributor credentials.
// The contributor hub runs it before every mint, and `hive forge
// contributor-identity` before every check, so both refuse the same inputs.
func (c *Config) ValidateForgejoContributorRepo(repo string) error {
	if c == nil || c.Forgejo.Integration == nil {
		return fmt.Errorf("Forgejo contributor integration is not configured")
	}
	if c.ForgeKindForRepo(repo) != ForgeForgejo {
		return fmt.Errorf("repository %q is not configured for Forgejo", repo)
	}
	for _, raw := range []string{c.Forgejo.URL, c.ForgeURLForRepo(repo)} {
		u, err := url.Parse(raw)
		port := 0
		if err == nil && u.Port() != "" {
			port, _ = strconv.Atoi(u.Port())
		}
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
			u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.EscapedPath() != "" && u.EscapedPath() != "/") ||
			port == 443 {
			return fmt.Errorf("Forgejo task credentials require a root HTTPS forge URL without an explicit default port")
		}
	}
	if err := c.CheckForgeTokenHost(repo); err != nil {
		return fmt.Errorf("Forgejo task credential host: %w", err)
	}
	in := c.Forgejo.Integration
	if err := in.Validate(); err != nil {
		return fmt.Errorf("invalid Forgejo contributor integration: %w", err)
	}
	return c.Forgejo.ValidateContributorLogin()
}

// ForgejoContributorCredentialFor resolves the audience a contributor's task
// credential for repo is minted for and the Forgejo login it must act as. A
// contributor with a contributor_identities entry gets that identity's
// audience and login; a contributor without one falls back to the shared
// contributor_audiences and contributor_login, which is the pre-#20827
// behavior and stays valid while the operator has not required
// per-contributor identity.
func (c *Config) ForgejoContributorCredentialFor(repo, contributor string) (audience, login string, err error) {
	if err := c.ValidateForgejoContributorRepo(repo); err != nil {
		return "", "", err
	}
	in := c.Forgejo.Integration
	identityLogin, identityAud, mapped, err := in.ContributorIdentityFor(repo, contributor)
	if err != nil {
		return "", "", err
	}
	if mapped {
		return identityAud, identityLogin, nil
	}
	aud := strings.TrimSpace(in.ContributorAudiences[repo])
	if aud == "" {
		return "", "", fmt.Errorf("no Forgejo contributor audience for repository %q and contributor %q has no per-contributor identity", repo, contributor)
	}
	return aud, strings.TrimSpace(in.ContributorLogin), nil
}

// ForgejoContributorProbeRepos lists the repositories a contributor
// credential for repo must not reach: the hive's other Forgejo repositories,
// the other contributor_audiences repositories and
// contributor_scope_probe_repos.
func (c *Config) ForgejoContributorProbeRepos(repo string) []string {
	if c == nil || c.Forgejo.Integration == nil {
		return nil
	}
	seen := map[string]bool{strings.ToLower(repo): true}
	// A repository on another Forgejo host answers 404 to this credential
	// whatever its scope, so it proves nothing and is not probed. Only
	// contributor_scope_probe_repos, which the operator names for this
	// instance, are taken as given.
	forgeRoot := func(r string) string {
		return strings.TrimRight(strings.ToLower(strings.TrimSpace(c.ForgeURLForRepo(r))), "/")
	}
	home := forgeRoot(repo)
	var out []string
	add := func(r string, sameHostOnly bool) {
		r = strings.TrimSpace(r)
		if r != "" && !strings.Contains(r, "/") && strings.TrimSpace(c.Project.Org) != "" {
			r = strings.TrimSpace(c.Project.Org) + "/" + r
		}
		if r == "" || !strings.Contains(r, "/") || seen[strings.ToLower(r)] {
			return
		}
		if sameHostOnly && forgeRoot(r) != home {
			return
		}
		seen[strings.ToLower(r)] = true
		out = append(out, r)
	}
	for _, r := range c.ForgejoSweepRepos() {
		add(r, true)
	}
	in := c.Forgejo.Integration
	others := make([]string, 0, len(in.ContributorAudiences))
	for r := range in.ContributorAudiences {
		others = append(others, r)
	}
	sort.Strings(others)
	for _, r := range others {
		add(r, true)
	}
	for _, r := range in.ContributorScopeProbeRepos {
		add(r, false)
	}
	return out
}
