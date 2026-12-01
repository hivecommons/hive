package dashboard

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/hivecommons/hive/crux/agentmode"
	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// githubAppPackRequirements compares the actual installation grant with the
// permissions the target pack's token tiers request. Non-GitHub repos never
// need an App installation.
func (s *Server) githubAppPackRequirements(ctx context.Context, pack config.ACMMPack) []config.PackRequirement {
	cfg := s.deps.Config
	if cfg == nil {
		return nil
	}
	var repos []string
	for _, repo := range cfg.Project.Repos {
		if cfg.ForgeKindForRepo(repo) == config.ForgeGitHub {
			repos = append(repos, repo)
		}
	}
	if len(repos) == 0 {
		return nil
	}

	required := map[string]string{}
	var tierLimits []string
	for _, agent := range pack.Agents {
		mode, _ := agentmode.ParseAgentMode(agent.Mode)
		tier := agentmode.TokenTierForRole(mode, agent.Role)
		perms := ghpkg.TierPermissions(tier)
		for name, level := range perms {
			if required[name] == "" || level == "write" || level == "admin" {
				required[name] = level
			}
		}
		// The CI lane maintains workflows, while the scanner can discover
		// workflow fixes it must hand off when its token cannot push them.
		// Advisory scanners only report findings, so they need no such warning.
		if (agent.Role == "ci-maintainer" && mode.CanPush() || agent.Role == "scanner" && mode.CanCreateIssues()) && perms["workflows"] != "write" {
			tierLimits = append(tierLimits, fmt.Sprintf("the %s agent's %s tier does not carry `workflows: write`; the trusted tier does, so hand workflow changes to a trusted agent", agent.Name, tier))
		}
	}
	if len(required) == 0 {
		return nil
	}
	var info *ghpkg.InstallationInfo
	var err error
	if s.deps.GHAppAuth != nil {
		info, err = installationPermissionProbe(ctx, s.deps.GHAppAuth)
	}
	names := make([]string, 0, len(required))
	for name := range required {
		names = append(names, name)
	}
	sort.Strings(names)
	var unmet []config.PackRequirement
	add := func(reason string) {
		unmet = append(unmet, config.PackRequirement{ID: config.PackRequirementGitHubAppPermissions, Reason: reason, Settings: "GitHub → Settings → GitHub Apps → installation permissions"})
	}
	for _, repo := range repos {
		for _, limit := range tierLimits {
			add(fmt.Sprintf("%s: %s.", repo, limit))
		}
		if s.deps.GHAppAuth == nil {
			continue
		}
		if err != nil || info == nil {
			add(fmt.Sprintf("%s: could not read the GitHub App installation's permissions; check the App installation and try again.", repo))
			continue
		}
		owner := cfg.Project.Org
		if parts := strings.SplitN(repo, "/", 2); len(parts) == 2 {
			owner = parts[0]
		}
		if info.Account == "" && owner != "" {
			add(fmt.Sprintf("%s: cannot check permissions: the GitHub App installation owner could not be determined.", repo))
			continue
		}
		if info.Account != "" && owner != "" && !strings.EqualFold(info.Account, owner) {
			add(fmt.Sprintf("%s: cannot check permissions: the GitHub App installation belongs to %s, not %s.", repo, info.Account, owner))
			continue
		}
		for _, name := range names {
			if !info.Granted(name, required[name]) {
				add(fmt.Sprintf("%s: the App lacks `%s: %s`; grant it in the GitHub App permissions and approve the installation update.", repo, name, required[name]))
			}
		}
	}
	return unmet
}
