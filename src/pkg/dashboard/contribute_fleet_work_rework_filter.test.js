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

const workList = { querySelectorAll: () => [], innerHTML: '' };
const context = {
  currentFilter: 'all',
  currentScope: 'all',
  workSearch: '',
  OPS_CACHE_WORK_KEY: 'work',
  ccOpsCacheWrite() {},
  document: { getElementById: (id) => id === 'work-list' ? workList : {} },
};
const functions = [
  'ccIssueURL', 'ccIssueLinkHTML', 'workIsRework', 'workMatchesFilter',
  'workMatchesScope', 'workInFilter', 'workInScope', 'workMatchesSearch', 'statusPill', 'renderWork', 'clankerWorkRef',
  'workRepairLabel', 'clankerInFlightLines', 'clankerReworkDetailLine',
];
const esc = source.slice(source.indexOf('function esc(s)'), source.indexOf('function socialShareAbsolute('));
vm.runInNewContext(esc + functions.map(extractFn).join('\n'), context);
const matches = (filter, w) => { context.currentFilter = filter; return context.workMatchesFilter(w); };

const spawned = { task_id: 'fix-1', kind: 'fix-pr', repo: 'projectbluefin/utah', number: 1974, status: 'in-progress', work_kind: 'rework', mode: 'spawn' };
const primary = { task_id: 't-1', kind: 'issue', repo: 'org/r', number: 100, status: 'in-progress', work_kind: 'new' };

test('Reworking PRs filter chip is rendered beside the status filters', () => {
  assert.match(source, /class="hv-btn btn-secondary btn-sm ops-filter" data-filter="rework"[^>]*>Reworking PRs <span/);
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

const primaryRef = 'hivecommons/hive#24843';
const modeWords = /\b(?:boundary|spawn|preempt)\b/;

function renderRepair(mode, primary_ref, primary_url) {
  context.currentFilter = 'all';
  const fix = { ...spawned, mode, primary_ref, primary_url };
  context.renderWork([fix]);
  return [workList.innerHTML, context.clankerInFlightLines({ in_flight: [{ ...fix, kind: 'rework' }] })];
}

test('a repair running as the main task simply says fixing PR', () => {
  for (const html of renderRepair('boundary')) {
    assert.match(html, /title="The relay was free, so this fix is its main task\.">fixing PR<\/span>/);
    assert.doesNotMatch(html, modeWords);
  }
});

test('a second session links the running main task and explains that it keeps going', () => {
  for (const html of renderRepair('spawn', primaryRef)) {
    assert.match(html, /title="Running in a second session\. Its main task \(#24843\) keeps going\."/);
    assert.match(html, /fixing PR alongside <a [^>]*href="https:\/\/github\.com\/hivecommons\/hive\/issues\/24843"[^>]*>#24843</);
    assert.doesNotMatch(html, modeWords);
  }
});

test('a repair links the paused main task and explains that it resumes', () => {
  for (const html of renderRepair('preempt', primaryRef)) {
    assert.match(html, /title="The relay paused #24843 to run this fix and resumes it afterwards\."/);
    assert.match(html, /fixing PR, <a [^>]*href="https:\/\/github\.com\/hivecommons\/hive\/issues\/24843"[^>]*>#24843.*?<\/a> paused/);
    assert.doesNotMatch(html, modeWords);
  }
});

test('the repair label uses the main task’s canonical link when supplied', () => {
  const url = 'https://forge.example/hivecommons/hive/issues/24843';
  for (const html of renderRepair('spawn', primaryRef, url)) {
    assert.ok(html.includes('href="' + url + '"'), html);
  }
});

test('parallel and pausing repairs explain what happened without a primary reference', () => {
  for (const html of renderRepair('spawn')) {
    assert.match(html, />fixing PR \(second session\)<\/span>/);
    assert.doesNotMatch(html, modeWords);
  }
  for (const html of renderRepair('preempt')) {
    assert.match(html, />fixing PR \(main task paused\)<\/span>/);
    assert.doesNotMatch(html, modeWords);
  }
});

test('Relay details still shows the raw dispatch mode for each repair', () => {
  for (const mode of ['boundary', 'spawn', 'preempt']) {
    const html = context.clankerReworkDetailLine({ in_flight: [{ ...spawned, mode }] });
    assert.ok(html.includes('dispatch mode: ' + mode + '</span>'), html);
  }
});
