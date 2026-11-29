//go:build forgejo_hive_e2e

package main

// The Forgejo-only hive lane (hivecommons/hive#20414): the forge request
// relay a Forgejo-only spoke serves its agents with, against a real Forgejo
// seeded by .github/scripts/forgejo-hive-e2e.sh, with a private repo.
//
// The relay is built and run as the hive boots it (main.go: newForgeRequestRelay
// with the push, review and clone relays, then startForgeRequestRelay), on a
// config with project.forge: forgejo and forgejo.integration, and on the
// production queue dirs under /var/run/hive-metrics. Requests are made by the
// agent tools in bin/ (hive-clone, hive-gh, hive-open-issue, hive-review,
// hive-push-branch), run as an agent would run them: without the forge token
// in their environment and with no gh to fall back to.
//
// What the lane does not run: the agent manager. Its authorizers map the
// request file's owner UID to a registered agent; here the relay and the
// tools share the runner's UID, so the authorizers below accept exactly that
// UID for the one agent the tools name, and refuse anything else.
//
// Scenarios:
//   - clone-private (#20415): hive-clone returns a bundle and the clone checks
//     out the default branch; an anonymous clone of the same repo fails.
//   - read-relay (#20415): hive-gh pr view / pr checks / pr reviews /
//     pr comments return the seeded PR state. run view --log needs a Forgejo
//     Actions runner and is out of scope.
//   - kick-tools-live (#20418): every tool the Forgejo kick text names answers
//     a live request without an "unsupported" reason (#20296).
//     forge_kick_parity_test.go checks the same contract against fakes.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/agentmode"
	"github.com/hivecommons/hive/crux/proxy"
	"github.com/hivecommons/hive/crux/pushbroker"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/scheduler"
)

// fjHiveAgent is the one agent the lane's tools run as.
const fjHiveAgent = "worker"

// fjHiveToolTimeout bounds one agent tool run, a clone included.
const fjHiveToolTimeout = 5 * time.Minute

// fjHiveSettleTimeout bounds the wait for the relay to settle a request.
const fjHiveSettleTimeout = 3 * time.Minute

type fjHiveLane struct {
	url, owner, name, repo string
	token                  string
	issue, pr              int
	prHead, prBranch       string
	mainSHA                string
	reviewer               string
	reviewBody             string
	commentBody            string
	checkContext           string
	bin                    string
	agentEnv               []string
	// checkout is the clone clone-private made, for the tools that work
	// in a checkout. It lives under workDir, which the parent test owns,
	// because a subtest's TempDir is removed when that subtest ends.
	checkout string
	workDir  string
}

func fjHiveEnv(t *testing.T, name string) string {
	t.Helper()
	v := strings.TrimSpace(os.Getenv(name))
	if v == "" {
		t.Fatalf("%s is not set; run .github/scripts/forgejo-hive-e2e.sh", name)
	}
	return v
}

func fjHiveEnvInt(t *testing.T, name string) int {
	t.Helper()
	n, err := strconv.Atoi(fjHiveEnv(t, name))
	if err != nil || n <= 0 {
		t.Fatalf("%s = %q, want a positive number", name, os.Getenv(name))
	}
	return n
}

func TestForgejoHiveLane(t *testing.T) {
	lane := startForgejoHiveLane(t)
	t.Run("clone-private", lane.clonePrivate)
	t.Run("read-relay", lane.readRelay)
	t.Run("kick-tools-live", lane.kickToolsLive)
}

