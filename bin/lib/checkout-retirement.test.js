'use strict';

// Tests for the checkout-retirement rule itself
// (bin/lib/checkout-retirement.js, hivecommons/hive#29083 step 3), beside the
// module they test. The relay and task-pod suites pin each caller's wiring —
// the flags, the keep sets, which checkout goes on a real task exit; these pin
// the RULE's own answers and the removal's edge paths directly, with a stubbed
// git for the reads and a real tree for the removal:
//
//   1. does checkoutHoldsNothingUnpushed answer true only when every check of
//      the rule passes, and false for each refusal — including the two the
//      plain status reads cannot see (#29118 review: a gitlink standing for an
//      embedded repository, a skip-worktree or assume-unchanged mark hiding a
//      tracked file's edits)?
//   2. does it fail closed when git itself fails?
//   3. does removeCheckoutTree finish — not "keep" — a checkout a task took
//      back after a partial removal (#29118 review), and log a tree it cannot
//      remove instead of failing the exit?

const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { test } = require('node:test');

const { checkoutHoldsNothingUnpushed, removeCheckoutTree } = require('./checkout-retirement.js');

// gitFor builds the rule's runGit stub: every read answers a clean, fully
// pushed, single-worktree checkout unless a case overrides one read (the
// refusal under test) — keyed by the full argv so a stub cannot accidentally
// answer a read it was not written for.
function gitFor(over = {}) {
  return (dir, args) => {
    const reply = over[args.join(' ')];
    if (reply instanceof Error) return Promise.reject(reply);
    if (reply !== undefined) return Promise.resolve(reply);
    if (args[0] === 'rev-list') return Promise.resolve('0');
    if (args[0] === 'worktree') return Promise.resolve(`worktree ${dir}\n`);
    return Promise.resolve('');
  };
}

// A checkout directory with the shape the rule's on-disk checks require:
// a real directory holding a `.git` directory and nothing inside it.
function tmpCheckout(prefix) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), prefix));
  fs.mkdirSync(path.join(dir, '.git'));
  return dir;
}

