package github

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/hivecommons/hive/pkg/config"
)

func TestWebhookSecret_FileFallbackAndGenerate(t *testing.T) {
	t.Setenv(WebhookSecretEnvVar, "")
	dir := t.TempDir()
	restore := SetWebhookSecretPathForTest(filepath.Join(dir, "nested", "secret.key"))
	defer restore()

	if got := WebhookSecret(); got != "" {
		t.Fatalf("no file yet: WebhookSecret() = %q, want empty", got)
	}
	if got := WebhookSecretSource(); got != WebhookSecretSourceNone {
		t.Fatalf("source = %q, want none", got)
	}
	if got := WebhookVerification(); got == WebhookVerificationGitHub {
		t.Fatalf("verification = %q before any secret", got)
	}

	secret, err := GenerateWebhookSecret()
	if err != nil {
		t.Fatalf("GenerateWebhookSecret: %v", err)
	}
	if len(secret) != webhookSecretBytes*2 {
		t.Fatalf("secret length %d, want %d hex chars", len(secret), webhookSecretBytes*2)
	}
	if got := WebhookSecret(); got != secret {
		t.Fatalf("WebhookSecret() = %q, want the generated value", got)
	}
	if got := WebhookSecretSource(); got != WebhookSecretSourceFile {
		t.Fatalf("source = %q, want file", got)
	}
	if got := WebhookVerification(); got != WebhookVerificationGitHub {
		t.Fatalf("verification = %q, want %q", got, WebhookVerificationGitHub)
	}
	st, err := os.Stat(WebhookSecretPath())
	if err != nil {
		t.Fatalf("stat secret file: %v", err)
	}
	if perm := st.Mode().Perm(); perm != 0o600 {
		t.Fatalf("secret file mode %o, want 0600", perm)
	}

	// A fresh process reads the persisted value back.
	restore2 := SetWebhookSecretPathForTest(WebhookSecretPath())
	defer restore2()
	if got := WebhookSecret(); got != secret {
		t.Fatalf("reloaded secret = %q, want %q", got, secret)
	}

	// Regenerating replaces it.
	next, err := GenerateWebhookSecret()
	if err != nil || next == secret {
		t.Fatalf("regenerate: err=%v same=%v", err, next == secret)
	}
}

func TestWebhookSecret_EnvWinsAndBlocksGenerate(t *testing.T) {
	restore := SetWebhookSecretPathForTest(filepath.Join(t.TempDir(), "secret.key"))
	defer restore()
	if _, err := GenerateWebhookSecret(); err != nil {
		t.Fatalf("seed file secret: %v", err)
	}
	t.Setenv(WebhookSecretEnvVar, "from-env")
	if got := WebhookSecret(); got != "from-env" {
		t.Fatalf("WebhookSecret() = %q, want env value", got)
	}
	if got := WebhookSecretSource(); got != WebhookSecretSourceEnv {
		t.Fatalf("source = %q, want env", got)
	}
	if _, err := GenerateWebhookSecret(); err != ErrWebhookSecretFromEnv {
		t.Fatalf("GenerateWebhookSecret with env set: err=%v, want ErrWebhookSecretFromEnv", err)
	}
}

