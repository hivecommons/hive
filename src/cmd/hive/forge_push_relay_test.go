package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/hivecommons/hive/crux/gitidentity"
	"github.com/hivecommons/hive/crux/proxy"
	"github.com/hivecommons/hive/crux/pushbroker"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/github"
)

const forgePushTestToken = "fj-push-token"

// gitCall is one git invocation the push relay made.
type gitCall struct {
	dir  string
	env  []string
	args []string
}

type pushHarness struct {
	*relayHarness
	calls    []gitCall
	pushErr  error
	defErr   error
	checkout string
	// log is what the sign-off check's git log prints; logErr fails it.
	log    string
	logErr error
	audits []github.AuditRecord
	// configListing and configErr answer the checkout config listing
	// (github.PushBranchConfigListArgs), hivecommons/hive#19959.
	configListing string
	configErr     error
	// crs and crsErr answer the open change-request listing of the
	// person's-PR check (#20631).
	crs         []forge.ChangeRequest
	crsErr      error
	remoteHead  string
	headErr     error
	shallow     string
	history     string
	historyErr  error
	ancestorErr error
}

func newPushHarness(t *testing.T) *pushHarness {
	t.Helper()
	t.Setenv(forgejoTestTokenEnv, forgePushTestToken)
	t.Cleanup(func() { proxy.SetForgeHosts(nil) })
	h := &pushHarness{relayHarness: newRelayHarness(t), checkout: t.TempDir()}
	h.remoteHead = "abcdef0123456789abcdef0123456789abcdef01"
	h.shallow = "false\n"
	h.history = forgePushTestSHA + "\x00worker\x00worker@" + gitidentity.BotEmailDomain() + "\x00worker\x00worker@" + gitidentity.BotEmailDomain() + "\x00"
	uid := os.Getuid()
	h.relay.withPushRelay(func(agent string, fileUID int) error {
		if agent != "worker" || fileUID != uid {
			return errors.New("not this agent's request")
		}
		return nil
	}).withPushAudit(func(rec github.AuditRecord) { h.audits = append(h.audits, rec) })

	// The checkout's common git dir the stub rev-parse reports, with the
	// object store the isolated push points at (#19959).
	commonDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(commonDir, "objects"), 0o755); err != nil {
		t.Fatal(err)
	}
	prevExec, prevDef, prevCRs := forgePushExec, forgeRepoDefaultBranch, forgeRepoOpenChangeRequests
	t.Cleanup(func() {
		forgePushExec, forgeRepoDefaultBranch, forgeRepoOpenChangeRequests = prevExec, prevDef, prevCRs
	})
	forgeRepoOpenChangeRequests = func(context.Context, *config.Config, string) ([]forge.ChangeRequest, error) {
		return h.crs, h.crsErr
	}
	forgePushExec = func(_ context.Context, dir string, env []string, args ...string) (string, error) {
		h.calls = append(h.calls, gitCall{dir: dir, env: env, args: args})
		switch args[0] {
		case "ls-remote":
			if h.headErr != nil {
				return "", h.headErr
			}
			if h.remoteHead == "" {
				return "", nil
			}
			return h.remoteHead + "\trefs/heads/fix-1\n", nil
		case "rev-parse":
			if strings.Contains(strings.Join(args, " "), "--is-shallow-repository") {
				return h.shallow, nil
			}
			if strings.Contains(strings.Join(args, " "), "--git-common-dir") {
				return commonDir + "\nsha1\n", nil
			}
			return "0123456789abcdef0123456789abcdef01234567\n", nil
		case "log":
			if len(args) > 1 && args[1] == "-z" {
				return h.history, h.historyErr
			}
			return h.log, h.logErr
		case "config":
			return h.configListing, h.configErr
		case "merge-base":
			return "", h.ancestorErr
		case "push":
			if h.pushErr != nil {
				return "! [rejected] fix-1 -> fix-1 (non-fast-forward)\n", h.pushErr
			}
		}
		return "", nil
	}
	forgeRepoDefaultBranch = func(context.Context, *config.Config, string) (string, error) {
		return "main", h.defErr
	}
	return h
}

func (h *pushHarness) goodPush() github.PushBranchRequest {
	return github.PushBranchRequest{Repo: "widgets", Branch: "fix-1", Dir: h.checkout, Agent: "worker"}
}

func (h *pushHarness) pushCalls() []gitCall {
	var out []gitCall
	for _, c := range h.calls {
		if c.args[0] == "push" {
			out = append(out, c)
		}
	}
	return out
}

