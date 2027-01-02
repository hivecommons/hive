package dashboard

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// completeBlockedBesidePR finishes issue task #42 with a blocked report that
// also names pull request #77 of the same contributor, and says whether the hub
// recorded the issue as blocked. #77 is a draft or not, has body, and was
// opened openedAfterAssign after the task was assigned.
func completeBlockedBesidePR(t *testing.T, draft bool, openedAfterAssign time.Duration, body string) bool {
	t.Helper()
	s, deps := runsTestServer(t)
	const (
		identity = "alice"
		taskID   = "ct-blocked-beside-pr"
		repo     = "myorg/repo1"
		number   = 42
		gen      = uint64(3)
	)
	assigned := time.Now().Add(-10 * time.Minute)

	mux := http.NewServeMux()
	mux.HandleFunc("/repos/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"number":     77,
			"html_url":   "https://github.com/" + repo + "/pull/77",
			"title":      "fix the fixture",
			"body":       body,
			"state":      "open",
			"draft":      draft,
			"created_at": assigned.Add(openedAfterAssign).UTC().Format(time.RFC3339),
			"user":       map[string]any{"login": identity},
			"base": map[string]any{
				"repo": map[string]any{
					"name":      "repo1",
					"full_name": repo,
					"owner":     map[string]any{"login": "myorg"},
				},
			},
		})
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	logger := slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError}))
	deps.GHClient = ghpkg.NewClientForTest(ts.URL, "myorg", []string{"repo1"}, logger)

	if err := s.contributeHub.recordLease(identity, taskID, repo, number, "contributor", gen, assigned); err != nil {
		t.Fatalf("record lease: %v", err)
	}
	task := &WSTaskAssign{TaskID: taskID, Kind: "issue", Repo: repo, Number: number, Title: "v6 test fails"}
	key := task.identityKey()
	conn := &ContributorConnection{
		profile:        &ContributorProfile{ContributorID: identity, GitHubUsername: identity},
		currentTask:    task,
		currentTaskGen: gen,
		taskAssignedAt: assigned,
	}
	session := &wsSession{h: s.contributeHub, contributor: conn}
	session.handleTaskComplete(WSMessage{
		Type: "task_complete", TaskID: taskID, TaskGen: gen, Result: "completed",
		PRURL:            "https://github.com/" + repo + "/pull/77",
		CompletionSignal: completionSignalVerdict,
		Verdict:          "no_work_needed", VerdictBlocked: true,
		VerdictReason: "the maintainer must supply a corrected test fixture",
	})

	s.contributeHub.completedMu.Lock()
	defer s.contributeHub.completedMu.Unlock()
	rec, ok := s.contributeHub.noWorkVerdicts[key]
	return ok && rec.Blocked
}

// Observed 2026-12-29 on hivecommons/hive#27874 (hive v6): the worker left
// draft #27878 and reported blocked. The run was booked shipped, and 30
// minutes later the issue went to a second worker.
func TestBlockedReportStandsBesideADraft(t *testing.T) {
	if !completeBlockedBesidePR(t, true, 2*time.Minute, "Fixes #42") {
		t.Fatal("a blocked report beside the task's own draft was not recorded as blocked")
	}
}

// Observed 2026-12-29 on hivecommons/hive#27909 (hive v6): the worker reported
// blocked on #27908, opened 31 seconds before its task. The run was booked
// shipped, and 6 minutes later the issue went out again.
func TestBlockedReportStandsBesideAPullRequestOpenedBeforeTheTask(t *testing.T) {
	if !completeBlockedBesidePR(t, false, -31*time.Second, "Fixes #41") {
		t.Fatal("a blocked report beside a pull request opened before the task was not recorded as blocked")
	}
}

// A pull request this task opened, ready for review, still outranks the report.
func TestBlockedReportBesideTheTasksOwnReadyPRStaysShipped(t *testing.T) {
	if completeBlockedBesidePR(t, false, 2*time.Minute, "Fixes #42") {
		t.Fatal("a ready pull request this task opened was recorded as blocked")
	}
}

