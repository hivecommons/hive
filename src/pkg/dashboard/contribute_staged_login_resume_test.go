package dashboard

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A host login refresh revokes the access token a contributor container's
// Claude CLI is using. The launcher re-stages a valid token within a minute
// (#22412), so a task that stopped at the login wall must be asked to continue
// on it instead of being failed. #26604 repaired only the login hold that
// follows the failed task.
//
// The first test takes resumeTaskOnRestagedLogin out of
// bin/contributor-relay.js and runs it under node, with the real
// staged-claude-login.js and pane-classifier.js and stand-ins for the relay's
// other functions. The second checks that the progress tick calls it.

const resumeRestagedLoginScript = `
const assert = require('node:assert/strict');
const fs = require('fs');
const path = require('path');
const bin = process.argv[1];
const file = path.join(process.argv[2], '.credentials.json');
const src = fs.readFileSync(path.join(bin, 'contributor-relay.js'), 'utf8');
const start = src.indexOf('\nfunction resumeTaskOnRestagedLogin(tmuxLines) {\n');
assert.ok(start >= 0, 'bin/contributor-relay.js has no resumeTaskOnRestagedLogin function');
const body = src.slice(start, src.indexOf('\n}\n', start) + 3);
const { paneShowsLoginRequiredError } = require(path.join(bin, 'lib', 'pane-classifier.js'));

const typed = [];
const sent = [];
const state = { accessOnly: true, human: false, throwOnType: false };
const relay = new Function('deps', 'require', 'console',
  'const { stagedClaudeAccessTokenOnly, paneShowsLoginRequiredError, paneHasPresentHuman,' +
  ' stagedClaudeCredentialsPath, tmuxSendNudge, send, nextSeq, progressModelFields } = deps;' +
  'const BACKEND = "claude"; let loginWallTicks = 0;' +
  'let currentTask = { task_id: "t1", task_gen: 7 };' + body +
  'return { resume: resumeTaskOnRestagedLogin, ticks: () => loginWallTicks,' +
  ' setTicks: n => { loginWallTicks = n; }, setTask: t => { currentTask = t; } };')({
  stagedClaudeAccessTokenOnly: () => state.accessOnly,
  paneShowsLoginRequiredError,
  paneHasPresentHuman: () => state.human,
  stagedClaudeCredentialsPath: () => file,
  tmuxSendNudge: m => { if (state.throwOnType) throw new Error('tmux is gone'); typed.push(m); },
  send: m => sent.push(m),
  nextSeq: () => 1,
  progressModelFields: () => ({}),
}, name => require(path.join(bin, name)), { log() {}, warn() {}, error() {} });

function stage(mtimeSeconds, expiresAt) {
  fs.writeFileSync(file, JSON.stringify({ claudeAiOauth: { accessToken: 'x', expiresAt } }));
  fs.utimesSync(file, mtimeSeconds, mtimeSeconds);
}
const later = Date.now() + 3600000;
const wall = ['  Ran 2 shell commands', '  ⎿  OAuth token revoked · Please run /login'];

assert.equal(relay.resume(wall), false, 'no staged file: nothing to continue on');
stage(1000, Date.now() - 1000);
assert.equal(relay.resume(wall), false, 'an expired staged login is not tried');

stage(2000, later);
state.accessOnly = false;
assert.equal(relay.resume(wall), false, 'only under access-only staging');
state.accessOnly = true;
state.human = true;
assert.equal(relay.resume(wall), false, 'never types while a person is attached');
state.human = false;
assert.equal(relay.resume(['  Do you want to proceed?']), false, 'only at a login wall');
relay.setTask(null);
assert.equal(relay.resume(wall), false, 'only while a task is running');
relay.setTask({ task_id: 't1', task_gen: 7 });
assert.equal(typed.length, 0, 'none of the refused cases typed anything');

relay.setTicks(2);
assert.equal(relay.resume(wall), true, 'a usable re-staged login resumes the task');
assert.equal(typed.length, 1, 'one message is typed');
assert.equal(paneShowsLoginRequiredError(typed[0]), false, 'the typed message must not read as a login wall');
assert.equal(relay.ticks(), 0, 'the grace starts again for the new login');
assert.equal(sent.length, 1);
assert.equal(sent[0].type, 'task_progress');
assert.equal(sent[0].status, 'working');
assert.equal(sent[0].task_id, 't1');
assert.equal(sent[0].task_gen, 7);

relay.setTicks(1);
assert.equal(relay.resume(wall), false, 'the same login is not tried twice');
assert.equal(relay.ticks(), 1, 'a login that was already tried leaves the grace running');
assert.equal(typed.length, 1);

stage(3000, later);
assert.equal(relay.resume(wall), true, 'a newer re-staged login is tried');
assert.equal(typed.length, 2);

stage(4000, later);
state.throwOnType = true;
relay.setTicks(1);
assert.equal(relay.resume(wall), false, 'a failed send falls through to the grace ticks');
assert.equal(relay.ticks(), 1);
state.throwOnType = false;
assert.equal(relay.resume(wall), false, 'a failed send is not repeated');
assert.equal(typed.length, 2);
assert.equal(sent.length, 2);
`

func TestRelayResumesTaskOnRestagedLogin(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable: resumeTaskOnRestagedLogin was not executed")
	}
	bin, err := filepath.Abs("../../../bin")
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(node, "-e", resumeRestagedLoginScript, bin, t.TempDir()).CombinedOutput()
	if err != nil {
		t.Fatalf("resume on a re-staged login failed: %v\n%s", err, out)
	}
}

func TestRelayProgressTickTriesRestagedLoginBeforeFailing(t *testing.T) {
	raw, err := os.ReadFile("../../../bin/contributor-relay.js")
	if err != nil {
		t.Fatalf("read bin/contributor-relay.js: %v", err)
	}
	src := string(raw)
	call := strings.Index(src, "    if (maybeSendAutonomyNudge(tmuxLines) || resumeTaskOnRestagedLogin(tmuxLines)) return;\n")
	if call < 0 {
		t.Fatal("the progress tick must try resumeTaskOnRestagedLogin on a blocked pane")
	}
	count := strings.Index(src, "      loginWallTicks++;\n")
	if count < 0 {
		t.Fatal("bin/contributor-relay.js no longer counts login wall ticks with loginWallTicks++")
	}
	if call > count {
		t.Error("the progress tick must try the re-staged login before it counts the login wall toward failing the task")
	}
}
