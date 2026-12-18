package hivectl

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const signInTestToken = "gho_signInTestToken123"

// fakeGitHubUser serves GET /user for signInTestToken with the given scopes
// header and answers 401 to any other token. It points GitHubAPIBase at
// itself for the test.
func fakeGitHubUser(t *testing.T, scopes string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/user" || r.Method != http.MethodGet {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer "+signInTestToken {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"message":"Bad credentials"}`))
			return
		}
		w.Header().Set("X-OAuth-Scopes", scopes)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"login":"octocat","id":1}`))
	}))
	t.Cleanup(server.Close)
	old := GitHubAPIBase
	GitHubAPIBase = server.URL
	t.Cleanup(func() { GitHubAPIBase = old })
	return server
}

// failGH makes any gh invocation fail the test: the stored sign-in must stand
// in for gh entirely on a machine that does not have it.
func failGH(t *testing.T) {
	t.Helper()
	old := RunGH
	t.Cleanup(func() { RunGH = old })
	RunGH = func(_ context.Context, args ...string) (string, error) {
		t.Errorf("gh must not run when a sign-in is stored: %v", args)
		return "", errors.New("gh: command not found")
	}
}

func TestVerifyGitHubTokenAcceptsRequiredScopes(t *testing.T) {
	fakeGitHubUser(t, "workflow, repo, read:org")
	got, err := VerifyGitHubToken(context.Background(), signInTestToken)
	if err != nil {
		t.Fatalf("VerifyGitHubToken: %v", err)
	}
	if !got.OK || got.Login != "octocat" || strings.Join(got.Scopes, ",") != "read:org,repo,workflow" || got.ExpiresAt != nil {
		t.Fatalf("result = %+v", got)
	}
}

func TestVerifyGitHubTokenReportsExpiry(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-OAuth-Scopes", "repo, admin:org")
		w.Header().Set("GitHub-Authentication-Token-Expiration", "2027-01-02 03:04:05 UTC")
		_, _ = w.Write([]byte(`{"login":"octocat"}`))
	}))
	defer server.Close()
	old := GitHubAPIBase
	GitHubAPIBase = server.URL
	t.Cleanup(func() { GitHubAPIBase = old })

	// admin:org includes read:org in GitHub's scope hierarchy.
	got, err := VerifyGitHubToken(context.Background(), signInTestToken)
	if err != nil {
		t.Fatalf("VerifyGitHubToken: %v", err)
	}
	if got.ExpiresAt == nil || got.ExpiresAt.Format("2006-01-02T15:04:05Z07:00") != "2027-01-02T03:04:05Z" {
		t.Fatalf("expires_at = %v", got.ExpiresAt)
	}
}

func TestVerifyGitHubTokenRejectsMissingScopes(t *testing.T) {
	fakeGitHubUser(t, "repo")
	_, err := VerifyGitHubToken(context.Background(), signInTestToken)
	var missing *MissingGitHubScopesError
	if !errors.As(err, &missing) || strings.Join(missing.Missing, ",") != "read:org" {
		t.Fatalf("err = %v, want missing read:org", err)
	}
	if strings.Contains(err.Error(), signInTestToken) {
		t.Fatalf("error echoes the token: %v", err)
	}
}

func TestVerifyGitHubTokenRejectsBadToken(t *testing.T) {
	fakeGitHubUser(t, "repo, read:org")
	if _, err := VerifyGitHubToken(context.Background(), "gho_revoked"); !errors.Is(err, ErrGitHubSignInRejected) {
		t.Fatalf("err = %v, want ErrGitHubSignInRejected", err)
	}
}

func TestSaveGitHubSignInIsOwnerOnlyAndReadable(t *testing.T) {
	store := NewProfileStore(t.TempDir())
	if err := store.SaveGitHubSignIn("octocat", signInTestToken); err != nil {
		t.Fatalf("SaveGitHubSignIn: %v", err)
	}
	for path, want := range map[string]os.FileMode{
		store.GitHubSignInDir():                             0o700,
		filepath.Join(store.GitHubSignInDir(), "hosts.yml"): 0o600,
		store.GitHubAuthEnvPath():                           0o600,
	} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat %s: %v", path, err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Errorf("%s mode = %o, want %o", path, got, want)
		}
	}
	env, err := os.ReadFile(store.GitHubAuthEnvPath())
	if err != nil || string(env) != "GH_TOKEN="+signInTestToken+"\n" {
		t.Fatalf("gh-auth.env = %q, %v", env, err)
	}
	stored, err := store.LoadGitHubSignIn()
	if err != nil || stored == nil || stored.Login != "octocat" || stored.Token != signInTestToken {
		t.Fatalf("LoadGitHubSignIn = %+v, %v", stored, err)
	}
	hosts, _ := os.ReadFile(filepath.Join(store.GitHubSignInDir(), "hosts.yml"))
	for _, want := range []string{"github.com:", "oauth_token: " + signInTestToken, "user: octocat", "git_protocol: https"} {
		if !strings.Contains(string(hosts), want) {
			t.Errorf("hosts.yml lacks %q:\n%s", want, hosts)
		}
	}
}

func TestRemoveGitHubSignIn(t *testing.T) {
	store := NewProfileStore(t.TempDir())
	if removed, err := store.RemoveGitHubSignIn(); err != nil || removed {
		t.Fatalf("remove with nothing stored = %v, %v", removed, err)
	}
	if err := store.SaveGitHubSignIn("octocat", signInTestToken); err != nil {
		t.Fatal(err)
	}
	if removed, err := store.RemoveGitHubSignIn(); err != nil || !removed {
		t.Fatalf("remove = %v, %v", removed, err)
	}
	for _, path := range []string{store.GitHubSignInDir(), store.GitHubAuthEnvPath()} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s still exists after sign-out (%v)", path, err)
		}
	}
	if stored, err := store.LoadGitHubSignIn(); stored != nil || err != nil {
		t.Fatalf("after sign-out LoadGitHubSignIn = %+v, %v", stored, err)
	}
}

