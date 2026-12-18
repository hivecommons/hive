'use strict';

// Contributor console diagnostics transport (hivecommons/hive#22607, part of
// #22604). Forwards the sanitized records the capture (#22606,
// contributor-console.js) produced to each Hive over that Hive's own
// authenticated contributor websocket. The hub stores them (#22612).
//
// Wire protocol, negotiated on capability CONSOLE_CAPABILITY in both
// directions so older hubs and relays keep working:
//   relay → hub  console_sharing     {state: enabled|disabled}
//   relay → hub  console_diag        {seq, relay_start, entries: [Entry...]}
//   hub → relay  console_diag_ack    {seq, through, retry}
// Nothing is sent before auth_ok, and nothing is sent to a hub that does not
// advertise the capability: such a hub is reported once as unsupported on the
// terminal and its queue is discarded. Identity is never on the wire: the hub
// binds every entry to the authenticated connection.
//
// Routing is decided per record, from the context captured when the line was
// printed, never at upload time:
//   - a line printed while handling one hub's socket goes to that hub only;
//   - a line printed while working a task goes to the task's hub only, and
//     carries that task id and generation;
//   - a startup line (before any hub authenticated, or from the launcher)
//     goes to every opted-in hub, unless it names another hub, in which case
//     it goes only to the hub it names (or nowhere if it names several);
//   - anything else is withheld when several hubs are configured. With a single
//     hub there is nobody to leak to, so every line goes to it.
// Each hub then receives only what its own consent flag allows.
//
// Delivery: one batch in flight per hub. Sequence numbers are assigned when a
// record first enters a batch and never change, so a batch replayed after a
// reconnect or an ack timeout is deduplicated by the hub. Records that never
// made it into a batch are the only ones dropped on overflow; they collapse
// into one `dropped` gap marker at the position they held. A line the capture
// cut is followed by a `truncated` gap marker.
//
// Bounds: queue entries and bytes per hub, batch entries and bytes, one batch
// per MIN_SEND_INTERVAL_MS per hub, and the socket's own write buffer. Sending
// is driven by tick() on a timer, never from inside a console write, and a
// send that cannot happen right away is simply tried again on a later tick:
// nothing here can hold up assignment, heartbeat, progress, cancellation or
// shutdown.

const fs = require('fs');

const CONSOLE_CAPABILITY = 'console_diagnostics_v1';
const MAX_QUEUE_ENTRIES = 2000;
const MAX_QUEUE_BYTES = 512 * 1024;
const MAX_BATCH_ENTRIES = 100;
const MAX_BATCH_BYTES = 24 * 1024;
const MIN_SEND_INTERVAL_MS = 1000;
const ACK_TIMEOUT_MS = 30000;
const RETRY_BACKOFF_MS = 5000;
const MAX_TEXT_BYTES = 4096;
const LAUNCHER_READ_BYTES = 64 * 1024;
const LAUNCHER_MAX_AGE_MS = 10 * 60 * 1000;

function entryBytes(e) {
  return Buffer.byteLength(e.text || '', 'utf8') + 160;
}

function clipText(text) {
  const s = String(text == null ? '' : text);
  if (Buffer.byteLength(s, 'utf8') <= MAX_TEXT_BYTES) return s;
  return Buffer.from(s, 'utf8').subarray(0, MAX_TEXT_BYTES).toString('utf8').replace(/�+$/, '');
}

// hubMarkers returns the strings that name a hub in console text: its URL
// host and, once known, its hive name.
function hubMarkers(url, hiveName) {
  const out = [];
  try {
    const host = new URL(String(url)).hostname;
    if (host) out.push(host.toLowerCase());
  } catch (_) {
    const s = String(url || '').trim().toLowerCase();
    if (s) out.push(s);
  }
  const name = String(hiveName || '').trim().toLowerCase();
  if (name.length >= 3) out.push(name);
  return out;
}