// startForgejoHiveLane builds the spoke's forge relay on a Forgejo-only
// config and runs it until the test ends.
func startForgejoHiveLane(t *testing.T) *fjHiveLane {
	t.Helper()
	l := &fjHiveLane{
		url:          strings.TrimRight(fjHiveEnv(t, "FJHIVE_URL"), "/"),
		owner:        fjHiveEnv(t, "FJHIVE_OWNER"),
		name:         fjHiveEnv(t, "FJHIVE_REPO"),
		token:        fjHiveEnv(t, config.DefaultForgejoTokenEnv),
		issue:        fjHiveEnvInt(t, "FJHIVE_ISSUE"),
		pr:           fjHiveEnvInt(t, "FJHIVE_PR"),
		prHead:       fjHiveEnv(t, "FJHIVE_PR_HEAD"),
		prBranch:     fjHiveEnv(t, "FJHIVE_PR_BRANCH"),
		mainSHA:      fjHiveEnv(t, "FJHIVE_MAIN_SHA"),
		reviewer:     fjHiveEnv(t, "FJHIVE_REVIEWER"),
		reviewBody:   fjHiveEnv(t, "FJHIVE_REVIEW_BODY"),
		commentBody:  fjHiveEnv(t, "FJHIVE_COMMENT_BODY"),
		checkContext: fjHiveEnv(t, "FJHIVE_CHECK_CONTEXT"),
		bin:          fjHiveEnv(t, "FJHIVE_BIN"),
		workDir:      t.TempDir(),
	}
	l.repo = l.owner + "/" + l.name

	cfg := &config.Config{}
	cfg.HiveID = "forgejo-hive-e2e"
	cfg.Project.Org = l.owner
	cfg.Project.Forge = config.ForgeForgejo
	cfg.Project.Repos = []string{l.name}
	cfg.Forgejo.URL = l.url
	cfg.Forgejo.TokenEnv = config.DefaultForgejoTokenEnv
	cfg.Forgejo.Integration = &config.ForgejoIntegrationConfig{
		Issuer:    fjHiveEnv(t, "FJHIVE_JWT_ISSUER"),
		KeyFile:   fjHiveEnv(t, "FJHIVE_JWT_KEY"),
		Audiences: map[string]string{string(agentmode.TokenTierContributor): fjHiveEnv(t, "FJHIVE_JWT_AUDIENCE")},
	}
	cfg.Review.ReviewerAgents = []string{fjHiveAgent}
	if !cfg.AllReposOffGitHub() || cfg.ForgeKindForRepo(l.repo) != config.ForgeForgejo {
		t.Fatalf("the lane config is not a Forgejo-only hive: %+v", cfg.Project)
	}

	// The verdict writer's state goes to a temp dir, not the host's.
	redirectReviewPaths(t)
	prevLegacy := review.LegacyReviewDispatchStatePath
	review.LegacyReviewDispatchStatePath = filepath.Join(t.TempDir(), review.ReviewDispatchStateFile)
	t.Cleanup(func() { review.LegacyReviewDispatchStatePath = prevLegacy })

	proxy.SetForgeHosts(forgejoHosts(cfg))
	t.Cleanup(func() { proxy.SetForgeHosts(nil) })

	uid := os.Getuid()
	owner := func(agent string, fileUID int) error {
		if agent != fjHiveAgent || fileUID != uid {
			return fmt.Errorf("agent %q (uid %d) is not the lane's agent %q (uid %d)", agent, fileUID, fjHiveAgent, uid)
		}
		return nil
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	cfgFn := func() *config.Config { return cfg }
	relay := newForgeRequestRelay(cfgFn, owner, func(agent string, fileUID int, _ string) error { return owner(agent, fileUID) }, logger).
		withPushRelay(owner).
		withReviewRelay(owner, func(string, int) {})
	relay.withCloneRelay(func(agent string, fileUID int) (agentmode.TokenTier, error) {
		if err := owner(agent, fileUID); err != nil {
			return "", err
		}
		return agentmode.TokenTierContributor, nil
	})
	for _, dir := range []string{relay.issueDir, relay.prDir} {
		if !github.EnsureRequestDir(logger, filepath.Base(dir), dir) {
			t.Fatalf("cannot create the queue %s; the lane needs /var/run/hive-metrics writable by its user", dir)
		}
	}
	relay.ensureQueueDirs()
	if !relay.queuesReady {
		t.Fatal("the relay could not create its queues under /var/run/hive-metrics")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := startForgeRequestRelay(ctx, relay)
	t.Cleanup(func() {
		cancel()
		<-done
	})

	// The agent's environment: no forge credential, and a gh that fails
	// loudly, so a tool that does not reach the relay cannot pass.
	fakeBin := t.TempDir()
	fakeGH := "#!/bin/sh\necho 'forgejo hive e2e: the call fell through to gh, so the relay did not answer it' >&2\nexit 97\n"
	if err := os.WriteFile(filepath.Join(fakeBin, "gh"), []byte(fakeGH), 0o755); err != nil {
		t.Fatal(err)
	}
	l.agentEnv = append(pushbroker.PushEnv(os.Environ()),
		"PATH="+fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"HIVE_AGENT="+fjHiveAgent,
		"HIVE_REPOS="+l.repo,
		"HIVE_GH_FORGE_PICKUP_TIMEOUT=120",
		"HIVE_GH_FORGE_TIMEOUT=240",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_AUTHOR_NAME=Forgejo Hive E2E",
		"GIT_AUTHOR_EMAIL=e2e@example.invalid",
		"GIT_COMMITTER_NAME=Forgejo Hive E2E",
		"GIT_COMMITTER_EMAIL=e2e@example.invalid",
	)
	return l
}

// runTool runs bin/<tool>.sh as the agent and returns its stdout and stderr.
func (l *fjHiveLane) runTool(t *testing.T, dir, tool string, args ...string) (string, string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), fjHiveToolTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", append([]string{filepath.Join(l.bin, tool+".sh")}, args...)...)
	cmd.Dir = dir
	cmd.Env = l.agentEnv
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	t.Logf("%s %s: exit %v\nstdout:\n%s\nstderr:\n%s", tool, strings.Join(args, " "), err, stdout.String(), stderr.String())
	return stdout.String(), stderr.String(), err
}

// git runs git as the agent in dir and returns its trimmed output.
func (l *fjHiveLane) git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = l.agentEnv
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// api reads one Forgejo API path with the hive's token, as the operator
// would check the forge, and decodes it into into.
func (l *fjHiveLane) api(t *testing.T, path string, into any) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, l.url+"/api/v1"+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "token "+l.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode == http.StatusOK && into != nil {
		if err := json.Unmarshal(body, into); err != nil {
			t.Fatalf("GET %s: %v: %s", path, err, body)
		}
	}
	return resp.StatusCode
}

