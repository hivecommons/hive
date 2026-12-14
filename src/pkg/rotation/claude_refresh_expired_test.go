package rotation

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/claude"
)

// expiredClaudeCredsFile writes a launcher-created credentials file (with the
// launcher's marker beside it) whose access token expired a minute ago while
// its refresh token is still present. The file also carries an mcpOAuth block
// and unknown keys, as a Claude Code login does.
func expiredClaudeCredsFile(t *testing.T) string {
	t.Helper()
	path := personalClaudeCredsFile(t)
	if err := os.WriteFile(path+ClaudeLauncherCredentialMarker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// personalClaudeCredsFile is expiredClaudeCredsFile without the launcher's
// marker: the operator's own ~/.claude login in local mode.
func personalClaudeCredsFile(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), ".claude")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, ".credentials.json")
	body := fmt.Sprintf(`{"claudeAiOauth":{"accessToken":"stale-token","refreshToken":"refresh-token","expiresAt":%d,"futureInnerField":"keep-inner"},"mcpOAuth":{"server|abc":{"accessToken":"mcp-token"}},"futureTopField":42}`,
		time.Now().Add(-time.Minute).UnixMilli())
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// A standalone contributor's publisher must recover from an expired access
// token on its own: the relay holds the claude CLI while the reading is
// unknown, so nothing else would ever refresh it (hivecommons/hive#23391).
func TestClaudeProber_RefreshExpiredRedeemsAndProbes(t *testing.T) {
	path := expiredClaudeCredsFile(t)
	srv := claudeUsageServer(t, http.StatusOK, `{"limits":[
		{"kind":"session","percent":11,"resets_at":"2026-08-23T16:49:59Z"},
		{"kind":"weekly_all","percent":40,"resets_at":"2026-08-26T23:00:00Z"}]}`)
	calls := 0
	h := ClaudeProber{
		ThresholdPct:    80,
		BaseURL:         srv.URL,
		CredentialsPath: path,
		RefreshExpired:  true,
		Refresh: func(prev *claude.OAuthTokens) (*claude.OAuthTokens, error) {
			calls++
			if prev.RefreshToken != "refresh-token" {
				t.Errorf("refresh grant = %q, want the stored refresh token", prev.RefreshToken)
			}
			return &claude.OAuthTokens{
				AccessToken:  "test-token",
				RefreshToken: "rotated-refresh-token",
				ExpiresAt:    time.Now().Add(8 * time.Hour).UnixMilli(),
			}, nil
		},
	}.Probe(context.Background())
	if h.ProbeErr != nil {
		t.Fatalf("ProbeErr = %v, want a live reading after the refresh", h.ProbeErr)
	}
	if calls != 1 {
		t.Fatalf("refresh calls = %d, want 1", calls)
	}
	stored := claude.LoadTokens(path)
	if stored == nil || stored.AccessToken != "test-token" || stored.RefreshToken != "rotated-refresh-token" {
		t.Fatal("refreshed token set was not written back to the credentials file")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		ClaudeAIOAuth map[string]json.RawMessage `json:"claudeAiOauth"`
		MCPOAuth      map[string]struct {
			AccessToken string `json:"accessToken"`
		} `json:"mcpOAuth"`
		FutureTopField int `json:"futureTopField"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	if file.MCPOAuth["server|abc"].AccessToken != "mcp-token" {
		t.Error("refresh write-back dropped the mcpOAuth block")
	}
	if file.FutureTopField != 42 {
		t.Error("refresh write-back dropped an unknown top-level key")
	}
	if string(file.ClaudeAIOAuth["futureInnerField"]) != `"keep-inner"` {
		t.Error("refresh write-back dropped an unknown claudeAiOauth key")
	}
	if info, err := os.Stat(path); err != nil {
		t.Fatal(err)
	} else if info.Mode().Perm() != 0o600 {
		t.Errorf("credentials file mode = %v, want 0600 kept", info.Mode().Perm())
	}
}

// Local mode runs the publisher with the operator's own HOME. That personal
// login carries no launcher marker and must never be redeemed: its refresh
// token is the one the operator's own claude CLI holds (#23422).
func TestClaudeProber_RefreshExpiredRefusesPersonalLogin(t *testing.T) {
	path := personalClaudeCredsFile(t)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	h := ClaudeProber{
		ThresholdPct:    80,
		BaseURL:         "https://example.invalid",
		Client:          &http.Client{Transport: &countingUnauthorizedTransport{}},
		CredentialsPath: path,
		RefreshExpired:  true,
		Refresh: func(*claude.OAuthTokens) (*claude.OAuthTokens, error) {
			t.Fatal("refresh token of a personal login (no launcher marker) redeemed")
			return nil, nil
		},
	}.Probe(context.Background())
	if h.ProbeErr == nil || !h.Available {
		t.Fatalf("want an inconclusive fail-open reading, got %+v", h)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Error("personal credentials file was rewritten")
	}
}

// A credentials file reached through a symlink may be a shared host login;
// redeeming its single-use refresh token here would kill everyone else's copy.
func TestClaudeProber_RefreshExpiredSkipsSymlinkedCredentials(t *testing.T) {
	target := expiredClaudeCredsFile(t)
	link := filepath.Join(t.TempDir(), "credentials.json")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink: %v", err)
	}
	h := ClaudeProber{
		ThresholdPct:    80,
		BaseURL:         "https://example.invalid",
		Client:          &http.Client{Transport: &countingUnauthorizedTransport{}},
		CredentialsPath: link,
		RefreshExpired:  true,
		Refresh: func(*claude.OAuthTokens) (*claude.OAuthTokens, error) {
			t.Fatal("refresh token redeemed through a symlinked credentials file")
			return nil, nil
		},
	}.Probe(context.Background())
	if h.ProbeErr == nil || !h.Available {
		t.Fatalf("want an inconclusive fail-open reading, got %+v", h)
	}
}

// The standalone publisher is the one that must refresh; the server-mode
// publisher leaves the shared grant to crux/agent (#18731).
func TestContributorBackendReadingPublisher_ClaudeRefreshesExpiredToken(t *testing.T) {
	m, ok := NewContributorBackendReadingPublisher(t.TempDir(), "", "claude")
	if !ok {
		t.Fatal("claude backend unsupported")
	}
	found := false
	for _, source := range m.probers {
		if cp, ok := source.(ClaudeProber); ok {
			found = true
			if !cp.RefreshExpired {
				t.Error("standalone Claude prober does not refresh an expired access token")
			}
		}
	}
	if !found {
		t.Fatal("no Claude prober in the standalone publisher")
	}
	for _, source := range NewContributorReadingPublisher("", "").probers {
		if cp, ok := source.(ClaudeProber); ok && cp.RefreshExpired {
			t.Error("server-mode publisher must not refresh the shared Claude grant")
		}
	}
}
