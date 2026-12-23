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
	withQueue := validIntegration()
	withQueue.RESTAudience = "aud-rest"
	withQueue.QueueAudience = "aud-queue"
	if err := withQueue.Validate(); err != nil {
		t.Fatalf("queue_audience: %v", err)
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
		"blank queue aud":  func(c *ForgejoIntegrationConfig) { c.QueueAudience = " " },
		"queue aud = tier": func(c *ForgejoIntegrationConfig) { c.QueueAudience = " " + c.Audiences["advisor"] + " " },
		"queue aud = rest": func(c *ForgejoIntegrationConfig) {
			c.RESTAudience = "aud-rest"
			c.QueueAudience = "aud-rest"
		},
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
		"shared queue":        func(c *ForgejoIntegrationConfig) { c.QueueAudience = "repo-aud" },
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

// TestForgejoContributorIdentitiesValidate covers the per-contributor binding
// (#20827): distinct valid logins, per-repository audiences, and no audience
// shared with another integration.
func TestForgejoContributorIdentitiesValidate(t *testing.T) {
	valid := func() *ForgejoIntegrationConfig {
		c := validIntegration()
		c.ContributorLogin = "relay-bot"
		c.ContributorAudiences = map[string]string{"org/shared": "shared-aud"}
		c.ContributorIdentities = map[string]ForgejoContributorIdentityConfig{
			"alice": {Login: "alice-forgejo", Audiences: map[string]string{"org/repo": "alice-aud"}},
			"bob":   {Login: "bob-forgejo", Audiences: map[string]string{"org/repo": "bob-aud"}},
		}
		return c
	}
	if err := valid().Validate(); err != nil {
		t.Fatalf("valid per-contributor identities: %v", err)
	}
	identityOnly := valid()
	identityOnly.Audiences = nil
	identityOnly.ContributorAudiences = nil
	identityOnly.ContributorLogin = ""
	identityOnly.RequireContributorIdentity = true
	if err := identityOnly.Validate(); err != nil {
		t.Fatalf("identity-only integration: %v", err)
	}
	// A per-contributor identity whose login is the hive's own user is refused
	// when the hive's login is known.
	f := ForgejoConfig{Login: "alice-forgejo", Integration: valid()}
	if err := f.ValidateContributorLogin(); err == nil || !strings.Contains(err.Error(), "forgejo.login") {
		t.Fatalf("identity login equal to forgejo.login: err = %v", err)
	}

	for name, mutate := range map[string]func(*ForgejoIntegrationConfig){
		"blank contributor": func(c *ForgejoIntegrationConfig) {
			c.ContributorIdentities[""] = ForgejoContributorIdentityConfig{Login: "x", Audiences: map[string]string{"org/repo": "x-aud"}}
		},
		"contributor with a space": func(c *ForgejoIntegrationConfig) {
			c.ContributorIdentities["al ice"] = ForgejoContributorIdentityConfig{Login: "x", Audiences: map[string]string{"org/repo": "x-aud"}}
		},
		"duplicate contributor": func(c *ForgejoIntegrationConfig) {
			c.ContributorIdentities["ALICE"] = ForgejoContributorIdentityConfig{Login: "other", Audiences: map[string]string{"org/repo": "other-aud"}}
		},
		"missing login": func(c *ForgejoIntegrationConfig) {
			c.ContributorIdentities["alice"] = ForgejoContributorIdentityConfig{Audiences: map[string]string{"org/repo": "x-aud"}}
		},
		"login with a space": func(c *ForgejoIntegrationConfig) {
			c.ContributorIdentities["alice"] = ForgejoContributorIdentityConfig{Login: "alice forgejo", Audiences: map[string]string{"org/repo": "x-aud"}}
		},
		"login equals shared": func(c *ForgejoIntegrationConfig) {
			c.ContributorIdentities["alice"] = ForgejoContributorIdentityConfig{Login: "RELAY-BOT", Audiences: map[string]string{"org/repo": "x-aud"}}
		},
		"duplicate login": func(c *ForgejoIntegrationConfig) {
			c.ContributorIdentities["bob"] = ForgejoContributorIdentityConfig{Login: "Alice-Forgejo", Audiences: map[string]string{"org/repo": "bob-aud"}}
		},
		"invalid repo": func(c *ForgejoIntegrationConfig) {
			c.ContributorIdentities["alice"] = ForgejoContributorIdentityConfig{Login: "alice-forgejo", Audiences: map[string]string{"repo": "x-aud"}}
		},
		"empty audience": func(c *ForgejoIntegrationConfig) {
			c.ContributorIdentities["alice"] = ForgejoContributorIdentityConfig{Login: "alice-forgejo", Audiences: map[string]string{"org/repo": " "}}
		},
		"audience equals shared": func(c *ForgejoIntegrationConfig) {
			c.ContributorIdentities["alice"] = ForgejoContributorIdentityConfig{Login: "alice-forgejo", Audiences: map[string]string{"org/repo": "shared-aud"}}
		},
		"audience equals another contributor": func(c *ForgejoIntegrationConfig) {
			c.ContributorIdentities["alice"] = ForgejoContributorIdentityConfig{Login: "alice-forgejo", Audiences: map[string]string{"org/repo": "bob-aud"}}
		},
		"audience equals tier": func(c *ForgejoIntegrationConfig) {
			c.ContributorIdentities["alice"] = ForgejoContributorIdentityConfig{Login: "alice-forgejo", Audiences: map[string]string{"org/repo": "aud-c"}}
		},
		"audience equals REST": func(c *ForgejoIntegrationConfig) {
			c.RESTAudience = "alice-aud"
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := valid()
			mutate(c)
			if err := c.Validate(); err == nil {
				t.Fatal("invalid per-contributor identity accepted")
			}
		})
	}
}

