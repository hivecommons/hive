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
func (s *Server) githubAppPackRequirements(ctx context.Context, pack config.ACMMPack) ([]config.PackRequirement, []string) {
	cfg := s.deps.Config
	if cfg == nil {
		return nil, nil
	}
	var repos []string
	for _, repo := range cfg.Project.Repos {
		if cfg.ForgeKindForRepo(repo) == config.ForgeGitHub {
			repos = append(repos, repo)
		}
	}
	if len(repos) == 0 {
		return nil, nil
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
		return nil, nil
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
	// The installation whose settings page every GitHub App row links to:
	// the probe's id when it resolved, else the configured one (the probe
	// failing on a stale or suspended installation is exactly when the
	// operator needs that page).
	installationID := int64(0)
	if info != nil {
		installationID = info.InstallationID
	} else if s.deps.GHAppAuth != nil {
		installationID = s.deps.GHAppAuth.InstallationID()
	}
	var unmet []config.PackRequirement
	add := func(reason, linkOwner string) {
		unmet = append(unmet, config.PackRequirement{
			ID:       config.PackRequirementGitHubAppPermissions,
			Reason:   reason,
			Settings: "GitHub → Settings → GitHub Apps → installation permissions",
			URL:      s.appInstallationSettingsURL(installationID, linkOwner),
		})
	}
	for _, repo := range repos {
		if s.deps.GHAppAuth == nil {
			continue
		}
		owner := cfg.Project.Org
		if parts := strings.SplitN(repo, "/", 2); len(parts) == 2 {
			owner = parts[0]
		}
		// The link targets the installation's own account when the probe
		// resolved it (that is whose settings page shows this installation),
		// else the repo's owner.
		linkOwner := owner
		if info != nil && info.Account != "" {
			linkOwner = info.Account
		}
		if err != nil || info == nil {
			// Name the cause: a stale or removed installation id, a suspended
			// installation or a JWT failure each read differently, and "check
			// the App installation" alone hid which one happened (#21216).
			cause := "no installation resolved"
			if err != nil {
				cause = err.Error()
			}
			add(fmt.Sprintf("%s: could not read the GitHub App installation's permissions (%s); open the installation's settings page to review or re-accept its permissions, then try again.", repo, cause), linkOwner)
			continue
		}
		if info.Account == "" && owner != "" {
			add(fmt.Sprintf("%s: cannot check permissions: the GitHub App installation owner could not be determined.", repo), linkOwner)
			continue
		}
		if info.Account != "" && owner != "" && !strings.EqualFold(info.Account, owner) {
			add(fmt.Sprintf("%s: cannot check permissions: the GitHub App installation belongs to %s, not %s.", repo, info.Account, owner), linkOwner)
			continue
		}
		for _, name := range names {
			if !info.Granted(name, required[name]) {
				add(fmt.Sprintf("%s: the App lacks `%s: %s`; grant it in the GitHub App permissions and approve the installation update.", repo, name, required[name]), linkOwner)
			}
		}
	}
	return unmet, tierLimits
}

// appInstallationSettingsURL builds the forge page where an operator reviews
// this hive's GitHub App installation and accepts its permission changes —
// the click target the preflight's GitHub App rows used to describe only in
// prose (#21216). GHE-aware through the configured API URL. Empty when there
// is not enough information to build a link that works, because a wrong link
// is worse than none.
func (s *Server) appInstallationSettingsURL(installationID int64, owner string) string {
	if s.deps == nil || s.deps.Config == nil || installationID == 0 || strings.TrimSpace(owner) == "" {
		return ""
	}
	return (ghpkg.AppAuthDiagnosis{
		ExpectedAccount: owner,
		InstallationID:  installationID,
		APIURL:          s.deps.Config.GitHub.ResolvedAPIURL(),
	}).InstallationSettingsURL()
}
