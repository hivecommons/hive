// Hive activity monitor Repo filter counts (hivecommons/hive): each option
// carries the rows it would draw under the OTHER filters in force, so a
// project's number moves with the kind tabs, search, chips and age, holds
// still when the Repo filter itself changes, and a repository with nothing
// matching still lists at (0). The functions are lifted straight out of
// index.html so this runs against the shipped source.
// Run: node --test src/pkg/dashboard/*.test.js
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');
const constLine = name => {
  const m = html.match(new RegExp('^\\s*const ' + name + ' = .*$', 'm'));
  assert.ok(m, name + ' not found');
  return m[0];
};
const fnSrc = name => {
  const start = html.indexOf('function ' + name + '(');
  assert.ok(start >= 0, name + ' not found');
  let depth = 0;
  for (let i = html.indexOf('{', start); i < html.length; i++) {
    if (html[i] === '{') depth++;
    else if (html[i] === '}' && --depth === 0) return html.slice(start, i + 1);
  }
  throw new Error('unbalanced ' + name);
};
const src = [
  constLine('STAGE_TRACKER_PAGE_SIZES'), constLine('STAGE_TRACKER_DEFAULT_PAGE_SIZE'),
  constLine('STAGE_TRACKER_MS_PER_HOUR'), constLine('STAGE_TRACKER_AGE_MS'), constLine('STAGE_TRACKER_SORTS'), constLine('STAGE_TRACKER_ACTED_FILTERS'),
  fnSrc('stageTrackerDefaultFilter'), fnSrc('stageTrackerNormalizeFilter'), fnSrc('stageTrackerAgeMs'), fnSrc('stageTrackerMatches'),
  fnSrc('stageTrackerIsReviewNote'), fnSrc('stageTrackerIsStandingMeta'), fnSrc('stageTrackerRowSet'), fnSrc('stageTrackerVisible'),
  fnSrc('stageTrackerRepoCounts'), fnSrc('stageTrackerRepoOptionsHtml'),
].join('\n');
// The lifted functions are pure and reach for the monitor's other globals
// only inside filter branches this test never enters, so the harness supplies
// the one global they read on the default path and its own esc().
const api = new Function(
  'function esc(s) { return String(s).replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;"); }\n' +
  src + '\nvar _stageTrackerFilter = stageTrackerDefaultFilter();\n' +
  'return { stageTrackerDefaultFilter, stageTrackerRepoCounts, stageTrackerRepoOptionsHtml };'
)();
const F = over => Object.assign(api.stageTrackerDefaultFilter(), over);
const item = (repo, n, over) => Object.assign({ kind: 'issue', repo, number: n, title: 'x', labels: [], modifiers: [] }, over || {});

test('counts each repo against the other filters, ignoring the repo selection', () => {
  const items = [
    item('a/one', 1), item('a/one', 2), item('a/one', 3, { kind: 'pr' }),
    item('b/two', 4), item('b/two', 5, { kind: 'pr' }),
    item('c/three', 6, { kind: 'pr' }),
  ];
  const all = api.stageTrackerRepoCounts(items, F(), {});
  assert.deepStrictEqual(all.repos, ['a/one', 'b/two', 'c/three']);
  assert.deepStrictEqual(all.byRepo, { 'a/one': 3, 'b/two': 2, 'c/three': 1 });
  assert.strictEqual(all.all, 6);

  // Kind narrows every number, including the option for the repo in force.
  const prs = api.stageTrackerRepoCounts(items, F({ kind: 'pr', repo: 'a/one' }), {});
  assert.deepStrictEqual(prs.byRepo, { 'a/one': 1, 'b/two': 1, 'c/three': 1 });
  assert.strictEqual(prs.all, 3);

  // Changing only the repo selection leaves every number where it was.
  const other = api.stageTrackerRepoCounts(items, F({ kind: 'pr', repo: 'c/three' }), {});
  assert.deepStrictEqual(other.byRepo, prs.byRepo);
  assert.strictEqual(other.all, prs.all);
});

test('a repo with nothing matching still lists, at zero', () => {
  const items = [item('a/one', 1), item('b/two', 2, { kind: 'pr' })];
  const counts = api.stageTrackerRepoCounts(items, F({ kind: 'issue' }), {});
  assert.deepStrictEqual(counts.byRepo, { 'a/one': 1, 'b/two': 0 });
  assert.strictEqual(counts.all, 1);
});

test('a PR folded onto its issue row counts once, like the monitor', () => {
  const items = [item('a/one', 10, { kind: 'pr', nested_under: 9 }), item('a/one', 9)];
  const counts = api.stageTrackerRepoCounts(items, F(), {});
  assert.strictEqual(counts.byRepo['a/one'], 1);
  assert.strictEqual(counts.all, 1);
});

test('options render owner/repo (N), All repos (N), and keep the active selection', () => {
  const counts = { repos: ['a/one', 'b/two'], all: 7, byRepo: { 'a/one': 5, 'b/two': 2 } };
  const opts = api.stageTrackerRepoOptionsHtml(counts, 'b/two');
  assert.ok(opts.indexOf('<option value="">All repos (7)</option>') >= 0);
  assert.ok(opts.indexOf('>a/one (5)</option>') > 0);
  assert.ok(opts.indexOf('<option value="b/two" selected>b/two (2)</option>') > 0, 'the active repo is selected');
  assert.ok(opts.indexOf('<option value="a/one" selected>') < 0, 'only the active repo is selected');
  const zero = api.stageTrackerRepoOptionsHtml({ repos: ['c/three'], all: 0, byRepo: { 'c/three': 0 } }, '');
  assert.ok(zero.indexOf('c/three (0)') > 0);
  assert.ok(zero.indexOf('<option value="" selected>All repos (0)</option>') >= 0);
});
