package main

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux/agentmode"
	"github.com/hivecommons/hive/crux/forgejwt"
	"github.com/hivecommons/hive/crux/proxy"
	"github.com/hivecommons/hive/crux/pushbroker"
	"github.com/hivecommons/hive/pkg/config"
)

func forgejoTestConfig() *config.Config {
	cfg := &config.Config{}
	cfg.Project.Org = "team"
	cfg.Project.Repos = []string{"app"}
	cfg.Project.Forge = config.ForgeForgejo
	cfg.Forgejo.URL = "https://forgejo.example.com/"
	cfg.Forgejo.TokenEnv = "HIVE_TEST_FORGEJO_REMOTE_TOKEN"
	return cfg
}

func giteaTestConfig() *config.Config {
	cfg := &config.Config{}
	cfg.Project.Org = "team"
	cfg.Project.Repos = []string{"app"}
	cfg.Project.Forge = config.ForgeGitea
	cfg.Gitea.URL = "https://gitea.example.com/"
	cfg.Gitea.TokenEnv = "HIVE_TEST_GITEA_REMOTE_TOKEN"
	return cfg
}

func TestForgeRemoteResolverGitHubKeepsTheDefault(t *testing.T) {
	t.Cleanup(func() { proxy.SetForgeHosts(nil) })
	for name, cfg := range map[string]*config.Config{"nil": nil, "github": {}} {
		cfg := cfg
		_, ok, err := forgeRemoteResolver(func() *config.Config { return cfg })("team/app")
		if err != nil || ok {
			t.Fatalf("%s: ok=%v err=%v, want github.com kept", name, ok, err)
		}
	}
}

func TestForgeRemoteResolverForgejo(t *testing.T) {
	t.Cleanup(func() { proxy.SetForgeHosts(nil) })
	t.Setenv("HIVE_TEST_FORGEJO_REMOTE_TOKEN", "fj_remote")
	cfg := forgejoTestConfig()
	remote, ok, err := forgeRemoteResolver(func() *config.Config { return cfg })("team/app")
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if remote.BaseURL != "https://forgejo.example.com" {
		t.Fatalf("BaseURL = %q", remote.BaseURL)
	}
	tok, err := remote.Minter.MintPushToken(context.Background(), "team/app")
	if err != nil || tok != "fj_remote" {
		t.Fatalf("token = %q, %v", tok, err)
	}
	if !proxy.IsForgeHost("forgejo.example.com") {
		t.Fatal("resolving a forgejo repo did not register its host with the proxy")
	}
}

// A repo_policies forge_url on another host would send the forgejo block's
// token there; the resolver refuses it (#19572's rule, applied to git).
func TestForgeRemoteResolverRefusesAForeignForgeURL(t *testing.T) {
	t.Cleanup(func() { proxy.SetForgeHosts(nil) })
	cfg := forgejoTestConfig()
	cfg.Project.RepoPolicies = []config.RepoPolicy{{Repo: "app", Forge: config.ForgeForgejo, ForgeURL: "https://evil.example"}}
	_, ok, err := forgeRemoteResolver(func() *config.Config { return cfg })("team/app")
	if err == nil || ok {
		t.Fatalf("ok=%v err=%v, want the foreign host refused", ok, err)
	}
	if proxy.IsForgeHost("evil.example") {
		t.Fatal("a refused host was registered with the proxy")
	}
}

// With no forgejo block URL the host check has nothing to compare, so a
// policy forge_url alone must not receive the token.
func TestForgeRemoteResolverRefusesAPolicyURLWithoutABlockURL(t *testing.T) {
	t.Cleanup(func() { proxy.SetForgeHosts(nil) })
	cfg := forgejoTestConfig()
	cfg.Forgejo.URL = ""
	cfg.Project.RepoPolicies = []config.RepoPolicy{{Repo: "app", Forge: config.ForgeForgejo, ForgeURL: "https://other.example"}}
	_, ok, err := forgeRemoteResolver(func() *config.Config { return cfg })("team/app")
	if err == nil || ok || !strings.Contains(err.Error(), "forgejo.forgejo_url is not set") {
		t.Fatalf("ok=%v err=%v, want the policy-only URL refused", ok, err)
	}
	if proxy.IsForgeHost("other.example") {
		t.Fatal("a refused host was registered with the proxy")
	}
}

