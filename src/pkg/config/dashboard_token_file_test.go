package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func setDashboardAuthTokenFileForTest(t *testing.T, path string) {
	t.Helper()
	orig := dashboardAuthTokenFile
	dashboardAuthTokenFile = path
	t.Cleanup(func() { dashboardAuthTokenFile = orig })
}

func writeDashboardTokenFile(t *testing.T, token string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dashboard-token")
	if err := os.WriteFile(path, []byte(token), 0o600); err != nil {
		t.Fatalf("writing dashboard token file: %v", err)
	}
	return path
}

func TestLoadDashboardAuthTokenFromFile(t *testing.T) {
	t.Setenv("DASHBOARD_AUTH_TOKEN", "")
	t.Setenv("HIVE_DASHBOARD_TOKEN", "")
	t.Setenv("DASHBOARD_AUTH_TOKEN_FILE", "")
	tokenPath := writeDashboardTokenFile(t, "  file-token\n")
	setDashboardAuthTokenFileForTest(t, tokenPath)

	cfg, err := Load(writeTempConfig(t, minimalValidYAML("acme", "ghp_test")))
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Dashboard.AuthToken != "file-token" {
		t.Fatalf("Dashboard.AuthToken = %q, want trimmed file token", cfg.Dashboard.AuthToken)
	}
}

func TestDashboardAuthTokenEnvBeatsFile(t *testing.T) {
	t.Setenv("DASHBOARD_AUTH_TOKEN", "env-token")
	t.Setenv("HIVE_DASHBOARD_TOKEN", "")
	t.Setenv("DASHBOARD_AUTH_TOKEN_FILE", "")
	tokenPath := writeDashboardTokenFile(t, "file-token\n")
	setDashboardAuthTokenFileForTest(t, tokenPath)

	cfg, err := Load(writeTempConfig(t, minimalValidYAML("acme", "ghp_test")))
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Dashboard.AuthToken != "env-token" {
		t.Fatalf("Dashboard.AuthToken = %q, want env token", cfg.Dashboard.AuthToken)
	}
}

func TestDashboardOverlayBytesScrubsFileSourcedAuthToken(t *testing.T) {
	t.Setenv("DASHBOARD_AUTH_TOKEN", "")
	t.Setenv("HIVE_DASHBOARD_TOKEN", "")
	t.Setenv("DASHBOARD_AUTH_TOKEN_FILE", "")
	tokenPath := writeDashboardTokenFile(t, "file-token\n")
	setDashboardAuthTokenFileForTest(t, tokenPath)

	cfg := &Config{
		Project: ProjectConfig{Org: "acme"},
		AgentRuntimeConfig: AgentRuntimeConfig{
			Agents: map[string]AgentConfig{"scanner": {Role: "scanner"}},
		},
		Dashboard: DashboardConfig{AuthToken: "file-token"},
	}
	data, err := cfg.dashboardOverlayBytes()
	if err != nil {
		t.Fatalf("dashboardOverlayBytes: %v", err)
	}
	body := string(data)
	if strings.Contains(body, "file-token") {
		t.Fatalf("overlay leaked file-sourced dashboard token: %s", body)
	}
	if cfg.Dashboard.AuthToken != "file-token" {
		t.Fatalf("live config token mutated to %q", cfg.Dashboard.AuthToken)
	}
}

// A dashboard token sourced from the environment with a trailing newline (a
// Secret built from `echo token | base64`) must be trimmed like the token
// file, or net/http rejects it as an X-Hive-Internal header value and the
// chat service's dashboard SSE stream never connects (#22450).
func TestDashboardAuthTokenEnvIsTrimmed(t *testing.T) {
	for _, envVar := range []string{"DASHBOARD_AUTH_TOKEN", "HIVE_DASHBOARD_TOKEN"} {
		t.Run(envVar, func(t *testing.T) {
			t.Setenv("DASHBOARD_AUTH_TOKEN", "")
			t.Setenv("HIVE_DASHBOARD_TOKEN", "")
			t.Setenv("DASHBOARD_AUTH_TOKEN_FILE", "")
			setDashboardAuthTokenFileForTest(t, filepath.Join(t.TempDir(), "missing"))
			t.Setenv(envVar, "env-token\n")

			cfg, err := Load(writeTempConfig(t, minimalValidYAML("acme", "ghp_test")))
			if err != nil {
				t.Fatalf("Load() error = %v", err)
			}
			if cfg.Dashboard.AuthToken != "env-token" {
				t.Fatalf("Dashboard.AuthToken was not trimmed (len %d)", len(cfg.Dashboard.AuthToken))
			}
		})
	}
}

// A whitespace-only env token must not shadow the token file.
func TestDashboardAuthTokenBlankEnvFallsBackToFile(t *testing.T) {
	t.Setenv("DASHBOARD_AUTH_TOKEN", " \n")
	t.Setenv("HIVE_DASHBOARD_TOKEN", "")
	t.Setenv("DASHBOARD_AUTH_TOKEN_FILE", "")
	setDashboardAuthTokenFileForTest(t, writeDashboardTokenFile(t, "file-token\n"))

	cfg, err := Load(writeTempConfig(t, minimalValidYAML("acme", "ghp_test")))
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Dashboard.AuthToken != "file-token" {
		t.Fatalf("Dashboard.AuthToken = %q, want file token", cfg.Dashboard.AuthToken)
	}
}