// fjHiveRequestPath is the request file an asynchronous tool reports.
var fjHiveRequestPath = regexp.MustCompile(`request (/\S+\.json) \(`)

// fjHiveOutcome is what one live request came to.
type fjHiveOutcome struct {
	OK    bool
	Error string
	// Settled is how the relay settled the request: "" when it removed it,
	// else the suffix it renamed it with.
	Settled string
}

// awaitRequest waits for the relay to settle the request an asynchronous
// tool queued, and reads its result.
func (l *fjHiveLane) awaitRequest(t *testing.T, stdout string) fjHiveOutcome {
	t.Helper()
	m := fjHiveRequestPath.FindStringSubmatch(stdout)
	if m == nil {
		t.Fatalf("the tool reported no request path:\n%s", stdout)
	}
	path := m[1]
	result := strings.TrimSuffix(path, ".json") + ".result.json"
	deadline := time.Now().Add(fjHiveSettleTimeout)
	for {
		_, pending := os.Stat(path)
		if _, err := os.Stat(result); err == nil && pending != nil {
			break
		}
		if time.Now().After(deadline) {
			out := fjHiveOutcome{Error: "the relay did not settle " + path + " within " + fjHiveSettleTimeout.String()}
			if b, err := os.ReadFile(result); err == nil {
				out.Error += "; last result: " + string(b)
			}
			return out
		}
		time.Sleep(time.Second)
	}
	var res forgeRelayResult
	b, err := os.ReadFile(result)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &res); err != nil {
		t.Fatalf("result %s: %v: %s", result, err, b)
	}
	out := fjHiveOutcome{OK: res.OK, Error: res.Error}
	for _, suffix := range []string{".rejected", ".denied", ".failed", ".bad"} {
		if _, err := os.Stat(path + suffix); err == nil {
			out.Settled = suffix
		}
	}
	return out
}

