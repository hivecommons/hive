'use strict';

// hivecommons/hive#23601: the Operations Rework queue card. Its rows come from
// GET /api/contribute/rework; these tests pin the client side: the Mine scope
// keeps only the viewer's own PRs, and a row says who owes the fix, who is
// reworking it now (or nobody yet), why it came back and when the hive takes over.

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
  return source.slice(start, end + 2);
}

// esc is a one-statement function that does not end on its own line.
function extractEsc() {
  const start = source.indexOf('function esc(s){');
  assert.ok(start >= 0, 'esc not found');
  const marker = ".replace(/'/g,'&#39;');}";
  const end = source.indexOf(marker, start);
  assert.ok(end > start, 'esc end not found');
  return source.slice(start, end + marker.length) + '\n';
}

const context = { adminEnabled: false };
vm.runInNewContext(
  extractEsc() +
    ['ccIssueURL', 'ccIssueLinkHTML', 'reworkRowMatchesScope', 'ccReworkWhen', 'ccReworkPartyText', 'ccReworkAgentHTML', 'ccReworkRowHTML']
      .map(extractFn)
      .join(''),
  context,
);

const now = Date.parse('2026-12-13T14:30:00Z');
const iso = (minutes) => new Date(now + minutes * 60000).toISOString();

const waiting = {
  repo: 'hivecommons/hive', number: 23570, title: 'fix A', url: 'https://github.com/hivecommons/hive/pull/23570',
  author: 'Alice', group: 'waiting', issues: [{ number: 23500 }],
  owed_by: { kind: 'clanker', login: 'Alice' }, why: 'ci_failed', why_text: 'CI failed', checks_failing: ['unit', 'lint'],
  since: iso(-45), nudges: 2, takeover_at: iso(20), presence: 'offline', rework_state: 'requested', adopt_now: true,
};
const rerouted = {
  repo: 'hivecommons/hive', number: 23580, title: 'fix D', author: 'erin', group: 'reworking',
  owed_by: { kind: 'clanker', login: 'erin' }, why: 'changes_requested', why_text: 'Changes requested',
  reworker: { kind: 'clanker', login: 'dave', hive: 'dave-laptop', backend: 'omp', model: 'claude-opus', task_id: 'fix-23580' },
};

test('Mine keeps only the viewer\'s own PRs, case-insensitively; anonymous sees none', () => {
  const rows = [waiting, rerouted];
  const pick = (scope, me) => rows.filter((r) => context.reworkRowMatchesScope(r, scope, me)).map((r) => r.number);
  assert.deepEqual(pick('all', ''), [23570, 23580]);
  assert.deepEqual(pick('mine', 'alice'), [23570]);
  // Running someone else's rerouted fix does not make the PR yours.
  assert.deepEqual(pick('mine', 'dave'), []);
  assert.deepEqual(pick('mine', ''), []);
});

test('a PR waiting on its author with no agent running reads nobody yet, with the wait and take-over', () => {
  const html = context.ccReworkRowHTML(waiting, now);
  assert.match(html, /Owes the fix: <b>@Alice&#39;s clanker<\/b>/);
  assert.match(html, /Reworking now: <span class="cc-rw-none">nobody yet<\/span>/);
  assert.match(html, /Waiting 45m &middot; 2 nudges/);
  assert.match(html, /Hive takes over in 20m \(author offline\)/);
  assert.match(html, />CI failed: unit, lint</);
  assert.match(html, /closes <a [^>]*>#23500/);
  assert.doesNotMatch(html, /data-rw-adopt/, 'Adopt now is for owner/read-write viewers only');
});

test('a rerouted fix names the clanker running it and links to Fleet work', () => {
  const html = context.ccReworkRowHTML(rerouted, now);
  assert.match(html, /Owes the fix: <b>@erin&#39;s clanker<\/b>/);
  assert.match(html, /Reworking now: <b>@dave<\/b> \(dave-laptop &middot; omp \/ claude-opus\)/);
  assert.match(html, /data-rw-fleet="1"/);
});

test('an owner gets Adopt now only where the hive offers it', () => {
  context.adminEnabled = true;
  try {
    assert.match(context.ccReworkRowHTML(waiting, now), /data-rw-adopt="1" data-repo="hivecommons\/hive" data-number="23570"/);
    assert.doesNotMatch(context.ccReworkRowHTML(rerouted, now), /data-rw-adopt/);
  } finally {
    context.adminEnabled = false;
  }
});

test('hive rows and due take-overs read in plain words', () => {
  const hive = { repo: 'o/r', number: 1, owed_by: { kind: 'hive' }, reworker: { kind: 'hive', agent: 'fixer-1' }, why_text: 'CI failed' };
  const html = context.ccReworkRowHTML(hive, now);
  assert.match(html, /Owes the fix: <b>the hive<\/b>/);
  assert.match(html, /Reworking now: <b>hive agent fixer-1<\/b>/);
  const due = context.ccReworkRowHTML({ ...waiting, takeover_due: true }, now);
  assert.match(due, /Hive takes over on its next pass/);
  assert.equal(context.ccReworkWhen(iso(-90), now), '1h ago');
  assert.equal(context.ccReworkWhen(iso(3 * 24 * 60), now), 'in 3d');
  assert.equal(context.ccReworkWhen('', now), '');
});
