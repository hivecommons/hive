package config

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// minimalValidYAML returns the smallest YAML that passes validate().
// It uses a real token so github auth check passes.
func minimalValidYAML(org, token string) string {
	return `
project:
  org: ` + org + `
  repos:
    - repo-a
github:
  token: ` + token + `
agents:
  worker:
    backend: claude
    enabled: true
`
}

func writeTempConfig(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "hive.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("writing temp config: %v", err)
	}
	return path
}

func TestLoadAutoCompactWindowTokens(t *testing.T) {
	for _, tc := range []struct {
		name      string
		value     int
		wantError bool
	}{
		{"unset", 0, false},
		{"negative", -1, true},
		{"below minimum", 99999, true},
		{"minimum", 100000, false},
		{"above minimum", 200000, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			content := minimalValidYAML("my-org", "ghp_tok") + fmt.Sprintf("    auto_compact_window_tokens: %d\n", tc.value)
			cfg, err := Load(writeTempConfig(t, content))
			if tc.wantError {
				if err == nil || !strings.Contains(err.Error(), "auto_compact_window_tokens") {
					t.Fatalf("Load() error = %v, want auto_compact_window_tokens validation error", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load() error = %v", err)
			}
			if got := cfg.Agents["worker"].AutoCompactWindowTokens; got != tc.value {
				t.Errorf("auto_compact_window_tokens = %d, want %d", got, tc.value)
			}
		})
	}
}

func TestValidateAgentOverlayAutoCompactWindowTokens(t *testing.T) {
	cfg := validatableConfig(nil)
	for _, tc := range []struct {
		value     int
		wantError bool
	}{{0, false}, {-1, true}, {99999, true}, {100000, false}} {
		err := cfg.validateAgentOverlay("worker", AgentConfig{Backend: "claude", AutoCompactWindowTokens: tc.value})
		if (err != nil) != tc.wantError {
			t.Errorf("auto_compact_window_tokens %d: error = %v, want error %v", tc.value, err, tc.wantError)
		}
	}
}

// ---------------------------------------------------------------------------
// Load — happy path
// ---------------------------------------------------------------------------

func TestLoad_ValidConfig(t *testing.T) {
	yaml := `
project:
  org: my-org
  repos:
    - my-repo
    - other-repo
  ai_author: bot
  primary_repo: my-repo
github:
  token: ghp_test
agents:
  scanner:
    backend: claude
    model: claude-3-5-sonnet
    enabled: true
dashboard:
  port: 4000
`
	path := writeTempConfig(t, yaml)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	if cfg.Project.Org != "my-org" {
		t.Errorf("Project.Org = %q, want %q", cfg.Project.Org, "my-org")
	}
	if len(cfg.Project.Repos) != 2 {
		t.Errorf("len(Project.Repos) = %d, want 2", len(cfg.Project.Repos))
	}
	if cfg.GitHub.Token != "ghp_test" {
		t.Errorf("GitHub.Token = %q, want %q", cfg.GitHub.Token, "ghp_test")
	}
	if cfg.Dashboard.Port != 4000 {
		t.Errorf("Dashboard.Port = %d, want 4000", cfg.Dashboard.Port)
	}
	if cfg.Agents["scanner"].Backend != "claude" {
		t.Errorf("Agents[scanner].Backend = %q, want %q", cfg.Agents["scanner"].Backend, "claude")
	}
}

func TestLoad_MissingFile(t *testing.T) {
	_, err := Load("/nonexistent/path/hive.yaml")
	if err == nil {
		t.Fatal("Load() expected error for missing file, got nil")
	}
}

func TestLoad_InvalidYAML(t *testing.T) {
	path := writeTempConfig(t, ":::invalid yaml:::")
	_, err := Load(path)
	if err == nil {
		t.Fatal("Load() expected error for invalid YAML, got nil")
	}
}

func TestLoadExampleConfigDoesNotEnableCavemanMode(t *testing.T) {
	t.Setenv("HIVE_GITHUB_TOKEN", "ghp_test")
	t.Setenv("HIVE_DASHBOARD_TOKEN", "dashboard-token")

	path := filepath.Join("..", "..", "hive.yaml.example")
	cfg, err := LoadWithOverrides(path, "-")
	if err != nil {
		t.Fatalf("LoadWithOverrides(%q) error = %v", path, err)
	}

	for name, agent := range cfg.Agents {
		if agent.CavemanMode != "" {
			t.Errorf("Agents[%s].CavemanMode = %q, want empty", name, agent.CavemanMode)
		}
		if agent.JevEnabled() {
			t.Errorf("Agents[%s].JevMode = %q, want off: the example must not enable Jev", name, agent.JevMode)
		}
	}
}

// ---------------------------------------------------------------------------
// expandEnvVars
// ---------------------------------------------------------------------------

func TestExpandEnvVars_KnownVar(t *testing.T) {
	t.Setenv("MY_TOKEN", "secret123")
	got := expandEnvVars("token: ${MY_TOKEN}")
	want := "token: secret123"
	if got != want {
		t.Errorf("expandEnvVars() = %q, want %q", got, want)
	}
}

func TestExpandEnvVars_UnsetVarLeftAsIs(t *testing.T) {
	// Guarantee the variable is not set.
	os.Unsetenv("DEFINITELY_NOT_SET_XYZ")
	got := expandEnvVars("token: ${DEFINITELY_NOT_SET_XYZ}")
	want := "token: ${DEFINITELY_NOT_SET_XYZ}"
	if got != want {
		t.Errorf("expandEnvVars() = %q, want %q", got, want)
	}
}

func TestExpandEnvVars_MultipleVars(t *testing.T) {
	t.Setenv("ORG", "my-org")
	t.Setenv("REPO", "my-repo")
	got := expandEnvVars("org: ${ORG}\nrepo: ${REPO}")
	want := "org: my-org\nrepo: my-repo"
	if got != want {
		t.Errorf("expandEnvVars() = %q, want %q", got, want)
	}
}

func TestExpandEnvVars_NoPlaceholders(t *testing.T) {
	input := "plain text without placeholders"
	got := expandEnvVars(input)
	if got != input {
		t.Errorf("expandEnvVars() modified input unexpectedly: %q", got)
	}
}

func TestExpandEnvVars_EmptyString(t *testing.T) {
	got := expandEnvVars("")
	if got != "" {
		t.Errorf("expandEnvVars(\"\") = %q, want empty string", got)
	}
}

// ---------------------------------------------------------------------------
// applyDefaults
// ---------------------------------------------------------------------------

func TestApplyDefaults_DashboardPort(t *testing.T) {
	path := writeTempConfig(t, minimalValidYAML("my-org", "ghp_tok"))
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Dashboard.Port != defaultDashboardPort {
		t.Errorf("Dashboard.Port = %d, want %d", cfg.Dashboard.Port, defaultDashboardPort)
	}
}

func TestApplyDefaults_DashboardPortNotOverridden(t *testing.T) {
	yaml := minimalValidYAML("my-org", "ghp_tok") + "\ndashboard:\n  port: 9090\n"
	path := writeTempConfig(t, yaml)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Dashboard.Port != 9090 {
		t.Errorf("Dashboard.Port = %d, want 9090 (explicit value should not be overwritten)", cfg.Dashboard.Port)
	}
}

func TestApplyDefaults_EvalInterval(t *testing.T) {
	path := writeTempConfig(t, minimalValidYAML("my-org", "ghp_tok"))
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Governor.EvalIntervalS != defaultEvalIntervalS {
		t.Errorf("Governor.EvalIntervalS = %d, want %d", cfg.Governor.EvalIntervalS, defaultEvalIntervalS)
	}
}

func TestApplyDefaults_PollInterval(t *testing.T) {
	path := writeTempConfig(t, minimalValidYAML("my-org", "ghp_tok"))
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	want := time.Duration(defaultPollIntervalMins) * time.Minute
	if cfg.Policies.PollInterval != want {
		t.Errorf("Policies.PollInterval = %v, want %v", cfg.Policies.PollInterval, want)
	}
}

func TestApplyDefaults_DataDirs(t *testing.T) {
	path := writeTempConfig(t, minimalValidYAML("my-org", "ghp_tok"))
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Data.MetricsDir != "/data/metrics" {
		t.Errorf("Data.MetricsDir = %q, want %q", cfg.Data.MetricsDir, "/data/metrics")
	}
	if cfg.Data.LogsDir != "/data/logs" {
		t.Errorf("Data.LogsDir = %q, want %q", cfg.Data.LogsDir, "/data/logs")
	}
	if cfg.Data.BobSessionsDir != "/data/home/.bob" {
		t.Errorf("Data.BobSessionsDir = %q, want %q", cfg.Data.BobSessionsDir, "/data/home/.bob")
	}
	if cfg.Data.NousDir != "/data/nous" {
		t.Errorf("Data.NousDir = %q, want %q", cfg.Data.NousDir, "/data/nous")
	}
}

func TestApplyDefaults_NousDirNotOverridden(t *testing.T) {
	path := writeTempConfig(t, minimalValidYAML("my-org", "ghp_tok")+"\ndata:\n  nous_dir: /mnt/nous\n")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Data.NousDir != "/mnt/nous" {
		t.Errorf("Data.NousDir = %q, want explicit /mnt/nous", cfg.Data.NousDir)
	}
}

func TestApplyDefaults_AgentBeadsDir(t *testing.T) {
	// Agent has no beads_dir set — default should be /data/beads/<name>.
	path := writeTempConfig(t, minimalValidYAML("my-org", "ghp_tok"))
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Agents["worker"].BeadsDir != "/data/beads/worker" {
		t.Errorf("Agents[worker].BeadsDir = %q, want %q", cfg.Agents["worker"].BeadsDir, "/data/beads/worker")
	}
}

func TestApplyDefaults_AgentEnabled(t *testing.T) {
	// An agent without an explicit enabled field defaults to true.
	yaml := `
project:
  org: my-org
  repos:
    - repo-a
github:
  token: ghp_tok
agents:
  scanner:
    backend: claude
`
	path := writeTempConfig(t, yaml)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if !cfg.Agents["scanner"].Enabled {
		t.Errorf("Agents[scanner].Enabled = false, want true (applyDefaults should set it)")
	}
}

func TestApplyDefaults_AgentExplicitlyDisabled(t *testing.T) {
	// An agent with enabled: false explicitly set stays disabled.
	yaml := `
project:
  org: my-org
  repos:
    - repo-a
github:
  token: ghp_tok
agents:
  scanner:
    backend: claude
    enabled: false
`
	path := writeTempConfig(t, yaml)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Agents["scanner"].Enabled {
		t.Errorf("Agents[scanner].Enabled = true, want false (explicit enabled: false must be preserved)")
	}
}

// ---------------------------------------------------------------------------
// validate — missing required fields
// ---------------------------------------------------------------------------

func TestValidate_MissingOrg(t *testing.T) {
	// On a live hive host HIVE_REPO is set and applyBootstrapEnv backfills
	// project.org from it, so validation would pass. Clear it so the test is
	// hermetic (empty means "unset" to applyBootstrapEnv).
	t.Setenv("HIVE_REPO", "")
	yaml := `
project:
  repos:
    - repo-a
github:
  token: ghp_tok
agents:
  w:
    backend: claude
`
	path := writeTempConfig(t, yaml)
	_, err := Load(path)
	if err == nil {
		t.Fatal("Load() expected error for missing org, got nil")
	}
}

func TestValidate_EmptyRepos(t *testing.T) {
	yaml := `
project:
  org: my-org
github:
  token: ghp_tok
agents:
  w:
    backend: claude
`
	path := writeTempConfig(t, yaml)
	_, err := Load(path)
	if err != nil {
		t.Fatalf("Load() should allow empty repos (L1 inception), got: %v", err)
	}
}

func TestValidate_NoAgents(t *testing.T) {
	// On a live hive host the default agents_dir (/data/agent-configs) holds
	// real per-agent overlays, which Load merges in — so "no agents" would
	// validate fine. Point agents_dir at an empty temp dir to stay hermetic.
	yaml := fmt.Sprintf(`
project:
  org: my-org
  repos:
    - repo-a
github:
  token: ghp_tok
data:
  agents_dir: %s
`, t.TempDir())
	path := writeTempConfig(t, yaml)
	_, err := Load(path)
	if err == nil {
		t.Fatal("Load() expected error for no agents, got nil")
	}
}

func TestValidate_NoGitHubAuth(t *testing.T) {
	yaml := `
project:
  org: my-org
  repos:
    - repo-a
agents:
  w:
    backend: claude
`
	path := writeTempConfig(t, yaml)
	_, err := Load(path)
	if err == nil {
		t.Fatal("Load() expected error when neither github.token nor github.app_id is set, got nil")
	}
}

func TestValidate_GitHubAppIDAccepted(t *testing.T) {
	// app_id without token should be accepted.
	yaml := `
project:
  org: my-org
  repos:
    - repo-a
github:
  app_id: 12345
  installation_id: 67890
  key_file: /tmp/key.pem
agents:
  w:
    backend: claude
`
	path := writeTempConfig(t, yaml)
	_, err := Load(path)
	if err != nil {
		t.Errorf("Load() unexpected error with app_id auth: %v", err)
	}
}

// TestValidate_TokenRepoScope pins the load-time contract of
// hub.contribute_token_repo_scope (the per-task push-token mint-scope gate):
// every accepted mode loads, an unknown value is refused at boot and on every
// reload, and an absent key loads (it resolves to the C4 single-repo default).
func TestValidate_TokenRepoScope(t *testing.T) {
	t.Setenv("HIVE_REPO", "")
	for _, mode := range TokenRepoScopes {
		yaml := fmt.Sprintf(`
project:
  org: my-org
  repos:
    - repo-a
github:
  token: ghp_tok
agents:
  w:
    backend: claude
hub:
  contribute_token_repo_scope: %s
`, mode)
		path := writeTempConfig(t, yaml)
		if _, err := Load(path); err != nil {
			t.Errorf("mode %q: Load() unexpected error: %v", mode, err)
		}
	}
	yaml := `
project:
  org: my-org
  repos:
    - repo-a
github:
  token: ghp_tok
agents:
  w:
    backend: claude
hub:
  contribute_token_repo_scope: everything
`
	path := writeTempConfig(t, yaml)
	_, err := Load(path)
	if err == nil || !strings.Contains(err.Error(), "contribute_token_repo_scope") {
		t.Fatalf("Load() expected a contribute_token_repo_scope error for an unknown mode, got %v", err)
	}
}

// ---------------------------------------------------------------------------
// validate — invalid backend
// ---------------------------------------------------------------------------

func TestValidate_InvalidBackend(t *testing.T) {
	yaml := `
project:
  org: my-org
  repos:
    - repo-a
github:
  token: ghp_tok
agents:
  w:
    backend: openai
`
	path := writeTempConfig(t, yaml)
	_, err := Load(path)
	if err == nil {
		t.Fatal("Load() expected error for invalid backend, got nil")
	}
}

func TestValidate_ValidBackends(t *testing.T) {
	validBackends := SupportedBackends()
	for _, backend := range validBackends {
		t.Run(backend, func(t *testing.T) {
			yaml := `
project:
  org: my-org
  repos:
    - repo-a
github:
  token: ghp_tok
agents:
  w:
    backend: ` + backend + `
`
			path := writeTempConfig(t, yaml)
			_, err := Load(path)
			if err != nil {
				t.Errorf("Load() unexpected error for backend %q: %v", backend, err)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// EnabledAgents
// ---------------------------------------------------------------------------

func TestEnabledAgents_FiltersDisabled(t *testing.T) {
	// After Load(), applyDefaults sets all agents to enabled=true.
	// Test EnabledAgents() directly on a crafted Config where one is disabled.
	cfg := &Config{
		AgentRuntimeConfig: AgentRuntimeConfig{
			Agents: map[string]AgentConfig{
				"active":   {Backend: "claude", Enabled: true},
				"inactive": {Backend: "copilot", Enabled: false},
			},
		},
	}
	enabled := cfg.EnabledAgents()
	if _, ok := enabled["active"]; !ok {
		t.Error("EnabledAgents() missing 'active' agent")
	}
	if _, ok := enabled["inactive"]; ok {
		t.Error("EnabledAgents() should not include 'inactive' (disabled) agent")
	}
	if len(enabled) != 1 {
		t.Errorf("EnabledAgents() returned %d agents, want 1", len(enabled))
	}
}

func TestEnabledAgents_AllEnabled(t *testing.T) {
	cfg := &Config{
		AgentRuntimeConfig: AgentRuntimeConfig{
			Agents: map[string]AgentConfig{
				"a": {Backend: "claude", Enabled: true},
				"b": {Backend: "copilot", Enabled: true},
			},
		},
	}
	enabled := cfg.EnabledAgents()
	if len(enabled) != 2 {
		t.Errorf("EnabledAgents() returned %d agents, want 2", len(enabled))
	}
}

func TestEnabledAgents_NoneEnabled(t *testing.T) {
	cfg := &Config{
		AgentRuntimeConfig: AgentRuntimeConfig{
			Agents: map[string]AgentConfig{
				"a": {Backend: "claude", Enabled: false},
			},
		},
	}
	enabled := cfg.EnabledAgents()
	if len(enabled) != 0 {
		t.Errorf("EnabledAgents() returned %d agents, want 0", len(enabled))
	}
}

// ---------------------------------------------------------------------------
// Env var interpolation via Load()
// ---------------------------------------------------------------------------

func TestLoad_EnvVarInToken(t *testing.T) {
	t.Setenv("HIVE_GITHUB_TOKEN", "ghp_from_env")
	yaml := `
project:
  org: my-org
  repos:
    - repo-a
github:
  token: ${HIVE_GITHUB_TOKEN}
agents:
  w:
    backend: claude
`
	path := writeTempConfig(t, yaml)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.GitHub.Token != "ghp_from_env" {
		t.Errorf("GitHub.Token = %q, want %q", cfg.GitHub.Token, "ghp_from_env")
	}
}

func TestLoad_UnsetEnvVarInToken_FailsValidation(t *testing.T) {
	// The placeholder remains unexpanded → token stays "${MISSING_TOKEN}" →
	// not empty, so validate() passes. But the raw placeholder string is
	// preserved as the token value. Verify Load succeeds and token holds the
	// unexpanded placeholder (the caller's responsibility to handle).
	os.Unsetenv("MISSING_TOKEN")
	yaml := `
project:
  org: my-org
  repos:
    - repo-a
github:
  token: ${MISSING_TOKEN}
agents:
  w:
    backend: claude
`
	path := writeTempConfig(t, yaml)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.GitHub.Token != "${MISSING_TOKEN}" {
		t.Errorf("GitHub.Token = %q, want ${MISSING_TOKEN} (unexpanded)", cfg.GitHub.Token)
	}
}

func TestLoad_EnvVarInOrg(t *testing.T) {
	t.Setenv("HIVE_ORG", "env-org")
	yaml := `
project:
  org: ${HIVE_ORG}
  repos:
    - repo-a
github:
  token: ghp_tok
agents:
  w:
    backend: claude
`
	path := writeTempConfig(t, yaml)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Project.Org != "env-org" {
		t.Errorf("Project.Org = %q, want %q", cfg.Project.Org, "env-org")
	}
}

// ---------------------------------------------------------------------------
// config.env overrides
// ---------------------------------------------------------------------------

func writeConfigEnv(t *testing.T, dir, content string) string {
	t.Helper()
	path := filepath.Join(dir, "config.env")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("writing config.env: %v", err)
	}
	return path
}

func TestParseEnvFile_Basic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.env")
	content := `# Comment line
PROJECT_ORG=override-org
PROJECT_REPOS=repo-x repo-y repo-z
DASHBOARD_PORT=4000
`
	os.WriteFile(path, []byte(content), 0o600)

	env, err := ParseEnvFile(path)
	if err != nil {
		t.Fatalf("ParseEnvFile() error = %v", err)
	}
	if env["PROJECT_ORG"] != "override-org" {
		t.Errorf("PROJECT_ORG = %q, want %q", env["PROJECT_ORG"], "override-org")
	}
	if env["PROJECT_REPOS"] != "repo-x repo-y repo-z" {
		t.Errorf("PROJECT_REPOS = %q", env["PROJECT_REPOS"])
	}
	if env["DASHBOARD_PORT"] != "4000" {
		t.Errorf("DASHBOARD_PORT = %q, want %q", env["DASHBOARD_PORT"], "4000")
	}
}

func TestParseEnvFile_QuotedValues(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.env")
	content := `KEY1="double quoted"
KEY2='single quoted'
`
	os.WriteFile(path, []byte(content), 0o600)

	env, err := ParseEnvFile(path)
	if err != nil {
		t.Fatalf("ParseEnvFile() error = %v", err)
	}
	if env["KEY1"] != "double quoted" {
		t.Errorf("KEY1 = %q, want %q", env["KEY1"], "double quoted")
	}
	if env["KEY2"] != "single quoted" {
		t.Errorf("KEY2 = %q, want %q", env["KEY2"], "single quoted")
	}
}

func TestParseEnvFile_MissingFile(t *testing.T) {
	_, err := ParseEnvFile("/nonexistent/config.env")
	if err == nil {
		t.Fatal("ParseEnvFile() expected error for missing file, got nil")
	}
}

func TestLoadWithOverrides_ConfigEnvOverridesOrg(t *testing.T) {
	dir := t.TempDir()
	yamlPath := filepath.Join(dir, "hive.yaml")
	os.WriteFile(yamlPath, []byte(minimalValidYAML("yaml-org", "ghp_tok")), 0o600)

	envPath := filepath.Join(dir, "config.env")
	os.WriteFile(envPath, []byte("PROJECT_ORG=env-org\n"), 0o600)

	cfg, err := LoadWithOverrides(yamlPath, envPath)
	if err != nil {
		t.Fatalf("LoadWithOverrides() error = %v", err)
	}
	if cfg.Project.Org != "env-org" {
		t.Errorf("Project.Org = %q, want %q (config.env should override yaml)", cfg.Project.Org, "env-org")
	}
}

func TestLoadWithOverrides_ConfigEnvOverridesRepos(t *testing.T) {
	dir := t.TempDir()
	yamlPath := filepath.Join(dir, "hive.yaml")
	os.WriteFile(yamlPath, []byte(minimalValidYAML("my-org", "ghp_tok")), 0o600)

	envPath := filepath.Join(dir, "config.env")
	os.WriteFile(envPath, []byte("PROJECT_REPOS=my-org/alpha my-org/beta\n"), 0o600)

	cfg, err := LoadWithOverrides(yamlPath, envPath)
	if err != nil {
		t.Fatalf("LoadWithOverrides() error = %v", err)
	}
	if len(cfg.Project.Repos) != 2 {
		t.Fatalf("len(Project.Repos) = %d, want 2", len(cfg.Project.Repos))
	}
	// PROJECT_REPOS still overrides the YAML; the org-qualified entries are
	// normalized to bare repo names on load, because repo targets are built as
	// org + "/" + repo and "my-org/alpha" would otherwise resolve to
	// "my-org/my-org/alpha".
	want := []string{"alpha", "beta"}
	for i := range want {
		if cfg.Project.Repos[i] != want[i] {
			t.Errorf("Project.Repos[%d] = %q, want %q", i, cfg.Project.Repos[i], want[i])
		}
	}
}

// Positive control for the normalization above: config.env values that are
// already bare must survive the override path untouched.
func TestLoadWithOverrides_ConfigEnvBareReposUnchanged(t *testing.T) {
	dir := t.TempDir()
	yamlPath := filepath.Join(dir, "hive.yaml")
	os.WriteFile(yamlPath, []byte(minimalValidYAML("my-org", "ghp_tok")), 0o600)

	envPath := filepath.Join(dir, "config.env")
	os.WriteFile(envPath, []byte("PROJECT_REPOS=alpha beta\n"), 0o600)

	cfg, err := LoadWithOverrides(yamlPath, envPath)
	if err != nil {
		t.Fatalf("LoadWithOverrides() error = %v", err)
	}
	want := []string{"alpha", "beta"}
	if len(cfg.Project.Repos) != len(want) {
		t.Fatalf("Project.Repos = %v, want %v", cfg.Project.Repos, want)
	}
	for i := range want {
		if cfg.Project.Repos[i] != want[i] {
			t.Errorf("Project.Repos[%d] = %q, want %q", i, cfg.Project.Repos[i], want[i])
		}
	}
}

func TestLoadWithOverrides_DashDisabled(t *testing.T) {
	dir := t.TempDir()
	yamlPath := filepath.Join(dir, "hive.yaml")
	os.WriteFile(yamlPath, []byte(minimalValidYAML("my-org", "ghp_tok")), 0o600)

	cfg, err := LoadWithOverrides(yamlPath, "-")
	if err != nil {
		t.Fatalf("LoadWithOverrides() error = %v", err)
	}
	if cfg.Project.Org != "my-org" {
		t.Errorf("Project.Org = %q, want %q (dash should skip config.env)", cfg.Project.Org, "my-org")
	}
}

func TestLoadWithOverrides_AutoDetectConfigEnv(t *testing.T) {
	dir := t.TempDir()
	yamlPath := filepath.Join(dir, "hive.yaml")
	os.WriteFile(yamlPath, []byte(minimalValidYAML("yaml-org", "ghp_tok")), 0o600)

	writeConfigEnv(t, dir, "PROJECT_ORG=auto-detected-org\n")

	cfg, err := LoadWithOverrides(yamlPath, "")
	if err != nil {
		t.Fatalf("LoadWithOverrides() error = %v", err)
	}
	if cfg.Project.Org != "auto-detected-org" {
		t.Errorf("Project.Org = %q, want %q (auto-detected config.env)", cfg.Project.Org, "auto-detected-org")
	}
}

func TestLoadWithOverrides_DashboardPort(t *testing.T) {
	dir := t.TempDir()
	yamlPath := filepath.Join(dir, "hive.yaml")
	os.WriteFile(yamlPath, []byte(minimalValidYAML("my-org", "ghp_tok")+"\ndashboard:\n  port: 3001\n"), 0o600)

	envPath := filepath.Join(dir, "config.env")
	os.WriteFile(envPath, []byte("DASHBOARD_PORT=9090\n"), 0o600)

	cfg, err := LoadWithOverrides(yamlPath, envPath)
	if err != nil {
		t.Fatalf("LoadWithOverrides() error = %v", err)
	}
	if cfg.Dashboard.Port != 9090 {
		t.Errorf("Dashboard.Port = %d, want 9090 (config.env override)", cfg.Dashboard.Port)
	}
}

func TestAgentConfig_ClearOnKick(t *testing.T) {
	yaml := `
project:
  org: my-org
  repos:
    - repo-a
github:
  token: ghp_tok
agents:
  scanner:
    backend: claude
    clear_on_kick: true
  ci-maintainer:
    backend: claude
    clear_on_kick: false
`
	path := writeTempConfig(t, yaml)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if !cfg.Agents["scanner"].ClearOnKick {
		t.Error("scanner.ClearOnKick should be true")
	}
	if cfg.Agents["ci-maintainer"].ClearOnKick {
		t.Error("ci-maintainer.ClearOnKick should be false")
	}
}

func TestModeConfig_UnmarshalYAML(t *testing.T) {
	yamlContent := `
project:
  org: my-org
  repos:
    - repo-a
github:
  token: ghp_tok
agents:
  scanner:
    backend: claude
governor:
  modes:
    idle:
      threshold: 0
      scanner: 15m
      supervisor: pause
    busy:
      threshold: 10
      scanner: 5m
`
	path := writeTempConfig(t, yamlContent)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Governor.Modes["idle"].Threshold != 0 {
		t.Errorf("idle threshold = %d", cfg.Governor.Modes["idle"].Threshold)
	}
	if cfg.Governor.Modes["idle"].Cadences["scanner"] != "15m" {
		t.Errorf("idle scanner cadence = %q", cfg.Governor.Modes["idle"].Cadences["scanner"])
	}
	if cfg.Governor.Modes["idle"].Cadences["supervisor"] != "pause" {
		t.Errorf("idle supervisor cadence = %q", cfg.Governor.Modes["idle"].Cadences["supervisor"])
	}
	if cfg.Governor.Modes["busy"].Threshold != 10 {
		t.Errorf("busy threshold = %d", cfg.Governor.Modes["busy"].Threshold)
	}
}

func TestModeConfig_UnmarshalYAML_InvalidThreshold(t *testing.T) {
	yamlContent := `
project:
  org: my-org
  repos:
    - repo-a
github:
  token: ghp_tok
agents:
  scanner:
    backend: claude
governor:
  modes:
    idle:
      threshold: not-a-number
      scanner: 15m
`
	path := writeTempConfig(t, yamlContent)
	_, err := Load(path)
	if err == nil {
		t.Error("expected error for invalid threshold")
	}
}

func TestApplyConfigEnv_AllFields(t *testing.T) {
	yamlContent := minimalValidYAML("default-org", "ghp_tok")
	path := writeTempConfig(t, yamlContent)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	envDir := t.TempDir()
	envPath := filepath.Join(envDir, "config.env")
	envContent := `PROJECT_ORG=overridden-org
PROJECT_NAME=Overridden Project
PROJECT_REPOS=repo-x repo-y
PROJECT_AI_AUTHOR=custom-bot
PROJECT_PRIMARY_REPO=overridden-org/repo-x
DASHBOARD_PORT=9999
DASHBOARD_AUTH_TOKEN=secret123
AGENTS_ENABLED=worker
`
	os.WriteFile(envPath, []byte(envContent), 0o644)

	err = cfg.applyConfigEnv(envPath)
	if err != nil {
		t.Fatalf("applyConfigEnv() error = %v", err)
	}
	if cfg.Project.Org != "overridden-org" {
		t.Errorf("org = %q", cfg.Project.Org)
	}
	if cfg.Project.Name != "Overridden Project" {
		t.Errorf("name = %q", cfg.Project.Name)
	}
	if len(cfg.Project.Repos) != 2 {
		t.Errorf("repos = %v", cfg.Project.Repos)
	}
	if cfg.Project.AIAuthor != "custom-bot" {
		t.Errorf("ai_author = %q", cfg.Project.AIAuthor)
	}
	if cfg.Project.PrimaryRepo != "overridden-org/repo-x" {
		t.Errorf("primary_repo = %q", cfg.Project.PrimaryRepo)
	}
	if cfg.Dashboard.Port != 9999 {
		t.Errorf("port = %d", cfg.Dashboard.Port)
	}
	if cfg.Dashboard.AuthToken != "secret123" {
		t.Errorf("auth_token = %q", cfg.Dashboard.AuthToken)
	}
}

func TestApplyDefaults_AllGovernorDefaults(t *testing.T) {
	cfg := &Config{
		Project: ProjectConfig{Org: "o", Repos: []string{"r"}},
		GitHub:  GitHubConfig{Token: "t"},
		AgentRuntimeConfig: AgentRuntimeConfig{
			Agents: map[string]AgentConfig{"a": {Backend: "claude"}},
		},
	}
	cfg.applyDefaults()

	if cfg.Governor.EvalIntervalS != defaultEvalIntervalS {
		t.Errorf("eval_interval = %d", cfg.Governor.EvalIntervalS)
	}
	if cfg.Policies.PollInterval != time.Duration(defaultPollIntervalMins)*time.Minute {
		t.Errorf("poll_interval = %v", cfg.Policies.PollInterval)
	}
	if cfg.Data.MetricsDir != "/data/metrics" {
		t.Errorf("metrics_dir = %q", cfg.Data.MetricsDir)
	}
	if cfg.Data.LogsDir != "/data/logs" {
		t.Errorf("logs_dir = %q", cfg.Data.LogsDir)
	}
	if cfg.Data.BobSessionsDir != "/data/home/.bob" {
		t.Errorf("bob_sessions_dir = %q", cfg.Data.BobSessionsDir)
	}
	if len(cfg.Governor.Labels.Exempt) == 0 {
		t.Error("expected default exempt labels")
	}
	if cfg.Governor.Labels.AutoMerge != DefaultAutoMergeLabel {
		t.Errorf("automerge label = %q, want %q", cfg.Governor.Labels.AutoMerge, DefaultAutoMergeLabel)
	}
	if cfg.Governor.Sensing.TTLSeconds != defaultSensingTTLSeconds {
		t.Errorf("sensing_ttl = %d", cfg.Governor.Sensing.TTLSeconds)
	}
	if cfg.Governor.Sensing.PullbackSeconds != defaultSensingPullbackSeconds {
		t.Errorf("sensing_pullback = %d", cfg.Governor.Sensing.PullbackSeconds)
	}
	if cfg.Governor.Budget.PeriodDays != defaultBudgetPeriodDays {
		t.Errorf("budget_period = %d", cfg.Governor.Budget.PeriodDays)
	}
	if cfg.Governor.Budget.CriticalPct != defaultBudgetCriticalPct {
		t.Errorf("budget_critical = %d", cfg.Governor.Budget.CriticalPct)
	}
}

func TestApplyDefaults_KnowledgeDefaults(t *testing.T) {
	cfg := &Config{
		Project: ProjectConfig{Org: "o", Repos: []string{"r"}},
		GitHub:  GitHubConfig{Token: "t"},
		AgentRuntimeConfig: AgentRuntimeConfig{
			Agents: map[string]AgentConfig{"a": {Backend: "claude"}},
		},
		Knowledge: KnowledgeConfig{Enabled: true},
	}
	cfg.applyDefaults()

	if cfg.Knowledge.Engine != defaultKnowledgeEngine {
		t.Errorf("engine = %q", cfg.Knowledge.Engine)
	}
	if cfg.Knowledge.Primer.MaxFacts != defaultKnowledgeMaxFacts {
		t.Errorf("max_facts = %d", cfg.Knowledge.Primer.MaxFacts)
	}
	if cfg.Knowledge.Primer.MaxBytes != defaultKnowledgeMaxBytes {
		t.Errorf("max_bytes = %d", cfg.Knowledge.Primer.MaxBytes)
	}
	if cfg.Knowledge.Primer.MergeStrategy != "precedence" {
		t.Errorf("merge_strategy = %q", cfg.Knowledge.Primer.MergeStrategy)
	}
	if len(cfg.Knowledge.Primer.Priority) == 0 {
		t.Error("expected default priority")
	}
	// Curator schedule is deliberately NOT defaulted here. Since #5430 wired
	// the schedule to a real promotion loop, stamping "daily" onto a hive that
	// never set knowledge.curator.enabled would advertise a cadence that (a)
	// will not run, and (b) must not run — auto-promotion writes into a higher
	// knowledge layer without review. The default applies only once opted in;
	// see TestCuratorEnabledGetsScheduleDefault in curator_optin_test.go.
	if cfg.Knowledge.Curator.IsEnabled() {
		t.Error("curator must default to disabled")
	}
	if cfg.Knowledge.Curator.Schedule != "" {
		t.Errorf("schedule = %q, want empty on a hive that did not opt in", cfg.Knowledge.Curator.Schedule)
	}
	// The threshold is still defaulted unconditionally: it is a ceiling on what
	// may ever be promoted, so a value is useful even when nothing is running.
	if cfg.Knowledge.Curator.AutoPromoteThreshold != defaultPromoteThreshold {
		t.Errorf("threshold = %f", cfg.Knowledge.Curator.AutoPromoteThreshold)
	}
}

func TestDashboardExperimentLabDefaultsHidden(t *testing.T) {
	cfg := &Config{
		Project: ProjectConfig{Org: "o", Repos: []string{"r"}},
		GitHub:  GitHubConfig{Token: "t"},
		AgentRuntimeConfig: AgentRuntimeConfig{
			Agents: map[string]AgentConfig{"a": {Backend: "claude"}},
		},
	}
	cfg.applyDefaults()

	if cfg.Dashboard.ExperimentLab {
		t.Fatal("dashboard.experiment_lab defaulted on; Experiment Lab must stay hidden unless explicitly enabled")
	}
	if cfg.Dashboard.StrategyLab {
		t.Fatal("deprecated dashboard.strategy_lab alias defaulted on")
	}
}

func TestApplyDefaults_ExistingValuesNotOverridden(t *testing.T) {
	cfg := &Config{
		Project: ProjectConfig{Org: "o", Repos: []string{"r"}},
		GitHub:  GitHubConfig{Token: "t"},
		AgentRuntimeConfig: AgentRuntimeConfig{
			Agents: map[string]AgentConfig{"a": {Backend: "claude"}},
		},
		Dashboard: DashboardConfig{Port: 8080},
		Governor: GovernorConfig{
			EvalIntervalS: 600,
			Labels:        LabelsConfig{Exempt: []string{"custom-label"}, AutoMerge: "ship-it"},
			Sensing:       SensingConfig{TTLSeconds: 1800, PullbackSeconds: 1800},
		},
	}
	cfg.applyDefaults()

	if cfg.Dashboard.Port != 8080 {
		t.Errorf("port = %d, want 8080", cfg.Dashboard.Port)
	}
	if cfg.Governor.EvalIntervalS != 600 {
		t.Errorf("eval = %d, want 600", cfg.Governor.EvalIntervalS)
	}
	if len(cfg.Governor.Labels.Exempt) != 1 || cfg.Governor.Labels.Exempt[0] != "custom-label" {
		t.Errorf("exempt = %v", cfg.Governor.Labels.Exempt)
	}
	if cfg.Governor.Labels.AutoMerge != "ship-it" {
		t.Errorf("automerge label = %q, want ship-it", cfg.Governor.Labels.AutoMerge)
	}
	if cfg.Governor.Sensing.TTLSeconds != 1800 {
		t.Errorf("ttl = %d", cfg.Governor.Sensing.TTLSeconds)
	}
}

func TestApplyDefaults_ClankerLaneClaimTTLUnset(t *testing.T) {
	cfg := &Config{
		Project: ProjectConfig{Org: "o", Repos: []string{"r"}},
		GitHub:  GitHubConfig{Token: "t"},
		AgentRuntimeConfig: AgentRuntimeConfig{
			Agents: map[string]AgentConfig{"a": {Backend: "claude"}},
		},
	}
	cfg.applyDefaults()

	if cfg.Hub.ClankerLaneClaimTTLS != DefaultClankerLaneClaimTTLS {
		t.Errorf("ClankerLaneClaimTTLS = %d, want %d (default)", cfg.Hub.ClankerLaneClaimTTLS, DefaultClankerLaneClaimTTLS)
	}
}

func TestApplyDefaults_ClankerLaneClaimTTLBelowFloorRaised(t *testing.T) {
	cfg := &Config{
		Project: ProjectConfig{Org: "o", Repos: []string{"r"}},
		GitHub:  GitHubConfig{Token: "t"},
		AgentRuntimeConfig: AgentRuntimeConfig{
			Agents: map[string]AgentConfig{"a": {Backend: "claude"}},
		},
		Hub: HubConfig{ClankerLaneClaimTTLS: 5},
	}
	cfg.applyDefaults()

	if cfg.Hub.ClankerLaneClaimTTLS != MinClankerLaneClaimTTLS {
		t.Errorf("ClankerLaneClaimTTLS = %d, want %d (raised to floor, not refused)", cfg.Hub.ClankerLaneClaimTTLS, MinClankerLaneClaimTTLS)
	}
}

func TestApplyDefaults_ClankerLaneClaimTTLAboveFloorNotOverridden(t *testing.T) {
	cfg := &Config{
		Project: ProjectConfig{Org: "o", Repos: []string{"r"}},
		GitHub:  GitHubConfig{Token: "t"},
		AgentRuntimeConfig: AgentRuntimeConfig{
			Agents: map[string]AgentConfig{"a": {Backend: "claude"}},
		},
		Hub: HubConfig{ClankerLaneClaimTTLS: 120},
	}
	cfg.applyDefaults()

	if cfg.Hub.ClankerLaneClaimTTLS != 120 {
		t.Errorf("ClankerLaneClaimTTLS = %d, want 120 (explicit value above floor should not be overwritten)", cfg.Hub.ClankerLaneClaimTTLS)
	}
}

func TestSaveRoundTrip(t *testing.T) {
	content := `
project:
  org: testorg
  name: testproject
  repos:
    - repo-a
    - repo-b
agents:
  scanner:
    enabled: true
    backend: claude
    model: claude-sonnet-4-6
governor:
  eval_interval_s: 300
  modes:
    surge:
      threshold: 130
      scanner: pause
    idle:
      threshold: 0
      scanner: 5m
  health:
    healthcheck_interval: 300
    restart_cooldown: 60
github:
  app_id: 123
`
	dir := t.TempDir()
	path := filepath.Join(dir, "hive.yaml")
	os.WriteFile(path, []byte(content), 0o600)

	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}

	cfg.Project.Repos = append(cfg.Project.Repos, "repo-c")
	cfg.Governor.Modes["surge"] = ModeConfig{
		Threshold: 200,
		Cadences:  map[string]Cadence{"scanner": "pause"},
	}

	if err := cfg.Save(); err != nil {
		t.Fatalf("Save() error: %v", err)
	}

	cfg2, err := Load(path)
	if err != nil {
		t.Fatalf("reload after save: %v", err)
	}

	if len(cfg2.Project.Repos) != 3 || cfg2.Project.Repos[2] != "repo-c" {
		t.Errorf("repos = %v, want [repo-a repo-b repo-c]", cfg2.Project.Repos)
	}
	if cfg2.Governor.Modes["surge"].Threshold != 200 {
		t.Errorf("surge threshold = %d, want 200", cfg2.Governor.Modes["surge"].Threshold)
	}
	if cfg2.Governor.Modes["surge"].Cadences["scanner"] != "pause" {
		t.Errorf("surge scanner cadence = %q, want pause", cfg2.Governor.Modes["surge"].Cadences["scanner"])
	}
	if cfg2.Governor.Modes["idle"].Threshold != 0 {
		t.Errorf("idle threshold = %d, want 0", cfg2.Governor.Modes["idle"].Threshold)
	}
	if cfg2.SourcePath != path {
		t.Errorf("SourcePath = %q, want %q", cfg2.SourcePath, path)
	}
}

// ---------------------------------------------------------------------------
// Save — guard against empty/invalid config
// ---------------------------------------------------------------------------

func TestSave_BlocksEmptyOrg(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "hive.yaml")
	os.WriteFile(path, []byte("placeholder"), 0o600)

	cfg := &Config{
		SourcePath: path,
		Project:    ProjectConfig{Org: ""}, // missing org
		AgentRuntimeConfig: AgentRuntimeConfig{
			Agents: map[string]AgentConfig{"w": {Backend: "claude"}},
		},
	}
	err := cfg.Save()
	if err == nil {
		t.Fatal("Save() should have returned an error for empty project.org")
	}

	// Verify the file was NOT overwritten.
	data, _ := os.ReadFile(path)
	if string(data) != "placeholder" {
		t.Errorf("Save() overwrote file despite empty org; got %q", string(data))
	}
}

func TestSave_BlocksNoAgents(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "hive.yaml")
	os.WriteFile(path, []byte("placeholder"), 0o600)

	cfg := &Config{
		SourcePath: path,
		Project:    ProjectConfig{Org: "my-org", Repos: []string{"r"}},
		AgentRuntimeConfig: AgentRuntimeConfig{
			Agents: map[string]AgentConfig{},
		}, // no agents
	}
	err := cfg.Save()
	if err == nil {
		t.Fatal("Save() should have returned an error for empty agents")
	}

	data, _ := os.ReadFile(path)
	if string(data) != "placeholder" {
		t.Errorf("Save() overwrote file despite no agents; got %q", string(data))
	}
}

func TestSave_AllowsValidConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "hive.yaml")
	os.WriteFile(path, []byte("old"), 0o600)

	cfg := &Config{
		SourcePath: path,
		Project:    ProjectConfig{Org: "my-org", Repos: []string{"r"}},
		AgentRuntimeConfig: AgentRuntimeConfig{
			Agents: map[string]AgentConfig{"w": {Backend: "claude"}},
		},
	}
	if err := cfg.Save(); err != nil {
		t.Fatalf("Save() should succeed for valid config: %v", err)
	}

	data, _ := os.ReadFile(path)
	if string(data) == "old" {
		t.Error("Save() did not write the new config")
	}
}

