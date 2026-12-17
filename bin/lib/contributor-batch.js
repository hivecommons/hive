'use strict';

// Bounded-batch mode for the contributor relay (hivecommons/hive#22785).
//
// HIVE_MAX_NEW_TASKS=N  accept at most N new (non fix-pr) tasks in this run.
//                       Once task #N is assigned the relay stops asking for
//                       work, stays connected so the hub can push fix-pr
//                       rework for its PRs, and exits once those PRs no
//                       longer wait on the contributor.
// HIVE_FIX_ONLY=1       start in that fix-only state: no new work at all.
// HIVE_BATCH_IDLE_TIMEOUT
//                       optional: exit after the relay has sat idle in the
//                       fix-only state this long (e.g. 90m, 6h, 3600s; a bare
//                       number is minutes; 0 disables). A HIVE_FIX_ONLY run
//                       defaults to 60m, since it tracks no PRs of its own.
// HIVE_BATCH_POLL_INTERVAL
//                       how often the idle relay re-reads its PRs (default 5m).
//
// This module is pure state: the relay supplies the PR reader and the exit.
// Unset, every query here answers "behave as before".

// A PR that reached one of these stages is with a human or the merge queue,
// not with the contributor.
const CLEARED_STAGE_PREFIXES = ['stage/085', 'stage/090', 'stage/100'];
const DEFAULT_POLL_MS = 5 * 60 * 1000;
const DEFAULT_FIX_ONLY_IDLE_MS = 60 * 60 * 1000;
// A tracked PR that gh cannot read this many polls in a row (deleted repo,
// lost access, wrong login) is dropped, so a capped run cannot wait forever.
const MAX_UNREADABLE_POLLS = 3;

function truthy(v) {
  return ['1', 'true', 'yes', 'on'].includes(String(v || '').trim().toLowerCase());
}

// parseDuration reads "90m", "6h", "3600s", "1d" or a bare number of
// minutes. Returns null for an empty or malformed value.
function parseDuration(raw) {
  const s = String(raw == null ? '' : raw).trim().toLowerCase();
  if (!s) return null;
  const m = /^(\d+(?:\.\d+)?)\s*(ms|s|m|h|d)?$/.exec(s);
  if (!m) return null;
  const n = Number(m[1]);
  const unit = { ms: 1, s: 1000, m: 60000, h: 3600000, d: 86400000 }[m[2] || 'm'];
  return Math.round(n * unit);
}

// parseBatchConfig returns the batch settings from env, plus any warnings
// about values it ignored.
function parseBatchConfig(env = process.env) {
  const warnings = [];
  let maxNewTasks = 0;
  const rawMax = String(env.HIVE_MAX_NEW_TASKS || '').trim();
  if (rawMax) {
    if (/^\d+$/.test(rawMax) && Number(rawMax) > 0) maxNewTasks = Number(rawMax);
    else warnings.push(`HIVE_MAX_NEW_TASKS=${JSON.stringify(rawMax)} is not a positive integer; ignoring it`);
  }
  const fixOnlyAtStart = truthy(env.HIVE_FIX_ONLY);
  let idleTimeoutMs = 0;
  const rawIdle = env.HIVE_BATCH_IDLE_TIMEOUT;
  if (rawIdle != null && String(rawIdle).trim() !== '') {
    const d = parseDuration(rawIdle);
    if (d == null) warnings.push(`HIVE_BATCH_IDLE_TIMEOUT=${JSON.stringify(String(rawIdle))} is not a duration (e.g. 90m, 6h); ignoring it`);
    else idleTimeoutMs = d;
  } else if (fixOnlyAtStart) {
    idleTimeoutMs = DEFAULT_FIX_ONLY_IDLE_MS;
  }
  let pollMs = DEFAULT_POLL_MS;
  const rawPoll = env.HIVE_BATCH_POLL_INTERVAL;
  if (rawPoll != null && String(rawPoll).trim() !== '') {
    const d = parseDuration(rawPoll);
    if (d == null || d < 1000) warnings.push(`HIVE_BATCH_POLL_INTERVAL=${JSON.stringify(String(rawPoll))} is not a duration of at least 1s; using 5m`);
    else pollMs = d;
  }
  return { maxNewTasks, fixOnlyAtStart, idleTimeoutMs, pollMs, warnings };
}