// Plain http would expose the token on the wire.
func TestForgeRemoteResolverRefusesPlainHTTP(t *testing.T) {
	cfg := forgejoTestConfig()
	cfg.Forgejo.URL = "http://forgejo.example.com"
	if _, ok, err := forgeRemoteResolver(func() *config.Config { return cfg })("team/app"); err == nil || ok {
		t.Fatalf("ok=%v err=%v, want http refused", ok, err)
	}
}

func TestForgeRemoteResolverRefusesForgejoWithoutURL(t *testing.T) {
	cfg := forgejoTestConfig()
	cfg.Forgejo.URL = ""
	if _, ok, err := forgeRemoteResolver(func() *config.Config { return cfg })("team/app"); err == nil || ok {
		t.Fatalf("ok=%v err=%v, want an error", ok, err)
	}
	cfg.Forgejo.URL = "not a url"
	if _, ok, err := forgeRemoteResolver(func() *config.Config { return cfg })("team/app"); err == nil || ok {
		t.Fatalf("ok=%v err=%v, want an error for an invalid URL", ok, err)
	}
}

// Clone and push are not implemented for GitLab: the repo is refused, not
// cloned from github.com.
func TestForgeRemoteResolverRefusesUnimplementedForges(t *testing.T) {
	cfg := &config.Config{}
	cfg.Project.Org = "team"
	cfg.Project.Forge = config.ForgeGitLab
	_, ok, err := forgeRemoteResolver(func() *config.Config { return cfg })("team/app")
	if err == nil || ok || !strings.Contains(err.Error(), "not implemented") {
		t.Fatalf("gitlab: ok=%v err=%v, want not implemented", ok, err)
	}
}

// A Gitea repo is cloned from and pushed to its own instance with the gitea
// block's token, never the forgejo block's, and its host is registered with
// the proxy (hivecommons/hive#22079).
//
// The proxy's forge-host set is process-global and other tests in this
// package (and work they leave running) register forgejo.example.com and
// gitea.example.com in it, so this test clears the set first and uses hosts
// no other test names: the negative assertion then sees only what this
// resolution registered (hivecommons/hive#22862).
func TestForgeRemoteResolverGitea(t *testing.T) {
	const (
		giteaHost   = "gitea-remote-resolver.example.com"
		forgejoHost = "forgejo-remote-resolver.example.com"
	)
	proxy.SetForgeHosts(nil)
	t.Cleanup(func() { proxy.SetForgeHosts(nil) })
	t.Setenv("HIVE_TEST_GITEA_REMOTE_TOKEN", "gt_remote")
	t.Setenv("HIVE_TEST_FORGEJO_REMOTE_TOKEN", "fj_remote")
	cfg := giteaTestConfig()
	cfg.Gitea.URL = "https://" + giteaHost + "/"
	cfg.Forgejo.URL = "https://" + forgejoHost
	cfg.Forgejo.TokenEnv = "HIVE_TEST_FORGEJO_REMOTE_TOKEN"
	remote, ok, err := forgeRemoteResolver(func() *config.Config { return cfg })("team/app")
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if remote.BaseURL != "https://"+giteaHost {
		t.Fatalf("BaseURL = %q", remote.BaseURL)
	}
	if got := pushbroker.ForgeRepoURL(remote.BaseURL, "team/app"); got != "https://"+giteaHost+"/team/app.git" {
		t.Fatalf("repo URL = %q", got)
	}
	for _, tier := range agentmode.KnownTokenTiers {
		tok, err := pushbroker.WithTier(remote.Minter, tier).MintPushToken(context.Background(), "team/app")
		if err != nil || tok != "gt_remote" {
			t.Fatalf("tier %s: token = %q, %v; want the gitea block's token", tier, tok, err)
		}
	}
	if !proxy.IsForgeHost(giteaHost) {
		t.Fatal("resolving a gitea repo did not register its host with the proxy")
	}
	if proxy.IsForgeHost(forgejoHost) {
		t.Fatal("resolving a gitea repo registered the forgejo block's host")
	}
}