func TestLoad_OTelConfig(t *testing.T) {
	yaml := minimalValidYAML("my-org", "ghp_tok") + `
otel:
  enabled: true
  endpoint: https://otel.example.com/v1/traces
  service_name: hive-dev
  insecure: true
  headers:
    authorization: Bearer ${OTEL_TOKEN}
`
	t.Setenv("OTEL_TOKEN", "test-token")
	path := writeTempConfig(t, yaml)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	got := cfg.EffectiveOTel()
	if !got.Enabled {
		t.Fatal("OTel.Enabled = false, want true")
	}
	if got.Endpoint != "https://otel.example.com/v1/traces" {
		t.Errorf("OTel.Endpoint = %q", got.Endpoint)
	}
	if got.ServiceNameOrDefault() != "hive-dev" {
		t.Errorf("service_name = %q", got.ServiceNameOrDefault())
	}
	if !got.Insecure {
		t.Error("OTel.Insecure = false, want true")
	}
	if got.Headers["authorization"] != "Bearer test-token" {
		t.Errorf("authorization header = %q", got.Headers["authorization"])
	}
}

func TestEffectiveOTel_LegacyTracingFallback(t *testing.T) {
	cfg := &Config{Tracing: OTelConfig{Enabled: true, Endpoint: "https://legacy.example.com"}}
	got := cfg.EffectiveOTel()
	if !got.Enabled || got.Endpoint != "https://legacy.example.com" {
		t.Fatalf("legacy tracing fallback = %+v", got)
	}
	if got.ServiceNameOrDefault() != DefaultOTelServiceName {
		t.Errorf("default service name = %q", got.ServiceNameOrDefault())
	}
}

