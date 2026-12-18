package config

import (
	"strings"
	"testing"
)

// The hive-secrets Secret (DASHBOARD_AUTH_TOKEN env, then the mounted
// /secrets/dashboard-token file) is the single source of truth for a hosted
// spoke's dashboard token. A static dashboard.auth_token in hive.yaml is a
// legacy/seed value and must never win: the hub builds its X-Hive-Proxy-Auth
// proof from the same Secret, so a stale config token is exactly the
// "invalid proxy proof header" fault.

const sharedTemplateToken = "shared-template-token"

func configWithStaticToken(t *testing.T, token string) string {
	t.Helper()
	return writeTempConfig(t, minimalValidYAML("acme", "ghp_test")+
		"dashboard:\n  port: 3002\n  auth_token: "+token+"\n")
}

// A placeholder seeded from a shared template config must resolve the hive's
// OWN secret token, never the shared one.
func TestSecretEnvBeatsStaticConfigToken(t *testing.T) {
	t.Setenv("DASHBOARD_AUTH_TOKEN", "per-hive-secret")
	t.Setenv("HIVE_DASHBOARD_TOKEN", "")
	t.Setenv("DASHBOARD_AUTH_TOKEN_FILE", "")
	setDashboardAuthTokenFileForTest(t, "")

	cfg, err := Load(configWithStaticToken(t, sharedTemplateToken))
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Dashboard.AuthToken != "per-hive-secret" {
		t.Fatalf("Dashboard.AuthToken = %q, want the per-hive Secret value %q", cfg.Dashboard.AuthToken, "per-hive-secret")
	}
	if cfg.Dashboard.AuthToken == sharedTemplateToken {
		t.Fatal("shared template token survived: the spoke would reject the hub's per-hive proof")
	}
}

// The mounted token file (older manifests / no env projection) is equally
// authoritative over a static config value.
func TestSecretFileBeatsStaticConfigToken(t *testing.T) {
	t.Setenv("DASHBOARD_AUTH_TOKEN", "")
	t.Setenv("HIVE_DASHBOARD_TOKEN", "")
	t.Setenv("DASHBOARD_AUTH_TOKEN_FILE", "")
	setDashboardAuthTokenFileForTest(t, writeDashboardTokenFile(t, "file-secret\n"))

	cfg, err := Load(configWithStaticToken(t, sharedTemplateToken))
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Dashboard.AuthToken != "file-secret" {
		t.Fatalf("Dashboard.AuthToken = %q, want the mounted Secret value", cfg.Dashboard.AuthToken)
	}
}

// Two placeholders sharing one seed config but carrying different Secrets must
// resolve to different tokens — the regression that made ten placeholders all
// compare against the same template value.
func TestPlaceholdersResolveTheirOwnSecretNotTheSharedSeed(t *testing.T) {
	seed := configWithStaticToken(t, sharedTemplateToken)
	for _, secret := range []string{"secret-hive-a", "secret-hive-b"} {
		secret := secret
		t.Run(secret, func(t *testing.T) {
			t.Setenv("DASHBOARD_AUTH_TOKEN", secret)
			t.Setenv("HIVE_DASHBOARD_TOKEN", "")
			t.Setenv("DASHBOARD_AUTH_TOKEN_FILE", "")
			setDashboardAuthTokenFileForTest(t, "")
			cfg, err := Load(seed)
			if err != nil {
				t.Fatalf("Load() error = %v", err)
			}
			if cfg.Dashboard.AuthToken != secret {
				t.Fatalf("Dashboard.AuthToken = %q, want %q", cfg.Dashboard.AuthToken, secret)
			}
		})
	}
}

// HIVE_DASHBOARD_TOKEN is the docker/podman convention, NOT the k8s Secret
// projection. An operator-set static config token keeps its existing
// precedence against it, so non-hosted deployments are unchanged.
func TestHiveDashboardTokenKeepsStaticConfigPrecedence(t *testing.T) {
	t.Setenv("DASHBOARD_AUTH_TOKEN", "")
	t.Setenv("HIVE_DASHBOARD_TOKEN", "podman-token")
	t.Setenv("DASHBOARD_AUTH_TOKEN_FILE", "")
	setDashboardAuthTokenFileForTest(t, "")

	cfg, err := Load(configWithStaticToken(t, "self-hosted-config-token"))
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Dashboard.AuthToken != "self-hosted-config-token" {
		t.Fatalf("Dashboard.AuthToken = %q, want the static config token kept", cfg.Dashboard.AuthToken)
	}
}

// The overlay must never persist a static token on a hosted spoke, even one
// that DIFFERS from the Secret: otherwise a stale value could be reintroduced
// after a restart (it is ignored at load, but keeping it invites drift).
func TestDashboardOverlayBytesDropsStaticTokenWhenSecretPresent(t *testing.T) {
	t.Setenv("DASHBOARD_AUTH_TOKEN", "per-hive-secret")
	t.Setenv("HIVE_DASHBOARD_TOKEN", "")
	t.Setenv("DASHBOARD_AUTH_TOKEN_FILE", "")
	setDashboardAuthTokenFileForTest(t, "")

	cfg := &Config{
		Project: ProjectConfig{Org: "acme"},
		AgentRuntimeConfig: AgentRuntimeConfig{
			Agents: map[string]AgentConfig{"scanner": {Role: "scanner"}},
		},
		Dashboard: DashboardConfig{AuthToken: sharedTemplateToken},
	}
	data, err := cfg.dashboardOverlayBytes()
	if err != nil {
		t.Fatalf("dashboardOverlayBytes: %v", err)
	}
	if strings.Contains(string(data), sharedTemplateToken) {
		t.Fatalf("overlay persisted a stale static dashboard token:\n%s", data)
	}
	if cfg.Dashboard.AuthToken != sharedTemplateToken {
		t.Fatal("dashboardOverlayBytes mutated the live config")
	}
}