func TestGitHubSignOutRestoresSetupCredentialsAfterSigningInAgain(t *testing.T) {
	store := NewProfileStore(t.TempDir())
	const setup = "GH_TOKEN=gho_from_setup\n"
	if err := os.WriteFile(store.GitHubAuthEnvPath(), []byte(setup), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{signInTestToken, "gho_second_signin"} {
		if err := store.SaveGitHubSignIn("octocat", token); err != nil {
			t.Fatal(err)
		}
	}
	if removed, err := store.RemoveGitHubSignIn(); err != nil || !removed {
		t.Fatalf("remove = %v, %v", removed, err)
	}
	if env, err := os.ReadFile(store.GitHubAuthEnvPath()); err != nil || string(env) != setup {
		t.Fatalf("gh-auth.env = %q, %v; want the setup credentials", env, err)
	}
	if _, err := os.Stat(store.GitHubSignInDir()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("sign-in directory was not removed: %v", err)
	}
}

func TestSaveGitHubSignInRejectsUnsafeTokenBeforeWriting(t *testing.T) {
	store := NewProfileStore(t.TempDir())
	for _, token := range []string{"", "gho_a b", "gho_a\nsecond_line", "gho_a\u00a0b", "gho_a;second_word"} {
		if err := store.SaveGitHubSignIn("octocat", token); !errors.Is(err, ErrGitHubSignInRejected) {
			t.Fatalf("SaveGitHubSignIn accepted invalid input: %v", err)
		}
	}
	for _, path := range []string{store.GitHubSignInDir(), store.GitHubAuthEnvPath()} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("invalid input wrote %s: %v", path, err)
		}
	}
}

// A gh-auth.env that contribute-setup later rewrote from gh belongs to that
// flow; sign-out must not delete it.
func TestRemoveGitHubSignInKeepsAForeignGHAuthEnv(t *testing.T) {
	store := NewProfileStore(t.TempDir())
	if err := store.SaveGitHubSignIn("octocat", signInTestToken); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store.GitHubAuthEnvPath(), []byte("GH_TOKEN=gho_fromGH\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RemoveGitHubSignIn(); err != nil {
		t.Fatal(err)
	}
	if env, err := os.ReadFile(store.GitHubAuthEnvPath()); err != nil || string(env) != "GH_TOKEN=gho_fromGH\n" {
		t.Fatalf("gh-auth.env = %q, %v; want it untouched", env, err)
	}
}

func TestGitHubLoginAndTokenUseStoredSignInWithoutGH(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HIVE_CONTRIBUTOR_CONFIG_DIR", dir)
	fakeGitHubUser(t, "repo, read:org")
	failGH(t)
	if err := NewProfileStore(dir).SaveGitHubSignIn("octocat", signInTestToken); err != nil {
		t.Fatal(err)
	}
	if login, err := GitHubLogin(context.Background()); err != nil || login != "octocat" {
		t.Fatalf("GitHubLogin = %q, %v", login, err)
	}
	if token, err := GitHubToken(context.Background()); err != nil || token != signInTestToken {
		t.Fatalf("GitHubToken = %q, %v", token, err)
	}
}

// A stored token GitHub no longer accepts is the GitHub login hold, with both
// ways forward named — never a silent fallback to a different gh identity.
func TestGitHubLoginReportsARevokedStoredSignInAsTheLoginHold(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HIVE_CONTRIBUTOR_CONFIG_DIR", dir)
	fakeGitHubUser(t, "repo, read:org")
	failGH(t)
	if err := NewProfileStore(dir).SaveGitHubSignIn("octocat", "gho_revoked"); err != nil {
		t.Fatal(err)
	}
	_, err := GitHubLogin(context.Background())
	if !errors.Is(err, ErrGitHubSignInRejected) {
		t.Fatalf("err = %v, want ErrGitHubSignInRejected", err)
	}
	for _, want := range []string{"GitHub login hold", "github-sign-in --stdin", "github-sign-out"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error lacks %q: %v", want, err)
		}
	}
	if strings.Contains(err.Error(), "gho_revoked") {
		t.Fatalf("error echoes the token: %v", err)
	}
}

func TestForgetInstanceCredentialsRemovesTheSignInCopy(t *testing.T) {
	store := NewProfileStore(t.TempDir())
	instance := store.InstanceStore("acme")
	if err := instance.SaveGitHubSignIn("octocat", signInTestToken); err != nil {
		t.Fatal(err)
	}
	if err := store.ForgetInstanceCredentials("acme"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(instance.GitHubSignInDir()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("instance sign-in survives: %v", err)
	}
}

func TestGitHubSignInSaveAndRemoveWaitForTheProfileLock(t *testing.T) {
	store := NewProfileStore(t.TempDir())
	unlock, err := store.lock()
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 2)
	go func() { done <- store.SaveGitHubSignIn("octocat", signInTestToken) }()
	go func() { _, err := store.RemoveGitHubSignIn(); done <- err }()
	select {
	case err := <-done:
		t.Fatalf("a sign-in change finished while the profile lock was held (err=%v)", err)
	case <-time.After(200 * time.Millisecond):
	}
	if _, err := os.Stat(store.GitHubAuthEnvPath()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("gh-auth.env written while the lock was held (%v)", err)
	}
	unlock()
	for i := 0; i < 2; i++ {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("sign-in change did not finish after the lock was released")
		}
	}
}
