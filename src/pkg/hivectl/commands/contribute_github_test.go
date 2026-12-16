package commands

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/hivectl"
)

const signInToken = "gho_contributeSignIn42"

// signInEnv isolates the contributor config directory, fakes GitHub's GET
// /user for signInToken with the given scopes, and makes gh unavailable, as
// on a machine that never installed it.
func signInEnv(t *testing.T, scopes string) (string, *httptest.Server) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HIVE_CONTRIBUTOR_CONFIG_DIR", dir)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+signInToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("X-OAuth-Scopes", scopes)
		_, _ = w.Write([]byte(`{"login":"octocat"}`))
	}))
	t.Cleanup(server.Close)
	oldAPI, oldGH := hivectl.GitHubAPIBase, hivectl.RunGH
	t.Cleanup(func() { hivectl.GitHubAPIBase, hivectl.RunGH = oldAPI, oldGH })
	hivectl.GitHubAPIBase = server.URL
	hivectl.RunGH = func(context.Context, ...string) (string, error) {
		return "", errors.New("gh: command not found")
	}
	return dir, server
}

func TestGitHubSignInStoresAVerifiedTokenAndPrintsOnlyTheIdentity(t *testing.T) {
	dir, server := signInEnv(t, "repo, read:org")
	stdout, stderr, err := execute(t, server, signInToken+"\n", "contribute", "github-sign-in", "--stdin", "-o", "json")
	if err != nil {
		t.Fatalf("github-sign-in: %v (stderr %q)", err, stderr)
	}
	assertNoToken(t, "sign-in", signInToken, err, stdout, stderr)
	var got map[string]any
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("stdout is not JSON: %q", stdout)
	}
	want := map[string]any{"ok": true, "login": "octocat", "scopes": []any{"read:org", "repo"}, "expires_at": nil}
	if gotJSON, wantJSON := compactJSON(t, got), compactJSON(t, want); gotJSON != wantJSON {
		t.Fatalf("result = %s, want %s", gotJSON, wantJSON)
	}
	for _, path := range []string{filepath.Join(dir, "gh", "hosts.yml"), filepath.Join(dir, "gh-auth.env")} {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("%s: %v, %v; want mode 0600", path, info, err)
		}
	}

	// With the sign-in stored, the registration and login paths no longer
	// need gh: the production deps resolve identity and token from it.
	deps, err := defaultHivesDeps(5 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if login, err := deps.githubUser(context.Background()); err != nil || login != "octocat" {
		t.Fatalf("githubUser = %q, %v", login, err)
	}
	if token, err := deps.githubToken(context.Background()); err != nil || token != signInToken {
		t.Fatalf("githubToken = %v (token match %v)", err, token == signInToken)
	}
}

func TestGitHubSignInSavesNothingGitHubRefuses(t *testing.T) {
	for name, tc := range map[string]struct {
		scopes, token string
		code          int
	}{
		"revoked token":  {scopes: "repo, read:org", token: "gho_revokedToken", code: ExitAuth},
		"missing scopes": {scopes: "repo", token: signInToken, code: ExitAuth},
	} {
		t.Run(name, func(t *testing.T) {
			dir, server := signInEnv(t, tc.scopes)
			stdout, stderr, err := execute(t, server, tc.token, "contribute", "github-sign-in", "--stdin")
			if err == nil || ExitCode(err) != tc.code {
				t.Fatalf("err = %v (exit %d), want exit %d", err, ExitCode(err), tc.code)
			}
			assertNoToken(t, name, tc.token, err, stdout, stderr)
			if _, statErr := os.Stat(filepath.Join(dir, "gh")); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("a refused token was stored (%v)", statErr)
			}
			if _, statErr := os.Stat(filepath.Join(dir, "gh-auth.env")); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("a refused token reached gh-auth.env (%v)", statErr)
			}
		})
	}
}

func TestGitHubSignInNeverTakesTheTokenFromArgs(t *testing.T) {
	_, server := signInEnv(t, "repo, read:org")
	for _, args := range [][]string{
		{"contribute", "github-sign-in", signInToken},
		{"contribute", "github-sign-in", "--token=" + signInToken},
		{"contribute", "github-sign-in"}, // non-terminal stdin without --stdin
	} {
		stdout, stderr, err := execute(t, server, signInToken, args...)
		if ExitCode(err) != ExitUsage {
			t.Fatalf("%v: err = %v, want usage error", args, err)
		}
		assertNoToken(t, "args", signInToken, err, stdout, stderr)
	}
}