// TestSelfAuthoredAutoMergeAllowed guards the bug fix: the self-authored
// auto-merge sweep must be OFF at ACMM L4 (examples/acmm/l4.md: "DO NOT merge
// pull requests — L4 is not an auto-merge level") and at L5 (l5.md: "Merge
// pull requests — no; L5 PRs remain hold-gated for human review"), and ON
// only at SelfMergeMinACMMLevel (L6, l6.md: "Merge PRs when CI passes") and
// above — matching console, which runs at L6 and must be unaffected. Both the
// auto_merge.self_authored flag AND the ACMM level must independently allow
// it.
func TestSelfAuthoredAutoMergeAllowed(t *testing.T) {
	l4, l5, l6, l7 := 4, 5, 6, 7
	cases := []struct {
		name  string
		cfg   AutoMergeConfig
		level *int
		want  bool
	}{
		{"nil acmm level fails closed even with flag on", AutoMergeConfig{SelfAuthored: boolPtr(true)}, nil, false},
		{"nil acmm level fails closed with default flag", AutoMergeConfig{}, nil, false},
		{"L4 hive (ks/hive bug repro) stays disabled despite default-on flag", AutoMergeConfig{}, &l4, false},
		{"L4 hive stays disabled with explicit flag on", AutoMergeConfig{SelfAuthored: boolPtr(true)}, &l4, false},
		{"L5 hive stays disabled: L5 is hold-gated, not auto-merge", AutoMergeConfig{}, &l5, false},
		{"L6 hive (console) is enabled by default", AutoMergeConfig{}, &l6, true},
		{"L6 hive with flag explicitly off stays disabled", AutoMergeConfig{SelfAuthored: boolPtr(false)}, &l6, false},
		{"L7 (above minimum) stays enabled", AutoMergeConfig{}, &l7, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.cfg.SelfAuthoredAutoMergeAllowed(tc.level); got != tc.want {
				t.Errorf("SelfAuthoredAutoMergeAllowed(%v) = %v, want %v", tc.level, got, tc.want)
			}
		})
	}
}