test('the rule answers true only when every check passes', async () => {
  const dir = tmpCheckout('checkout-retirement-clean-');
  try {
    assert.equal(await checkoutHoldsNothingUnpushed(dir, gitFor()), true,
      'a clean, fully pushed, single-worktree checkout must qualify');
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test('the rule refuses each way a checkout can hold unpushed work', async () => {
  // The refusals the git reads can see: a dirty tree, an ignored file, a
  // stash, a commit no remote has, a linked worktree — and the two the plain
  // status reads cannot (#29118 review): a gitlink standing for an embedded
  // repository, and a tracked file the index hides (skip-worktree tagged S,
  // assume-unchanged tagged lowercase).
  const cases = [
    ['a dirty tree', { 'status --porcelain --untracked-files=all': ' M file.txt\n' }],
    // The ignored read must carry --untracked-files=all itself: without the
    // flag, a `status.showUntrackedFiles=no` in the checkout's config (or the
    // operator's ~/.gitconfig, which travels with HOME) silences the listing —
    // the config-triggered fail-open of the #29118 review. The stub keys on
    // the FULL argv, so a rule that drops the flag answers the default ('')
    // and the checkout goes: this case pins the flag's presence.
    ['an ignored file', { 'status --porcelain --ignored --untracked-files=all': '!! build/\n' }],
    ['a gitlink (an embedded repository)', { 'ls-files -s': '160000 4567890123456789012345678901234567890123 0\tvendored\n' }],
    ['a skip-worktree file', { 'ls-files -v': 'S tracked.txt\n' }],
    ['an assume-unchanged file', { 'ls-files -v': 'h tracked.txt\n' }],
    ['a stash', { 'stash list': 'stash@{0}: hive leftover t-1 (foo/bar#7, revoke)\n' }],
    ['an unpushed commit', { 'rev-list --all --not --remotes --count': '1' }],
    ['a linked worktree', { 'worktree list --porcelain': 'worktree /ws/owner/repo\nworktree /ws/owner/repo-wt\n' }],
  ];
  for (const [name, over] of cases) {
    const dir = tmpCheckout('checkout-retirement-refuse-');
    try {
      assert.equal(await checkoutHoldsNothingUnpushed(dir, gitFor(over)), false,
        `[${name}] the checkout must be kept`);
    } finally {
      fs.rmSync(dir, { recursive: true, force: true });
    }
  }
});

test('the rule refuses a checkout that is not a full repository on disk', async () => {
  // `.git` a FILE is a linked worktree of a repository elsewhere; a
  // `.git/modules` directory is an initialized submodule — a repository of
  // its own whose unpushed work the git reads cannot see.
  for (const [name, shape] of [
    ['a .git file', dir => {
      // tmpCheckout made `.git` a directory; rmSync without recursive refuses
      // a directory outright (EISDIR), so the empty directory goes first.
      fs.rmSync(path.join(dir, '.git'), { recursive: true, force: true });
      fs.writeFileSync(path.join(dir, '.git'), 'gitdir: ../elsewhere\n');
    }],
    ['initialized submodules', dir => fs.mkdirSync(path.join(dir, '.git', 'modules', 'sub'), { recursive: true })],
  ]) {
    const dir = tmpCheckout('checkout-retirement-shape-');
    try {
      shape(dir);
      assert.equal(await checkoutHoldsNothingUnpushed(dir, gitFor()), false,
        `[${name}] the checkout must be kept`);
    } finally {
      fs.rmSync(dir, { recursive: true, force: true });
    }
  }
});

test('the rule fails closed when git fails', async () => {
  const dir = tmpCheckout('checkout-retirement-gitfail-');
  const errors = [];
  try {
    assert.equal(await checkoutHoldsNothingUnpushed(
      dir,
      gitFor({ 'ls-files -v': new Error('fatal: Unable to create index.lock: File exists') }),
      e => errors.push(e),
    ), false, 'a held index lock must keep the checkout');
    assert.equal(errors.length, 1, 'the failure must be logged once with its consequence');
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

// A read-only tree a non-root user cannot delete from is what makes the first
// rmSync throw partway; root bypasses the permission bits, and Windows chmod
// is not the same mechanism, so those environments cannot drive the path.
const cannotMakeReadOnly = process.platform === 'win32' ||
  (typeof process.geteuid === 'function' && process.geteuid() === 0);

test('a checkout a task took back after a partial removal is finished, not kept half-deleted', { skip: cannotMakeReadOnly && 'needs a non-root user' }, async () => {
  // #29118 review: the first rmSync of a read-only tree fails partway
  // through, and the chmod retry yields to the event loop — the window a
  // task takes the checkout back in. "Kept" there would hand the claiming
  // task a gutted checkout its git cannot repair, so the removal finishes:
  // the rule already proved the tree held nothing unpushed, and the claimer
  // re-clones it.
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'checkout-retirement-partial-'));
  const logs = [];
  try {
    fs.mkdirSync(path.join(dir, '.git', 'objects'), { recursive: true });
    fs.writeFileSync(path.join(dir, '.git', 'HEAD'), 'ref: refs/heads/main\n');
    fs.writeFileSync(path.join(dir, 'tracked.txt'), 'work\n');
    fs.mkdirSync(path.join(dir, 'ro'));
    fs.writeFileSync(path.join(dir, 'ro', 'inside.txt'), 'read-only\n');
    fs.chmodSync(path.join(dir, 'ro'), 0o555);
    let takenBack = false;
    const chmod = (d) => {
      // What the callers' chmod -R u+rwX does, plus the event-loop yield the
      // take-back needs: the await on this promise is the window.
      fs.chmodSync(path.join(d, 'ro'), 0o755);
      takenBack = true;
      return Promise.resolve();
    };
    await removeCheckoutTree(dir, 'owner/repo', 'a task exit', () => takenBack,
      { chmod, log: l => logs.push(l), error: () => {} });
    assert.ok(takenBack, 'precondition: the first removal must have failed and reached the chmod retry');
    assert.ok(!fs.existsSync(dir), 'a half-deleted checkout must be finished, not left gutted for the task that took it back');
    assert.ok(logs.some(l => /took it back/.test(l) && /part-gone/.test(l)),
      `the log must say the take-back and why the removal finished anyway; got ${JSON.stringify(logs)}`);
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test('a checkout that cannot be removed is logged and kept, never thrown', { skip: cannotMakeReadOnly && 'needs a non-root user' }, async () => {
  // The read-only tree makes the first rmSync fail; a chmod that cannot clear
  // it (a mount option, a different owner's file) is the dead end: the
  // leftover is logged, the task exit it runs on never fails.
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'checkout-retirement-undeletable-'));
  const logs = [];
  const errors = [];
  try {
    fs.mkdirSync(path.join(dir, '.git'));
    fs.mkdirSync(path.join(dir, 'ro'));
    fs.writeFileSync(path.join(dir, 'ro', 'inside.txt'), 'read-only\n');
    fs.chmodSync(path.join(dir, 'ro'), 0o555);
    await removeCheckoutTree(dir, 'owner/repo', 'a task exit', () => false,
      { chmod: () => Promise.reject(new Error('Operation not permitted')), log: l => logs.push(l), error: e => errors.push(e) });
    assert.ok(fs.existsSync(dir), 'an undeletable checkout stays on disk');
    assert.ok(errors.some(e => /Could not remove the owner\/repo checkout/.test(e)),
      `the failure must be logged, not thrown; got ${JSON.stringify(errors)}`);
  } finally {
    // The fixture's read-only directory survived the removal on purpose, and
    // rmSync cannot unlink from it until the bits go back — without this the
    // cleanup itself throws EACCES out of the test.
    try { fs.chmodSync(path.join(dir, 'ro'), 0o755); } catch { /* already gone */ }
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test('a plain writable checkout is removed and the log says why', async () => {
  const dir = tmpCheckout('checkout-retirement-plain-');
  const logs = [];
  try {
    fs.writeFileSync(path.join(dir, 'tracked.txt'), 'work\n');
    await removeCheckoutTree(dir, 'owner/repo', 'a task exit', () => false,
      { chmod: () => Promise.resolve(), log: l => logs.push(l), error: () => {} });
    assert.ok(!fs.existsSync(dir), 'the checkout must be removed');
    assert.ok(logs.some(l => /Removed the owner\/repo checkout/.test(l) && /re-clones/.test(l)),
      `the log must name what was removed and what a later task pays; got ${JSON.stringify(logs)}`);
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});
