package config

import (
	"strings"
	"testing"
)

// identitiesYAML builds a loadable hive.yaml whose github block is the given
// body (indented two spaces under `github:`), plus optional extra top-level
// YAML (for example a project.forge override).
func identitiesYAML(project, github string) string {
	if project == "" {
		project = `project:
  org: my-org
  repos:
    - repo-a
`
	}
	return project + "github:\n" + github + `agents:
  worker:
    backend: claude
    enabled: true
`
}

const authorApp = `  app_id: 123456
  installation_id: 7890123
`

// TestGitHubIdentitiesRefusals is the #20559 contract: each shape below is
// refused at load time with an error naming the offending key.
func TestGitHubIdentitiesRefusals(t *testing.T) {
	for _, tc := range []struct {
		name    string
		project string
		github  string
		wantErr string
	}{
		{
			name: "reviewer reuses the author app_id",
			github: authorApp + `  identities:
    reviewer:
      app_id: 123456
      installation_id: 7890123
`,
			wantErr: "is the author App",
		},
		{
			name: "identities on a non-GitHub forge",
			project: `project:
  org: my-org
  forge: gitlab
  repos:
    - repo-a
gitlab:
  gitlab_url: https://gitlab.example.com
`,
			github: `  identities:
    reviewer:
      app_id: 234567
      installation_id: 7890123
`,
			wantErr: "non-GitHub forge",
		},
		{
			name: "reviewer with PAT-only auth",
			github: `  token: ghp_test
  identities:
    reviewer:
      app_id: 234567
      installation_id: 7890123
`,
			wantErr: "requires the author GitHub App",
		},
		{
			name: "reviewer missing installation_id",
			github: authorApp + `  identities:
    reviewer:
      app_id: 234567
`,
			wantErr: "reviewer.installation_id is required",
		},
		{
			name: "reviewer missing app_id",
			github: authorApp + `  identities:
    reviewer:
      installation_id: 7890123
`,
			wantErr: "reviewer.app_id is required",
		},
		{
			name: "allow_approve true",
			github: authorApp + `  identities:
    reviewer:
      app_id: 234567
      installation_id: 7890123
      allow_approve: true
`,
			wantErr: "allow_approve",
		},
		{
			name: "allow_approve false is still refused",
			github: authorApp + `  identities:
    reviewer:
      app_id: 234567
      installation_id: 7890123
      allow_approve: false
`,
			wantErr: "allow_approve",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writeTempConfig(t, identitiesYAML(tc.project, tc.github))
			cfg, err := LoadWithOverrides(path, "-")
			if err == nil {
				t.Fatalf("Load() accepted the config (reviewer=%+v), want an error containing %q",
					cfg.GitHub.Identities, tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Load() error = %q, want it to contain %q", err, tc.wantErr)
			}
		})
	}
}

// TestGitHubIdentitiesReviewerRoundTrip loads a valid reviewer identity and
// checks the accessors return exactly what was configured.
func TestGitHubIdentitiesReviewerRoundTrip(t *testing.T) {
	path := writeTempConfig(t, identitiesYAML("", authorApp+`  identities:
    reviewer:
      app_id: 234567
      installation_id: 7890124
      key_file: /secrets/reviewer.pem
      app_slug: example-reviewer
`))
	cfg, err := LoadWithOverrides(path, "-")
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	got, ok := cfg.GitHub.ReviewerIdentity()
	if !ok {
		t.Fatal("ReviewerIdentity() ok = false, want true")
	}
	want := GitHubAppIdentity{
		AppID:          234567,
		InstallationID: 7890124,
		KeyFile:        "/secrets/reviewer.pem",
		AppSlug:        "example-reviewer",
	}
	if got != want {
		t.Fatalf("ReviewerIdentity() = %+v, want %+v", got, want)
	}
	if login := cfg.GitHub.ReviewerBotLogin(); login != "example-reviewer[bot]" {
		t.Fatalf("ReviewerBotLogin() = %q, want example-reviewer[bot]", login)
	}
	// The author identity is untouched by the reviewer block.
	if cfg.GitHub.AppID != 123456 || cfg.GitHub.InstallationID != 7890123 {
		t.Fatalf("author App = %d/%d, want 123456/7890123", cfg.GitHub.AppID, cfg.GitHub.InstallationID)
	}
}

// TestGitHubIdentitiesAbsent pins the default: no identities block means no
// reviewer identity and no reviewer bot login, for both App and PAT hives.
func TestGitHubIdentitiesAbsent(t *testing.T) {
	for name, github := range map[string]string{
		"author App": authorApp,
		"PAT":        "  token: ghp_test\n",
	} {
		t.Run(name, func(t *testing.T) {
			path := writeTempConfig(t, identitiesYAML("", github))
			cfg, err := LoadWithOverrides(path, "-")
			if err != nil {
				t.Fatalf("Load() error = %v", err)
			}
			if cfg.GitHub.Identities != nil {
				t.Fatalf("Identities = %+v, want nil", cfg.GitHub.Identities)
			}
			if id, ok := cfg.GitHub.ReviewerIdentity(); ok || id != (GitHubAppIdentity{}) {
				t.Fatalf("ReviewerIdentity() = %+v, %v; want zero, false", id, ok)
			}
			if login := cfg.GitHub.ReviewerBotLogin(); login != "" {
				t.Fatalf("ReviewerBotLogin() = %q, want empty", login)
			}
		})
	}
}

// TestReviewerIdentityNeedsUsableAuthorApp: an uninstalled author App leaves
// the reviewer identity unusable, even when the reviewer block is complete.
func TestReviewerIdentityNeedsUsableAuthorApp(t *testing.T) {
	g := GitHubConfig{
		AppID: 123456,
		Identities: &GitHubIdentities{Reviewer: &GitHubAppIdentity{
			AppID: 234567, InstallationID: 7890123, AppSlug: "example-reviewer",
		}},
	}
	if _, ok := g.ReviewerIdentity(); ok {
		t.Fatal("ReviewerIdentity() ok = true with no author installation, want false")
	}
	if login := g.ReviewerBotLogin(); login != "" {
		t.Fatalf("ReviewerBotLogin() = %q, want empty", login)
	}
}