// prCleared says whether a PR no longer waits on its contributor: merged,
// closed, or labelled into a human-merge / merge-queue / needs-decision stage.
function prCleared(view) {
  if (!view) return false;
  const state = String(view.state || '').toUpperCase();
  if (state === 'MERGED' || state === 'CLOSED') return true;
  const labels = Array.isArray(view.labels) ? view.labels : [];
  return labels.some(l => {
    const name = String((l && typeof l === 'object') ? l.name : l || '').toLowerCase();
    return CLEARED_STAGE_PREFIXES.some(p => name.startsWith(p));
  });
}

function normalizePRURL(url) {
  const m = /^https:\/\/github\.com\/([^/\s]+)\/([^/\s]+)\/pull\/(\d+)/i.exec(String(url || '').trim());
  return m ? `https://github.com/${m[1]}/${m[2]}/pull/${m[3]}` : null;
}

function createBatch(config) {
  const cfg = config || { maxNewTasks: 0, fixOnlyAtStart: false, idleTimeoutMs: 0, pollMs: DEFAULT_POLL_MS };
  let newTasks = 0;
  let fixOnly = !!cfg.fixOnlyAtStart;
  let permits = 0;
  const prs = new Set();
  const unreadable = new Map();
  let idleSince = null;

  return {
    // enabled is false when neither option is set: the relay is unchanged.
    enabled() { return cfg.maxNewTasks > 0 || !!cfg.fixOnlyAtStart; },
    config() { return cfg; },
    fixOnly() { return fixOnly; },
    newTaskCount() { return newTasks; },
    permitCount() { return permits; },
    // effectiveMax is the cap this run now works to: HIVE_MAX_NEW_TASKS plus
    // every one-task permit granted since it started (#24846 H21). 0 is no cap.
    effectiveMax() { return cfg.maxNewTasks > 0 || permits > 0 ? cfg.maxNewTasks + permits : 0; },
    // grantPermit lets this run take one more new task past its cap, or past
    // HIVE_FIX_ONLY. A run with no bound has nothing to lift (returns false).
    grantPermit() {
      if (!this.enabled()) return false;
      permits++;
      fixOnly = false;
      idleSince = null;
      return true;
    },
    // noteNewTask counts an accepted new task and reports whether this one
    // reached the cap (the switch to fix-only happens exactly once).
    noteNewTask() {
      if (!(this.effectiveMax() > 0)) return false;
      newTasks++;
      if (!fixOnly && newTasks >= this.effectiveMax()) {
        fixOnly = true;
        return true;
      }
      return false;
    },
    trackPR(url) {
      const u = normalizePRURL(url);
      if (!u || !this.enabled()) return false;
      if (prs.has(u)) return false;
      prs.add(u);
      return true;
    },
    untrackPR(url) { const u = normalizePRURL(url); if (u) { prs.delete(u); unreadable.delete(u); } },
    // notePRRead records one poll of a tracked PR (readable or not) and
    // returns how many polls in a row it has been unreadable.
    notePRRead(url, readable) {
      const u = normalizePRURL(url);
      if (!u) return 0;
      if (readable) { unreadable.delete(u); return 0; }
      const n = (unreadable.get(u) || 0) + 1;
      unreadable.set(u, n);
      return n;
    },
    trackedPRs() { return Array.from(prs); },
    // idleTick records whether the relay is idle now and says whether the
    // idle timeout has run out.
    idleTick(idle, now) {
      if (!idle) { idleSince = null; return false; }
      if (idleSince === null) idleSince = now;
      return cfg.idleTimeoutMs > 0 && now - idleSince >= cfg.idleTimeoutMs;
    },
  };
}

module.exports = {
  parseBatchConfig,
  parseDuration,
  prCleared,
  normalizePRURL,
  createBatch,
  CLEARED_STAGE_PREFIXES,
  DEFAULT_POLL_MS,
  DEFAULT_FIX_ONLY_IDLE_MS,
  MAX_UNREADABLE_POLLS,
};