// TestQueueOnApproveAndUnholdAllowed pins hivecommons/hive#13629: the opt-in
// is per repo, default off, and applies at ACMM L5 only. It never touches the
// self-merge floor.
func TestQueueOnApproveAndUnholdAllowed(t *testing.T) {
	l4, l5, l6 := 4, 5, 6
	optedIn := AutoMergeConfig{QueueOnApproveAndUnhold: []string{" Acme/Widget ", "gadget"}}
	cases := []struct {
		name  string
		cfg   AutoMergeConfig
		repo  string
		level *int
		want  bool
	}{
		{"default off at L5", AutoMergeConfig{}, "acme/widget", &l5, false},
		{"opted-in repo at L5", optedIn, "acme/widget", &l5, true},
		{"opted-in repo matched case-insensitively", optedIn, "ACME/widget", &l5, true},
		{"bare-name entry matches owner/repo", optedIn, "acme/gadget", &l5, true},
		{"other repo stays off", optedIn, "acme/other", &l5, false},
		{"blank repo stays off", optedIn, " ", &l5, false},
		{"nil level fails closed", optedIn, "acme/widget", nil, false},
		{"L4 stays off", optedIn, "acme/widget", &l4, false},
		{"L6 stays off: self-merge already applies there", optedIn, "acme/widget", &l6, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.cfg.QueueOnApproveAndUnholdAllowed(tc.repo, tc.level); got != tc.want {
				t.Errorf("QueueOnApproveAndUnholdAllowed(%q, %v) = %v, want %v", tc.repo, tc.level, got, tc.want)
			}
		})
	}
	if SelfMergeMinACMMLevel != 6 {
		t.Fatalf("SelfMergeMinACMMLevel = %d, want 6: #13629 must not move the self-merge floor", SelfMergeMinACMMLevel)
	}
}

