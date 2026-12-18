package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// contributorIdentityConfig writes a loadable hive.yaml with the shared
// contributor identity and two per-contributor identities on my-org/repo-a,
// and points the config package's PVC layers at a temp dir so a save stays
// inside the test.
func contributorIdentityConfig(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	oldRuntime, oldOverlay := config.RuntimeConfigFile, config.DashboardOverlayFile
	config.RuntimeConfigFile, config.DashboardOverlayFile = filepath.Join(dir, "hive.yaml.runtime"), filepath.Join(dir, "hive.yaml.dashboard")
	t.Cleanup(func() { config.RuntimeConfigFile, config.DashboardOverlayFile = oldRuntime, oldOverlay })
	path := writeCheckConfig(t, nil)
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	body = append(body, []byte(`
forgejo:
  forgejo_url: https://forgejo.example.com
  login: hive-bot
  integration:
    issuer: https://keys.example.com
    key_file: `+filepath.Join(dir, "forgejo-jwt.pem")+`
    audiences:
      advisor: "aud-advisor"
    contributor_login: relay-bot
    contributor_audiences:
      "my-org/repo-a": "aud-shared"
    contributor_identities:
      alice:
        login: alice-fj
        audiences:
          "my-org/repo-a": "aud-alice"
      bob:
        login: bob-fj
        audiences:
          "my-org/repo-a": "aud-bob"
`)...)
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// fakeIdentityMinter stands in for the mint and Forgejo check: it records
// each identity and refuses the audiences in refuse.
type fakeIdentityMinter struct {
	calls  []contributorIdentity
	refuse map[string]error
}

func (f *fakeIdentityMinter) mint(_ context.Context, _ *config.Config, id contributorIdentity) (string, error) {
	f.calls = append(f.calls, id)
	if err := f.refuse[id.Audience]; err != nil {
		return "", err
	}
	return "jwt-" + id.Audience, nil
}

func runContributorIdentity(m *fakeIdentityMinter, args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := runForgeContributorIdentity(args, &stdout, &stderr, m.mint)
	return code, stdout.String(), stderr.String()
}

// loadedIdentity resolves contributor on repo from the config file as the hub
// would after the next reload.
func loadedIdentity(t *testing.T, path, repo, contributor string) (login, audience string, mapped bool, err error) {
	t.Helper()
	cfg, loadErr := config.LoadWithDashboardOverlay(path)
	if loadErr != nil {
		t.Fatalf("reload %s: %v", path, loadErr)
	}
	return cfg.Forgejo.Integration.ContributorIdentityFor(repo, contributor)
}

func TestForgeContributorIdentityCheckReportsEachCredential(t *testing.T) {
	path := contributorIdentityConfig(t)
	m := &fakeIdentityMinter{refuse: map[string]error{"aud-bob": errors.New(`forgejo contributor credential does not act as contributor_login "bob-fj"`)}}
	code, out, _ := runContributorIdentity(m, "check", "-config", path)
	if code != 1 {
		t.Fatalf("check with a refused credential = %d, want 1\n%s", code, out)
	}
	for _, want := range []string{
		"ok       alice -> alice-fj on my-org/repo-a, audience aud-alice\n",
		`refused  bob -> bob-fj on my-org/repo-a, audience aud-bob: forgejo contributor credential does not act as contributor_login "bob-fj"`,
		"ok       (shared) -> relay-bot on my-org/repo-a, audience aud-shared\n",
		"3 checked, 1 refused\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("check output lacks %q:\n%s", want, out)
		}
	}
	var logins []string
	for _, id := range m.calls {
		logins = append(logins, id.Login)
	}
	if got := strings.Join(logins, ","); got != "alice-fj,bob-fj,relay-bot" {
		t.Errorf("checked logins %s, want every configured credential", got)
	}

	// A candidate audience is checked for the contributor's mapped user
	// before it is put in the config, and nothing else is minted.
	m = &fakeIdentityMinter{}
	code, out, _ = runContributorIdentity(m, "check", "-config", path, "-contributor", "Bob", "-repo", "my-org/repo-a", "-audience", "aud-bob-2")
	if want := (contributorIdentity{Contributor: "bob", Login: "bob-fj", Repo: "my-org/repo-a", Audience: "aud-bob-2"}); code != 0 || len(m.calls) != 1 || m.calls[0] != want {
		t.Errorf("check -audience for Bob = %d, calls %+v, want only %+v\n%s", code, m.calls, want, out)
	}
}

