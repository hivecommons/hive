'use strict';

// Left-menu expandable rows: Inbox, Calendar, Customers, Inception (spek),
// Projects and Contributors each carry a disclosure that reveals that
// section's children. These tests cover the four behaviours the operator
// asked for regardless of which data source backs a section: collapsed by
// default / expand-collapse, lazy load on first expand, per-section error
// isolation, and keyboard support from real button semantics.

const { test } = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const indexHtml = fs.readFileSync(
  path.join(__dirname, '..', '..', 'src', 'pkg', 'dashboard', 'static', 'index.html'),
  'utf8'
);

function extractFunction(name) {
  let start = indexHtml.indexOf('function ' + name + '(');
  assert.notEqual(start, -1, `${name} function exists in the bundle`);
  // Keep the async keyword so an extracted async function stays async.
  if (start >= 6 && indexHtml.slice(start - 6, start) === 'async ') start -= 6;
  const brace = indexHtml.indexOf('{', start);
  let depth = 0;
  for (let i = brace; i < indexHtml.length; i++) {
    const ch = indexHtml[i];
    if (ch === '{') depth++;
    if (ch === '}') depth--;
    if (depth === 0) return indexHtml.slice(start, i + 1);
  }
  throw new Error(`unterminated ${name}`);
}

class FakeClassList {
  constructor(initial = '') { this.set = new Set(initial.split(/\s+/).filter(Boolean)); }
  add(...names) { names.forEach(n => this.set.add(n)); }
  remove(...names) { names.forEach(n => this.set.delete(n)); }
  contains(name) { return this.set.has(name); }
  toggle(name, force) {
    const on = force === undefined ? !this.set.has(name) : !!force;
    if (on) this.set.add(name); else this.set.delete(name);
    return on;
  }
}

class FakePanel {
  constructor(classes = '') { this.classList = new FakeClassList(classes); this.hidden = false; this.innerHTML = ''; }
}

class FakeButton {
  constructor(attrs = {}) { this.attrs = { ...attrs }; this.title = ''; }
  getAttribute(name) { return Object.prototype.hasOwnProperty.call(this.attrs, name) ? this.attrs[name] : null; }
  setAttribute(name, value) { this.attrs[name] = String(value); }
}

function loadDisclosure() {
  const context = { exports: {} };
  const source = [
    extractFunction('ocNavApplyDisclosure'),
    'exports.ocNavApplyDisclosure = ocNavApplyDisclosure;',
  ].join('\n');
  vm.runInNewContext(source, context);
  return context.exports.ocNavApplyDisclosure;
}

function loadLoadSection() {
  const context = { exports: {} };
  const source = [
    extractFunction('ocNavLoadSection'),
    'exports.ocNavLoadSection = ocNavLoadSection;',
  ].join('\n');
  vm.runInNewContext(source, context);
  return context.exports.ocNavLoadSection;
}

const expandableSections = [
  'inbox-section',
  'calendar-section',
  'customers-section',
  'sessions-section',
  'repos-section',
  'contributors-section',
];

test('every expandable row ships collapsed with a real disclosure control', () => {
  for (const section of expandableSections) {
    assert.match(
      indexHtml,
      new RegExp(`data-nav-expandable="${section}"`),
      `${section}: expandable wrapper is present`
    );
    assert.match(
      indexHtml,
      new RegExp(
        `<button type="button" class="oc-nav-disclosure" data-ux-tier="intermediate" data-action="ocToggleNavSection" data-arg-types="t" data-arg0="${section}"[^>]*aria-expanded="false" aria-controls="oc-nav-children-${section}"`
      ),
      `${section}: native button with aria-expanded=false and aria-controls`
    );
    assert.match(
      indexHtml,
      new RegExp(
        `id="oc-nav-children-${section}"[^>]*class="oc-nav-children collapsed"|class="oc-nav-children collapsed"[^>]*id="oc-nav-children-${section}"`
      ),
      `${section}: body is collapsed on first render`
    );
  }
  // Nothing may render expanded: the brief forbids persisted expanded state,
  // so no expandable row starts open.
  const expandedRows = indexHtml.match(/class="oc-nav-disclosure"[^>]*aria-expanded="true"/g) || [];
  assert.equal(expandedRows.length, 0, 'no expandable row starts expanded');
});

test('the click dispatcher hands the toggle its button, not the section id', () => {
  const context = { exports: {} };
  const source = [
    extractFunction('hiveResolveActionArgs'),
    'exports.hiveResolveActionArgs = hiveResolveActionArgs;',
  ].join('\n');
  vm.runInNewContext(source, context);
  const resolve = context.exports.hiveResolveActionArgs;
  const button = {
    dataset: { argTypes: 't', arg0: 'inbox-section' },
    getAttribute(name) { return name === 'data-arg0' ? 'inbox-section' : null; },
  };
  const args = resolve(button, {});
  assert.equal(args.length, 1);
  assert.equal(args[0], button, 'data-arg-types="t" resolves to the element');
});

