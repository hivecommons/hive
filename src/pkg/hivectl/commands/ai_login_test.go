package commands

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/hivectl/ailogin"
)

// fakeClaudeCLI writes a claude stand-in with the byte-exact stdout shape of
// `claude auth login` run without a terminal (OSC-8 hyperlink carrying the
// URL twice, then the pasted-code prompt with no newline), plus the fixture
// credential and account files a successful login writes where the launcher
// stages from. It returns the seam replacement for newClaudeLogin.
func fakeClaudeCLI(t *testing.T, url, wantCode string, expiresAt int64) func() (*ailogin.ClaudeLogin, error) {
	t.Helper()
	dir := t.TempDir()
	creds := filepath.Join(dir, "credentials.json")
	account := filepath.Join(dir, "claude.json")
	script := filepath.Join(dir, "claude")
	body := fmt.Sprintf(`#!/bin/sh
printf 'Opening browser to sign in…\n'
printf 'If the browser didn'"'"'t open, visit:\n'
printf '\033]8;;%%s\007%%s\033]8;;\007\n' %q %q
printf 'Paste code here if prompted > '
read code
if [ "$code" != %q ]; then
  echo "sign-in failed" >&2
  exit 1
fi
mkdir -p "$(dirname %q)"
printf '{"claudeAiOauth":{"accessToken":"ac-cesstoken","expiresAt":%d,"refreshToken":"re-freshtoken"}}' > %q
printf '{"oauthAccount":{"emailAddress":"user@example.com"}}' > %q
printf 'Signed in\n'
exit 0
`, url, url, wantCode, creds, expiresAt, creds, account)
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return func() (*ailogin.ClaudeLogin, error) {
		return &ailogin.ClaudeLogin{
			Binary:          script,
			CredentialsPath: creds,
			AccountPath:     account,
			Now:             func() time.Time { return time.UnixMilli(1_700_000_000_000) },
		}, nil
	}
}

// parseStream decodes the JSONL event stream on stdout.
func parseStream(t *testing.T, stdout string) []ailogin.Event {
	t.Helper()
	var events []ailogin.Event
	for i, line := range strings.Split(strings.TrimSpace(stdout), "\n") {
		if line == "" {
			continue
		}
		var event ailogin.Event
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatalf("stdout line %d is not a JSON event: %q (%v)", i, line, err)
		}
		events = append(events, event)
	}
	return events
}

// TestAILoginClaudeStreamsBrowserLinkContract is the issue's core "done when":
// a client without a terminal drives Claude Code's sign-in through hivectl.
// The stream is exactly the documented hive.ai_login/v1 contract — open_url
// (first line, carrying the schema), need_code, done with ok, account and
// expiry — and the pasted code never appears anywhere in the output.
func TestAILoginClaudeStreamsBrowserLinkContract(t *testing.T) {
	const url = "https://claude.ai/oauth/authorize?z-contract"
	const code = "C0DE-4ND-7"
	server := httptest.NewServer(nil)
	defer server.Close()

	expiresAt := int64(1_700_000_600_000)
	newClaudeLogin = fakeClaudeCLI(t, url, code, expiresAt)
	t.Cleanup(func() { newClaudeLogin = defaultNewClaudeLogin })

	stdout, stderr, err := execute(t, server, code+"\n", "ai-login", "claude", "--relay", "myrelay", "-o", "json")
	if err != nil {
		t.Fatalf("ai-login claude = %v (stderr %q, stdout %q)", err, stderr, stdout)
	}

	events := parseStream(t, stdout)
	if len(events) != 3 {
		t.Fatalf("stream has %d events, want open_url, need_code, done:\n%s", len(events), stdout)
	}
	if events[0].Schema != ailogin.Schema || events[0].Event != "open_url" || events[0].URL != url {
		t.Errorf("first event = %+v, want schema %q open_url %q", events[0], ailogin.Schema, url)
	}
	if events[1].Event != "need_code" {
		t.Errorf("second event = %+v, want need_code", events[1])
	}
	if events[2].Event != "done" || events[2].OK == nil || !*events[2].OK {
		t.Errorf("final event = %+v, want done ok:true", events[2])
	}
	if events[2].Account != "user@example.com" {
		t.Errorf("done account = %q, want user@example.com", events[2].Account)
	}
	wantExpiry := time.UnixMilli(expiresAt).UTC().Format(time.RFC3339)
	if events[2].ExpiresAt != wantExpiry {
		t.Errorf("done expires_at = %q, want %q", events[2].ExpiresAt, wantExpiry)
	}
	for name, output := range map[string]string{"stdout": stdout, "stderr": stderr} {
		if strings.Contains(output, code) {
			t.Errorf("%s leaks the sign-in code:\n%s", name, output)
		}
	}
}

