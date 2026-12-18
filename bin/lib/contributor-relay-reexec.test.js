'use strict';

const assert = require('node:assert/strict');
const { spawn, spawnSync } = require('node:child_process');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { test } = require('node:test');

const {
  RELAY_REEXEC_EXIT_CODE,
  RELAY_REEXEC_PARENT_ENV,
  hasForwardingParent,
} = require('./contributor-relay-reexec.js');

const libPath = path.join(__dirname, 'contributor-relay-reexec.js');

// A stand-in for the re-execed relay. Each run appends one JSON line
// (argv, pid, ppid, whether it sees a forwarding parent) to $LOG, then acts
// on $PLAN: a comma-separated list consumed one entry per run - "reexec"
// exits with the hand-back code, a number exits with it, "wait" waits for a
// signal and records it before dying by it.
const childSrc = `
const fs = require('node:fs');
const { hasForwardingParent, RELAY_REEXEC_EXIT_CODE } = require(${JSON.stringify(libPath)});
const runs = fs.existsSync(process.env.LOG) ? fs.readFileSync(process.env.LOG, 'utf8').split('\\n').filter(Boolean).length : 0;
const step = process.env.PLAN.split(',')[runs];
fs.appendFileSync(process.env.LOG, JSON.stringify({ argv: process.argv.slice(2), pid: process.pid, ppid: process.ppid, forwarded: hasForwardingParent() }) + '\\n');
if (step === 'reexec') process.exit(RELAY_REEXEC_EXIT_CODE);
if (step === 'wait') {
  process.on('SIGTERM', () => { fs.appendFileSync(process.env.LOG, JSON.stringify({ signal: 'SIGTERM' }) + '\\n'); process.removeAllListeners('SIGTERM'); process.kill(process.pid, 'SIGTERM'); });
  fs.writeFileSync(process.env.READY, '');
  setInterval(() => {}, 1000);
} else {
  process.exit(Number(step));
}
`;

// The relay that becomes the forwarding parent, launched as the launcher would.
const parentSrc = `
require(${JSON.stringify(libPath)}).becomeForwardingParent({ args: process.argv.slice(1) });
`;

function setup(plan) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'relay-reexec-'));
  const child = path.join(dir, 'child.js');
  fs.writeFileSync(child, childSrc);
  const env = { PATH: process.env.PATH, PLAN: plan, LOG: path.join(dir, 'log'), READY: path.join(dir, 'ready') };
  const runs = () => fs.readFileSync(env.LOG, 'utf8').split('\n').filter(Boolean).map(l => JSON.parse(l));
  return { dir, child, env, runs };
}

test('the forwarding parent keeps argv, respawns on hand-back without stacking, and exits with the status', () => {
  const { dir, child, env, runs } = setup('reexec,reexec,7');
  try {
    const r = spawnSync(process.execPath, ['-e', parentSrc, child, '--check-admission', 'x y'], { env, encoding: 'utf8', timeout: 20000 });
    assert.equal(r.status, 7, r.stderr);
    const seen = runs();
    assert.equal(seen.length, 3, 'one spawn per build, the hand-back respawned twice');
    const parents = new Set(seen.map(s => s.ppid));
    assert.equal(parents.size, 1, 'every build runs under the same forwarding parent - no chain');
    for (const s of seen) {
      assert.deepEqual(s.argv, ['--check-admission', 'x y'], 'argv must reach the new build unshifted');
      assert.equal(s.forwarded, true, 'each build knows it has a forwarding parent to hand back to');
    }
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test('the forwarding parent forwards SIGTERM and dies by the same signal', async () => {
  const { dir, child, env, runs } = setup('wait');
  try {
    const parent = spawn(process.execPath, ['-e', parentSrc, child], { env, stdio: 'ignore' });
    const deadline = Date.now() + 15000;
    while (!fs.existsSync(env.READY)) {
      assert.ok(Date.now() < deadline, 'child never became ready');
      await new Promise(r => setTimeout(r, 20));
    }
    const done = new Promise(resolve => parent.on('exit', (code, signal) => resolve({ code, signal })));
    parent.kill('SIGTERM');
    const { code, signal } = await done;
    assert.equal(signal, 'SIGTERM', `parent exited with code ${code} instead of the child's signal`);
    assert.ok(runs().some(s => s.signal === 'SIGTERM'), 'the child received the forwarded SIGTERM');
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test('only a live parent named by the marker counts as a forwarding parent', () => {
  assert.equal(hasForwardingParent({ [RELAY_REEXEC_PARENT_ENV]: '4242' }, 4242), true);
  // A pre-fix build set HIVE_RELAY_AUTO_UPDATE_REEXEC and exited: that is no parent to hand back to.
  assert.equal(hasForwardingParent({ HIVE_RELAY_AUTO_UPDATE_REEXEC: '1' }, 4242), false);
  // The parent died and we were reparented.
  assert.equal(hasForwardingParent({ [RELAY_REEXEC_PARENT_ENV]: '4242' }, 1), false);
  assert.notEqual(RELAY_REEXEC_EXIT_CODE, 0);
});
