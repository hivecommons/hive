// Sessions: getting text out of a running session (#23444). A plain drag in
// the live terminal is the CLI's own selection, which never reaches the
// viewer's clipboard (sessions keep tmux set-clipboard off), so the pane says
// what does work and offers the scrollback as plain text. These tests drive
// the shipped code (cut out of the generated dashboard) with fakes for the
// API, the text viewer and the toast.
// Run: node --test src/pkg/dashboard/*.test.js
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');
// Markers like "// ── Rendering ──" recur in other sections, so every search
// starts at the sessions section.
const sectionStart = html.indexOf('const SESSIONS_API');
function block(from, to) {
  const start = html.indexOf(from, sectionStart);
  const end = html.indexOf(to, start);
  assert.ok(start >= 0 && end > start, from + ' block not found in index.html');
  return html.slice(start, end);
}
const helpers = block('const SESSIONS_API', '// ── Storage conveniences');
const rendering = block('// ── Rendering ──', '// ── Terminal iframe');
const scrollback = block('// ── Scrollback view', '// ── Actions');

const escapeHtml = (v) => String(v).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;').replace(/'/g, '&#39;');

function load(sessions, api) {
  const toasts = [];
  const calls = [];
  const viewed = [];
  const body = helpers + '\n' + rendering + '\n' + scrollback
    + '\nreturn { sessionsViewText, sessionsCopyHintHtml, setData: (d) => { _sessionsData = d; } };';
  const fn = new Function('window', 'esc', 'showToast', 'sessionsApi', 'hiveExportViewer', body);
  const h = fn({}, escapeHtml,
    (msg, type) => toasts.push({ msg, type }),
    (p, method) => { calls.push([p, method]); return api(p, method); },
    (opts) => viewed.push(opts));
  h.setData({ enabled: true, sessions: sessions, vendors: [], limits: {}, workspace: {} });
  return { h, toasts, calls, viewed };
}

const S = (id, extra) => Object.assign({ id, name: 'name-' + id, group: '', vendor: 'claude', status: 'running' }, extra || {});

test('View as text opens the whole scrollback the API allows as plain text', async () => {
  const env = load([S('a b')], () => Promise.resolve({ ok: true, lines: ['# Spec', '', 'line 3'] }));
  await env.h.sessionsViewText('a b');
  assert.deepStrictEqual(env.calls, [['/a%20b/log?lines=5000', 'GET']], 'asks for the server maximum, id escaped');
  assert.strictEqual(env.viewed.length, 1);
  assert.strictEqual(env.viewed[0].text, '# Spec\n\nline 3');
  assert.strictEqual(env.viewed[0].title, 'Session name-a b as text');
  assert.match(env.viewed[0].note, /last 3 lines/);
  assert.deepStrictEqual(env.toasts, []);
});

test('View as text on an empty session says so instead of opening a blank view', async () => {
  const env = load([S('a')], () => Promise.resolve({ ok: true, lines: [] }));
  await env.h.sessionsViewText('a');
  assert.strictEqual(env.viewed[0].text, '(no output yet)');
});

test('a failed read is reported, and nothing opens', async () => {
  const env = load([S('a')], () => Promise.reject(new Error('could not read the session log')));
  await env.h.sessionsViewText('a');
  assert.deepStrictEqual(env.viewed, []);
  assert.deepStrictEqual(env.toasts, [{ msg: 'Could not load the text of session name-a: could not read the session log', type: 'error' }]);
});

test('a session no longer listed opens nothing and calls nothing', async () => {
  const env = load([S('a')], () => { throw new Error('must not be called'); });
  await env.h.sessionsViewText('gone');
  assert.deepStrictEqual(env.calls, []);
  assert.deepStrictEqual(env.viewed, []);
});

test('the live terminal pane names the modifier keys and offers View as text for that session', () => {
  const env = load([], () => Promise.resolve({}));
  const hint = env.h.sessionsCopyHintHtml(S('x"y'));
  assert.match(hint, /hold Shift \(Option ⌥ on macOS\) while you drag/);
  assert.match(hint, /Ctrl\+Shift\+C \(⌘C on macOS\)/);
  assert.match(hint, /data-action="sessionsViewText" data-arg0="x&quot;y"/, 'the id is escaped into the attribute');
});
