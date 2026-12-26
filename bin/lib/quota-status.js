'use strict';

// The `state` and `cause` of the quota in relay-status.json, which
// `hivectl relay status` passes on to its clients.
//
// The status quota is { source, state, cause, left_percent, reserve_percent }:
//   source           `file` for an explicit reading, `automatic` for the
//                    published one, `unprovisioned` when there is none.
//   state            the reading's own state: `available`, `unknown`, `stale`
//                    or `unprovisioned`.
//   cause            why left_percent is null, and null when it is a number.
//   left_percent     the lowest remaining window that applies to this model.
//   reserve_percent  that window's reserve.
//
// This describes a reading for people and programs. It decides nothing: whether
// the relay takes work is evaluateContributorQuota's decision.

const STATES = ['available', 'unknown', 'stale', 'unprovisioned'];

// readingCause returns the cause a reading carries, or '' when it has none that
// is a plain word like `no_credentials`. A reading can come from any program.
function readingCause(reading) {
  const cause = reading.cause;
  return typeof cause === 'string' && /^[a-z][a-z0-9_]{0,63}$/.test(cause) ? cause : '';
}

// quotaStateAndCause describes `reading` (null when the guard is off) beside the
// left_percent the relay worked out from it.
function quotaStateAndCause(reading, leftPercent) {
  if (!reading) return { state: 'unprovisioned', cause: 'guard_off' };
  const state = STATES.includes(reading.state) ? reading.state : 'unknown';
  if (leftPercent !== null) return { state, cause: null };
  if (state === 'unprovisioned') return { state, cause: 'no_reading_source' };
  if (state === 'stale') return { state, cause: 'stale' };
  if (state === 'available') return { state, cause: readingCause(reading) || 'no_window_for_model' };
  return { state, cause: readingCause(reading) || 'unreadable' };
}

module.exports = { quotaStateAndCause };
