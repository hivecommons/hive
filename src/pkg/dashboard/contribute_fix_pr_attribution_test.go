package dashboard

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// relayFixPRAttributionScript loads the real bin/contributor-relay.js, answers
// `gh pr view` itself, and asks what a fix-pr task for #7 makes of pull request
// #9, which the same login opened ten minutes after the task started. It prints
// the credited PR and whether it outranks the verdict on the pane.
const relayFixPRAttributionScript = `
const { EventEmitter } = require('events');
const Module = require('module');
const startedAt = Date.now() - 18 * 60 * 1000;
const meta = {
  url: 'https://github.com/foo/bar/pull/9', author: { login: 'me' }, state: 'OPEN', mergedAt: null,
  createdAt: new Date(startedAt + 10 * 60 * 1000).toISOString(), headRefOid: 'abc', commits: [],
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
const pr = { repo: 'foo/bar', number: 7, head_sha: 'aaa' };
if (process.argv[2] === 'rerouted') pr.rerouted_from = 'erin';
const found = relay.resolveTaskPR([meta.url, 'HIVE_VERDICT: no_work_needed - nothing to push'], {
  repo: 'foo/bar', task: { kind: 'fix-pr', repo: 'foo/bar', number: 7, fix_prs: [pr] },
  taskStartedAt: startedAt, contributorLogin: 'me',
});
say(found.url + '|' + found.suppressesVerdict);
process.exit(0);
`

func relayCreditedFixPR(t *testing.T, kind string) string {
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
	cmd := exec.Command(node, "-e", relayFixPRAttributionScript, relay, kind)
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

// Observed 2026-12-29 on hivecommons/hive#27893 (hive v6): while a fix task ran,
// another relay of the same login opened #27944. The fix task's no_work_needed
// report was dropped for it, and the same head was offered again at once.
func TestFixTaskKeepsItsReportBesideAnotherSessionsPR(t *testing.T) {
	if got := relayCreditedFixPR(t, "own"); got != "|false" {
		t.Fatalf("the fix task was credited with a pull request it was told not to open: %q, want %q", got, "|false")
	}
}

// A rerouted fix may land as a replacement pull request, so it is still credited.
func TestRerouteFixTaskStillCreditsItsReplacementPR(t *testing.T) {
	const want = "https://github.com/foo/bar/pull/9|true"
	if got := relayCreditedFixPR(t, "rerouted"); got != want {
		t.Fatalf("a rerouted fix task lost its replacement pull request: %q, want %q", got, want)
	}
}