func TestAutoMergeConfigRequiredCheckSet(t *testing.T) {
	cases := []struct {
		name     string
		checks   []string
		wantSet  map[string]bool
		wantKnow bool
	}{
		{"unset returns not-declared", nil, nil, false},
		{"empty slice returns not-declared", []string{}, nil, false},
		{"all-blank entries return not-declared", []string{"  ", ""}, nil, false},
		{"single entry", []string{"build-gate"}, map[string]bool{"build-gate": true}, true},
		{"multiple entries, whitespace trimmed", []string{" build-gate ", "lint"}, map[string]bool{"build-gate": true, "lint": true}, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := AutoMergeConfig{RequiredChecks: tc.checks}
			assertRequiredCheckSet(t, cfg.RequiredCheckSet, tc.wantSet, tc.wantKnow)
		})
	}
}

func TestAutoMergeConfigRequiredCheckSetForRepo(t *testing.T) {
	cfg := AutoMergeConfig{
		RequiredChecks: []string{"global-gate"},
		Repos: map[string]AutoMergeRepoConfig{
			"console":            {RequiredChecks: []string{"build-gate"}},
			"kubestellar/docs":   {RequiredChecks: []string{}},
			"owner/marketplace":  {RequiredChecks: []string{" static-validation ", "validate"}},
			"fallback-to-global": {},
		},
	}
	cases := []struct {
		name     string
		repo     string
		wantSet  map[string]bool
		wantKnow bool
	}{
		{"bare override", "console", map[string]bool{"build-gate": true}, true},
		{"owner repo matches bare key", "kubestellar/console", map[string]bool{"build-gate": true}, true},
		{"owner repo exact key", "kubestellar/docs", map[string]bool{}, true},
		{"different owner same bare repo key", "other/marketplace", map[string]bool{"static-validation": true, "validate": true}, true},
		{"repo entry without required_checks falls back", "fallback-to-global", map[string]bool{"global-gate": true}, true},
		{"unlisted repo uses global", "kubestellar/homebrew-tap", map[string]bool{"global-gate": true}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertRequiredCheckSet(t, func() (map[string]bool, bool) { return cfg.RequiredCheckSetForRepo(tc.repo) }, tc.wantSet, tc.wantKnow)
		})
	}
}

