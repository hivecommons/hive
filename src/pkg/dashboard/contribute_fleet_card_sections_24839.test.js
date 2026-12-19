'use strict';

// hivecommons/hive#24839: the Operations fleet card's body blocks — the
// status/work block (current task, or the rework alert and its reason), the
// loadout line and the Relay details / run history row — each sit in their own
// section, and every section after the first carries the divider class, so at
// the card's small font sizes the reader can tell where one block ends and the
// next begins. Inside the rework alert, the "Not dispatched" reason carries
// the spacing class so it never reads as one more PR link.

const { test } = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const source = fs.readFileSync(path.join(__dirname, 'contribute_landing.go'), 'utf8');

// esc closes on the last line of its replacement chain, not on a column-0
// brace of its own, so it is cut at its final .replace marker like the rework
// queue test does; every other helper ends with a column-0 '}' line.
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

// A top-level var the card helpers read (one line in the source).
function extractVar(name) {
  const start = source.indexOf('var ' + name + '=');
  assert.ok(start >= 0, name + ' not found');
  const end = source.indexOf('\n', start);
  assert.ok(end > start, name + ' end not found');
  return source.slice(start, end + 1);
}

// clankerCardHTML reads the page globals the inline render code read; the vm
// context stands in for them. ccKnownClankers empty = nobody is "new".
const context = {
  adminEnabled: false,
  ccKnownClankers: {},
  ccOpenPanes: {},
  knowledgeStateProtocolVersion: '1.1',
};

vm.runInNewContext(
  extractEsc() +
    extractVar('CLANKER_REWORK_POINTER_TITLE') +
    [
      // card render, in call order
      'clankerCardHTML', 'clankerBodySections',
      // card-body line helpers
      'clankerInFlightLines', 'clankerIdleLine', 'clankerPendingReworkLine',
      'clankerReworkNotice', 'clankerReworkDetailLine',
      'clankerCapacityLine', 'clankerFailureLine', 'clankerPaneBlock',
      'capabilityLine', 'protocolLine', 'knowledgeLine', 'clankerInterestsLine',
      'idleReasonLabel',
      // identity / loadout bits
      'ccPersonName', 'tierBadge', 'ccPrewalkLabel', 'ccPrewalkActiveLabel',
      'ccEffortWithSource', 'ccModelWithSource', 'ccAdvisorLabel',
      // shared primitives
      'ccIssueURL', 'ccIssueLinkHTML', 'clankerWorkRef', 'rel',
    ].map(extractFn).join(''),
  context,
);

const sectionClasses = (html) =>
  [...html.matchAll(/<div class="(clanker-section[^"]*)"/g)].map((m) => m[1]);

// The card from the issue: idle, four pull requests waiting for fixes (a count
// and a pointer to the Rework queue card), an actionable dispatch
// reason, a fix-queue depth, an omp loadout line and relay details.
const reworkCard = {
  github_username: 'alice',
  contributor_id: 'c-alice',
  connected_at: '2026-12-17T14:00:00Z',
  cli_backend: 'omp',
  model: 'anthropic/claude-opus-5-5',
  reasoning_effort: 'medium',
  parallel_capacity: 1,
  fix_mode: 'preempt',
  knowledge_loaded: true,
  label_interests: ['need-triage'],
  pending_rework: 4,
  pending_rework_prs: [24641, 24822, 24830, 24834].map((n) => ({
    repo: 'hivecommons/hive', number: n, url: 'https://github.com/hivecommons/hive/pull/' + n,
  })),
  pending_rework_blocked: 'relay offline: no heartbeat within the presence window',
  pending_rework_blocked_actionable: true,
  pending_rework_notice: 'The relay is offline.',
  fix_queue_depth: 3,
};

const workingCard = {
  github_username: 'bob',
  contributor_id: 'c-bob',
  connected_at: '2026-12-17T14:00:00Z',
  cli_backend: 'omp',
  model: 'anthropic/claude-sonnet-5-5',
  knowledge_loaded: true,
  label_interests: ['area/dashboard'],
  parallel_capacity: 2,
  in_flight: [{
    repo: 'hivecommons/hive', number: 24700, title: 'Fix the fleet poll',
    kind: 'fix-pr', stage: 'stage/030-doing', mode: 'spawn', started_at: '2026-12-17T13:00:00Z',
  }],
};

test('a card with a rework alert, a loadout line and relay details renders three sections, divided after the first', () => {
  const html = context.clankerCardHTML(reworkCard);
  const opens = sectionClasses(html);
  assert.equal(opens.length, 3, 'expected exactly three section wrappers');
  assert.equal(opens[0], 'clanker-section', 'the first block carries no divider');
  assert.equal(opens[1], 'clanker-section clanker-section-div');
  assert.equal(opens[2], 'clanker-section clanker-section-div');
  // In the issue's order: the rework alert, then the loadout line, then the
  // relay details / run history row.
  const iAlert = html.indexOf('clanker-rework-pending');
  const iSetup = html.indexOf('clanker-setup');
  const iMore = html.indexOf('clanker-more');
  assert.ok(iAlert > -1 && iSetup > iAlert && iMore > iSetup, 'blocks out of order');
  assert.match(html, /4 pull requests waiting for fixes/);
  assert.match(html, /Relay details/);
  assert.match(html, /run history/);
});

test('a card with no rework alert renders no empty section and no divider before the first', () => {
  const html = context.clankerCardHTML(workingCard);
  assert.doesNotMatch(html, /clanker-rework-pending/, 'no rework alert on a working card');
  const opens = sectionClasses(html);
  assert.equal(opens.length, 3, 'work, loadout and relay sections only');
  assert.equal(opens[0], 'clanker-section', 'no divider before the first section');
  assert.ok(opens[1].includes('clanker-section-div') && opens[2].includes('clanker-section-div'));
  // No section is empty: each wrapper is followed by real content, not by
  // the next section's opening tag.
  assert.doesNotMatch(html, /clanker-section[^"]*">\s*<div class="clanker-section/);

  // A card with nothing to report in the work block drops that section
  // entirely — no empty rework/work section, still no leading divider.
  const quiet = { ...workingCard, in_flight: undefined, parallel_capacity: 1 };
  delete quiet.in_flight;
  const quietHtml = context.clankerCardHTML(quiet);
  const quietOpens = sectionClasses(quietHtml);
  assert.equal(quietOpens.length, 2, 'loadout and relay sections only');
  assert.equal(quietOpens[0], 'clanker-section');
});

test('the Not dispatched line inside the alert carries the spacing class', () => {
  const html = context.clankerCardHTML(reworkCard);
  assert.match(html, /<div class="clanker-alert-why cc-dots"><span class="clanker-rework-why">Not dispatched: /);
  assert.match(html, /class="clanker-relay-body"><div class="clanker-sub clanker-rework-detail cc-dots">.*<span>fix queue 3<\/span>/);
  // The stylesheet backs both asks: the gap under the PR links, and the
  // divider plus padding between the card's sections.
  assert.match(source, /\.clanker-alert-why\{margin-top:var\(--sp-1\)\}/);
  assert.match(source, /\.clanker-section-div\{[^}]*border-top:1px solid var\(--line-subtle\)[^}]*\}/);
  assert.match(source, /\.clanker-section-div>:first-child\{margin-top:0\}/);
});

test('renderClankers draws every row through clankerCardHTML', () => {
  assert.match(source, /list\.map\(function\(c\)\{return clankerCardHTML\(c\);\}\)\.join\(''\)/);
});
