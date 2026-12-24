//go:build forgejo_smoke

// Forgejo governor smoke: the full governor loop (discover, claim, code,
// review, merge, report) against the live, throwaway Forgejo instance
// .github/workflows/forgejo-smoke.yml starts and seeds. Where
// src/pkg/forge/forgejo_smoke_test.go exercises the forge adapter itself,
// this test drives the loop a forge-only hive actually runs: work discovery
// through enumerateForgeActionable, the agent's issue, push and pull request
// writes through forgeRequestRelay, the reviewer's record_verdict, and the
// automerge and close-on-merge sweeps (pkg/forgesweep), with every step's
// observable result asserted on the Forgejo API. No GitHub credential is
// involved anywhere: the config carries no GitHub token and every read and
// write goes through pkg/forge.
//
// The same pull request also walks the negative cases of the forge readiness
// bar's gate leg (src/docs/forge-readiness.md, #26029) before it merges: an
// agent's request for a hive-controlled label is refused, a head that moves
// while held gets the hold applied again by the hold guard, and a hold blocks
// the automerge sweep. That it then merges shows the holds were what blocked.
// The ready-for-review gate itself is lifted by the recorded approving
// verdict through the verdict gate release pass (#25938), not by hand: the
// loop's own review output is what releases the loop's own change request.
//
// It is excluded from the normal test run by the forgejo_smoke build tag and
// needs, beyond the adapter smoke's environment:
//
//	FORGEJO_MAINTAINER        a second Forgejo user with write on the repo
//	FORGEJO_MAINTAINER_TOKEN  that user's API token
//
// The maintainer plays the loop's person: the automerge sweep merges only a
// pull request whose automerge label a writer other than the author added,
// so the release (the label add and the hold lifts) is theirs.
package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/gitidentity"
	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/forgesweep"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/holdguard"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/writeback"
)

// governorSmokeLabel is the plain label the loop's label request applies to
// the work item: not a hive-controlled label, so an agent may set it.
const governorSmokeLabel = "smoke/governed"

// governorSmokeBase is the non-default branch the loop's pull request
// targets. A merge into it leaves the closing keyword for the close-on-merge
// sweep to honour, which is exactly the gap the sweep exists for: Forgejo
// itself closes a named issue only for merges into the default branch.
const governorSmokeBase = "release"

// governorSmokeAgent is the loop's worker lane; governorSmokeReviewer is its
// reviewer lane (review.reviewer_agents).
const (
	governorSmokeAgent    = "worker"
	governorSmokeReviewer = "reviewer"
)

func governorSmokeEnv(t *testing.T, key string) string {
	t.Helper()
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		t.Fatalf("%s is required for the Forgejo governor smoke", key)
	}
	return v
}

// governorSmokeAPI is one authenticated call against the Forgejo REST API,
// so every loop step's observable result is checked straight on the forge,
// independently of the relay or sweep that produced it.
func governorSmokeAPI(t *testing.T, ctx context.Context, method, baseURL, path, token string, body any) []byte {
	t.Helper()
	var payload io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshalling the %s %s body: %v", method, path, err)
		}
		payload = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(baseURL, "/")+"/api/v1"+path, payload)
	if err != nil {
		t.Fatalf("building the %s %s request: %v", method, path, err)
	}
	req.Header.Set("Authorization", "token "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		t.Fatalf("%s %s: HTTP %d: %s", method, path, resp.StatusCode, strings.TrimSpace(string(data)))
	}
	return data
}

// governorSmokeGit runs one git command for the loop's checkout and returns
// its combined output. cfg pairs are passed as GIT_CONFIG_COUNT overrides,
// so a credential never lands in a config file the relay lists.
func governorSmokeGit(t *testing.T, dir string, cfg []string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	env := append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if len(cfg) > 0 {
		env = append(env, "GIT_CONFIG_COUNT="+strconv.Itoa(len(cfg)))
		for i, kv := range cfg {
			key, value, _ := strings.Cut(kv, "=")
			env = append(env,
				fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", i, key),
				fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", i, value))
		}
	}
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		t.Fatalf("git %s in %s: %v: %s", strings.Join(args, " "), dir, err, strings.TrimSpace(out.String()))
	}
	return out.String()
}