func TestAutoMergeConfigRequiredCheckSetForRepoYAML(t *testing.T) {
	var cfg struct {
		AutoMerge AutoMergeConfig `yaml:"auto_merge"`
	}
	if err := yaml.Unmarshal([]byte(`
auto_merge:
  required_checks: [global-gate]
  repos:
    console:
      required_checks: [build-gate]
    kubestellar/homebrew-tap:
      required_checks:
        - brew-ci gate
        - unit tests + drift check
`), &cfg); err != nil {
		t.Fatalf("yaml.Unmarshal: %v", err)
	}
	assertRequiredCheckSet(t, func() (map[string]bool, bool) { return cfg.AutoMerge.RequiredCheckSetForRepo("console") }, map[string]bool{"build-gate": true}, true)
	assertRequiredCheckSet(t, func() (map[string]bool, bool) {
		return cfg.AutoMerge.RequiredCheckSetForRepo("kubestellar/homebrew-tap")
	}, map[string]bool{"brew-ci gate": true, "unit tests + drift check": true}, true)
}

func TestAutoMergeConfigRequiredChecksOverrideFor(t *testing.T) {
	cfg := AutoMergeConfig{
		RequiredChecks: []string{"global-gate"},
		Repos: map[string]AutoMergeRepoConfig{
			"console":            {RequiredChecks: []string{"build-gate"}},
			"kubestellar/docs":   {RequiredChecks: []string{}},
			"fallback-to-global": {},
		},
	}
	cases := []struct {
		name   string
		repo   string
		want   []string
		wantOK bool
	}{
		{"override by bare key", "kubestellar/console", []string{"build-gate"}, true},
		{"explicit empty override", "kubestellar/docs", []string{}, true},
		{"entry without required_checks", "fallback-to-global", nil, false},
		{"unlisted repo", "kubestellar/homebrew-tap", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := cfg.RequiredChecksOverrideFor(tc.repo)
			if ok != tc.wantOK {
				t.Fatalf("RequiredChecksOverrideFor(%q) ok = %v, want %v", tc.repo, ok, tc.wantOK)
			}
			if (got == nil) != (tc.want == nil) || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("RequiredChecksOverrideFor(%q) = %#v, want %#v", tc.repo, got, tc.want)
			}
		})
	}

	got, _ := cfg.RequiredChecksOverrideFor("console")
	got[0] = "mutated"
	if cfg.Repos["console"].RequiredChecks[0] != "build-gate" {
		t.Fatalf("RequiredChecksOverrideFor returned the config's own slice; mutating it changed the config")
	}
}

