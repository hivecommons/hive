package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	forgepkg "github.com/hivecommons/hive/pkg/forge"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// trustForgejo is a Forgejo that answers GET /user as userLogin and a scope
// probe read of a repository with probeAnswer[repo]: the credential's own
// repository (org/one) answers 200 with push permission when unset, and any
// other repository 404.
type trustForgejo struct {
	mu          sync.Mutex
	userLogin   string
	probeAnswer map[string]string
	requests    []string
}

// Repository answers for trustForgejo: a status line, then the body.
const (
	trustRepoPushable = `{"private":false,"permissions":{"admin":false,"push":true,"pull":true}}`
	trustRepoForbid   = "403"
)

func (f *trustForgejo) server(t *testing.T) *httptest.Server {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.requests = append(f.requests, r.Method+" "+r.URL.Path)
		login, probes := f.userLogin, f.probeAnswer
		f.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/user":
			_ = json.NewEncoder(w).Encode(map[string]string{"login": login})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/repos/"):
			repo := strings.TrimPrefix(r.URL.Path, "/api/v1/repos/")
			answer, ok := probes[repo]
			switch {
			case !ok && repo == "org/one":
				answer = trustRepoPushable // the credential's own repo
			case !ok:
				http.NotFound(w, r)
				return
			}
			if answer == trustRepoForbid {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			_, _ = io.WriteString(w, answer)
		default:
			t.Errorf("unexpected Forgejo request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (f *trustForgejo) take() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.requests
	f.requests = nil
	return out
}

// forgejoTrustHub wires a hub whose Forgejo contributor credential check is
// the real forgepkg.VerifyForgejoContributorCredential, pointed at srv.
func forgejoTrustHub(t *testing.T, srv *httptest.Server) (*ContributeWSHub, *config.ForgejoIntegrationConfig, *Server) {
	t.Helper()
	s, in := keyListServer(t, false)
	s.deps.Config.Project.Forge = config.ForgeForgejo
	s.deps.Config.Forgejo.URL = "https://forge.example"
	s.deps.Config.Forgejo.Login = "hive-bot"
	s.deps.Config.Project.Org = "org"
	s.deps.Config.Project.Repos = nil
	in.ContributorAudiences = map[string]string{"org/one": "one-audience", "org/two": "two-audience"}
	in.ContributorLogin = "relay-bot"
	s.deps.ForgejoHiveLogin = func(context.Context, string) (string, error) { return "hive-bot", nil }
	s.deps.ForgejoContributorCheck = func(ctx context.Context, c ForgejoContributorCredentialCheck) error {
		if c.BaseURL != "https://forge.example" {
			t.Errorf("credential check base = %q", c.BaseURL)
		}
		_, err := forgepkg.VerifyForgejoContributorCredential(ctx, forgepkg.ForgejoContributorCheck{
			BaseURL: srv.URL, HTTP: srv.Client(), Token: c.Token, Repo: c.Repo,
			HiveLogin: c.HiveLogin, ContributorLogin: c.ContributorLogin, ProbeRepos: c.ProbeRepos,
		})
		return err
	}
	return &ContributeWSHub{server: s, logger: slog.Default()}, in, s
}

// TestForgejoTaskTokenRefusesHiveIdentityCredential is finding 1 of the
// #20423 review: an integration created for the hive's own Forgejo user would
// make contributor PRs, comments and labels hive-authored. The hub refuses to
// hand out such a credential, whichever way it learns the hive's login.
func TestForgejoTaskTokenRefusesHiveIdentityCredential(t *testing.T) {
	fake := &trustForgejo{userLogin: "hive-bot"}
	srv := fake.server(t)
	h, _, s := forgejoTrustHub(t, srv)

	tok, err := h.mintTaskToken("forgejo", "contributor", "org/one", "")
	if !errors.Is(err, forgepkg.ErrForgejoContributorIsHive) || tok != "" {
		t.Fatalf("hive-identity credential: tok=%q err=%v, want ErrForgejoContributorIsHive", tok, err)
	}
	// A refusal is not cached: the next mint checks again.
	fake.take()
	if _, err := h.mintTaskToken("forgejo", "contributor", "org/one", ""); err == nil {
		t.Fatal("second mint accepted the hive identity")
	}
	if len(fake.take()) == 0 {
		t.Fatal("a refused credential was cached instead of checked again")
	}

	// No #20059 binding wired: the forgejo login setting stands in.
	s.deps.ForgejoHiveLogin = nil
	s.deps.Config.Forgejo.Login = "HIVE-BOT"
	if _, err := h.mintTaskToken("forgejo", "contributor", "org/one", ""); !errors.Is(err, forgepkg.ErrForgejoContributorIsHive) {
		t.Fatalf("the forgejo login setting fallback: err = %v", err)
	}
	// Neither: the hive's identity is unknown, so nothing is handed out
	// (the forgejo login setting is required beside contributor audiences).
	s.deps.Config.Forgejo.Login = ""
	fake.mu.Lock()
	fake.userLogin = "relay-bot"
	fake.mu.Unlock()
	if tok, err := h.mintTaskToken("forgejo", "contributor", "org/one", ""); err == nil || tok != "" {
		t.Fatal("credential handed out with no known hive login")
	}
	// The binding failing is a refusal too, not a pass.
	s.deps.ForgejoHiveLogin = func(context.Context, string) (string, error) { return "", errors.New("GET /user: 500") }
	if tok, err := h.mintTaskToken("forgejo", "contributor", "org/one", ""); err == nil || tok != "" {
		t.Fatal("credential handed out when the hive login binding failed")
	}
	// contributor_login naming the forgejo login setting is refused before any mint.
	s.deps.ForgejoHiveLogin = nil
	s.deps.Config.Forgejo.Login = "relay-bot"
	fake.take()
	if tok, err := h.mintTaskToken("forgejo", "contributor", "org/one", ""); err == nil || tok != "" {
		t.Fatal("contributor_login equal to the forgejo login setting accepted")
	}
	if got := fake.take(); len(got) != 0 {
		t.Fatalf("contacted Forgejo for a config that names the hive: %v", got)
	}
}

// TestForgejoTaskTokenRefusesUnrestrictedScope is finding 2: a contributor
// integration created with --repo all would reach every repository. The hub
// reads the hive's other repositories with the credential and refuses it when
// Forgejo reports push or admin permission on any of them.
func TestForgejoTaskTokenRefusesUnrestrictedScope(t *testing.T) {
	fake := &trustForgejo{userLogin: "relay-bot", probeAnswer: map[string]string{"org/two": trustRepoPushable}}
	srv := fake.server(t)
	h, in, _ := forgejoTrustHub(t, srv)
	in.ContributorScopeProbeRepos = []string{"org/canary"}

	tok, err := h.mintTaskToken("forgejo", "contributor", "org/one", "")
	if !errors.Is(err, forgepkg.ErrForgejoContributorScope) || tok != "" {
		t.Fatalf("unrestricted credential: tok=%q err=%v, want ErrForgejoContributorScope", tok, err)
	}

	fake.mu.Lock()
	fake.probeAnswer = map[string]string{"org/two": trustRepoForbid}
	fake.mu.Unlock()
	fake.take()
	tok, err = h.mintTaskToken("forgejo", "trusted", "org/one", "")
	if err != nil || tok == "" {
		t.Fatalf("restricted credential refused: %v", err)
	}
	got := strings.Join(fake.take(), "\n")
	for _, want := range []string{"GET /api/v1/user", "GET /api/v1/repos/org/two", "GET /api/v1/repos/org/canary"} {
		if !strings.Contains(got, want) {
			t.Fatalf("check requests missing %q:\n%s", want, got)
		}
	}
	if !strings.Contains(got, "GET /api/v1/repos/org/one\n") && !strings.HasSuffix(got, "GET /api/v1/repos/org/one") {
		t.Fatalf("no positive control read of the credential's own repository:\n%s", got)
	}
	// A verified credential is not re-probed on every mint.
	if _, err := h.mintTaskToken("forgejo", "contributor", "org/one", ""); err != nil {
		t.Fatal(err)
	}
	if got := fake.take(); len(got) != 0 {
		t.Fatalf("re-probed a verified credential within its TTL: %v", got)
	}

	// One Forgejo repository and no canary: nothing to prove the scope with.
	delete(in.ContributorAudiences, "org/two")
	in.ContributorScopeProbeRepos = nil
	if tok, err := h.mintTaskToken("forgejo", "contributor", "org/one", ""); err == nil || tok != "" {
		t.Fatal("credential handed out with no repository to verify its scope against")
	}
}

// TestForgejoTaskTokenRefusedWithoutCheck: with no credential check wired,
// nothing is handed out.
func TestForgejoTaskTokenRefusedWithoutCheck(t *testing.T) {
	fake := &trustForgejo{userLogin: "relay-bot"}
	h, _, s := forgejoTrustHub(t, fake.server(t))
	s.deps.ForgejoContributorCheck = nil
	if tok, err := h.mintTaskToken("forgejo", "contributor", "org/one", ""); err == nil || tok != "" {
		t.Fatal("credential handed out with no check wired")
	}
}

// TestTaskTokenRefusesGitHubMintForForgejoRepo: the task's forge field must
// agree with the repository's configured forge.
func TestTaskTokenRefusesGitHubMintForForgejoRepo(t *testing.T) {
	fake := &trustForgejo{userLogin: "relay-bot"}
	h, _, _ := forgejoTrustHub(t, fake.server(t))
	for _, forge := range []string{"", "github"} {
		if tok, err := h.mintTaskToken(forge, "contributor", "org/one", ""); err == nil || tok != "" {
			t.Fatalf("forge %q minted for a Forgejo repository", forge)
		}
	}
}

// TestSendTokenRefreshDoesNotHoldConnMuAcrossSend is finding 4: a stalled
// websocket write must not hold c.mu (lease reclaim takes h.mu.RLock and then
// c.mu), and the fence is checked once the write lock is held, so a task that
// changed while the write waited gets nothing.
func TestSendTokenRefreshDoesNotHoldConnMuAcrossSend(t *testing.T) {
	server, client := wsPair(t)
	h := &ContributeWSHub{logger: slog.Default()}
	c := &ContributorConnection{
		ws: server, profile: &ContributorProfile{TrustTier: "contributor"},
		currentTask:    &WSTaskAssign{TaskID: "task-a", Repo: "org/one", Forge: "forgejo"},
		currentTaskGen: 1,
	}
	fence := taskCredentialFence{taskID: "task-a", generation: 1, repo: "org/one", forge: "forgejo"}

	// Stall the write: another writer holds writeMu, as a wedged peer would.
	c.writeMu.Lock()
	done := make(chan error, 1)
	go func() { done <- h.sendTokenRefresh(c, "secret-a", fence) }()
	// A negative check: sample c.mu for a fixed window while the write is
	// stalled, so there is no condition to wait on.
	sample := time.NewTicker(5 * time.Millisecond)
	defer sample.Stop()
	window := time.After(300 * time.Millisecond)
sampling:
	for {
		if !c.mu.TryLock() {
			c.writeMu.Unlock()
			t.Fatal("sendTokenRefresh holds c.mu while its write is blocked")
		}
		c.mu.Unlock()
		select {
		case <-window:
			break sampling
		case <-sample.C:
		}
	}
	select {
	case err := <-done:
		t.Fatalf("send finished while the write lock was held: %v", err)
	default:
	}
	// The task moves on while the write waits: the credential must not follow.
	c.mu.Lock()
	c.currentTask = &WSTaskAssign{TaskID: "task-b", Repo: "org/two", Forge: "forgejo"}
	c.currentTaskGen = 2
	c.mu.Unlock()
	c.writeMu.Unlock()
	if err := <-done; err == nil {
		t.Fatal("credential for task-a delivered after the task changed")
	}
	_ = client.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	if _, data, err := client.ReadMessage(); err == nil {
		t.Fatalf("a frame was written for the stale task: %s", data)
	}
	c.mu.Lock()
	minted := c.tokenMintedAt
	c.mu.Unlock()
	if !minted.IsZero() {
		t.Fatal("stale delivery re-armed the refresh timer")
	}
}

// TestForgejoTaskPRNeverVerifiedAgainstGitHub: GitHub's PR-URL match ignores
// the host, so a Forgejo task's completion must not be verified against
// GitHub. A contributor could otherwise open a PR on a same-named GitHub
// repository and earn the PR-gated rewards, the claim and the issue link.
func TestForgejoTaskPRNeverVerifiedAgainstGitHub(t *testing.T) {
	var mu sync.Mutex
	requests := 0
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"number":5,"state":"open","user":{"login":"mallory"},"base":{"repo":{"full_name":"org/one"}}}`)
	}))
	t.Cleanup(gh.Close)
	s := NewServer(0, slog.Default())
	s.deps = &Dependencies{GHClient: ghpkg.NewClientForTest(gh.URL, "org", []string{"one"}, slog.Default())}
	h := &ContributeWSHub{server: s, logger: slog.Default()}

	forgejoTask := &WSTaskAssign{TaskID: "t", Repo: "org/one", Number: 7, Kind: "issue", Forge: config.ForgeForgejo}
	res := h.verifyReportedPRForTask(forgejoTask, "https://github.com/org/one/pull/5", "mallory")
	if res.Verified {
		t.Fatal("a GitHub PR verified a Forgejo task")
	}
	mu.Lock()
	n := requests
	mu.Unlock()
	if n != 0 {
		t.Fatalf("a Forgejo task's PR was looked up on GitHub (%d requests)", n)
	}

	githubTask := &WSTaskAssign{TaskID: "t", Repo: "org/one", Number: 7, Kind: "issue", Forge: config.ForgeGitHub}
	_ = h.verifyReportedPRForTask(githubTask, "https://github.com/org/one/pull/5", "mallory")
	mu.Lock()
	n = requests
	mu.Unlock()
	if n == 0 {
		t.Fatal("a GitHub task's PR was not checked against GitHub")
	}
	if res := h.verifyReportedPRForTask(nil, "https://github.com/org/one/pull/5", "mallory"); res.Verified {
		t.Fatal("nil task verified")
	}
}

// TestForgejoScopeProbesStayOnTheCredentialsHost: a repository on another
// Forgejo host answers 404 to the credential whatever its scope, so it is not
// counted as a probe. An explicit contributor_scope_probe_repos entry is kept.
func TestForgejoScopeProbesStayOnTheCredentialsHost(t *testing.T) {
	cfg := &config.Config{}
	cfg.Project.Forge = config.ForgeForgejo
	cfg.Project.Org = "org"
	cfg.Forgejo.URL = "https://forge.example"
	cfg.Project.RepoPolicies = []config.RepoPolicy{{Repo: "elsewhere", ForgeURL: "https://other.example"}}
	cfg.Forgejo.Integration = &config.ForgejoIntegrationConfig{
		ContributorLogin: "relay-bot",
		ContributorAudiences: map[string]string{
			"org/one": "one", "org/two": "two", "org/elsewhere": "elsewhere",
		},
		ContributorScopeProbeRepos: []string{"org/canary"},
	}
	got := cfg.ForgejoContributorProbeRepos("org/one")
	joined := strings.Join(got, ",")
	if strings.Contains(joined, "org/elsewhere") {
		t.Errorf("probes = %v: a repository on another Forgejo host was probed", got)
	}
	for _, want := range []string{"org/two", "org/canary"} {
		if !strings.Contains(joined, want) {
			t.Errorf("probes = %v, want %s", got, want)
		}
	}
	if strings.Contains(joined, "org/one") {
		t.Errorf("probes = %v include the credential's own repository", got)
	}
}
