package dashboard

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A fix task that reaches a relay with no free parallel slot preempts the
// primary task: it runs in the primary's own pane while the primary waits. The
// script loads the real bin/contributor-relay.js with every child process and
// socket faked, gives a busy relay one fix task in preempt mode and then runs
// one check against it. Observed 2026-12-29 on hivecommons/hive#27877 (hive
// v6): the hive restarted during such a fix, the relay reconnected without
// naming it, and the new hive process never took the task over.
const relayPreemptingFixScript = `
const { EventEmitter } = require('events');
const Module = require('module');
const stubs = {
  child_process: {
    spawn: () => Object.assign(new EventEmitter(), { stdout: new EventEmitter(), stderr: new EventEmitter(), kill() {} }),
    execSync: () => '',
    execFileSync: () => '',
    spawnSync: () => ({ status: 0, stdout: '' }),
    execFile: (...args) => {
      const done = args[args.length - 1];
      if (typeof done === 'function') done(null, '', '');
      return new EventEmitter();
    },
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
const hub = relay.getHubs()[0];
const sent = [];
hub.ws = { readyState: 1, send: payload => sent.push(JSON.parse(payload)) };
relay.setCliReady(true);
relay.setCurrentTask({ task_id: 'primary', task_gen: 1, kind: 'issue', repo: 'foo/bar', number: 1, title: 'primary', _hub: hub });
relay.handleMessage(JSON.stringify({
  type: 'task_assign', task_id: 'fix-1', task_gen: 7, kind: 'fix-pr', priority: 'interrupt', mode: 'preempt',
  repo: 'foo/bar', number: 99, title: 'red pr', url: 'https://github.com/foo/bar/pull/99',
  fix_prs: [{ repo: 'foo/bar', number: 99, head_sha: 'abc', failing_checks: ['build'] }],
  prompt: 'Fix PR foo/bar#99 on its existing branch',
}), hub);
const end = (problem) => {
  say(problem || 'ok');
  process.exit(problem ? 1 : 0);
};
if (!sent.some(m => m.type === 'task_accepted' && m.task_id === 'fix-1')) end('setup: the preempting fix was not accepted');
const reports = () => sent.filter(m => m.type === 'task_progress' && m.task_id === 'fix-1' && m.task_gen === 7);
const check = process.argv[2];
if (check === 'progress') {
  // HIVE_RELAY_TEST_TIMING makes the progress interval 100 ms.
  setTimeout(() => end(reports().length ? '' : 'no task_progress was sent for the preempting fix'), 600);
} else {
  sent.length = 0;
  relay.handleMessage(JSON.stringify({ type: 'auth_ok', contributor_id: 'c-1', trust_tier: 'newcomer' }), hub);
  const fix = sent.findIndex(m => m.type === 'task_progress' && m.task_id === 'fix-1' && m.task_gen === 7);
  const primary = sent.findIndex(m => m.task_id === 'primary');
  if (fix < 0) end('the reconnect did not report the preempting fix');
  if (primary >= 0 && primary < fix) end('the primary was resumed before the preempting fix was reported');
  end('');
}
`

func runRelayPreemptingFix(t *testing.T, check string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable: the relay's preempting fix was not executed")
	}
	relay, err := filepath.Abs("../../../bin/contributor-relay.js")
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	cmd := exec.Command(node, "-e", relayPreemptingFixScript, relay, check)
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
		"HIVE_RELAY_TEST_TIMING=1",
		"HIVE_RELAY_VERSION=v6.0.0",
		"HIVE_REGISTRATION_TOKEN=test-token",
		"HIVE_HUB=",
		"AGENT_BACKEND=claude",
		"HIVE_MAX_PARALLEL_FIXES=1",
		"HIVE_CONTRIBUTOR_QUOTA_GUARD=off",
		"HIVE_CONTRIBUTOR_QUOTA_UNPROVISIONED=admit",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s", strings.TrimSpace(string(out)))
	}
}

func TestRelayPreemptingFixReportsProgress(t *testing.T) {
	runRelayPreemptingFix(t, "progress")
}

func TestRelayPreemptingFixIsReportedOnReconnect(t *testing.T) {
	runRelayPreemptingFix(t, "reconnect")
}
