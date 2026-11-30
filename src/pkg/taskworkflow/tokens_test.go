package taskworkflow

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTokenLifecycle(t *testing.T) {
	clock := &fakeClock{t: time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)}
	dir := t.TempDir()
	ts := NewTokenStore(dir, clock.now)
	secret, tok, err := ts.Create("regression", "ci nightly", "owner", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(secret, TokenPrefix) || tok.Hash != "" || tok.ExpiresAt == nil {
		t.Fatalf("Create = %q %+v", secret, tok)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, tokensFile))
	if strings.Contains(string(raw), secret) {
		t.Fatal("the secret must never be stored")
	}
	if _, err := ts.Verify("regression", secret); err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if _, err := ts.Verify("other", secret); !errors.Is(err, ErrTokenWrongWorkflow) {
		t.Fatalf("wrong workflow: %v", err)
	}
	if _, err := ts.Verify("regression", TokenPrefix+"nope"); !errors.Is(err, ErrTokenUnknown) {
		t.Fatalf("unknown: %v", err)
	}
	if _, err := ts.Verify("regression", "Bearer x"); !errors.Is(err, ErrTokenUnknown) {
		t.Fatalf("no prefix: %v", err)
	}
	list, _ := ts.List("regression")
	if len(list) != 1 || list[0].Uses != 1 || list[0].LastUsedAt == nil || list[0].Hash != "" {
		t.Fatalf("List = %+v", list)
	}
	clock.advance(2 * time.Hour)
	if _, err := ts.Verify("regression", secret); !errors.Is(err, ErrTokenExpired) {
		t.Fatalf("expired: %v", err)
	}
	secret2, tok2, _ := ts.Create("regression", "manual", "owner", 0)
	if err := ts.Revoke("regression", tok2.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	if _, err := ts.Verify("regression", secret2); !errors.Is(err, ErrTokenRevoked) {
		t.Fatalf("revoked: %v", err)
	}
	if err := ts.Revoke("regression", "tok_missing", "owner"); !errors.Is(err, ErrTokenUnknown) {
		t.Fatalf("revoke unknown: %v", err)
	}
	secret3, _, _ := ts.Create("regression", "third", "owner", 0)
	if err := ts.RevokeWorkflow("regression", "owner"); err != nil {
		t.Fatal(err)
	}
	if _, err := ts.Verify("regression", secret3); !errors.Is(err, ErrTokenRevoked) {
		t.Fatalf("workflow revoke: %v", err)
	}
}

func TestTokenLimitsAndNames(t *testing.T) {
	ts := NewTokenStore(t.TempDir(), nil)
	if _, _, err := ts.Create("w", " ", "o", 0); !errors.Is(err, ErrTokenName) {
		t.Fatalf("blank name: %v", err)
	}
	if _, _, err := ts.Create("w", "a\nb", "o", 0); !errors.Is(err, ErrTokenName) {
		t.Fatalf("control char: %v", err)
	}
	for _, bad := range []string{"a\x7fb", "ci\u202emoc"} {
		if _, _, err := ts.Create("w", bad, "o", 0); !errors.Is(err, ErrTokenName) {
			t.Fatalf("name %q: %v", bad, err)
		}
	}
	for i := 0; i < MaxTokensPerWorkflow; i++ {
		if _, _, err := ts.Create("w", "t", "o", 0); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := ts.Create("w", "t", "o", 0); !errors.Is(err, ErrTokenLimit) {
		t.Fatalf("limit: %v", err)
	}
	if _, _, err := ts.Create("other", "t", "o", 0); err != nil {
		t.Fatalf("limit is per workflow: %v", err)
	}
}

// Unknown tokens are refused from the in-memory hash index once the store
// has been read, without touching the sealed file.
func TestVerifyRefusesUnknownFromMemory(t *testing.T) {
	dir := t.TempDir()
	ts := NewTokenStore(dir, nil)
	secret, _, err := ts.Create("w", "ci", "o", 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ts.Verify("w", secret); err != nil {
		t.Fatalf("valid token: %v", err)
	}
	// Make the sealed file unreadable: a known token now fails to load,
	// an unknown one is still refused as unknown.
	if err := os.Chmod(ts.path, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(ts.path, 0o600) })
	if _, err := ts.Verify("w", TokenPrefix+"bogus"); !errors.Is(err, ErrTokenUnknown) {
		t.Fatalf("unknown token = %v, want ErrTokenUnknown from memory", err)
	}
}
