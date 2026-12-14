// Sessions: archiving a finished session (#23858). An archived session leaves
// the strip and its group heading for the "Archived (N)" expander, keeps its
// group for Unarchive, and is offered only once it has ended or failed. These
// tests drive the shipped code cut out of the generated dashboard.
// Run: node --test src/pkg/dashboard/*.test.js
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');
const helpersStart = html.indexOf('const SESSIONS_API');
const helpersEnd = html.indexOf('// ── Storage conveniences');
assert.ok(helpersStart >= 0 && helpersEnd > helpersStart, 'sessions helper block not found in index.html');
const archiveStart = html.indexOf('// ── Archive ──');
const archiveEnd = html.indexOf('// ── Close and delete ──');
assert.ok(archiveStart > helpersEnd && archiveEnd > archiveStart, 'archive block not found in index.html');
const slice = (from, to) => {
  const a = html.indexOf(from);
  const b = html.indexOf(to, a);
  assert.ok(a >= 0 && b > a, from + ' not found in index.html');
  return html.slice(a, b);
};
const archivedHtml = slice('function sessionsArchivedHtml(', 'function sessionsTabsHtml(');
const itemHtml = slice('function sessionsArchiveItemHtml(', '// The pending Send queue');
const esc = (s) => String(s == null ? '' : s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;').replace(/'/g, '&#39;');

function load(sessions, api) {
  const toasts = [];
  const calls = [];
  const stored = {};
  const state = { loads: 0 };
  const body = html.slice(helpersStart, helpersEnd) + '\n' + archivedHtml + '\n' + itemHtml + '\n' + html.slice(archiveStart, archiveEnd)
    + '\nreturn { sessionsIsArchived, sessionsCanArchive, sessionsSplitArchived, sessionsTabOrder, sessionsPickSelected, sessionsGroupSessions,'
    + ' sessionsArchivedHtml, sessionsArchiveItemHtml, sessionsArchive, sessionsUnarchive,'
    + ' setData: (d) => { _sessionsData = d; }, select: (id) => { _sessionsSelected = id; }, selected: () => _sessionsSelected };';
  const fn = new Function('window', 'esc', 'showToast', 'sessionsApi', 'loadSessions', 'sessionsStoreSet', 'sessionsTabHtml', body);
  const h = fn({}, esc,
    (msg, type) => toasts.push({ msg, type }),
    (p, method, b) => { calls.push([p, method, b]); return api(p, method, b); },
    () => { state.loads++; return Promise.resolve(); },
    (k, v) => { stored[k] = v; },
    (s) => '<tab ' + s.id + '>');
  h.setData({ enabled: true, sessions: sessions, vendors: [], limits: {}, workspace: {} });
  return { h, toasts, calls, stored, state };
}

const S = (id, group, status, extra) => Object.assign({ id, name: 'name-' + id, group, vendor: 'claude', status: status || 'ended' }, extra || {});

test('archived sessions leave their groups; a group with only archived sessions goes away', () => {
  const { h } = load([]);
  const list = [S('a', 'rfc'), S('b', 'rfc', 'ended', { archived_at: '2026-12-01T00:00:00Z' }), S('c', 'done', 'failed', { archived_at: '2026-12-02T00:00:00Z' }), S('d', '', 'running')];
  const split = h.sessionsSplitArchived(list);
  assert.deepStrictEqual(split.active.map((s) => s.id), ['a', 'd']);
  assert.deepStrictEqual(split.archived.map((s) => s.id), ['b', 'c']);
  assert.deepStrictEqual(h.sessionsGroupSessions(split.active).map((g) => g.label), ['rfc', 'Ungrouped'], 'the "done" group had only an archived session');
  // Arrow keys skip archived tabs unless the expander is open (or one is selected).
  assert.deepStrictEqual(h.sessionsTabOrder(list, {}, 'a', false), ['a', 'd']);
  assert.deepStrictEqual(h.sessionsTabOrder(list, {}, 'c', false), ['a', 'd', 'c']);
  assert.deepStrictEqual(h.sessionsTabOrder(list, {}, 'a', true), ['a', 'd', 'b', 'c']);
  // With nothing wanted, the first pick is never an archived session.
  assert.strictEqual(h.sessionsPickSelected([S('b', '', 'ended', { archived_at: 'x' }), S('a', '')], ''), 'a');
  assert.strictEqual(h.sessionsPickSelected([S('b', '', 'ended', { archived_at: 'x' })], 'b'), 'b', 'an archived session can still be opened');
});

