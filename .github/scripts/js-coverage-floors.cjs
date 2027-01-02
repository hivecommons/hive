'use strict';
// Coverage floors for the node:test suites (#28074), the JavaScript half of
// the Go per-package gate in v2-tests.yml.
//
//   node .github/scripts/js-coverage-floors.cjs <suite>=<log> [<suite>=<log> ...]
//
// Each log is the teed output of `node --test --experimental-test-coverage`.
// The coverage table goes to the step summary, and the run exits 1 when a
// number is below its floor. It fails closed: a missing log, a log without
// exactly one complete coverage table, or a floored file that is not in the
// table is a failure, never a pass.
//
// FLOORS IS THE ONLY COPY. v2-ci.yml, dashboard-lint.yml and the generated
// integration-*.yml lanes all run this script, so there is nothing to keep in
// sync by hand. After editing a step in v2-ci.yml, regenerate the integration
// lanes with .github/scripts/generate-integration-ci.py.

const fs = require('node:fs');

const ALL = 'all files';

// A ratchet, not a target: each floor is what CI measured on v6 on 2026-12-29
// (in the comment, line/branch) less about three points of headroom. Raise a
// floor when coverage rises; lower one only with the reason in the PR.
//
// ALL averages in the test files themselves, so it cannot be the only floor:
// src/proxy reads 86% while server.js alone is at 46%. Source files therefore
// carry their own floors.
const DASHBOARD_HELPERS = {
  [ALL]: { line: 96, branch: 90 }, // 99.25 / 93.20
  'src/pkg/askai/web/ask-panel.js': { line: 87, branch: 75 }, // 90.12 / 78.68
  'src/pkg/dashboard/linuxwidget/assets/shared/hive-widget-core.js': { line: 95, branch: 82 }, // 98.69 / 85.34
};
const FLOORS = {
  proxy: {
    title: 'Proxy (src/proxy)',
    floors: {
      [ALL]: { line: 83, branch: 82 }, // 86.44 / 85.92
      'server.js': { line: 43, branch: 31 }, // 45.73 / 34.29
      'output_log.js': { line: 96, branch: 84 }, // 99.06 / 87.06
      'request_log.js': { line: 95, branch: 83 }, // 98.80 / 86.36
      // The session, cookie and credential code these suites cover all lives
      // in server.js, so a deleted suite could hide inside its number. A floor
      // on the suite file itself fails when the suite is gone or stops
      // executing its own body.
      'session_cookie_v2.test.js': { line: 94 }, // 97.66
      'session_cookie_v3.test.js': { line: 92 }, // 95.39
      'session_pubkey_rotation.test.js': { line: 95 }, // 98.34
      'csp_token_injection.test.js': { line: 93 }, // 96.64
      'terminal_cookie_verify.test.js': { line: 96 }, // 99.15
      'ttyd_credential_inject.test.js': { line: 95 }, // 98.44
      // Same fail-closed role, for the port-collision guard itself (#29530):
      // the floor asserts the guard stays in the coverage table (renaming or
      // deleting it would otherwise go unnoticed, since the `npm test` chain
      // entry is the only other wiring). Only its collision branch is
      // unreachable on a green run, so the body executes well above this.
      'port_uniqueness.test.js': { line: 80 },
    },
  },
  // The helper and inline steps run the same glob, so they share floors.
  'dashboard-helpers': { title: 'Dashboard helper suites (src/pkg/dashboard)', floors: DASHBOARD_HELPERS },
  'dashboard-inline': { title: 'Dashboard inline JS helpers (src/pkg/dashboard)', floors: DASHBOARD_HELPERS },
  'hivectl-commands': {
    title: 'Commons web page (src/pkg/hivectl/commands)',
    floors: {
      [ALL]: { line: 88, branch: 77 }, // 91.69 / 80.18
      'src/pkg/hivectl/commands/hives_web_tree.js': { line: 80, branch: 65 }, // 83.68 / 68.59
    },
  },
  'dashboard-server': {
    title: 'Dashboard server (dashboard/)',
    floors: {
      // Since #28167 the suites load the real server.js and ../bin/copilot-models.mjs,
      // which the tests reach through a spawned server and so score low here.
      // The floor follows the measured table: 71.86 / 86.45 on 2026-12-29.
      [ALL]: { line: 69, branch: 83 }, // 71.86 / 86.45
      // Its own floor, because ALL is loose enough to hide a drop here.
      'server.js': { line: 26, branch: 54 }, // 29.32 / 57.21
      'build-snapshot.mjs': { line: 95, branch: 69 }, // 98.35 / 72.22
      // No floor for ../bin/copilot-models.mjs: dashboard-lint.yml does not run on
      // bin/ changes, so a drop there would fail the next unrelated PR instead.
    },
  },
};

