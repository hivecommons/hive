'use strict';

// hivecommons/hive#22587 / #22588: the Fleet work card's "Reworking PRs"
// filter selects PR repairs a contributor agent is running now, and a spawned
// repair row stays visible under All and Active.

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

const context = { currentFilter: 'all' };
vm.runInNewContext(extractFn('workIsRework') + extractFn('workMatchesFilter'), context);
const matches = (filter, w) => { context.currentFilter = filter; return context.workMatchesFilter(w); };

const spawned = { task_id: 'fix-1', kind: 'fix-pr', repo: 'projectbluefin/utah', number: 1974, status: 'in-progress', work_kind: 'rework', mode: 'spawn' };
const primary = { task_id: 't-1', kind: 'issue', repo: 'org/r', number: 100, status: 'in-progress', work_kind: 'new' };

test('Reworking PRs filter chip is rendered beside the status filters', () => {
  assert.match(source, /class="hv-btn btn-secondary btn-sm ops-filter" data-filter="rework"[^>]*>Reworking PRs<\/button>/);
});

test('spawned repair is visible under All, Active and Reworking PRs', () => {
  for (const f of ['all', 'active', 'rework']) assert.ok(matches(f, spawned), f);
  assert.ok(!matches('review', spawned));
});

test('a primary new-work task is visible under All and Active but not Reworking PRs', () => {
  for (const f of ['all', 'active']) assert.ok(matches(f, primary), f);
  assert.ok(!matches('rework', primary));
  const shown = [primary, spawned].filter((w) => matches('active', w));
  assert.equal(shown.length, 2);
  assert.deepEqual([primary, spawned].filter((w) => matches('rework', w)), [spawned]);
});

test('a fix-pr task without work_kind still counts; non in-progress rows do not', () => {
  assert.ok(matches('rework', { kind: 'fix-pr', status: 'in-progress' }));
  assert.ok(!matches('rework', { kind: 'fix-pr', status: 'done', work_kind: 'rework' }));
});
