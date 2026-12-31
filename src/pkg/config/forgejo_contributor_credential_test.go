package config

import (
	"strings"
	"testing"
)

// contributorCredentialConfig is the smallest configuration that passes
// ValidateForgejoContributorRepo for org/one: a Forgejo hive with a
// per-contributor identity for alice, shared contributor audiences for the
// hive's repositories, and one repository (org/elsewhere) pinned to another
// Forgejo instance by a repo_policies forge_url.
func contributorCredentialConfig() *Config {
	cfg := &Config{}
	cfg.Project.Org = "org"
	cfg.Project.Forge = ForgeForgejo
	cfg.Project.Repos = []string{"org/one", "org/two"}
	cfg.Forgejo.URL = "https://forge.example"
	cfg.Forgejo.Login = "hive-bot"
	cfg.Forgejo.Integration = &ForgejoIntegrationConfig{
		Issuer:               "https://keys.example.com",
		KeyFile:              "/etc/hive/forgejo-jwt.pem",
		Audiences:            map[string]string{"contributor": "aud-contrib"},
		ContributorLogin:     "relay-bot",
		ContributorAudiences: map[string]string{"org/one": "aud-one", "org/two": "aud-two", "org/elsewhere": "aud-else"},
		ContributorIdentities: map[string]ForgejoContributorIdentityConfig{
			"alice": {Login: "alice-fj", Audiences: map[string]string{"org/one": "aud-alice"}},
		},
		ContributorScopeProbeRepos: []string{"org/canary"},
	}
	cfg.Project.RepoPolicies = []RepoPolicy{{Repo: "elsewhere", ForgeURL: "https://other.example"}}
	return cfg
}

func TestValidateForgejoContributorRepo(t *testing.T) {
	if err := contributorCredentialConfig().ValidateForgejoContributorRepo("org/one"); err != nil {
		t.Fatalf("valid Forgejo contributor repository: %v", err)
	}
	// An explicit port is allowed only when it is not the scheme default.
	ported := contributorCredentialConfig()
	ported.Forgejo.URL = "https://forge.example:8443"
	if err := ported.ValidateForgejoContributorRepo("org/one"); err != nil {
		t.Fatalf("root HTTPS URL with an explicit non-default port: %v", err)
	}

	var missing *Config
	if err := missing.ValidateForgejoContributorRepo("org/one"); err == nil {
		t.Fatal("nil config validated")
	}
	noIntegration := contributorCredentialConfig()
	noIntegration.Forgejo.Integration = nil
	if err := noIntegration.ValidateForgejoContributorRepo("org/one"); err == nil {
		t.Fatal("missing forgejo.integration validated")
	}
	onGitHub := contributorCredentialConfig()
	onGitHub.Project.Forge = ForgeGitHub
	if err := onGitHub.ValidateForgejoContributorRepo("org/one"); err == nil || !strings.Contains(err.Error(), "not configured for Forgejo") {
		t.Fatalf("GitHub repository error = %v", err)
	}
	for name, url := range map[string]string{
		"path":         "https://forge.example/forgejo",
		"http":         "http://forge.example",
		"user":         "https://token@forge.example",
		"query":        "https://forge.example?a=b",
		"default port": "https://forge.example:443",
	} {
		bad := contributorCredentialConfig()
		bad.Forgejo.URL = url
		if err := bad.ValidateForgejoContributorRepo("org/one"); err == nil || !strings.Contains(err.Error(), "root HTTPS forge URL") {
			t.Fatalf("%s URL error = %v", name, err)
		}
	}
	// A repo_policies forge_url on another host would send the forgejo
	// block's token there, so the credential is refused before minting.
	otherHost := contributorCredentialConfig()
	otherHost.Project.RepoPolicies = []RepoPolicy{{Repo: "one", ForgeURL: "https://other.example"}}
	if err := otherHost.ValidateForgejoContributorRepo("org/one"); err == nil || !strings.Contains(err.Error(), "Forgejo task credential host") {
		t.Fatalf("cross-host forge_url error = %v", err)
	}
	badIntegration := contributorCredentialConfig()
	badIntegration.Forgejo.Integration.Issuer = "http://keys.example.com"
	if err := badIntegration.ValidateForgejoContributorRepo("org/one"); err == nil || !strings.Contains(err.Error(), "invalid Forgejo contributor integration") {
		t.Fatalf("invalid integration error = %v", err)
	}
	sharedLogin := contributorCredentialConfig()
	sharedLogin.Forgejo.Integration.ContributorLogin = "hive-bot"
	if err := sharedLogin.ValidateForgejoContributorRepo("org/one"); err == nil || !strings.Contains(err.Error(), "the hive's own user") {
		t.Fatalf("contributor login equal to forgejo.login error = %v", err)
	}
}