test('disclosure state toggles aria-expanded and the body visibility together', () => {
  const ocNavApplyDisclosure = loadDisclosure();
  const btn = new FakeButton({ 'data-nav-label': 'Inbox folders', 'aria-expanded': 'false' });
  const panel = new FakePanel('oc-nav-children collapsed');
  panel.hidden = true;

  ocNavApplyDisclosure(btn, panel, true);
  assert.equal(btn.getAttribute('aria-expanded'), 'true');
  assert.equal(panel.classList.contains('collapsed'), false);
  assert.equal(panel.hidden, false);
  assert.equal(btn.getAttribute('aria-label'), 'Hide Inbox folders');

  ocNavApplyDisclosure(btn, panel, false);
  assert.equal(btn.getAttribute('aria-expanded'), 'false');
  assert.equal(panel.classList.contains('collapsed'), true);
  assert.equal(panel.hidden, true);
  assert.equal(btn.getAttribute('aria-label'), 'Show Inbox folders');
});

test('children load lazily only when the section has no data in memory', async () => {
  const ocNavLoadSection = loadLoadSection();
  let loads = 0;
  let inMemory = false;
  const spec = {
    render: () => (inMemory ? '<div class="row">inbox</div>' : null),
    load: async () => { loads++; inMemory = true; },
  };
  let written = '';
  let error = '';

  const ok = await ocNavLoadSection(spec, html => { written = html; }, msg => { error = msg; });

  assert.equal(ok, true);
  assert.equal(loads, 1, 'first expand runs the section loader once');
  assert.match(written, /row/);
  assert.equal(error, '');

  // A second expand re-renders from memory: no second request.
  const again = await ocNavLoadSection(spec, html => { written = html; }, msg => { error = msg; });
  assert.equal(again, true);
  assert.equal(loads, 1, 're-expanding does not refetch');
});

test('a failing section reports inline and leaves its sibling untouched', async () => {
  const ocNavLoadSection = loadLoadSection();
  const results = {};

  const failing = {
    render: () => null,
    load: async () => { throw new Error('HTTP 503'); },
  };
  const healthy = {
    render: () => null,
    load: async () => {},
  };
  healthy.render = () => '<div class="ok">calendar</div>';

  const a = await ocNavLoadSection(failing,
    html => { results.failing = html; },
    msg => { results.failingError = msg; });
  const b = await ocNavLoadSection(healthy,
    html => { results.healthy = html; },
    msg => { results.healthyError = msg; });

  assert.equal(a, false);
  assert.equal(results.failingError, 'HTTP 503');
  assert.equal(results.failing, undefined, 'failed section renders no list');
  assert.equal(b, true);
  assert.match(results.healthy, /calendar/);
  assert.equal(results.healthyError, undefined, 'sibling section is not marked failed');
});

test('calendar children are capped and offer a view-all link', () => {
  const upcoming = Array.from({ length: 7 }, (_, i) => ({
    id: 'e' + i,
    summary: 'Meeting ' + i,
    start: '2026-12-18T0' + i + ':00:00Z',
  }));

  const html = vm.runInNewContext(
    '(' + extractFunction('ocNavCalendarRows') + ')()',
    {
      _calendarData: { upcoming },
      NAV_CALENDAR_UPCOMING_CAP: 5,
      NAV_CHILD_LIMIT_DEFAULT: 8,
      escapeHtml: s => String(s == null ? '' : s),
      calendarFormatTime: iso => 'T:' + iso,
      ocNavChildText: s => '<span class="oc-nav-child-text">' + String(s == null ? '' : s) + '</span>',
      ocNavChildRow: (action, arg, inner) => '<button class="oc-nav-child" data-action="' + action + '" data-arg0="' + arg + '">' + inner + '</button>',
      ocNavChildEmpty: s => '<div class="oc-nav-child-empty">' + s + '</div>',
      ocNavViewAllRow: (section, label) => '<button class="oc-nav-children-viewall" data-action="ocNavigate" data-arg0="' + section + '">' + label + '</button>',
    }
  );

  const meetingRows = (html.match(/class="oc-nav-child"/g) || []).length;
  assert.equal(meetingRows, 5, 'shows exactly the configured cap');
  assert.match(html, /View all upcoming meetings/);
  assert.match(html, /data-arg0="calendar-section"/);
});

