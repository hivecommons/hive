'use strict';

// hivecommons/hive#24967: the Contributor run history's rework rows name
// whose PR each rework run was for. Since the fix queue became a shared pool
// (#24702) a relay reworks other people's PRs as well as its own, so a row
// that only links the PR cannot tell the contributor's own rework from help
// they gave someone else. These tests pin the client side: "PR by @author"
// (linked, muted) for another author, "(own PR)" for the contributor's own,
// "rerouted from @author" for a rerouted fix, nothing extra for records
// written before the field existed, and a header that splits the rework
// count into own PRs versus PRs reworked for others.

const { test } = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const source = fs.readFileSync(path.join(__dirname, 'contribute_landing.go'), 'utf8');

function extractFn(name) {
  const start = source.indexOf('function ' + name + '(');
  assert.ok(start >= 0, name + ' not found');
  const end = source.indexOf('\n}\n', start);
  assert.ok(end > start, name + ' end not found');
  return source.slice(start, end + 2);
}

function extractEsc() {
  const start = source.indexOf('function esc(s){');
  assert.ok(start >= 0, 'esc not found');
  const marker = ".replace(/'/g,'&#39;');}";
  const end = source.indexOf(marker, start);
  assert.ok(end > start, 'esc end not found');
  return source.slice(start, end + marker.length) + '\n';
}

// The render reads the page globals and helper renders the inline code reads;
// the vm context stands in for them.
const hosts = {
  'runs-list': { innerHTML: '', textContent: '' },
  'runs-count': { innerHTML: '', textContent: '' },
};
const context = {
  document: { getElementById: (id) => hosts[id] || null },
  rel: () => 'some time ago',
  ccScenarioLabel: (s) => s || '',
  ccFmtDuration: () => '12m',
  ccModelWithSource: (r, m) => m || (r && r.model) || 'unknown',
  ccEffortWithSource: (o) => (o && o.effort) || '',
  ccAdvisorLabel: () => '',
  ccConsoleLinks: () => '',
  ccIssueURL: () => '',
};
vm.runInNewContext(
  extractEsc() +
    ['ccAuthorLink', 'ccPRAuthorNote', 'ccModelsUsedNote', 'ccRenderRuns'].map(extractFn).join(''),
  context,
);

const run = (over) => Object.assign({ outcome: 'completed', scenario: 'verdict_complete', ts: '2026-12-17T12:00:00Z' }, over);
const rework = (over) => run(Object.assign({ kind: 'fix-pr', fix_push: 'pushed' }, over));

const render = (user, rows) => {
  hosts['runs-list'].innerHTML = '';
  hosts['runs-count'].textContent = '';
  context.ccRenderRuns(user, { runs: rows, window_days: 7, pane_tail_visible: false });
  return { html: hosts['runs-list'].innerHTML, count: hosts['runs-count'].textContent };
};

test('a rework row on another author\'s PR says "PR by @author", linked and muted', () => {
  const { html } = render('alice', [
    rework({ task_id: 'fix-1', fix_prs: ['org/one#10'], pr_authors: ['bob'] }),
  ]);
  assert.match(html, /org\/one#10<\/a> <span class="run-pr-author">&middot; PR by <a href="https:\/\/github.com\/bob" target="_blank" rel="noopener noreferrer">@bob<\/a><\/span>/);
});

test('a rework row on the contributor\'s own PR is marked "(own PR)", case-insensitively', () => {
  const { html } = render('alice', [
    rework({ task_id: 'fix-2', fix_prs: ['org/one#30'], pr_authors: ['Alice'] }),
  ]);
  assert.match(html, /org\/one#30<\/a> <span class="run-pr-author">\(own PR\)<\/span>/);
  assert.doesNotMatch(html, /PR by/);
});

test('a rerouted fix says "rerouted from @author"', () => {
  const { html } = render('alice', [
    rework({ task_id: 'fix-3', fix_prs: ['org/one#50'], pr_authors: ['erin'], pr_rerouted_from: ['erin'] }),
  ]);
  assert.match(html, /org\/one#50<\/a> <span class="run-pr-author">&middot; rerouted from <a href="https:\/\/github.com\/erin" target="_blank" rel="noopener noreferrer">@erin<\/a><\/span>/);
});

test('a record without authors shows nothing extra, per PR and in the header', () => {
  const { html, count } = render('alice', [
    rework({ task_id: 'fix-old', fix_prs: ['org/one#40'] }),
  ]);
  assert.match(html, /org\/one#40<\/a><\/span>/); // the row still renders
  assert.doesNotMatch(html, /PR by/);
  assert.doesNotMatch(html, /own PR/);
  assert.doesNotMatch(html, /rerouted from/);
  // No split when no rework run has a known author.
  assert.equal(count, '1 run · 7d (0 issue, 1 rework)');
});

test('multi-PR runs mark each PR by its own author; the header splits own versus others', () => {
  const { html, count } = render('alice', [
    run({ task_id: 'issue-1', repo: 'org/one', number: 100 }),
    rework({ task_id: 'fix-4', fix_prs: ['org/one#1', 'org/one#2'], pr_authors: ['alice', 'bob'] }),
    rework({ task_id: 'fix-5', fix_prs: ['org/one#3'], pr_authors: ['alice'] }),
    rework({ task_id: 'fix-old', fix_prs: ['org/one#4'] }),
  ]);
  assert.match(html, /org\/one#1<\/a> <span class="run-pr-author">\(own PR\)<\/span>/);
  assert.match(html, /org\/one#2<\/a> <span class="run-pr-author">&middot; PR by <a href="https:\/\/github.com\/bob" target="_blank" rel="noopener noreferrer">@bob<\/a><\/span>/);
  // The run with one own and one other PR counts as for others; the run with
  // no known author counts in neither bucket.
  assert.equal(count, '4 runs · 7d (1 issue, 3 rework (1 own PR, 1 for others))');
});

test('own-PR pluralization: one each reads "1 own PR, 1 for others"', () => {
  const { count } = render('alice', [
    rework({ task_id: 'fix-a', fix_prs: ['org/one#1'], pr_authors: ['alice'] }),
    rework({ task_id: 'fix-b', fix_prs: ['org/one#2'], pr_authors: ['bob'] }),
  ]);
  assert.equal(count, '2 runs · 7d (0 issue, 2 rework (1 own PR, 1 for others))');
});

test('an empty author slot in a multi-PR record shows nothing for that PR', () => {
  const { html } = render('alice', [
    rework({ task_id: 'fix-mixed', fix_prs: ['org/one#1', 'org/one#2'], pr_authors: ['bob', ''] }),
  ]);
  assert.match(html, /org\/one#1<\/a> <span class="run-pr-author">&middot; PR by <a href="https:\/\/github.com\/bob" target="_blank" rel="noopener noreferrer">@bob<\/a><\/span>/);
  assert.match(html, /org\/one#2<\/a><\/span>/); // second PR renders with no note
});

test('an unlinked non-PR ref (malformed fix_prs entry) still carries its author note', () => {
  const { html } = render('alice', [
    rework({ task_id: 'fix-odd', fix_prs: ['weird-ref'], pr_authors: ['bob'] }),
  ]);
  assert.match(html, /weird-ref <span class="run-pr-author">&middot; PR by <a href="https:\/\/github.com\/bob" target="_blank" rel="noopener noreferrer">@bob<\/a><\/span>/);
});
