package rotation

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCredentialPoolKey(t *testing.T) {
	t.Run("codex reads the auth file path", func(t *testing.T) {
		t.Setenv("CODEX_HOME", "/custom/codex/home")
		if got := CredentialPoolKey("openai"); got != "/custom/codex/home/auth.json" {
			t.Errorf("CredentialPoolKey(openai) = %q", got)
		}
	})

	t.Run("unknown provider has no credential identity", func(t *testing.T) {
		if got := CredentialPoolKey("martian-relays"); got != "" {
			t.Errorf("CredentialPoolKey(unknown) = %q, want empty (provider-only fallback)", got)
		}
	})

	t.Run("claude reads the home login path", func(t *testing.T) {
		home := t.TempDir()
		creds := filepath.Join(home, ".claude", ".credentials.json")
		if err := os.MkdirAll(filepath.Dir(creds), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(creds, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		// The $HOME login takes precedence, so this stays hermetic even on a
		// host where the durable shared-CLI-home credentials exist.
		t.Setenv("HOME", home)
		if got := CredentialPoolKey("anthropic"); got != creds {
			t.Errorf("CredentialPoolKey(anthropic) = %q, want %q", got, creds)
		}
	})
}
