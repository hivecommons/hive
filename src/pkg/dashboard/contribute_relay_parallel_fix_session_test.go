package dashboard

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A fix task that reaches a relay while it has other work runs as a parallel
// fix session. The script loads the real bin/contributor-relay.js with every
// child process and socket faked, gives a busy relay one fix task and then
// runs one check against it. Observed 2026-12-29 on hivecommons/hive#27888
// (hive v6): the hive revoked such a session after 15 minutes without a
// progress report, the relay ignored the revoke, and a second relay was given
// the same pull request while the first session still ran.
const relayParallelFixScript = `
const { EventEmitter } = require('events');
const Module = require('module');
const children = [];
const fakeSpawn = () => {
  const child = new EventEmitter();
  child.pid = 4242;
  child.killed = false;
  child.stdin = Object.assign(new EventEmitter(), { end() {} });
  child.stdout = new EventEmitter();
  child.stderr = new EventEmitter();
  child.kill = () => { child.killed = true; };
  children.push(child);
  return child;
};
const stubs = {
  child_process: {
    spawn: fakeSpawn,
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
// killChildTree (hivecommons/hive#29415) signals the child's pid and walks
// its /proc tree for real, and the revoke below goes through it. The fake
// child's pid is not a process this script owns: on a CI runner the signals
// landed on whatever host process happened to own that pid and silently
// killed the lane's own test2json/dashboard.test pair, failing the shard
// with tests that never reported a result (no --- FAIL, no package summary,
// and the gotestsum rerun aborted because the run's stderr counted as
// errors). Seam the signal and the tree walk — setAgentProcessSeams exists
// for exactly this (#29415) — so the kills are recorded against the fake
// session instead of delivered to a host process.
const signalled = [];
relay.setAgentProcessSeams(() => 0, (pid, signal) => signalled.push([pid, signal]), () => []);
const hub = relay.getHubs()[0];
const sent = [];
hub.ws = { readyState: 1, send: payload => sent.push(JSON.parse(payload)) };
relay.setCliReady(true);
relay.setCurrentTask({ task_id: 'primary', task_gen: 1, kind: 'issue', repo: 'foo/bar', number: 1, title: 'primary', _hub: hub });
relay.handleMessage(JSON.stringify({
  type: 'task_assign', task_id: 'fix-1', task_gen: 7, kind: 'fix-pr', priority: 'interrupt', mode: 'spawn',
  repo: 'foo/bar', number: 99, title: 'red pr', url: 'https://github.com/foo/bar/pull/99',
  fix_prs: [{ repo: 'foo/bar', number: 99, head_sha: 'abc', failing_checks: ['build'] }],
  prompt: 'Fix PR foo/bar#99 on its existing branch',
}), hub);
const end = (problem) => {
  say(problem || 'ok');
  process.exit(problem ? 1 : 0);
};
if (!relay.parallelFixes.has('fix-1') || children.length !== 1) end('setup: no parallel fix session started');
const check = process.argv[2];
if (check === 'progress') {
  // HIVE_RELAY_TEST_TIMING makes the progress interval 100 ms.
  setTimeout(() => {
    const reports = sent.filter(m => m.type === 'task_progress' && m.task_id === 'fix-1' && m.task_gen === 7);
    end(reports.length ? '' : 'no task_progress was sent for the running parallel fix session');
  }, 600);
} else if (check === 'verdict') {
  children[0].stdout.emit('data', Buffer.from('token ghs_ABCDEFGHIJKLMNOPQRSTUVWXYZ1234 in the output\nThe check was cancelled by its time limit.\nHIVE_VERDICT: no_work_needed - run 123 only needs a re-run\n'));
  children[0].emit('close', 0, null);
  const done = sent.find(m => m.type === 'task_complete' && m.task_id === 'fix-1' && m.task_gen === 7);
  if (!done) end('setup: the finished parallel fix session sent no task_complete');
  if (done.verdict !== 'no_work_needed') end('the parallel fix session finished without its verdict: verdict = ' + done.verdict);
  if (done.verdict_reason !== 'run 123 only needs a re-run') end('verdict_reason = ' + done.verdict_reason);
  const tail = (done.tmux_output || []).join('\n');
  if (tail.includes('ghs_ABCDEFGHIJKLMNOPQRSTUVWXYZ1234') || !tail.includes('[REDACTED]')) end('the parallel fix session output tail left the host unredacted: ' + tail);
  end('');
} else {
  relay.handleMessage(JSON.stringify({ type: 'task_revoke', task_id: 'fix-1', reason: 'fix lease expired with no progress reported' }), hub);
  if (!children[0].killed || relay.parallelFixes.has('fix-1')) end('the revoked parallel fix session is still running');
  if (sent.some(m => m.type === 'task_failed' && m.task_id === 'fix-1')) end('a revoked session was reported as failed');
  // The revoke must tree-kill the session: SIGSTOP the root, then SIGKILL it
  // and every descendant (#29415). The seams above recorded those signals
  // against the fake session's pid instead of firing them, so assert them
  // here — the old test could only see the direct child.kill.
  if (!signalled.some(([pid, signal]) => pid === children[0].pid && signal === 'SIGKILL')) end('the revoked session was not tree-killed: signalled = ' + JSON.stringify(signalled));
  end('');
}
`

func runRelayParallelFix(t *testing.T, check string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable: the relay's parallel fix session was not executed")
	}
	relay, err := filepath.Abs("../../../bin/contributor-relay.js")
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	// The checks finish in about a second under HIVE_RELAY_TEST_TIMING=1, so a
	// 60-second bound is generous margin. Without it, a relay child that never
	// exits hung the whole pkg/dashboard binary for its 10-minute package
	// timeout with no hint of which check stalled (hivecommons/hive#29568).
	// WaitDelay keeps CombinedOutput from hanging on a grandchild that still
	// holds the pipes after the deadline kills the node child.
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "-e", relayParallelFixScript, relay, check)
	cmd.WaitDelay = 10 * time.Second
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
		if ctx.Err() != nil {
			t.Fatalf("relay %q check did not exit within 60s; partial output:\n%s", check, strings.TrimSpace(string(out)))
		}
		t.Fatalf("%s", strings.TrimSpace(string(out)))
	}
}

func TestRelayParallelFixSessionReportsProgress(t *testing.T) {
	runRelayParallelFix(t, "progress")
}

// The session's last line is its answer: without it the hive hands the same
// commit to the next worker (hivecommons/hive#28008).
func TestRelayParallelFixSessionReportsItsVerdict(t *testing.T) {
	runRelayParallelFix(t, "verdict")
}

func TestRelayStopsARevokedParallelFixSession(t *testing.T) {
	runRelayParallelFix(t, "revoke")
}