// The webhook secret is per hive (hivecommons/hive#22449): each hive mints
// its own into its own data dir, and one hive never reads another's file.
func TestWebhookSecret_PerHiveDataDirs(t *testing.T) {
	t.Setenv(WebhookSecretEnvVar, "")
	pathA := filepath.Join(t.TempDir(), "github-webhook-secret.key")
	pathB := filepath.Join(t.TempDir(), "github-webhook-secret.key")

	restoreA := SetWebhookSecretPathForTest(pathA)
	defer restoreA()
	secretA, err := GenerateWebhookSecret()
	if err != nil {
		t.Fatalf("hive A GenerateWebhookSecret: %v", err)
	}

	restoreB := SetWebhookSecretPathForTest(pathB)
	defer restoreB()
	if got := WebhookSecret(); got != "" {
		t.Fatalf("hive B before generating: WebhookSecret() = %q, want empty (must not read hive A's file)", got)
	}
	secretB, err := GenerateWebhookSecret()
	if err != nil {
		t.Fatalf("hive B GenerateWebhookSecret: %v", err)
	}
	if secretA == secretB {
		t.Fatal("two hives generated the same webhook secret")
	}
	if got := WebhookSecret(); got != secretB {
		t.Fatalf("hive B WebhookSecret() = %q, want its own secret", got)
	}

	// Each file holds only its own hive's secret.
	for path, want := range map[string]string{pathA: secretA, pathB: secretB} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		if got := strings.TrimSpace(string(data)); got != want {
			t.Fatalf("%s holds %q, want %q", path, got, want)
		}
	}

	// Pointing back at hive A reads A's file, not B's.
	restoreA2 := SetWebhookSecretPathForTest(pathA)
	defer restoreA2()
	if got := WebhookSecret(); got != secretA {
		t.Fatalf("hive A reloaded WebhookSecret() = %q, want %q", got, secretA)
	}
}

// hive.yaml has no github.webhook_secret key (hivecommons/hive#22449): the
// loader's yaml.Unmarshal silently ignores it, so a value written there never
// reaches WebhookSecret(), and no config field carries a webhook secret value,
// only *_env names.
func TestWebhookSecret_NotCarriedByConfig(t *testing.T) {
	t.Setenv(WebhookSecretEnvVar, "")
	restore := SetWebhookSecretPathForTest(filepath.Join(t.TempDir(), "github-webhook-secret.key"))
	defer restore()

	raw := "github:\n  webhook_secret: fleet-shared-secret\n"
	var cfg config.Config
	if err := yaml.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatalf("unmarshal config with github.webhook_secret: %v", err)
	}
	if got := WebhookSecret(); got != "" {
		t.Fatalf("WebhookSecret() = %q after config with github.webhook_secret, want empty", got)
	}

	seen := map[reflect.Type]bool{}
	var walk func(reflect.Type, string)
	walk = func(typ reflect.Type, path string) {
		for typ.Kind() == reflect.Pointer || typ.Kind() == reflect.Slice || typ.Kind() == reflect.Array || typ.Kind() == reflect.Map {
			typ = typ.Elem()
		}
		if typ.Kind() != reflect.Struct || seen[typ] {
			return
		}
		seen[typ] = true
		for i := 0; i < typ.NumField(); i++ {
			f := typ.Field(i)
			name := strings.Split(f.Tag.Get("yaml"), ",")[0]
			if name == "" {
				name = f.Name
			}
			lower := strings.ToLower(name)
			if strings.Contains(lower, "webhook_secret") || strings.Contains(lower, "webhooksecret") {
				if !strings.HasSuffix(lower, "_env") && !strings.HasSuffix(lower, "env") {
					t.Errorf("config field %s.%s (yaml %q) carries a webhook secret value; only *_env names are allowed", path, f.Name, name)
				}
			}
			walk(f.Type, path+"."+name)
		}
	}
	walk(reflect.TypeOf(config.Config{}), "config")
}

func TestWebhookHookPermissions(t *testing.T) {
	org, repo := WebhookHookPermissions(nil)
	if org || repo {
		t.Fatal("nil info must grant nothing")
	}
	info := &InstallationInfo{Permissions: map[string]string{PermissionOrganizationHooks: "write", PermissionRepositoryHooks: "read"}}
	org, repo = WebhookHookPermissions(info)
	if !org || repo {
		t.Fatalf("org=%v repo=%v, want org write only", org, repo)
	}
}

func TestWebBaseURLForAPI(t *testing.T) {
	cases := map[string]string{
		"":                                "https://github.com",
		"https://api.github.com":          "https://github.com",
		"https://ghe.example.com/api/v3":  "https://ghe.example.com",
		"https://ghe.example.com/api/v3/": "https://ghe.example.com",
	}
	for in, want := range cases {
		if got := webBaseURLForAPI(in); got != want {
			t.Errorf("webBaseURLForAPI(%q) = %q, want %q", in, got, want)
		}
	}
}
