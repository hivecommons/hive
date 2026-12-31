#!/usr/bin/env node
// checkout-retirement.js - the rule for which workspace checkouts may be
// deleted after a task exit (hivecommons/hive#29083, step 3), shared by the
// two processes that own checkouts:
//
//   - the relay itself (bin/contributor-relay.js), whose workspace holds one
//     persistent checkout per repository it ever worked;
//   - the task-pod runner of the brokered deployment (bin/clanker-relay-task.js),
//     which owns EVERY checkout in the remote-task split (#26330): the relay
//     container there spawns no CLI and never clones, so the retirement must
//     run where the checkouts live (#29118 review), after the pod's own
//     leftovers stash.
//
// A relay works every task on a repo out of ONE persistent checkout under
// $HIVE_WORKSPACE_DIR and nothing ever deletes one, so a scanner that serves
// many repositories fills the disk with one checkout per repo forever — the
// same growth that evicted the review fleet. The setting that opts in
// (HIVE_RELAY_RETIRE_CHECKOUTS=1, read by each caller) stays off by default:
// a human's relay workspace is theirs.
//
// The rule for what is safe to delete — the checkout's own, because the
// workspace can hold work that is not pushed yet: a checkout under the
// caller's workspace root is removed only when it holds NOTHING that is not
// on a remote already:
//
//   - exactly <workspace>/<owner>/<name>, both segments repo-shaped, a real
//     directory, not a symlink; hidden top-level entries (parked-task slots,
//     fix worktrees) are never entered;
//   - a full repository: `.git` is a directory (a `.git` FILE is a linked
//     worktree of a repository elsewhere), and it has no initialized
//     submodules (.git/modules) — those are repositories of their own whose
//     unpushed work the checks below cannot see;
//   - no gitlink in the index (`git ls-files -s`): a nested repository added
//     with a plain `git add` keeps its own <dir>/.git, which the .git/modules
//     probe above cannot see and rev-list does not recurse into, so its
//     unpushed commits would go with the tree (#29118 review) — any gitlink
//     keeps the checkout, embedded repository or uninitialized submodule
//     alike, because telling them apart needs the network;
//   - a clean tree (`git status --porcelain --untracked-files=all` empty) and
//     no ignored file (`git status --porcelain --ignored
//     --untracked-files=all` empty) — an ignored file is invisible to the
//     first read and is on no remote: build state or local config, the
//     checkout that has any keeps it, or "byte-for-byte re-creatable from the
//     remotes" below would not be true. The ignored read forces
//     `--untracked-files=all` on pain of a config-triggered fail-open
//     (#29118 review): `git status` honors `status.showUntrackedFiles`, set
//     in the checkout's own `.git/config` or inherited from the operator's
//     `~/.gitconfig` through HOME, and `=no` makes the read print nothing
//     while ignored files exist — the command line outranks both config
//     files, so the flag restores their visibility;
//   - no file the index itself hides from those reads (`git ls-files -v`): a
//     tracked file marked skip-worktree or assume-unchanged and then edited
//     is invisible to both status reads AND to the exit-time leftovers stash,
//     so it can hold edits no remote has while every other check passes
//     (#29118 review);
//   - no stash — preserveTaskLeftovers puts uncommitted work THERE, and a
//     stash is by definition work nobody pushed;
//   - no commit on any local ref that no remote-tracking ref contains
//     (`git rev-list --all --not --remotes` empty; a repository with no
//     remotes at all therefore never qualifies — fail closed). Ref-reachable
//     work is the claim: a commit no ref reaches any more — orphaned by a
//     `reset --hard` or an amend, held only by the reflog — is beneath this
//     rule's notice, exactly as it is beneath git's own gc, which prunes it
//     on the same terms (#29118 review);
//   - no linked worktree (`git worktree list` shows only the main one): a
//     worktree has its own tree, and its uncommitted files are invisible to
//     the status check above;
//   - not in the caller's keep set — the leaving task's checkout, the current
//     task's, a parked task's, a live parallel fix session's, a fix
//     preempting the primary's, or the run a task pod just claimed (keyed on
//     the repository that run's task WORKS — a #28829 fix-repo task's fix
//     repository, which the remote bundle carries as work_repo, not the
//     issue's): the persistent checkout the next task on the same repo is
//     told to reuse survives its own task's exit.
//
// Everything else stays. A checkout that fails any check is kept, and so is
// one whose git call fails (a held index lock, a missing binary): the sweep
// is best-effort and fail-closed, like preserveTaskLeftovers. What it removes
// is byte-for-byte re-creatable from the remotes, so a later task on the repo
// pays a re-clone and nothing else.
//
// The sweep is ASYNC: its git reads (up to seven per checkout) and the chmod
// of a read-only tree can run for minutes on a workspace of hundreds of
// checkouts, and a synchronous sweep would hold the caller's event loop for
// all of it — no heartbeat answers, no pause/drain/stop, and the task's
// terminal report held back minutes after the task ended, the same stall a
// review clone caused before gitAsync (hivecommons/hive#28572). The price of
// answering while it runs is that new work can arrive mid-sweep, so the keep
// set is supplied as a FUNCTION and rebuilt immediately before each removal,
// in the same synchronous step as the removal itself: a checkout a task took
// back while the sweep's git reads were in flight is spared however long
// they took. Sweeps serialize on a tail, so one exit's sweep sees an earlier
// one's decisions instead of racing it.
//
// The caller supplies everything platform-specific: how to run one git read
// (runGit(dir, args) -> Promise of stdout; the relay strips its relay-only
// secrets, #25110, the task pod has none to strip), how to chmod a read-only
// tree clear (chmod(dir) -> Promise), and the log/error sinks.
'use strict';

