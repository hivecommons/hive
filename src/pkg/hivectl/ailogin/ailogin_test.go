package ailogin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeClaudeLogin writes a claude CLI stand-in that reproduces the byte-exact
// output shape of `claude auth login` without a terminal (verified against
// Claude Code 2.1.334): the OSC-8 hyperlink whose parameter and visible text
// carry the same URL, then the pasted-code prompt with no trailing newline.
// On the correct code it writes a credential and account file where the
// launcher stages from and exits 0; on anything else it exits 1.
func fakeClaudeLogin(t *testing.T, dir, url, wantCode string, expiresAt int64, accountEmail string) *ClaudeLogin {
	t.Helper()
	creds := filepath.Join(dir, "credentials.json")
	account := filepath.Join(dir, "claude.json")
	script := filepath.Join(dir, "claude")
	body := fmt.Sprintf(`#!/bin/sh
printf 'Opening browser to sign in…\n'
printf 'If the browser didn'"'"'t open, visit:\n'
printf '\033]8;;%%s\007%%s\033]8;;\007\n' %q %q
printf 'Paste code here if prompted > '
read code
# The code is never echoed.
if [ "$code" != %q ]; then
  echo "sign-in failed: rejected code $code" >&2
  exit 1
fi
mkdir -p "$(dirname %q)"
printf '{"claudeAiOauth":{"accessToken":"ac-cesstoken","expiresAt":%d,"refreshToken":"re-freshtoken"}}' > %q
printf '{"oauthAccount":{"emailAddress":%q}}' > %q
printf 'Signed in\n'
exit 0
`, url, url, wantCode, creds, expiresAt, creds, accountEmail, account)
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return &ClaudeLogin{
		Binary:          script,
		CredentialsPath: creds,
		AccountPath:     account,
		Now:             func() time.Time { return time.UnixMilli(1_700_000_000_000) },
	}
}

// collectEvents records every emitted event, both as an Event and as the
// exact JSON line a client would see.
type collectEvents struct {
	events []Event
	lines  []string
}

func (c *collectEvents) emit(event Event) error {
	c.events = append(c.events, event)
	data, err := json.Marshal(event)
	if err != nil {
		return err
	}
	c.lines = append(c.lines, string(data))
	return nil
}

func TestRunStreamsURLNeedsCodeAndDoneInputs(t *testing.T) {
	dir := t.TempDir()
	const url = "https://claude.ai/oauth/authorize?z-abc123"
	const code = "7Q4X-9MZK"
	login := fakeClaudeLogin(t, dir, url, code, 1_700_000_600_000, "user@example.com")

	var stream collectEvents
	result, err := login.Run(context.Background(), strings.NewReader(code+"\n"), stream.emit)
	if err != nil {
		t.Fatalf("Run() = %v (stream %v)", err, stream.lines)
	}

	if len(stream.events) != 2 {
		t.Fatalf("emitted %d events, want open_url and need_code: %v", len(stream.events), stream.lines)
	}
	if stream.events[0].Event != EventOpenURL || stream.events[0].URL != url {
		t.Errorf("first event = %+v, want open_url with %q", stream.events[0], url)
	}
	if stream.events[1].Event != EventNeedCode {
		t.Errorf("second event = %+v, want need_code", stream.events[1])
	}

	if !result.OK {
		t.Errorf("result.OK = false, want true")
	}
	if result.Account != "user@example.com" {
		t.Errorf("result.Account = %q, want user@example.com", result.Account)
	}
	wantExpiry := time.UnixMilli(1_700_000_600_000).UTC().Format(time.RFC3339)
	if result.ExpiresAt != wantExpiry {
		t.Errorf("result.ExpiresAt = %q, want %q", result.ExpiresAt, wantExpiry)
	}
}

// TestRunNeverLeaksTheCode is the contract's safety half: the pasted code
// appears nowhere in the event stream — not as an event field, not inside any
// JSON line — because a client's log of the stream must never hold it.
func TestRunNeverLeaksTheCode(t *testing.T) {
	dir := t.TempDir()
	const code = "S3CRET-CODE"
	login := fakeClaudeLogin(t, dir, "https://claude.ai/oauth/authorize?z-x", code, 0, "user@example.com")

	var stream collectEvents
	if _, err := login.Run(context.Background(), strings.NewReader(code+"\n"), stream.emit); err != nil {
		t.Fatalf("Run() = %v (stream %v)", err, stream.lines)
	}
	for i, line := range stream.lines {
		if strings.Contains(line, code) {
			t.Errorf("event line %d leaks the sign-in code: %s", i, line)
		}
	}
}