function createConsoleTransport({
  hubs,
  relayStart,
  send,
  notice = () => {},
  now = () => Date.now(),
  limits = {},
} = {}) {
  if (!Array.isArray(hubs) || hubs.length === 0) throw new Error('console transport needs at least one hub');
  if (!relayStart) throw new Error('console transport needs a relay start id');
  if (typeof send !== 'function') throw new Error('console transport needs a send function');
  const L = {
    maxQueueEntries: MAX_QUEUE_ENTRIES,
    maxQueueBytes: MAX_QUEUE_BYTES,
    maxBatchEntries: MAX_BATCH_ENTRIES,
    maxBatchBytes: MAX_BATCH_BYTES,
    minSendIntervalMs: MIN_SEND_INTERVAL_MS,
    ackTimeoutMs: ACK_TIMEOUT_MS,
    retryBackoffMs: RETRY_BACKOFF_MS,
    ...limits,
  };
  let frameSeq = 0;
  let withheld = 0;
  const state = hubs.map((h) => ({
    consent: !!h.consent,
    markers: Array.isArray(h.markers) ? h.markers.filter(Boolean).map(m => String(m).toLowerCase()) : [],
    queue: [],
    queueBytes: 0,
    inflight: null,
    nextSeq: 0,
    connected: false,
    // null until an auth_ok says whether the hub takes console diagnostics.
    supported: null,
    unsupportedReported: false,
    lastSendAt: 0,
    holdUntil: 0,
    maxBatchBytes: L.maxBatchBytes,
    sent: 0,
    acked: 0,
    dropped: 0,
  }));

  function namesOther(text, i) {
    const t = String(text || '').toLowerCase();
    const named = [];
    state.forEach((h, j) => { if (h.markers.some(m => t.includes(m))) named.push(j); });
    if (named.length === 0) return { only: null, other: false };
    if (named.length === 1) return { only: named[0], other: named[0] !== i };
    return { only: null, other: true };
  }

  // targetsFor decides, from the record's emit-time context, which hubs may
  // receive it. See the routing rules at the top of this file.
  function targetsFor(rec) {
    if (state.length === 1) return [0];
    if (Number.isInteger(rec.hub) && rec.hub >= 0 && rec.hub < state.length) return [rec.hub];
    if (Number.isInteger(rec.taskHub) && rec.taskHub >= 0 && rec.taskHub < state.length) return [rec.taskHub];
    if (rec.startup || rec.origin === 'launcher') {
      const out = [];
      for (let i = 0; i < state.length; i++) {
        const { only, other } = namesOther(rec.text, i);
        if (only === i || (!other && only === null)) out.push(i);
      }
      return out;
    }
    return [];
  }

  function entryFor(rec, i) {
    const e = {
      relay_start: relayStart,
      origin: rec.origin === 'launcher' ? 'launcher' : 'relay',
      stream: rec.stream === 'stderr' ? 'stderr' : 'stdout',
      time: rec.ts || new Date(now()).toISOString(),
      text: clipText(rec.text),
    };
    // A task association is carried only to the hub that owns the task.
    const taskHub = state.length === 1 ? 0 : rec.taskHub;
    if (rec.task && taskHub === i) {
      e.task = String(rec.task).slice(0, 256);
      if (Number.isSafeInteger(rec.gen) && rec.gen > 0) e.generation = rec.gen;
    }
    return e;
  }

  // firstUnbatched is the index of the first queued entry that has no
  // sequence number yet; everything before it was already sent once and must
  // be replayed unchanged.
  function firstUnbatched(h) {
    let k = 0;
    while (k < h.queue.length && h.queue[k].seq !== undefined) k++;
    return k;
  }

  function trim(h) {
    while (h.queue.length > L.maxQueueEntries || h.queueBytes > L.maxQueueBytes) {
      const k = firstUnbatched(h);
      // Find the first unbatched line to drop; a gap marker in front of it
      // absorbs it.
      let idx = k;
      while (idx < h.queue.length && h.queue[idx].gap) idx++;
      if (idx >= h.queue.length) return;
      const [lost] = h.queue.splice(idx, 1);
      h.queueBytes -= entryBytes(lost);
      h.dropped++;
      const prev = idx > k ? h.queue[idx - 1] : null;
      if (prev && prev.gap === 'dropped') {
        prev.count += 1;
      } else {
        const gap = { relay_start: relayStart, origin: lost.origin, stream: lost.stream, time: lost.time, gap: 'dropped', count: 1 };
        h.queue.splice(idx, 0, gap);
        h.queueBytes += entryBytes(gap);
      }
    }
  }

  function enqueue(i, e) {
    const h = state[i];
    h.queue.push(e);
    h.queueBytes += entryBytes(e);
    trim(h);
  }

  // route takes one sanitized capture record. It never throws and never
  // writes to the console (it runs inside a console write).
  function route(rec) {
    try {
      if (!rec || rec.kind !== 'line') return;
      const targets = targetsFor(rec).filter(i => state[i].consent && state[i].supported !== false);
      if (targets.length === 0) { withheld++; return; }
      for (const i of targets) {
        enqueue(i, entryFor(rec, i));
        if (rec.truncated) {
          enqueue(i, { relay_start: relayStart, origin: rec.origin === 'launcher' ? 'launcher' : 'relay', stream: rec.stream === 'stderr' ? 'stderr' : 'stdout', time: rec.ts || new Date(now()).toISOString(), gap: 'truncated', count: 1 });
        }
      }
    } catch (_) { /* diagnostics must never break the console */ }
  }

  // onAuthenticated is called on every auth_ok. It returns the frames to send
  // straight away (the sharing state), or none for a hub without support.
  function onAuthenticated(i, { serverCapabilities = [], maxFrameBytes, hiveName, url } = {}) {
    const h = state[i];
    if (!h) return [];
    h.connected = true;
    h.inflight = null;
    h.holdUntil = 0;
    if (url || hiveName) h.markers = hubMarkers(url, hiveName);
    if (Number.isFinite(maxFrameBytes) && maxFrameBytes > 0) {
      h.maxBatchBytes = Math.max(1024, Math.min(L.maxBatchBytes, Math.floor(maxFrameBytes / 2)));
    }
    const supported = Array.isArray(serverCapabilities) && serverCapabilities.includes(CONSOLE_CAPABILITY);
    h.supported = supported;
    if (!supported) {
      const had = h.queue.length;
      h.queue = [];
      h.queueBytes = 0;
      if (h.consent && !h.unsupportedReported) {
        h.unsupportedReported = true;
        notice(`Console diagnostics: hub ${i + 1} does not accept them (older hub); nothing is uploaded to it${had ? ` and ${had} buffered line(s) were discarded` : ''}.`);
      }
      return [];
    }
    h.unsupportedReported = false;
    return [{ type: 'console_sharing', state: h.consent ? 'enabled' : 'disabled' }];
  }

  // onDisconnected returns the in-flight batch to the head of the queue with
  // its sequence numbers, so the next connection replays it unchanged.
  function onDisconnected(i) {
    const h = state[i];
    if (!h) return;
    h.connected = false;
    if (h.inflight) {
      h.queue.unshift(...h.inflight.entries);
      h.queueBytes += h.inflight.entries.reduce((n, e) => n + entryBytes(e), 0);
      h.inflight = null;
    }
  }

  function onAck(i, msg) {
    const h = state[i];
    if (!h || !h.inflight || !msg || msg.seq !== h.inflight.frameSeq) return;
    const flight = h.inflight;
    h.inflight = null;
    if (msg.retry) {
      h.queue.unshift(...flight.entries);
      h.queueBytes += flight.entries.reduce((n, e) => n + entryBytes(e), 0);
      h.holdUntil = now() + L.retryBackoffMs;
      return;
    }
    const through = Number.isSafeInteger(msg.through) ? msg.through : flight.last;
    const rest = flight.entries.filter(e => e.seq > through);
    h.acked += flight.entries.length - rest.length;
    if (rest.length) {
      h.queue.unshift(...rest);
      h.queueBytes += rest.reduce((n, e) => n + entryBytes(e), 0);
    }
  }

  function buildBatch(h) {
    const entries = [];
    let bytes = 0;
    while (h.queue.length && entries.length < L.maxBatchEntries) {
      const e = h.queue[0];
      const b = entryBytes(e);
      if (entries.length > 0 && bytes + b > h.maxBatchBytes) break;
      h.queue.shift();
      h.queueBytes -= b;
      if (e.seq === undefined) e.seq = ++h.nextSeq;
      entries.push(e);
      bytes += b;
    }
    return entries;
  }

  // tick sends at most one batch per hub. canSend(i) reports whether the
  // hub's socket can take a frame now without queuing behind other traffic.
  function tick(canSend = () => true) {
    const t = now();
    state.forEach((h, i) => {
      if (h.inflight && t - h.inflight.at >= L.ackTimeoutMs) {
        // No ack: put the batch back; it is replayed with the same seqs.
        h.queue.unshift(...h.inflight.entries);
        h.queueBytes += h.inflight.entries.reduce((n, e) => n + entryBytes(e), 0);
        h.inflight = null;
      }
      if (!h.connected || h.supported !== true || h.inflight || !h.queue.length) return;
      if (t - h.lastSendAt < L.minSendIntervalMs || t < h.holdUntil) return;
      let ok = false;
      try { ok = canSend(i); } catch (_) { ok = false; }
      if (!ok) return;
      const entries = buildBatch(h);
      if (!entries.length) return;
      const frame = { type: 'console_diag', seq: ++frameSeq, relay_start: relayStart, entries };
      let sent = false;
      try { sent = send(i, frame) !== false; } catch (_) { sent = false; }
      h.lastSendAt = t;
      if (!sent) {
        h.queue.unshift(...entries);
        h.queueBytes += entries.reduce((n, e) => n + entryBytes(e), 0);
        return;
      }
      h.sent += entries.length;
      h.inflight = { frameSeq: frame.seq, entries, last: entries[entries.length - 1].seq, at: t };
    });
  }

  function stats(i) {
    const h = state[i];
    return {
      consent: h.consent,
      supported: h.supported,
      queued: h.queue.length,
      queueBytes: h.queueBytes,
      inflight: h.inflight ? h.inflight.entries.length : 0,
      sent: h.sent,
      acked: h.acked,
      dropped: h.dropped,
      withheld,
    };
  }

  function setMarkers(i, markers) {
    if (state[i]) state[i].markers = (markers || []).filter(Boolean).map(m => String(m).toLowerCase());
  }

  return { route, onAuthenticated, onDisconnected, onAck, tick, stats, setMarkers };
}

