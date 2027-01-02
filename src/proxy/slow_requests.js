// slow_requests.js keeps the dashboard's slowest requests, with where each one
// waited, so the next slow spell is on record without anybody watching for it
// (hivecommons/hive#28839).
//
// The auth proxy is the one place that sees every part of a request's time
// that is visible from inside the pod: its own accept_ms and forward_ms (see
// request_log.js), upstream_ms from sending the request to the Go API to that
// answer's headers coming back, and the Go API's own queue;dur and app;dur,
// which it reports in the answer's Server-Timing header. One record joins
// them, so a slow request says by itself which part held it:
//
//   queue_ms high     the hive's process (scheduling, GC, a held lock)
//   app_ms high       the handler itself
//   upstream_ms minus queue_ms and app_ms high
//                     the hop between this proxy and the Go API
//   forward_ms high   this proxy's own gates or event loop
//   none of them, but the browser waited
//                     in front of this pod: the ingress, its auth-check
//                     subrequest to the hub, or the network
//
// The recorder keeps the SLOW_REQUESTS_KEEP slowest requests of at least
// SLOW_REQUEST_MIN_MS from the last SLOW_REQUESTS_MAX_AGE_MS in
// slowest-requests.json next to the proxy's log, rewritten (atomically, 0600)
// only when a request enters that list, and reloaded at start so a restart
// keeps it. Each entry is also printed as one warn-level "slow request" line,
// so the admin MCP log_read tool finds them in the proxy source with
// min_level=warn. Only the request record's own fields are kept: method,
// query-value-free path, status, auth outcome and timings, never a header.

import fs from 'fs';
import path from 'path';

export const SLOW_REQUESTS_FILE = 'slowest-requests.json';
export const SLOW_REQUESTS_KEEP = 20;
export const SLOW_REQUEST_MIN_MS = 1000;
export const SLOW_REQUESTS_MAX_AGE_MS = 7 * 24 * 60 * 60 * 1000;

// The record fields an entry keeps (request_log.js names them).
const KEPT_FIELDS = [
  'time', 'id', 'method', 'path', 'status', 'auth', 'duration_ms',
  'accept_ms', 'forward_ms', 'upstream_ms', 'queue_ms', 'app_ms',
];

// parseServerTiming reads the Go API's app;dur and queue;dur from a
// Server-Timing header value (or an array of them). Other metrics, and a
// duration that is not a finite non-negative number, are ignored.
export function parseServerTiming(header) {
  const out = {};
  const values = Array.isArray(header) ? header : [header];
  for (const value of values) {
    if (typeof value !== 'string') continue;
    for (const metric of value.split(',')) {
      const [rawName, ...params] = metric.split(';');
      const name = rawName.trim();
      if (name !== 'app' && name !== 'queue') continue;
      for (const param of params) {
        const [k, v] = param.split('=');
        if (k.trim() !== 'dur') continue;
        const ms = Number.parseFloat(String(v || '').trim());
        if (Number.isFinite(ms) && ms >= 0) out[name === 'app' ? 'appMs' : 'queueMs'] = ms;
      }
    }
  }
  return out;
}

function keptEntry(rec) {
  const e = {};
  for (const k of KEPT_FIELDS) {
    if (rec[k] !== undefined) e[k] = rec[k];
  }
  return e;
}

// createSlowRequestRecorder returns the recorder for one proxy process. file
// is where the list is kept ('' keeps it in memory only); emit prints the
// warn line; now, keep and minMs exist for the tests.
export function createSlowRequestRecorder(opts = {}) {
  const file = opts.file || '';
  const keep = opts.keep || SLOW_REQUESTS_KEEP;
  const minMs = opts.minMs || SLOW_REQUEST_MIN_MS;
  const maxAgeMs = opts.maxAgeMs || SLOW_REQUESTS_MAX_AGE_MS;
  const now = opts.now || Date.now;
  const emit = opts.emit || ((line) => console.error(line));
  let entries = [];

  function fresh(e) {
    const t = Date.parse(e.time);
    return Number.isFinite(t) && now() - t <= maxAgeMs;
  }

  if (file) {
    try {
      const saved = JSON.parse(fs.readFileSync(file, 'utf8'));
      if (Array.isArray(saved.requests)) {
        entries = saved.requests
          .filter((e) => e && Number.isFinite(e.duration_ms) && typeof e.time === 'string')
          .map(keptEntry)
          .filter(fresh)
          .sort((a, b) => b.duration_ms - a.duration_ms)
          .slice(0, keep);
      }
    } catch { /* no list yet, or unreadable: start empty */ }
  }

  function save() {
    if (!file) return;
    try {
      fs.mkdirSync(path.dirname(file), { recursive: true, mode: 0o700 });
      const tmp = `${file}.tmp`;
      fs.writeFileSync(tmp, `${JSON.stringify({ requests: entries }, null, 1)}\n`, { mode: 0o600 });
      fs.renameSync(tmp, file);
    } catch { /* keeping the list never breaks a request */ }
  }

  return {
    // observe takes one finished request record (request_log.js) and keeps
    // it when it is among the slowest.
    observe(rec) {
      if (!rec || !Number.isFinite(rec.duration_ms) || rec.duration_ms < minMs) return false;
      entries = entries.filter(fresh);
      if (entries.length >= keep && rec.duration_ms <= entries[entries.length - 1].duration_ms) return false;
      const e = keptEntry(rec);
      entries.push(e);
      entries.sort((a, b) => b.duration_ms - a.duration_ms);
      entries = entries.slice(0, keep);
      save();
      // time and level first, like every leveled line (logread.parseHead).
      emit(JSON.stringify({ time: e.time, level: 'warn', msg: 'slow request', ...e }));
      return true;
    },
    list() {
      return entries.filter(fresh).slice();
    },
  };
}