// A forge-only hive serves push-requests (#19916): the branch goes to the
// repo's Forgejo remote, with the forgejo token only as a header scoped to
// that remote, and the result names the pushed commit.
func TestForgeRelayPushesBranchToForgeRemote(t *testing.T) {
	h := newPushHarness(t)
	req := h.goodPush()
	req.ForceWithLease = true
	req.Branch = "refs/heads/fix-1"
	path := writeRelayRequest(t, h.relay.pushDir, "a.json", req)
	h.relay.scanOnce(context.Background())

	pushes := h.pushCalls()
	if len(pushes) != 1 {
		t.Fatalf("git calls = %+v, want one push", h.calls)
	}
	const remote = "https://fj.example/acme/widgets.git"
	want := []string{"push", "--force-with-lease", remote, "refs/heads/fix-1:refs/heads/fix-1"}
	if strings.Join(pushes[0].args, " ") != strings.Join(want, " ") {
		t.Errorf("push args = %v, want %v", pushes[0].args, want)
	}
	if pushes[0].dir == h.checkout || !strings.Contains(strings.Join(pushes[0].env, "\n"), "GIT_DIR="+pushes[0].dir) {
		t.Errorf("push ran in %q, want a hive-owned GIT_DIR, never the agent's checkout %q", pushes[0].dir, h.checkout)
	}
	env := strings.Join(pushes[0].env, "\n")
	header := "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+forgePushTestToken))
	if !strings.Contains(env, "http."+remote+".extraHeader") || !strings.Contains(env, header) {
		t.Errorf("push env does not scope the forge token to the remote:\n%s", env)
	}
	if !strings.Contains(env, "core.hooksPath") || !strings.Contains(env, "credential.helper") {
		t.Errorf("push env does not neutralise the checkout's hooks and helpers:\n%s", env)
	}
	for _, a := range pushes[0].args {
		if strings.Contains(a, forgePushTestToken) {
			t.Fatalf("the token reached git's argv: %v", pushes[0].args)
		}
	}

	var resp github.PushBranchResponse
	readRelayResult(t, path, &resp)
	if !resp.OK || resp.Branch != "fix-1" || resp.SHA != "0123456789abcdef0123456789abcdef01234567" || resp.Attempts != 1 {
		t.Errorf("resp = %+v", resp)
	}
	assertExists(t, path, false)
}

