package config

import "fmt"

// UsesGitea reports whether any repo of the hive resolves to Gitea:
// project.forge is gitea, or a repo_policies entry moves a repo there.
func (c *Config) UsesGitea() bool {
	return c.usesForgeKind(ForgeGitea)
}

// GiteaSharedWriteTokenWarning is the operator warning for a hive with a
// repo on Gitea (hivecommons/hive#22079), or "" when it has none.
//
// Git on a Gitea repo uses the gitea block's access token for every token
// tier (cmd/hive giteaMinter returns a pushbroker.StaticTokenMinter, and
// WithTier leaves it unchanged). That token needs write access for the hive
// to work, so the read-only tiers (advisor, shared-uid-read) can push with
// it. Gitea has no counterpart to Forgejo's authorized integrations, so
// unlike ForgejoSharedWriteTokenWarning no setting clears this warning; boot
// logs it so the operator learns it from hive and not from a push that
// should have failed.
func (c *Config) GiteaSharedWriteTokenWarning() string {
	if c == nil || !c.UsesGitea() {
		return ""
	}
	return fmt.Sprintf("git on every Gitea repo uses %s for every token tier, the read-only tiers (advisor, shared-uid-read) included: those agents' clones can push with a write token. Gitea has no per-tier short-lived credential, so limit that token to the hive's repositories (docs/forge-app-setup.md, \"Gitea git credentials\").",
		forgeTokenDescription(c.Gitea.Credentials()))
}
