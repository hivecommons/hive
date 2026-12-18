'use strict';

// hivecommons/hive#24860: hive's test suite must not run inside an agent or
// relay pane. Require this first in a test file that runs scripts or tmux.
// It refuses at once inside a pane (override: HIVE_ALLOW_LOCAL_GO_TEST=1) and
// otherwise points any real tmux call at a private server.

const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');

const ALLOW_ENV = 'HIVE_ALLOW_LOCAL_GO_TEST';
const PANE_MARKERS = ['HIVE_AGENT_SESSION', 'HIVE_AGENT_ID', 'HIVE_AGENT'];

// refusal returns the refusal message for env, or '' when the run may proceed.
function refusal(env) {
  if (env[ALLOW_ENV] === '1') return '';
  let marker = PANE_MARKERS.find((name) => env[name]);
  if (!marker && env.HIVE_CONTRIBUTOR_MODE === 'true') marker = 'HIVE_CONTRIBUTOR_MODE';
  if (!marker) return '';
  return `hive's test suite must not run inside a relay pane: CI runs it (see CLAUDE.md, "Never run this repository's test suite from inside an agent pane"). ` +
    `Detected ${marker}. Commit, push and read \`gh pr checks\`. Humans can set ${ALLOW_ENV}=1 to override (hivecommons/hive#24860).`;
}

function guard(env = process.env) {
  const message = refusal(env);
  if (message) {
    process.stderr.write(`${message}\n`);
    process.exit(2);
  }
  delete env.TMUX;
  delete env.TMUX_PANE;
  env.TMUX_TMPDIR = fs.mkdtempSync(path.join(os.tmpdir(), 'ht-'));
}

module.exports = { refusal, guard };
guard();
