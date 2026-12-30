'use strict';

// hivecommons/hive#28672: the Fleet work card has a search box. It filters the
// rows by repo, number, title and who works on them, together with both groups
// of buttons, and the numbers on the buttons and in the header count only what
// matches.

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

function cardSlice(card) {
  const start = source.indexOf('data-ops-card="' + card + '">');
  assert.ok(start >= 0, card + ' card not found');
  return source.slice(start, source.indexOf('data-ops-card=', start + 20));
}

function cardButtons() {
  const html = cardSlice('work');
  const row = html.slice(html.indexOf('<div class="ops-filters"'), html.indexOf('</div>', html.indexOf('<div class="ops-filters"')));
  return [...row.matchAll(/<button ([^>]*)>([^<]*)(<span class="ops-chip-count"><\/span>)?<\/button>/g)].map((m) => {
    const attrs = Object.fromEntries([...m[1].matchAll(/([\w-]+)="([^"]*)"/g)].map((a) => [a[1], a[2]]));
    const count = m[3] ? { textContent: '' } : null;
    return {
      attrs, count, firstChild: { textContent: m[2] },
      getAttribute: (k) => (k in attrs ? attrs[k] : null),
      setAttribute: (k, v) => { attrs[k] = v; },
      querySelector: (sel) => (sel === '.ops-chip-count' ? count : null),
    };
  });
}

const FILTERS = ['all', 'active', 'new', 'rework', 'review', 'done'];
const SCOPES = ['all', 'hive', 'contributor', 'acting', 'mine'];
const c = (o) => ({ status: 'in-progress', who: 'contributor', ...o });
const work = [
  c({ kind: 'issue', github_username: 'alice', repo: 'acme/web', number: 12, title: 'Fix the Login page' }),
  c({ kind: 'fix-pr', github_username: 'Bob', repo: 'acme/api', number: 340, title: 'Retry timeouts' }),
  c({ kind: 'issue', github_username: 'carol', role: 'scanner', repo: 'acme/web', number: 7, title: 'Scan deps' }),
  c({ who: 'hive', activity: 'reviewing', agent_name: 'reviewer-2', agent_role: 'reviewer', repo: 'acme/docs', number: 99 }),
  c({ who: 'hive', activity: 'rework', agent_name: 'Fixer', agent_role: 'fixer', repo: 'other/tool', number: 1234 }),
];
const completed = (task, username) => ({ action: 'completed', username, task, timestamp: task });

let ctx, fleet, els, wrapClasses, input, listeners;
beforeEach(() => {
  fleet = cardButtons();
  wrapClasses = new Set();
  listeners = {};
  input = {
    value: '', focused: false,
    addEventListener: (type, fn) => { listeners['input:' + type] = fn; },
    focus() { this.focused = true; },
  };
  const clear = { addEventListener: (type, fn) => { listeners['clear:' + type] = fn; } };
  els = {
    'work-count': { textContent: '' },
    'work-list': { innerHTML: '', querySelectorAll: () => [] },
    'work-search': input,
    'work-search-clear': clear,
    'work-search-wrap': { classList: { toggle: (k, on) => (on ? wrapClasses.add(k) : wrapClasses.delete(k)) } },
  };
  ctx = {
    currentFilter: 'all', currentScope: 'all', ccMeUsername: 'alice', lastWork: [],
    ccActivity: [], ccActivitySeen: {}, ccActivityCap: 200,
    OPS_CACHE_WORK_KEY: 'work', ccOpsCacheWrite() {}, ccPersonName: (u) => u, rel: () => '5m ago',
    ccSignInCTA: () => '', ccIssueLinkHTML: (w, label) => label,
    document: {
      getElementById: (id) => els[id] || null,
      querySelectorAll: (sel) => (sel.includes('[data-ops-card="work"]') ? fleet : []),
    },
  };
  const esc = source.slice(source.indexOf('function esc(s)'), source.indexOf('function socialShareAbsolute('));
  // The search state and its wiring, exactly as the page declares them.
  const wiringStart = source.indexOf('var workSearch=');
  assert.ok(wiringStart >= 0, 'workSearch not declared');
  const wiring = source.slice(wiringStart, source.indexOf('})();\n', wiringStart) + 5);
  vm.runInNewContext(esc + [
    'workMatchesFilter', 'workInFilter', 'workIsRework', 'workIsNew', 'workMatchesScope', 'workInScope', 'workMatchesSearch',
    'statusPill', 'workHiveRowHTML', 'workRepairLabel', 'clankerWorkRef', 'renderWorkCounts', 'renderWork',
    'ccActivityKey', 'ccIngestActivity', 'ccCompletedWorkItems',
  ].map(extractFn).join('\n') + '\n' + wiring, ctx);
  ctx.renderWork(work);
});

const type = (text) => { input.value = text; listeners['input:input'](); };
const header = () => parseInt(els['work-count'].textContent, 10);
const rows = () => els['work-list'].innerHTML.split('class="work-item"').length - 1;
const shown = (attr, value) => Number(fleet.find((b) => b.attrs[attr] === value).count.textContent);

test('the card has the same search box as the Ready-work queue, between its title and the buttons', () => {
  const html = cardSlice('work');
  assert.match(html, /<div class="cc-q-search" id="work-search-wrap">/);
  assert.match(html, /<input type="text" id="work-search"[^>]*aria-label="Filter Fleet work"/);
  assert.match(html, /class="[^"]*cc-q-search-clear" id="work-search-clear"/);
  // The approved look in #28672 puts the box between the card's title and the
  // filter buttons, not under the buttons.
  const head = html.indexOf('</div>', html.indexOf('class="ops-card-head"'));
  const filters = html.indexOf('<div class="ops-filters"');
  assert.ok(html.indexOf('id="work-search"') > head, 'the box is not below the card title');
  assert.ok(html.indexOf('id="work-search"') < filters, 'the box is not above the button row');
  assert.ok(html.indexOf('id="work-search"') < html.indexOf('id="work-list"'), 'the box is not inside the list');
});

test('typing filters by repo, number with or without #, title and who works on it, in any case', () => {
  const cases = [
    ['ACME/WEB', 2], ['acme/web#12', 1], ['#340', 1], ['340', 1], ['1234', 1], ['#12', 2],
    ['login PAGE', 1], ['bob', 1], ['Scanner', 1], ['REVIEWER-2', 1], ['fixer', 1], ['nothing-like-this', 0],
  ];
  for (const [text, n] of cases) {
    type(text);
    assert.equal(header(), n, text);
    assert.equal(rows(), n, text);
  }
});

test('the search works with both groups of buttons, and every number counts only matches', () => {
  type('acme/web');
  for (const filter of FILTERS) {
    for (const scope of SCOPES) {
      ctx.currentFilter = filter;
      ctx.currentScope = scope;
      ctx.renderWork(work);
      const at = filter + ' + ' + scope;
      assert.equal(shown('data-filter', filter), header(), at);
      assert.equal(shown('data-scope', scope), header(), at);
    }
  }
  ctx.currentFilter = 'all';
  ctx.currentScope = 'all';
  ctx.renderWork(work);
  assert.deepEqual(FILTERS.map((f) => shown('data-filter', f)), [2, 2, 2, 0, 0, 0]);
  assert.deepEqual(SCOPES.map((s) => shown('data-scope', s)), [2, 0, 1, 1, 1]);
});

test('Done is searched too', () => {
  ctx.ccIngestActivity(completed('acme/web#5', 'alice'));
  ctx.ccIngestActivity(completed('other/tool#6', 'dave'));
  ctx.currentFilter = 'done';
  type('dave');
  assert.equal(header(), 1);
  assert.equal(shown('data-filter', 'done'), 1);
  type('#5');
  assert.equal(header(), 1);
  assert.match(els['work-list'].innerHTML, /acme\/web#5/);
});

test('a repaint keeps the text, and an empty result names the search instead of saying there is no work', () => {
  type('Zebra <b>');
  ctx.renderWork(work);
  assert.equal(input.value, 'Zebra <b>');
  assert.ok(wrapClasses.has('has-text'));
  assert.match(els['work-list'].innerHTML, /No Fleet work matches &ldquo;Zebra &lt;b&gt;&rdquo;/);
  assert.doesNotMatch(els['work-list'].innerHTML, /No work items in flight/);
});

test('the clear button and Escape empty the box and show every row again', () => {
  type('bob');
  assert.equal(header(), 1);
  listeners['clear:click']();
  assert.equal(input.value, '');
  assert.ok(input.focused);
  assert.ok(!wrapClasses.has('has-text'));
  assert.equal(header(), work.length);
  type('bob');
  let prevented = false;
  listeners['input:keydown']({ key: 'Escape', preventDefault: () => { prevented = true; } });
  assert.ok(prevented);
  assert.equal(input.value, '');
  assert.equal(header(), work.length);
});
