// The left menu's Clanker rows are one line per PERSON + ROLE: a contributor
// running several relay instances of the same role must not repeat the same
// row N times. The row keeps the single-instance markup and classes, adds a
// "×N" suffix only for a group, names every relay id in its hover oldest
// first, and never becomes an activation target. "All agents (n)" keeps its
// existing instance-count semantics.
//
// Executes the shipped ocUpdateSidebarAgents from the generated dashboard
// bundle against a tiny fake DOM; no browser or Go process is started.
const { test } = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');
const source = fs.readFileSync(path.join(__dirname, 'static-src', 'js', 'sidebar.js'), 'utf8');

function extractFunction(text, name) {
  const start = text.indexOf('function ' + name + '(');
  assert.notEqual(start, -1, `${name} function exists`);
  const brace = text.indexOf('{', start);
  let depth = 0;
  for (let i = brace; i < text.length; i++) {
    const ch = text[i];
    if (ch === '{') depth++;
    if (ch === '}') depth--;
    if (depth === 0) return text.slice(start, i + 1);
  }
  throw new Error(`unterminated ${name}`);
}

function esc(s) {
  return String(s == null ? '' : s).replace(/[&<>"']/g, c => (
    { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]
  ));
}

// Renders the section for a clanker roster and returns the tree HTML plus the
// "(n)" count the section wrote.
function render(clankerAgents) {
  const els = {};
  const el = id => (els[id] || (els[id] = {
    id, innerHTML: '', textContent: '', dataset: {},
    classList: { add() {}, remove() {}, toggle() {}, contains() { return false; } },
    querySelectorAll() { return []; },
  }));
  const ctx = {
    window: { _lastAgents: [], _lastDoctors: [], _lastClankerAgents: clankerAgents },
    document: { getElementById: id => el(id) },
    localStorage: { getItem() { return null; }, setItem() {} },
    esc,
    escapeHtml: esc,
    safeJsonParse: (s, d) => { try { return JSON.parse(s); } catch (e) { return d; } },
    _sidebarAgents: () => [],
    _sidebarBuildGroups: () => [{ name: null, agents: [] }],
    agentQueueEffectRenderChips() {},
    agentQueueEffectApplyFilter() {},
    _sidebarAttachDragHandlers() {},
    ocRefreshDrainState() {},
    ocUpdateSidebarDoctors() {},
    navGroupsRefresh() {},
    // avatarImg/ghAvatarURL are present so the login face path is exercised,
    // but the markup is irrelevant to these assertions.
    avatarImg: () => '<img class="oc-avatar">',
    ghAvatarURL: login => 'https://avatars.example/' + login,
  };
  ctx.window.document = ctx.document;
  vm.runInNewContext([
    extractFunction(html, '_clankerGroupKey'),
    extractFunction(html, '_clankerSinceMs'),
    extractFunction(html, '_clankerRowGroups'),
    extractFunction(html, 'ocUpdateSidebarAgents'),
    'const OC_NAV_AVATAR_PX = 18;',
    'ocUpdateSidebarAgents();',
  ].join('\n'), ctx);
  return { body: els['oc-agent-tree'].innerHTML, count: els['oc-agent-tree-count'].textContent };
}

function rows(body) {
  // A hover may carry literal newlines, so rows are delimited by their end,
  // not by line breaks.
  return body.match(/<div class="oc-nav-item oc-clanker-agent"[\s\S]*?ClankeR<\/span><\/div>/g) || [];
}

function titleOf(row) {
  const m = / title="([^"]*)"/.exec(row);
  assert.ok(m, 'row carries a title: ' + row);
  return m[1].replace(/&quot;/g, '"').replace(/&#39;/g, "'").replace(/&amp;/g, '&');
}

// A relay instance as /api/status reports it. `since` is RFC3339.
function clanker(login, role, id, since) {
  return { login, role, contributorId: id, since, admitted: true };
}

test('seven instances of one role collapse to one row with a ×7 suffix', () => {
  const seven = [1, 2, 3, 4, 5, 6, 7].map(i => clanker('clubanderson', 'scanner', 'c-0' + i, `2026-12-1${i}T00:00:00Z`));
  const { body, count } = render(seven.concat([clanker('kellyaa', 'scanner', 'c-k1', '2026-12-10T00:00:00Z')]));
  const lines = rows(body);
  assert.equal(lines.length, 2, 'one line per person+role: ' + body);
  assert.match(lines[0], /×7/, 'the clubanderson group carries the instance count');
  assert.match(lines[0], /@clubanderson/);
  assert.match(lines[1], /@kellyaa/);
  assert.doesNotMatch(lines[1], /×/, 'a single instance has no count suffix');
  assert.match(lines[1], /ClankeR<\/span><\/div>$/, 'the ClankeR badge stays the last element');
  // The section count is unchanged: it counts instances, not groups.
  assert.equal(count, '(8)', 'All agents (n) keeps counting represented instances');
});