// extractTable returns the lines between the report markers, without node's
// "# " (tap) or "ℹ " (spec) prefix. It throws unless there is exactly one
// complete report.
function extractTable(log) {
  const tables = [];
  let open = null;
  for (const raw of log.split(/\r?\n/)) {
    const line = raw.replace(/^(?:#|ℹ) /, '');
    if (line === raw) continue;
    if (line === 'start of coverage report') {
      if (open) throw new Error('coverage report starts twice without ending');
      open = [];
    } else if (line === 'end of coverage report') {
      if (!open) throw new Error('coverage report ends without starting');
      tables.push(open);
      open = null;
    } else if (open) {
      open.push(line);
    }
  }
  if (open) throw new Error('coverage report is truncated');
  if (tables.length !== 1) throw new Error(`expected one coverage report, found ${tables.length}`);
  return tables[0];
}

// parseTable maps each file's path to its percentages. Node prints a tree: one
// leading space per directory level, and directories have empty columns.
function parseTable(lines) {
  const files = new Map();
  const dirs = [];
  for (const line of lines) {
    const cols = line.split('|');
    if (cols.length < 4 || cols[1].trim() === 'line %') continue;
    const name = cols[0].trim();
    const depth = cols[0].length - cols[0].trimStart().length;
    dirs.length = Math.min(dirs.length, depth);
    if (cols[1].trim() === '') {
      dirs[depth] = name;
      continue;
    }
    const [pctLine, pctBranch] = [cols[1], cols[2]].map((c) => (c.trim() === '' ? NaN : Number(c)));
    files.set([...dirs, name].join('/'), { line: pctLine, branch: pctBranch });
  }
  return files;
}

// checkFloors returns one message per violated floor.
function checkFloors(files, floors) {
  const failures = [];
  for (const [file, wanted] of Object.entries(floors)) {
    const got = files.get(file);
    if (!got) {
      failures.push(`${file} is not in the coverage table (deleted, renamed or no longer run)`);
      continue;
    }
    for (const [metric, floor] of Object.entries(wanted)) {
      // Negated so that an unreadable number (NaN) fails.
      if (!(got[metric] >= floor)) failures.push(`${file}: ${metric} coverage ${got[metric]}% is below the ${floor}% floor`);
    }
  }
  return failures;
}

// checkSuite scores one log and returns its failures and its summary section.
function checkSuite(suite, logPath) {
  if (!Object.hasOwn(FLOORS, suite)) throw new Error(`unknown suite "${suite}"; known: ${Object.keys(FLOORS).join(', ')}`);
  const { title, floors } = FLOORS[suite];
  let table = [];
  let failures;
  try {
    table = extractTable(fs.readFileSync(logPath, 'utf8'));
    failures = checkFloors(parseTable(table), floors);
  } catch (err) {
    failures = [`no usable coverage table: ${err.message}`];
  }
  const verdict = failures.length ? failures.map((f) => `- ❌ ${f}`) : ['✅ at or above every floor'];
  const summary = [`### ${title}`, '', ...verdict, ''];
  if (table.length) summary.push('```', ...table, '```', '');
  return { title, failures, summary: summary.join('\n') };
}

function main(args) {
  if (args.length === 0) throw new Error('usage: js-coverage-floors.cjs <suite>=<log> [...]');
  let failed = false;
  let summary = '## JavaScript test coverage\n\nFloors: `.github/scripts/js-coverage-floors.cjs`\n\n';
  for (const arg of args) {
    const eq = arg.indexOf('=');
    if (eq < 1) throw new Error(`expected <suite>=<log>, got "${arg}"`);
    const result = checkSuite(arg.slice(0, eq), arg.slice(eq + 1));
    summary += `${result.summary}\n`;
    for (const failure of result.failures) {
      failed = true;
      console.log(`::error title=JavaScript coverage floor::${result.title}: ${failure}`);
    }
    if (result.failures.length === 0) console.log(`ok: ${result.title}`);
  }
  if (process.env.GITHUB_STEP_SUMMARY) fs.appendFileSync(process.env.GITHUB_STEP_SUMMARY, summary);
  return failed ? 1 : 0;
}

if (require.main === module) process.exitCode = main(process.argv.slice(2));

module.exports = { ALL, FLOORS, extractTable, parseTable, checkFloors, checkSuite };