// hiveGH runs hive-gh and decodes the JSON it prints.
func (l *fjHiveLane) hiveGH(t *testing.T, into any, args ...string) fjHiveOutcome {
	t.Helper()
	stdout, stderr, err := l.runTool(t, "", "hive-gh", args...)
	if err != nil {
		return fjHiveOutcome{Error: strings.TrimSpace(stderr)}
	}
	if into != nil {
		if err := json.Unmarshal([]byte(stdout), into); err != nil {
			return fjHiveOutcome{Error: fmt.Sprintf("hive-gh printed no JSON view: %v: %s", err, stdout)}
		}
	}
	return fjHiveOutcome{OK: true}
}

// hiveClone runs hive-clone and reports how it ended.
func (l *fjHiveLane) hiveClone(t *testing.T, args ...string) fjHiveOutcome {
	t.Helper()
	_, stderr, err := l.runTool(t, "", "hive-clone", append([]string{"--repo", l.repo}, args...)...)
	if err != nil {
		return fjHiveOutcome{Error: strings.TrimSpace(stderr)}
	}
	return fjHiveOutcome{OK: true}
}

func (l *fjHiveLane) remoteURL() string { return pushbroker.ForgeRepoURL(l.url, l.repo) }

// anonGit runs git with no credential of any kind, plus the extra env.
func anonGit(extra []string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Env = append(append(pushbroker.PushEnv(os.Environ()),
		"GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_ASKPASS=", "SSH_ASKPASS="), extra...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (l *fjHiveLane) clonePrivate(t *testing.T) {
	dir := filepath.Join(l.workDir, l.name)
	if out := l.hiveClone(t, "--dir", dir); !out.OK {
		t.Fatalf("hive-clone of the private repo failed: %s", out.Error)
	}
	if got := l.git(t, dir, "rev-parse", "--abbrev-ref", "HEAD"); got != "main" {
		t.Errorf("checked-out branch = %q, want the default branch main", got)
	}
	if got := l.git(t, dir, "rev-parse", "HEAD"); got != l.mainSHA {
		t.Errorf("HEAD = %s, want main on Forgejo at %s", got, l.mainSHA)
	}
	if got := l.git(t, dir, "remote", "get-url", "origin"); got != l.remoteURL() {
		t.Errorf("origin = %q, want %q", got, l.remoteURL())
	}
	if _, err := os.Stat(filepath.Join(dir, "README.md")); err != nil {
		t.Errorf("the checkout has no README.md from the seeded repo: %v", err)
	}
	l.checkout = dir

	// The same repo without a credential: the clone must fail, and the
	// API must not show the repo. A control with the token shows the
	// failure is the repo's privacy, not the TLS edge or the network.
	if out, err := anonGit(nil, "ls-remote", l.remoteURL()); err == nil || strings.Contains(out, l.mainSHA) {
		t.Errorf("an anonymous ls-remote of the private repo succeeded:\n%s", out)
	}
	if out, err := anonGit(nil, "clone", "--no-checkout", l.remoteURL(), filepath.Join(t.TempDir(), "anon")); err == nil {
		t.Errorf("an anonymous clone of the private repo succeeded:\n%s", out)
	}
	basic := base64.StdEncoding.EncodeToString([]byte(l.owner + ":" + l.token))
	withToken := []string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.extraHeader", "GIT_CONFIG_VALUE_0=Authorization: Basic " + basic}
	if out, err := anonGit(withToken, "ls-remote", l.remoteURL(), "refs/heads/main"); err != nil || !strings.Contains(out, l.mainSHA) {
		t.Errorf("control: ls-remote with the hive's token = %v, want main at %s (so the anonymous failure says nothing)", err, l.mainSHA)
	}
	resp, err := http.Get(l.url + "/api/v1/repos/" + l.repo)
	if err != nil {
		t.Fatalf("anonymous API read: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		t.Errorf("an anonymous API read of the private repo answered 200")
	}
}

func fjHiveFind(items []map[string]any, match func(map[string]any) bool) map[string]any {
	for _, it := range items {
		if match(it) {
			return it
		}
	}
	return nil
}

func (l *fjHiveLane) readRelay(t *testing.T) {
	n := strconv.Itoa(l.pr)

	var pr struct {
		Number      int              `json:"number"`
		Title       string           `json:"title"`
		State       string           `json:"state"`
		HeadRefName string           `json:"headRefName"`
		HeadRefOid  string           `json:"headRefOid"`
		BaseRefName string           `json:"baseRefName"`
		Author      string           `json:"author"`
		Forge       string           `json:"forge"`
		Rollup      []map[string]any `json:"statusCheckRollup"`
	}
	if out := l.hiveGH(t, &pr, "pr", "view", n, "--repo", l.repo); !out.OK {
		t.Fatalf("hive-gh pr view: %s", out.Error)
	}
	if pr.Number != l.pr || pr.Title != "E2E PR" || pr.State != "OPEN" || pr.HeadRefName != l.prBranch ||
		pr.HeadRefOid != l.prHead || pr.BaseRefName != "main" || pr.Author != l.owner || pr.Forge != "forgejo" {
		t.Errorf("pr view = %+v, want the seeded PR #%d %q OPEN %s@%s into main by %s on forgejo", pr, l.pr, "E2E PR", l.prBranch, l.prHead, l.owner)
	}
	if fjHiveFind(pr.Rollup, func(c map[string]any) bool { return c["name"] == l.checkContext && c["conclusion"] == "SUCCESS" }) == nil {
		t.Errorf("pr view statusCheckRollup = %v, want %s SUCCESS", pr.Rollup, l.checkContext)
	}

	var checks []map[string]any
	if out := l.hiveGH(t, &checks, "pr", "checks", n, "--repo", l.repo); !out.OK {
		t.Fatalf("hive-gh pr checks: %s", out.Error)
	}
	if fjHiveFind(checks, func(c map[string]any) bool {
		return c["name"] == l.checkContext && c["bucket"] == "pass" && c["state"] == "SUCCESS"
	}) == nil {
		t.Errorf("pr checks = %v, want %s pass/SUCCESS", checks, l.checkContext)
	}

	var reviews struct {
		Number  int              `json:"number"`
		Reviews []map[string]any `json:"reviews"`
	}
	if out := l.hiveGH(t, &reviews, "pr", "reviews", n, "--repo", l.repo); !out.OK {
		t.Fatalf("hive-gh pr reviews: %s", out.Error)
	}
	if fjHiveFind(reviews.Reviews, func(r map[string]any) bool {
		return r["author"] == l.reviewer && r["body"] == l.reviewBody && r["state"] == "COMMENTED" && r["commit"] == l.prHead
	}) == nil {
		t.Errorf("pr reviews = %v, want %s's COMMENTED review %q on %s", reviews.Reviews, l.reviewer, l.reviewBody, l.prHead)
	}

	var comments struct {
		Number   int              `json:"number"`
		Comments []map[string]any `json:"comments"`
	}
	if out := l.hiveGH(t, &comments, "pr", "comments", n, "--repo", l.repo); !out.OK {
		t.Fatalf("hive-gh pr comments: %s", out.Error)
	}
	if fjHiveFind(comments.Comments, func(c map[string]any) bool {
		return c["author"] == l.owner && c["body"] == l.commentBody
	}) == nil {
		t.Errorf("pr comments = %v, want %s's comment %q", comments.Comments, l.owner, l.commentBody)
	}
}

// fjHiveKickTool is one tool the Forgejo kick text names, as a command in
// backticks, and how the lane drives it live.
type fjHiveKickTool struct {
	command string
	// skip, when set, is why the lane does not drive this tool.
	skip  string
	drive func(t *testing.T) fjHiveOutcome
}

// fjHiveKickCommands are the agent tool commands the kick names in
// backticks: `hive-<tool> <args>`. A bare tool name is prose about the tool,
// not a command an agent runs.
var fjHiveKickCommands = regexp.MustCompile("`(hive-[a-z-]+ [^`]+)`")

// fjHiveUnsupported reports an answer that says the tool is not served.
func fjHiveUnsupported(msg string) bool {
	m := strings.ToLower(msg)
	return strings.Contains(m, "not served") || strings.Contains(m, "unsupported") || strings.Contains(m, "not supported")
}

func (l *fjHiveLane) kickTools() []fjHiveKickTool {
	pr, issue := strconv.Itoa(l.pr), strconv.Itoa(l.issue)
	read := func(args ...string) func(t *testing.T) fjHiveOutcome {
		return func(t *testing.T) fjHiveOutcome {
			return l.hiveGH(t, nil, append(args, "--repo", l.repo)...)
		}
	}
	const noRunner = "needs a Forgejo Actions runner, which the lane does not start (#20414 leaves run view --log out of the first version)"
	return []fjHiveKickTool{
		{command: "hive-gh pr view <N> --repo <owner/repo>", drive: read("pr", "view", pr)},
		{command: "hive-gh issue view <N> --repo <owner/repo>", drive: read("issue", "view", issue)},
		{command: "hive-gh pr checks <N> --repo <owner/repo>", drive: read("pr", "checks", pr)},
		{command: "hive-gh pr reviews <N> --repo <owner/repo>", drive: read("pr", "reviews", pr)},
		{command: "hive-gh pr comments <N> --repo <owner/repo>", drive: read("pr", "comments", pr)},
		{command: "hive-gh issue comments <N> --repo <owner/repo>", drive: read("issue", "comments", issue)},
		{command: "hive-gh run view <run-id> --log --repo <owner/repo>", skip: noRunner},
		{command: "hive-gh run view --job <job-id> --log --repo <owner/repo>", skip: noRunner},
		{command: "hive-clone --repo <owner/repo> [--pr <N>]", drive: func(t *testing.T) fjHiveOutcome {
			dir := filepath.Join(t.TempDir(), l.name)
			out := l.hiveClone(t, "--dir", dir, "--pr", pr)
			if out.OK {
				if got := l.git(t, dir, "rev-parse", "refs/hive/pull/"+pr+"/head"); got != l.prHead {
					t.Errorf("refs/hive/pull/%s/head = %s, want the PR head %s", pr, got, l.prHead)
				}
			}
			return out
		}},
		{command: "hive-clone --repo <owner/repo> --fetch [--pr <N>]", drive: func(t *testing.T) fjHiveOutcome {
			if l.checkout == "" {
				t.Skip("clone-private left no checkout to fetch into")
			}
			return l.hiveClone(t, "--dir", l.checkout, "--fetch")
		}},
		{command: "hive-open-issue comment <N> --repo <owner/repo> --body-file <path>", drive: func(t *testing.T) fjHiveOutcome {
			marker := fmt.Sprintf("kick-tools-live comment %d", time.Now().UnixNano())
			body := filepath.Join(t.TempDir(), "comment.md")
			if err := os.WriteFile(body, []byte(marker+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			stdout, stderr, err := l.runTool(t, "", "hive-open-issue", "comment", "--repo", l.repo, issue, "--body-file", body)
			if err != nil {
				return fjHiveOutcome{Error: strings.TrimSpace(stderr)}
			}
			out := l.awaitRequest(t, stdout)
			if out.OK {
				var got []struct {
					Body string `json:"body"`
				}
				l.api(t, fmt.Sprintf("/repos/%s/issues/%d/comments", l.repo, l.issue), &got)
				found := false
				for _, c := range got {
					found = found || strings.Contains(c.Body, marker)
				}
				if !found {
					t.Errorf("the relay answered ok, but issue #%d on Forgejo has no comment %q", l.issue, marker)
				}
			}
			return out
		}},
		{command: "hive-review <N> --repo <owner/repo> --record-verdict --verdict-file <path>", drive: func(t *testing.T) fjHiveOutcome {
			report, err := json.Marshal(map[string]any{
				"lane": "review-swarm", "kind": "review", "perspective": "correctness", "verdict": "approve",
				"repo": l.repo, "number": l.pr, "head_sha": l.prHead, "summary": "kick-tools-live verdict",
				"findings": []any{}, "prs_opened": []any{}, "beads_filed": []any{},
			})
			if err != nil {
				t.Fatal(err)
			}
			verdict := filepath.Join(t.TempDir(), "verdict.json")
			if err := os.WriteFile(verdict, report, 0o600); err != nil {
				t.Fatal(err)
			}
			stdout, stderr, err := l.runTool(t, "", "hive-review", pr, "--repo", l.repo, "--record-verdict", "--verdict-file", verdict)
			if err != nil {
				return fjHiveOutcome{Error: strings.TrimSpace(stderr)}
			}
			return l.awaitRequest(t, stdout)
		}},
		{command: "hive-push-branch --repo <owner/repo> [--branch <name>]", drive: func(t *testing.T) fjHiveOutcome {
			if l.checkout == "" {
				t.Skip("clone-private left no checkout to push from")
			}
			branch := fmt.Sprintf("e2e-kick-push-%d", time.Now().Unix())
			l.git(t, l.checkout, "checkout", "-q", "-b", branch, "main")
			if err := os.WriteFile(filepath.Join(l.checkout, "kick-tools-live.txt"), []byte(branch+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			l.git(t, l.checkout, "add", "kick-tools-live.txt")
			l.git(t, l.checkout, "commit", "-q", "-s", "-m", "e2e: kick-tools-live push")
			sha := l.git(t, l.checkout, "rev-parse", "HEAD")
			stdout, stderr, err := l.runTool(t, l.checkout, "hive-push-branch", "--repo", l.repo, "--dir", l.checkout, "--branch", branch)
			if err != nil {
				return fjHiveOutcome{Error: strings.TrimSpace(stderr)}
			}
			out := l.awaitRequest(t, stdout)
			if out.OK {
				var got struct {
					Commit struct {
						ID string `json:"id"`
					} `json:"commit"`
				}
				if code := l.api(t, fmt.Sprintf("/repos/%s/branches/%s", l.repo, branch), &got); code != http.StatusOK || got.Commit.ID != sha {
					t.Errorf("the relay answered ok, but Forgejo has branch %s at %q (HTTP %d), want %s", branch, got.Commit.ID, code, sha)
				}
			}
			return out
		}},
	}
}

func (l *fjHiveLane) kickToolsLive(t *testing.T) {
	kick := scheduler.ForgejoWorkSourceRule()
	tools := l.kickTools()

	// The table follows the kick: every command it names has a row, and
	// every row is a command it still names.
	rows := map[string]bool{}
	for _, tool := range tools {
		rows[tool.command] = true
		if !strings.Contains(kick, "`"+tool.command+"`") {
			t.Errorf("the Forgejo kick no longer names `%s`; drop or update its row here:\n%s", tool.command, kick)
		}
	}
	for _, m := range fjHiveKickCommands.FindAllStringSubmatch(kick, -1) {
		if !rows[m[1]] {
			t.Errorf("the Forgejo kick names `%s`, which has no live row here; add one that drives it on the running relay", m[1])
		}
	}

	for _, tool := range tools {
		t.Run(tool.command, func(t *testing.T) {
			if tool.skip != "" {
				t.Skip(tool.skip)
			}
			got := tool.drive(t)
			if fjHiveUnsupported(got.Error) {
				t.Fatalf("the kick tells agents to run `%s`, but the live relay answered that it is not served: %s", tool.command, got.Error)
			}
			if !got.OK || got.Settled != "" {
				t.Fatalf("`%s` was not served on the live relay: ok=%v settled=%q error=%s", tool.command, got.OK, got.Settled, got.Error)
			}
		})
	}
}
