package main

import (
	"fmt"
	"net/url"
	"sort"
	"strings"

	"github.com/hivecommons/hive/crux/agentmode"
	cruxconfig "github.com/hivecommons/hive/crux/config"
	"github.com/hivecommons/hive/crux/forgejwt"
	"github.com/hivecommons/hive/crux/proxy"
	"github.com/hivecommons/hive/crux/pushbroker"
	"github.com/hivecommons/hive/pkg/config"
)

// forgeRemoteResolver is the crux-side resolver for where a repo is cloned
// from and pushed to (hivecommons/hive#19494 item 4). cfgFn is read per call so
// a reload takes effect without a restart.
//
//   - github (and an unknown kind, which falls back to GitHub everywhere
//     else too): ok=false, so the caller keeps github.com and its GitHub App
//     minter unchanged.
//   - forgejo: the repo's forge URL and forgejoMinter (a per-tier JWT with
//     forgejo.integration, else the forgejo block's access token). The
//     token goes only to the forgejo block's host
//     (CheckForgeTokenHost, #19572), and the resolver refuses a repo whose
//     forge_url would send it elsewhere.
//   - gitea: the repo's forge URL and giteaMinter (the gitea block's access
//     token for every tier, hivecommons/hive#22079), under the same host
//     rules as forgejo. It stays its own kind: only the URL and token come
//     from the gitea block.
//   - gitlab: clone and push are NOT implemented for it yet, so the resolver
//     refuses the repo outright rather than let a kick clone github.com under
//     the same name or hand a forge token to the wrong host.
func forgeRemoteResolver(cfgFn func() *config.Config) pushbroker.ForgeRemoteResolver {
	return func(repo string) (pushbroker.ForgeRemote, bool, error) {
		cfg := cfgFn()
		if cfg == nil {
			return pushbroker.ForgeRemote{}, false, nil
		}
		switch kind := cfg.ForgeKindForRepo(repo); kind {
		case config.ForgeForgejo:
			return giteaFamilyRemote(cfg, repo, kind, cfg.Forgejo.URL, "forgejo.forgejo_url", forgejoMinter)
		case config.ForgeGitea:
			return giteaFamilyRemote(cfg, repo, kind, cfg.Gitea.URL, "gitea.gitea_url", giteaMinter)
		case config.ForgeGitLab:
			return pushbroker.ForgeRemote{}, false, fmt.Errorf("repo %s is on %s; cloning from and pushing to %s is not implemented (only github, gitea and forgejo are)", repo, kind, kind)
		default:
			return pushbroker.ForgeRemote{}, false, nil
		}
	}
}

// giteaFamilyRemote is the remote of a repo on a Gitea-family forge (gitea or
// forgejo): the repo's forge URL, with minter over the config block of kind,
// whose URL is blockURL and whose key is blockKey.
func giteaFamilyRemote(cfg *config.Config, repo, kind, blockURL, blockKey string, minter func(*config.Config) pushbroker.TokenMinter) (pushbroker.ForgeRemote, bool, error) {
	// A forge token goes only to its own block's host; see CheckForgeTokenHost.
	// That check has nothing to compare when the block names no URL, so git
	// additionally requires the block's URL: without it a repo_policies
	// forge_url alone, on any host, would receive the token.
	if strings.TrimSpace(blockURL) == "" {
		return pushbroker.ForgeRemote{}, false, fmt.Errorf("repo %s is on %s but %s is not set; git sends the %s token only to that block's host", repo, kind, blockKey, kind)
	}
	if err := cfg.CheckForgeTokenHost(repo); err != nil {
		return pushbroker.ForgeRemote{}, false, err
	}
	raw := cfg.ForgeURLForRepo(repo)
	base, err := pushbroker.NormalizeForgeBaseURL(raw)
	if err != nil || strings.TrimSpace(raw) == "" {
		return pushbroker.ForgeRemote{}, false, fmt.Errorf("repo %s is on %s but has no usable forge URL: %v", repo, kind, err)
	}
	// The agents' proxy inspects this host from now on, in case it was added
	// by a reload after boot.
	if u, err := url.Parse(base); err == nil {
		proxy.RegisterForgeHost(u.Hostname())
	}
	return pushbroker.ForgeRemote{BaseURL: base, Minter: minter(cfg)}, true, nil
}

// forgejoMinter is the minter for git on a Forgejo repo. With
// forgejo.integration set it signs a one-hour JWT per token tier for that
// tier's authorized integration (crux/forgejwt, #19576), the Forgejo
// analogue of a GitHub App installation token. Without it, every tier uses
// the forgejo block's access token, the same one the REST adapter sends.
func forgejoMinter(cfg *config.Config) pushbroker.TokenMinter {
	if in := cfg.Forgejo.Integration; in != nil {
		auds := make(map[agentmode.TokenTier]forgejwt.Audience, len(in.Audiences))
		for tier, aud := range in.Audiences {
			auds[agentmode.TokenTier(tier)] = forgejwt.Audience(strings.TrimSpace(aud))
		}
		return forgejwt.Minter{
			Signer:    forgejwt.Signer{Issuer: forgejwt.Issuer(in.IssuerOrigin()), KeyFile: strings.TrimSpace(in.KeyFile)},
			Audiences: auds,
		}
	}
	return staticForgeMinter(cfg.Forgejo.Credentials())
}