func assertRequiredCheckSet(t *testing.T, fn func() (map[string]bool, bool), wantSet map[string]bool, wantKnow bool) {
	t.Helper()
	got, know := fn()
	if know != wantKnow {
		t.Fatalf("requiredKnown = %v, want %v", know, wantKnow)
	}
	if !know {
		if got != nil {
			t.Fatalf("set = %v, want nil when not declared", got)
		}
		return
	}
	if len(got) != len(wantSet) {
		t.Fatalf("set = %v, want %v", got, wantSet)
	}
	for k, v := range wantSet {
		if got[k] != v {
			t.Errorf("set[%q] = %v, want %v", k, got[k], v)
		}
	}
}

func TestAutoMergeConfigRepoPolicySets(t *testing.T) {
	cases := []struct {
		name    string
		repos   []string
		wantSet map[string]bool
	}{
		{"unset returns nil", nil, nil},
		{"empty slice returns nil", []string{}, nil},
		{"all-blank entries return nil", []string{" ", ""}, nil},
		{"lowercased and trimmed", []string{" Org/Repo ", "BARE"}, map[string]bool{"org/repo": true, "bare": true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := AutoMergeConfig{AllowUnprotectedBase: tc.repos, NoCIOK: tc.repos}
			for label, got := range map[string]map[string]bool{"AllowUnprotectedBaseSet": cfg.AllowUnprotectedBaseSet(), "NoCIOKSet": cfg.NoCIOKSet()} {
				if tc.wantSet == nil {
					if got != nil {
						t.Fatalf("%s() = %v, want nil", label, got)
					}
					continue
				}
				if len(got) != len(tc.wantSet) {
					t.Fatalf("%s() = %v, want %v", label, got, tc.wantSet)
				}
				for k := range tc.wantSet {
					if !got[k] {
						t.Errorf("%s()[%q] = false, want true", label, k)
					}
				}
			}
		})
	}
}