test('an open panel is refreshed from memory when its data moves, and left alone otherwise', () => {
  const context = { exports: {} };
  const panels = {
    'inbox-section': { hidden: false, innerHTML: '<div>old</div>' },
    'calendar-section': { hidden: true, innerHTML: '<div>closed</div>' },
    'customers-section': { hidden: false, innerHTML: '<div>same</div>' },
  };
  let loads = 0;
  const source = [
    'var OC_NAV_CHILDREN = {',
    "  'inbox-section': { load: function() { loads++; }, render: function() { return '<div>new</div>'; } },",
    "  'calendar-section': { load: function() { loads++; }, render: function() { return '<div>never</div>'; } },",
    "  'customers-section': { load: function() { loads++; }, render: function() { return '<div>same</div>'; } },",
    "  'repos-section': { load: function() { loads++; }, render: function() { return null; } },",
    '};',
    "var _navChildrenState = { 'inbox-section': { error: 'stale', loading: false }, 'calendar-section': { error: '', loading: false }, 'customers-section': { error: '', loading: false } };",
    'function ocNavChildrenEl(section) { return panels[section] || null; }',
    extractFunction('ocNavPanelHasFocus'),
    extractFunction('ocNavRefreshOpenChildren'),
    'exports.refresh = ocNavRefreshOpenChildren;',
    'exports.state = _navChildrenState;',
  ].join('\n');
  vm.runInNewContext(source, Object.assign(context, { panels, loads }));
  // The bundle only arms the timer when a window exists; the extracted
  // function itself must be callable without one.
  context.exports.refresh();

  assert.equal(panels['inbox-section'].innerHTML, '<div>new</div>', 'open panel picks up the new rows');
  assert.equal(context.exports.state['inbox-section'].error, '', 'a successful refresh clears the stale error');
  assert.equal(panels['calendar-section'].innerHTML, '<div>closed</div>', 'a collapsed panel is not rendered');
  assert.equal(panels['customers-section'].innerHTML, '<div>same</div>', 'unchanged markup is not rewritten');
  assert.equal(context.loads, 0, 'refresh never runs a loader');
});

test('projects children carry the FrontendRepo handle, not an owner/repo pair', () => {
  const html = vm.runInNewContext(
    '(' + extractFunction('ocNavProjectsRows') + ')()',
    {
      window: { _lastStatus: { repos: [{ name: 'hive', full: 'hivecommons/hive' }, { name: 'crux' }] } },
      NAV_CHILD_LIMIT_DEFAULT: 8,
      ocNavChildText: s => '<span class="oc-nav-child-text">' + String(s == null ? '' : s) + '</span>',
      ocNavChildRow: (action, arg, inner, title) => '<button class="oc-nav-child" title="' + title + '">' + inner + '</button>',
      ocNavChildEmpty: s => '<div class="oc-nav-child-empty">' + s + '</div>',
      ocNavViewAllRow: () => '',
    }
  );
  assert.match(html, /title="hivecommons\/hive"/, 'full handle is used when present');
  assert.match(html, /title="crux"/, 'name is the fallback');
  assert.doesNotMatch(html, /title="\/"/, 'no entry renders as a bare slash');
});

test('contributors and inception report no data until their first load completes', () => {
  const contributors = (loaded) => vm.runInNewContext(
    '(' + extractFunction('ocNavContributorsRows') + ')()',
    {
      _cachedContributors: [],
      _contributorsLoaded: loaded,
      ocNavChildEmpty: s => 'EMPTY:' + s,
    }
  );
  assert.equal(contributors(false), null, 'an unfilled roster triggers the lazy load');
  assert.match(contributors(true), /^EMPTY:/, 'a loaded, empty roster shows the empty state');

  const sessions = (loaded) => vm.runInNewContext(
    '(' + extractFunction('ocNavSessionsRows') + ')()',
    {
      _sessionsData: { enabled: false, sessions: [] },
      _sessionsLoaded: loaded,
      ocNavChildEmpty: s => 'EMPTY:' + s,
    }
  );
  assert.equal(sessions(false), null, 'the initial sessions record triggers the lazy load');
  assert.match(sessions(true), /^EMPTY:/, 'a loaded, empty session list shows the empty state');
});

test('the refresh tick leaves a panel alone while it holds keyboard focus', () => {
  const focused = {};
  const panels = {
    'inbox-section': { hidden: false, innerHTML: '<div>old</div>', contains: el => el === focused },
    'calendar-section': { hidden: false, innerHTML: '<div>old</div>', contains: () => false },
  };
  const context = { exports: {}, panels, document: { activeElement: focused } };
  const source = [
    'var OC_NAV_CHILDREN = {',
    "  'inbox-section': { render: function() { return '<div>new</div>'; } },",
    "  'calendar-section': { render: function() { return '<div>new</div>'; } },",
    '};',
    "var _navChildrenState = { 'inbox-section': { error: '', loading: false }, 'calendar-section': { error: '', loading: false } };",
    'function ocNavChildrenEl(section) { return panels[section] || null; }',
    extractFunction('ocNavPanelHasFocus'),
    extractFunction('ocNavRefreshOpenChildren'),
    'exports.refresh = ocNavRefreshOpenChildren;',
  ].join('\n');
  vm.runInNewContext(source, context);
  context.exports.refresh();
  assert.equal(panels['inbox-section'].innerHTML, '<div>old</div>', 'the focused panel is not rewritten');
  assert.equal(panels['calendar-section'].innerHTML, '<div>new</div>', 'an unfocused sibling still refreshes');
});