const fs = require('fs');
const path = require('path');

// The shape a swept checkout's two segments have ('owner/name'); anything
// else — an empty segment, a bare name, a segment that could climb out of
// the workspace — is never swept.
const CHECKOUT_REPO_SHAPE = /^[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+$/;

// checkoutHoldsNothingUnpushed is the safety half of the retirement: true
// only when every check in the rule above passes. Any doubt — a git that
// fails, a shape that is not exactly a full checkout — answers false.
async function checkoutHoldsNothingUnpushed(dir, runGit, error = console.error) {
  try {
    const gitDir = fs.statSync(path.join(dir, '.git'), { throwIfNoEntry: false });
    if (!gitDir || !gitDir.isDirectory()) return false;
    // Submodules are repositories of their own; their state is not visible to
    // the checks below, so a checkout that has any is kept.
    if (fs.statSync(path.join(dir, '.git', 'modules'), { throwIfNoEntry: false })) return false;
  } catch (_) {
    return false;
  }
  try {
    if ((await runGit(dir, ['status', '--porcelain', '--untracked-files=all'])).trim() !== '') return false;
    // --untracked-files=all is forced here too, not just on the read above:
    // `git status` honors `status.showUntrackedFiles` from the checkout's own
    // .git/config or the operator's ~/.gitconfig (HOME travels with the
    // agent's environment), and `=no` silences the ignored listing — the
    // exact fail-open the forced flag closes (#29118 review).
    if ((await runGit(dir, ['status', '--porcelain', '--ignored', '--untracked-files=all'])).trim() !== '') return false;
    // A gitlink is a repository pointer the two reads above and rev-list
    // below cannot see into: an embedded repository (its own <dir>/.git, no
    // .git/modules) and an uninitialized submodule look the same from the
    // index, so any gitlink keeps the checkout.
    const indexEntries = await runGit(dir, ['ls-files', '-s']);
    if (indexEntries.split('\n').some(line => line.startsWith('160000 '))) return false;
    // skip-worktree (tagged S) and assume-unchanged (tagged lowercase) hide a
    // tracked file's edits from both status reads and from the exit-time
    // leftovers stash, so a checkout using either keeps its edits — and itself.
    const indexMarks = await runGit(dir, ['ls-files', '-v']);
    if (indexMarks.split('\n').some(line => line.startsWith('S') || /^[a-z]/.test(line))) return false;
    if ((await runGit(dir, ['stash', 'list'])).trim() !== '') return false;
    if ((await runGit(dir, ['rev-list', '--all', '--not', '--remotes', '--count'])).trim() !== '0') return false;
    const worktrees = (await runGit(dir, ['worktree', 'list', '--porcelain']))
      .split('\n').filter(line => line.startsWith('worktree '));
    if (worktrees.length !== 1) return false;
    return true;
  } catch (e) {
    // Fail closed: a held index lock or a broken repository keeps the checkout.
    error(`Could not prove ${dir} holds nothing unpushed: ${e.message} — keeping it`);
    return false;
  }
}

// removeCheckoutTree removes a retired checkout, tolerating the read-only
// directories a Go module cache or an agent's chmod can leave behind. A
// leftover is logged and never fatal. `claimed` is checked again after the
// chmod, which yields to the event loop — but by then a failed first removal
// has usually already deleted part of the tree, and "kept" would hand the
// claiming task a gutted checkout its git cannot repair, so a checkout a
// task took back mid-clearing is finished instead: the rule proved it held
// nothing unpushed, so the claimer re-clones it and loses nothing (#29118
// review).
async function removeCheckoutTree(dir, label, reason, claimed, { chmod, log = console.log, error = console.error }) {
  const remove = () => fs.rmSync(dir, { recursive: true, force: true });
  try {
    remove();
  } catch (_) {
    try {
      await chmod(dir);
      if (claimed()) {
        remove();
        log(`Removed the ${label} checkout at ${dir} after ${reason}: a task took it back while its read-only tree was being cleared, but the tree was already part-gone — it held nothing that was not pushed, so the task re-clones it.`);
        return;
      }
      remove();
    } catch (e2) {
      error(`Could not remove the ${label} checkout at ${dir}: ${e2.message}`);
      return;
    }
  }
  log(`Removed the ${label} checkout at ${dir} after ${reason}: it held nothing that was not pushed (clean tree, no ignored or index-hidden file, no stash, every commit on a remote) — a later task on ${label} re-clones it.`);
}

// createCheckoutRetirement wires the rule to one process's workspace. `root`
// is the workspace directory the checkouts live under; `inUse` is passed per
// sweep (the relay's keep set depends on the exiting task). The returned
// `sweep` never throws — a sweep that raised sees its failure logged by
// sweepOnce itself — and `done` resolves once every sweep so far has
// settled, which is what a test awaits before asserting on the disk.
function createCheckoutRetirement({ root, runGit, chmod, log = console.log, error = console.error }) {
  let sweepTail = Promise.resolve();

  async function sweepOnce(reason, inUse) {
    try {
      let owners;
      try {
        owners = fs.readdirSync(root, { withFileTypes: true });
      } catch (_) {
        return; // No workspace yet, or unreadable: nothing to retire.
      }
      for (const ownerEntry of owners) {
        const owner = ownerEntry.name;
        if (owner.startsWith('.')) continue;
        if (!ownerEntry.isDirectory() || ownerEntry.isSymbolicLink()) continue;
        let repos;
        try {
          repos = fs.readdirSync(path.join(root, owner), { withFileTypes: true });
        } catch (_) {
          continue;
        }
        for (const repoEntry of repos) {
          const repo = repoEntry.name;
          if (repo.startsWith('.')) continue;
          if (!repoEntry.isDirectory() || repoEntry.isSymbolicLink()) continue;
          if (!CHECKOUT_REPO_SHAPE.test(`${owner}/${repo}`)) continue;
          const dir = path.join(root, owner, repo);
          if (inUse().has(dir)) continue;
          if (!(await checkoutHoldsNothingUnpushed(dir, runGit, error))) continue;
          // The git reads above ran while the caller kept answering, so a task
          // may have taken this checkout back in between: the keep set is
          // rebuilt here, in the same synchronous step as the removal.
          if (inUse().has(dir)) continue;
          await removeCheckoutTree(dir, `${owner}/${repo}`, reason, () => inUse().has(dir), { chmod, log, error });
        }
      }
    } catch (e) {
      error(`Checkout retirement failed: ${e.message} — nothing else removed`);
    }
  }

  function sweep(reason, inUse) {
    const run = sweepTail.then(() => sweepOnce(reason, inUse));
    // The tail itself never rejects: sweepOnce catches its own failures, so
    // one bad sweep cannot wedge every later one behind it.
    sweepTail = run.then(() => {}, () => {});
    return run;
  }

  return { sweep, done: () => sweepTail };
}

module.exports = { checkoutHoldsNothingUnpushed, removeCheckoutTree, createCheckoutRetirement, CHECKOUT_REPO_SHAPE };
