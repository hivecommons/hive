'use strict';

// Auto-update re-exec for the contributor relay (#25042).
//
// The launcher (`just contribute-hive <backend> local`, or any wrapper that
// exec'd the relay) `wait`s on the relay's pid in the foreground, and Ctrl-C or
// `just contribute-stop` signal that pid. Node has no execve binding, so the
// re-exec keeps that pid as a forwarding parent: it spawns the new build,
// forwards the launcher's signals to it, and exits with its status.
//
// There is at most one forwarding parent per launcher pid. A relay that
// already runs under one does not spawn a grandchild when it updates again: it
// tears down and exits with RELAY_REEXEC_EXIT_CODE, and the forwarding parent
// spawns the next build in its place. Without that, every update would stack
// another idle node process in front of the relay.

// EX_TEMPFAIL: "try again". A relay never exits with it on any other path.
const RELAY_REEXEC_EXIT_CODE = 75;
// Names the forwarding parent's pid. Unlike HIVE_RELAY_AUTO_UPDATE_REEXEC,
// which pre-#25042 builds also set before detaching, this is only set by a
// parent that stays and respawns on RELAY_REEXEC_EXIT_CODE.
const RELAY_REEXEC_PARENT_ENV = 'HIVE_RELAY_REEXEC_PARENT_PID';

// True when this process runs under a live forwarding parent that will
// respawn it, so an update should exit with RELAY_REEXEC_EXIT_CODE instead of
// spawning a child of its own.
function hasForwardingParent(env = process.env, ppid = process.ppid) {
  const pid = Number(env[RELAY_REEXEC_PARENT_ENV]);
  return Number.isInteger(pid) && pid > 1 && pid === ppid;
}

// Turn this process into the forwarding parent for `args` (the child's argv
// after the node binary, script first). Returns the first child, or throws if
// it cannot be spawned; the caller must have stopped all relay work before
// calling. Signal handlers for SIGTERM/SIGINT are replaced.
function becomeForwardingParent({
  args,
  env = process.env,
  cwd = process.cwd(),
  spawn = require('node:child_process').spawn,
  execPath = process.execPath,
  exit = (code) => process.exit(code),
  log = (msg) => console.error(msg),
}) {
  const childEnv = { ...env, HIVE_RELAY_AUTO_UPDATE_REEXEC: '1', [RELAY_REEXEC_PARENT_ENV]: String(process.pid) };
  let child = null;
  const start = () => {
    child = spawn(execPath, args, { stdio: 'inherit', env: childEnv, cwd });
    child.on('error', (err) => {
      log(`Auto-update: re-exec child failed: ${err.message}`);
      exit(1);
    });
    child.on('exit', (code, signal) => {
      if (signal) {
        // Die by the same signal, so the launcher sees a signal death rather
        // than a clean exit it would misread as the relay stopping on purpose.
        process.removeAllListeners(signal);
        process.kill(process.pid, signal);
        return;
      }
      if (code === RELAY_REEXEC_EXIT_CODE) {
        log(`Auto-update: relay (pid ${child.pid}) updated; starting the new build under pid ${process.pid}`);
        start();
        return;
      }
      exit(code ?? 0);
    });
    return child;
  };
  const first = start();
  process.removeAllListeners('SIGTERM');
  process.removeAllListeners('SIGINT');
  const forward = (signal) => { try { child.kill(signal); } catch (_) {} };
  process.on('SIGTERM', () => forward('SIGTERM'));
  process.on('SIGINT', () => forward('SIGINT'));
  return first;
}

module.exports = {
  RELAY_REEXEC_EXIT_CODE,
  RELAY_REEXEC_PARENT_ENV,
  hasForwardingParent,
  becomeForwardingParent,
};