// TestContributorIdentityRowsResolveLikeTheHub: check -contributor reports
// what the hub would mint for that contributor on each repository, so a
// mapped contributor without an audience for a repository shows as refused
// rather than as the shared identity.
func TestContributorIdentityRowsResolveLikeTheHub(t *testing.T) {
	cfg := &config.Config{}
	cfg.Project.Org = "org"
	cfg.Project.Forge = config.ForgeForgejo
	cfg.Project.Repos = []string{"one", "two"}
	cfg.Forgejo.URL = "https://forge.example"
	cfg.Forgejo.Login = "hive-bot"
	cfg.Forgejo.Integration = &config.ForgejoIntegrationConfig{
		Issuer:               "https://keys.example",
		KeyFile:              "/keys/forgejo.pem",
		ContributorLogin:     "relay-bot",
		ContributorAudiences: map[string]string{"org/one": "aud-shared-one", "org/two": "aud-shared-two"},
		ContributorIdentities: map[string]config.ForgejoContributorIdentityConfig{
			"Alice": {Login: "alice-fj", Audiences: map[string]string{"org/one": "aud-alice-one"}},
		},
	}

	rows := contributorIdentityRows(cfg, "alice", "")
	if len(rows) != 2 {
		t.Fatalf("rows for alice = %+v, want org/one and org/two", rows)
	}
	if want := (contributorIdentity{Contributor: "Alice", Login: "alice-fj", Repo: "org/one", Audience: "aud-alice-one"}); rows[0].id != want || rows[0].refused != nil {
		t.Errorf("alice on org/one = %+v (%v), want %+v", rows[0].id, rows[0].refused, want)
	}
	if rows[1].id.Repo != "org/two" || rows[1].refused == nil || rows[1].id.Audience != "" || rows[1].id.Login != "alice-fj" {
		t.Errorf("alice on org/two = %+v (%v), want refused: a mapped contributor never falls back to the shared login", rows[1].id, rows[1].refused)
	}

	rows = contributorIdentityRows(cfg, "bob", "org/two")
	if want := (contributorIdentity{Contributor: "bob", Shared: true, Login: "relay-bot", Repo: "org/two", Audience: "aud-shared-two"}); len(rows) != 1 || rows[0].id != want || rows[0].refused != nil {
		t.Errorf("unmapped bob on org/two = %+v, want the shared identity %+v", rows, want)
	}
	cfg.Forgejo.Integration.RequireContributorIdentity = true
	if rows = contributorIdentityRows(cfg, "bob", "org/two"); len(rows) != 1 || rows[0].refused == nil {
		t.Errorf("unmapped bob under require_contributor_identity = %+v, want refused", rows)
	}
}

func TestForgeContributorIdentitySetRotatesAfterCheck(t *testing.T) {
	path := contributorIdentityConfig(t)
	m := &fakeIdentityMinter{}
	code, out, errOut := runContributorIdentity(m, "set", "-config", path, "-contributor", "ALICE", "-repo", "my-org/repo-a", "-audience", "aud-alice-2")
	if code != 0 {
		t.Fatalf("set = %d\nstdout: %s\nstderr: %s", code, out, errOut)
	}
	if want := (contributorIdentity{Contributor: "alice", Login: "alice-fj", Repo: "my-org/repo-a", Audience: "aud-alice-2"}); len(m.calls) != 1 || m.calls[0] != want {
		t.Errorf("checked %+v before writing, want %+v", m.calls, want)
	}
	if !strings.Contains(out, "replaced audience aud-alice:") {
		t.Errorf("set does not name the replaced audience to delete:\n%s", out)
	}
	if login, aud, mapped, err := loadedIdentity(t, path, "my-org/repo-a", "alice"); login != "alice-fj" || aud != "aud-alice-2" || !mapped || err != nil {
		t.Errorf("alice after set = %s %s mapped=%v err=%v, want alice-fj with aud-alice-2", login, aud, mapped, err)
	}
	if _, aud, _, _ := loadedIdentity(t, path, "my-org/repo-a", "bob"); aud != "aud-bob" {
		t.Errorf("bob's audience = %s after setting alice's, want aud-bob unchanged", aud)
	}

	// A contributor with no entry needs its Forgejo user named.
	if code, _, errOut := runContributorIdentity(m, "set", "-config", path, "-contributor", "carol", "-repo", "my-org/repo-a", "-audience", "aud-carol"); code != 1 || !strings.Contains(errOut, "-login") {
		t.Errorf("set for an unmapped contributor without -login = %d, stderr %q", code, errOut)
	}
	if code, out, errOut := runContributorIdentity(m, "set", "-config", path, "-contributor", "carol", "-repo", "my-org/repo-a", "-audience", "aud-carol", "-login", "carol-fj"); code != 0 {
		t.Fatalf("set for carol = %d\nstdout: %s\nstderr: %s", code, out, errOut)
	}
	if login, aud, mapped, err := loadedIdentity(t, path, "my-org/repo-a", "carol"); login != "carol-fj" || aud != "aud-carol" || !mapped || err != nil {
		t.Errorf("carol after set = %s %s mapped=%v err=%v", login, aud, mapped, err)
	}
}

