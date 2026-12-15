package config

import (
	"strings"
	"testing"
)

// TestForgejoTokenTransportFailsAtLoad pins the config half of
// GHSA-h442-p836-5vh3: a gitea/forgejo instance URL that would send the block's
// long-lived access token over plain http to a non-loopback host must fail at
// load, not on the first REST call, so `hive validate` no longer says OK.
func TestForgejoTokenTransportFailsAtLoad(t *testing.T) {
	cases := []struct {
		name          string
		set           func(c *Config)
		tokenEnv      string
		tokenValue    string
		wantErrSubstr string
	}{
		{
			name: "forgejo http remote with a token fails",
			set: func(c *Config) {
				c.Project.Forge = ForgeForgejo
				c.Forgejo.URL = "http://forgejo.example.com:3000"
			},
			tokenEnv:      DefaultForgejoTokenEnv,
			tokenValue:    "fj-token",
			wantErrSubstr: "forgejo.forgejo_url refuses to send FORGEJO_TOKEN over plain http to forgejo.example.com:3000",
		},
		{
			name: "forgejo http remote without a token is unchanged",
			set: func(c *Config) {
				c.Project.Forge = ForgeForgejo
				c.Forgejo.URL = "http://forgejo.example.com:3000"
			},
		},
		{
			name: "forgejo http loopback with a token is allowed",
			set: func(c *Config) {
				c.Project.Forge = ForgeForgejo
				c.Forgejo.URL = "http://127.0.0.1:3000"
			},
			tokenEnv:   DefaultForgejoTokenEnv,
			tokenValue: "fj-token",
		},
		{
			name: "forgejo https remote with a token is allowed",
			set: func(c *Config) {
				c.Project.Forge = ForgeForgejo
				c.Forgejo.URL = "https://forgejo.example.com"
			},
			tokenEnv:   DefaultForgejoTokenEnv,
			tokenValue: "fj-token",
		},
		{
			name: "gitea http remote with a token fails",
			set: func(c *Config) {
				c.Project.Forge = ForgeGitea
				c.Gitea.URL = "http://gitea.example.com"
			},
			tokenEnv:      DefaultGiteaTokenEnv,
			tokenValue:    "gt-token",
			wantErrSubstr: "gitea.gitea_url refuses to send GITEA_TOKEN over plain http to gitea.example.com",
		},
		{
			name: "a policy forge_url over http fails even when the block is https",
			set: func(c *Config) {
				c.Project.Forge = ForgeForgejo
				c.Forgejo.URL = "https://forgejo.example.com:3000"
				c.Project.RepoPolicies = []RepoPolicy{{Repo: "widgets", ForgeURL: "http://forgejo.example.com:3000"}}
			},
			tokenEnv:      DefaultForgejoTokenEnv,
			tokenValue:    "fj-token",
			wantErrSubstr: "project.repo_policies[0].forge_url refuses to send FORGEJO_TOKEN over plain http to forgejo.example.com:3000",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.tokenEnv != "" {
				t.Setenv(tc.tokenEnv, tc.tokenValue)
			}
			c := &Config{
				Project: ProjectConfig{Org: "acme"},
				AgentRuntimeConfig: AgentRuntimeConfig{
					Agents: map[string]AgentConfig{"scanner": {Backend: "claude"}},
				},
			}
			tc.set(c)
			err := c.validate()
			if tc.wantErrSubstr == "" {
				if err != nil {
					t.Fatalf("validate() = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErrSubstr) {
				t.Fatalf("validate() = %v, want an error containing %q", err, tc.wantErrSubstr)
			}
		})
	}
}
