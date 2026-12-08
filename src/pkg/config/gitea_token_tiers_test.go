package config

import (
	"strings"
	"testing"
)

// The warning (#22079) fires exactly when a repo is on Gitea, whose git uses
// the gitea block's one write token for every tier, and names where that
// token is read from.
func TestGiteaSharedWriteTokenWarning(t *testing.T) {
	var nilCfg *Config
	if w := nilCfg.GiteaSharedWriteTokenWarning(); w != "" {
		t.Errorf("nil config warns: %q", w)
	}
	gh := &Config{}
	gh.Project.Repos = []string{"app"}
	if w := gh.GiteaSharedWriteTokenWarning(); w != "" {
		t.Errorf("GitHub-only config warns: %q", w)
	}
	fj := &Config{}
	fj.Project.Forge = ForgeForgejo
	if w := fj.GiteaSharedWriteTokenWarning(); w != "" {
		t.Errorf("Forgejo-only config warns: %q", w)
	}

	cfg := &Config{}
	cfg.Project.Forge = ForgeGitea
	cfg.Gitea.TokenEnv = "MY_GT_TOKEN"
	w := cfg.GiteaSharedWriteTokenWarning()
	for _, want := range []string{"Gitea", "MY_GT_TOKEN", "every token tier", "advisor", "shared-uid-read"} {
		if !strings.Contains(w, want) {
			t.Errorf("warning %q does not name %q", w, want)
		}
	}

	def := &Config{}
	def.Project.Forge = ForgeGitea
	if w := def.GiteaSharedWriteTokenWarning(); !strings.Contains(w, DefaultGiteaTokenEnv) {
		t.Errorf("warning %q does not name the default token env %q", w, DefaultGiteaTokenEnv)
	}

	file := &Config{}
	file.Project.Forge = ForgeGitea
	file.Gitea.TokenEnv = "MY_GT_TOKEN"
	file.Gitea.TokenFile = "/secrets/gitea-token"
	if w := file.GiteaSharedWriteTokenWarning(); !strings.Contains(w, "token_file /secrets/gitea-token") || strings.Contains(w, "MY_GT_TOKEN") {
		t.Errorf("warning %q does not name token_file, which wins over token_env", w)
	}

	override := &Config{}
	override.Project.Repos = []string{"app", "mirror"}
	override.Project.RepoPolicies = []RepoPolicy{{Repo: "mirror", Forge: ForgeGitea}}
	if !override.UsesGitea() || override.GiteaSharedWriteTokenWarning() == "" {
		t.Error("a repo_policies gitea override does not warn")
	}
}
