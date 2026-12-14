// Sessions queue panel: a queued send the hive dropped or failed to type
// (queue.undelivered, #23430) is shown with its reason and toasted once,
// instead of the row vanishing like a delivery. Helpers are cut out of the
// generated dashboard so the tests run the shipped code.
// Run: node --test src/pkg/dashboard/*.test.js
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');
const start = html.indexOf('const SESSIONS_API');
const end = html.indexOf('// ── Storage conveniences');
assert.ok(start >= 0 && end > start, 'sessions helper block not found in index.html');
const h = new Function('window', html.slice(start, end) + '\nreturn { sessionsUndeliveredText, sessionsUndeliveredToasts };')({});

const dropped = { id: '1', user: 'rita', bytes: 2048, submit: true, outcome: 'dropped', reason: 'no idle prompt before the deadline', mine: true };
const failed = { id: '2', user: 'ray', bytes: 10, submit: false, outcome: 'failed', reason: 'typing it into the terminal failed', mine: false };

test('an undelivered send says whether it was dropped or failed, and why', () => {
  assert.strictEqual(h.sessionsUndeliveredText(dropped), 'Dropped: send and run · 2 KiB (no idle prompt before the deadline)');
  assert.match(h.sessionsUndeliveredText(failed), /^Not delivered: send · 10 bytes \(typing it into the terminal failed\)$/);
  assert.match(h.sessionsUndeliveredText({}), /^Not delivered: send/);
});

test('only your own undelivered sends are toasted, and each only once', () => {
  const seen = {};
  const sessions = [{ id: 's1', name: 'spec it', queue: { items: [], undelivered: [dropped, failed] } }, { id: 's2', queue: {} }, null];
  const first = h.sessionsUndeliveredToasts(sessions, seen);
  assert.strictEqual(first.length, 1);
  assert.match(first[0], /^Dropped: .* in spec it\. Send it again if it is still needed\.$/);
  assert.deepStrictEqual(h.sessionsUndeliveredToasts(sessions, seen), [], 'a polled list does not toast again');
  assert.deepStrictEqual(h.sessionsUndeliveredToasts(undefined, seen), []);
  assert.match(html, /sessionsUndeliveredToasts\(_sessionsData\.sessions, _sessionsUndeliveredSeen\)\.forEach\(function\(msg\) \{ showToast\(msg, 'error'\); \}\)/, 'loadSessions toasts new undelivered sends as errors');
});

test('the queue panel lists undelivered sends even when nothing is queued', () => {
  const js = html.slice(html.indexOf('function sessionsQueueHtml('), html.indexOf('function sessionsInputBarHtml('));
  assert.match(js, /if \(!items\.length && !undelivered\.length\) return/, 'the panel stays visible while something was not delivered');
  assert.match(js, /sessions-queue-undelivered[^]*sessionsUndeliveredText\(u\)/);
  assert.doesNotMatch(js, /u\.text/, 'the panel never renders text (the server does not send it)');
  const css = html.slice(html.indexOf('.sessions-queue-state {'), html.indexOf('.sessions-queue-item .hv-btn'));
  assert.match(css, /\.sessions-queue-undelivered \.sessions-queue-state \{ color: var\(--red\); \}/);
});