test('the grouped hover lists every member relay id, oldest first', () => {
  // Deliberately out of order; the sort is by connection time, not position.
  const instances = [
    clanker('clubanderson', 'scanner', 'c-late', '2026-12-17T10:00:00Z'),
    clanker('clubanderson', 'scanner', 'c-first', '2026-12-10T08:00:00Z'),
    clanker('clubanderson', 'scanner', 'c-mid', '2026-12-14T12:00:00Z'),
  ];
  const [row] = rows(render(instances).body);
  const title = titleOf(row);
  assert.match(title, /^scanner is running in clubanderson's ClankeR/);
  assert.ok(title.includes('c-first, c-mid, c-late'), 'oldest first: ' + title);
  assert.match(title, /3 relay instances, oldest first:/);
});

test('a missing since does not lose its relay id or break the row', () => {
  const instances = [
    clanker('clubanderson', 'scanner', 'c-new', '2026-12-17T10:00:00Z'),
    { login: 'clubanderson', role: 'scanner', contributorId: 'c-no-since', admitted: true },
    { login: 'clubanderson', role: 'scanner', admitted: true },
  ];
  const [row] = rows(render(instances).body);
  const title = titleOf(row);
  assert.match(title, /3 relay instances, oldest first:/);
  assert.ok(title.includes('c-new, c-no-since, (relay id unavailable)'), title);
});

test('a single instance keeps the existing row markup and classes', () => {
  const { body } = render([clanker('kellyaa', 'scanner', 'c-k1', '2026-12-10T00:00:00Z')]);
  const [row] = rows(body);
  assert.match(row, /class="oc-nav-item oc-clanker-agent"/);
  assert.match(row, /data-clanker-agent="scanner:kellyaa"/);
  assert.match(row, /data-clanker-contributor="c-k1"/);
  assert.match(row, /class="oc-clanker-owner">@kellyaa</);
  assert.match(row, /class="oc-runner-badge" role="img" aria-label="Runs in a ClankeR">ClankeR</);
  assert.doesNotMatch(row, /oc-clanker-count/, 'no count suffix for one instance');
  assert.doesNotMatch(row, /data-clanker-count/);
  const title = titleOf(row);
  assert.match(title, /\(c-k1\)$/, 'the single relay id stays in the hover');
  assert.doesNotMatch(title, /relay instances/);
});

test('different logins and roles group independently', () => {
  const roster = [
    clanker('alice', 'scanner', 'c-a1', '2026-12-10T00:00:00Z'),
    clanker('alice', 'scanner', 'c-a2', '2026-12-11T00:00:00Z'),
    clanker('alice', 'reviewer', 'c-a3', '2026-12-12T00:00:00Z'),
    clanker('bob', 'scanner', 'c-b1', '2026-12-13T00:00:00Z'),
  ];
  const { body, count } = render(roster);
  const lines = rows(body);
  assert.equal(lines.length, 3);
  assert.match(lines[0], /data-clanker-agent="scanner:alice"/);
  assert.match(lines[0], /×2/);
  assert.match(lines[1], /data-clanker-agent="reviewer:alice"/);
  assert.doesNotMatch(lines[1], /×/);
  assert.match(lines[2], /data-clanker-agent="scanner:bob"/);
  assert.equal(count, '(4)');
});

test('a grouped row is not an activation target', () => {
  const [row] = rows(render([
    clanker('clubanderson', 'scanner', 'c-1', '2026-12-10T00:00:00Z'),
    clanker('clubanderson', 'scanner', 'c-2', '2026-12-11T00:00:00Z'),
  ]).body);
  assert.doesNotMatch(row, /data-action/, 'no action is silently broadened to every instance');
  assert.doesNotMatch(row, /role="button"|tabindex=/);
});

test('malformed entries render without throwing', () => {
  const { body } = render([{}, { login: 'carol' }, { role: 'scanner' }, null]);
  // Missing login+role fold into one safe group; the named partials stay rows.
  const lines = rows(body);
  assert.ok(lines.length >= 1 && lines.length <= 3, 'no crash, bounded rows: ' + body);
  assert.ok(body.includes('ClankeR'));
});

test('the shipped source and the generated bundle carry the same helpers', () => {
  for (const name of ['_clankerGroupKey', '_clankerSinceMs', '_clankerRowGroups']) {
    assert.equal(extractFunction(html, name), extractFunction(source, name), `${name} is in sync`);
  }
});