// TestAILoginClaudeFailedLoginClosesStream checks the failure contract: the
// stream still ends with a done event carrying ok:false and a fixed error
// summary (never child output), and the command exits non-zero.
func TestAILoginClaudeFailedLoginClosesStream(t *testing.T) {
	server := httptest.NewServer(nil)
	defer server.Close()

	newClaudeLogin = fakeClaudeCLI(t, "https://claude.ai/oauth/authorize?z-fail", "right", 0)
	t.Cleanup(func() { newClaudeLogin = defaultNewClaudeLogin })

	stdout, _, err := execute(t, server, "wrong\n", "ai-login", "claude", "-o", "json")
	if err == nil {
		t.Fatal("ai-login claude with a refused code = nil error, want failure")
	}
	events := parseStream(t, stdout)
	if len(events) == 0 {
		t.Fatal("stream is empty, want a closing done event")
	}
	last := events[len(events)-1]
	if last.Event != "done" || last.OK == nil || *last.OK {
		t.Errorf("final event = %+v, want done ok:false", last)
	}
	if last.Error == "" {
		t.Error("done event carries no error summary")
	}
	if strings.Contains(stdout, "sign-in failed") {
		t.Errorf("stdout carries raw child output:\n%s", stdout)
	}
}

// TestAILoginClaudeRequiresJSONOutput mirrors `system events`: the login is a
// JSON-lines stream, so a table default that silently emitted JSON would be
// a client trap.
func TestAILoginClaudeRequiresJSONOutput(t *testing.T) {
	server := httptest.NewServer(nil)
	defer server.Close()

	newClaudeLogin = fakeClaudeCLI(t, "https://claude.ai/oauth/authorize?z-x", "c", 0)
	t.Cleanup(func() { newClaudeLogin = defaultNewClaudeLogin })

	_, _, err := execute(t, server, "", "ai-login", "claude")
	if err == nil {
		t.Fatal("ai-login claude without -o json = nil error, want usage error")
	}
}