// createLauncherReader follows the launcher's spool file (written by
// `contributor-console.js launcher`) and hands each new line record to onRecord
// as a startup record. A file shorter than what was read is a new launch and
// is read from the start; records older than maxAgeMs before this relay
// started belong to an earlier launch and are skipped.
function createLauncherReader(file, { onRecord, startedAt = Date.now(), maxAgeMs = LAUNCHER_MAX_AGE_MS, readBytes = LAUNCHER_READ_BYTES } = {}) {
  let offset = 0;
  let partial = '';
  return {
    poll() {
      let fd;
      try {
        const st = fs.statSync(file);
        if (st.size < offset) { offset = 0; partial = ''; }
        if (st.size === offset) return 0;
        fd = fs.openSync(file, fs.constants.O_RDONLY | fs.constants.O_NOFOLLOW);
        const len = Math.min(readBytes, st.size - offset);
        const buf = Buffer.alloc(len);
        const n = fs.readSync(fd, buf, 0, len, offset);
        offset += n;
        const text = partial + buf.subarray(0, n).toString('utf8');
        const lines = text.split('\n');
        partial = lines.pop();
        if (partial.length > readBytes) partial = '';
        let count = 0;
        for (const line of lines) {
          if (!line) continue;
          let rec;
          try { rec = JSON.parse(line); } catch (_) { continue; }
          if (!rec || rec.kind !== 'line' || typeof rec.text !== 'string') continue;
          const ts = Date.parse(rec.ts);
          if (!Number.isFinite(ts) || ts < startedAt - maxAgeMs) continue;
          onRecord({ kind: 'line', origin: 'launcher', stream: rec.stream, text: rec.text, ts: rec.ts, truncated: !!rec.truncated, startup: true });
          count++;
        }
        return count;
      } catch (_) {
        return 0;
      } finally {
        if (fd !== undefined) { try { fs.closeSync(fd); } catch (_) {} }
      }
    },
  };
}

module.exports = {
  CONSOLE_CAPABILITY,
  MAX_QUEUE_ENTRIES,
  MAX_BATCH_ENTRIES,
  MAX_BATCH_BYTES,
  MIN_SEND_INTERVAL_MS,
  hubMarkers,
  createConsoleTransport,
  createLauncherReader,
};