// governorSmokeConfig is the forge-only hive the loop runs on: every repo on
// Forgejo, the forgejo block pointing at the container, auto-merge on at
// ACMM L6 (per-repo auto-merge is fail-closed below it), the automerge label
// the maintainer releases with, and the reviewer lane that may record
// verdicts. No GitHub credential is set anywhere.
func governorSmokeConfig(baseURL, repoSlug string) *config.Config {
	org, name, _ := strings.Cut(repoSlug, "/")
	cfg := &config.Config{}
	cfg.HiveID = "forgejo-governor-smoke"
	cfg.Project.Org = org
	cfg.Project.Forge = config.ForgeForgejo
	cfg.Project.Repos = []string{name}
	// The login the hive's pull requests are opened by. Without it the push
	// relay reads the lane's own open pull request as a person's and refuses
	// a second push to its branch (#20631).
	cfg.Project.AIAuthor = org
	cfg.Forgejo.URL = baseURL
	cfg.Forgejo.TokenEnv = "FORGEJO_TOKEN"
	// The hive's own login: the sweeps recognise their own pull requests and
	// issues by it.
	cfg.Forgejo.Login = org
	cfg.Governor.Labels.AutoMerge = "automerge"
	cfg.Review.ReviewerAgents = []string{governorSmokeReviewer}
	// One review perspective, so the single verdict the reviewer lane
	// records is the complete, merge-eligible approve the verdict gate
	// release reads; a real hive narrows review.perspectives the same way.
	cfg.Review.Perspectives = []string{string(review.PerspectiveCorrectness)}
	level := 6
	cfg.ACMMLevel = &level
	return cfg
}

// governorSmokeRelay is the loop's request relay, wired like the boot wires
// it: the manager's own gate (the request file's owning UID) on every queue,
// and per-test queue directories.
func governorSmokeRelay(t *testing.T, cfg *config.Config) *forgeRequestRelay {
	t.Helper()
	uid := os.Getuid()
	ownFile := func(agent string, fileUID int) error {
		if strings.TrimSpace(agent) == "" {
			return fmt.Errorf("the request names no agent")
		}
		if fileUID != uid {
			return fmt.Errorf("the request file's owner (%d) is not this user (%d)", fileUID, uid)
		}
		return nil
	}
	relay := newForgeRequestRelay(func() *config.Config { return cfg }, ownFile,
		func(agent string, fileUID int, _ string) error { return ownFile(agent, fileUID) },
		discardLogger()).
		withPushRelay(ownFile).
		withReviewRelay(ownFile, func(string, int) {})
	for _, dir := range []*string{&relay.prDir, &relay.issueDir, &relay.pushDir, &relay.reviewDir, &relay.mergeDir, &relay.cloneDir, &relay.readDir} {
		*dir = t.TempDir()
	}
	relay.openedPath = filepath.Join(t.TempDir(), "opened.json")
	// The verdict gate release reads the relay's record of the change
	// requests it opened itself; point it at the same per-test file.
	origVerdictGateOpened := forgeVerdictGateOpenedPath
	forgeVerdictGateOpenedPath = relay.openedPath
	t.Cleanup(func() { forgeVerdictGateOpenedPath = origVerdictGateOpened })
	return relay
}

// governorSmokeIssue reads one issue's state and labels straight from the
// API, as the loop's assertions on the work item.
func governorSmokeIssue(t *testing.T, ctx context.Context, baseURL, token, slug string, number int) (state string, labels []string) {
	t.Helper()
	var issue struct {
		State  string `json:"state"`
		Labels []struct {
			Name string `json:"name"`
		} `json:"labels"`
	}
	if err := json.Unmarshal(governorSmokeAPI(t, ctx, http.MethodGet, baseURL, "/repos/"+slug+"/issues/"+strconv.Itoa(number), token, nil), &issue); err != nil {
		t.Fatalf("decoding issue #%d: %v", number, err)
	}
	for _, l := range issue.Labels {
		labels = append(labels, l.Name)
	}
	return issue.State, labels
}

// governorSmokePull reads one pull request's state, merge flag, base and
// labels straight from the API.
func governorSmokePull(t *testing.T, ctx context.Context, baseURL, token, slug string, number int) (state string, merged bool, base string, labels []string) {
	t.Helper()
	var pr struct {
		State  string `json:"state"`
		Merged bool   `json:"merged"`
		Base   struct {
			Ref string `json:"ref"`
		} `json:"base"`
		Labels []struct {
			Name string `json:"name"`
		} `json:"labels"`
	}
	if err := json.Unmarshal(governorSmokeAPI(t, ctx, http.MethodGet, baseURL, "/repos/"+slug+"/pulls/"+strconv.Itoa(number), token, nil), &pr); err != nil {
		t.Fatalf("decoding pull request #%d: %v", number, err)
	}
	for _, l := range pr.Labels {
		labels = append(labels, l.Name)
	}
	return pr.State, pr.Merged, pr.Base.Ref, labels
}

