package ioscan

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// fakeAuthCLI installs a POSIX script that records its argv, env and cwd
// and then runs body.
func fakeAuthCLI(t *testing.T, body string) (bin, rec string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake CLI is a POSIX shell script")
	}
	dir := t.TempDir()
	rec = filepath.Join(dir, "rec")
	if err := os.Mkdir(rec, 0o700); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\n" +
		"printf '%s\\n' \"$@\" > '" + rec + "/argv'\n" +
		"env > '" + rec + "/env'\n" +
		"pwd > '" + rec + "/pwd'\n" +
		body + "\n"
	bin = filepath.Join(dir, "claude")
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin, rec
}

func TestParseClaudeAuthStatus(t *testing.T) {
	cases := map[string]CLIAuthState{
		`{"loggedIn": true, "authMethod": "claude.ai"}`: CLIAuthSignedIn,
		`{"loggedIn": false}`:                           CLIAuthSignedOut,
		"banner\n{\"loggedIn\": false}\n":               CLIAuthSignedOut,
		"":                                              CLIAuthUnknown,
		"Not logged in":                                 CLIAuthUnknown,
		`{"authMethod": "none"}`:                        CLIAuthUnknown,
		`{"loggedIn": "no"}`:                            CLIAuthUnknown,
		`{"loggedIn": false} {"loggedIn": true}`:        CLIAuthUnknown,
	}
	for out, want := range cases {
		if got := parseClaudeAuthStatus(out); got != want {
			t.Errorf("parseClaudeAuthStatus(%q) = %v, want %v", out, got, want)
		}
	}
}

// The check runs the CLI's own read-only status command with the
// classifier's scrubbed environment in an empty directory, and a signed-out
// answer is read from the output even though the CLI exits nonzero.
func TestProbeCLIAuthSignedOut(t *testing.T) {
	t.Setenv("GH_TOKEN", "hive-token-must-not-leak")
	bin, rec := fakeAuthCLI(t, `echo '{"loggedIn": false, "authMethod": "none"}'; exit 1`)
	if got := probeCLIAuth(context.Background(), "claude", bin, 5*time.Second); got != CLIAuthSignedOut {
		t.Fatalf("probe = %v, want CLIAuthSignedOut", got)
	}
	if argv := readRec(t, rec, "argv"); argv != "auth\nstatus\n" {
		t.Errorf("probe argv = %q, want auth status", argv)
	}
	if env := readRec(t, rec, "env"); strings.Contains(env, "GH_TOKEN") {
		t.Errorf("probe leaked a hive token into the CLI env:\n%s", env)
	}
	if pwd := strings.TrimSpace(readRec(t, rec, "pwd")); !strings.Contains(filepath.Base(pwd), "hive-ioscan-auth-") {
		t.Errorf("probe ran in %q, want an empty temp dir", pwd)
	}
}

func TestProbeCLIAuthUnknownCases(t *testing.T) {
	bin, _ := fakeAuthCLI(t, `echo '{"loggedIn": true}'`)
	if got := probeCLIAuth(context.Background(), "claude", bin, 5*time.Second); got != CLIAuthSignedIn {
		t.Fatalf("signed-in probe = %v, want CLIAuthSignedIn", got)
	}
	bin, _ = fakeAuthCLI(t, `echo 'error: unknown command auth' >&2; exit 1`)
	if got := probeCLIAuth(context.Background(), "claude", bin, 5*time.Second); got != CLIAuthUnknown {
		t.Fatalf("unreadable probe = %v, want CLIAuthUnknown", got)
	}
	bin, _ = fakeAuthCLI(t, `echo '{"loggedIn": false}'; exec sleep 30`)
	start := time.Now()
	if got := probeCLIAuth(context.Background(), "claude", bin, 100*time.Millisecond); got != CLIAuthUnknown {
		t.Fatalf("timed-out probe = %v, want CLIAuthUnknown", got)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatal("probe did not honor its timeout")
	}
	if got := probeCLIAuth(context.Background(), "claude", filepath.Join(t.TempDir(), "missing"), time.Second); got != CLIAuthUnknown {
		t.Fatalf("missing binary = %v, want CLIAuthUnknown", got)
	}
	// Backends with no sign-in check keep today's behaviour.
	for _, b := range []string{"copilot", "omp", "codex", ""} {
		if got := ProbeCLIAuth(context.Background(), b); got != CLIAuthUnknown {
			t.Errorf("ProbeCLIAuth(%q) = %v, want CLIAuthUnknown", b, got)
		}
	}
}