// TestAILoginClaudeStatusJSON is the issue's second "done when": the login's
// status is readable as JSON, in every state a first-run check can meet.
func TestAILoginClaudeStatusJSON(t *testing.T) {
	server := httptest.NewServer(nil)
	defer server.Close()

	now := int64(1_700_000_000_000)
	cases := []struct {
		name       string
		creds      string
		wantState  string
		wantSigned bool
	}{
		{"signed out", "", ailogin.StateSignedOut, false},
		{"signed in", `{"claudeAiOauth":{"accessToken":"a","expiresAt":1700000600000}}`, ailogin.StateSignedIn, true},
		{"expiring", `{"claudeAiOauth":{"accessToken":"a","expiresAt":1700000030000}}`, ailogin.StateExpiring, true},
		{"expired", `{"claudeAiOauth":{"accessToken":"a","expiresAt":1699999000000}}`, ailogin.StateExpired, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			creds := filepath.Join(dir, "credentials.json")
			if tc.creds != "" {
				if err := os.WriteFile(creds, []byte(tc.creds), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			newClaudeLogin = func() (*ailogin.ClaudeLogin, error) {
				return &ailogin.ClaudeLogin{
					CredentialsPath: creds,
					AccountPath:     filepath.Join(dir, "claude.json"),
					Now:             func() time.Time { return time.UnixMilli(now) },
				}, nil
			}
			t.Cleanup(func() { newClaudeLogin = defaultNewClaudeLogin })

			stdout, _, err := execute(t, server, "", "ai-login", "claude", "--status", "-o", "json")
			if err != nil {
				t.Fatalf("ai-login claude --status = %v", err)
			}
			var status ailogin.ClaudeStatus
			if err := json.Unmarshal([]byte(stdout), &status); err != nil {
				t.Fatalf("--status stdout is not JSON: %q (%v)", stdout, err)
			}
			if status.State != tc.wantState {
				t.Errorf("state = %q, want %q (stdout %s)", status.State, tc.wantState, stdout)
			}
			if status.SignedIn != tc.wantSigned {
				t.Errorf("signed_in = %v, want %v", status.SignedIn, tc.wantSigned)
			}
			if status.Tool != "claude" {
				t.Errorf("tool = %q, want claude", status.Tool)
			}
		})
	}
}

// TestCapabilitiesAdvertisesAILoginClaude is the issue's advertisement
// contract: `hivectl capabilities` names ai_login.claude among its features
// and reports, under feature_availability, whether it is usable on this
// machine.
func TestCapabilitiesAdvertisesAILoginClaude(t *testing.T) {
	server := httptest.NewServer(nil)
	defer server.Close()

	t.Run("available", func(t *testing.T) {
		lookClaudeBinary = func() (string, error) { return "/usr/local/bin/claude", nil }
		t.Cleanup(func() { lookClaudeBinary = defaultLookClaudeBinary })
		stdout, _, err := execute(t, server, "", "capabilities", "-o", "json")
		if err != nil {
			t.Fatalf("capabilities = %v (stdout %s)", err, stdout)
		}
		var view struct {
			Features            []string `json:"features"`
			FeatureAvailability []struct {
				Name      string `json:"name"`
				Available bool   `json:"available"`
				Detail    string `json:"detail"`
			} `json:"feature_availability"`
		}
		if err := json.Unmarshal([]byte(stdout), &view); err != nil {
			t.Fatalf("capabilities stdout is not JSON: %q (%v)", stdout, err)
		}
		if !slices.Contains(view.Features, "ai_login.claude") {
			t.Errorf("capabilities does not list ai_login.claude among features: %s", stdout)
		}
		found := false
		for _, feature := range view.FeatureAvailability {
			if feature.Name == "ai_login.claude" {
				found = true
				if !feature.Available {
					t.Errorf("ai_login.claude available = false, want true (stdout %s)", stdout)
				}
			}
		}
		if !found {
			t.Errorf("capabilities does not report ai_login.claude availability: %s", stdout)
		}
	})

	t.Run("unavailable without the CLI", func(t *testing.T) {
		lookClaudeBinary = func() (string, error) { return "", os.ErrNotExist }
		t.Cleanup(func() { lookClaudeBinary = defaultLookClaudeBinary })
		stdout, _, err := execute(t, server, "", "capabilities", "-o", "json")
		if err != nil {
			t.Fatalf("capabilities = %v (stdout %s)", err, stdout)
		}
		var view struct {
			FeatureAvailability []struct {
				Name      string `json:"name"`
				Available bool   `json:"available"`
			} `json:"feature_availability"`
		}
		if err := json.Unmarshal([]byte(stdout), &view); err != nil {
			t.Fatalf("capabilities stdout is not JSON: %q (%v)", stdout, err)
		}
		for _, feature := range view.FeatureAvailability {
			if feature.Name == "ai_login.claude" && !feature.Available {
				return // reported unavailable: the contract holds
			}
		}
		t.Errorf("capabilities does not report ai_login.claude unavailable: %s", stdout)
	})
}

// TestAILoginClaudeStatusTable pins the human rendering of every state a
// first-run check can meet: --status -o table prints one fixed line per
// state, never JSON.
func TestAILoginClaudeStatusTable(t *testing.T) {
	server := httptest.NewServer(nil)
	defer server.Close()

	now := int64(1_700_000_000_000)
	cases := []struct {
		name  string
		creds string
		want  string
	}{
		{"signed out", "", "Claude Code: not signed in; run 'hivectl ai-login claude -o json' to sign in through a browser link"},
		{"signed in", `{"claudeAiOauth":{"accessToken":"a","expiresAt":1700000600000}}`, "Claude Code: signed in as unknown (expires "},
		{"signed in no expiry", `{"claudeAiOauth":{"accessToken":"a","expiresAt":0}}`, "Claude Code: signed in as unknown (no recorded expiry)"},
		{"expiring", `{"claudeAiOauth":{"accessToken":"a","expiresAt":1700000030000}}`, "Claude Code: signed in as unknown, expiring at "},
		{"expired", `{"claudeAiOauth":{"accessToken":"a","expiresAt":1699999000000}}`, "Claude Code: login expired at "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			creds := filepath.Join(dir, "credentials.json")
			if tc.creds != "" {
				if err := os.WriteFile(creds, []byte(tc.creds), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			newClaudeLogin = func() (*ailogin.ClaudeLogin, error) {
				return &ailogin.ClaudeLogin{
					CredentialsPath: creds,
					AccountPath:     filepath.Join(dir, "claude.json"),
					Now:             func() time.Time { return time.UnixMilli(now) },
				}, nil
			}
			t.Cleanup(func() { newClaudeLogin = defaultNewClaudeLogin })

			stdout, _, err := execute(t, server, "", "ai-login", "claude", "--status", "-o", "table")
			if err != nil {
				t.Fatalf("ai-login claude --status -o table = %v", err)
			}
			if !strings.Contains(stdout, tc.want) {
				t.Errorf("table output = %q, want it to contain %q", stdout, tc.want)
			}
		})
	}
}

func TestAILoginStatusAllTools(t *testing.T) {
	server := httptest.NewServer(nil)
	defer server.Close()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for _, name := range []string{"OPENAI_API_KEY", "GEMINI_API_KEY", "GOOGLE_API_KEY", "ANTHROPIC_API_KEY"} {
		t.Setenv(name, "")
	}
	newClaudeLogin = func() (*ailogin.ClaudeLogin, error) {
		return &ailogin.ClaudeLogin{
			CredentialsPath: filepath.Join(home, "credentials.json"),
			AccountPath:     filepath.Join(home, "claude.json"),
			Now:             func() time.Time { return time.UnixMilli(1_700_000_000_000) },
		}, nil
	}
	t.Cleanup(func() { newClaudeLogin = defaultNewClaudeLogin })

	stdout, _, err := execute(t, server, "", "ai-login", "status", "-o", "json")
	if err != nil {
		t.Fatalf("ai-login status -o json = %v", err)
	}
	var report ailogin.StatusReport
	if err := json.Unmarshal([]byte(stdout), &report); err != nil {
		t.Fatalf("stdout is not JSON: %q (%v)", stdout, err)
	}
	if len(report.Tools) != 3 {
		t.Fatalf("tools = %+v, want claude, codex and gemini", report.Tools)
	}

	table, _, err := execute(t, server, "", "ai-login", "status", "-o", "table")
	if err != nil {
		t.Fatalf("ai-login status -o table = %v", err)
	}
	for _, tool := range []string{"claude", "codex", "gemini"} {
		if !strings.Contains(table, tool) {
			t.Errorf("table %q does not list %s", table, tool)
		}
	}
}
