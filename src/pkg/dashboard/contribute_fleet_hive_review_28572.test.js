'use strict';

// hivecommons/hive#28572: a relay holding a review the hive handed it is
// shown as reviewing, with the pull request it is on, and not as idle. The
// card's status pill, the army counts, the status filter, the sort and the
// per-person busy count all derive from clankerStatus, so the one rule
// change is what these tests pin.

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

const context = {};
vm.runInNewContext(
  [
    'clankerStatus', 'clankerInFlightLines', 'clankerIdleLine', 'clankerHaystack',
    'clankerWorkRef', 'ccIssueLinkHTML', 'ccIssueURL',
  ].map(extractFn).join('') +
  // esc closes on the last line of its replacement chain, so it is cut at its
  // final .replace marker like the card-sections test does. rel is a one-liner
  // in the source, so a stand-in with the same contract stands in for it.
  (function () {
    const start = source.indexOf('function esc(s){');
    assert.ok(start >= 0, 'esc not found');
    const marker = ".replace(/'/g,'&#39;');}";
    const end = source.indexOf(marker, start);
    assert.ok(end > start, 'esc end not found');
    return source.slice(start, end + marker.length) + '\n';
  })() +
  'function rel(ts){if(!ts)return \'\';return \'recently\';}\n',
  context,
);

const REVIEW = { repo: 'myorg/repo1', number: 11, url: 'https://github.com/myorg/repo1/pull/11', started_at: new Date().toISOString() };

test('clankerStatus: a relay holding a hive review is reviewing, not idle', () => {
  assert.strictEqual(context.clankerStatus({ hive_review: REVIEW }), 'reviewing');
  assert.strictEqual(context.clankerStatus({ hive_review: REVIEW, in_flight: [] }), 'reviewing');
  // A task in flight still wins with its own word.
  assert.strictEqual(context.clankerStatus({ current_task: { kind: 'issue', title: 'a bug' }, hive_review: REVIEW }), 'working');
  assert.strictEqual(context.clankerStatus({}), 'idle');
});

test('clankerInFlightLines: the hive review names the pull request it is on', () => {
  const html = context.clankerInFlightLines({ hive_review: REVIEW });
  assert.ok(html.includes('reviewing'), `no reviewing line: ${html}`);
  assert.ok(html.includes('myorg/repo1#11'), `the pull request is not named: ${html}`);
  assert.ok(html.includes(REVIEW.url), `the pull request is not linked: ${html}`);
  // The idle line is suppressed for the same relay.
  assert.strictEqual(context.clankerIdleLine({ hive_review: REVIEW }), '');
  // And the search haystack finds the pull request.
  assert.ok(context.clankerHaystack({ hive_review: REVIEW }).includes('myorg/repo1#11'));
});

test('clankerInFlightLines: a relay with no hive review shows no reviewing line', () => {
  const html = context.clankerInFlightLines({});
  assert.ok(!html.includes('reviewing'), `unexpected reviewing line: ${html}`);
});
