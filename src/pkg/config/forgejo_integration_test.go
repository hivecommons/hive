package config

import (
	"strings"
	"testing"
)

func validIntegration() *ForgejoIntegrationConfig {
	return &ForgejoIntegrationConfig{
		Issuer:    "https://keys.example.com",
		KeyFile:   "/etc/hive/forgejo-jwt.pem",
		Audiences: map[string]string{"contributor": "aud-c", "advisor": "aud-a"},
	}
}

func TestForgejoIntegrationValidate(t *testing.T) {
	var none *ForgejoIntegrationConfig
	if err := none.Validate(); err != nil {
		t.Fatalf("nil block: %v", err)
	}
	if err := validIntegration().Validate(); err != nil {
		t.Fatalf("valid block: %v", err)
	}
	withREST := validIntegration()
	withREST.RESTAudience = "aud-rest"
	if err := withREST.Validate(); err != nil {
		t.Fatalf("rest_audience: %v", err)
	}
	withSlash := validIntegration()
	withSlash.Issuer = "https://keys.example.com/"
	if err := withSlash.Validate(); err != nil || withSlash.IssuerOrigin() != "https://keys.example.com" {
		t.Fatalf("trailing slash: %v %q", err, withSlash.IssuerOrigin())
	}
	bootstrap := validIntegration()
	bootstrap.ServeKeyList = true
	bootstrap.Audiences = nil
	if err := bootstrap.Validate(); err != nil {
		t.Fatalf("served key list without audiences: %v", err)
	}
	bootstrap.Issuer = "http://invalid"
	if err := bootstrap.Validate(); err == nil {
		t.Fatal("bootstrap must still validate the issuer")
	}
	for name, mutate := range map[string]func(*ForgejoIntegrationConfig){
		"http issuer":      func(c *ForgejoIntegrationConfig) { c.Issuer = "http://keys.example.com" },
		"issuer with path": func(c *ForgejoIntegrationConfig) { c.Issuer = "https://keys.example.com/jwt" },
		"issuer userinfo":  func(c *ForgejoIntegrationConfig) { c.Issuer = "https://u:p@keys.example.com" },
		"issuer query":     func(c *ForgejoIntegrationConfig) { c.Issuer = "https://keys.example.com?x=1" },
		"no issuer":        func(c *ForgejoIntegrationConfig) { c.Issuer = "" },
		"relative key":     func(c *ForgejoIntegrationConfig) { c.KeyFile = "key.pem" },
		"no key":           func(c *ForgejoIntegrationConfig) { c.KeyFile = "" },
		"no audiences":     func(c *ForgejoIntegrationConfig) { c.Audiences = nil },
		"unknown tier":     func(c *ForgejoIntegrationConfig) { c.Audiences["admin"] = "aud" },
		"blank audience":   func(c *ForgejoIntegrationConfig) { c.Audiences["advisor"] = " " },
		"blank rest aud":   func(c *ForgejoIntegrationConfig) { c.RESTAudience = " " },
		"rest aud = tier":  func(c *ForgejoIntegrationConfig) { c.RESTAudience = " " + c.Audiences["advisor"] + " " },
	} {
		c := validIntegration()
		mutate(c)
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "forgejo.integration") {
			t.Fatalf("%s: err = %v, want a forgejo.integration error", name, err)
		}
	}
	if got := none.IssuerOrigin(); got != "" {
		t.Fatalf("nil IssuerOrigin = %q", got)
	}
}

func TestForgejoContributorAudiencesValidate(t *testing.T) {
	valid := func() *ForgejoIntegrationConfig {
		c := validIntegration()
		c.ContributorAudiences = map[string]string{"org/repo": "repo-aud", "org/other": "other-aud"}
		c.ContributorLogin = "relay-user"
		return c
	}
	if err := valid().Validate(); err != nil {
		t.Fatal(err)
	}
	onlyContributor := valid()
	onlyContributor.Audiences = nil
	if err := onlyContributor.Validate(); err != nil {
		t.Fatalf("contributor-only integration: %v", err)
	}
	for name, mutate := range map[string]func(*ForgejoIntegrationConfig){
		"missing login":       func(c *ForgejoIntegrationConfig) { c.ContributorLogin = " " },
		"missing owner":       func(c *ForgejoIntegrationConfig) { c.ContributorAudiences["repo"] = "x" },
		"extra component":     func(c *ForgejoIntegrationConfig) { c.ContributorAudiences["org/repo/extra"] = "x" },
		"path traversal":      func(c *ForgejoIntegrationConfig) { c.ContributorAudiences["org/.."] = "x" },
		"whitespace":          func(c *ForgejoIntegrationConfig) { c.ContributorAudiences["org /repo"] = "x" },
		"empty audience":      func(c *ForgejoIntegrationConfig) { c.ContributorAudiences["org/repo"] = " " },
		"shared repositories": func(c *ForgejoIntegrationConfig) { c.ContributorAudiences["org/other"] = " repo-aud " },
		"shared tier":         func(c *ForgejoIntegrationConfig) { c.ContributorAudiences["org/repo"] = "aud-c" },
		"shared REST":         func(c *ForgejoIntegrationConfig) { c.RESTAudience = "repo-aud" },
	} {
		t.Run(name, func(t *testing.T) {
			c := valid()
			mutate(c)
			if err := c.Validate(); err == nil {
				t.Fatal("invalid contributor audience accepted")
			}
		})
	}
}