test('the Archived (N) expander lists archived tabs when open, only the selected one when closed', () => {
  const { h } = load([]);
  const archived = [S('b', 'rfc', 'ended', { archived_at: 'x' }), S('c', '', 'failed', { archived_at: 'y' })];
  assert.strictEqual(h.sessionsArchivedHtml([], true, ''), '', 'no archived sessions, no expander');
  const closed = h.sessionsArchivedHtml(archived, false, '');
  assert.match(closed, /Archived \(2\)/);
  assert.match(closed, /aria-expanded="false" data-action="sessionsToggleArchived"/);
  assert.doesNotMatch(closed, /<tab /);
  assert.match(h.sessionsArchivedHtml(archived, false, 'c'), /<tab c>/);
  const open = h.sessionsArchivedHtml(archived, true, '');
  assert.match(open, /aria-expanded="true"/);
  assert.match(open, /<tab b><tab c>/);
  assert.doesNotMatch(open, /<details/, 'an open <details> would freeze the strip region');
});

test('the menu offers Archive only for ended or failed sessions, and Unarchive once archived', () => {
  const { h } = load([]);
  assert.strictEqual(h.sessionsArchiveItemHtml(S('a', 'rfc', 'running')), '');
  assert.strictEqual(h.sessionsArchiveItemHtml(S('a', 'rfc', 'preparing')), '');
  assert.strictEqual(h.sessionsArchiveItemHtml(S('a', 'rfc', 'deleting')), '');
  assert.match(h.sessionsArchiveItemHtml(S('a', 'rfc', 'ended')), /data-action="sessionsArchive" data-arg0="a"[^>]*>Archive</);
  assert.match(h.sessionsArchiveItemHtml(S('a', 'rfc', 'failed')), /data-action="sessionsArchive"/);
  assert.match(h.sessionsArchiveItemHtml(S('a', 'rfc', 'ended', { archived_at: 'x' })), /data-action="sessionsUnarchive" data-arg0="a" title="Put this session back in rfc">Unarchive</);
  const head = slice('function sessionsHeaderHtml(', 'function sessionsArchiveItemHtml(');
  assert.match(head, /Change group<\/button>'\s*\+ sessionsArchiveItemHtml\(s\)/, 'Archive sits next to Rename and Change group');
  assert.match(head, /SESSIONS_STATUS_ENDED\) closeItem = [^\n]*Delete session/, 'Delete stays in the menu, archived or not');
});

test('Archive PATCHes archived:true and moves the view off the archived tab; Unarchive keeps it', async () => {
  const sessions = [S('a', 'rfc'), S('b', '', 'running')];
  const env = load(sessions, () => Promise.resolve({ ok: true }));
  env.h.select('a');
  await env.h.sessionsArchive('a');
  assert.deepStrictEqual(env.calls, [['/a', 'PATCH', { archived: true }]]);
  assert.strictEqual(env.h.selected(), 'b', 'the archived tab gives way to a live one');
  assert.strictEqual(env.stored['hive.sessions.selected'], 'b');
  assert.strictEqual(env.state.loads, 1);
  assert.match(env.toasts[0].msg, /Archived name-a; it is listed under Archived/);

  const env2 = load([S('a', 'rfc', 'ended', { archived_at: 'x' })], () => Promise.resolve({ ok: true }));
  env2.h.select('a');
  await env2.h.sessionsUnarchive('a');
  assert.deepStrictEqual(env2.calls, [['/a', 'PATCH', { archived: false }]]);
  assert.strictEqual(env2.h.selected(), 'a');
  assert.match(env2.toasts[0].msg, /Moved name-a back to rfc/);
});

test('a refused archive says why and changes nothing', async () => {
  const env = load([S('a', 'rfc')], () => Promise.reject(new Error('only an ended or failed session can be archived')));
  env.h.select('a');
  await env.h.sessionsArchive('a');
  assert.strictEqual(env.h.selected(), 'a');
  assert.strictEqual(env.state.loads, 0);
  assert.deepStrictEqual(env.toasts, [{ msg: 'Could not archive name-a: only an ended or failed session can be archived', type: 'error' }]);
});
