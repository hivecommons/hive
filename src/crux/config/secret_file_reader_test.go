package config

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// config's own tests read plaintext key files, as production does when no
// keystore provider is active (keystore.ReadFile passes a legacy plaintext
// file straight through). Production installs that reader through
// crux/agent's wiring init (agent/secret_file_reader.go); this package's
// tests do not link crux/agent, so they install the equivalent plaintext
// passthrough themselves, once, here (crux#550).
func init() {
	SetSecretFileReader(func(ctx context.Context, path string) ([]byte, error) {
		return os.ReadFile(path)
	})
}

// TestSecretFileReaderRefusesWhenUnwired pins the fail-closed default: with
// no reader installed, a secret-file read is refused — never fallen back to
// a raw os.ReadFile — and a gateway configured with an api_key_file inside
// the allowed roots resolves to no key rather than file contents.
func TestSecretFileReaderRefusesWhenUnwired(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "gateway_api_key")
	if err := os.WriteFile(path, []byte("sk-raw-should-never-appear\n"), 0o600); err != nil {
		t.Fatalf("write key file: %v", err)
	}
	defer SetSecretFileRootsForTest(dir)()

	restore := SetSecretFileReader(nil)
	defer restore()

	if _, err := readSecretFile(path); err == nil || !strings.Contains(err.Error(), "no secret-file reader is installed") {
		t.Fatalf("readSecretFile with no reader installed = %v, want the refusal that names the missing wiring", err)
	}

	gw := GatewayConfig{Name: "corp", APIKeyFile: path}
	if got := gw.ResolveAPIKey(); got != "" {
		t.Fatalf("ResolveAPIKey with no reader installed = %q, want empty (fail closed, not the file contents)", got)
	}
}

// TestSetSecretFileReaderInstallsAndRestores covers the setter contract: the
// installed reader serves the reads, and the returned function puts the
// previous reader back.
func TestSetSecretFileReaderInstallsAndRestores(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "gateway_api_key")
	if err := os.WriteFile(path, []byte("file-key\n"), 0o600); err != nil {
		t.Fatalf("write key file: %v", err)
	}
	defer SetSecretFileRootsForTest(dir)()

	called := false
	restore := SetSecretFileReader(func(ctx context.Context, p string) ([]byte, error) {
		called = true
		return []byte("hook-key"), nil
	})
	gw := GatewayConfig{Name: "corp", APIKeyFile: path}
	if got := gw.ResolveAPIKey(); got != "hook-key" {
		t.Fatalf("ResolveAPIKey through installed reader = %q, want %q", got, "hook-key")
	}
	if !called {
		t.Fatalf("installed reader was not consulted for %q", path)
	}

	restore()
	if got := gw.ResolveAPIKey(); got != "file-key" {
		t.Fatalf("ResolveAPIKey after restore = %q, want the plaintext %q served by the test init's reader", got, "file-key")
	}
}
