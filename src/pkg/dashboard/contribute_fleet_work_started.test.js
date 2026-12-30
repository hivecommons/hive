'use strict';

// Fleet work contributor rows show "started … ago", as hive rows do.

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

const workList = { querySelectorAll: () => [], innerHTML: '' };
const context = {
  currentFilter: 'all',
  currentScope: 'all',
  workSearch: '',
  OPS_CACHE_WORK_KEY: 'work',
  ccOpsCacheWrite() {},
  ccPersonName: (u) => u,
  document: { getElementById: (id) => id === 'work-list' ? workList : {} },
};
const functions = [
  'rel', 'ccIssueURL', 'ccIssueLinkHTML', 'workIsRework', 'workMatchesFilter',
  'workMatchesScope', 'workInFilter', 'workInScope', 'workMatchesSearch', 'statusPill', 'renderWork', 'clankerWorkRef',
  'workRepairLabel', 'clankerInFlightLines', 'clankerReworkDetailLine',
];
const esc = source.slice(source.indexOf('function esc(s)'), source.indexOf('function socialShareAbsolute('));
vm.runInNewContext(esc + functions.map(extractFn).join('\n'), context);

const ago = (ms) => new Date(Date.now() - ms).toISOString();

test('a contributor task row shows when it started', () => {
  const started = ago(2 * 3600 * 1000 + 60 * 1000);
  context.renderWork([{ task_id: 't-1', kind: 'issue', repo: 'org/r', number: 100, title: 'add thing', status: 'in-progress', who: 'contributor', github_username: 'bob', started_at: started }]);
  assert.match(workList.innerHTML, /started 2h ago/);
  assert.ok(workList.innerHTML.includes('title="' + started + '"'), workList.innerHTML);
});

test('a contributor repair row shows when it started', () => {
  context.renderWork([{ task_id: 'fix-1', kind: 'fix-pr', repo: 'org/r', number: 7, title: 'fix', status: 'in-progress', who: 'contributor', work_kind: 'rework', mode: 'spawn', started_at: ago(5 * 60 * 1000 + 5000) }]);
  assert.match(workList.innerHTML, /started 5m ago/);
});

test('a contributor row without started_at shows no time', () => {
  context.renderWork([{ task_id: 't-2', kind: 'issue', repo: 'org/r', number: 101, title: 'other', status: 'in-progress', who: 'contributor' }]);
  assert.doesNotMatch(workList.innerHTML, /started /);
});