// TestForgejoContributorLoginValidate: contributor integrations need their own
// Forgejo user. Without contributor_login, or with the hive's own login, the
// config is refused at load, so contributor work never acts as the hive.
func TestForgejoContributorLoginValidate(t *testing.T) {
	c := validIntegration()
	c.ContributorAudiences = map[string]string{"org/repo": "repo-aud"}
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "contributor_login") {
		t.Fatalf("contributor audiences without contributor_login: err = %v", err)
	}
	c.ContributorLogin = "relay bot"
	if err := c.Validate(); err == nil {
		t.Fatal("contributor_login with a space accepted")
	}
	c.ContributorLogin = "relay-bot"
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	c.ContributorScopeProbeRepos = []string{"org/canary"}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"canary", "org/..", "org/repo"} {
		c.ContributorScopeProbeRepos = []string{bad}
		if err := c.Validate(); err == nil {
			t.Fatalf("contributor_scope_probe_repos %q accepted", bad)
		}
	}
	c.ContributorScopeProbeRepos = nil

	f := ForgejoConfig{Login: "Relay-Bot", Integration: c}
	if err := f.ValidateContributorLogin(); err == nil || !strings.Contains(err.Error(), "forgejo.login") {
		t.Fatalf("contributor_login equal to forgejo.login: err = %v", err)
	}
	f.Login = ""
	if err := f.ValidateContributorLogin(); err == nil || !strings.Contains(err.Error(), "forgejo.login") {
		t.Fatalf("contributor audiences without forgejo.login: err = %v", err)
	}
	f.Login = "hive-bot"
	if err := f.ValidateContributorLogin(); err != nil {
		t.Fatal(err)
	}
	cfg := &Config{}
	cfg.Forgejo = ForgejoConfig{Login: "relay-bot", Integration: c}
	if err := cfg.Forgejo.ValidateContributorLogin(); err == nil {
		t.Fatal("Config.Forgejo accepted the hive's login as contributor_login")
	}
}

func TestForgejoIntegrationPreviousKeyFiles(t *testing.T) {
	served := validIntegration()
	served.ServeKeyList = true
	served.PreviousKeyFiles = []string{" /etc/hive/forgejo-jwt.old.pem "}
	if err := served.Validate(); err != nil {
		t.Fatalf("served list with one previous key: %v", err)
	}
	if got := served.PreviousKeyPaths(); len(got) != 1 || got[0] != "/etc/hive/forgejo-jwt.old.pem" {
		t.Fatalf("PreviousKeyPaths = %q", got)
	}
	var none *ForgejoIntegrationConfig
	if got := none.PreviousKeyPaths(); got != nil {
		t.Fatalf("nil PreviousKeyPaths = %q", got)
	}
	tooMany := make([]string, MaxPreviousKeyFiles+1)
	for i := range tooMany {
		tooMany[i] = "/etc/hive/old-" + string(rune('a'+i)) + ".pem"
	}
	for name, mutate := range map[string]func(*ForgejoIntegrationConfig){
		"not served":    func(c *ForgejoIntegrationConfig) { c.ServeKeyList = false },
		"relative path": func(c *ForgejoIntegrationConfig) { c.PreviousKeyFiles = []string{"old.pem"} },
		"blank path":    func(c *ForgejoIntegrationConfig) { c.PreviousKeyFiles = []string{" "} },
		"same as key":   func(c *ForgejoIntegrationConfig) { c.PreviousKeyFiles = []string{"/etc/hive/./forgejo-jwt.pem"} },
		"repeated": func(c *ForgejoIntegrationConfig) {
			c.PreviousKeyFiles = []string{"/etc/hive/old.pem", "/etc/hive/old.pem"}
		},
		"too many": func(c *ForgejoIntegrationConfig) { c.PreviousKeyFiles = tooMany },
	} {
		c := validIntegration()
		c.ServeKeyList = true
		c.PreviousKeyFiles = []string{"/etc/hive/forgejo-jwt.old.pem"}
		mutate(c)
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "forgejo.integration.previous_key_files") {
			t.Fatalf("%s: err = %v, want a previous_key_files error", name, err)
		}
	}
	// serve_key_list alone keeps the issuer rules: a path is still refused.
	withPath := validIntegration()
	withPath.ServeKeyList = true
	withPath.Issuer = "https://hive.example.com/keys"
	if err := withPath.Validate(); err == nil || !strings.Contains(err.Error(), "forgejo.integration.issuer") {
		t.Fatalf("served list with a path issuer: err = %v", err)
	}
}