// The relay must send the report at all. The script loads the real
// bin/contributor-relay.js, answers `gh pr view` itself, and asks whether the
// pull request outranks the verdict on the pane.
const relayBlockedBesidePRScript = `
const { EventEmitter } = require('events');
const Module = require('module');
const draft = process.argv[2] === 'draft';
const startedAt = Date.now() - 10 * 60 * 1000;
const meta = {
  url: 'https://github.com/foo/bar/pull/7', author: { login: 'me' }, state: 'OPEN', mergedAt: null,
  isDraft: draft, createdAt: new Date(startedAt + Number(process.argv[3]) * 1000).toISOString(),
  headRefOid: 'abc', commits: [],
};
const stubs = {
  child_process: {
    spawn: () => new EventEmitter(),
    execSync: cmd => String(cmd).includes('pr view') ? JSON.stringify(meta) : '',
    execFileSync: () => '',
    spawnSync: () => ({ status: 0, stdout: '' }),
    execFile: () => new EventEmitter(),
  },
  ws: class { static get OPEN() { return 1; } on() {} send() {} close() {} },
};
const load = Module._load;
Module._load = function (request) {
  return Object.prototype.hasOwnProperty.call(stubs, request) ? stubs[request] : load.apply(this, arguments);
};
const say = process.stdout.write.bind(process.stdout);
console.log = console.warn = console.error = () => {};
const relay = require(process.argv[1]);
const found = relay.resolveTaskPR([meta.url, 'HIVE_VERDICT: ' + process.argv[4]], {
  repo: 'foo/bar', task: { kind: 'issue', repo: 'foo/bar', number: 1 }, taskStartedAt: startedAt, contributorLogin: 'me',
});
say(found.url !== meta.url ? 'setup: pull request not found' : (found.suppressesVerdict ? 'suppressed' : 'stands'));
process.exit(0);
`

func relayVerdictBesidePR(t *testing.T, kind, openedAfterStartSeconds, verdict string) string {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable: the relay's pull request rule was not executed")
	}
	relay, err := filepath.Abs("../../../bin/contributor-relay.js")
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	cmd := exec.Command(node, "-e", relayBlockedBesidePRScript, relay, kind, openedAfterStartSeconds, verdict)
	cmd.Env = append(os.Environ(),
		"HOME="+home,
		"HIVE_WORKSPACE_DIR="+home,
		"HIVE_TASK_FILE="+filepath.Join(home, "task.json"),
		"HIVE_RELAY_PR_DIR="+home,
		"HIVE_GH_TOKEN_CACHE="+filepath.Join(home, "gh-token"),
		"HIVE_CONTRIBUTOR_FOOTER_FILE="+filepath.Join(home, "footer"),
		"HIVE_RELAY_ACTIVITY_FILE="+filepath.Join(home, "activity.jsonl"),
		"HIVE_RELAY_STATUS_FILE="+filepath.Join(home, "status.json"),
		"HIVE_RELAY_AUDIT_DIR="+filepath.Join(home, "audit"),
		"HIVE_RELAY_TEST_MODE=1",
		"HIVE_RELAY_VERSION=v6.0.0",
		"HIVE_REGISTRATION_TOKEN=test-token",
		"HIVE_HUB=",
		"AGENT_BACKEND=claude",
		"HIVE_CONTRIBUTOR_QUOTA_GUARD=off",
		"HIVE_CONTRIBUTOR_QUOTA_UNPROVISIONED=admit",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s", strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out))
}

func TestRelaySendsABlockedReportBesideADraftOrAnEarlierPR(t *testing.T) {
	for _, tc := range []struct{ name, kind, opened, verdict, want string }{
		{"own draft, blocked", "draft", "120", "blocked — the test is wrong", "stands"},
		{"opened 31s before the task, blocked", "ready", "-31", "blocked — waits on that pull request", "stands"},
		{"own ready PR, blocked", "ready", "120", "blocked — waits on a maintainer", "suppressed"},
		{"own draft, complete", "draft", "120", "complete — opened the draft", "suppressed"},
	} {
		if got := relayVerdictBesidePR(t, tc.kind, tc.opened, tc.verdict); got != tc.want {
			t.Errorf("%s: the verdict is %q, want %q", tc.name, got, tc.want)
		}
	}
}