func TestHumanMergePathsFor(t *testing.T) {
	cfg := AutoMergeConfig{HumanMergePaths: map[string][]string{
		"Danathar/Goodreads-MCP": {".claude/settings.json", ".claude/hooks/**"},
	}}
	tests := []struct {
		name string
		cfg  AutoMergeConfig
		repo string
		want []string
	}{
		{"unset map", AutoMergeConfig{}, "o/r", nil},
		{"repo not listed", cfg, "other/repo", nil},
		{"exact key", cfg, "Danathar/Goodreads-MCP", []string{".claude/settings.json", ".claude/hooks/**"}},
		{"case-insensitive", cfg, "danathar/goodreads-mcp", []string{".claude/settings.json", ".claude/hooks/**"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.cfg.HumanMergePathsFor(tc.repo)
			if len(got) != len(tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("got %v, want %v", got, tc.want)
				}
			}
		})
	}
}

func TestValidateGitHubAPIBudgetThresholds(t *testing.T) {
	cfg := &Config{Project: ProjectConfig{Org: "acme", Repos: []string{"widgets"}}, GitHub: GitHubConfig{Token: "ghp_test", APIReserve: 250, APICritical: 250}, AgentRuntimeConfig: AgentRuntimeConfig{Agents: map[string]AgentConfig{"scanner": {Enabled: true, Backend: "claude"}}}}
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "github.api_critical") {
		t.Fatalf("Validate() error = %v, want github.api_critical", err)
	}
}

func TestStageDCOConfigRequiredFor(t *testing.T) {
	var none StageDCOConfig
	if _, ok := none.RequiredFor("acme/widget"); ok {
		t.Fatal("empty map must not match")
	}
	c := StageDCOConfig{Required: map[string]bool{"Acme/Widget": true, "docs": false, "*": true}}
	for display, want := range map[string]bool{"acme/widget": true, "acme/docs": false, "other/thing": true} {
		if got, ok := c.RequiredFor(display); !ok || got != want {
			t.Fatalf("%s: got %v ok=%v want %v", display, got, ok, want)
		}
	}
}
