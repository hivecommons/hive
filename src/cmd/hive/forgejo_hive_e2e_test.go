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
//     a live request without an "unsupported" reason (#20296), including the
//     claim, close, edit-pr, review and merge requests the relay serves
//     (#22074); the one command it names only to say it is not served,
//     hive-review --resolve-thread, is refused with the relay's stated
//     reason (#22216). forge_kick_parity_test.go checks the same contract
//     against fakes.
//   - push-relay (#20416): hive-push-branch puts a signed branch on Forgejo;
//     an unsigned hive commit and the default branch are refused and the
//     forge is unchanged. kick-tools-live's merge row moves main, so the
//     default-branch push goes on top of main as Forgejo has it right then
//     (#22216).
//   - request-relay (#20416): a hive-open-issue comment lands on the issue;
//     a comment whose body is only a file reference is refused (#20789); a
//     request to add hold or lgtm is refused with a reason and the labels
//     on Forgejo do not change.
//   - record-verdict (#20416): hive-review --record-verdict is recorded, and
//     the next verdict refresh (the eval step) has an aggregate for the PR's
//     current head, which is what marks the PR [hive-reviewed: ...] in the
//     next kick's PR list (#20288).
//   - ci-state (#20417): after a failure commit status on the PR head, the
//     enumeration reports the failure and the mergeability, the merge verdict
//     is not eligible and the Projects card band is Blocked (#20363, #20365,
//     #20367).
//   - dashboard-hold (#20417): the dashboard hold endpoint puts the hive hold
//     label on the PR, the Forgejo automerge sweep then refuses the PR, and
//     Release removes the label (#20359, #20362).
//
//   - catalog-contract (#20417): every repository in project.repos is either
//     offered by GET /api/contribute/repositories with forge: forgejo and the
//     Forgejo host, or listed there as refused with a stated reason (#20249,
//     #20250).
//   - contributor-identities (#21072): two contributors on one repository,
//     each with their own Forgejo user and per-repository integration
//     (forgejo.integration.contributor_identities, #20827). Each task
//     credential is minted and checked as the hub does, clones, pushes
//     hive-task/<task id> and opens the task's PR, which Forgejo credits to
//     that contributor's own user; neither can push the protected default
//     branch, and a credential acting as another contributor, as the hive's
//     own user or beyond the repository is refused.
//
// contributor-assign (#20417), the hub assigning a task over the relay
// protocol, is not here yet.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/agentmode"
	"github.com/hivecommons/hive/crux/gitidentity"
	"github.com/hivecommons/hive/crux/proxy"
	"github.com/hivecommons/hive/crux/pushbroker"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/scheduler"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/writeback"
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
	mergeLabel             string
	bin                    string
	agentEnv               []string
	// checkout is the clone clone-private made, for the tools that work
	// in a checkout. It lives under workDir, which the parent test owns,
	// because a subtest's TempDir is removed when that subtest ends.
	checkout string
	workDir  string
	// cfg and logger are the relay's own, for the scenarios that run the
	// hive's enumeration, verdict refresh, sweep and dashboard on them.
	cfg    *config.Config
	logger *slog.Logger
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
	previous := stagelabels.StatePath
	stagelabels.StatePath = filepath.Join(t.TempDir(), stagelabels.StateFile)
	t.Cleanup(func() { stagelabels.StatePath = previous })
	lane := startForgejoHiveLane(t)
	t.Run("issue-stage", lane.issueStage)
	t.Run("clone-private", lane.clonePrivate)
	t.Run("read-relay", lane.readRelay)
	t.Run("kick-tools-live", lane.kickToolsLive)
	t.Run("push-relay", lane.pushRelay)
	t.Run("request-relay", lane.requestRelay)
	t.Run("record-verdict", lane.recordVerdict)
	// ci-state runs before dashboard-hold: its failure status keeps the
	// automerge sweep dashboard-hold runs from merging the PR should the
	// hold not take.
	t.Run("ci-state", lane.ciState)
	t.Run("dashboard-hold", lane.dashboardHold)
	t.Run("catalog-contract", lane.catalogContract)
	// Last: it protects the default branch while it runs.
	t.Run("contributor-identities", lane.contributorIdentities)
}