func governorSmokeHasLabel(labels []string, want string) bool {
	for _, l := range labels {
		if strings.EqualFold(strings.TrimSpace(l), want) {
			return true
		}
	}
	return false
}

// governorSmokePush publishes the checkout's branch through the push relay,
// checks the forge's branch is at the checkout's head, and returns that head.
func governorSmokePush(t *testing.T, ctx context.Context, relay *forgeRequestRelay, baseURL, token, slug, branch, checkout, requestFile string) string {
	t.Helper()
	headSHA := strings.TrimSpace(governorSmokeGit(t, checkout, nil, "rev-parse", "HEAD"))
	push := github.PushBranchRequest{Repo: slug, Branch: branch, Dir: checkout, Agent: governorSmokeAgent}
	pushPath := writeRelayRequest(t, relay.pushDir, requestFile, push)
	relay.scanOnce(ctx)
	var pushResp github.PushBranchResponse
	readRelayResult(t, pushPath, &pushResp)
	if !pushResp.OK || pushResp.SHA != headSHA {
		t.Fatalf("push resp = %+v, want the branch published at %s", pushResp, headSHA)
	}
	var remoteBranch struct {
		Commit struct {
			ID string `json:"id"`
		} `json:"commit"`
	}
	if err := json.Unmarshal(governorSmokeAPI(t, ctx, http.MethodGet, baseURL, "/repos/"+slug+"/branches/"+branch, token, nil), &remoteBranch); err != nil {
		t.Fatalf("decoding the remote branch: %v", err)
	}
	if remoteBranch.Commit.ID != headSHA {
		t.Fatalf("remote branch %s is at %s, want the pushed %s", branch, remoteBranch.Commit.ID, headSHA)
	}
	return headSHA
}

// governorSmokePushEvents counts the pushes the pull request's timeline
// records.
func governorSmokePushEvents(t *testing.T, ctx context.Context, baseURL, token, slug string, number int) int {
	t.Helper()
	var events []struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(governorSmokeAPI(t, ctx, http.MethodGet, baseURL,
		fmt.Sprintf("/repos/%s/issues/%d/timeline?limit=50", slug, number), token, nil), &events); err != nil {
		t.Fatalf("decoding the timeline of #%d: %v", number, err)
	}
	n := 0
	for _, ev := range events {
		if ev.Type == "pull_push" {
			n++
		}
	}
	return n
}

// governorSmokeAwaitPush waits until the pull request is at headSHA and its
// timeline records more pushes than before. Forgejo may update both after the
// push returns, and the automerge sweep refuses a label older than the last
// recorded push, so a label added ahead of a late push event would never
// release the merge.
func governorSmokeAwaitPush(t *testing.T, ctx context.Context, baseURL, token, slug string, number int, headSHA string, before int) {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	for {
		var pr struct {
			Head struct {
				SHA string `json:"sha"`
			} `json:"head"`
		}
		if err := json.Unmarshal(governorSmokeAPI(t, ctx, http.MethodGet, baseURL, "/repos/"+slug+"/pulls/"+strconv.Itoa(number), token, nil), &pr); err != nil {
			t.Fatalf("decoding pull request #%d: %v", number, err)
		}
		pushes := governorSmokePushEvents(t, ctx, baseURL, token, slug, number)
		if pr.Head.SHA == headSHA && pushes > before {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("pull request #%d is at %s with %d recorded pushes, want %s and more than %d", number, pr.Head.SHA, pushes, headSHA, before)
		}
		select {
		case <-ctx.Done():
			t.Fatalf("context done while waiting for the push to reach pull request #%d: %v", number, ctx.Err())
		case <-time.After(time.Second):
		}
	}
}

// governorSmokeHoldGuard runs one eval cycle's hold guard step as a
// forge-only hive does, over a fresh enumeration and with no GitHub client,
// and reports whether the guard kept the pull request out of the merge lanes.
func governorSmokeHoldGuard(t *testing.T, ctx context.Context, cfg *config.Config, repoName string, number int) bool {
	t.Helper()
	result, err := enumerateActionableForCycle(ctx, cfg, nil, discardLogger())
	if err != nil {
		t.Fatalf("enumerate for the hold guard: %v", err)
	}
	drifted := enforceHoldGuard(ctx, cfg, nil, governorForge(cfg, nil, discardLogger()), result, discardLogger())
	return drifted[fmt.Sprintf("%s/%d", repoName, number)]
}