// TestForgeContributorIdentitySetWritesNothingOnRefusal: the config is
// written only for an audience whose credential passed the hub's checks and
// whose config is valid.
func TestForgeContributorIdentitySetWritesNothingOnRefusal(t *testing.T) {
	path := contributorIdentityConfig(t)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	unchanged := func(what string) {
		t.Helper()
		after, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(before, after) {
			t.Errorf("%s rewrote the config", what)
		}
	}

	m := &fakeIdentityMinter{refuse: map[string]error{"aud-wide": errors.New("forgejo contributor credential is not limited to its repository")}}
	if code, out, _ := runContributorIdentity(m, "set", "-config", path, "-contributor", "alice", "-repo", "my-org/repo-a", "-audience", "aud-wide"); code != 1 || !strings.Contains(out, "refused") {
		t.Errorf("set of a refused credential = %d\n%s", code, out)
	}
	unchanged("a refused credential")

	// bob's audience passes the (fake) check but is another integration's.
	if code, _, errOut := runContributorIdentity(m, "set", "-config", path, "-contributor", "alice", "-repo", "my-org/repo-a", "-audience", "aud-bob"); code != 1 || !strings.Contains(errOut, "invalid") {
		t.Errorf("set of an audience bob already uses = %d, stderr %q", code, errOut)
	}
	unchanged("a duplicate audience")

	// alice's other audiences belong to alice-fj's integrations.
	m.calls = nil
	if code, _, errOut := runContributorIdentity(m, "set", "-config", path, "-contributor", "alice", "-repo", "my-org/repo-a", "-audience", "aud-new", "-login", "mallory-fj"); code != 1 || len(m.calls) != 0 || !strings.Contains(errOut, "alice-fj") {
		t.Errorf("moving alice to another Forgejo user = %d (%d checks), stderr %q", code, len(m.calls), errOut)
	}
	unchanged("a changed Forgejo user")
}

func TestForgeContributorIdentityRemove(t *testing.T) {
	path := contributorIdentityConfig(t)
	m := &fakeIdentityMinter{}

	code, out, errOut := runContributorIdentity(m, "remove", "-config", path, "-contributor", "alice", "-repo", "my-org/repo-a")
	if code != 0 || !strings.Contains(out, "aud-alice") {
		t.Fatalf("remove alice's audience = %d\nstdout: %s\nstderr: %s", code, out, errOut)
	}
	// Still mapped, so refused on the repository instead of demoted to the
	// shared contributor_login.
	if _, _, mapped, err := loadedIdentity(t, path, "my-org/repo-a", "alice"); !mapped || err == nil {
		t.Errorf("alice after removing her audience: mapped=%v err=%v, want mapped and refused", mapped, err)
	}

	code, out, errOut = runContributorIdentity(m, "remove", "-config", path, "-contributor", "bob")
	if code != 0 || !strings.Contains(out, "aud-bob") || !strings.Contains(out, "shared contributor_login") {
		t.Fatalf("remove bob = %d\nstdout: %s\nstderr: %s", code, out, errOut)
	}
	if _, _, mapped, err := loadedIdentity(t, path, "my-org/repo-a", "bob"); mapped || err != nil {
		t.Errorf("bob after removal: mapped=%v err=%v, want the shared identity", mapped, err)
	}
	if code, _, _ := runContributorIdentity(m, "remove", "-config", path, "-contributor", "bob"); code != 1 {
		t.Errorf("removing an unmapped contributor = %d, want 1", code)
	}
	if len(m.calls) != 0 {
		t.Errorf("remove minted credentials: %+v", m.calls)
	}
}

func TestForgeContributorIdentityUsage(t *testing.T) {
	for _, args := range [][]string{
		nil,
		{"list"},
		{"check", "extra"},
		{"check", "-login", "alice-fj"},
		{"check", "-audience", "aud", "-contributor", "alice"},
		{"set", "-contributor", "alice", "-repo", "my-org/repo-a"},
		{"remove"},
		{"remove", "-contributor", "alice", "-audience", "aud"},
	} {
		if code, _, _ := runContributorIdentity(&fakeIdentityMinter{}, args...); code != 2 {
			t.Errorf("contributor-identity %q = %d, want 2", args, code)
		}
	}
	var stdout, stderr bytes.Buffer
	if code := runForge([]string{contributorIdentitySubcommand}, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "contributor-identity check") {
		t.Errorf("hive forge contributor-identity = %d, stderr %q", code, stderr.String())
	}
}
