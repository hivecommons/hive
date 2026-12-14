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
			Settings: "GitHub → Settings → Developer settings → GitHub Apps → your App → Permissions & events, then the installation page → Review request",
			URL:      s.appInstallationSettingsURL(installationID, linkOwner, info),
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
				add(fmt.Sprintf("%s: the App lacks `%s: %s`; %s", repo, name, required[name], missingPermissionSteps(s.appPermissionsURL(linkOwner, info), s.appInstallationSettingsURL(installationID, linkOwner, info))), linkOwner)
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
func (s *Server) appInstallationSettingsURL(installationID int64, owner string, info *ghpkg.InstallationInfo) string {
	if s.deps == nil || s.deps.Config == nil || installationID == 0 || strings.TrimSpace(owner) == "" {
		return ""
	}
	return s.appDiagnosis(installationID, owner, info).InstallationSettingsURL()
}

// appPermissionsURL is the App's own Permissions & events page: step one of
// adding a permission, before the installation has anything to accept. It
// resolves the App OWNER from GET /app (cached) rather than assuming the
// installation's account also owns the App — that assumption 404s whenever the
// App lives under a different org. When the App cannot be resolved it returns
// no link rather than a guessed one.
func (s *Server) appPermissionsURL(_ string, _ *ghpkg.InstallationInfo) string {
	if s.deps == nil || s.deps.Config == nil {
		return ""
	}
	appOwner, appSlug, appOwnerType := "", "", ""
	if s.deps.GHAppAuth != nil {
		if id, err := appIdentityProbe(context.Background(), s.deps.GHAppAuth); err == nil {
			appOwner, appSlug, appOwnerType = id.Owner, id.Slug, id.OwnerType
		}
	}
	if appOwner == "" || appSlug == "" {
		return ""
	}
	return ghpkg.AppAuthDiagnosis{
		AppOwner:     appOwner,
		AppOwnerType: appOwnerType,
		AppSlug:      appSlug,
		APIURL:       s.deps.Config.GitHub.ResolvedAPIURL(),
	}.AppPermissionsURL()
}

func (s *Server) appDiagnosis(installationID int64, owner string, info *ghpkg.InstallationInfo) ghpkg.AppAuthDiagnosis {
	d := ghpkg.AppAuthDiagnosis{
		ExpectedAccount: owner,
		InstallationID:  installationID,
		APIURL:          s.deps.Config.GitHub.ResolvedAPIURL(),
	}
	if info != nil {
		d.AccountType = info.AccountType
		d.AppSlug = info.AppSlug
	}
	return d
}

// missingPermissionSteps spells out the two clicks a new permission needs, in
// order, with a link for each when known.
func missingPermissionSteps(appURL, installURL string) string {
	step1 := "first the App owner adds it under the App's Permissions & events page (Settings → Developer settings → GitHub Apps → your App)"
	if appURL != "" {
		step1 += " at " + appURL
	}
	step2 := "then the installation owner accepts the request on the installation page (Review request → Accept new permissions)"
	if installURL != "" {
		step2 += " at " + installURL
	}
	return "grant it in two steps: " + step1 + "; " + step2 + "."
}
