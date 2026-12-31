// Per-repo role coverage pill (hivecommons/hive#28769).
//
// The repo card must show which roles cover the repository and name the
// setting that restricts a role that does not — the incident behind the
// issue was two repositories no producer ever visited, with nothing on the
// dashboard reporting the difference. The pill is the report: silent on full
// coverage (the absence of a gap pill IS the report), present on a gap, and
// absent on a paused repository only because the paused pill already says
// no agent is handed work there.
//
// Every assertion below fails on a source that collapses the cases: a pill
// that renders on full coverage cries wolf, one that renders on a paused
// repo duplicates the paused pill, and a tooltip that does not name the
// setting is the silent gap the issue opened on.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const SRC = process.env.HIVE_STATIC_SRC || path.join(__dirname, 'static-src/js');
const read = (f) => fs.readFileSync(path.join(SRC, f), 'utf8');

function extract(src, name) {
  const start = src.indexOf('function ' + name + '(');
  assert.ok(start >= 0, 'function ' + name + ' not found');
  let depth = 0;
  for (let i = src.indexOf('{', start); i < src.length; i++) {
    if (src[i] === '{') depth++;
    else if (src[i] === '}') {
      depth--;
      if (depth === 0) return src.slice(start, i + 1);
    }
  }
  throw new Error('unbalanced braces extracting ' + name);
}

function harness() {
  const escaped = [];
  const ctx = vm.createContext({
    esc: (s) => { escaped.push(String(s)); return '«' + String(s) + '»'; },
  });
  const src = read('repos-render.js');
  vm.runInContext(
    extract(src, 'repoCoverageSummary') + '\n' +
      extract(src, 'repoCoverageSettingText') + '\n' +
      extract(src, 'repoCoverageTip') + '\n' +
      extract(src, 'repoCoveragePillHTML') + '\n' +
      'this.fns = { repoCoverageSummary, repoCoverageSettingText, repoCoverageTip, repoCoveragePillHTML };',
    ctx
  );
  return { fns: ctx.fns, escaped };
}

const fullRepo = () => ({
  name: 'repo1',
  roleCoverage: [
    { role: 'quality', covered: true },
    { role: 'reviewer', covered: true },
    { role: 'scanner', covered: true },
  ],
  coverageHeld: [],
});

test('full coverage renders no pill — the absence of the pill is the report', () => {
  const { fns } = harness();
  const sum = fns.repoCoverageSummary(fullRepo());
  assert.equal(sum.total, 3);
  assert.equal(sum.covered, 3);
  assert.equal(sum.missing.length, 0);
  assert.equal(fns.repoCoveragePillHTML(fullRepo()), '');
});

test('a repository with no coverage rows renders no pill', () => {
  const { fns } = harness();
  assert.equal(fns.repoCoveragePillHTML({ name: 'repo1' }), '');
  assert.equal(fns.repoCoveragePillHTML({ name: 'repo1', roleCoverage: [] }), '');
});

test('a gap renders the pill with the covered count out of the total', () => {
  const { fns } = harness();
  const r = fullRepo();
  r.roleCoverage[0] = { role: 'quality', covered: false, setting: 'scope' };
  const html = fns.repoCoveragePillHTML(r);
  assert.match(html, /repo-coverage-pill/);
  assert.match(html, /2\/3/);
  // The tooltip goes through esc, like every pill title in the card.
  assert.ok(html.includes('«'), 'tooltip not escaped: ' + html);
});

test('the tooltip names the role and the setting that restricts it', () => {
  const { fns } = harness();
  const r = fullRepo();
  r.roleCoverage[1] = { role: 'reviewer', covered: false, setting: 'paused' };
  r.roleCoverage[2] = { role: 'scanner', covered: false, setting: 'scope' };
  const tip = fns.repoCoverageTip(fns.repoCoverageSummary(r));
  assert.match(tip, /1 of 3 roles cover/);
  assert.match(tip, /reviewer: paused/);
  assert.match(tip, /scanner: scope/);
  // The setting is explained, not just named.
  assert.match(tip, /holds this repository back entirely/);
  assert.match(tip, /own repo scope excludes/);
});

test('held writes are named as covered-but-held, never as a gap', () => {
  const { fns } = harness();
  const r = fullRepo();
  r.coverageHeld = ['open_prs:off'];
  const sum = fns.repoCoverageSummary(r);
  assert.equal(sum.covered, 3);
  assert.equal(sum.missing.length, 0);
  assert.equal(fns.repoCoveragePillHTML(r), '');
  const tip = fns.repoCoverageTip(sum);
  assert.match(tip, /writes held: open_prs:off/);
  assert.match(tip, /stays covered/);
});

test('a paused repository leaves coverage to the paused pill', () => {
  const { fns } = harness();
  const r = fullRepo();
  r.paused = true;
  r.roleCoverage = r.roleCoverage.map((c) => ({ role: c.role, covered: false, setting: 'paused' }));
  // The summary still reports the rows honestly ...
  const sum = fns.repoCoverageSummary(r);
  assert.equal(sum.covered, 0);
  assert.equal(sum.missing.length, 3);
  assert.match(fns.repoCoverageTip(sum), /paused/);
  // ... but the card does not stack a second pill on the paused one.
  assert.equal(fns.repoCoveragePillHTML(r), '');
});

test('the served shell carries the pill wiring', () => {
  const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');
  assert.ok(html.includes('repo-coverage-pill'), 'pill class missing from the served shell');
  assert.ok(html.includes('repoCoveragePillHTML(r)'), 'repo card does not render the coverage pill');
  assert.ok(html.includes('${coveragePill}'), 'coverage pill not placed in the repo header badges');
});