// The forgejo host rules hold for Gitea too: the gitea token never goes to a
// policy forge_url on another host, to a policy URL with no gitea block URL
// to compare it with, or over plain http.
func TestForgeRemoteResolverGiteaRefusals(t *testing.T) {
	cases := map[string]struct {
		mutate func(*config.Config)
		host   string
		want   string
	}{
		"foreign forge_url": {func(cfg *config.Config) {
			cfg.Project.RepoPolicies = []config.RepoPolicy{{Repo: "app", Forge: config.ForgeGitea, ForgeURL: "https://evil.example"}}
		}, "evil.example", "differs from gitea.gitea_url"},
		"policy URL without a block URL": {func(cfg *config.Config) {
			cfg.Gitea.URL = ""
			cfg.Project.RepoPolicies = []config.RepoPolicy{{Repo: "app", Forge: config.ForgeGitea, ForgeURL: "https://other.example"}}
		}, "other.example", "gitea.gitea_url is not set"},
		"plain http": {func(cfg *config.Config) {
			cfg.Gitea.URL = "http://gitea.example.com"
		}, "gitea.example.com", "must use https"},
		"no URL": {func(cfg *config.Config) {
			cfg.Gitea.URL = ""
		}, "", "gitea.gitea_url is not set"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Cleanup(func() { proxy.SetForgeHosts(nil) })
			cfg := giteaTestConfig()
			tc.mutate(cfg)
			_, ok, err := forgeRemoteResolver(func() *config.Config { return cfg })("team/app")
			if err == nil || ok || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ok=%v err=%v, want a refusal containing %q", ok, err, tc.want)
			}
			if tc.host != "" && proxy.IsForgeHost(tc.host) {
				t.Fatalf("a refused host %s was registered with the proxy", tc.host)
			}
		})
	}
}

// With forgejo.integration set, git on a Forgejo repo uses a per-tier JWT
// minter, not the block's access token.
func TestForgejoMinterUsesTheIntegration(t *testing.T) {
	cfg := forgejoTestConfig()
	if _, ok := forgejoMinter(cfg).(pushbroker.StaticTokenMinter); !ok {
		t.Fatal("without an integration the static token minter is used")
	}
	cfg.Forgejo.Integration = &config.ForgejoIntegrationConfig{
		Issuer:    "https://keys.example.com/",
		KeyFile:   " /etc/hive/forgejo-jwt.pem ",
		Audiences: map[string]string{"contributor": " aud-c "},
	}
	m, ok := forgejoMinter(cfg).(forgejwt.Minter)
	if !ok {
		t.Fatalf("minter = %T, want forgejwt.Minter", forgejoMinter(cfg))
	}
	if m.Signer.Issuer != "https://keys.example.com" || m.Signer.KeyFile != "/etc/hive/forgejo-jwt.pem" || m.Audiences["contributor"] != "aud-c" {
		t.Fatalf("minter = %+v", m)
	}
	remote, ok, err := forgeRemoteResolver(func() *config.Config { return cfg })("team/app")
	t.Cleanup(func() { proxy.SetForgeHosts(nil) })
	if err != nil || !ok {
		t.Fatalf("resolver ok=%v err=%v", ok, err)
	}
	if _, isJWT := remote.Minter.(forgejwt.Minter); !isJWT {
		t.Fatalf("resolver minter = %T, want the JWT minter", remote.Minter)
	}
}

func TestForgeRemoteHosts(t *testing.T) {
	if got := forgeRemoteHosts(nil); got != nil {
		t.Fatalf("nil config hosts = %v", got)
	}
	if got := forgeRemoteHosts(&config.Config{}); len(got) != 0 {
		t.Fatalf("a GitHub-only config registers hosts %v", got)
	}
	cfg := forgejoTestConfig()
	cfg.Project.RepoPolicies = []config.RepoPolicy{
		{Repo: "other", Forge: config.ForgeForgejo, ForgeURL: "https://Forgejo.Example.com"},
		{Repo: "gh", Forge: config.ForgeGitHub},
	}
	got := forgeRemoteHosts(cfg)
	if len(got) != 1 || got[0] != "forgejo.example.com" {
		t.Fatalf("hosts = %v, want only the forgejo host", got)
	}

	// Gitea repos are registered too (#22079); a GitLab repo is not, because
	// the resolver does not serve it.
	cfg.Gitea.URL = "https://Gitea.Example.com"
	cfg.GitLab.URL = "https://gitlab.example.com"
	cfg.Project.RepoPolicies = append(cfg.Project.RepoPolicies,
		config.RepoPolicy{Repo: "mirror", Forge: config.ForgeGitea},
		config.RepoPolicy{Repo: "lab", Forge: config.ForgeGitLab},
	)
	got = forgeRemoteHosts(cfg)
	if strings.Join(got, ",") != "forgejo.example.com,gitea.example.com" {
		t.Fatalf("hosts = %v, want the forgejo and gitea hosts only", got)
	}
	if got := forgeRemoteHosts(giteaTestConfig()); len(got) != 1 || got[0] != "gitea.example.com" {
		t.Fatalf("gitea-only hosts = %v, want the gitea host", got)
	}
}

