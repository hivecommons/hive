package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestKiroAPIKeyFileDefaultAndOverride(t *testing.T) {
	t.Setenv(KiroAPIKeyFileEnv, "")
	if got := KiroAPIKeyFile(); got != DefaultKiroAPIKeyFile {
		t.Errorf("KiroAPIKeyFile() = %q, want default %q", got, DefaultKiroAPIKeyFile)
	}
	t.Setenv(KiroAPIKeyFileEnv, "  /data/secrets/kiro  ")
	if got := KiroAPIKeyFile(); got != "/data/secrets/kiro" {
		t.Errorf("KiroAPIKeyFile() = %q, want trimmed override", got)
	}
}

func TestUsesKiroAPIKey(t *testing.T) {
	for _, tc := range []struct {
		backend, model string
		want           bool
	}{
		{"pi", "kiro-api-key/auto", true},
		{"pi", " kiro-api-key/claude-sonnet-5:high", true},
		{"pi", "anthropic/claude", false},
		{"claude", "kiro-api-key/auto", false},
	} {
		if got := UsesKiroAPIKey(tc.backend, tc.model); got != tc.want {
			t.Errorf("UsesKiroAPIKey(%q, %q) = %v, want %v", tc.backend, tc.model, got, tc.want)
		}
	}
}

// TestReadKiroAPIKey covers every outcome; errors must name the path and
// never the key value.
func TestReadKiroAPIKey(t *testing.T) {
	const key = "kiro-secret-value"
	dir := t.TempDir()
	t.Cleanup(SetSecretFileRootsForTest(dir))

	good := filepath.Join(dir, "kiro_api_key")
	if err := os.WriteFile(good, []byte("  "+key+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(dir, "empty")
	if err := os.WriteFile(empty, []byte(" \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "kiro_api_key")
	if err := os.WriteFile(outside, []byte(key), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv(KiroAPIKeyFileEnv, good)
	got, path, err := ReadKiroAPIKey()
	if err != nil || got != key || path != good {
		t.Fatalf("ReadKiroAPIKey() = %q, %q, %v; want trimmed key from %s", got, path, err, good)
	}

	for _, tc := range []struct{ name, path, want string }{
		{"outside secret roots", outside, "outside the allowed secret directories"},
		{"missing", filepath.Join(dir, "missing"), "not readable"},
		{"empty", empty, "is empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(KiroAPIKeyFileEnv, tc.path)
			got, path, err := ReadKiroAPIKey()
			if err == nil || got != "" || path != tc.path {
				t.Fatalf("ReadKiroAPIKey() = %q, %q, %v; want error for %s", got, path, err, tc.path)
			}
			if !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), tc.path) {
				t.Errorf("error %q must contain %q and the path", err, tc.want)
			}
			if strings.Contains(err.Error(), key) {
				t.Errorf("error leaks the key value: %q", err)
			}
		})
	}
}