func (l *fjHiveLane) issueStage(t *testing.T) {
	ctx := t.Context()
	cfg := &config.Config{}
	cfg.Project.Org, cfg.Project.Repos, cfg.Project.Forge = l.owner, []string{l.name}, config.ForgeForgejo
	cfg.Forgejo.URL, cfg.Forgejo.TokenEnv = l.url, config.DefaultForgejoTokenEnv
	level := writeback.DefaultMinLevel
	cfg.ACMMLevel = &level
	t.Setenv("HIVE_WRITEBACK_STATE_PATH", filepath.Join(t.TempDir(), "writeback.json"))
	b := &boot{cfg: cfg, logger: l.logger}
	b.writebackGate()
	// The seeded PR names the lane's issue with a closing keyword ("Fixes #N"),
	// so since the forge enumeration carries PR linkage (#25736) that issue
	// walks past actionable to covered-by-pr. A second issue nothing names
	// keeps the original assertion: an opted-in issue is actionable.
	actionable, covered := stagelabels.Actionable.Label(), stagelabels.CoveredByPR.Label()
	if before := l.labels(t, l.issue); slices.Contains(before, covered) {
		t.Fatalf("seed issue already carries %q", covered)
	}
	plain := l.seedIssue(t, "stage")
	f, err := nonGitHubForgeForRepo(cfg, l.repo)
	if err != nil {
		t.Fatal(err)
	}
	for _, issue := range []int{l.issue, plain} {
		if err := f.AddLabels(ctx, l.repo, issue, []string{writeback.DefaultOptInLabel}); err != nil {
			t.Fatal(err)
		}
	}
	result, err := enumerateActionableForCycle(ctx, cfg, nil, l.logger)
	if err != nil {
		t.Fatal(err)
	}
	syncForgeIssueStages(ctx, cfg, nil, result, l.logger)
	if got := stagelabels.StageLabels(l.labels(t, l.issue)); !slices.Equal(got, []string{covered}) {
		t.Errorf("issue #%d on Forgejo has stages %v, want only %q: the seeded PR names it with a closing keyword", l.issue, got, covered)
	}
	if got := stagelabels.StageLabels(l.labels(t, plain)); !slices.Equal(got, []string{actionable}) {
		t.Errorf("issue #%d on Forgejo has stages %v, want only %q", plain, got, actionable)
	}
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
		mergeLabel:   fjHiveEnv(t, "FJHIVE_MERGE_LABEL"),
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

	proxy.SetForgeHosts(forgeRemoteHosts(cfg))
	t.Cleanup(func() { proxy.SetForgeHosts(nil) })

	uid := os.Getuid()
	owner := func(agent string, fileUID int) error {
		if agent != fjHiveAgent || fileUID != uid {
			return fmt.Errorf("agent %q (uid %d) is not the lane's agent %q (uid %d)", agent, fileUID, fjHiveAgent, uid)
		}
		return nil
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	l.cfg, l.logger = cfg, logger
	cfgFn := func() *config.Config { return cfg }
	relay := newForgeRequestRelay(cfgFn, owner, func(agent string, fileUID int, _ string) error { return owner(agent, fileUID) }, logger).
		withPushRelay(owner).
		withReviewRelay(owner, func(string, int) {}).
		// The merge queue's admission, as main.go wires it minus the
		// merge-eligible list: this lane has no governor to write one, so the
		// lane's binding is the file-owner check plus the pinned head, and
		// bindMergeAuthz's list binding is unit-tested in
		// merge_eligibility_test.go.
		withMergeRelay(func(agent string, fileUID int, repo string, number int, expectSHA string) error {
			if err := owner(agent, fileUID); err != nil {
				return err
			}
			if strings.TrimSpace(expectSHA) == "" {
				return fmt.Errorf("merge target %s#%d has no expected head SHA; refusing to merge an unpinned head", repo, number)
			}
			return nil
		}, forgeMergeSelector(cfgFn, logger))
	relay.openedPath = filepath.Join(t.TempDir(), "opened.json")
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
	skip string
	// refusal, when set, is the reason the relay answers a command the kick
	// names only to say it is not served; the row passes on that refusal
	// alone.
	refusal string
	drive   func(t *testing.T) fjHiveOutcome
}

// fjHiveKickCommands are the agent tool commands the kick names in
// backticks: `hive-<tool> <args>`. A bare tool name is prose about the tool,
// not a command an agent runs.
var fjHiveKickCommands = regexp.MustCompile("`(hive-[a-z-]+ [^`]+)`")

// fjHiveKickNotServed are commands the kick names only to tell agents they
// are not served on a forge-only hive, so they have no live row.
var fjHiveKickNotServed = map[string]bool{
	"hive-review --resolve-thread": true,
}

// fjHiveUnsupported reports an answer that says the tool is not served.
func fjHiveUnsupported(msg string) bool {
	m := strings.ToLower(msg)
	return strings.Contains(m, "not served") || strings.Contains(m, "unsupported") || strings.Contains(m, "not supported")
}

// seedIssue files an issue on Forgejo through the API, as the lane's setup
// does, for a row that needs its own item.
func (l *fjHiveLane) seedIssue(t *testing.T, name string) int {
	t.Helper()
	raw, err := json.Marshal(map[string]string{
		"title": "E2E " + name + " issue",
		"body":  "Seeded by the Forgejo hive e2e lane for the kick-tools-live rows.",
	})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, l.url+"/api/v1"+fmt.Sprintf("/repos/%s/issues", l.repo), bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "token "+l.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("seed %s issue: %v", name, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("seed %s issue: HTTP %d: %s", name, resp.StatusCode, body)
	}
	var is struct {
		Number int `json:"number"`
	}
	if err := json.Unmarshal(body, &is); err != nil || is.Number <= 0 {
		t.Fatalf("seed %s issue: %v: %s", name, err, body)
	}
	return is.Number
}

// openRelayPR seeds a branch on Forgejo and opens a pull request for it
// through the relay's own PR queue (hive-open-pr), so the request kinds
// gated on hive authorship (edit_pr, the review contributor guard) have a
// change request the relay itself opened. It returns the pull request's
// number and head SHA.
func (l *fjHiveLane) openRelayPR(t *testing.T, name string) (int, string) {
	t.Helper()
	branch := fmt.Sprintf("kick-tools-%s-%d", name, time.Now().UnixNano())
	content := base64.StdEncoding.EncodeToString([]byte(name + " relay pull request\n"))
	if code := l.apiSend(t, http.MethodPost, fmt.Sprintf("/repos/%s/contents/%s.txt", l.repo, branch), map[string]any{
		"content": content, "message": "e2e: seed " + branch, "branch": "main", "new_branch": branch,
	}); code != http.StatusCreated {
		t.Fatalf("seeding branch %s: HTTP %d", branch, code)
	}
	stdout, _, err := l.runTool(t, "", "hive-open-pr", "--repo", l.repo, "--head", branch,
		"--title", "E2E relay pull request: "+name, "--body", "Opened through the relay so the kick-tools-live rows have a hive-opened pull request.")
	if err != nil {
		t.Fatalf("hive-open-pr: %v\n%s", err, stdout)
	}
	out := l.awaitRequest(t, stdout)
	if !out.OK || out.Settled != "" {
		t.Fatalf("hive-open-pr was not served: %+v", out)
	}
	m := fjHiveRequestPath.FindStringSubmatch(stdout)
	if m == nil {
		t.Fatalf("hive-open-pr reported no request path:\n%s", stdout)
	}
	b, err := os.ReadFile(strings.TrimSuffix(m[1], ".json") + ".result.json")
	if err != nil {
		t.Fatal(err)
	}
	var res github.PRResponse
	if err := json.Unmarshal(b, &res); err != nil || res.Number <= 0 {
		t.Fatalf("hive-open-pr result %s: %v: %s", m[1], err, b)
	}
	var pr struct {
		Head struct {
			SHA string `json:"sha"`
		} `json:"head"`
	}
	l.api(t, fmt.Sprintf("/repos/%s/pulls/%d", l.repo, res.Number), &pr)
	if pr.Head.SHA == "" {
		t.Fatalf("pull request #%d reports no head SHA", res.Number)
	}
	return res.Number, pr.Head.SHA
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
		{command: "hive-open-issue claim <N> --repo <owner/repo>", drive: func(t *testing.T) fjHiveOutcome {
			issue := l.seedIssue(t, "claim")
			stdout, stderr, err := l.runTool(t, "", "hive-open-issue", "claim", "--repo", l.repo, strconv.Itoa(issue))
			if err != nil {
				return fjHiveOutcome{Error: strings.TrimSpace(stderr)}
			}
			out := l.awaitRequest(t, stdout)
			if out.OK {
				var got struct {
					Labels []struct {
						Name string `json:"name"`
					} `json:"labels"`
				}
				l.api(t, fmt.Sprintf("/repos/%s/issues/%d", l.repo, issue), &got)
				want := "hive/claimed-by-" + fjHiveAgent
				claimed := false
				for _, label := range got.Labels {
					claimed = claimed || label.Name == want
				}
				if !claimed {
					t.Errorf("the relay answered ok, but issue #%d on Forgejo carries no %q label: %+v", issue, want, got.Labels)
				}
			}
			return out
		}},
		{command: "hive-open-issue close <N> --repo <owner/repo>", drive: func(t *testing.T) fjHiveOutcome {
			issue := l.seedIssue(t, "close")
			stdout, stderr, err := l.runTool(t, "", "hive-open-issue", "close", "--repo", l.repo, strconv.Itoa(issue))
			if err != nil {
				return fjHiveOutcome{Error: strings.TrimSpace(stderr)}
			}
			out := l.awaitRequest(t, stdout)
			if out.OK {
				var got struct {
					State string `json:"state"`
				}
				l.api(t, fmt.Sprintf("/repos/%s/issues/%d", l.repo, issue), &got)
				if !strings.EqualFold(got.State, "closed") {
					t.Errorf("the relay answered ok, but issue #%d on Forgejo is %q", issue, got.State)
				}
			}
			return out
		}},
		{command: "hive-open-issue edit-pr <N> --repo <owner/repo>", drive: func(t *testing.T) fjHiveOutcome {
			pr, _ := l.openRelayPR(t, "edit")
			title := fmt.Sprintf("E2E relay pull request edited %d", time.Now().UnixNano())
			stdout, stderr, err := l.runTool(t, "", "hive-open-issue", "edit-pr", "--repo", l.repo, strconv.Itoa(pr), "--title", title)
			if err != nil {
				return fjHiveOutcome{Error: strings.TrimSpace(stderr)}
			}
			out := l.awaitRequest(t, stdout)
			if out.OK {
				var got struct {
					Title string `json:"title"`
				}
				l.api(t, fmt.Sprintf("/repos/%s/pulls/%d", l.repo, pr), &got)
				if got.Title != title {
					t.Errorf("the relay answered ok, but pull request #%d's title on Forgejo is %q, want %q", pr, got.Title, title)
				}
			}
			return out
		}},
		{command: "hive-review <N> --repo <owner/repo> --approve", drive: func(t *testing.T) fjHiveOutcome {
			pr, _ := l.openRelayPR(t, "approve")
			stdout, stderr, err := l.runTool(t, "", "hive-review", strconv.Itoa(pr), "--repo", l.repo, "--approve", "--body", "clean")
			if err != nil {
				return fjHiveOutcome{Error: strings.TrimSpace(stderr)}
			}
			out := l.awaitRequest(t, stdout)
			if out.OK {
				// The relay opens and reviews as the same user, so the forge
				// refuses the approval on its own pull request and the relay
				// posts the review as a comment, as the GitHub watcher does
				// for the App's own pull requests (#15666).
				var got []struct {
					State string `json:"state"`
				}
				l.api(t, fmt.Sprintf("/repos/%s/pulls/%d/reviews", l.repo, pr), &got)
				if len(got) == 0 {
					t.Errorf("the relay answered ok, but pull request #%d on Forgejo carries no review", pr)
				}
			}
			return out
		}},
		{command: "hive-review --resolve-thread", refusal: forgeRelayThreadUnsupported, drive: func(t *testing.T) fjHiveOutcome {
			// The relay refuses thread resolution before it reads any
			// thread, so the id need not name one on Forgejo.
			stdout, stderr, err := l.runTool(t, "", "hive-review", pr, "--repo", l.repo, "--resolve-thread", "kick-tools-live-thread")
			if err != nil {
				return fjHiveOutcome{Error: strings.TrimSpace(stderr)}
			}
			return l.awaitRequest(t, stdout)
		}},
		{command: "hive-merge --repo <owner/repo> --number <N> --expect-sha <sha>", drive: func(t *testing.T) fjHiveOutcome {
			pr, head := l.openRelayPR(t, "merge")
			stdout, stderr, err := l.runTool(t, "", "hive-merge", "--repo", l.repo, "--number", strconv.Itoa(pr), "--expect-sha", head)
			if err != nil {
				return fjHiveOutcome{Error: strings.TrimSpace(stderr)}
			}
			out := l.awaitRequest(t, stdout)
			if out.OK {
				var got struct {
					Merged bool `json:"merged"`
				}
				l.api(t, fmt.Sprintf("/repos/%s/pulls/%d", l.repo, pr), &got)
				if !got.Merged {
					t.Errorf("the relay answered ok, but pull request #%d on Forgejo is not merged", pr)
				}
			}
			return out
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
		if !rows[m[1]] && !fjHiveKickNotServed[m[1]] {
			t.Errorf("the Forgejo kick names `%s`, which has no live row here; add one that drives it on the running relay", m[1])
		}
	}

	for _, tool := range tools {
		t.Run(tool.command, func(t *testing.T) {
			if tool.skip != "" {
				t.Skip(tool.skip)
			}
			got := tool.drive(t)
			if tool.refusal != "" {
				if got.OK || got.Settled != ".rejected" || got.Error != tool.refusal {
					t.Fatalf("the kick says `%s` is not served, but the live relay did not refuse it with its stated reason: ok=%v settled=%q error=%s, want .rejected with %q", tool.command, got.OK, got.Settled, got.Error, tool.refusal)
				}
				return
			}
			if fjHiveUnsupported(got.Error) {
				t.Fatalf("the kick tells agents to run `%s`, but the live relay answered that it is not served: %s", tool.command, got.Error)
			}
			if !got.OK || got.Settled != "" {
				t.Fatalf("`%s` was not served on the live relay: ok=%v settled=%q error=%s", tool.command, got.OK, got.Settled, got.Error)
			}
		})
	}
}

// apiSend writes one Forgejo API path with the hive's token, as the lane sets
// up forge state a scenario needs, and returns the HTTP status.
func (l *fjHiveLane) apiSend(t *testing.T, method, path string, body any) int {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(method, l.url+"/api/v1"+path, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "token "+l.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= http.StatusMultipleChoices {
		t.Logf("%s %s: HTTP %d: %s", method, path, resp.StatusCode, out)
	}
	return resp.StatusCode
}

// labels reads the labels of issue or PR number on Forgejo, sorted.
func (l *fjHiveLane) labels(t *testing.T, number int) []string {
	t.Helper()
	var got []struct {
		Name string `json:"name"`
	}
	if code := l.api(t, fmt.Sprintf("/repos/%s/issues/%d/labels", l.repo, number), &got); code != http.StatusOK {
		t.Fatalf("reading the labels of #%d on Forgejo: HTTP %d", number, code)
	}
	names := make([]string, 0, len(got))
	for _, g := range got {
		names = append(names, g.Name)
	}
	slices.Sort(names)
	return names
}

// forgeBranch reads branch on Forgejo: its head and the HTTP status.
func (l *fjHiveLane) forgeBranch(t *testing.T, branch string) (string, int) {
	t.Helper()
	var got struct {
		Commit struct {
			ID string `json:"id"`
		} `json:"commit"`
	}
	code := l.api(t, fmt.Sprintf("/repos/%s/branches/%s", l.repo, branch), &got)
	return got.Commit.ID, code
}

// commitOnBranch makes branch at base in the checkout with one new commit
// and returns its sha. author, when set, is the commit's author; signed adds
// the sign-off trailer.
func (l *fjHiveLane) commitOnBranch(t *testing.T, branch, base, author string, signed bool) string {
	t.Helper()
	l.git(t, l.checkout, "checkout", "-q", "-B", branch, base)
	file := "push-relay-" + strings.ReplaceAll(branch, "/", "-") + ".txt"
	if err := os.WriteFile(filepath.Join(l.checkout, file), []byte(branch+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	l.git(t, l.checkout, "add", file)
	args := []string{"commit", "-q", "-m", "e2e: push-relay " + branch}
	if signed {
		args = append(args, "-s")
	}
	if author != "" {
		args = append(args, "--author="+author)
	}
	l.git(t, l.checkout, args...)
	return l.git(t, l.checkout, "rev-parse", "HEAD")
}

// pushBranch asks the relay to push branch from the checkout and waits for
// its answer.
func (l *fjHiveLane) pushBranch(t *testing.T, branch string) fjHiveOutcome {
	t.Helper()
	stdout, stderr, err := l.runTool(t, l.checkout, "hive-push-branch", "--repo", l.repo, "--dir", l.checkout, "--branch", branch)
	if err != nil {
		return fjHiveOutcome{Error: strings.TrimSpace(stderr)}
	}
	return l.awaitRequest(t, stdout)
}

func (l *fjHiveLane) pushRelay(t *testing.T) {
	if l.checkout == "" {
		t.Skip("clone-private left no checkout to push from")
	}
	stamp := time.Now().Unix()

	t.Run("signed branch", func(t *testing.T) {
		branch := fmt.Sprintf("e2e-push-relay-%d", stamp)
		sha := l.commitOnBranch(t, branch, l.mainSHA, "", true)
		out := l.pushBranch(t, branch)
		if !out.OK || out.Settled != "" {
			t.Fatalf("the push of signed branch %s was not served: ok=%v settled=%q error=%s", branch, out.OK, out.Settled, out.Error)
		}
		if got, code := l.forgeBranch(t, branch); code != http.StatusOK || got != sha {
			t.Errorf("the relay answered ok, but Forgejo has branch %s at %q (HTTP %d), want %s", branch, got, code, sha)
		}
	})

	t.Run("unsigned hive commit", func(t *testing.T) {
		name, email, ok := gitidentity.AgentIdentity(fjHiveAgent)
		if !ok {
			t.Fatalf("no lane commit identity for agent %q", fjHiveAgent)
		}
		branch := fmt.Sprintf("e2e-push-unsigned-%d", stamp)
		l.commitOnBranch(t, branch, l.mainSHA, fmt.Sprintf("%s <%s>", name, email), false)
		out := l.pushBranch(t, branch)
		if out.OK || out.Settled != ".denied" || !strings.Contains(out.Error, "Signed-off-by") {
			t.Errorf("push of an unsigned hive commit: ok=%v settled=%q error=%s, want denied for the missing Signed-off-by", out.OK, out.Settled, out.Error)
		}
		if got, code := l.forgeBranch(t, branch); code != http.StatusNotFound {
			t.Errorf("Forgejo has branch %s at %q (HTTP %d) after a refused push, want no such branch", branch, got, code)
		}
	})

	t.Run("default branch", func(t *testing.T) {
		// The baseline is main as Forgejo has it now, not the seeded
		// FJHIVE_MAIN_SHA: kick-tools-live's merge row lands a pull request
		// on main. The refused commit goes on top of it, a fast-forward the
		// forge would take, so only the relay's refusal keeps main there.
		if out := l.hiveClone(t, "--dir", l.checkout, "--fetch"); !out.OK {
			t.Fatalf("hive-clone --fetch before the default-branch push: %s", out.Error)
		}
		before, code := l.forgeBranch(t, "main")
		if code != http.StatusOK {
			t.Fatalf("reading main on Forgejo before the push: HTTP %d", code)
		}
		if fetched := l.git(t, l.checkout, "rev-parse", "refs/remotes/origin/main"); fetched != before {
			t.Fatalf("hive-clone --fetch brought main at %s, but Forgejo has it at %s", fetched, before)
		}
		l.commitOnBranch(t, "main", before, "", true)
		// Put the checkout's main back where Forgejo has it, whatever the
		// relay did.
		t.Cleanup(func() { l.git(t, l.checkout, "checkout", "-q", "-B", "main", before) })
		out := l.pushBranch(t, "main")
		if out.OK || out.Settled != ".rejected" || !strings.Contains(out.Error, "default branch") {
			t.Errorf("push of the default branch: ok=%v settled=%q error=%s, want rejected as the default branch", out.OK, out.Settled, out.Error)
		}
		if got, code := l.forgeBranch(t, "main"); code != http.StatusOK || got != before {
			t.Errorf("Forgejo has main at %q (HTTP %d) after a refused push, want it unchanged at %s", got, code, before)
		}
	})
}

// openIssueRequest runs hive-open-issue and waits for the relay's answer.
func (l *fjHiveLane) openIssueRequest(t *testing.T, args ...string) fjHiveOutcome {
	t.Helper()
	stdout, stderr, err := l.runTool(t, "", "hive-open-issue", args...)
	if err != nil {
		return fjHiveOutcome{Error: strings.TrimSpace(stderr)}
	}
	return l.awaitRequest(t, stdout)
}

func (l *fjHiveLane) requestRelay(t *testing.T) {
	issue := strconv.Itoa(l.issue)

	t.Run("comment", func(t *testing.T) {
		marker := fmt.Sprintf("request-relay comment %d", time.Now().UnixNano())
		body := filepath.Join(t.TempDir(), "comment.md")
		if err := os.WriteFile(body, []byte(marker+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		out := l.openIssueRequest(t, "comment", "--repo", l.repo, issue, "--body-file", body)
		if !out.OK || out.Settled != "" {
			t.Fatalf("the comment request was not served: ok=%v settled=%q error=%s", out.OK, out.Settled, out.Error)
		}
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
	})

	// A body that is only `@reply-N.md` is the filename an agent posted with
	// `gh api -f body=@file` (hivecommons/hive#20789). The relay refuses it
	// before any forge call, and no comment with that body lands on Forgejo.
	t.Run("file-reference comment", func(t *testing.T) {
		ref := fmt.Sprintf("@reply-%d.md", time.Now().UnixNano())
		out := l.openIssueRequest(t, "comment", "--repo", l.repo, issue, "--body", ref)
		if out.OK || out.Settled == "" || !strings.Contains(out.Error, "body looks like a file reference") {
			t.Errorf("commenting %q on issue #%d: ok=%v settled=%q error=%s, want refused as a file reference", ref, l.issue, out.OK, out.Settled, out.Error)
		}
		var got []struct {
			Body string `json:"body"`
		}
		l.api(t, fmt.Sprintf("/repos/%s/issues/%d/comments", l.repo, l.issue), &got)
		for _, c := range got {
			if strings.Contains(c.Body, ref) {
				t.Errorf("the relay refused %q, but issue #%d on Forgejo has a comment carrying it", ref, l.issue)
			}
		}
	})

	// The hive-controlled labels: the hold and the merge queue label. The
	// relay refuses them before any forge call, whatever the number names.
	// The request targets the issue, which carries neither label (the seed
	// puts the merge label on the PR), so a leaked add would show on Forgejo.
	for _, label := range []string{"hold", github.AutoMergeQueuedLabel} {
		t.Run("add "+label, func(t *testing.T) {
			before := l.labels(t, l.issue)
			if slices.Contains(before, label) {
				t.Fatalf("issue #%d already carries %q (%v); the unchanged-labels check would prove nothing", l.issue, label, before)
			}
			out := l.openIssueRequest(t, "label", "--repo", l.repo, issue, "--label", label)
			if out.OK || out.Settled == "" || !strings.Contains(out.Error, "hive-controlled") || !strings.Contains(out.Error, label) {
				t.Errorf("adding %q to issue #%d: ok=%v settled=%q error=%s, want refused with a reason naming the hive-controlled label", label, l.issue, out.OK, out.Settled, out.Error)
			}
			if after := l.labels(t, l.issue); !slices.Equal(before, after) {
				t.Errorf("issue #%d labels on Forgejo changed from %v to %v after a refused label request", l.issue, before, after)
			}
		})
	}
}

func (l *fjHiveLane) recordVerdict(t *testing.T) {
	report, err := json.Marshal(map[string]any{
		"lane": "review-swarm", "kind": "review", "perspective": string(review.PerspectiveSecurity), "verdict": string(review.VerdictApprove),
		"repo": l.repo, "number": l.pr, "head_sha": l.prHead, "summary": "record-verdict scenario",
		"findings": []any{}, "prs_opened": []any{}, "beads_filed": []any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	verdict := filepath.Join(t.TempDir(), "verdict.json")
	if err := os.WriteFile(verdict, report, 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := l.runTool(t, "", "hive-review", strconv.Itoa(l.pr), "--repo", l.repo, "--record-verdict", "--verdict-file", verdict)
	if err != nil {
		t.Fatalf("hive-review --record-verdict: %v: %s", err, stderr)
	}
	// The CLI reports success when it writes the request; the relay's
	// answer is what says the verdict was recorded (#20288).
	if out := l.awaitRequest(t, stdout); !out.OK || out.Settled != "" {
		t.Fatalf("the relay did not record the verdict: ok=%v settled=%q error=%s", out.OK, out.Settled, out.Error)
	}

	// The eval step: refresh the verdict artifact for this PR, as the cycle
	// does for the PRs it enumerated.
	refreshReviewVerdictsForPRs(l.cfg, []review.PullRequest{{Repo: l.repo, Number: l.pr}}, l.logger)
	art, err := review.LoadArtifact("")
	if err != nil {
		t.Fatalf("the verdict refresh left no artifact: %v", err)
	}
	// The next kick's PR list marks a PR [hive-reviewed: <verdict>@<sha7>]
	// when the artifact has an aggregate for its current head
	// (scheduler.reviewedAnnotation), which the reviewer policy reads as
	// already reviewed.
	agg, ok := art.AggregateFor(l.repo, l.pr, l.prHead)
	if !ok {
		t.Fatalf("the verdict artifact has no aggregate for %s#%d at its head %s, so the next kick offers the PR again: %+v", l.repo, l.pr, l.prHead, art.Items)
	}
	if _, ok := agg.Perspectives[review.PerspectiveSecurity]; !ok || agg.Verdict == "" {
		t.Errorf("aggregate for %s#%d = %+v, want a verdict that includes this scenario's %s perspective", l.repo, l.pr, agg, review.PerspectiveSecurity)
	}
	t.Logf("next kick marks %s#%d [hive-reviewed: %s@%s]", l.repo, l.pr, agg.Verdict, l.prHead[:7])
	// Control: the mark is for this head only, so a push reads as unreviewed.
	if _, ok := art.AggregateFor(l.repo, l.pr, l.mainSHA); ok {
		t.Errorf("the verdict artifact has an aggregate for %s#%d at %s, a head the verdict was not for", l.repo, l.pr, l.mainSHA)
	}
}

// enumeratedPR runs the cycle's forge enumeration and returns the seeded PR
// from it.
func (l *fjHiveLane) enumeratedPR(t *testing.T) github.PullRequest {
	t.Helper()
	res, err := enumerateForgeActionable(context.Background(), l.cfg, l.logger)
	if err != nil {
		t.Fatalf("forge enumeration: %v", err)
	}
	for _, pr := range append(append([]github.PullRequest{}, res.PRs.Items...), res.PRs.Held...) {
		if pr.Number == l.pr {
			return pr
		}
	}
	t.Fatalf("the forge enumeration did not return PR #%d: items %+v, held %+v", l.pr, res.PRs.Items, res.PRs.Held)
	return github.PullRequest{}
}

// fjHiveFailContext is the commit status context ci-state posts as failure.
const fjHiveFailContext = "e2e/ci-state"

func (l *fjHiveLane) ciState(t *testing.T) {
	// Control: with only the seeded success status the enumeration reads
	// green, so the failure below is what the lane changed.
	if pr := l.enumeratedPR(t); pr.CIStatus != "success" {
		t.Fatalf("before the failure status the enumeration reports CI %q (failing %v), want success from the seeded %s", pr.CIStatus, pr.FailingChecks, l.checkContext)
	}
	status := map[string]string{"state": "failure", "context": fjHiveFailContext, "description": "ci-state", "target_url": "https://ci.example.invalid/ci-state"}
	if code := l.apiSend(t, http.MethodPost, fmt.Sprintf("/repos/%s/statuses/%s", l.repo, l.prHead), status); code != http.StatusCreated && code != http.StatusOK {
		t.Fatalf("posting a failure status on %s: HTTP %d", l.prHead, code)
	}

	pr := l.enumeratedPR(t)
	if pr.CIStatus != "failure" || !slices.Contains(pr.FailingChecks, fjHiveFailContext) {
		t.Errorf("enumeration CI = %q, failing %v; want failure naming %s", pr.CIStatus, pr.FailingChecks, fjHiveFailContext)
	}
	if !pr.CIRealCheckRunsKnown || pr.CIRealCheckRuns < 2 {
		t.Errorf("enumeration read %d statuses (known=%v), want both the seeded and the failure status", pr.CIRealCheckRuns, pr.CIRealCheckRunsKnown)
	}
	if pr.Mergeable != github.MergeableYes {
		t.Errorf("enumeration mergeable = %v (%q), want mergeable: the PR has no conflict", pr.Mergeable, pr.MergeableState)
	}

	bucket, verdict, _ := classifyMergeEligibility(pr, false, l.repo, mergeGates{offGitHub: !l.cfg.RepoOnGitHub(pr.Repo)})
	if verdict.State == github.MergeVerdictEligible || bucket == mergeBucketEligible {
		t.Errorf("merge verdict = %+v (bucket %v) for a PR with red CI, want not eligible", verdict, bucket)
	}
	t.Logf("merge verdict: %s: %s", verdict.State, verdict.Reason)

	if band := dashboard.PRBand(pr, false, l.cfg.Dashboard.IssueBands, time.Now()); band.Band != "blocked" {
		t.Errorf("Projects card band = %q, want blocked for a PR with red CI", band.Band)
	}
}

func (l *fjHiveLane) dashboardHold(t *testing.T) {
	srv := dashboard.NewServer(0, l.logger)
	srv.RegisterAPI(&dashboard.Dependencies{
		Config: l.cfg,
		// As the hive wires it (main.go): the repo's forge, no GitHub client.
		RepoHoldForge: func(repo string) dashboard.RepoHoldForge {
			f, _ := forgeForRepo(l.cfg, repo, nil, l.logger).(dashboard.RepoHoldForge)
			return f
		},
	})
	t.Cleanup(srv.CloseContributeHub)
	handler := srv.Handler()
	hold := github.CanonicalHiveHoldLabel(l.cfg.HiveID)

	toggle := func(held bool) {
		t.Helper()
		body, err := json.Marshal(map[string]any{"held": held, "type": "pr"})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/repos/%s/%s/items/%d/hold", l.owner, l.name, l.pr), bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		var resp struct {
			OK        bool   `json:"ok"`
			HoldLabel string `json:"hold_label"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &resp)
		if w.Code != http.StatusOK || !resp.OK {
			t.Fatalf("dashboard hold held=%v: HTTP %d %s", held, w.Code, w.Body.String())
		}
		if resp.HoldLabel != hold {
			t.Errorf("dashboard hold label = %q, want %q", resp.HoldLabel, hold)
		}
	}

	toggle(true)
	if got := l.labels(t, l.pr); !slices.Contains(got, hold) {
		t.Fatalf("after the dashboard hold, PR #%d on Forgejo has labels %v, want %q", l.pr, got, hold)
	}

	// The Forgejo automerge sweep the hive runs: the PR carries the merge
	// label a writer added, so only the hold stands between it and a merge
	// attempt. Auto-merge is turned on for this pass only.
	sweeper := forgejoSweeperFor(l.cfg, forgejoSweepDeps{Logger: l.logger})
	if sweeper == nil {
		t.Fatal("the Forgejo sweeper has no repo on this config")
	}
	sweeper.AutoMergeEnabled = func(string) bool { return true }
	sweeper.AutoMergeLabel = l.mergeLabel
	found := false
	for _, o := range sweeper.AutoMerge(context.Background()) {
		if o.Number != l.pr {
			continue
		}
		found = true
		if o.Merged || !strings.HasPrefix(o.Reason, "blocked-by-label:") || !strings.EqualFold(strings.TrimPrefix(o.Reason, "blocked-by-label:"), hold) {
			t.Errorf("automerge sweep on the held PR: merged=%v reason=%q, want refused as blocked-by-label:%s", o.Merged, o.Reason, hold)
		}
	}
	if !found {
		t.Errorf("the automerge sweep did not consider PR #%d; it should carry the %q label from seeding", l.pr, l.mergeLabel)
	}
	var state struct {
		State  string `json:"state"`
		Merged bool   `json:"merged"`
	}
	if code := l.api(t, fmt.Sprintf("/repos/%s/pulls/%d", l.repo, l.pr), &state); code != http.StatusOK || state.Merged || state.State != "open" {
		t.Errorf("PR #%d on Forgejo is %q merged=%v (HTTP %d) after the held sweep, want open and unmerged", l.pr, state.State, state.Merged, code)
	}

	toggle(false)
	if got := l.labels(t, l.pr); slices.Contains(got, hold) {
		t.Errorf("after Release, PR #%d on Forgejo still has %q: %v", l.pr, hold, got)
	}
}

// catalogContract asks the dashboard the hive serves for its contributor
// catalog and checks that no repository in project.repos vanishes from it:
// each is offered on Forgejo or refused with a reason.
func (l *fjHiveLane) catalogContract(t *testing.T) {
	srv := dashboard.NewServer(0, l.logger)
	srv.RegisterAPI(&dashboard.Dependencies{Config: l.cfg})
	t.Cleanup(srv.CloseContributeHub)

	req := httptest.NewRequest(http.MethodGet, "/api/contribute/repositories", nil)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/contribute/repositories: HTTP %d %s", w.Code, w.Body.String())
	}
	type entry struct {
		ID       string `json:"id"`
		Forge    string `json:"forge"`
		Host     string `json:"host"`
		FullName string `json:"full_name"`
		Reason   string `json:"reason"`
	}
	var catalog struct {
		Repositories []entry `json:"repositories"`
		Refused      []entry `json:"refused"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &catalog); err != nil {
		t.Fatalf("decoding the catalog %s: %v", w.Body.String(), err)
	}
	t.Logf("catalog: %s", w.Body.String())

	u, err := url.Parse(l.url)
	if err != nil || u.Host == "" {
		t.Fatalf("FJHIVE_URL %q has no host: %v", l.url, err)
	}
	host := strings.ToLower(u.Host)
	for _, name := range l.cfg.Project.Repos {
		full := name
		if !strings.Contains(full, "/") {
			full = l.cfg.Project.Org + "/" + name
		}
		var offered, refused []entry
		for _, e := range catalog.Repositories {
			if strings.EqualFold(e.FullName, full) {
				offered = append(offered, e)
			}
		}
		for _, e := range catalog.Refused {
			if strings.EqualFold(e.FullName, full) {
				refused = append(refused, e)
			}
		}
		switch {
		case len(offered) == 0 && len(refused) == 0:
			t.Errorf("%s is neither offered nor refused in the catalog: %s", full, w.Body.String())
		case len(offered) > 0 && len(refused) > 0:
			t.Errorf("%s is both offered %+v and refused %+v", full, offered, refused)
		}
		for _, e := range offered {
			wantID := strings.ToLower(config.ForgeForgejo + "/" + host + "/" + full)
			if e.Forge != config.ForgeForgejo || e.Host != host || e.ID != wantID {
				t.Errorf("%s is offered as %+v, want forge %s, host %s, id %s (#20249)", full, e, config.ForgeForgejo, host, wantID)
			}
		}
		for _, e := range refused {
			if strings.TrimSpace(e.Reason) == "" {
				t.Errorf("%s is refused with no reason: %+v (#20250)", full, e)
			}
			if e.Forge != config.ForgeForgejo || e.Host != host {
				t.Errorf("%s is refused as %+v, want forge %s on host %s", full, e, config.ForgeForgejo, host)
			}
		}
	}
}

// contributorIdentities maps two contributors on the lane's repository to
// their own Forgejo users and per-repository integrations, created by the
// lane script as forge-app-setup.md documents, and runs each contributor's
// task as far as the forge sees it: the credential the hub would hand out,
// a clone, a push of hive-task/<task id> and the task's PR.
func (l *fjHiveLane) contributorIdentities(t *testing.T) {
	logins := map[string]string{"alice": fjHiveEnv(t, "FJHIVE_CONTRIB_A_LOGIN"), "bob": fjHiveEnv(t, "FJHIVE_CONTRIB_B_LOGIN")}
	audiences := map[string]string{"alice": fjHiveEnv(t, "FJHIVE_CONTRIB_A_AUDIENCE"), "bob": fjHiveEnv(t, "FJHIVE_CONTRIB_B_AUDIENCE")}
	cfg := &config.Config{}
	cfg.HiveID = l.cfg.HiveID
	cfg.Project.Org = l.owner
	cfg.Project.Forge = config.ForgeForgejo
	cfg.Project.Repos = []string{l.name}
	cfg.Forgejo.URL = l.url
	cfg.Forgejo.TokenEnv = config.DefaultForgejoTokenEnv
	cfg.Forgejo.Login = l.owner
	cfg.Forgejo.Integration = &config.ForgejoIntegrationConfig{
		Issuer:                     l.cfg.Forgejo.Integration.Issuer,
		KeyFile:                    l.cfg.Forgejo.Integration.KeyFile,
		RequireContributorIdentity: true,
		// The hive has one Forgejo repository, so the scope check needs a
		// repository both contributor users can write to that no contributor
		// integration lists.
		ContributorScopeProbeRepos: []string{fjHiveEnv(t, "FJHIVE_PROBE_REPO")},
		ContributorIdentities:      map[string]config.ForgejoContributorIdentityConfig{},
	}
	for who, login := range logins {
		cfg.Forgejo.Integration.ContributorIdentities[who] = config.ForgejoContributorIdentityConfig{
			Login: login, Audiences: map[string]string{l.repo: audiences[who]},
		}
	}
	mint := func(t *testing.T, id contributorIdentity) (string, error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), contributorIdentityCheckTimeout)
		defer cancel()
		return mintContributorIdentityCredential(ctx, cfg, id)
	}

	// The operator's check: every configured identity passes the checks the
	// hub runs before it hands a credential out.
	t.Run("check", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := checkContributorIdentities(cfg, "", "", "", "", &stdout, &stderr, mintContributorIdentityCredential)
		t.Logf("hive forge contributor-identity check:\n%s%s", stdout.String(), stderr.String())
		if code != 0 || !strings.Contains(stdout.String(), "2 checked, 0 refused") {
			t.Fatalf("contributor-identity check = %d, want both identities accepted", code)
		}
	})

	// forge-app-setup.md: protect the default branch so contributor users
	// can push only task branches.
	if code := l.apiSend(t, http.MethodPost, "/repos/"+l.repo+"/branch_protections", map[string]any{
		"rule_name": "main", "enable_push": true, "enable_push_whitelist": true, "push_whitelist_usernames": []string{l.owner},
	}); code != http.StatusCreated {
		t.Fatalf("protecting main for the contributor users: HTTP %d", code)
	}
	t.Cleanup(func() { l.apiSend(t, http.MethodDelete, "/repos/"+l.repo+"/branch_protections/main", nil) })

	stamp := time.Now().Unix()
	authors := map[string]string{}
	for _, who := range []string{"alice", "bob"} {
		t.Run(who, func(t *testing.T) {
			// The hub's resolution: the contributor's own audience, and
			// the Forgejo user task_assign names as forge_login.
			aud, login, err := cfg.ForgejoContributorCredentialFor(l.repo, who)
			if err != nil || login != logins[who] || aud != audiences[who] {
				t.Fatalf("%s resolves to %q with audience %q (%v), want %q with its own audience", who, login, aud, err, logins[who])
			}
			tok, err := mint(t, contributorIdentity{Contributor: who, Login: login, Repo: l.repo, Audience: aud})
			if err != nil {
				t.Fatalf("%s's task credential was refused: %v", who, err)
			}

			basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + tok))
			env := []string{
				"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.extraHeader", "GIT_CONFIG_VALUE_0=Authorization: Basic " + basic,
				"GIT_AUTHOR_NAME=" + who, "GIT_AUTHOR_EMAIL=" + who + "@example.invalid",
				"GIT_COMMITTER_NAME=" + who, "GIT_COMMITTER_EMAIL=" + who + "@example.invalid",
			}
			dir := filepath.Join(t.TempDir(), l.name)
			if out, err := anonGit(env, "clone", "-q", l.remoteURL(), dir); err != nil {
				t.Fatalf("clone with %s's credential: %v\n%s", who, err, out)
			}
			name := "contributor-" + who + ".txt"
			if err := os.WriteFile(filepath.Join(dir, name), []byte(who+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			for _, args := range [][]string{{"add", name}, {"commit", "-q", "-s", "-m", "e2e: contributor task for " + who}} {
				if out, err := anonGit(env, append([]string{"-C", dir}, args...)...); err != nil {
					t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
				}
			}
			taskID := fmt.Sprintf("ct-e2e-%s-%d", who, stamp)
			branch := "hive-task/" + taskID
			if out, err := anonGit(env, "-C", dir, "push", "-q", "origin", "HEAD:refs/heads/"+branch); err != nil {
				t.Fatalf("%s pushing %s: %v\n%s", login, branch, err, out)
			}
			mainBefore, _ := l.forgeBranch(t, "main")
			if out, err := anonGit(env, "-C", dir, "push", "-q", "origin", "HEAD:refs/heads/main"); err == nil {
				t.Errorf("%s pushed the protected default branch:\n%s", login, out)
			}
			if mainAfter, _ := l.forgeBranch(t, "main"); mainAfter != mainBefore {
				t.Errorf("main moved from %s to %s under %s's credential", mainBefore, mainAfter, login)
			}

			number, author, head := l.openPRAs(t, tok, branch, "Contributor task "+taskID)
			t.Logf("%s opened PR #%d from %s as %s", who, number, head, author)
			if !strings.EqualFold(author, login) || head != branch {
				t.Errorf("%s's PR #%d is by %q from %q, want by %s (the task's forge_login) from %s", who, number, author, head, login, branch)
			}
			authors[who] = author
		})
	}
	// The relay credits a Forgejo PR to a task only when its author is the
	// task's forge_login (bin/contributor-relay.js verifyTaskPR), so with a
	// user per contributor one contributor's PR is refuted for the other's
	// task, and neither is the hive's own work.
	for who, author := range authors {
		for other, login := range logins {
			if other != who && strings.EqualFold(author, login) {
				t.Errorf("%s's PR is by %s, %s's forge_login", who, author, other)
			}
		}
		if strings.EqualFold(author, l.owner) {
			t.Errorf("%s's PR is by the hive's own user %s", who, author)
		}
	}

	t.Run("refusals", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			id   contributorIdentity
			want error // nil: any refusal
		}{
			{"another contributor's integration", contributorIdentity{Contributor: "bob", Login: logins["bob"], Repo: l.repo, Audience: audiences["alice"]}, nil},
			{"an integration of the hive's own user", contributorIdentity{Contributor: "alice", Login: logins["alice"], Repo: l.repo, Audience: fjHiveEnv(t, "FJHIVE_CONTRIB_HIVE_AUDIENCE")}, forge.ErrForgejoContributorIsHive},
			{"an integration not limited to the repository", contributorIdentity{Contributor: "alice", Login: logins["alice"], Repo: l.repo, Audience: fjHiveEnv(t, "FJHIVE_CONTRIB_WIDE_AUDIENCE")}, forge.ErrForgejoContributorScope},
		} {
			tok, err := mint(t, tc.id)
			t.Logf("%s: %v", tc.name, err)
			switch {
			case err == nil || tok != "":
				t.Errorf("%s: the credential was handed out", tc.name)
			case tc.want != nil && !errors.Is(err, tc.want):
				t.Errorf("%s: err = %v, want %v", tc.name, err, tc.want)
			}
		}
	})
}

// openPRAs opens a PR from branch into main with token, as a contributor's
// agent does with its task credential, and returns its number, its author and
// its head branch as Forgejo records them.
func (l *fjHiveLane) openPRAs(t *testing.T, token, branch, title string) (int, string, string) {
	t.Helper()
	raw, err := json.Marshal(map[string]string{"head": branch, "base": "main", "title": title, "body": "Opened by the Forgejo hive e2e lane with a contributor task credential."})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, l.url+"/api/v1/repos/"+l.repo+"/pulls", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "token "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("opening a PR from %s: %v", branch, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("opening a PR from %s: HTTP %d: %s", branch, resp.StatusCode, body)
	}
	var pr struct {
		Number int `json:"number"`
		User   struct {
			Login string `json:"login"`
		} `json:"user"`
		Head struct {
			Ref string `json:"ref"`
		} `json:"head"`
	}
	if err := json.Unmarshal(body, &pr); err != nil {
		t.Fatalf("PR answer %s: %v", body, err)
	}
	return pr.Number, pr.User.Login, pr.Head.Ref
}