func TestForgejoContributorCredentialFor(t *testing.T) {
	cfg := contributorCredentialConfig()
	aud, login, err := cfg.ForgejoContributorCredentialFor("org/one", "alice")
	if err != nil || aud != "aud-alice" || login != "alice-fj" {
		t.Fatalf("alice resolves to (%q, %q, %v), want her own identity", login, aud, err)
	}
	// A contributor with no per-contributor identity keeps the shared one.
	aud, login, err = cfg.ForgejoContributorCredentialFor("org/one", "bob")
	if err != nil || aud != "aud-one" || login != "relay-bot" {
		t.Fatalf("bob resolves to (%q, %q, %v), want the shared identity", login, aud, err)
	}
	// A repository with no audience and a contributor with no identity is a
	// refusal, not a fallback to another repository's audience.
	if _, _, err := cfg.ForgejoContributorCredentialFor("org/none", "bob"); err == nil || !strings.Contains(err.Error(), "no Forgejo contributor audience") {
		t.Fatalf("repository without an audience error = %v", err)
	}
	// A mapped contributor whose identity has no audience for the repository
	// is refused rather than falling back to the shared identity.
	if _, _, err := cfg.ForgejoContributorCredentialFor("org/two", "alice"); err == nil || !strings.Contains(err.Error(), "has no audience for repository") {
		t.Fatalf("mapped contributor without an audience error = %v", err)
	}
	// require_contributor_identity refuses the shared fallback outright.
	required := contributorCredentialConfig()
	required.Forgejo.Integration.RequireContributorIdentity = true
	if _, _, err := required.ForgejoContributorCredentialFor("org/one", "bob"); err == nil || !strings.Contains(err.Error(), "no Forgejo contributor identity") {
		t.Fatalf("required identity error = %v", err)
	}
	// The repository checks run first: an invalid contributor configuration
	// never reaches identity resolution.
	broken := contributorCredentialConfig()
	broken.Forgejo.URL = "https://forge.example/forgejo"
	if _, _, err := broken.ForgejoContributorCredentialFor("org/one", "alice"); err == nil || !strings.Contains(err.Error(), "root HTTPS forge URL") {
		t.Fatalf("validation error = %v", err)
	}
}

func TestForgejoContributorProbeRepos(t *testing.T) {
	var missing *Config
	if got := missing.ForgejoContributorProbeRepos("org/one"); got != nil {
		t.Fatalf("nil config probes = %v", got)
	}
	noIntegration := contributorCredentialConfig()
	noIntegration.Forgejo.Integration = nil
	if got := noIntegration.ForgejoContributorProbeRepos("org/one"); got != nil {
		t.Fatalf("missing integration probes = %v", got)
	}

	cfg := contributorCredentialConfig()
	// A bare probe-repo name is qualified with project.org and a blank one
	// is dropped: the resolver reads the block directly, before Validate
	// has rejected either shape.
	cfg.Forgejo.Integration.ContributorScopeProbeRepos = []string{"org/canary", "canary2", " "}
	got := cfg.ForgejoContributorProbeRepos("org/one")
	have := make(map[string]int, len(got))
	for _, r := range got {
		have[r]++
	}
	for _, want := range []string{"org/two", "org/canary", "org/canary2"} {
		if have[want] != 1 {
			t.Errorf("probes = %v, want %s exactly once", got, want)
		}
	}
	for _, unwanted := range []string{"org/one", "org/elsewhere"} {
		if have[unwanted] != 0 {
			t.Errorf("probes = %v, must not include %s", got, unwanted)
		}
	}
}