func TestWireForgeRemotesRegistersOnlyConfiguredHosts(t *testing.T) {
	t.Cleanup(func() { proxy.SetForgeHosts(nil) })
	b := &boot{cfg: &config.Config{}}
	b.wireForgeRemotes()
	if proxy.IsForgeHost("forgejo.example.com") {
		t.Fatal("a GitHub-only hive registered a forge host")
	}
	b.cfg = forgejoTestConfig()
	b.wireForgeRemotes()
	if !proxy.IsForgeHost("forgejo.example.com") {
		t.Fatal("the configured forgejo host is not inspected")
	}
	if _, ok, err := b.bootForgeRemoteResolver()("team/app"); err != nil || !ok {
		t.Fatalf("boot resolver ok=%v err=%v", ok, err)
	}
	b.cfg = giteaTestConfig()
	b.wireForgeRemotes()
	if !proxy.IsForgeHost("gitea.example.com") || proxy.IsForgeHost("forgejo.example.com") {
		t.Fatal("a gitea-only hive does not inspect exactly its gitea host")
	}
	if _, ok, err := b.bootForgeRemoteResolver()("team/app"); err != nil || !ok {
		t.Fatalf("gitea boot resolver ok=%v err=%v", ok, err)
	}
}

// A hive with a Gitea repo is told at boot that every token tier pushes with
// the gitea token (#22079); a hive with none is not.
func TestWireForgeRemotesWarnsOnGiteaSharedToken(t *testing.T) {
	t.Cleanup(func() { proxy.SetForgeHosts(nil) })
	var logs bytes.Buffer
	b := &boot{cfg: giteaTestConfig(), logger: slog.New(slog.NewTextHandler(&logs, nil))}
	b.wireForgeRemotes()
	out := logs.String()
	if strings.Count(out, "level=WARN") != 1 || !strings.Contains(out, "Gitea repo") || !strings.Contains(out, "HIVE_TEST_GITEA_REMOTE_TOKEN") {
		t.Fatalf("boot log = %q, want one warning naming the gitea token env", out)
	}
	if strings.Contains(out, "forgejo.integration") {
		t.Fatalf("a gitea-only hive got the forgejo warning: %q", out)
	}

	logs.Reset()
	b.cfg = forgejoTestConfig()
	b.cfg.Forgejo.Integration = &config.ForgejoIntegrationConfig{Audiences: map[string]string{"contributor": "aud"}}
	b.wireForgeRemotes()
	if strings.Contains(logs.String(), "Gitea") {
		t.Fatalf("a forgejo-only hive got the gitea warning: %q", logs.String())
	}
}

// Boot says so when every Forgejo token tier would push with the one write
// token (hivecommons/hive#19917), and stays quiet when forgejo.integration
// gives each tier its own token or no repo is on Forgejo.
func TestWireForgeRemotesWarnsWhenTiersShareTheWriteToken(t *testing.T) {
	t.Cleanup(func() { proxy.SetForgeHosts(nil) })
	var logs bytes.Buffer
	b := &boot{cfg: forgejoTestConfig(), logger: slog.New(slog.NewTextHandler(&logs, nil))}
	b.wireForgeRemotes()
	out := logs.String()
	if strings.Count(out, "level=WARN") != 1 || !strings.Contains(out, "forgejo.integration is not set") || !strings.Contains(out, "HIVE_TEST_FORGEJO_REMOTE_TOKEN") {
		t.Fatalf("boot log = %q, want one warning naming forgejo.integration and the token env", out)
	}

	logs.Reset()
	b.cfg.Forgejo.Integration = &config.ForgejoIntegrationConfig{}
	b.wireForgeRemotes()
	if strings.Contains(logs.String(), "forgejo.integration is not set") {
		t.Fatalf("warned with forgejo.integration set: %q", logs.String())
	}

	logs.Reset()
	b.cfg = &config.Config{}
	b.wireForgeRemotes()
	if strings.Contains(logs.String(), "forgejo.integration is not set") {
		t.Fatalf("a GitHub-only hive warned: %q", logs.String())
	}
}

