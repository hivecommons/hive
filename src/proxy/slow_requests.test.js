// hivecommons/hive#28839 — the auth proxy keeps the dashboard's slowest
// requests, with the proxy's, the hop's and the Go API's share of each, so the
// next slow spell is on record without anybody watching. Unit tests only:
// nothing here starts a process.

import { strict as assert } from 'assert';
import fs from 'fs';
import os from 'os';
import path from 'path';
import {
  SLOW_REQUESTS_FILE,
  createSlowRequestRecorder,
  parseServerTiming,
} from './slow_requests.js';
import { createRequestLogger } from './request_log.js';

let failures = 0;
async function test(name, fn) {
  try {
    await fn();
    console.log(`  ok  ${name}`);
  } catch (err) {
    failures++;
    console.error(`  FAIL ${name}\n${err && err.stack}`);
  }
}

function tempFile() {
  return path.join(fs.mkdtempSync(path.join(os.tmpdir(), 'proxy-slow-requests-')), SLOW_REQUESTS_FILE);
}

const T0 = Date.parse('2026-12-31T12:00:00Z');

function rec(id, durationMs, extra = {}) {
  return {
    time: new Date(T0).toISOString(), level: 'info', msg: 'request', id,
    method: 'GET', path: '/api/breaker', status: 200, duration_ms: durationMs, auth: 'ok', ...extra,
  };
}

await test('parseServerTiming reads app and queue and ignores the rest', () => {
  assert.deepEqual(parseServerTiming('app;dur=12.5, queue;dur=0.3'), { appMs: 12.5, queueMs: 0.3 });
  assert.deepEqual(parseServerTiming(['dashboard_config_backends;dur=4', 'app;dur=1.0']), { appMs: 1 });
  assert.deepEqual(parseServerTiming('app;desc="x";dur=7'), { appMs: 7 });
  assert.deepEqual(parseServerTiming('app;dur=-1, queue;dur=abc'), {});
  assert.deepEqual(parseServerTiming(undefined), {});
});

await test('keeps only the slowest requests over the floor, slowest first', () => {
  const lines = [];
  const r = createSlowRequestRecorder({ keep: 3, minMs: 100, now: () => T0, emit: (l) => lines.push(l) });
  assert.equal(r.observe(rec('fast', 99)), false);
  for (const [id, ms] of [['a', 400], ['b', 200], ['c', 300], ['d', 150], ['e', 500]]) r.observe(rec(id, ms));
  assert.deepEqual(r.list().map((e) => e.id), ['e', 'a', 'c']);
  // Each request that entered the list printed one warn line; d (150) was
  // no slower than the full list's fastest entry (b, 200), so it did not.
  assert.deepEqual(lines.map((l) => JSON.parse(l).id), ['a', 'b', 'c', 'e']);
  const line = JSON.parse(lines[0]);
  assert.equal(line.level, 'warn');
  assert.equal(line.msg, 'slow request');
  assert.ok(lines[0].startsWith('{"time":"'), 'time leads, like every leveled line');
});

await test('an entry keeps the timings and nothing outside the record fields', () => {
  const r = createSlowRequestRecorder({ minMs: 1, now: () => T0, emit: () => {} });
  r.observe(rec('x', 5000, {
    accept_ms: 1, forward_ms: 2, upstream_ms: 4990, queue_ms: 0, app_ms: 3, secret: 'nope',
  }));
  assert.deepEqual(r.list()[0], {
    time: new Date(T0).toISOString(), id: 'x', method: 'GET', path: '/api/breaker', status: 200,
    auth: 'ok', duration_ms: 5000, accept_ms: 1, forward_ms: 2, upstream_ms: 4990, queue_ms: 0, app_ms: 3,
  });
});

await test('the list is written 0600 and survives a restart; old entries age out', () => {
  const file = tempFile();
  const first = createSlowRequestRecorder({ file, minMs: 1, now: () => T0, emit: () => {} });
  first.observe(rec('kept', 4000));
  assert.equal(fs.statSync(file).mode & 0o777, 0o600);
  const again = createSlowRequestRecorder({ file, minMs: 1, now: () => T0 + 1000, emit: () => {} });
  assert.deepEqual(again.list().map((e) => e.id), ['kept']);
  const later = createSlowRequestRecorder({
    file, minMs: 1, maxAgeMs: 60_000, now: () => T0 + 120_000, emit: () => {},
  });
  assert.deepEqual(later.list(), []);
});

await test('an unreadable list starts empty instead of failing', () => {
  const file = tempFile();
  fs.writeFileSync(file, 'not json');
  const r = createSlowRequestRecorder({ file, now: () => T0, emit: () => {} });
  assert.deepEqual(r.list(), []);
});

await test('the request record carries upstream_ms, queue_ms and app_ms and feeds onRecord', () => {
  const lines = [];
  const seen = [];
  let clock = 1000;
  const log = createRequestLogger({ emit: (l) => lines.push(l), now: () => clock, newId: () => 'id1', onRecord: (r) => seen.push(r) });
  const handlers = {};
  const req = { method: 'GET', url: '/api/breaker', socket: {} };
  const res = { statusCode: 200, headersSent: true, setHeader() {}, on(ev, fn) { handlers[ev] = fn; } };
  log.middleware(req, res, () => {});
  req.hiveForwardAt = 1002;
  req.hiveUpstreamAt = 1250;
  req.hiveUpstreamTiming = parseServerTiming('app;dur=3.0, queue;dur=0.0');
  clock = 1260;
  handlers.finish();
  const r = JSON.parse(lines[0]);
  assert.equal(r.forward_ms, 2);
  assert.equal(r.upstream_ms, 248);
  assert.equal(r.queue_ms, 0);
  assert.equal(r.app_ms, 3);
  assert.equal(seen.length, 1);
  assert.equal(seen[0].duration_ms, 260);
});

await test('a request never forwarded has no upstream fields', () => {
  const lines = [];
  const log = createRequestLogger({ emit: (l) => lines.push(l), now: () => 5, newId: () => 'id2', onRecord: () => { throw new Error('ignored'); } });
  const handlers = {};
  const req = { method: 'GET', url: '/', socket: {} };
  log.middleware(req, { statusCode: 200, setHeader() {}, on(ev, fn) { handlers[ev] = fn; } }, () => {});
  handlers.finish();
  const r = JSON.parse(lines[0]);
  for (const k of ['upstream_ms', 'queue_ms', 'app_ms', 'forward_ms']) assert.equal(k in r, false, k);
});

if (failures) {
  console.error(`${failures} test(s) failed`);
  process.exit(1);
}
console.log('slow_requests: all tests passed');
