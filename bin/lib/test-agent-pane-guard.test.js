'use strict';

const assert = require('node:assert/strict');
const { spawnSync } = require('node:child_process');
const path = require('node:path');
const { test } = require('node:test');

const guardPath = path.join(__dirname, 'test-agent-pane-guard.js');

function runWith(extra) {
  const env = { PATH: process.env.PATH, ...extra };
  return spawnSync(process.execPath, ['-e', `require(${JSON.stringify(guardPath)}); console.log(process.env.TMUX_TMPDIR || '', process.env.TMUX || '')`], { env, encoding: 'utf8' });
}

test('refuses inside an agent pane with the CLAUDE.md rule', () => {
  const r = runWith({ HIVE_AGENT_SESSION: 'contributor' });
  assert.equal(r.status, 2);
  assert.match(r.stderr, /must not run inside a relay pane/);
  assert.match(r.stderr, /CLAUDE\.md/);
});

test('escape hatch and plain shells run, with tmux isolated', () => {
  for (const extra of [{}, { HIVE_AGENT_SESSION: 'contributor', HIVE_ALLOW_LOCAL_GO_TEST: '1' }]) {
    const r = runWith({ ...extra, TMUX: '/tmp/tmux-1000/default,1,0' });
    assert.equal(r.status, 0, r.stderr);
    const [tmpdir, tmux] = r.stdout.trim().split(' ');
    assert.ok(tmpdir && tmpdir !== process.env.TMUX_TMPDIR, 'private TMUX_TMPDIR');
    assert.equal(tmux || '', '');
  }
});
