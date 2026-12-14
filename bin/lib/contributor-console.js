'use strict';

// Contributor console diagnostics capture (hivecommons/hive#22606, part of
// #22604). Captures the launcher's and relay's own foreground stdout/stderr,
// frames partial writes into bounded records, strips ANSI/control sequences,
// tags origin/stream/sequence/timestamp and sanitizes every record BEFORE it
// reaches the contributor-private spool. Capture only: nothing here uploads
// anything; the transport is #22607.
//
// Off by default. HIVE_CONSOLE_DIAGNOSTICS is the per-Hive opt-in, separate
// from HIVE_RELAY_AUDIT_LEVEL: one value for every hive, or one entry per
// HIVE_HUB entry (an empty slot is off). Nothing is spooled unless at least one
// hive opted in, and the spool starts empty on every launch, so nothing from
// before consent can be in it.
//
// The terminal is never changed: capture wraps stream.write the same way
// mirrorRelayOutput does (no tee child, same PID and signals), and a capture or
// storage failure only drops spool records, never terminal output.
//
// Scope: the relay's own stdout/stderr, and the launcher's own diagnostic
// output (the launch summary and the container startup/exit failure reports,
// each piped through `launcher` below), not the whole launcher recipe.
//
// One spool serves the whole process, and lines are not attributed to a hive.
// Consent is per hive, so the start record lists the hubs that opted in, but a
// hive that did not opt in can still have its output in the spool when another
// did. The transport (#22607) must account for that and not upload on behalf
// of a hive that did not consent.

const fs = require('fs');
const path = require('path');
const { StringDecoder } = require('string_decoder');
const relayAudit = require('./relay-audit.js');

