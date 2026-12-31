'use strict';

// hivecommons/hive#28148: every Fleet work button shows how many rows the list
// holds if it is clicked and the other group is left as it is.

const { test, beforeEach } = require('node:test');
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

// The buttons of one card, read from the page's own markup.
function cardButtons(card) {
  const start = source.indexOf('data-ops-card="' + card + '">');
  assert.ok(start >= 0, card + ' card not found');
  const row = source.slice(source.indexOf('<div class="ops-filters"', start), source.indexOf('</div>', source.indexOf('<div class="ops-filters"', start)));
  return [...row.matchAll(/<button ([^>]*)>([^<]*)(<span class="ops-chip-count"><\/span>)?<\/button>/g)].map((m) => {
    const attrs = Object.fromEntries([...m[1].matchAll(/([\w-]+)="([^"]*)"/g)].map((a) => [a[1], a[2]]));
    const count = m[3] ? { textContent: '' } : null;
    return {
      card, attrs, count, firstChild: { textContent: m[2] },
      getAttribute: (k) => (k in attrs ? attrs[k] : null),
      setAttribute: (k, v) => { attrs[k] = v; },
      querySelector: (sel) => (sel === '.ops-chip-count' ? count : null),
    };
  });
}

const FILTERS = ['all', 'active', 'new', 'rework', 'review', 'done'];
const SCOPES = ['all', 'hive', 'contributor', 'acting', 'mine'];
const c = (o) => ({ status: 'in-progress', who: 'contributor', repo: 'o/r', ...o });
const work = [
  c({ task_id: 'c-new', kind: 'issue', github_username: 'alice', number: 1 }),
  c({ task_id: 'c-fix', kind: 'fix-pr', github_username: 'bob', number: 2 }),
  c({ task_id: 'a-new', kind: 'issue', github_username: 'bob', role: 'scanner', number: 3 }),
  c({ task_id: 'a-fix', kind: 'fix-pr', github_username: 'Alice', role: 'scanner', number: 4 }),
  c({ task_id: 'h-fix', who: 'hive', activity: 'rework', number: 5 }),
  c({ task_id: 'h-rev', who: 'hive', activity: 'reviewing', number: 6 }),
];
const completed = (i, username, role) => ({ action: 'completed', username, role, task: 'o/r#' + i, timestamp: 't' + i });

let ctx, fleet, rework, els;
beforeEach(() => {
  fleet = cardButtons('work');
  rework = cardButtons('rework');
  els = { 'work-count': { textContent: '' }, 'work-list': { innerHTML: '', querySelectorAll: () => [] } };
  ctx = {
    currentFilter: 'all', currentScope: 'all', workSearch: '', ccMeUsername: 'alice', lastWork: [],
    ccActivity: [], ccActivitySeen: {}, ccActivityCap: 200, ccLogLines: [], ccSSEDelivered: true,
    OPS_CACHE_WORK_KEY: 'work', ccOpsCacheWrite() {}, ccPersonName: (u) => u, rel: () => '5m ago',
    ccSignInCTA: () => '', ccIssueLinkHTML: (w, label) => label,
    ccRebuildLogFromActivity() {}, ccMaybeAchieve() {}, ccTravel() {}, ccSetLive() {},
    ccSetAnnouncement() {}, ccSetHelpLinks() {}, setTimeout() {},
    document: {
      getElementById: (id) => els[id] || null,
      // Honours the card part of each selector, so an unscoped one hits both cards.
      querySelectorAll: (sel) => [...fleet, ...rework].filter((b) => sel.split(',').some((part) => {
        const card = /\[data-ops-card="(\w+)"\]/.exec(part);
        const cls = /\.(ops-(?:filter|scope))\b/.exec(part)[1];
        return (!card || card[1] === b.card) && b.attrs.class.split(' ').includes(cls);
      })),
    },
  };
  const esc = source.slice(source.indexOf('function esc(s)'), source.indexOf('function socialShareAbsolute('));
  vm.runInNewContext(esc + [
    'workMatchesFilter', 'workInFilter', 'workIsRework', 'workIsNew', 'workMatchesScope', 'workInScope', 'workMatchesSearch',
    'statusPill', 'workHiveRowHTML', 'workRepairLabel', 'clankerWorkRef', 'renderWorkCounts', 'renderWorkActivity', 'renderWork',
    'ccActivityKey', 'ccIngestActivity', 'ccCompletedWorkItems', 'ccOnActivity', 'ccPollActivity', 'ccHydrate',
  ].map(extractFn).join('\n'), ctx);
});

const button = (attr, value) => fleet.find((b) => b.attrs[attr] === value);
const shown = (attr, value) => button(attr, value).count.textContent;
const numbers = (attr, values) => values.map((v) => Number(shown(attr, v)));

test('every Fleet work button has a number and the Rework queue buttons have none', () => {
  assert.deepEqual(fleet.filter((b) => b.attrs['data-filter']).map((b) => b.attrs['data-filter']), FILTERS);
  assert.deepEqual(fleet.filter((b) => b.attrs['data-scope']).map((b) => b.attrs['data-scope']), SCOPES);
  assert.equal(rework.length, 2);
  const before = JSON.stringify(rework);
  ctx.renderWork(work);
  for (const b of fleet) assert.match(String(b.count.textContent), /^\d+$/);
  assert.ok(rework.every((b) => b.count === null));
  assert.equal(JSON.stringify(rework), before);
});

test('a number follows the selection in the other group', () => {
  ctx.renderWork(work);
  assert.deepEqual(numbers('data-filter', FILTERS), [6, 6, 2, 3, 1, 0]);
  assert.deepEqual(numbers('data-scope', SCOPES), [6, 2, 2, 2, 2]);
  ctx.currentScope = 'acting';
  ctx.renderWork(work);
  assert.deepEqual(numbers('data-filter', FILTERS), [2, 2, 1, 1, 0, 0]);
  ctx.currentScope = 'all';
  ctx.currentFilter = 'rework';
  ctx.renderWork(work);
  assert.deepEqual(numbers('data-scope', SCOPES), [3, 1, 1, 1, 1]);
});

test('each number equals the header count after clicking that button', () => {
  for (let i = 0; i < 35; i++) ctx.ccIngestActivity(completed(i, i % 2 ? 'alice' : 'bob', i % 5 ? '' : 'scanner'));
  for (const filter of FILTERS) {
    for (const scope of SCOPES) {
      ctx.currentFilter = 'all';
      ctx.currentScope = scope;
      ctx.renderWork(work);
      const onFilter = Number(shown('data-filter', filter));
      ctx.currentFilter = filter;
      ctx.currentScope = 'all';
      ctx.renderWork(work);
      const onScope = Number(shown('data-scope', scope));
      ctx.currentScope = scope;
      ctx.renderWork(work);
      const header = parseInt(els['work-count'].textContent, 10);
      const at = filter + ' + ' + scope;
      assert.equal(onFilter, header, at);
      assert.equal(onScope, header, at);
      assert.equal(Number(shown('data-filter', filter)), header, at);
      assert.equal(Number(shown('data-scope', scope)), header, at);
    }
  }
  ctx.currentScope = 'all';
  ctx.renderWork(work);
  assert.equal(Number(shown('data-filter', 'done')), 30, 'Done keeps its limit');
});

test('a completion updates Done while another filter is selected, however it arrives', async () => {
  ctx.renderWork(work);
  const list = els['work-list'].innerHTML;
  ctx.ccOnActivity(completed(1, 'alice'));
  assert.equal(Number(shown('data-filter', 'done')), 1, 'live event');
  ctx.ccHydrate({ replay: [completed(2, 'bob')] });
  assert.equal(Number(shown('data-filter', 'done')), 2, 'replay');
  ctx.fetch = () => Promise.resolve({ json: () => ({ activity: [completed(3, 'bob')] }) });
  ctx.ccPollActivity();
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(Number(shown('data-filter', 'done')), 3, 'poll');
  assert.equal(els['work-list'].innerHTML, list, 'the list under All does not change');
});

test('numbers drop to 0 when work finishes, and a screen reader hears name and number', () => {
  ctx.renderWork([work[0]]);
  assert.equal(button('data-filter', 'new').attrs['aria-label'], 'New work, 1 item');
  ctx.renderWork([]);
  assert.equal(String(shown('data-filter', 'new')), '0');
  assert.equal(button('data-filter', 'new').attrs['aria-label'], 'New work, 0 items');
});