// giteaMinter is the minter for git on a Gitea repo: the gitea block's access
// token for every token tier, the same one the REST adapter sends. Gitea has
// no counterpart to Forgejo's authorized integrations, so there is no
// per-tier token to mint; boot warns about the shared token
// (config.GiteaSharedWriteTokenWarning).
func giteaMinter(cfg *config.Config) pushbroker.TokenMinter {
	return staticForgeMinter(cfg.Gitea.Credentials())
}

// staticForgeMinter mints a forge block's access token, read from its
// token_file or token_env at every mint, for every token tier.
func staticForgeMinter(creds cruxconfig.ForgeCredentials) pushbroker.TokenMinter {
	gov := creds.Governor()
	return pushbroker.StaticTokenMinter{Token: func() (string, error) {
		token, _, err := gov.Resolve()
		return token, err
	}}
}

// forgeRemoteHosts lists the hosts of every forge URL a repo of cfg that
// forgeRemoteResolver serves (Gitea or Forgejo) resolves to: the project-wide
// block when project.forge names one of them, and each repo_policies entry
// that lands on one. A GitHub-only config yields none.
func forgeRemoteHosts(cfg *config.Config) []string {
	return forgeHostsOfKinds(cfg, config.ForgeGitea, config.ForgeForgejo)
}

// nonGitHubForgeHosts lists the hosts of every forge URL a repo on a non-GitHub
// forge (GitLab, Gitea or Forgejo) of cfg resolves to. The boot registers
// these with the agents' proxy (hivecommons/hive#22087) so its mode rules and
// the per-forge hard denies apply to an agent's direct GitLab/Gitea/Forgejo
// API calls instead of the traffic passing through an opaque tunnel. A
// GitHub-only config yields none, so its proxy behaves exactly as before.
func nonGitHubForgeHosts(cfg *config.Config) []string {
	return forgeHostsOfKinds(cfg, config.ForgeGitLab, config.ForgeGitea, config.ForgeForgejo)
}

// forgeHostsOfKinds lists the hosts of every forge URL a repo of cfg resolves
// to when its kind is one of kinds: the project-wide block of that kind when
// project.forge selects it, and each repo_policies entry that lands on it.
// Duplicates are collapsed and the result is sorted. A GitLab block with no
// URL defaults to gitlab.com, so a project.forge: gitlab hive registers
// gitlab.com even without gitlab.gitlab_url.
func forgeHostsOfKinds(cfg *config.Config, kinds ...string) []string {
	if cfg == nil {
		return nil
	}
	wanted := make(map[string]bool, len(kinds))
	for _, k := range kinds {
		wanted[k] = true
	}
	repos := append([]string{""}, cfg.Project.Repos...)
	for _, rp := range cfg.Project.RepoPolicies {
		repos = append(repos, rp.Repo)
	}
	seen := map[string]bool{}
	var hosts []string
	for _, repo := range repos {
		if !wanted[cfg.ForgeKindForRepo(repo)] {
			continue
		}
		u, err := url.Parse(strings.TrimSpace(cfg.ForgeURLForRepo(repo)))
		if err != nil || u.Hostname() == "" {
			continue
		}
		h := strings.ToLower(u.Hostname())
		if !seen[h] {
			seen[h] = true
			hosts = append(hosts, h)
		}
	}
	sort.Strings(hosts)
	return hosts
}

// forgeRemoteSetter is the part of the agent runtime that takes the resolver.
// The in-process Manager implements it; a runtime that does not (the agent
// runtime sidecar) keeps every repo on github.com, as before.
type forgeRemoteSetter interface {
	SetSandboxForgeRemotes(pushbroker.ForgeRemoteResolver)
}

// bootForgeRemoteResolver is forgeRemoteResolver over the boot's live config.
func (b *boot) bootForgeRemoteResolver() pushbroker.ForgeRemoteResolver {
	return forgeRemoteResolver(func() *config.Config { return b.cfg })
}

// wireForgeRemotes points sandbox kicks at each repo's own forge, and
// registers the configured GitLab, Gitea and Forgejo hosts with the agents'
// proxy so its mode rules and the per-forge hard denies apply to them
// (hivecommons/hive#22087). The Sessions workspace clone gets the same
// resolver when it is created (userSessionRuntime).
//
// It also warns, once per boot, when Forgejo repos have no
// forgejo.integration (hivecommons/hive#19917), and when any repo is on Gitea
// (hivecommons/hive#22079): every token tier then pushes with the one write
// token.
func (b *boot) wireForgeRemotes() {
	if s, ok := b.agentMgr.(forgeRemoteSetter); ok {
		s.SetSandboxForgeRemotes(b.bootForgeRemoteResolver())
	}
	proxy.SetForgeHosts(nonGitHubForgeHosts(b.cfg))
	if w := b.cfg.ForgejoSharedWriteTokenWarning(); w != "" && b.logger != nil {
		b.logger.Warn(w, "fix", "forgejo.integration")
	}
	if w := b.cfg.GiteaSharedWriteTokenWarning(); w != "" && b.logger != nil {
		b.logger.Warn(w, "forge", config.ForgeGitea)
	}
	if in := b.cfg.Forgejo.Integration; in != nil && in.ServeKeyList && len(in.Audiences) == 0 && b.logger != nil {
		b.logger.Warn("forgejo integration has no audiences configured; clone and push will fail until audiences are added", "fix", "forgejo.integration.audiences")
	}
}