const CONSENT_ENV = 'HIVE_CONSOLE_DIAGNOSTICS';
const SPOOL_FILE_NAME = 'contributor-console.jsonl';
const LAUNCHER_SPOOL_FILE_NAME = 'contributor-console-launcher.jsonl';
const RECORD_VERSION = 1;
const ORIGINS = Object.freeze(['launcher', 'relay']);
const STREAMS = Object.freeze(['stdout', 'stderr']);
const MAX_RECORD_BYTES = 4096;
const SPOOL_CAP = 2 * 1024 * 1024;
const STORAGE_RETRY_MS = 30000;
const REDACTED = '[redacted]';
const AUTH_PROMPT_OMITTED = '[auth prompt omitted]';
const PAYLOAD_OMITTED = '[payload omitted]';
const PRIVATE_KEY_OMITTED = '[private key omitted]';
const PRIVATE_KEY_BEGIN = /-----BEGIN [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----/;
const PRIVATE_KEY_END = /-----END [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----/;
const MIN_LITERAL_SECRET = 8;

// Token shapes for a process that cannot see the relay's RELAY_SECRET_PATTERNS
// (the launcher CLI). The relay passes its own list instead.
// Same default as bin/contributor-relay.js (rawHub) and the Justfile hive_hub,
// so the opt-in works when HIVE_HUB is unset.
const DEFAULT_HUB = 'wss://hive.hivecommons.dev/contribute';

const DEFAULT_SECRET_PATTERNS = Object.freeze([
  { category: 'github-token', pattern: /(ghs_|ghp_|gho_|ghu_|ghr_|github_pat_)[A-Za-z0-9_]{10,}/g },
  { category: 'jwt', pattern: /eyJ[A-Za-z0-9_-]{20,}\.[A-Za-z0-9_-]{20,}\.[A-Za-z0-9_-]{20,}/g },
  { category: 'api-key', pattern: /(^|[^A-Za-z0-9._-])(sk-[A-Za-z0-9._\-]{6,})/g },
  { category: 'aws-access-key', pattern: /\b(AKIA|ASIA)[0-9A-Z]{16}\b/g },
  { category: 'bearer-token', pattern: /\bBearer\s+[A-Za-z0-9._~+/=-]{16,}\b/gi },
]);

// ── Consent ─────────────────────────────────────────────────────────────────

function parseConsentFlag(value) {
  const v = String(value == null ? '' : value).trim().toLowerCase();
  if (['1', 'true', 'on', 'yes', 'share'].includes(v)) return true;
  if (['', '0', 'false', 'off', 'no'].includes(v)) return false;
  return null;
}

// consentFromEnv never throws: a malformed value means no hive opted in.
function consentFromEnv(raw, count) {
  const off = Array(count).fill(false);
  const text = String(raw == null ? '' : raw).trim().replace(/^(['"])(.*)\1$/, '$2');
  if (!text) return { hives: off };
  const parts = text.split(',').map(s => s.trim());
  if (parts.length === 1) {
    const flag = parseConsentFlag(parts[0]);
    if (flag === null) return { hives: off, error: `${CONSENT_ENV}=${parts[0]} is not on or off; console diagnostics stay off` };
    return { hives: Array(count).fill(flag) };
  }
  if (parts.length !== count) {
    return { hives: off, error: `${CONSENT_ENV} lists ${parts.length} value(s) for ${count} hive(s); console diagnostics stay off` };
  }
  const flags = parts.map(parseConsentFlag);
  if (flags.some(f => f === null)) {
    return { hives: off, error: `${CONSENT_ENV} has an entry that is not on or off; console diagnostics stay off` };
  }
  return { hives: flags };
}

// ── Normalize and sanitize ─────────────────────────────────────────────────

function normalizeConsoleText(text) {
  return String(text == null ? '' : text)
    .replace(/\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)?/g, '')
    .replace(/\x1b\[[0-?]*[ -/]*[@-~]/g, '')
    .replace(/\x1b[PX^_][^\x1b]*(?:\x1b\\)?/g, '')
    .replace(/\x1b[ -/]*[0-~]?/g, '')
    .replace(/\u009b[0-?]*[ -/]*[@-~]/g, '')
    .replace(/[\x00-\x08\x0a-\x1f\x7f-\x9f]/g, '')
    .replace(/\s+$/, '');
}

// Values worth redacting by literal match wherever they appear, including
// inside text no pattern recognizes: registration tokens and any env value
// whose name says it is a credential.
function secretLiteralsFromEnv(env) {
  const out = new Set();
  for (const [name, value] of Object.entries(env || {})) {
    if (!/(TOKEN|SECRET|PASSWORD|PASSWD|API_KEY|APIKEY|PRIVATE_KEY|CREDENTIAL)/i.test(name)) continue;
    for (const part of String(value || '').split(',')) {
      const v = part.trim();
      if (v.length >= MIN_LITERAL_SECRET) out.add(v);
    }
  }
  return [...out].sort((a, b) => b.length - a.length);
}

const AUTH_PROMPT = /\b(password|passphrase|passcode|one[- ]time (?:code|password)|verification code|device code|user code|login code|enter (?:the |this |your )?code|paste (?:the |your )?(?:code|token|key)|authorization code)\b|https?:\/\/\S*\/(?:login\/device|device|oauth\/authorize|authorize)\b/i;
const PAYLOAD_DUMP = /["'](?:mcpServers|prompt|task_prompt|system_prompt|instructions|messages|env|headers)["']\s*:/;
const SECRET_JSON_KEY = /(["'][^"'\n]*(?:token|secret|password|passwd|api[_-]?key|authorization|credential|cookie)[^"'\n]*["']\s*:\s*)("(?:[^"\\]|\\.)*"|'[^']*'|[^\s,}]+)/gi;
const SECRET_ASSIGNMENT = /\b([A-Za-z0-9_.-]*(?:TOKEN|SECRET|PASSWORD|PASSWD|API[_-]?KEY|PRIVATE[_-]?KEY|CREDENTIALS?|COOKIE)[A-Za-z0-9_.-]*\s*[=:]\s*)("[^"]*"|'[^']*'|\S+)/gi;
// Command-line flags carry the value after whitespace: --api-key v, --token v.
const SECRET_FLAG = /(--[a-z0-9-]*(?:token|secret|password|passwd|api-?key|private-?key|credentials?|cookie)[a-z0-9-]*\s+)("[^"]*"|'[^']*'|[^\s-]\S*)/gi;
const URL_SECRET_PARAM = /([?&#;](?:access_token|refresh_token|id_token|token|auth|key|api_key|apikey|secret|client_secret|password|sig|signature|code|x-amz-signature|x-amz-credential|x-amz-security-token)=)[^&#\s"'<>]+/gi;
const URL_USERINFO_TOKEN = /(:\/\/)[^/\s:@]{8,}@/g;
const COOKIE_HEADER = /(\b(?:set-)?cookie\s*:\s*)[^\n]*/gi;

// sanitizeConsoleText returns the text safe to spool. Whole lines that are an
// authentication prompt or a payload/config dump are replaced by a marker
// rather than scrubbed field by field.
function sanitizeConsoleText(text, { patterns = DEFAULT_SECRET_PATTERNS, literals = [] } = {}) {
  let out = String(text == null ? '' : text);
  if (AUTH_PROMPT.test(out)) return AUTH_PROMPT_OMITTED;
  if (PAYLOAD_DUMP.test(out)) return PAYLOAD_OMITTED;
  for (const literal of literals) {
    if (literal && literal.length >= MIN_LITERAL_SECRET) out = out.split(literal).join(REDACTED);
  }
  out = out.replace(COOKIE_HEADER, `$1${REDACTED}`);
  out = out.replace(SECRET_JSON_KEY, `$1"${REDACTED}"`);
  out = out.replace(URL_SECRET_PARAM, `$1${REDACTED}`);
  out = out.replace(URL_USERINFO_TOKEN, `$1${REDACTED}@`);
  out = relayAudit.redactAuditText(out, patterns);
  out = out.replace(SECRET_ASSIGNMENT, (m, key, value) => (value === REDACTED ? m : `${key}${REDACTED}`));
  out = out.replace(SECRET_FLAG, (m, flag, value) => (value === REDACTED ? m : `${flag}${REDACTED}`));
  return out;
}

// ── Framing ─────────────────────────────────────────────────────────────────

// createFramer turns arbitrary partial writes of one stream into line records.
// A line longer than maxBytes is emitted once, cut and flagged truncated, and
// the rest of it is discarded up to the next newline, so memory stays bounded.
// The cut drops a trailing partial word so a token split by the cut cannot
// leak its prefix.
function createFramer({ maxBytes = MAX_RECORD_BYTES, onLine }) {
  const decoder = new StringDecoder('utf8');
  let pending = '';
  let discarding = false;
  function emit(text, truncated) {
    onLine(text, truncated);
  }
  function feedText(text) {
    let rest = text;
    for (;;) {
      const m = /\r\n|\n|\r/.exec(rest);
      if (!m) break;
      const piece = rest.slice(0, m.index);
      rest = rest.slice(m.index + m[0].length);
      if (discarding) { discarding = false; pending = ''; continue; }
      emit(pending + piece, false);
      pending = '';
    }
    if (discarding) return;
    pending += rest;
    if (Buffer.byteLength(pending, 'utf8') > maxBytes) {
      const cut = Buffer.from(pending, 'utf8').subarray(0, maxBytes).toString('utf8').replace(/�+$/, '');
      emit(cut.replace(/\S+$/, ''), true);
      pending = '';
      discarding = true;
    }
  }
  return {
    write(chunk, encoding) {
      if (Buffer.isBuffer(chunk) || chunk instanceof Uint8Array) feedText(decoder.write(Buffer.from(chunk)));
      else feedText(decoder.write(Buffer.from(String(chunk), typeof encoding === 'string' && Buffer.isEncoding(encoding) ? encoding : 'utf8')));
    },
    flush() {
      const tail = pending + decoder.end();
      pending = '';
      if (!discarding && tail) emit(tail, false);
      discarding = false;
    },
  };
}

// ── Spool ───────────────────────────────────────────────────────────────────

// createConsoleSpool writes JSONL records to a 0600 file in a 0700 directory,
// fresh on every launch. At cap it rotates to <file>.1; when that drops an
// older .1 the new file opens with a gap record naming the lost sequence
// range. If storage fails, records are dropped (never retried in a loop that
// could stall the caller) and, once storage works again, a gap record names
// what was lost. seq is assigned here so gaps can name exact ranges; gap
// records carry first_seq/last_seq instead of a seq of their own.
function createConsoleSpool(file, { cap = SPOOL_CAP, origin = 'relay', now = () => Date.now(), retryMs = STORAGE_RETRY_MS, warn = () => {} } = {}) {
  if (!Number.isSafeInteger(cap) || cap <= 0) throw new Error('console spool cap must be a positive integer');
  let fd = null;
  let size = 0;
  let seq = 0;
  let current = null;
  let previous = null;
  let down = null;
  let warned = false;
  function open(truncate) {
    fs.mkdirSync(path.dirname(file), { recursive: true, mode: 0o700 });
    fd = fs.openSync(file, fs.constants.O_WRONLY | fs.constants.O_CREAT | fs.constants.O_APPEND |
      (truncate ? fs.constants.O_TRUNC : 0) | fs.constants.O_NOFOLLOW, 0o600);
    fs.fchmodSync(fd, 0o600);
    size = truncate ? 0 : fs.fstatSync(fd).size;
  }
  function closeQuietly() {
    if (fd !== null) { try { fs.closeSync(fd); } catch (_) {} }
    fd = null;
  }
  function writeLine(record) {
    const buf = Buffer.from(JSON.stringify(record) + '\n', 'utf8');
    if (size > 0 && size + buf.length > cap) {
      closeQuietly();
      fs.renameSync(file, file + '.1');
      const lost = previous;
      previous = current;
      current = null;
      open(true);
      if (lost) writeLine({ v: RECORD_VERSION, kind: 'gap', ts: new Date(now()).toISOString(), origin, reason: 'spool_rotated', first_seq: lost.first, last_seq: lost.last });
    }
    let written = 0;
    while (written < buf.length) written += fs.writeSync(fd, buf, written, buf.length - written);
    size += written;
    if (record.seq === undefined) return;
    if (!current) current = { first: record.seq, last: record.seq };
    current.last = record.seq;
  }
  function fail(err, record) {
    closeQuietly();
    if (!down) down = { first: record.seq, last: record.seq, since: now() };
    else down.last = record.seq;
    down.since = now();
    if (!warned) {
      warned = true;
      warn(`WARNING: console diagnostics spool unavailable (${err.message}); records are dropped until it recovers\n`);
    }
  }
  try { fs.unlinkSync(file + '.1'); } catch (e) { if (e.code !== 'ENOENT') throw e; }
  open(true);
  return {
    append(fields) {
      const record = { v: RECORD_VERSION, seq: ++seq, ts: new Date(now()).toISOString(), origin, ...fields };
      if (down) {
        if (now() - down.since < retryMs) { down.last = record.seq; return false; }
        try {
          // Drop any partial line a failed write left behind, so the gap
          // record starts on its own line.
          const good = size;
          open(false);
          if (size > good) { fs.ftruncateSync(fd, good); size = good; }
          writeLine({ v: RECORD_VERSION, kind: 'gap', ts: record.ts, origin, reason: 'storage_unavailable', first_seq: down.first, last_seq: record.seq - 1 });
          // Only now is the dropped range reported; a failed gap write above
          // keeps `down` so the range is still named on the next attempt.
          down = null;
          warned = false;
        } catch (err) { fail(err, record); return false; }
      }
      try { writeLine(record); return true; } catch (err) { fail(err, record); return false; }
    },
    close() { closeQuietly(); },
    get seq() { return seq; },
  };
}

// ── Capture ─────────────────────────────────────────────────────────────────

// createConsoleCapture owns one spool and one framer per stream. Record text is
// normalized and sanitized before append, and append never throws.
// context, when given, is read once per record at the moment the line is
// printed (#22607): its fields (hub, task, gen, taskHub, startup) say which
// hive and task the line belongs to, so a line buffered while one task ran is
// never later attributed to another. onRecord receives every sanitized line
// record, whether or not the spool could store it; it must not write to the
// console.
function createConsoleCapture({ file, origin = 'relay', consent = [], hubs = [], session, patterns, literals = [], maxRecordBytes = MAX_RECORD_BYTES, cap, now, retryMs, warn, context, onRecord }) {
  if (!ORIGINS.includes(origin)) throw new Error(`console origin must be one of ${ORIGINS.join('|')}`);
  const spool = createConsoleSpool(file, { cap, origin, now, retryMs, warn });
  const sanitize = (text) => sanitizeConsoleText(text, { patterns, literals });
  const sharedWith = hubs.filter((_, i) => consent[i]).map(h => sanitize(h));
  spool.append({ kind: 'start', session: session || undefined, consent: sharedWith });
  const clock = now || (() => Date.now());
  function contextNow() {
    if (typeof context !== 'function') return {};
    try {
      const c = context();
      if (!c || typeof c !== 'object') return {};
      const out = {};
      if (Number.isInteger(c.hub)) out.hub = c.hub;
      if (Number.isInteger(c.taskHub)) out.taskHub = c.taskHub;
      if (c.task) out.task = String(c.task);
      if (Number.isSafeInteger(c.gen)) out.gen = c.gen;
      if (c.startup) out.startup = true;
      return out;
    } catch (_) { return {}; }
  }
  function record(fields) {
    const full = { ...contextNow(), ...fields };
    spool.append(full);
    if (typeof onRecord === 'function') {
      try { onRecord({ origin, ts: new Date(clock()).toISOString(), ...full }); } catch (_) {}
    }
  }
  const framers = {};
  for (const stream of STREAMS) {
    // A printed private key spans lines, so a per-line pattern cannot see
    // it whole: everything from its BEGIN line to its END line is omitted.
    let inKey = false;
    framers[stream] = createFramer({
      maxBytes: maxRecordBytes,
      onLine(raw, truncated) {
        const clean = normalizeConsoleText(raw);
        if (inKey || PRIVATE_KEY_BEGIN.test(clean)) {
          inKey = !PRIVATE_KEY_END.test(clean);
          record({ kind: 'line', stream, text: PRIVATE_KEY_OMITTED });
          return;
        }
        const text = sanitize(clean);
        if (!text && !truncated) return;
        record(truncated ? { kind: 'line', stream, text, truncated: true } : { kind: 'line', stream, text });
      },
    });
  }
  return {
    write(stream, chunk, encoding) { framers[stream].write(chunk, encoding); },
    flush() { for (const s of STREAMS) framers[s].flush(); },
    close() { this.flush(); spool.close(); },
    spool,
  };
}

// captureConsoleOutput tees this process's stdout/stderr into a capture. The
// original write always runs, with its own arguments and return value. This
// wraps stream.write itself instead of reusing mirrorRelayOutput because that
// helper tees to one log file as text; here the bytes must be framed per stream
// and sanitized first. In local mode both wrappers stack on stdout/stderr,
// which is harmless: each calls the one beneath it unchanged.
function captureConsoleOutput(options) {
  const warn = process.stderr.write.bind(process.stderr);
  const capture = createConsoleCapture({ warn: (msg) => { try { warn(msg); } catch (_) {} }, ...options });
  let enabled = true;
  for (const name of STREAMS) {
    const stream = process[name];
    const original = stream.write.bind(stream);
    stream.write = function(chunk, encoding, callback) {
      if (enabled) {
        try { capture.write(name, chunk, encoding); } catch (err) {
          enabled = false;
          try { warn(`WARNING: console diagnostics capture disabled: ${err.message}\n`); } catch (_) {}
        }
      }
      return original(chunk, encoding, callback);
    };
  }
  const close = capture.close.bind(capture);
  capture.close = () => { enabled = false; close(); };
  process.once('exit', () => { try { capture.close(); } catch (_) {} });
  return capture;
}

function hubListFromEnv(env) {
  return String(env.HIVE_HUB || DEFAULT_HUB).split(',').map(s => s.trim()).filter(Boolean);
}

// startRelayConsoleCapture is the relay's startup hook: a no-op unless at least
// one hive opted in.
function startRelayConsoleCapture({ env = process.env, configDir, session, patterns, context, onRecord } = {}) {
  const hubs = hubListFromEnv(env);
  const { hives, error } = consentFromEnv(env[CONSENT_ENV], hubs.length);
  if (error) console.error(`WARNING: ${error}`);
  if (!hives.some(Boolean)) return null;
  const file = env.HIVE_CONSOLE_SPOOL_FILE || path.join(configDir, SPOOL_FILE_NAME);
  try {
    return captureConsoleOutput({ file, origin: 'relay', consent: hives, hubs, session, patterns, literals: secretLiteralsFromEnv(env), context, onRecord });
  } catch (err) {
    console.error(`WARNING: console diagnostics spool not started: ${err.message}`);
    return null;
  }
}

// Launcher CLI: `... | node contributor-console.js launcher <spool-file>`.
// stdin is passed to stdout unchanged first; it is spooled only when a hive
// opted in. It always exits 0 so a capture problem cannot fail the launch.
function runLauncherCli(argv, env = process.env) {
  const file = argv[0] || path.join(env.HIVE_CONTRIBUTOR_CONFIG_DIR || path.join(env.HOME || process.cwd(), '.config', 'hive'), LAUNCHER_SPOOL_FILE_NAME);
  let capture = null;
  try {
    const hubs = hubListFromEnv(env);
    const { hives } = consentFromEnv(env[CONSENT_ENV], hubs.length);
    if (hives.some(Boolean)) {
      capture = createConsoleCapture({ file, origin: 'launcher', consent: hives, hubs, literals: secretLiteralsFromEnv(env),
        warn: (msg) => { try { process.stderr.write(msg); } catch (_) {} } });
    }
  } catch (err) {
    try { process.stderr.write(`WARNING: console diagnostics spool not started: ${err.message}\n`); } catch (_) {}
  }
  process.stdin.on('data', (chunk) => {
    process.stdout.write(chunk);
    if (capture) { try { capture.write('stdout', chunk); } catch (_) { capture = null; } }
  });
  process.stdin.on('end', () => { if (capture) { try { capture.close(); } catch (_) {} } });
  process.stdin.on('error', () => {});
}

if (require.main === module) {
  if (process.argv[2] === 'launcher') runLauncherCli(process.argv.slice(3));
  else { process.stderr.write('usage: contributor-console.js launcher [spool-file]\n'); process.exitCode = 0; }
}

module.exports = {
  CONSENT_ENV,
  SPOOL_FILE_NAME,
  LAUNCHER_SPOOL_FILE_NAME,
  MAX_RECORD_BYTES,
  SPOOL_CAP,
  AUTH_PROMPT_OMITTED,
  PAYLOAD_OMITTED,
  consentFromEnv,
  hubListFromEnv,
  normalizeConsoleText,
  secretLiteralsFromEnv,
  sanitizeConsoleText,
  createFramer,
  createConsoleSpool,
  createConsoleCapture,
  captureConsoleOutput,
  startRelayConsoleCapture,
  runLauncherCli,
  hubListFromEnv,
};