func TestGitHubSignOutRemovesTheStoredSignIn(t *testing.T) {
	dir, server := signInEnv(t, "repo, read:org")
	if _, _, err := execute(t, server, signInToken, "contribute", "github-sign-in", "--stdin"); err != nil {
		t.Fatal(err)
	}
	stdout, _, err := execute(t, server, "", "contribute", "github-sign-out", "-o", "json")
	if err != nil || compactJSON(t, decodeJSON(t, stdout)) != `{"ok":true,"removed":true}` {
		t.Fatalf("sign-out = %q, %v", stdout, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "gh", "hosts.yml")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("hosts.yml survives sign-out: %v", err)
	}
	// Back to gh, which this machine does not have.
	if _, err := hivectl.GitHubToken(context.Background()); err == nil {
		t.Fatal("GitHubToken still answers after sign-out")
	}
	stdout, _, err = execute(t, server, "", "contribute", "github-sign-out", "-o", "json")
	if err != nil || compactJSON(t, decodeJSON(t, stdout)) != `{"ok":true,"removed":false}` {
		t.Fatalf("second sign-out = %q, %v", stdout, err)
	}
}

func TestGitHubSignInRejectsInputThatIsNotOneToken(t *testing.T) {
	for name, input := range map[string]string{
		"empty":            "",
		"only whitespace":  " \n\t",
		"two tokens":       signInToken + " " + signInToken,
		"token over lines": signInToken + "\n" + signInToken,
	} {
		t.Run(name, func(t *testing.T) {
			dir, server := signInEnv(t, "repo, read:org")
			stdout, stderr, err := execute(t, server, input, "contribute", "github-sign-in", "--stdin")
			if ExitCode(err) != ExitUsage {
				t.Fatalf("err = %v (exit %d), want usage error", err, ExitCode(err))
			}
			assertNoToken(t, name, signInToken, err, stdout, stderr)
			if _, statErr := os.Stat(filepath.Join(dir, "gh-auth.env")); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("rejected input was stored (%v)", statErr)
			}
		})
	}
}

func TestGitHubSignInCommandsRejectAnUnknownOutput(t *testing.T) {
	dir, server := signInEnv(t, "repo, read:org")
	for _, args := range [][]string{
		{"-o", "xml", "contribute", "github-sign-in", "--stdin"},
		{"-o", "xml", "contribute", "github-sign-out"},
	} {
		stdout, stderr, err := execute(t, server, signInToken, args...)
		if ExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "invalid --output") {
			t.Fatalf("%v: err = %v, want invalid --output usage error", args, err)
		}
		assertNoToken(t, "output", signInToken, err, stdout, stderr)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "gh-auth.env")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("a token was stored despite the rejected --output (%v)", statErr)
	}
}

func TestGitHubSignInAndOutTableOutput(t *testing.T) {
	_, server := signInEnv(t, "repo, read:org")
	stdout, stderr, err := execute(t, server, signInToken, "contribute", "github-sign-in", "--stdin")
	if err != nil {
		t.Fatalf("github-sign-in: %v (stderr %q)", err, stderr)
	}
	assertNoToken(t, "table sign-in", signInToken, err, stdout, stderr)
	for _, want := range []string{"Signed in to GitHub as octocat", "scopes: read:org, repo", "does not expire", "gh-auth.env"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("sign-in output %q lacks %q", stdout, want)
		}
	}

	for _, want := range []string{"Removed the stored GitHub sign-in", "No stored GitHub sign-in"} {
		stdout, _, err := execute(t, server, "", "contribute", "github-sign-out")
		if err != nil || !strings.Contains(stdout, want) {
			t.Fatalf("sign-out = %q, %v; want %q", stdout, err, want)
		}
	}
}

func compactJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func decodeJSON(t *testing.T, s string) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		t.Fatalf("not JSON: %q", s)
	}
	return out
}