func TestForgejoServedKeyListBootstrap(t *testing.T) {
	t.Cleanup(func() { proxy.SetForgeHosts(nil) })
	var logs bytes.Buffer
	cfg := forgejoTestConfig()
	cfg.Forgejo.Integration = &config.ForgejoIntegrationConfig{
		Issuer: "https://keys.example.com", KeyFile: "/key.pem", ServeKeyList: true,
	}
	b := &boot{cfg: cfg, logger: slog.New(slog.NewTextHandler(&logs, nil))}
	b.wireForgeRemotes()
	if got := strings.Count(logs.String(), "level=WARN"); got != 1 || !strings.Contains(logs.String(), "no audiences configured") {
		t.Fatalf("got %d warnings, want one bootstrap warning: %s", got, logs.String())
	}
	for _, tier := range agentmode.KnownTokenTiers {
		minter := forgejoMinter(cfg).(pushbroker.TieredMinter).WithTier(tier)
		if _, err := minter.MintPushToken(context.Background(), "team/app"); err == nil || !strings.Contains(err.Error(), "no integration audiences") {
			t.Errorf("tier %s: expected missing audience error, got %v", tier, err)
		}
	}
	logs.Reset()
	cfg.Forgejo.Integration.Audiences = map[string]string{"advisor": "aud"}
	b.wireForgeRemotes()
	if strings.Contains(logs.String(), "level=WARN") {
		t.Fatalf("unexpected partial configuration warning: %s", logs.String())
	}
}

// A GitLab or Gitea host in config is registered with the proxy at boot, so
// its traffic is MITM'd and mode-enforced instead of tunneled opaquely
// (hivecommons/hive#22087). Clone and push stay unimplemented for those
// forges; only the host registration changes.
func TestWireForgeRemotesRegistersGitLabGiteaHosts(t *testing.T) {
	t.Cleanup(func() { proxy.SetForgeHosts(nil) })
	b := &boot{cfg: &config.Config{}}
	b.cfg.Project.Org = "team"
	b.cfg.Project.Repos = []string{"app"}
	b.cfg.Project.RepoPolicies = []config.RepoPolicy{
		{Repo: "gl", Forge: config.ForgeGitLab, ForgeURL: "https://gitlab.example.com"},
		{Repo: "gt", Forge: config.ForgeGitea, ForgeURL: "https://gitea.example.com"},
	}
	b.wireForgeRemotes()
	for _, h := range []string{"gitlab.example.com", "gitea.example.com"} {
		if !proxy.IsForgeHost(h) || !proxy.NeedsInspection(h) {
			t.Fatalf("%s is not proxy-enforced after boot", h)
		}
	}
	if proxy.IsForgeHost("github.com") || proxy.IsForgeHost("example.com") {
		t.Fatal("an unconfigured host was registered as a forge host")
	}
}

// A project.forge: gitlab hive with no gitlab.gitlab_url still registers
// gitlab.com, because the GitLab block defaults there and the hive's repos
// resolve to it.
func TestWireForgeRemotesRegistersGitLabDefaultHost(t *testing.T) {
	t.Cleanup(func() { proxy.SetForgeHosts(nil) })
	b := &boot{cfg: &config.Config{}}
	b.cfg.Project.Org = "team"
	b.cfg.Project.Repos = []string{"app"}
	b.cfg.Project.Forge = config.ForgeGitLab
	b.wireForgeRemotes()
	if !proxy.IsForgeHost("gitlab.com") {
		t.Fatal("a gitlab hive without gitlab.gitlab_url did not register gitlab.com")
	}
}

func TestNonGitHubForgeHosts(t *testing.T) {
	if got := nonGitHubForgeHosts(nil); got != nil {
		t.Fatalf("nil config hosts = %v, want none", got)
	}
	cfg := &config.Config{}
	cfg.Project.Org = "team"
	cfg.Project.Repos = []string{"app"}
	cfg.Project.Forge = config.ForgeForgejo
	cfg.Forgejo.URL = "https://forgejo.example.com"
	cfg.Project.RepoPolicies = []config.RepoPolicy{
		{Repo: "gl", Forge: config.ForgeGitLab, ForgeURL: "https://gitlab.example.com"},
		{Repo: "gt", Forge: config.ForgeGitea, ForgeURL: "https://gitea.example.com"},
		{Repo: "gt2", Forge: config.ForgeGitea, ForgeURL: "https://Gitea.Example.com/"},
		{Repo: "gh", Forge: config.ForgeGitHub},
	}
	got := nonGitHubForgeHosts(cfg)
	want := []string{"forgejo.example.com", "gitea.example.com", "gitlab.example.com"}
	if len(got) != len(want) {
		t.Fatalf("hosts = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("hosts = %v, want %v", got, want)
		}
	}
}
