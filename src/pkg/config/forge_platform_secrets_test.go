package config

import "testing"

// The GitLab/Gitea webhook and OAuth secrets are read from env vars named by
// config, defaulting to the forge's own env var, and never from hive.yaml
// values (hivecommons/hive#22087).
func TestGitLabGiteaSecretReaders(t *testing.T) {
	t.Setenv(DefaultGitLabWebhookSecretEnv, "")
	t.Setenv(DefaultGitLabOAuthSecretEnv, "")
	t.Setenv(DefaultGiteaWebhookSecretEnv, "")
	t.Setenv(DefaultGiteaOAuthSecretEnv, "")
	var gl GitLabConfig
	var gt GiteaConfig
	for _, read := range []func() string{
		gl.WebhookSecret, gl.OAuthClientSecret,
		gt.WebhookSecret, gt.OAuthClientSecret,
	} {
		if got := read(); got != "" {
			t.Fatalf("unset secret = %q, want empty", got)
		}
	}

	t.Setenv(DefaultGitLabWebhookSecretEnv, " gl-hook ")
	t.Setenv(DefaultGitLabOAuthSecretEnv, " gl-oauth ")
	t.Setenv(DefaultGiteaWebhookSecretEnv, " gt-hook ")
	t.Setenv(DefaultGiteaOAuthSecretEnv, " gt-oauth ")
	if got := gl.WebhookSecret(); got != "gl-hook" {
		t.Fatalf("gitlab webhook secret = %q", got)
	}
	if got := gl.OAuthClientSecret(); got != "gl-oauth" {
		t.Fatalf("gitlab oauth secret = %q", got)
	}
	if got := gt.WebhookSecret(); got != "gt-hook" {
		t.Fatalf("gitea webhook secret = %q", got)
	}
	if got := gt.OAuthClientSecret(); got != "gt-oauth" {
		t.Fatalf("gitea oauth secret = %q", got)
	}

	// A custom env var name wins over the default.
	t.Setenv("CUSTOM_GL_HOOK", "custom")
	gl.WebhookSecretEnv = "CUSTOM_GL_HOOK"
	if got := gl.WebhookSecret(); got != "custom" {
		t.Fatalf("gitlab webhook secret with a custom env = %q", got)
	}
}