// A Gitea-only hive serves push-requests the same way (#22079): the branch
// goes to the gitea block's instance with the gitea token, scoped to that
// remote, and the default branch and open pull requests the relay checks are
// read from Gitea's REST API with the same token.
func TestForgeRelayPushesBranchToGiteaRemote(t *testing.T) {
	realDef, realCRs := forgeRepoDefaultBranch, forgeRepoOpenChangeRequests
	h := newPushHarness(t)
	forgeRepoDefaultBranch, forgeRepoOpenChangeRequests = realDef, realCRs

	const giteaTokenEnv, giteaToken = "HIVE_TEST_GITEA_PUSH_TOKEN", "gt-push-token"
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
		mu.Unlock()
		if r.Method != http.MethodGet {
			t.Errorf("unexpected %s %s: the push relay only reads the forge", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		switch r.URL.Path {
		case "/api/v1/repos/acme/widgets":
			_, _ = w.Write([]byte(`{"name": "widgets", "full_name": "acme/widgets", "default_branch": "main", "owner": {"login": "acme"}}`))
		case "/api/v1/repos/acme/widgets/pulls":
			_, _ = w.Write([]byte(`[]`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message": "not found"}`))
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv(giteaTokenEnv, giteaToken)
	h.cfg.Project.Forge = config.ForgeGitea
	h.cfg.Forgejo = config.ForgejoConfig{}
	h.cfg.Gitea.URL = srv.URL
	h.cfg.Gitea.TokenEnv = giteaTokenEnv

	path := writeRelayRequest(t, h.relay.pushDir, "a.json", h.goodPush())
	h.relay.scanOnce(context.Background())

	var resp github.PushBranchResponse
	readRelayResult(t, path, &resp)
	if !resp.OK || resp.Branch != "fix-1" {
		t.Fatalf("resp = %+v, calls = %+v", resp, h.calls)
	}
	pushes := h.pushCalls()
	if len(pushes) != 1 {
		t.Fatalf("git calls = %+v, want one push", h.calls)
	}
	remote := srv.URL + "/acme/widgets.git"
	if want := []string{"push", remote, "refs/heads/fix-1:refs/heads/fix-1"}; strings.Join(pushes[0].args, " ") != strings.Join(want, " ") {
		t.Errorf("push args = %v, want %v", pushes[0].args, want)
	}
	env := strings.Join(pushes[0].env, "\n")
	header := "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+giteaToken))
	if !strings.Contains(env, "http."+remote+".extraHeader") || !strings.Contains(env, header) {
		t.Errorf("push env does not scope the gitea token to the remote:\n%s", env)
	}
	if strings.Contains(env, forgePushTestToken) {
		t.Errorf("the forgejo block's token reached a gitea push:\n%s", env)
	}

	mu.Lock()
	defer mu.Unlock()
	for _, want := range []string{
		"GET /api/v1/repos/acme/widgets token " + giteaToken,
		"GET /api/v1/repos/acme/widgets/pulls token " + giteaToken,
	} {
		found := false
		for _, s := range seen {
			found = found || s == want
		}
		if !found {
			t.Errorf("fake gitea saw %q, want %q", seen, want)
		}
	}
}

func TestForgeRelayPushRefusals(t *testing.T) {
	cases := map[string]struct {
		mutate func(*pushHarness, *github.PushBranchRequest)
		suffix string
		errHas string
	}{
		"wrong agent":    {func(_ *pushHarness, r *github.PushBranchRequest) { r.Agent = "intruder" }, ".denied", "authorization denied"},
		"nil authz":      {func(h *pushHarness, _ *github.PushBranchRequest) { h.relay.pushAuthz = nil }, ".denied", "fail closed"},
		"unmanaged repo": {func(_ *pushHarness, r *github.PushBranchRequest) { r.Repo = "other" }, ".rejected", "not managed"},
		"lane allowlist": {func(h *pushHarness, _ *github.PushBranchRequest) {
			h.cfg.WriteSurface.Allowlist = map[string][]string{"worker": {github.WriteOpComment}}
		}, ".denied", "write allowlist"},
		"paused repo": {func(h *pushHarness, _ *github.PushBranchRequest) {
			h.cfg.Project.PausedRepos = []config.RepoPause{{Repo: "widgets"}}
		}, ".rejected", "push rejected"},
		"flag branch":    {func(_ *pushHarness, r *github.PushBranchRequest) { r.Branch = "-f" }, ".rejected", "not a valid branch name"},
		"refspec branch": {func(_ *pushHarness, r *github.PushBranchRequest) { r.Branch = "a:main" }, ".rejected", "not a valid branch name"},
		"relative dir":   {func(_ *pushHarness, r *github.PushBranchRequest) { r.Dir = "work/widgets" }, ".rejected", "absolute path"},
		"default branch": {func(_ *pushHarness, r *github.PushBranchRequest) { r.Branch = "refs/heads/Main" }, ".rejected", "default branch"},
		"no resolver":    {func(h *pushHarness, _ *github.PushBranchRequest) { h.relay.pushRemote = nil }, ".rejected", "fail closed"},
		"resolver refuses": {func(h *pushHarness, _ *github.PushBranchRequest) {
			h.relay.pushRemote = func(string) (pushbroker.ForgeRemote, bool, error) {
				return pushbroker.ForgeRemote{}, false, errors.New("cloning from and pushing to gitea is not implemented")
			}
		}, ".rejected", "not implemented"},
		"resolver says github": {func(h *pushHarness, _ *github.PushBranchRequest) {
			h.relay.pushRemote = func(string) (pushbroker.ForgeRemote, bool, error) { return pushbroker.ForgeRemote{}, false, nil }
		}, ".rejected", "no forge remote"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h := newPushHarness(t)
			req := h.goodPush()
			tc.mutate(h, &req)
			path := writeRelayRequest(t, h.relay.pushDir, "a.json", req)
			h.relay.scanOnce(context.Background())

			if len(h.pushCalls()) != 0 {
				t.Fatalf("pushed on a refused request: %+v", h.calls)
			}
			var resp github.PushBranchResponse
			readRelayResult(t, path, &resp)
			if resp.OK || !strings.Contains(resp.Error, tc.errHas) {
				t.Errorf("resp = %+v, want an error containing %q", resp, tc.errHas)
			}
			assertExists(t, path+tc.suffix, true)
		})
	}
}

// A refused push is retried a bounded number of times, then quarantined, and
// each result counts the attempt.
func TestForgeRelayPushFailureRetriesThenQuarantines(t *testing.T) {
	h := newPushHarness(t)
	h.pushErr = errors.New("exit status 1")
	path := writeRelayRequest(t, h.relay.pushDir, "a.json", h.goodPush())
	for i := 1; i < forgeRelayMaxAttempts; i++ {
		h.relay.scanOnce(context.Background())
		assertExists(t, path, true)
		var resp github.PushBranchResponse
		readRelayResult(t, path, &resp)
		if resp.OK || resp.Attempts != i || !strings.Contains(resp.Error, "non-fast-forward") {
			t.Fatalf("attempt %d resp = %+v", i, resp)
		}
	}
	h.relay.scanOnce(context.Background())
	assertExists(t, path+".failed", true)
	if got := len(h.pushCalls()); got != forgeRelayMaxAttempts {
		t.Errorf("pushes = %d, want %d", got, forgeRelayMaxAttempts)
	}
}

// A failed default-branch lookup never lets the push through: it is retried.
func TestForgeRelayPushDefaultBranchLookupFailureRetries(t *testing.T) {
	h := newPushHarness(t)
	h.defErr = errors.New("forgejo API returned status 502")
	path := writeRelayRequest(t, h.relay.pushDir, "a.json", h.goodPush())
	h.relay.scanOnce(context.Background())
	if len(h.calls) != 0 {
		t.Fatalf("ran git without the default branch: %+v", h.calls)
	}
	assertExists(t, path, true)
	var resp github.PushBranchResponse
	readRelayResult(t, path, &resp)
	if resp.OK || !strings.Contains(resp.Error, "default branch") {
		t.Errorf("resp = %+v", resp)
	}
}

// An empty token is a mint failure, never an unauthenticated push.
func TestForgeRelayPushWithoutTokenRetries(t *testing.T) {
	h := newPushHarness(t)
	t.Setenv(forgejoTestTokenEnv, "")
	path := writeRelayRequest(t, h.relay.pushDir, "a.json", h.goodPush())
	h.relay.scanOnce(context.Background())
	if len(h.calls) != 0 {
		t.Fatalf("ran git without a token: %+v", h.calls)
	}
	var resp github.PushBranchResponse
	readRelayResult(t, path, &resp)
	if resp.OK || !strings.Contains(resp.Error, "minting push token") {
		t.Errorf("resp = %+v", resp)
	}
}

// forgePushTestSHA is the head the push harness's rev-parse reports.
const forgePushTestSHA = "0123456789abcdef0123456789abcdef01234567"

// commitRecord is one commit in the sign-off check's git log format.
func commitRecord(sha, name, email, msg string) string {
	return sha + "\x1f" + name + "\x1f" + email + "\x1f" + msg + "\x1e"
}

// A forge-only hive refuses a push that would publish a hive-authored commit
// without a Signed-off-by trailer, with the GitHub watcher's result and error
// shape, and pushes nothing (#19960). The hive identity is the configured
// forge user (by name or its Forgejo noreply address) and every lane's commit
// address, never a GitHub login.
func TestForgeRelayRefusesUnsignedHiveCommits(t *testing.T) {
	_, laneEmail, ok := gitidentity.AgentIdentity("worker")
	if !ok {
		t.Fatal("no lane identity for worker")
	}
	cases := map[string]struct {
		log    string
		author string
	}{
		"lane address": {
			log:    commitRecord("cafe1234", "worker", laneEmail, "fix: thing\n"),
			author: laneEmail,
		},
		"another lane in a shared checkout": {
			log:    commitRecord("cafe1234", "scanner", "scanner@"+gitidentity.BotEmailDomain(), "fix: thing\n"),
			author: "scanner@" + gitidentity.BotEmailDomain(),
		},
		"forge user by name": {
			log:    commitRecord("cafe1234", "hive-bot", "someone@example.com", "fix: thing\n"),
			author: "hive-bot",
		},
		"forge user by noreply address": {
			log:    commitRecord("cafe1234", "Hive Bot", "hive-bot@noreply.fj.example", "fix: thing\n"),
			author: "hive-bot",
		},
		"one unsigned among signed": {
			log: commitRecord("beef0001", "worker", laneEmail, "a\n\nSigned-off-by: worker <"+laneEmail+">\n") +
				commitRecord("cafe1234", "worker", laneEmail, "b\n"),
			author: laneEmail,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h := newPushHarness(t)
			h.cfg.Project.AIAuthor = "hive-bot"
			h.log = tc.log
			path := writeRelayRequest(t, h.relay.pushDir, "a.json", h.goodPush())
			h.relay.scanOnce(context.Background())

			if len(h.pushCalls()) != 0 {
				t.Fatalf("pushed an unsigned hive commit: %+v", h.calls)
			}
			var resp github.PushBranchResponse
			readRelayResult(t, path, &resp)
			want := "authorization denied: commit cafe1234 is authored by hive identity \"" + tc.author + "\" without a Signed-off-by trailer; hive-authored commits must be signed off at creation (git commit -s)"
			if resp.OK || resp.Error != want {
				t.Errorf("resp = %+v, want error %q naming cafe1234 and %q", resp, want, tc.author)
			}
			if resp.Branch != "fix-1" {
				t.Errorf("resp branch = %q, want fix-1", resp.Branch)
			}
			assertExists(t, path+".denied", true)
			if len(h.audits) != 0 {
				t.Errorf("a refused push was audited as pushed: %+v", h.audits)
			}
		})
	}
}

// The sign-off check needs no ai_author: lanes are matched by their commit
// address domain, including a HIVE_GIT_BOT_EMAIL_DOMAIN override, and a hive
// that keeps a usable GitHub App also matches its lanes' App noreply address
// (#19960).
func TestForgeRelaySignoffIdentityWithoutAIAuthor(t *testing.T) {
	cases := map[string]struct {
		setup  func(*testing.T, *pushHarness)
		log    string
		author string
	}{
		"domain override": {
			setup:  func(t *testing.T, _ *pushHarness) { t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "bots.example") },
			log:    commitRecord("cafe1234", "worker", "worker@bots.example", "fix\n"),
			author: "worker@bots.example",
		},
		"app-linked lane address": {
			setup: func(_ *testing.T, h *pushHarness) {
				h.cfg.GitHub.AppID = 4242
				h.cfg.GitHub.InstallationID = 99
				h.cfg.GitHub.AppSlug = "acme-hive"
			},
			log:    commitRecord("cafe1234", "worker", "280983584+acme-hive[bot]@users.noreply.github.com", "fix\n"),
			author: "acme-hive[bot]",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h := newPushHarness(t)
			h.cfg.Project.AIAuthor = ""
			tc.setup(t, h)
			h.log = tc.log
			path := writeRelayRequest(t, h.relay.pushDir, "a.json", h.goodPush())
			h.relay.scanOnce(context.Background())
			if len(h.pushCalls()) != 0 {
				t.Fatalf("pushed an unsigned hive commit: %+v", h.calls)
			}
			var resp github.PushBranchResponse
			readRelayResult(t, path, &resp)
			if resp.OK || !strings.Contains(resp.Error, "cafe1234") || !strings.Contains(resp.Error, tc.author) {
				t.Errorf("resp = %+v, want a denial naming %q", resp, tc.author)
			}
			assertExists(t, path+".denied", true)
		})
	}
}

// Signed hive commits, and commits by anyone else whatever their trailers,
// are pushed: the relay checks only the hive's own commits (#19960).
func TestForgeRelayPushesSignedAndOtherAuthorsCommits(t *testing.T) {
	_, laneEmail, _ := gitidentity.AgentIdentity("worker")
	cases := map[string]string{
		"signed lane commit":       commitRecord("a1", "worker", laneEmail, "fix\n\nSigned-off-by: worker <"+laneEmail+">\n"),
		"signed forge user commit": commitRecord("a2", "hive-bot", "hive-bot@noreply.fj.example", "fix\n\nSigned-off-by: hive-bot <hive-bot@noreply.fj.example>\n"),
		"unsigned other author":    commitRecord("a3", "Mallory", "mallory@example.com", "theirs\n"),
		"nothing new":              "",
	}
	for name, log := range cases {
		t.Run(name, func(t *testing.T) {
			h := newPushHarness(t)
			h.cfg.Project.AIAuthor = "hive-bot"
			h.log = log
			path := writeRelayRequest(t, h.relay.pushDir, "a.json", h.goodPush())
			h.relay.scanOnce(context.Background())
			if len(h.pushCalls()) != 1 {
				t.Fatalf("git calls = %+v, want one push", h.calls)
			}
			var resp github.PushBranchResponse
			readRelayResult(t, path, &resp)
			if !resp.OK {
				t.Errorf("resp = %+v, want OK", resp)
			}
		})
	}
}

// The sign-off check lists exactly the commits the push would publish, in the
// pushed checkout with the push's neutralised env, before the push runs.
func TestForgeRelaySignoffCheckRunsBeforePush(t *testing.T) {
	h := newPushHarness(t)
	writeRelayRequest(t, h.relay.pushDir, "a.json", h.goodPush())
	h.relay.scanOnce(context.Background())
	var logAt, pushAt = -1, -1
	for i, c := range h.calls {
		switch c.args[0] {
		case "log":
			logAt = i
			if strings.Join(c.args, " ") != strings.Join(github.UnsignedHiveCommitLogArgs(forgePushTestSHA), " ") {
				t.Errorf("log args = %v", c.args)
			}
			if c.dir != h.checkout || !strings.Contains(strings.Join(c.env, "\n"), "core.hooksPath") {
				t.Errorf("log ran in %q without the push env", c.dir)
			}
		case "push":
			pushAt = i
		}
	}
	if logAt < 0 || pushAt < 0 || logAt > pushAt {
		t.Fatalf("sign-off check did not run before the push: %+v", h.calls)
	}
}

// A sign-off listing that fails is retried, never read as "nothing to check".
func TestForgeRelaySignoffListingFailureRetries(t *testing.T) {
	h := newPushHarness(t)
	h.log, h.logErr = "fatal: bad revision\n", errors.New("exit status 128")
	path := writeRelayRequest(t, h.relay.pushDir, "a.json", h.goodPush())
	h.relay.scanOnce(context.Background())
	if len(h.pushCalls()) != 0 {
		t.Fatalf("pushed without the sign-off check: %+v", h.calls)
	}
	assertExists(t, path, true)
	var resp github.PushBranchResponse
	readRelayResult(t, path, &resp)
	if resp.OK || resp.Attempts != 1 || !strings.Contains(resp.Error, "listing the commits to push") || !strings.Contains(resp.Error, "bad revision") {
		t.Errorf("resp = %+v", resp)
	}
}

// A published branch is audited as agent_branch_pushed, the same entry the
// GitHub watcher writes (#19960); a failed push is not.
func TestForgeRelayAuditsPushedBranch(t *testing.T) {
	h := newPushHarness(t)
	req := h.goodPush()
	req.ForceWithLease = true
	writeRelayRequest(t, h.relay.pushDir, "a.json", req)
	h.relay.scanOnce(context.Background())
	want := github.AgentBranchPushedAuditRecord(github.InvocationMeta{Agent: "worker"}, "widgets", "fix-1", forgePushTestSHA, true)
	if len(h.audits) != 1 || h.audits[0] != want {
		t.Fatalf("audits = %+v, want [%+v]", h.audits, want)
	}
	if h.audits[0].Action != github.AuditActionAgentBranchPushed || h.audits[0].Repo != "widgets" {
		t.Errorf("audit = %+v", h.audits[0])
	}

	failed := newPushHarness(t)
	failed.pushErr = errors.New("exit status 1")
	writeRelayRequest(t, failed.relay.pushDir, "a.json", failed.goodPush())
	failed.relay.scanOnce(context.Background())
	if len(failed.audits) != 0 {
		t.Errorf("a failed push was audited: %+v", failed.audits)
	}

	// Without a sink the push still goes through.
	bare := newPushHarness(t)
	bare.relay.pushAudit = nil
	path := writeRelayRequest(t, bare.relay.pushDir, "a.json", bare.goodPush())
	bare.relay.scanOnce(context.Background())
	var resp github.PushBranchResponse
	readRelayResult(t, path, &resp)
	if !resp.OK {
		t.Errorf("push without an audit sink: resp = %+v", resp)
	}
}

// Review events that post to the forge and merge requests fail closed on a
// relay without their authorizers (#22074), and resolve_thread, whose guard
// reads GitHub thread nodes, is rejected with a reason so the agent does not
// wait on a queue nothing serves (#19916, #22074).
func TestForgeRelayRejectsReviewAndMergeRequests(t *testing.T) {
	h := newPushHarness(t)
	reviews := map[string]github.ReviewRequest{
		"approve.json":         {Repo: "widgets", Number: 7, Event: "approve", Agent: "worker"},
		"request_changes.json": {Repo: "widgets", Number: 7, Event: "request_changes", Body: "fix it", Agent: "worker"},
		"comment.json":         {Repo: "widgets", Number: 7, Event: "comment", Body: "looks fine", Agent: "worker"},
		"reply.json":           {Repo: "widgets", Number: 7, Event: "comment", Body: "done", ThreadID: "12", Agent: "worker"},
		"resolve.json":         {Repo: "widgets", Number: 7, Event: "resolve_thread", ThreadID: "PRRT_1", Agent: "worker"},
	}
	reviewPaths := map[string]string{}
	for name, req := range reviews {
		reviewPaths[name] = writeRelayRequest(t, h.relay.reviewDir, name, req)
	}
	merge := writeRelayRequest(t, h.relay.mergeDir, "m.json", github.MergeRequest{Repo: "widgets", Number: 8, Agent: "worker"})
	h.relay.scanOnce(context.Background())

	for name, review := range reviewPaths {
		var rr github.ReviewResponse
		readRelayResult(t, review, &rr)
		if name == "resolve.json" {
			if rr.OK || rr.Number != 7 || rr.Error != forgeRelayThreadUnsupported {
				t.Errorf("%s: review resp = %+v", name, rr)
			}
			assertExists(t, review+".rejected", true)
			continue
		}
		if rr.OK || rr.Number != 7 || !strings.Contains(rr.Error, "no authorizer configured") {
			t.Errorf("%s: review resp = %+v, want a fail-closed denial", name, rr)
		}
		assertExists(t, review+".denied", true)
	}
	var mr github.MergeResponse
	readRelayResult(t, merge, &mr)
	if mr.OK || mr.Number != 8 || !strings.Contains(mr.Error, "no authorizer configured") {
		t.Errorf("merge resp = %+v, want a fail-closed denial", mr)
	}
	assertExists(t, merge+".denied", true)
	if len(h.writer.comments)+len(h.writer.specs) != 0 {
		t.Errorf("a refused request wrote to the forge: %+v", h.writer)
	}
}

// On a hive with a GitHub repo the GitHub watchers own these queues, so the
// forge relay leaves them untouched and creates nothing.
func TestForgeRelayPushQueuesIdleUnlessForgeOnly(t *testing.T) {
	h := newPushHarness(t)
	h.cfg.Project.RepoPolicies = []config.RepoPolicy{{Repo: "gh-repo", Forge: config.ForgeGitHub}}
	missing := filepath.Join(t.TempDir(), "merge-requests")
	h.relay.mergeDir = missing
	push := writeRelayRequest(t, h.relay.pushDir, "a.json", h.goodPush())
	review := writeRelayRequest(t, h.relay.reviewDir, "r.json", github.ReviewRequest{Repo: "widgets", Number: 7, Agent: "worker"})
	h.relay.scanOnce(context.Background())
	assertExists(t, push, true)
	assertExists(t, review, true)
	assertExists(t, missing, false)
	if len(h.calls) != 0 {
		t.Fatalf("ran git on a hive with a GitHub repo: %+v", h.calls)
	}

	// Forge-only: the missing queue is created, so requests can land.
	h.cfg.Project.RepoPolicies = nil
	h.relay.scanOnce(context.Background())
	if fi, err := os.Stat(missing); err != nil || !fi.IsDir() {
		t.Fatalf("merge queue not created on a forge-only hive: %v", err)
	}
	assertExists(t, push, false)
}

type fakeRepoForge struct {
	repo *forge.Repo
	err  error
}

func (f fakeRepoForge) ListOpenIssues(context.Context, string) ([]forge.Issue, error) {
	return nil, nil
}

func (f fakeRepoForge) ListOpenChangeRequests(context.Context, string) ([]forge.ChangeRequest, error) {
	return nil, nil
}

func (f fakeRepoForge) GetRepo(context.Context, string) (*forge.Repo, error) { return f.repo, f.err }

// listerOnly is an adapter that can list but not read a repo.
type listerOnly struct{}

func (listerOnly) ListOpenIssues(context.Context, string) ([]forge.Issue, error) { return nil, nil }

func (listerOnly) ListOpenChangeRequests(context.Context, string) ([]forge.ChangeRequest, error) {
	return nil, nil
}

func TestForgeRepoDefaultBranch(t *testing.T) {
	prev := forgeListerForRepo
	t.Cleanup(func() { forgeListerForRepo = prev })
	cfg := forgejoOnlyConfig("https://fj.example")
	ctx := context.Background()

	for name, tc := range map[string]struct {
		lister forgeLister
		err    error
		want   string
		errHas string
	}{
		"default":    {lister: fakeRepoForge{repo: &forge.Repo{DefaultBranch: "trunk"}}, want: "trunk"},
		"empty":      {lister: fakeRepoForge{repo: &forge.Repo{}}, errHas: "no default branch"},
		"nil repo":   {lister: fakeRepoForge{}, errHas: "no default branch"},
		"api error":  {lister: fakeRepoForge{err: errors.New("status 502")}, errHas: "status 502"},
		"no adapter": {err: errors.New("token host mismatch"), errHas: "token host mismatch"},
		"no getrepo": {lister: listerOnly{}, errHas: "cannot read repos"},
	} {
		t.Run(name, func(t *testing.T) {
			forgeListerForRepo = func(*config.Config, string) (forgeLister, error) { return tc.lister, tc.err }
			got, err := forgeRepoDefaultBranch(ctx, cfg, "widgets")
			if tc.errHas != "" {
				if err == nil || !strings.Contains(err.Error(), tc.errHas) {
					t.Fatalf("err = %v, want %q", err, tc.errHas)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("got %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

// A relayed push onto the source branch of a person's open change request is
// denied before any git command runs; the hive's own or an exempt change
// request is pushed; a failed listing is retried (#20631).
func TestForgeRelayPersonPRBranch(t *testing.T) {
	cr := func(number int, branch, author string, labels ...string) forge.ChangeRequest {
		return forge.ChangeRequest{Repo: "acme/widgets", Number: number, SourceBranch: branch, TargetBranch: "main", Author: author, Labels: labels}
	}
	cases := map[string]struct {
		crs    []forge.ChangeRequest
		crsErr error
		pushed bool
		denied bool
	}{
		"person's change request is denied":               {crs: []forge.ChangeRequest{cr(7, "fix-1", "bob")}, denied: true},
		"branch name match ignores case":                  {crs: []forge.ChangeRequest{cr(7, "Fix-1", "bob")}, denied: true},
		"unknown author is denied":                        {crs: []forge.ChangeRequest{cr(7, "fix-1", "")}, denied: true},
		"hive's own change request is pushed":             {crs: []forge.ChangeRequest{cr(8, "fix-1", "hive-bot")}, pushed: true},
		"nonexempt request still denied alongside exempt": {crs: []forge.ChangeRequest{cr(9, "fix-1", "bob", "merge-method/merge"), cr(7, "fix-1", "bob")}, denied: true},
		"exempt change request is pushed":                 {crs: []forge.ChangeRequest{cr(9, "fix-1", "bob", "merge-method/merge")}, pushed: true},
		"another branch's change request":                 {crs: []forge.ChangeRequest{cr(10, "fix-2", "bob")}, pushed: true},
		"listing failure retries, never pushes":           {crsErr: errors.New("forgejo API returned status 502")},
	}
	for name, tc := range cases {
		for _, force := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s force_with_lease=%v", name, force), func(t *testing.T) {
				h := newPushHarness(t)
				h.cfg.Project.AIAuthor = "hive-bot"
				h.crs, h.crsErr = tc.crs, tc.crsErr
				req := h.goodPush()
				req.ForceWithLease = force
				path := writeRelayRequest(t, h.relay.pushDir, "a.json", req)
				h.relay.scanOnce(context.Background())

				var resp github.PushBranchResponse
				readRelayResult(t, path, &resp)
				switch {
				case tc.pushed:
					if len(h.pushCalls()) != 1 || !resp.OK {
						t.Fatalf("resp = %+v, calls = %+v, want the branch pushed", resp, h.calls)
					}
				case tc.denied:
					if len(h.calls) != 0 {
						t.Fatalf("ran git for a person's PR branch: %+v", h.calls)
					}
					assertExists(t, path+".denied", true)
					if resp.OK || !strings.Contains(resp.Error, "source branch of #7") {
						t.Fatalf("resp = %+v, want a refusal naming #7", resp)
					}
				default:
					if len(h.calls) != 0 {
						t.Fatalf("ran git without the change-request listing: %+v", h.calls)
					}
					assertExists(t, path, true)
					if resp.OK || resp.Attempts != 1 || !strings.Contains(resp.Error, "open change requests") {
						t.Fatalf("resp = %+v, want a counted, retryable failure", resp)
					}
				}
			})
		}
	}
}

func TestForgeRelayExemptPersonPRIdentity(t *testing.T) {
	laneEmail := "worker@" + gitidentity.BotEmailDomain()
	otherEmail := "scanner@" + gitidentity.BotEmailDomain()
	record := func(author, ae, committer, ce string) string {
		return forgePushTestSHA + "\x00" + author + "\x00" + ae + "\x00" + committer + "\x00" + ce + "\x00"
	}
	cases := []struct {
		name        string
		history     string
		headMissing bool
		headErr     error
		historyErr  error
		shallow     bool
		ancestorErr error
		force       bool
		pushed      bool
		retried     bool
	}{
		{name: "lane identities", history: record("worker", laneEmail, "worker", laneEmail), pushed: true},
		{name: "other lane", history: record("scanner", otherEmail, "scanner", otherEmail), pushed: true, force: true},
		{name: "person author", history: record("bob", "bob@example.com", "worker", laneEmail)},
		{name: "forced person author", history: record("bob", "bob@example.com", "worker", laneEmail), force: true},
		{name: "person committer", history: record("worker", laneEmail, "bob", "bob@example.com")},
		{name: "missing remote branch", headMissing: true, retried: true},
		{name: "remote lookup failed", headErr: errors.New("offline"), retried: true},
		{name: "unreadable history", historyErr: errors.New("missing object"), retried: true},
		{name: "truncated history", history: forgePushTestSHA + "\x00worker", retried: true},
		{name: "too many commits", history: strings.Repeat(record("worker", laneEmail, "worker", laneEmail), 10001), retried: true},
		{name: "shallow history", shallow: true, retried: true},
		{name: "non fast forward", ancestorErr: errors.New("not ancestor"), retried: true},
		{name: "forced non fast forward", ancestorErr: errors.New("not ancestor"), force: true},
		{name: "forced fast forward", force: true, pushed: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newPushHarness(t)
			h.crs = []forge.ChangeRequest{{Number: 9, SourceBranch: "fix-1", Author: "bob", Labels: []string{"merge-method/merge"}}}
			if tc.history != "" {
				h.history = tc.history
			}
			if tc.headMissing {
				h.remoteHead = ""
			}
			h.headErr, h.historyErr, h.ancestorErr = tc.headErr, tc.historyErr, tc.ancestorErr
			if tc.shallow {
				h.shallow = "true\n"
			}
			req := h.goodPush()
			req.ForceWithLease = tc.force
			path := writeRelayRequest(t, h.relay.pushDir, "a.json", req)
			h.relay.scanOnce(context.Background())
			var resp github.PushBranchResponse
			readRelayResult(t, path, &resp)
			for _, c := range h.calls {
				joined := strings.Join(c.env, "\n")
				if c.args[0] == "merge-base" && (!strings.Contains(joined, "GIT_NO_REPLACE_OBJECTS=1") || !strings.Contains(joined, "=core.commitGraph")) {
					t.Errorf("fast-forward check reads the agent-owned commit-graph or replace refs: %v", c.env)
				}
			}
			pushes := h.pushCalls()
			if tc.pushed {
				if !resp.OK || len(pushes) != 1 {
					t.Fatalf("resp = %+v, calls = %+v, want push", resp, h.calls)
				}
				lease := "--force-with-lease=refs/heads/fix-1:" + h.remoteHead
				if !strings.Contains(strings.Join(pushes[0].args, " "), lease) {
					t.Fatalf("push args = %v, want %s", pushes[0].args, lease)
				}
			} else if tc.retried {
				// A transient read failure is retried, never denied.
				if resp.OK || len(pushes) != 0 || resp.Attempts != 1 || strings.Contains(resp.Error, "authorization denied") {
					t.Fatalf("resp = %+v, calls = %+v, want retry", resp, h.calls)
				}
				assertExists(t, path, true)
				assertExists(t, path+".denied", false)
			} else {
				if resp.OK || len(pushes) != 0 || !strings.Contains(resp.Error, "authorization denied") {
					t.Fatalf("resp = %+v, calls = %+v, want denial", resp, h.calls)
				}
				assertExists(t, path+".denied", true)
			}
		})
	}
}

func TestForgeRelayExemptPersonPRAppIdentity(t *testing.T) {
	const appEmail = "123+hive[bot]@users.noreply.github.com"
	cases := []struct {
		name    string
		author  string
		id      int64
		login   string
		pushed  bool
		retried bool
	}{
		{name: "own app identity", author: "worker", id: 123, login: "hive[bot]", pushed: true},
		{name: "other lane app identity", author: "scanner", id: 123, login: "hive[bot]"},
		// A pending App identity resolves shortly: retried, never denied.
		{name: "unresolved app identity", author: "worker", id: proxy.AppBotIdentityPending, login: "hive[bot]", retried: true},
		{name: "wrong app identity", author: "worker", id: 456, login: "hive[bot]"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newPushHarness(t)
			h.crs = []forge.ChangeRequest{{Number: 9, SourceBranch: "fix-1", Author: "bob", Labels: []string{"merge-method/merge"}}}
			h.relay.pushAppBotIdentity = func() (int64, string) { return tc.id, tc.login }
			h.history = forgePushTestSHA + "\x00" + tc.author + "\x00" + appEmail + "\x00" + tc.author + "\x00" + appEmail + "\x00"
			path := writeRelayRequest(t, h.relay.pushDir, "a.json", h.goodPush())
			h.relay.scanOnce(context.Background())
			var resp github.PushBranchResponse
			readRelayResult(t, path, &resp)
			if resp.OK != tc.pushed || (len(h.pushCalls()) == 1) != tc.pushed {
				t.Fatalf("resp = %+v, calls = %+v, want pushed=%v", resp, h.calls, tc.pushed)
			}
			switch {
			case tc.retried:
				if resp.Attempts != 1 || strings.Contains(resp.Error, "authorization denied") {
					t.Fatalf("resp = %+v, want a counted retry", resp)
				}
				assertExists(t, path, true)
				assertExists(t, path+".denied", false)
			case !tc.pushed:
				assertExists(t, path+".denied", true)
			}
		})
	}
}