func TestRunWrongCodeFails(t *testing.T) {
	dir := t.TempDir()
	login := fakeClaudeLogin(t, dir, "https://claude.ai/oauth/authorize?z-x", "right-code", 0, "user@example.com")

	var stream collectEvents
	result, err := login.Run(context.Background(), strings.NewReader("wrong-code\n"), stream.emit)
	if err == nil {
		t.Fatalf("Run() with the wrong code = nil error, want failure (result %+v)", result)
	}
	var loginErr *LoginError
	if !errors.As(err, &loginErr) {
		t.Fatalf("Run() error = %T, want *LoginError", err)
	}
	if loginErr.Summary != "claude auth login did not complete" {
		t.Errorf("Summary = %q, want the fixed did-not-complete wording", loginErr.Summary)
	}
	if result.OK {
		t.Errorf("result.OK = true, want false")
	}
}

// TestRunWrongCodeNeverLeaksInDetail is the stderr half of the code
// contract: the fake CLI echoes the rejected code on stderr, and Detail is
// the only place child stderr reaches an operator's terminal, so neither
// Detail nor Error() may carry the pasted value.
func TestRunWrongCodeNeverLeaksInDetail(t *testing.T) {
	dir := t.TempDir()
	login := fakeClaudeLogin(t, dir, "https://claude.ai/oauth/authorize?z-x", "right-code", 0, "user@example.com")

	var stream collectEvents
	_, err := login.Run(context.Background(), strings.NewReader("wrong-code\n"), stream.emit)
	if err == nil {
		t.Fatal("Run() with the wrong code = nil error, want failure")
	}
	var loginErr *LoginError
	if !errors.As(err, &loginErr) {
		t.Fatalf("Run() error = %T, want *LoginError", err)
	}
	if strings.Contains(loginErr.Detail, "wrong-code") {
		t.Errorf("Detail leaks the pasted code: %q", loginErr.Detail)
	}
	if strings.Contains(err.Error(), "wrong-code") {
		t.Errorf("Error() leaks the pasted code: %q", err.Error())
	}
	if !strings.Contains(loginErr.Detail, "[REDACTED]") {
		t.Errorf("Detail = %q, want the rejected-code echo scrubbed to [REDACTED]", loginErr.Detail)
	}
}

// TestRunMissingCodeFailsClosed checks the need_code path when the client
// provides nothing: the child is killed and the failure names the missing
// code, without hanging on a closed stdin.
func TestRunMissingCodeFailsClosed(t *testing.T) {
	dir := t.TempDir()
	login := fakeClaudeLogin(t, dir, "https://claude.ai/oauth/authorize?z-x", "any", 0, "user@example.com")

	var stream collectEvents
	_, err := login.Run(context.Background(), strings.NewReader(""), stream.emit)
	if err == nil {
		t.Fatal("Run() with no code on stdin = nil error, want failure")
	}
	var loginErr *LoginError
	if !errors.As(err, &loginErr) || loginErr.Summary != "the sign-in code was not provided on stdin after need_code" {
		t.Fatalf("Run() error = %v, want the missing-code LoginError", err)
	}
}

func TestRunBinaryMissing(t *testing.T) {
	login := &ClaudeLogin{
		Binary:          filepath.Join(t.TempDir(), "no-such-claude"),
		CredentialsPath: filepath.Join(t.TempDir(), "credentials.json"),
	}
	var stream collectEvents
	_, err := login.Run(context.Background(), strings.NewReader(""), stream.emit)
	if err == nil {
		t.Fatal("Run() with a missing binary = nil error, want failure")
	}
	if len(stream.events) != 0 {
		t.Errorf("emitted events for a missing binary: %v", stream.lines)
	}
}

