'use strict';
const { test } = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { spawnSync } = require('node:child_process');
const { ALL, FLOORS, extractTable, parseTable, checkFloors, checkSuite } = require('./js-coverage-floors.cjs');

const SCRIPT = path.join(__dirname, 'js-coverage-floors.cjs');
const ROOT = path.join(__dirname, '..', '..');

// Rows copied from the Commons web page step of v2 CI run 52534269419,
// including a TAP line with a "|" that is not part of the table.
const HIVECTL_LOG = `TAP version 13
# Subtest: titles split on | into page and section
ok 1 - titles split on | into page and section
# start of coverage report
# -----------------------------------------------------------------
# file                       | line % | branch % | funcs % | uncovered lines
# -----------------------------------------------------------------
# src                        |        |          |         | 
#  pkg                       |        |          |         | 
#   hivectl                  |        |          |         | 
#    commands                |        |          |         | 
#     hives_web_tree.js      |  83.68 |    68.59 |   58.33 | 54-56 69
# -----------------------------------------------------------------
# all files                  |  91.69 |    80.18 |   78.31 | 
# -----------------------------------------------------------------
# end of coverage report
`;

function withLog(t, body) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'js-floors-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  const file = path.join(dir, 'suite.log');
  if (body !== null) fs.writeFileSync(file, body);
  return file;
}

function run(args, env = {}) {
  return spawnSync(process.execPath, [SCRIPT, ...args], { encoding: 'utf8', env: { ...process.env, GITHUB_STEP_SUMMARY: '', ...env } });
}

test('parses files by full path, with either reporter prefix', () => {
  for (const log of [HIVECTL_LOG, HIVECTL_LOG.replace(/^# /gm, 'ℹ ')]) {
    const files = parseTable(extractTable(log));
    assert.deepEqual([...files.keys()], ['src/pkg/hivectl/commands/hives_web_tree.js', ALL]);
    assert.deepEqual(files.get('src/pkg/hivectl/commands/hives_web_tree.js'), { line: 83.68, branch: 68.59 });
  }
});

test('leaving a directory drops it from later paths', () => {
  const files = parseTable([
    '..                  |        |          |         | ',
    ' bin                |        |          |         | ',
    '  copilot-models.mjs |  64.34 |    82.50 |   28.57 | 119-122',
    'build-snapshot.mjs  |  98.35 |    72.22 |   80.00 | 112-114',
  ]);
  assert.deepEqual([...files.keys()], ['../bin/copilot-models.mjs', 'build-snapshot.mjs']);
});

test('a number equal to its floor passes and one below it fails', () => {
  const files = new Map([['a.js', { line: 80, branch: 59.99 }]]);
  assert.deepEqual(checkFloors(files, { 'a.js': { line: 80 } }), []);
  assert.deepEqual(checkFloors(files, { 'a.js': { line: 80, branch: 60 } }), ['a.js: branch coverage 59.99% is below the 60% floor']);
});

test('a floored file missing from the table fails, and so does an unreadable number', () => {
  assert.match(checkFloors(new Map(), { 'gone.js': { line: 1 } })[0], /gone\.js is not in the coverage table/);
  assert.equal(checkFloors(new Map([['a.js', { line: NaN }]]), { 'a.js': { line: 0 } }).length, 1);
});

test('fails closed without exactly one complete report', (t) => {
  const cases = {
    'missing log': null,
    'empty log': '',
    'no report': 'TAP version 13\n# tests 16\n# fail 0\n',
    'truncated report': HIVECTL_LOG.replace('# end of coverage report\n', ''),
    'two reports': HIVECTL_LOG + HIVECTL_LOG,
    'report with no rows': '# start of coverage report\n# end of coverage report\n',
  };
  for (const [name, body] of Object.entries(cases)) {
    assert.notEqual(checkSuite('hivectl-commands', withLog(t, body)).failures.length, 0, name);
  }
});

test('exit status: 0 at the floors, 1 below them, non-zero on bad usage', (t) => {
  const summary = withLog(t, '');
  const good = run([`hivectl-commands=${withLog(t, HIVECTL_LOG)}`], { GITHUB_STEP_SUMMARY: summary });
  assert.equal(good.status, 0, good.stdout + good.stderr);
  assert.match(fs.readFileSync(summary, 'utf8'), /hives_web_tree\.js .*83\.68/);

  const low = run([`hivectl-commands=${withLog(t, HIVECTL_LOG.replace('83.68', '12.00'))}`]);
  assert.equal(low.status, 1);
  assert.match(low.stdout, /::error .*hives_web_tree\.js: line coverage 12% is below the 80% floor/);

  for (const args of [[], ['nonsense'], ['no-such-suite=x.log']]) assert.notEqual(run(args).status, 0, JSON.stringify(args));
});

test('every suite has a total floor and is scored by a workflow', () => {
  const dir = path.join(ROOT, '.github', 'workflows');
  const workflows = ['v2-ci.yml', 'dashboard-lint.yml'].map((f) => fs.readFileSync(path.join(dir, f), 'utf8')).join('\n');
  for (const [suite, { floors }] of Object.entries(FLOORS)) {
    assert.ok(floors[ALL], `${suite} has no "${ALL}" floor`);
    assert.ok(workflows.includes(`${suite}="$GITHUB_WORKSPACE/js-coverage-${suite}.log"`), `no workflow scores ${suite}`);
  }
});