// TestForgejoContributorIdentityFor covers resolution: a mapped contributor gets
// its own login and audience, an unmapped one falls back to the shared identity
// unless require_contributor_identity refuses it, and a mapped contributor
// missing the repository audience is refused.
func TestForgejoContributorIdentityFor(t *testing.T) {
	c := &ForgejoIntegrationConfig{
		ContributorLogin: "relay-bot",
		ContributorIdentities: map[string]ForgejoContributorIdentityConfig{
			"Alice": {Login: "alice-forgejo", Audiences: map[string]string{"org/repo": "alice-aud"}},
		},
	}
	login, aud, mapped, err := c.ContributorIdentityFor("org/repo", "alice")
	if err != nil || !mapped || login != "alice-forgejo" || aud != "alice-aud" {
		t.Fatalf("mapped lookup = %q %q %v %v", login, aud, mapped, err)
	}
	login, aud, mapped, err = c.ContributorIdentityFor("org/other", "nobody")
	if err != nil || mapped || login != "" || aud != "" {
		t.Fatalf("unmapped lookup = %q %q %v %v", login, aud, mapped, err)
	}
	c.RequireContributorIdentity = true
	if _, _, _, err := c.ContributorIdentityFor("org/repo", "nobody"); err == nil || !strings.Contains(err.Error(), "no Forgejo contributor identity") {
		t.Fatalf("required identity for an unmapped contributor: err = %v", err)
	}
	if _, _, _, err := c.ContributorIdentityFor("org/other", "alice"); err == nil || !strings.Contains(err.Error(), "no audience for repository") {
		t.Fatalf("mapped contributor without the repository audience: err = %v", err)
	}
	if got := c.ContributorIdentityLogins(); len(got) != 1 || got[0] != "alice-forgejo" {
		t.Fatalf("ContributorIdentityLogins = %v", got)
	}
	if !c.HasContributorAudienceForRepo("org/repo") || c.HasContributorAudienceForRepo("org/other") {
		t.Fatal("HasContributorAudienceForRepo wrong")
	}
	var none *ForgejoIntegrationConfig
	if login, aud, mapped, err := none.ContributorIdentityFor("org/repo", "alice"); login != "" || aud != "" || mapped || err != nil {
		t.Fatalf("nil config lookup = %q %q %v %v", login, aud, mapped, err)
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
