// The Inception (spek) nav entry shows a "live" badge while a jam session is
// running. The badge is painted from the sessions list the section already
// polls (no second poll), so active-premise detection lives in one pure helper
// and one DOM updater. Helpers are cut out of the generated dashboard so the
// tests run the shipped code. Run: node --test src/pkg/dashboard/*.test.js
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');
const start = html.indexOf('const SESSIONS_API');
const end = html.indexOf('// ── Storage conveniences');
assert.ok(start >= 0 && end > start, 'sessions helper block not found in index.html');
const names = ['sessionsIsLive', 'sessionsNavLiveState', 'sessionsApplyNavLive'];
const h = new Function('window', html.slice(start, end) + '\nreturn {' + names.join(',') + '};')({});

const S = (id, group, status) => ({ id, name: id, group, status: status || 'running' });

function fakeNav() {
  const badge = { hidden: true };
  const classes = new Set();
  return {
    badge,
    classes,
    attrs: {},
    querySelector(sel) { return sel === '.oc-nav-live' ? badge : null; },
    classList: {
      toggle(name, force) {
        const on = force === undefined ? !classes.has(name) : !!force;
        if (on) classes.add(name); else classes.delete(name);
        return on;
      },
    },
    setAttribute(n, v) { this.attrs[n] = String(v); },
    getAttribute(n) { return Object.prototype.hasOwnProperty.call(this.attrs, n) ? this.attrs[n] : null; },
    removeAttribute(n) { delete this.attrs[n]; },
  };
}

test('a running or preparing jam session is live', () => {
  assert.deepStrictEqual(h.sessionsNavLiveState([S('a', 'meetings', 'running')]), { live: true, count: 1 });
  assert.deepStrictEqual(h.sessionsNavLiveState([S('a', 'meetings', 'preparing')]), { live: true, count: 1 });
  assert.deepStrictEqual(h.sessionsNavLiveState([S('a', 'meetings'), S('b', 'meetings', 'preparing')]), { live: true, count: 2 });
});

test('no jam session means nothing live', () => {
  assert.deepStrictEqual(h.sessionsNavLiveState([]), { live: false, count: 0 });
  assert.deepStrictEqual(h.sessionsNavLiveState(undefined), { live: false, count: 0 });
  // An ended jam session, and any ordinary session even in the same group name,
  // do not light the badge while not running.
  assert.deepStrictEqual(h.sessionsNavLiveState([S('a', 'meetings', 'ended')]), { live: false, count: 0 });
  assert.deepStrictEqual(h.sessionsNavLiveState([S('a', '', 'running'), S('b', 'spek', 'running')]), { live: false, count: 0 });
});

test('the nav entry shows the live badge only while a jam session runs', () => {
  const nav = fakeNav();
  assert.strictEqual(h.sessionsApplyNavLive([S('a', 'meetings', 'running')], nav), true);
  assert.strictEqual(nav.badge.hidden, false, 'the badge is visible while a jam session runs');
  assert.ok(nav.classes.has('oc-nav-item--live'), 'the nav item carries the live class');
  assert.match(nav.attrs['aria-label'] || '', /jam session is running/);
});

test('the nav entry looks as it does today when no jam session runs', () => {
  const nav = fakeNav();
  assert.strictEqual(h.sessionsApplyNavLive([S('a', '', 'running')], nav), false);
  assert.strictEqual(nav.badge.hidden, true, 'no badge when no jam session is active');
  assert.ok(!nav.classes.has('oc-nav-item--live'));
  assert.strictEqual(nav.attrs['aria-label'], undefined, 'no aria-label override when nothing is live');
  // Going live then quiet hides the badge again.
  h.sessionsApplyNavLive([S('a', 'meetings', 'running')], nav);
  h.sessionsApplyNavLive([], nav);
  assert.strictEqual(nav.badge.hidden, true);
  assert.ok(!nav.classes.has('oc-nav-item--live'));
  assert.strictEqual(nav.attrs['aria-label'], undefined);
});

test('the sidebar carries the hidden live badge and the poll paints it', () => {
  assert.match(html, /class="oc-nav-live"[^>]*aria-label="A jam session is running"[^>]*hidden/, 'the Inception nav entry ships a hidden, labelled live badge');
  assert.match(html, /sessionsApplyNavLive\(_sessionsData\.sessions\);/, 'the shared sessions poll paints the nav badge');
});