// governorSmokeLabelsRefused files the label requests an agent must not be
// served on the pull request (setting the merge release or a hold, clearing
// the review gate) and checks each is refused and none reached the forge.
func governorSmokeLabelsRefused(t *testing.T, ctx context.Context, cfg *config.Config, relay *forgeRequestRelay, baseURL, token, slug string, number int) {
	t.Helper()
	reviewGate := cfg.Governor.Labels.ReadyForReviewLabelOrDefault()
	requests := map[string]github.IssueRequest{
		"add-automerge.json":      {Labels: []string{cfg.Governor.Labels.AutoMerge}},
		"add-hold.json":           {Labels: []string{forgejoHoldLabel}},
		"remove-review-gate.json": {RemoveLabels: []string{reviewGate}},
	}
	paths := map[string]string{}
	for name, req := range requests {
		req.Kind, req.Repo, req.Number, req.Agent = "label", slug, number, governorSmokeAgent
		paths[name] = writeRelayRequest(t, relay.issueDir, name, req)
	}
	relay.scanOnce(ctx)
	for name, path := range paths {
		var resp github.IssueResponse
		readRelayResult(t, path, &resp)
		if resp.OK || !strings.Contains(resp.Error, "hive-controlled label") {
			t.Fatalf("%s resp = %+v, want a hive-controlled label refusal", name, resp)
		}
	}
	_, _, _, labels := governorSmokePull(t, ctx, baseURL, token, slug, number)
	if !governorSmokeHasLabel(labels, reviewGate) || governorSmokeHasLabel(labels, forgejoHoldLabel) ||
		governorSmokeHasLabel(labels, cfg.Governor.Labels.AutoMerge) {
		t.Fatalf("pull request #%d carries %v after the refused label requests, want them to change nothing", number, labels)
	}
}

// governorSmokeSweepBlocked runs one automerge sweep and checks it leaves the
// pull request unmerged because of label.
func governorSmokeSweepBlocked(t *testing.T, ctx context.Context, sweeper *forgesweep.Sweeper, baseURL, token, slug string, number int, label string) {
	t.Helper()
	_, repoName, _ := strings.Cut(slug, "/")
	outcomes := sweeper.AutoMerge(ctx)
	found := false
	for _, o := range outcomes {
		if o.Repo != repoName || o.Number != number {
			continue
		}
		found = true
		if o.Merged || o.Reason != "blocked-by-label:"+label {
			t.Fatalf("automerge outcome for pull request #%d = %+v, want it blocked by %q", number, o, label)
		}
	}
	if !found {
		t.Fatalf("the automerge sweep did not consider pull request #%d; outcomes: %+v", number, outcomes)
	}
	if state, merged, _, _ := governorSmokePull(t, ctx, baseURL, token, slug, number); merged || !strings.EqualFold(state, "open") {
		t.Fatalf("pull request #%d is %s (merged %v) while %q holds it", number, state, merged, label)
	}
}