// TestRunNoURLPrinted covers a claude CLI that exits without printing the
// authorize URL: the failure says so instead of reporting success.
func TestRunNoURLPrinted(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "claude")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho 'already signed in'\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	login := &ClaudeLogin{
		Binary:          script,
		CredentialsPath: filepath.Join(dir, "credentials.json"),
		AccountPath:     filepath.Join(dir, "claude.json"),
	}
	var stream collectEvents
	_, err := login.Run(context.Background(), strings.NewReader(""), stream.emit)
	if err == nil {
		t.Fatal("Run() without a URL = nil error, want failure")
	}
	var loginErr *LoginError
	if !errors.As(err, &loginErr) || !strings.Contains(loginErr.Summary, "without printing a sign-in URL") {
		t.Fatalf("Run() error = %v, want the no-URL LoginError", err)
	}
}

func TestStatusStates(t *testing.T) {
	now := time.UnixMilli(1_700_000_000_000)
	cases := []struct {
		name        string
		credentials string
		account     string
		wantState   string
		wantSigned  bool
	}{
		{
			name:       "no file",
			wantState:  StateSignedOut,
			wantSigned: false,
		},
		{
			name:        "no login in file",
			credentials: `{}`,
			wantState:   StateSignedOut,
			wantSigned:  false,
		},
		{
			name:        "unexpired",
			credentials: `{"claudeAiOauth":{"accessToken":"a","expiresAt":1700000600000,"refreshToken":"r"}}`,
			wantState:   StateSignedIn,
			wantSigned:  true,
		},
		{
			name:        "inside warning window",
			credentials: `{"claudeAiOauth":{"accessToken":"a","expiresAt":1700000030000}}`,
			wantState:   StateExpiring,
			wantSigned:  true,
		},
		{
			name:        "past expiry",
			credentials: `{"claudeAiOauth":{"accessToken":"a","expiresAt":1699999000000}}`,
			wantState:   StateExpired,
			wantSigned:  false,
		},
		{
			name:        "no recorded expiry",
			credentials: `{"claudeAiOauth":{"accessToken":"a","expiresAt":0,"refreshToken":"r"}}`,
			wantState:   StateSignedIn,
			wantSigned:  true,
		},
		{
			name:        "unparsable file",
			credentials: `not json`,
			wantState:   StateSignedOut,
			wantSigned:  false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			creds := filepath.Join(dir, "credentials.json")
			if tc.credentials != "" {
				if err := os.WriteFile(creds, []byte(tc.credentials), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			account := ""
			if tc.wantSigned {
				account = filepath.Join(dir, "claude.json")
				if err := os.WriteFile(account, []byte(`{"oauthAccount":{"emailAddress":"user@example.com"}}`), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			login := &ClaudeLogin{
				CredentialsPath: creds,
				AccountPath:     filepath.Join(dir, "claude.json"),
				Now:             func() time.Time { return now },
			}
			status := login.Status()
			if status.State != tc.wantState {
				t.Errorf("State = %q, want %q", status.State, tc.wantState)
			}
			if status.SignedIn != tc.wantSigned {
				t.Errorf("SignedIn = %v, want %v", status.SignedIn, tc.wantSigned)
			}
			if tc.wantSigned && status.Account != "user@example.com" {
				t.Errorf("Account = %q, want user@example.com", status.Account)
			}
		})
	}
}

func TestStatusRefreshableAndExpiry(t *testing.T) {
	dir := t.TempDir()
	creds := filepath.Join(dir, "credentials.json")
	if err := os.WriteFile(creds, []byte(`{"claudeAiOauth":{"accessToken":"a","expiresAt":1700000600000,"refreshToken":"r"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	login := &ClaudeLogin{
		CredentialsPath: creds,
		AccountPath:     filepath.Join(dir, "claude.json"),
		Now:             func() time.Time { return time.UnixMilli(1_700_000_000_000) },
	}
	status := login.Status()
	if !status.Refreshable {
		t.Error("Refreshable = false, want true with a refresh token present")
	}
	want := time.UnixMilli(1_700_000_600_000).UTC().Format(time.RFC3339)
	if status.ExpiresAt != want {
		t.Errorf("ExpiresAt = %q, want %q", status.ExpiresAt, want)
	}
}