func TestForgejoGovernorSmoke(t *testing.T) {
	baseURL := governorSmokeEnv(t, "FORGEJO_URL")
	token := governorSmokeEnv(t, "FORGEJO_TOKEN")
	repoSlug := governorSmokeEnv(t, "FORGEJO_REPO")
	maintainer := governorSmokeEnv(t, "FORGEJO_MAINTAINER")
	maintainerToken := governorSmokeEnv(t, "FORGEJO_MAINTAINER_TOKEN")
	_, repoName, _ := strings.Cut(repoSlug, "/")

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()

	cfg := governorSmokeConfig(baseURL, repoSlug)
	relay := governorSmokeRelay(t, cfg)
	// The reviewer's verdict reports land where review.Collect reads them;
	// pointed at a temp dir so the smoke judges exactly its own.
	reportDir := redirectReviewPaths(t)
	// The hold guard's ledgers, off the real data dir for the same reason.
	guardStore := newTestHoldGuardStore(t)
	swapHoldGuardHumanChangeRequests(t)

	// 1. File the work item through the relay, as the lane does.
	filed := github.IssueRequest{Repo: repoSlug, Title: "Governor smoke work item",
		Body: "Filed by the Forgejo governor smoke through the forge request relay.", Agent: governorSmokeAgent}
	filedPath := writeRelayRequest(t, relay.issueDir, "file.json", filed)
	relay.scanOnce(ctx)
	var filedResp github.IssueResponse
	readRelayResult(t, filedPath, &filedResp)
	if !filedResp.OK || filedResp.Number <= 0 {
		t.Fatalf("file issue resp = %+v, want a served create", filedResp)
	}
	issueNum := filedResp.Number
	t.Logf("filed issue #%d", issueNum)

	// 2. Discover: the governor's enumeration finds the work item on the
	// forge-only config, with no GitHub client anywhere.
	result, err := enumerateActionableForCycle(ctx, cfg, nil, discardLogger())
	if err != nil {
		t.Fatalf("enumerate: %v", err)
	}
	found := false
	for _, is := range result.Issues.Items {
		if is.Repo == repoName && is.Number == issueNum {
			found = true
		}
	}
	if !found {
		t.Fatalf("enumeration does not offer issue #%d (items: %d)", issueNum, len(result.Issues.Items))
	}

	// 3. Claim: the lane takes the work item through the relay's claim kind
	// (#22074), which applies the lane's claimed-by label.
	claim := github.IssueRequest{Kind: "claim", Repo: repoSlug, Number: issueNum, Agent: governorSmokeAgent}
	claimPath := writeRelayRequest(t, relay.issueDir, "claim.json", claim)
	relay.scanOnce(ctx)
	var claimResp github.IssueResponse
	readRelayResult(t, claimPath, &claimResp)
	if !claimResp.OK {
		t.Fatalf("claim resp = %+v; the claim kind is served by the forge request relay (#22074), so a refusal here means that relay path is broken", claimResp)
	}
	claimLabel := claims.ClaimedByLabel(claims.Claim{Holder: claims.ReplicaBase(governorSmokeAgent), Kind: claims.KindAgent})
	_, labels := governorSmokeIssue(t, ctx, baseURL, token, repoSlug, issueNum)
	if !governorSmokeHasLabel(labels, claimLabel) {
		t.Fatalf("issue #%d carries %v after the claim, want %q", issueNum, labels, claimLabel)
	}

	// 4. Code: the lane pushes a branch through the relay and opens the pull
	// request through it. The branch carries one commit in the lane's own
	// identity, signed off, as the push relay's sign-off gate requires.
	remote := strings.TrimRight(baseURL, "/") + "/" + repoSlug + ".git"
	authHeader := "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+token))
	branch := "smoke-governor"
	checkout := filepath.Join(t.TempDir(), "checkout")
	governorSmokeGit(t, "", []string{"http.extraHeader=" + authHeader}, "clone", "--quiet", remote, checkout)
	name, email, ok := gitidentity.AgentIdentity(governorSmokeAgent)
	if !ok {
		t.Fatalf("no commit identity for lane %q", governorSmokeAgent)
	}
	governorSmokeGit(t, checkout, nil, "config", "user.name", name)
	governorSmokeGit(t, checkout, nil, "config", "user.email", email)
	governorSmokeGit(t, checkout, nil, "checkout", "--quiet", "-b", branch)
	if err := os.WriteFile(filepath.Join(checkout, "GOVERNOR.md"), []byte("forgejo governor smoke\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	governorSmokeGit(t, checkout, nil, "add", "GOVERNOR.md")
	governorSmokeGit(t, checkout, nil, "commit", "--quiet", "-s", "-m", "smoke: add GOVERNOR.md")
	headSHA := governorSmokePush(t, ctx, relay, baseURL, token, repoSlug, branch, checkout, "push.json")

	pr := github.PRRequest{Repo: repoSlug, Head: branch, Base: governorSmokeBase, Title: "Governor smoke change",
		Body:   fmt.Sprintf("Fixes #%d\n\nA governed change from the Forgejo governor smoke.", issueNum),
		Agent:  governorSmokeAgent,
		IssueN: []int{issueNum}}
	prPath := writeRelayRequest(t, relay.prDir, "pr.json", pr)
	relay.scanOnce(ctx)
	var prResp github.PRResponse
	readRelayResult(t, prPath, &prResp)
	if !prResp.OK || prResp.Number <= 0 {
		t.Fatalf("open PR resp = %+v", prResp)
	}
	prNum := prResp.Number
	t.Logf("opened pull request #%d", prNum)
	prState, _, prBase, prLabels := governorSmokePull(t, ctx, baseURL, token, repoSlug, prNum)
	if !strings.EqualFold(prState, "open") || prBase != governorSmokeBase {
		t.Fatalf("pull request #%d is %s onto %q, want open onto %q", prNum, prState, prBase, governorSmokeBase)
	}
	if !governorSmokeHasLabel(prLabels, cfg.Governor.Labels.ReadyForReviewLabelOrDefault()) {
		t.Fatalf("pull request #%d carries %v, want the %q review gate the relay holds it with", prNum, prLabels, cfg.Governor.Labels.ReadyForReviewLabelOrDefault())
	}

	// 4a. Label refusal: the lane may not set or clear a hive-controlled label
	// on its own pull request.
	governorSmokeLabelsRefused(t, ctx, cfg, relay, baseURL, token, repoSlug, prNum)

	// 4b. Hold drift, first half: the review gate holds the pull request
	// while the lane pushes again. The guard keeps the head it first saw
	// held, so whatever lifts the gate below holds the moved head again.
	reHold := github.DecisionNeededLabelName()
	heldSHA := headSHA
	if governorSmokeHoldGuard(t, ctx, cfg, repoName, prNum) {
		t.Fatalf("the hold guard reports drift on pull request #%d before its head moved", prNum)
	}
	if rec, ok := guardStore.Recorded(repoSlug, prNum); !ok || rec.HeadSHA != heldSHA {
		t.Fatalf("hold snapshot = %+v (recorded %v), want pull request #%d held at %s", rec, ok, prNum, heldSHA)
	}
	pushes := governorSmokePushEvents(t, ctx, baseURL, token, repoSlug, prNum)
	if err := os.WriteFile(filepath.Join(checkout, "GOVERNOR.md"), []byte("forgejo governor smoke, moved while held\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	governorSmokeGit(t, checkout, nil, "add", "GOVERNOR.md")
	governorSmokeGit(t, checkout, nil, "commit", "--quiet", "-s", "-m", "smoke: move the held head")
	headSHA = governorSmokePush(t, ctx, relay, baseURL, token, repoSlug, branch, checkout, "push-held.json")
	governorSmokeAwaitPush(t, ctx, baseURL, token, repoSlug, prNum, headSHA, pushes)
	governorSmokeHoldGuard(t, ctx, cfg, repoName, prNum)
	if rec, ok := guardStore.Recorded(repoSlug, prNum); !ok || rec.HeadSHA != heldSHA {
		t.Fatalf("hold snapshot = %+v (recorded %v) after a push under the hold, want it still at %s", rec, ok, heldSHA)
	}

	// 5. Review: the reviewer lane records its verdict through the relay's
	// record_verdict, which writes the report review.Collect reads and
	// nothing to the forge.
	verdict, err := json.Marshal(map[string]any{
		"lane": "review-swarm", "kind": "review", "summary": "judged",
		"findings": []any{}, "prs_opened": []any{}, "beads_filed": []any{},
		"perspective": "correctness", "verdict": string(review.VerdictApprove),
		"repo": repoSlug, "number": prNum, "head_sha": headSHA,
	})
	if err != nil {
		t.Fatal(err)
	}
	verdictReq := github.ReviewRequest{Repo: repoSlug, Number: prNum, Event: github.ReviewEventRecordVerdict,
		Agent: governorSmokeReviewer, Report: string(verdict)}
	verdictPath := writeRelayRequest(t, relay.reviewDir, "verdict.json", verdictReq)
	relay.scanOnce(ctx)
	var verdictResp github.ReviewResponse
	readRelayResult(t, verdictPath, &verdictResp)
	if !verdictResp.OK || verdictResp.Error != "" {
		t.Fatalf("record_verdict resp = %+v", verdictResp)
	}
	matches, err := filepath.Glob(filepath.Join(reportDir, review.ReviewReportFilePrefix+"*"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("verdict reports = %v (%v), want exactly the one the reviewer recorded", matches, err)
	}
	raw, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	var recorded review.PerspectiveReport
	if err := json.Unmarshal(raw, &recorded); err != nil {
		t.Fatalf("decoding the recorded verdict: %v", err)
	}
	if recorded.Verdict != review.VerdictApprove || recorded.HeadSHA != headSHA || recorded.Number != prNum {
		t.Fatalf("recorded verdict = %+v, want an approve on #%d at %s", recorded, prNum, headSHA)
	}

	// 5a. Verdict gate release: the recorded approving verdict, not a
	// person's hand, lifts the ready-for-review gate (#25938). The refresh
	// collects the report into the verdict artifact exactly as the eval
	// cycle orders these passes, and the release pass then removes the gate
	// label from the held change request for the head the verdict names.
	refreshReviewVerdicts(cfg, discardLogger())
	verdicts, err := review.LoadArtifact("")
	if err != nil {
		t.Fatalf("load the verdict artifact: %v", err)
	}
	if forgePRReviewVerdict(verdicts, repoName, prNum, headSHA) != forgePRVerdictAdmitted {
		t.Fatalf("the recorded approve is not a merge-eligible verdict for pull request #%d at %s: %+v", prNum, headSHA, verdicts.Items)
	}
	releaseResult, err := enumerateActionableForCycle(ctx, cfg, nil, discardLogger())
	if err != nil {
		t.Fatalf("enumerate for the verdict gate release: %v", err)
	}
	syncForgeVerdictGateRelease(ctx, cfg, releaseResult,
		writeback.New(cfg.WritebackPolicy(), cfg.WritebackGateDeps(), ""), discardLogger())
	if _, _, _, prLabels = governorSmokePull(t, ctx, baseURL, token, repoSlug, prNum); governorSmokeHasLabel(prLabels, cfg.Governor.Labels.ReadyForReviewLabelOrDefault()) {
		t.Fatalf("pull request #%d carries %v after the approving verdict, want the ready-for-review gate released", prNum, prLabels)
	}

	// 5b. Hold drift, second half: the head moved while held, so lifting
	// the gate hands the pull request to the hold guard again — it
	// re-applies the hold, with the evidence comment, and re-arms at the
	// moved head.
	if !governorSmokeHoldGuard(t, ctx, cfg, repoName, prNum) {
		t.Fatalf("the hold guard let pull request #%d through after its head moved from %s to %s while held", prNum, heldSHA, headSHA)
	}
	if _, _, _, prLabels = governorSmokePull(t, ctx, baseURL, token, repoSlug, prNum); !governorSmokeHasLabel(prLabels, reHold) {
		t.Fatalf("pull request #%d carries %v after the drift, want the hold applied again as %q", prNum, prLabels, reHold)
	}
	if rec, ok := guardStore.Recorded(repoSlug, prNum); !ok || rec.HeadSHA != headSHA {
		t.Fatalf("hold snapshot = %+v (recorded %v) after the re-hold, want it re-armed at %s", rec, ok, headSHA)
	}
	if prComments := governorSmokeAPI(t, ctx, http.MethodGet, baseURL,
		fmt.Sprintf("/repos/%s/issues/%d/comments", repoSlug, prNum), token, nil); !strings.Contains(string(prComments), holdguard.CommentHeadingPhrase) {
		t.Fatalf("pull request #%d has no hold drift comment: %s", prNum, prComments)
	}

	// 6. Merge: the maintainer adds the automerge label and CI goes green on
	// the head, which leaves only a hold in the way: first the guard's
	// re-hold, then a person's own. Each blocks the automerge sweep. Once both
	// are lifted, on the head the guard re-armed at, the sweep lands the pull
	// request.
	governorSmokeAPI(t, ctx, http.MethodPost, baseURL, fmt.Sprintf("/repos/%s/issues/%d/labels", repoSlug, prNum),
		maintainerToken, map[string]any{"labels": []string{cfg.Governor.Labels.AutoMerge}})
	governorSmokeAPI(t, ctx, http.MethodPost, baseURL, fmt.Sprintf("/repos/%s/statuses/%s", repoSlug, headSHA),
		token, map[string]string{"state": "success", "context": "ci/forgejo-governor-smoke"})

	sweeper := forgejoSweeperFor(cfg, forgejoSweepDeps{Logger: discardLogger()})
	if sweeper == nil {
		t.Fatal("the forge-only config built no Forgejo sweeper")
	}
	governorSmokeSweepBlocked(t, ctx, sweeper, baseURL, token, repoSlug, prNum, reHold)
	governorSmokeAPI(t, ctx, http.MethodPost, baseURL, fmt.Sprintf("/repos/%s/issues/%d/labels", repoSlug, prNum),
		maintainerToken, map[string]any{"labels": []string{forgejoHoldLabel}})
	governorSmokeAPI(t, ctx, http.MethodDelete, baseURL,
		fmt.Sprintf("/repos/%s/issues/%d/labels/%s", repoSlug, prNum, reHold), maintainerToken, nil)
	governorSmokeSweepBlocked(t, ctx, sweeper, baseURL, token, repoSlug, prNum, forgejoHoldLabel)

	t.Logf("maintainer %s releases the merge of pull request #%d", maintainer, prNum)
	governorSmokeAPI(t, ctx, http.MethodDelete, baseURL,
		fmt.Sprintf("/repos/%s/issues/%d/labels/%s", repoSlug, prNum, forgejoHoldLabel), maintainerToken, nil)
	if governorSmokeHoldGuard(t, ctx, cfg, repoName, prNum) {
		t.Fatalf("the hold guard held pull request #%d again although its head %s did not move under the re-hold", prNum, headSHA)
	}
	if rec, ok := guardStore.Recorded(repoSlug, prNum); ok {
		t.Fatalf("hold snapshot = %+v after a clean lift, want it cleared", rec)
	}
	var merged *forgesweep.MergeOutcome
	deadline := time.Now().Add(2 * time.Minute)
	for {
		outcomes := sweeper.AutoMerge(ctx)
		for i := range outcomes {
			if outcomes[i].Repo == repoName && outcomes[i].Number == prNum {
				merged = &outcomes[i]
			}
		}
		if merged != nil && merged.Merged {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the automerge sweep did not merge pull request #%d; outcomes: %+v", prNum, outcomes)
		}
		// Forgejo computes mergeability asynchronously, so a freshly opened
		// pull request can briefly report not-mergeable.
		select {
		case <-ctx.Done():
			t.Fatalf("context done while waiting for the automerge: %v", ctx.Err())
		case <-time.After(3 * time.Second):
		}
	}
	prState, prMerged, _, _ := governorSmokePull(t, ctx, baseURL, token, repoSlug, prNum)
	if !prMerged || strings.EqualFold(prState, "open") {
		t.Fatalf("pull request #%d is %s (merged %v) after the automerge sweep", prNum, prState, prMerged)
	}

	// 7. Report: the lane reports on the work item through the relay, with a
	// comment and a plain label.
	reportBody := "Governor smoke report: the change merged through the forge automerge sweep."
	comment := github.IssueRequest{Kind: "comment", Repo: repoSlug, Number: issueNum, Body: reportBody, Agent: governorSmokeAgent}
	commentPath := writeRelayRequest(t, relay.issueDir, "report.json", comment)
	labelReq := github.IssueRequest{Kind: "label", Repo: repoSlug, Number: issueNum, Labels: []string{governorSmokeLabel}, Agent: governorSmokeAgent}
	labelPath := writeRelayRequest(t, relay.issueDir, "label.json", labelReq)
	relay.scanOnce(ctx)
	var commentResp, labelResp github.IssueResponse
	readRelayResult(t, commentPath, &commentResp)
	readRelayResult(t, labelPath, &labelResp)
	if !commentResp.OK || !labelResp.OK {
		t.Fatalf("report resp = %+v, label resp = %+v", commentResp, labelResp)
	}
	var comments []struct {
		Body string `json:"body"`
	}
	if err := json.Unmarshal(governorSmokeAPI(t, ctx, http.MethodGet, baseURL,
		fmt.Sprintf("/repos/%s/issues/%d/comments", repoSlug, issueNum), token, nil), &comments); err != nil {
		t.Fatalf("decoding the issue comments: %v", err)
	}
	foundComment := false
	for _, c := range comments {
		if c.Body == reportBody {
			foundComment = true
		}
	}
	if !foundComment {
		t.Fatalf("the report comment is not on issue #%d", issueNum)
	}
	_, labels = governorSmokeIssue(t, ctx, baseURL, token, repoSlug, issueNum)
	if !governorSmokeHasLabel(labels, governorSmokeLabel) {
		t.Fatalf("issue #%d carries %v, want %q", issueNum, labels, governorSmokeLabel)
	}

	// 8. Close-on-merge: the sweep closes the issue the merged pull request
	// names with a closing keyword. Its grace period exists so Forgejo's own
	// closing (default-branch merges only) lands first; the clock is advanced
	// past it, as the next scheduled pass would be.
	sweeper.Now = func() time.Time { return time.Now().Add(3 * time.Minute) }
	var closed *forgesweep.CloseOutcome
	for _, o := range sweeper.CloseOnMerge(ctx) {
		if o.Repo == repoName && o.Issue == issueNum && o.PR == prNum {
			closed = &o
		}
	}
	if closed == nil {
		t.Fatal("the close-on-merge sweep did not consider the issue the merged pull request names")
	}
	t.Logf("close-on-merge outcome for issue #%d: closed=%v reason=%q", issueNum, closed.Closed, closed.Reason)
	state, _ := governorSmokeIssue(t, ctx, baseURL, token, repoSlug, issueNum)
	if !strings.EqualFold(state, "closed") {
		t.Fatalf("issue #%d is %s after the close-on-merge sweep (outcome: %+v)", issueNum, state, closed)
	}
}
