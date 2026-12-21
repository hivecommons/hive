// bin/lib/pane-classifier.js — pure pane-classification for the contributor
// relay (kubestellar/hive#6429).
//
// This module holds every DETECTOR the relay uses to read a tmux pane capture
// and decide what state the backend CLI is in: readiness/login/onboarding
// (classifyReadiness, formerly getCLIState's body), the busy/idle/blocked/
// error state machine (classifyPane, formerly classifyTmuxPane), the blocked-
// on-human reason breakdown (classifyBlockedOnHumanReason), the modal-dismiss
// keystroke table (blockingPromptKey), and the pane-tail / API-error line
// detectors they all share.
//
// Deliberately PURE: no `process`, no `child_process`, no tmux, no filesystem.
// Every function here takes a pane-capture string (and, where a backend's
// rules differ, an explicit `backend` argument) and returns a plain value.
// bin/contributor-relay.js is the caller: it captures pane text via tmux
// (capturePaneText()) and passes it in here, keeping the CAPTURE and the
// CLASSIFICATION as two separate concerns (kubestellar/hive#6429, kubestellar/
// hive#6427). Kept in sync test-for-test with src/pkg/agent/manager.go's Go
// port of the same rules — see bin/testdata/pane-fixtures/ and
// src/pkg/agent/pane_fixtures_test.go for the shared golden fixtures
// (kubestellar/hive#6427).
//
// `deps` on classifyPane() is the one place an effectful reading leaks in: the
// bob backend's readiness depends on whether a bob PROCESS is still alive,
// which only the caller (with process-table access) can answer. Everything
// else here is a function of the pane text alone.

'use strict';

// Copilot CLI footer chrome. Older builds drew "/ commands for help" at the
// idle prompt; 1.0.88+ draws "← open sidebar · autopilot · / commands · tab
// next tab" and, mid-turn, "◉ Working - autopilot esc interrupt" (older
// builds: "esc cancel"). Match the stable "/ commands" token rather than the
// trailing help word so a footer re-wording does not make every relay report
// the CLI as never ready.
const COPILOT_IDLE_CHROME = /\/ commands/;
const COPILOT_BUSY_CHROME = /esc cancel|esc interrupt|esc to interrupt|◉ Working/;

// Backends that run ANOTHER backend's binary and therefore draw that binary's
// interactive UI. Every branch below classifies the UI, not the routing name,
// so these must be folded onto the UI's owner BEFORE the branches run.
//
//   litellm   — config/backends.conf maps it with `litellm) echo "claude"`:
//               Claude Code pointed at a LiteLLM proxy via ANTHROPIC_BASE_URL.
//   fakeclaude — the fake-hub fixture CLI, claude-shaped on purpose (#24541).
//
// Without this, both names fell through to the generic shell-shaped branch at
// the bottom of each classifier. That branch is not claude-aware in either
// direction: classifyReadiness() reads a `$`-ending shell prompt as 'ready',
// so a just-relaunched relay asked for work and typed the task prompt before
// Claude Code was up; and classifyPane() has isWorking=false and looks for
// `>`/`$` line endings, so it never sees claude's `⏵⏵` idle footer and a
// finished turn stayed WORKING forever. A litellm relay therefore held a task
// with nothing in the log after "Task credential refreshed".
function normalizePaneBackend(backend) {
  if (backend === 'litellm' || backend === 'fakeclaude') return 'claude';
  return backend;
}

// Interactive pane classifier states. Keep this vocabulary small and explicit:
// "not complete" splits into active work vs. human input needed so the relay
// never reports success for a turn that is actually sitting at a question.
const PANE_STATE_WORKING = 'WORKING';
const PANE_STATE_BLOCKED_ON_HUMAN = 'BLOCKED_ON_HUMAN';
const PANE_STATE_IDLE_COMPLETE = 'IDLE_COMPLETE';
// A retryable API failure left the CLI parked at its idle prompt with the
// response truncated (kubestellar/hive#5094). This is NOT completion and NOT a
// stall: the turn ended, but it ended in an error, and the same request can
// succeed on a retry.
const PANE_STATE_TRANSIENT_API_ERROR = 'TRANSIENT_API_ERROR';
// An API failure a retry CANNOT clear — an authorization refusal or an exhausted
// quota — left the CLI parked at its idle prompt. Also not completion: the turn
// ended having shipped nothing. Retrying it would loop the agent against a wall,
// so this is failed at once rather than nudged.
const PANE_STATE_FATAL_API_ERROR = 'FATAL_API_ERROR';
// An API failure matching NEITHER curated list ended the turn at the idle
// prompt (kubestellar/hive#5121). Still not completion: the turn shipped
// nothing. Nobody can say from a pattern table whether a retry clears it, so
// it takes the bounded transient path — if it was retryable the retry wins,
// and if not the budget runs out and the task is handed back as an honest
// environment failure. Either way, never a fabricated completion.
const PANE_STATE_UNKNOWN_API_ERROR = 'UNKNOWN_API_ERROR';

const OMP_BUSY_STATUS_WORD_RE = /\b(?:Working|Running)…/;
const OMP_ACTIVITY_ROW_RE = /^\s*⎋\s+\S/m;
const OMP_BRAILLE_SPINNER_ELAPSED_RE = /[⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏]\s+\d+(?:\.\d+)?[smh]\b/;

// ── Transient API-error recovery (kubestellar/hive#5094) ─────────────────────
//
// THE DEFECT: Claude Code prints a turn-duration summary ("✻ Cogitated for
// 9m 24s") whenever a turn ENDS — including when it ends in an API error — and
// classifyTmuxPane's claude branch matched exactly that line as its completion
// marker. An errored turn was therefore indistinguishable from a finished one,
// so the relay reported task_complete for work that shipped nothing. Observed
// live: issue #5061 was picked up at 11:46:38 and booked "completed" at
// 11:57:40 with no PR, its half-written work still uncommitted in the tree.
//
// These patterns mirror src/pkg/agent/manager.go's transientAPIErrorPatterns
// (#4697), which the hub's own fleet has used for this same error since. Keep
// the two lists in step. Membership is deliberately narrow: every entry must be
// an error where REPEATING THE SAME REQUEST CAN SUCCEED.
const TRANSIENT_API_ERROR_PATTERNS = [
  'connection lost mid-response',
  // Claude Code 2.1.x wording for the same cut-off-mid-stream failure
  // (hivecommons/hive#7855): "API Error: Connection closed mid-response.
  // The response above may be incomplete." Older CLIs said "lost".
  'connection closed mid-response',
  // And its "Response stalled mid-stream" sibling, already in the Go list.
  'stalled mid-stream',
  // "API Error: the response stopped arriving. The response above may be
  // incomplete." — the same cut-off mid-stream failure (hivecommons/hive#9940).
  'response stopped arriving',
  'connection error',
  'request timed out',
  'overloaded_error',
];
// 500/502/503/529 are retryable upstream failures. Whole tokens only, so a
// request id or token count under the same "API Error:" chrome cannot trip it.
const TRANSIENT_API_ERROR_STATUS_RE = /\b(?:500|502|503|529)\b/;
// Errors a retry CANNOT fix. Claude Code renders every API failure under the
// same "API Error:" prefix, so a substring match alone cannot tell an
// overloaded upstream from a refused one — these are re-checked separately and
// veto the retry, exactly as the hub path does via
// lineShowsUpstreamAuthorizationError / paneShowsQuotaExhausted. Nudging one of
// these loops the agent against a wall and burns tokens to no effect.
const UNRETRYABLE_API_ERROR_PATTERNS = [
  'not allowed to access model',
  'team not allowed to access',
  'exceeded your monthly quota',
  'used all your copilot free chat requests',
  'individual quota reached',
  'budget_exceeded',
  'budget has been exceeded',
  'provider spending limit reached',
  'refused the request on a spending limit',
  'gone over your budget allowance',
  'bobcoins',
];
// 403 is authorization, not authentication: the caller IS identified and is not
// permitted, so neither a retry nor a login changes anything (#4400).
const UNRETRYABLE_API_ERROR_STATUS_RE = /\bAPI Error: 403\b/i;
// agy renders provider quota exhaustion WITHOUT the "API Error:" chrome — a
// bare banner the chrome gate below rejects before any pattern is consulted
// (kubestellar/hive#6541, the third chrome-less case the #5121 residual note
// predicted):
//
//   ⚠ Individual quota reached. Please upgrade your subscription to increase
//     your limits. Resets in 38m29s.
//
// Left undetected, the relay kept dispatching tasks into the quota-blocked CLI
// and booked each one as an [environment] failure 20 minutes later. The anchor
// here is agy's own error glyph at line start — the analogue of Claude's
// "● API Error:" bullet — paired with the quota wording, so two independent
// signals are still required: an agent whose completed-turn PROSE merely
// mentions "individual quota reached" (this repo contains the string) does not
// start its line with the ⚠ chrome and is not tripped.
const CHROMELESS_QUOTA_BANNER_RE = /^\s*⚠\s[^\n]*\bquota reached\b/i;
// The visible tail the error must appear in. Matching the whole pane would let
// an error the agent already recovered from read as current.
const TRANSIENT_API_ERROR_TAIL_LINES = 12;

// ── Quota exhaustion, separated from the rest of the unretryable set (#6541) ──
//
// paneShowsUnretryableAPIError above answers one question: "can a retry clear
// this?" — and for an authorization refusal and an exhausted quota the answer is
// equally no. But they are not the same KIND of no, and the difference is what
// the relay's follow-up comment on #6541 is about:
//
//   - An authorization refusal ("not allowed to access model", API Error: 403)
//     is a property of the CONFIGURATION. It is not time-bounded and nothing
//     changes until an operator changes something.
//   - A quota exhaustion is a property of the provider ACCOUNT, it applies to
//     every task this contributor could be given, and it EXPIRES — agy prints
//     the expiry in plain text ("Resets in 4h42m28s").
//
// Treating the second like the first is the remaining defect: the relay
// correctly classified every quota cycle and then asked the hub for another
// task anyway, so a 4h42m window produced a steady drip of failed hive issues,
// each one a real provider round-trip (the reporter confirmed two rejections 45
// seconds apart carrying distinct provider error IDs).
//
// This subset is deliberately NOT all of UNRETRYABLE_API_ERROR_PATTERNS: only
// the wordings that mean "you have run out for now", never the ones that mean
// "you may not". Getting that wrong in the permissive direction would park a
// relay for an hour on a misconfiguration it should have reported immediately.
const QUOTA_EXHAUSTION_PATTERNS = [
  'exceeded your monthly quota',
  'used all your copilot free chat requests',
  'individual quota reached',
  'budget_exceeded',
  'budget has been exceeded',
  'provider spending limit reached',
  'refused the request on a spending limit',
  'gone over your budget allowance',
  'upgrade your subscription to increase your limits',
];

// "Resets in 4h42m28s" / "Resets in 38m29s" / "resets in 90s". Anchored on the
// verb so a duration elsewhere on the line (a turn timer, a token count) is not
// read as an expiry.
const QUOTA_RESET_RE = /\bresets?\s+in\s+((?:\d+\s*[dhms]\s*)+)/i;
const QUOTA_RESET_UNIT_MS = { d: 86400000, h: 3600000, m: 60000, s: 1000 };

// parseQuotaResetMs returns the milliseconds until the stated reset, or null
// when the line carries no parseable expiry. Returns null rather than 0 for an
// all-zero duration: "Resets in 0s" is more likely a render artifact than a
// promise that the quota is already back, and the caller's fallback window is
// the safer answer.
function parseQuotaResetMs(line) {
  const m = QUOTA_RESET_RE.exec(String(line || ''));
  if (!m) return null;
  let total = 0;
  const parts = m[1].match(/\d+\s*[dhms]/gi) || [];
  for (const part of parts) {
    const value = parseInt(part, 10);
    const unit = part[part.length - 1].toLowerCase();
    if (!Number.isFinite(value) || !QUOTA_RESET_UNIT_MS[unit]) return null;
    total += value * QUOTA_RESET_UNIT_MS[unit];
  }
  return total > 0 ? total : null;
}

// Claude Code's limit line states a CALENDAR reset, not a countdown. Observed
// verbatim as the last output line of a headless `claude -p` run that exited 1
// within two seconds (a contributor on a production hive, out of their weekly
// allowance; the separator is U+00B7):
//
//   You've hit your weekly limit · resets Dec 1, 3pm (UTC)
//
// The shapes below are the ones the CLI's own message builder prints, not
// guesses from that one line:
//
//   resets 3pm (UTC)               the reset is at most 24 hours away,
//                                  INCLUDING one that has just passed
//   resets 3:30pm (UTC)            any of the forms, with minutes
//   resets Dec 1, 3pm (UTC)        further off, same year
//   resets Jan 2, 2027, 3pm (UTC)  the year appears when it is not this year
//
// Always a 12-hour clock with am/pm, and always the zone in parentheses
// straight after it. THE ZONE IS THE CLI PROCESS'S OWN: `UTC` in a container,
// an IANA name such as `America/New_York` on a workstation. Whatever it is,
// Intl resolves it here, so the answer does not depend on the relay sharing
// the CLI's zone. A line with no zone, or one Intl does not know, returns
// null: a deadline is never built on a guessed zone.
//
// BOUNDED. A wait past eight days returns null rather than a deadline. That
// also catches a date with no year that has already passed: it rolls to next
// year and fails here.
const CLAUDE_LIMIT_RESET_MAX_MS = 8 * 24 * 60 * 60 * 1000;
const CLAUDE_LIMIT_RESET_RE =
  /\bresets\s+(?:([A-Za-z]{3,9})\.?\s+(\d{1,2}),?\s+(?:(\d{4}),?\s+)?)?(\d{1,2})(?::(\d{2}))?\s*([ap]m)\s*\(([^()]*)\)/i;
// What an IANA zone name can look like (America/Argentina/Buenos_Aires,
// Etc/GMT+2, UTC). Anything else never reaches Intl.
const CLAUDE_LIMIT_ZONE_NAME_RE = /^[A-Za-z][A-Za-z0-9_+\-/]{0,63}$/;
const CLAUDE_LIMIT_MONTHS = [
  'january', 'february', 'march', 'april', 'may', 'june',
  'july', 'august', 'september', 'october', 'november', 'december',
];
// The CLI prints the time-only form for a reset that has JUST PASSED as well
// as for one still ahead. A relay whose task was refused at 14:59:59 for a
// 15:00 reset reads the line at 15:00:01; taking "the next 3pm" there would
// park it for a day over a limit that lifted a second ago. Inside this window
// a time-only reset behind the clock is not a deadline at all.
const CLAUDE_LIMIT_JUST_PASSED_MS = 10 * 60 * 1000;

// claudeLimitZoneClock returns a formatter that reads an instant as wall-clock
// fields in the named zone, or null when Intl does not know the zone.
function claudeLimitZoneClock(zone) {
  if (!CLAUDE_LIMIT_ZONE_NAME_RE.test(zone)) return null;
  try {
    return new Intl.DateTimeFormat('en-US', {
      timeZone: zone, hourCycle: 'h23',
      year: 'numeric', month: 'numeric', day: 'numeric',
      hour: 'numeric', minute: 'numeric', second: 'numeric',
    });
  } catch (_) {
    return null; // RangeError: not a zone this runtime has
  }
}

// claudeLimitWallClock reads utcMs on the zone's wall clock and returns it as
// if those fields were UTC, so wall times can be compared and stepped with
// plain Date arithmetic. (That value minus utcMs is the zone's offset.)
function claudeLimitWallClock(clock, utcMs) {
  const f = {};
  for (const part of clock.formatToParts(new Date(utcMs))) f[part.type] = parseInt(part.value, 10);
  return Date.UTC(f.year, f.month - 1, f.day, f.hour % 24, f.minute, f.second);
}

// claudeLimitInstant returns the UTC instant at which the zone's wall clock
// reads the given fields. The zone's offset is taken at a first estimate and
// then again at the corrected instant, which settles every wall time that
// exists exactly once. One that a clock change skips or repeats lands on one
// side of the change or the other, an hour apart; for a hold deadline either
// is acceptable.
function claudeLimitInstant(clock, year, month, day, hour, minute) {
  const wall = Date.UTC(year, month, day, hour, minute);
  const offsetAt = (utcMs) => claudeLimitWallClock(clock, utcMs) - Math.floor(utcMs / 1000) * 1000;
  const estimate = wall - offsetAt(wall);
  return wall - offsetAt(estimate);
}

// parseClaudeLimitResetMs returns the milliseconds from nowMs until the reset
// the line states, or null when it states none this function may trust. The
// clock is a parameter so the answer is a pure function of its inputs.
//
//   - Month, day and year: that date. Already past is null.
//   - Month and day: the next time that date comes round, this year or next.
//   - Time only: today in the stated zone if still ahead, else tomorrow,
//     except inside CLAUDE_LIMIT_JUST_PASSED_MS, which is null.
//
// Never zero or negative: the result is a wait.
function parseClaudeLimitResetMs(line, nowMs = Date.now()) {
  if (!Number.isFinite(nowMs)) return null;
  const m = CLAUDE_LIMIT_RESET_RE.exec(String(line || ''));
  if (!m) return null;

  const clock = claudeLimitZoneClock(m[7].trim());
  if (!clock) return null;

  const hour12 = parseInt(m[4], 10);
  const minute = m[5] ? parseInt(m[5], 10) : 0;
  if (hour12 < 1 || hour12 > 12 || minute > 59) return null;
  const hour = (hour12 % 12) + (m[6].toLowerCase() === 'pm' ? 12 : 0);

  // Today's date where the CLI is, which is not always today's date in UTC.
  const today = new Date(claudeLimitWallClock(clock, nowMs));
  let at = null;
  if (m[1]) {
    const word = m[1].toLowerCase();
    const month = CLAUDE_LIMIT_MONTHS.findIndex((name) => name.startsWith(word));
    const day = parseInt(m[2], 10);
    if (month < 0) return null;
    const years = m[3]
      ? [parseInt(m[3], 10)]
      : [today.getUTCFullYear(), today.getUTCFullYear() + 1];
    for (const year of years) {
      // Date.UTC rolls an impossible day forward (Feb 30 becomes Mar 2); a
      // date that does not survive the round trip does not exist that year.
      const check = new Date(Date.UTC(year, month, day));
      if (check.getUTCMonth() !== month || check.getUTCDate() !== day) continue;
      const candidate = claudeLimitInstant(clock, year, month, day, hour, minute);
      if (candidate > nowMs) { at = candidate; break; }
    }
  } else {
    const y = today.getUTCFullYear();
    const mo = today.getUTCMonth();
    const d = today.getUTCDate();
    at = claudeLimitInstant(clock, y, mo, d, hour, minute);
    if (at <= nowMs) {
      if (nowMs - at <= CLAUDE_LIMIT_JUST_PASSED_MS) return null;
      // Date.UTC carries day + 1 over a month or year end by itself.
      at = claudeLimitInstant(clock, y, mo, d + 1, hour, minute);
    } else {
      // A reset just before the zone's midnight, read just after it: today's
      // occurrence is a day ahead, but yesterday's has only just passed.
      const before = claudeLimitInstant(clock, y, mo, d - 1, hour, minute);
      if (Number.isFinite(before) && before <= nowMs && nowMs - before <= CLAUDE_LIMIT_JUST_PASSED_MS) return null;
    }
  }
  if (at === null || !Number.isFinite(at)) return null;
  const wait = at - nowMs;
  if (wait <= 0 || wait > CLAUDE_LIMIT_RESET_MAX_MS) return null;
  return wait;
}

// Codex uses a square error glyph, not "API Error:". Keep the glyph and
// refusal at column zero; indented prompt/prose rows and fenced examples are not UI.
// Scan fence context before taking the tail so a long quoted example stays inert.
function codexQuotaExhaustion(text) {
  const lines = String(text).trimEnd().split('\n');
  let fence = null;
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i];
    const marker = /^\s*(?:[›•]\s*)?(`{3,}|~{3,})/.exec(line);
    if (marker) {
      if (!fence) fence = marker[1][0];
      else if (marker[1][0] === fence) fence = null;
      continue;
    }
    // The refusal plus wrapped links and model menu outlive the 12-line API tail.
    if (fence || i < lines.length - 24) continue;
    if (!/^■\s+You[’']ve hit your usage limit\./i.test(line)) continue;
    const banner = [line.trim()];
    // Preserve wrapped reset information in the operator-facing reason without
    // including the model-switch menu (which we must never select automatically).
    for (let j = i + 1; j < lines.length && /^\s+\S/.test(lines[j]); j++) {
      banner.push(lines[j].trim());
    }
    return { line: banner.join(' '), resetMs: null, requiresRecovery: true };
  }
  return null;
}

// paneQuotaExhaustion reports the quota banner in the visible tail, if any, as
// { line, resetMs, requiresRecovery? } — resetMs is null without a reliable expiry;
// requiresRecovery forbids a timed release for Codex's ambiguous clock time. Returns
// null when the tail carries no quota banner at all, INCLUDING when it carries
// some other unretryable error: an authorization refusal must keep taking the
// plain fatal path.
//
// Gated exactly as paneShowsUnretryableAPIError is, and for the same reason: a
// bare substring match would let an agent that merely WRITES about quotas —
// this repo's own sources contain every string in the list — park its relay.
// Codex's ■ refusal, agy's ⚠ banner, or Claude's "API Error:" chrome, plus the
// wording. Two independent signals, never one.
// headlessQuotaExhaustion classifies a failed headless CLI's final diagnostic
// line. `codex exec` prints "ERROR: You've hit your usage limit..." on stderr
// rather than the TUI's ■ banner. Only the last non-empty line counts, so
// quoted refusal text earlier in task output cannot park the relay. The reset
// text has no timezone, so recovery is always required.
//
// Claude Code (`claude -p`) has its own line, and until it was listed here a
// contributor on a production hive who had used up their weekly allowance was
// given twelve more assignments in thirty hours: each run exited 1 within two
// seconds, the relay reported an ordinary failure and asked for work again,
// and every one of those assignments booked a failure cooldown on an issue
// nothing was wrong with. The line, verbatim (the separator is U+00B7):
//
//   You've hit your weekly limit · resets Dec 1, 3pm (UTC)
//
// That is the only wording seen live. The others accepted here are the ones
// the CLI's own message builder can produce for the same refusal, which is
// `You've hit your <name>` or `You're out of usage credits`, then optionally
// ` · resets ...`:
//
//   You've hit your limit                        (no name: the fallthrough
//                                                 when overage is rejected)
//   You've hit your <one or two words> limit     (weekly is the one seen; for
//                                                 example session, 5-hour)
//   You've hit your org's monthly spend limit
//   You've hit your channel's monthly spend limit
//   You're out of usage credits
//
// Matched as conservatively as the Codex rule: the last line only, anchored at
// its first character, so the sentence quoted in task output or inside a shell
// command is inert. And the sentence must END there, or go on only with a full
// stop or the middle dot that introduces the reset: prose that merely starts
// the same way ("...weekly limit of three retries") is not the CLI's refusal.
// "rate limit" is left out on purpose. That is a throttle that clears in
// seconds, not an allowance that is spent, and the ordinary failure path
// already handles it.
//
// With a reset parseClaudeLimitResetMs can read, the result is
// { resetMs, calendarReset: true } and the hold releases at that time. Without
// one (no reset on the line, no zone, a time-only reset that has just passed,
// one past the bound) it is { resetMs: null } and NOT requiresRecovery: the
// caller's bounded fallback window applies and the relay tries again after it.
// Codex needs requiresRecovery because its clock time can never be trusted;
// here an unread reset is the exception, and parking a contributor until
// someone restarts the relay is too high a price for it. nowMs is injected for
// tests.
//
// Each backend keeps its own rule: the Codex line under `claude`, or the
// Claude line under `codex` or under a proxy backend that merely runs the
// claude binary, is somebody's task output and not this CLI's refusal.
const CLAUDE_HEADLESS_LIMIT_RE = new RegExp('^(?:' + [
  'You[’\']ve hit your (?!(?:[A-Za-z0-9-]+\\s+)?rate\\s)(?:[A-Za-z0-9][A-Za-z0-9-]*\\s+){0,2}limit',
  'You[’\']ve hit your (?:org|channel)[’\']s monthly (?:spend|usage) limit',
  'You[’\']re out of usage credits',
].join('|') + ')\\s*(?:$|[.·])', 'i');

function headlessQuotaExhaustion(diagnostic, backend, nowMs = Date.now()) {
  const line = String(diagnostic || '').trim();
  if (backend === 'codex') {
    if (!/^ERROR:\s+You[’']ve hit your usage limit\./i.test(line)) return null;
    return { line: line.slice(0, 500), resetMs: null, requiresRecovery: true };
  }
  // fakeclaude (fake-hub fixture, #24541) prints the same limit line the
  // claude CLI prints, so the fixture's quota refusal is booked by the real
  // hold logic rather than a parallel one.
  if (backend === 'claude' || backend === 'fakeclaude') {
    if (!CLAUDE_HEADLESS_LIMIT_RE.test(line)) return null;
    const resetMs = parseClaudeLimitResetMs(line, nowMs);
    if (resetMs === null) return { line: line.slice(0, 500), resetMs: null };
    return { line: line.slice(0, 500), resetMs, calendarReset: true };
  }
  return null;
}

function paneQuotaExhaustion(text) {
  const codex = codexQuotaExhaustion(text);
  if (codex) return codex;
  const lines = paneTail(text, TRANSIENT_API_ERROR_TAIL_LINES).split('\n');
  for (const line of lines) {
    const lower = line.toLowerCase();
    const chromed = CHROMELESS_QUOTA_BANNER_RE.test(line) || lower.includes('api error:');
    if (!chromed) continue;
    if (!QUOTA_EXHAUSTION_PATTERNS.some((pat) => lower.includes(pat))) continue;
    // The expiry may be on the banner line or wrapped onto the next one, so
    // parse against the whole tail once a banner is confirmed. Confirmation
    // stays line-wise; only the duration lookup widens.
    return {
      line: line.trim(),
      resetMs: parseQuotaResetMs(line) ?? parseQuotaResetMs(lines.join(' ')),
    };
  }
  return null;
}

// Claude Code's "Bypass Permissions mode" consent dialog, shown once per user
// config when a session starts in bypassPermissions mode and
// skipDangerousModePermissionPrompt is not set in the user settings:
//
//   WARNING: Claude Code running in Bypass Permissions mode
//   ...
//   ❯ 1. No, exit
//     2. Yes, I accept
//   Enter to confirm · Esc to exit
//
// The DEFAULT selection is "No, exit", so a bare Enter (what the generic
// "Enter to confirm" handling sends) declines and Claude exits to the shell.
// Accepting takes Down, then Enter. All three strings are required so a
// transcript that merely quotes one of them cannot match.
const CLAUDE_BYPASS_CONSENT_TAIL_LINES = 25;
const CLAUDE_BYPASS_CONSENT_TITLE_RE = /Bypass Permissions mode/;
const CLAUDE_BYPASS_CONSENT_ACCEPT_RE = /Yes, I accept/;
const CLAUDE_BYPASS_CONSENT_DECLINE_RE = /No, exit/;
const CLAUDE_BYPASS_CONSENT_ACCEPT_SELECTED_RE = /^\s*[❯>›]\s*(?:\d+\.\s*)?Yes, I accept/m;

// claudeBypassConsent reports whether the consent dialog is on screen and
// whether its selection cursor is already on "Yes, I accept".
function claudeBypassConsent(text) {
  const recent = paneTail(text, CLAUDE_BYPASS_CONSENT_TAIL_LINES);
  const present = CLAUDE_BYPASS_CONSENT_TITLE_RE.test(recent) &&
    CLAUDE_BYPASS_CONSENT_ACCEPT_RE.test(recent) &&
    CLAUDE_BYPASS_CONSENT_DECLINE_RE.test(recent);
  return { present, acceptSelected: present && CLAUDE_BYPASS_CONSENT_ACCEPT_SELECTED_RE.test(recent) };
}

// Claude Code's fullscreen-renderer upsell, drawn after the trust and
// Bypass Permissions gates while ~/.claude.json's fullscreenUpsellSeenCount is
// below its cap (hivecommons/hive#22725):
//
//   Try the new fullscreen renderer?
//   ...
//   ❯ 1. Yes, try it
//     2. Not now
//   Enter to confirm · Esc to cancel
//
// The modal hides the footer chrome classifyReadiness reads as ready, so
// unrecognised it fell through to 'starting' and the relay waited silently
// for CLI_READY_TIMEOUT_MS. The answer is always "Not now": switching the
// agent (and, in local mode, the contributor's shared config) to another
// renderer is not the relay's call. Title and both options are required so a
// transcript that merely quotes the title cannot match.
const CLAUDE_FULLSCREEN_UPSELL_TAIL_LINES = 25;
function claudeFullscreenUpsell(text) {
  const recent = paneTail(text, CLAUDE_FULLSCREEN_UPSELL_TAIL_LINES);
  return /Try the new fullscreen renderer\?/.test(recent) &&
    /\d\.\s*Yes, try it/.test(recent) &&
    /2\.\s*Not now/.test(recent);
}

function blockingPromptKey(text, backend) {
  backend = normalizePaneBackend(backend);
  // codex: "Do you trust the contents of this directory?" → 1. Yes, continue
  if (/Do you trust the contents of this directory/.test(text)) return '1';
  // codex: "✨ Update available[!] x -> y" → 3. Skip until next version.
  // Deliberately NOT "1. Update now": that shells out to `npm install -g`
  // inside the container — slow, needs network, can fail half-way, and drifts
  // the CLI version out from under the image. "Skip until next version" also
  // persists, so this prompt stops coming back on every restart the way a
  // plain "Skip" would.
  if (/Update available/.test(text) && /Skip until next version/.test(text)) return '3';
  // claude: the Bypass Permissions consent. Never a bare Enter (the default
  // selection is "No, exit"): move to "Yes, I accept" first. The caller must
  // send the keys one at a time and confirm the selection moved (see
  // answerClaudeBypassConsent in bin/contributor-relay.js); when the cursor is
  // already on "Yes, I accept" a bare Enter is correct and null is returned.
  if (backend === 'claude') {
    const consent = claudeBypassConsent(text);
    if (consent.present) return consent.acceptSelected ? null : 'Down';
    // The fullscreen-renderer upsell: option 2 is "Not now".
    if (claudeFullscreenUpsell(text)) return '2';
  }
  const recent = paneTail(text, 15);
  // claude: the folder trust prompt opens with the cursor on "No, exit", so a
  // bare Enter quits the CLI. Down moves to "Yes, I trust this folder"; the
  // caller appends Enter. A pane whose cursor is already on Yes needs no move.
  if (backend === 'claude' && /^\s*[❯>]\s*(?:\d+\.\s*)?No, exit/m.test(recent) && /Yes, I trust/.test(recent)) return 'Down';
  // agy: "Terms of Service & Data Use" ends on a [Previous] [Done] button row
  // with focus on the CHECKBOX above it, where Enter toggles consent instead of
  // advancing ("enter Toggle"). A bare Enter therefore never leaves this page.
  // When the data-use/telemetry checkbox defaults to checked ([x]/[✓]), toggle
  // it off with Enter first before moving Down Right to [Done] so auto-dismiss
  // does not silently opt the contributor into telemetry (#24071). When already
  // unchecked ([ ]), Down Right moves straight to [Done]; the caller appends
  // Enter. The other two steps (theme picker, folder trust) do advance on a
  // bare Enter and deliberately fall through to null.
  if (backend === 'agy' && /\[(?:Previous|Back)\]\s+\[Done\]/.test(recent)) {
    const tosTail = paneTail(text, 25);
    if (/Terms of Service & Data Use/.test(tosTail)) {
      return /\[[xX✓✔]\]/.test(tosTail) ? 'Enter Down Right' : 'Down Right';
    }
  }
  // agy: post-error feedback survey — "How's the CLI experience so far? Help us
  // improve: [1] Good [2] Fine [3] Bad [0] Skip" (#6541, rendered right after
  // the quota banner). Skip it: answering a satisfaction survey is not the
  // relay's call to make, and 0 persists nothing. Both halves are required so
  // a transcript that merely QUOTES the survey (this comment does) cannot
  // match without the numbered option row.
  if (backend === 'omp' && /press enter to skip/i.test(recent)) return null;
  if (backend === 'agy' && /How'?s the CLI experience so far/i.test(recent) && /\[0\]\s*Skip/.test(recent)) return '0';
  return null;
}


function classifyReadiness(text, backend) {
  backend = normalizePaneBackend(backend);
  if (backend === 'codex' && codexQuotaExhaustion(text)) return 'quota-exhausted';
  // fakeclaude was folded onto claude above: its login wall and ready chrome
  // use claude's wording so a client test of the interactive path exercises
  // THIS classifier, not a special case. It draws no consent/trust menus, so
  // only the readiness half is shared.
  if (backend === 'claude') {
      // Order matters, as it does for bob and codex below: the blocked states
      // are classified FIRST, so a pane sitting on a login or trust gate is
      // never reported ready by persistent chrome it happens to draw as well.
      if (/Not logged in|Please run \/login/.test(text)) return 'needs-login';
      // The first-run login chooser. It is NOT the same screen as the two
      // patterns above: those are what a signed-out CLI prints once it is past
      // onboarding, while this is onboarding itself, and it appears whenever
      // ${HOME}/.claude.json lacks hasCompletedOnboarding — including when the
      // OAuth credential sitting next to it is perfectly valid (see
      // seed_claude_config in bin/contributor-agent.sh, and #4596). Matching
      // nothing, the pane fell through every branch here to 'starting', so the
      // relay polled a menu that could never clear itself and handed the task
      // back at CLI_READY_TIMEOUT_MS with "CLI did not become ready within
      // timeout" — a timeout, for a CLI that was up and waiting for an answer.
      // Classifying it 'needs-login' is what puts the boxed
      // BACKEND_LOGIN_HELP banner on screen, which names the attach command
      // and /login instead.
      //
      // Deliberately not 'onboarding': the auto-dismiss path answers menus
      // with a keystroke, and picking an option here starts a browser OAuth
      // flow that nothing in a container can finish. A human has to attach.
      if (/Select login method/.test(text)) return 'needs-login';
      if (/Choose the text style|trust this folder/.test(text)) return 'onboarding';
      if (claudeBypassConsent(text).present) return 'onboarding';
      if (claudeFullscreenUpsell(text)) return 'onboarding';
      // The first alternation below is startup-only: a welcome banner, the
      // account line printed just after login, the first-run tip. That made
      // claude readiness a one-shot property of the SPLASH SCREEN — and
      // cliReady is cleared on EVERY task exit (stopAgentForTaskExit), then
      // re-latched only from here. Once the splash had scrolled away, a
      // perfectly healthy idle pane matched none of these, so the latch never
      // re-latched: every task prompt after the first was queued instead of
      // typed, and each of those tasks was handed back at CLI_READY_TIMEOUT_MS
      // with "CLI never became ready" (kubestellar/hive#5156, seen again in
      // #5650). Recovery depended on a fresh splash, which needs the CLI to
      // actually exit — and quitLiveCLI()'s two C-c keystrokes routinely do not
      // end claude.
      //
      // The second alternation is the footer chrome a live claude draws at ALL
      // times, splash or not: the auto-mode indicator, the agents hint, the
      // shift+tab cycle hint, and the in-turn interrupt hint. It is the same
      // evidence classifyTmuxPane's claude hasIdlePrompt has always used — two
      // detectors reading one pane must not disagree about whether the CLI is
      // even there.
      //
      // Readiness asks "is the CLI up and past its gates", not "is it idle":
      // busy-vs-idle is classifyTmuxPane's job, and tmuxSendKeys separately
      // refuses to type into a pane whose foreground command is a shell. So
      // matching "esc to interrupt", which is drawn mid-turn, is correct here.
      if (/bypass permissions|Welcome back|Try "how does|medium.*effort|@gmail\.com|@.*\.com.*Organization/.test(text)) return 'ready';
      if (/⏵⏵|← for agents|shift\+tab to cycle|esc to interrupt/.test(text)) return 'ready';
    } else if (backend === 'copilot') {
      if (/copilot login|gh auth login/.test(text)) return 'needs-login';
      if (/Confirm folder trust|trust the files|Do you trust/.test(text)) return 'onboarding';
      if (COPILOT_IDLE_CHROME.test(text)) return 'ready';
    } else if (backend === 'gemini') {
      if (/not authenticated|login required/i.test(text)) return 'needs-login';
      if (/>\s*$|❯/.test(text)) return 'ready';
    } else if (backend === 'goose') {
      if (/goose is ready|> Enter to send|>\s*$|goose>|G\s*>/.test(text)) return 'ready';
    } else if (backend === 'bob') {
      // Order matters: the blocked states are checked FIRST because bob's
      // auth prompt contains the literal string "Bob-Shell" ("Enter Bob-Shell
      // API Key"). The former /Bob-Shell/ 'ready' test therefore reported a
      // bob stuck at the API-key prompt as READY, and the relay would dispatch
      // tasks into a pane that could never run them.
      if (/Enter Bob-Shell API Key|enter your Bob-Shell API key|Paste your API key here/i.test(text)) return 'needs-login';
      if (/Do you trust this folder|not trusted/i.test(text)) return 'onboarding';
      // Real prompt chrome of an authenticated, ready bob TUI. Matching the
      // status line ("Auto-approve:", "Tokens left:") or the boxed input hint
      // is far tighter than the old />\s*$/, which matched almost any pane
      // that happened to end in a '>' — including partially drawn frames.
      if (/Enter your prompt, \/ for commands|Auto-approve:|Tokens left:/.test(text)) return 'ready';
    } else if (backend === 'codex') {
      // Order matters, as it does for bob above: codex draws its version banner
      // and input chrome BEHIND a modal prompt, so the 'ready' patterns below
      // match a pane that is actually blocked on a menu. Classifying the modals
      // first is what stops the relay from typing a task prompt into a
      // "1. Yes, continue / 2. No, quit" list, where it is swallowed.
      if (/Do you trust the contents of this directory/.test(text)) return 'onboarding';
      if (/Update available/.test(text) && /Skip until next version/.test(text)) return 'onboarding';
      if (/Would you like to run the following command\?/.test(text) && /Yes, proceed/.test(text)) return 'onboarding';
      // codex renders its input marker as '›' (U+203A), not '>', and its
      // banner reads "OpenAI Codex (vX.Y.Z)" — never the literal "Codex CLI".
      // The three original patterns therefore matched NOTHING a real codex
      // pane ever contains, so readiness was never detected: every task was
      // queued and then handed back at CLI_READY_TIMEOUT_MS, and an
      // interactive codex contributor could not run a single task. Matching
      // the marker and the real banner is what makes the backend usable.
      // Safe against the modals above: those are classified first and return
      // 'onboarding', so a menu that also draws '›' never reaches here.
      if (/codex>|›|OpenAI Codex|Codex CLI|>\s*$/.test(text)) return 'ready';
    } else if (backend === 'pi') {
      if (/pi v\d|0\.0%|auto\)|\d+\.\d+%/.test(text)) return 'ready';
    } else if (backend === 'agy') {
      // Antigravity gates first run behind login plus a three-step wizard, and
      // every agent that shares a $HOME can re-enter it whenever another agent
      // writes antigravity-cli/cache/onboarding.json mode 600. Check the
      // visible tail only: old task output may quote the wizard text, and a
      // stale quote must not make a live prompt look blocked.
      //
      // paneTail: agy renders inline at the TOP of the pane (banner, input box
      // and its "? for shortcuts" footer all land in rows 1-16 of a 50-row
      // capture), so a plain last-15-rows slice of the raw text is rows 36-50
      // — always blank on a healthy, idle agy pane. That made getCLIState()
      // return 'starting' forever, waitForCLI() time out at
      // CLI_READY_TIMEOUT_MS, and every task handed back with "CLI never
      // became ready" (#6413). paneTail already trims trailing blank rows
      // before slicing, which keeps the "recent output only" intent above
      // intact while making the window track actual content instead of the
      // pane's fixed height.
      const recent = paneTail(text, 15);
      if (/not signed in|Select login method/i.test(recent)) return 'needs-login';
      // The post-error feedback survey ("How's the CLI experience so far?
      // [1] Good … [0] Skip", #6541) parks the input behind a modal exactly
      // like the first-run wizard does — and it outlives the turn that raised
      // it, so a fresh readiness wait would otherwise sit at 'starting' until
      // CLI_READY_TIMEOUT_MS. Classify it 'onboarding' so waitForCLI()'s
      // auto-dismiss path consults blockingPromptKey, which answers it with
      // "0" (Skip).
      if (/How'?s the CLI experience so far/i.test(recent) && /\[0\]\s*Skip/.test(recent)) return 'onboarding';
      if (/Choose your color scheme|Terms of Service & Data Use|Do you trust the contents|I trust this (?:folder|directory)|Welcome to (?:the )?Antigravity/i.test(recent)) return 'onboarding';
      // Both first-run wizard screens push their heading above the 15-line
      // tail on current agy: "Choose your color scheme:" sits ~25 lines above
      // the bottom (22-line theme preview box), and "Terms of Service & Data
      // Use" sits 16+ lines above the bottom. Check a wider tail only when the
      // live wizard footer is in the 15-line tail so stale scrollback prose
      // above a normal prompt still cannot match (#24071).
      if (/\[Next\]/.test(recent) && /enter Confirm/i.test(recent) && /Choose your color scheme/i.test(paneTail(text, 35))) return 'onboarding';
      if (/\[(?:Previous|Back)\]\s+\[Done\]/.test(recent) && /Terms of Service & Data Use/.test(paneTail(text, 25))) return 'onboarding';
      // agy shows "? for shortcuts" at the bottom when its interactive prompt
      // is ready. The generic />\s*$/ fires too early during splash, and the
      // wizard's selection cursor is also ❯.
      if (/\? for shortcuts/.test(recent)) return 'ready';
    } else if (backend === 'omp') {
      const recent = paneTail(text, 15);
      // kubestellar/hive#6639 tried to fix a rotating-splash-tip false
      // positive ("Tip: Log in to several accounts of the same provider…")
      // by stripping the "Tip:" paragraph out of the 15-line window before
      // testing onboarding/login. That stripping loop had no way to end: it
      // dropped every line from the "Tip:" line onward until a BLANK line,
      // but the very next line is always a "─"-filled rule (never blank),
      // so on every real capture it silently swallowed the rest of the
      // window — including the actual prompt and response — hiding a real
      // login/onboarding state behind a false 'ready' instead of a false
      // 'needs-login'. Worse, a live Hive OMP contributor (2026-09-11, after
      // 30 completed tasks) hit the ORIGINAL false positive by a different
      // route the tip fix never touched: the agent's own reply in a prior
      // turn plainly discussed authentication ("Authentication required:
      // please sign in to continue" — reproduced live in a disposable
      // session asking OMP to write exactly that sentence), and that turn's
      // prose was still inside the 15-line tail when OMP relaunched,
      // tripping needs-login on a pane that was fully idle and ready.
      //
      // Both are the same root cause: the CLI's real login/onboarding
      // prompts render at the point of interaction — the last couple of
      // non-blank lines, right where the input box sits — never buried
      // under a splash tip or a completed turn's own output. Narrowing the
      // window to the last 3 non-blank lines (checked directly: excludes
      // both captured false positives, still contains the whole two-line
      // omp_login/omp_onboarding fixtures) fixes both without needing to
      // parse out any particular piece of splash chrome.
      const cliEdge = paneTail(text, 3);
      if (/press enter to skip/i.test(cliEdge)) return 'onboarding';
      // omp's first-run setup wizard (hivecommons/hive#7678) is the exception
      // to the "login prompts render at the edge" rule above. It is a
      // multi-step full-screen form whose provider sign-in — "Signing in to
      // openai-codex", "Browser login: Open login URL", "Paste the
      // authorization code (or full redirect URL):" and an input box — sits a
      // dozen lines ABOVE the pane's bottom, with the status footer and the
      // "╰─" input corner (the persistent ready signal below) drawn under
      // it. A container started with no ~/.omp opens on exactly this screen;
      // the 3-line edge check missed it ("Complete login to finish." is
      // `login` as one word, and the "Sign in" button is twelve lines up),
      // the footer matched 'ready', and the relay typed the hub's task prompt
      // into the authorization-code box. These phrases are the wizard's own
      // chrome, not words an agent's reply or a splash tip would plausibly
      // contain — unlike a bare `login`, which the "`/login` again" tip in
      // omp_tip_mentions_login DOES contain — so they are safe to test across
      // the whole 15-line window, and a wizard is never 'ready'. It is also
      // never 'onboarding': the auto-dismiss path answers with Enter, which
      // here would submit an empty authorization code.
      if (/Setup step \d+ of \d+|Set up your providers|Signing in to \S|Browser login:|Paste the authorization code/i.test(recent)) return 'needs-login';
      if (/\b(?:sign in|log in|login|authentication required|credentials? required)\b/i.test(cliEdge)) return 'needs-login';
      // kubestellar/hive#6623/#6626 shipped this backend against a
      // hand-written fixture (a 6-line pane), never a real tmux capture at
      // the dimensions bin/contributor-agent.sh actually launches with
      // (`-x 200 -y 50`). Verified live against omp 18.1.16/18.1.17 at that
      // exact size: the welcome splash's "# for prompt actions" / "/ for
      // commands" hint text is real, but it renders inside a "Tips" panel
      // ABOVE a Tip-of-the-day banner, an "Update Available" banner, and the
      // status footer — so on a real capture those hints sit outside the
      // last-15-non-blank-line window `paneTail` returns (the same #6413
      // shape, one release later: an inline-rendered panel pushed out of a
      // fixed-size tail by the chrome that follows it). Worse, the splash
      // renders only until the FIRST reply: one live exchange scrolls it off
      // permanently, and every pattern below it stops matching for the rest
      // of the task — the exact one-shot-splash defect #5156/#5650 fixed for
      // claude, recurring here because the omp fixtures never exercised a
      // second turn. Nothing in 18.1.16/18.1.17 ever renders a "π >" prompt;
      // that pattern is kept only because it is harmless (never observed, so
      // it never fires) — see the classifyPane branch below for where its
      // absence actually broke busy/idle detection instead.
      if (/π\s*>|# for prompt actions|\/ for commands/.test(recent)) return 'ready';
      // The persistent signal: omp draws a status footer — icons, model
      // name, cwd, a running cost/token count, and a "─NN%─" context-usage
      // meter — immediately above the input box's "╰─" corner, on EVERY
      // frame once the TUI is up, splash or mid-conversation, idle or busy.
      // Captured live (omp 18.1.16/18.1.17, tmux -x 200 -y 50): present in
      // the first-run splash, in a plain idle prompt, in an active tool
      // call, and in a pane six exchanges deep with the splash long since
      // scrolled away.
      if (/─+\d+%─|^\s*╰─/m.test(recent)) return 'ready';
  } else {
    if (/>\s*$|❯|\$\s*$/.test(text)) return 'ready';
  }
  return 'starting';
}

function recentPaneLines(text, limit = 12) {
  return text
    .split('\n')
    .map(line => line.trim())
    .filter(Boolean)
    .slice(-limit);
}

// Why a blocked pane is blocked (kubestellar/hive#5281). BLOCKED_ON_HUMAN
// conflates two populations, and only one of them can be helped without a
// person:
//
//   question       — a plain "?", a y/N, an elicitation form. The agent forgot
//                    its standing instruction to decide for itself, and a
//                    one-line reminder is usually all it takes.
//   menu           — a numbered menu. Deliberately NOT nudge-eligible: a menu
//                    TUI may read typed text as a selection filter rather than
//                    as chat input, so covering it properly needs Escape
//                    handling this does not attempt.
//   human-required — login, credential entry, trust/consent, permission. Only
//                    a person can answer these, and typing at them is actively
//                    harmful.
const BLOCKED_REASON_QUESTION = 'question';
const BLOCKED_REASON_MENU = 'menu';
const BLOCKED_REASON_HUMAN_REQUIRED = 'human-required';

// The confirmation half of the old blockingPatterns list: prompts an agent
// working autonomously is entitled to answer for itself.
const QUESTION_BLOCKING_PATTERNS = [
  /\[[Yy]\/[Nn]\]|\([Yy]\/[Nn]\)|\b[Yy]es\/[Nn]o\b/,
  /\b(?:continue|proceed|confirm|approve|allow|deny|accept|reject|choose|select)\b.*\?/i,
  /\bPress Enter to continue\b/i,
  /\bEnter to confirm\b/i,
];

// The other half: prompts where a person is the only possible answer. Kept as
// its own list because it is a veto, not a detector — see
// classifyBlockedOnHumanReason.
const HUMAN_REQUIRED_BLOCKING_PATTERNS = [
  /\b(?:approval|consent|trust this folder|Do you trust|Confirm folder trust)\b/i,
  /\bpermission\b.*\b(?:allow|approve|confirm|continue|proceed)\b/i,
  /\b(?:allow|approve|confirm|continue|proceed)\b.*\bpermission\b/i,
  /\b(?:Allow|Approve|Run|Execute)\b.*\b(?:command|tool|edit|file|operation)\b/i,
  /\b(?:Paste|Enter).*(?:API key|token|code|password)\b/i,
];

// OMP structured Ask modal (hivecommons/hive#21991). When an omp agent calls
// its `ask` tool the turn is SUSPENDED on a bordered radio-choice dialog:
//
//   ╭─ Ask ─────────────────────────────────────╮
//   │ Other open PRs already cover this. Stand down? │
//   │ ❯ ◉ Stand down and discard local edits     │
//   │   ○ Stand down and keep local edits        │
//   │   Submit                                   │
//   ╰────────────────────────────────────────────╯
//     ⎋ Deciding whether to open a redundant PR
//   ❓ > model > cwd ───────────20%───
//   ╰─
//
// The activity row ("⎋ …") stays on screen while the dialog waits, so the
// omp branch of classifyPane read the pane as WORKING and the task never
// raised the blocked/attention signal. None of the generic detectors below
// match it either: the line above the prompt is footer chrome, not a "?", and
// the choices are radio rows, not a numbered menu.
//
// Only a LIVE dialog counts: the heading, a cursor-selected radio row and the
// Submit row must sit in the recent tail, and everything after the Submit row
// must be the short run of dialog border / activity row / footer that omp
// draws under it, carrying the ❓ waiting icon. An answered Ask that scrolled
// up above later output, or prose quoting the dialog, fails one of those.
const OMP_ASK_TAIL_LINES = 20;
const OMP_ASK_MAX_TRAILING_LINES = 6;
function stripOmpAskChrome(line) {
  return line.replace(/^[│\s]+/, '').replace(/[│\s]+$/, '');
}
function paneShowsOmpAskModal(text) {
  const lines = String(text || '').split('\n').filter(line => line.trim()).slice(-OMP_ASK_TAIL_LINES);
  let heading = -1;
  for (let i = lines.length - 1; i >= 0; i--) {
    if (/^\s*╭─+\s*Ask\b/.test(lines[i])) { heading = i; break; }
  }
  if (heading < 0) return false;
  const body = lines.slice(heading + 1).map(stripOmpAskChrome);
  let submit = -1;
  for (let i = body.length - 1; i >= 0; i--) {
    if (/^(?:❯\s*)?\[?\s*Submit\s*\]?$/.test(body[i])) { submit = i; break; }
  }
  if (submit < 0) return false;
  const choices = body.slice(0, submit);
  const radioRows = choices.filter(line => /^(?:❯\s*)?[◉○]\s+\S/.test(line));
  if (radioRows.length < 2 || !radioRows.some(line => /^❯\s*[◉○]/.test(line))) return false;
  const trailing = body.slice(submit + 1);
  return trailing.length <= OMP_ASK_MAX_TRAILING_LINES && trailing.some(line => line.includes('❓'));
}

// classifyBlockedOnHumanReason returns one of the BLOCKED_REASON_* constants,
// or null when the pane is not blocked at all.
function classifyBlockedOnHumanReason(text) {
  // A live omp Ask dialog is a selection widget: typed prose would land in it
  // as keystrokes and Enter would accept whatever default is highlighted
  // (possibly destructive). So it is never a nudge-eligible QUESTION; the
  // human-required veto still wins when its wording asks for one (#21991).
  if (paneShowsOmpAskModal(text)) {
    const recent = recentPaneLines(text, OMP_ASK_TAIL_LINES).join('\n');
    if (HUMAN_REQUIRED_BLOCKING_PATTERNS.some(re => re.test(recent))) {
      return BLOCKED_REASON_HUMAN_REQUIRED;
    }
    return BLOCKED_REASON_MENU;
  }
  const lines = recentPaneLines(text);
  if (lines.length === 0) return null;
  const recent = lines.join('\n');
  const last = lines[lines.length - 1];
  const beforePrompt = [...lines].reverse().find(line =>
    !/^([>$❯]|goose>|G\s*>|> Enter to send|\/ commands.*help)$/i.test(line)
  ) || last;
  const currentMenuLine = /^(?:[❯>]\s*)?(?:\d+[\).]|[A-Za-z][\).])\s+\S+/.test(beforePrompt);

  const hasQuestion = /\?\s*$/.test(beforePrompt);
  const hasNumberedMenu =
    /\b(?:choose|select|option|pick|which|how (?:should|to) proceed|what (?:would|should).+like)\b/i.test(recent) &&
    currentMenuLine &&
    (recent.match(/(?:^|\n)\s*(?:[❯>]\s*)?\d+[\).]\s+\S+/g) || []).length >= 2;

  // Elicitation / fill-in-a-form prompt (kubestellar/hive#2844). Goose (and any
  // backend that raises an MCP elicitation) can pause mid-turn and render a form
  // for the operator to fill in. Such a pane usually ends in a bare "> " or
  // still shows goose's "> Enter to send" hint, so the per-backend classifier
  // sees hasIdlePrompt && hasCompletionMarker and calls the turn DONE — the exact
  // false "complete" this function exists to prevent. A form does NOT necessarily
  // carry a trailing "?", a y/N, a numbered menu, or a permission keyword, so the
  // checks above miss it. Detect it POSITIVELY and CONTEXTUALLY: require an
  // explicit request-for-input lead-in AND a form/field structure (or one of
  // goose's own elicitation-timeout markers). Requiring both — the lead-in is the
  // load-bearing half — keeps ordinary finished output that merely contains a
  // "label: value" line (e.g. "opened a PR: https://…") from matching, the same
  // bare-substring lesson as the /login false-positive fix.
  const hasInputRequestLeadIn =
    /\b(?:needs?|need)\s+(?:some\s+|more\s+|the\s+following\s+)?(?:information|input|details|details? to proceed)\b/i.test(recent) ||
    /\b(?:please\s+)?(?:fill\s+in|provide|enter|supply|complete|specify)\b.*\b(?:the\s+following|form|field|details|information|value|below)\b/i.test(recent) ||
    /\b(?:the\s+following|these)\s+(?:information|details|fields|values)\b.*\b(?:required|needed|to proceed)\b/i.test(recent) ||
    /\bwaiting\s+for\s+(?:your\s+|user\s+)?(?:input|response|answer)\b/i.test(recent);
  const hasFormStructure =
    /\[\s*[^\]\n]*\s*\]/.test(recent) ||             // a bracketed input/field or [ Submit ]/[ Cancel ] button
    /^\s*\S.*:\s*(?:_+|\[.*\]|)\s*$/m.test(recent);  // "Label:" field rows (optionally blank/underscore/bracket)
  // Goose bounds elicitation with its own timeout; these strings are an
  // unambiguous "was blocked on a human" signal all on their own.
  const hasElicitationMarker =
    /\bElicitation request timed out\b/i.test(recent) ||
    /\bTimeout waiting for user response\b/i.test(recent);
  const hasElicitationForm = (hasInputRequestLeadIn && hasFormStructure) || hasElicitationMarker;
  const blockingPatterns = [...QUESTION_BLOCKING_PATTERNS, ...HUMAN_REQUIRED_BLOCKING_PATTERNS];

  const blocked = hasQuestion || hasNumberedMenu || hasElicitationForm ||
    blockingPatterns.some(re => re.test(beforePrompt));
  if (!blocked) return null;

  // Human-required WINS over every other signal, and is asked of the whole
  // recent window rather than just the line above the prompt (#5281). A trust
  // dialog or a credential request often renders its heading a few lines up
  // while the cursor line is a bare "Do you want to proceed?" — classifying
  // that as an ordinary question is exactly the mistake that would type an
  // autonomy reminder into a /login flow or submit it as a password.
  //
  // Widening the window can only move a pane from question to human-required,
  // never make an unblocked pane blocked: `blocked` above is computed exactly
  // as it always was. When in doubt, human-required — waiting costs 30 minutes,
  // a wrong nudge costs a credential prompt answered with prose.
  if (HUMAN_REQUIRED_BLOCKING_PATTERNS.some(re => re.test(recent))) {
    return BLOCKED_REASON_HUMAN_REQUIRED;
  }
  if (hasNumberedMenu) return BLOCKED_REASON_MENU;
  return BLOCKED_REASON_QUESTION;
}

// paneLooksBlockedOnHuman is the original boolean, now derived from the
// classifier so there is exactly one definition of "blocked". Its answer is
// unchanged: classifyBlockedOnHumanReason returns non-null for precisely the
// panes this used to return true for.
function paneLooksBlockedOnHuman(text) {
  return classifyBlockedOnHumanReason(text) !== null;
}

// paneTail returns the last n NON-BLANK lines of a pane capture: blank
// (whitespace-only) lines are dropped WHEREVER they occur, not just at the
// end, and the n most recent real rows are kept in their original order.
// tmux capture-pane -p always pads its output to the pane's full height, so a
// UI that renders inline near the top (agy's banner + input box land in rows
// 1-16 of a 50-row pane) leaves a plain last-n-rows window that is entirely
// blank rows the terminal never touched. Dropping blanks first makes the
// window track actual content instead of the pane's fixed geometry, while
// still preserving the "recent output only" intent this exists for: a stale
// quote of wizard text further up the (non-blank) history is still excluded
// once it falls outside the last n real rows.
//
// This is the ONE tail semantics for pane captures in this file — it matches
// Go's paneTail in src/pkg/agent/manager.go (manager.go:~3527), which has
// always filtered blank lines this same way (scanning from the end, skipping
// any blank line, collecting until n non-blank rows are found, then
// reversing). A second, blank-including variant (paneTailNonBlank's
// predecessor) used to live beside this one; the divergence between that
// blank-including JS behavior and Go's non-blank one was the direct root
// cause of kubestellar/hive#6413 (agy contributors stuck at 'starting'
// forever, because a plain last-15-rows slice of a 50-row pane is always
// blank for a UI that renders near the top). Pure, so the detectors below
// are table-testable without tmux.
function paneTail(text, n) {
  const lines = String(text || '').split('\n');
  const kept = [];
  for (let i = lines.length - 1; i >= 0 && kept.length < n; i--) {
    if (lines[i].trim() === '') continue;
    kept.push(lines[i]);
  }
  kept.reverse();
  return kept.join('\n');
}

// ── An input widget still holding a prompt nobody submitted (#6717) ──────────
//
// The relay delivers a task prompt through tmux bracketed paste and then sends
// Enter. Older builds typed the prompt with `tmux send-keys -l`; a TUI could
// classify that fast burst as PASTED CONTENT, collapse the blob to a
// placeholder in its input widget and take the newlines that followed as
// content INSIDE the paste rather than as submit. The prompt then sat in the
// widget, unsent, and the agent never ran.
//
// Observed live (#6717, codex-cli 0.154.0): the pane showed the launch banner,
// no spinner, no tool rows, no assistant output at all, and an input line
// reading
//
//   › [Pasted Content 1024 chars][Pasted Content 1012 chars] very last thing …
//
// with the pane byte-identical across two consecutive five-minute checks. The
// relay logged "Task prompt sent to CLI", the chrome-idle fallback then read
// that untouched pane as a finished turn, and the hub booked the issue
// COMPLETED with no commit, no branch and no PR.
//
// PER BACKEND, and deliberately only where the rendering has been SEEN. Each
// CLI spells its placeholder its own way, and a pattern guessed from a
// different CLI's docs would be a claim about a pane nobody has looked at —
// in the direction that matters, since this detector can veto a completion.
// codex is the one observed; add a backend here when its own capture shows it.
//
// Note what this deliberately does NOT do: claim the prompt was never
// submitted just because a placeholder is somewhere on the pane. Several CLIs
// echo a submitted paste back into the transcript with the same placeholder,
// so the marker alone is compatible with a turn that ran perfectly. Callers
// pair it with a second, independent signal — the pane not having changed at
// all since delivery — before concluding anything; see paneChangedSinceDelivery
// in bin/contributor-relay.js.
const PASTE_PLACEHOLDER_PATTERNS = {
  codex: /\[Pasted Content\b/i,
};

// How much of the visible tail counts as "the input widget". The placeholder
// must be down where the input line lives: a prompt whose text scrolled into
// the transcript above is history, not an unsent prompt. Eight non-blank lines
// covers the widget plus the status footer and the wrapped remainder of a long
// input line, which is what the #6717 capture looks like.
const INPUT_WIDGET_TAIL_LINES = 8;

// paneHoldsUnsubmittedPrompt reports whether the pane's input widget appears to
// be holding collapsed paste content. False for every backend whose
// placeholder rendering has not been captured — an unknown CLI makes no claim
// either way, which keeps this from vetoing completions it knows nothing about.
function paneHoldsUnsubmittedPrompt(text, backend) {
  const pattern = PASTE_PLACEHOLDER_PATTERNS[backend];
  if (!pattern) return false;
  return pattern.test(paneTail(text, INPUT_WIDGET_TAIL_LINES));
}

// paneShowsTransientAPIError reports whether the visible tail carries a
// retryable API failure. Every candidate line must carry the "API Error:"
// chrome AND a known-retryable pattern, so prose that merely mentions a dropped
// connection ("the user reported connection lost mid-response earlier") does
// not trip it.
function paneShowsTransientAPIError(text) {
  const lines = paneTail(text, TRANSIENT_API_ERROR_TAIL_LINES).split('\n');
  return lines.some((line) => {
    const lower = line.toLowerCase();
    if (!lower.includes('api error:')) return false;
    if (TRANSIENT_API_ERROR_PATTERNS.some((pat) => lower.includes(pat))) return true;
    return TRANSIENT_API_ERROR_STATUS_RE.test(line);
  });
}

// paneShowsUnretryableAPIError detects failures a repeat cannot clear — an
// authorization refusal or an exhausted quota. LINE-WISE and gated on the same
// "API Error:" chrome as the transient detector, and the gate matters MORE
// here: this verdict actively fails the task, so a false positive fails work
// that genuinely completed. An agent working on hive's own quota-handling code
// can legitimately print "budget_exceeded" in its final summary (the repo's
// test files contain these strings verbatim); without the chrome gate that
// completed turn would be booked as an environment failure. Claude renders
// every real quota/authorization error under the chrome on the same line
// ("API Error: 429 {\"type\":\"budget_exceeded\"...}"), so the gate costs
// nothing for the errors this exists to catch. A chrome-less quota banner
// (copilot/bob render some) falls through to the pre-#5094 behavior and is
// part of the documented #5121 residual — EXCEPT the agy banner, which carries
// its own ⚠ line-start chrome and is matched by CHROMELESS_QUOTA_BANNER_RE
// above (#6541).
function paneShowsUnretryableAPIError(text) {
  if (codexQuotaExhaustion(text)) return true;
  const lines = paneTail(text, TRANSIENT_API_ERROR_TAIL_LINES).split('\n');
  return lines.some((line) => {
    if (CHROMELESS_QUOTA_BANNER_RE.test(line)) return true;
    const lower = line.toLowerCase();
    if (!lower.includes('api error:')) return false;
    if (UNRETRYABLE_API_ERROR_PATTERNS.some((pat) => lower.includes(pat))) return true;
    return UNRETRYABLE_API_ERROR_STATUS_RE.test(line);
  });
}

// paneShowsLoginRequiredError detects an AUTHENTICATION failure — the CLI's
// credential expired mid-session and it is asking for /login. Neither of the
// other two buckets fits: a retry cannot clear it (typing "try again" at an
// expired credential is a wall), and failing it releases a task a human can
// rescue in thirty seconds by logging in. The honest state is BLOCKED_ON_HUMAN
// — a person genuinely is the only thing that can move it — which the hub
// already renders with an attention flag.
//
// 401 is authentication, NOT the 403 the fatal bucket catches: the hub's #4400
// rule is that /login fixes a 401 and fixes nothing about a 403. Ordering in
// classifyTmuxPane preserves that: the fatal check runs first, so a line
// carrying both a login hint and a 403/authorization refusal stays fatal.
//
// Without this, a mid-session credential expiry — the exact scenario #5088
// reported — rendered "● Please run /login · API Error: 401 …" above the idle
// prompt and was booked as a COMPLETED task.
//
// omp's spelling of the same condition (hivecommons/hive#7922) is
// "Error: No API key found for <provider>. Use /login, set an API key
// environment variable, or create ~/.omp/agent/agent.db" — thrown at the
// turn that tried to use a provider whose stored credential omp has disabled
// (a revoked OAuth refresh token) or never had. Same shape, same remedy: a
// person signs in. Both halves are required, so prose that merely mentions
// an API key is not a login wall; omp emits them as two lines, and a TUI
// may join or wrap them, so the second half may sit on the same line or the
// next.
function paneShowsLoginRequiredError(text) {
  const lines = paneTail(text, TRANSIENT_API_ERROR_TAIL_LINES).split('\n').map((line) => line.toLowerCase());
  return lines.some((lower, i) => {
    if (lower.includes('please run /login')) return true;
    if (/no api key found for \S+/.test(lower) && (lower.includes('use /login') || (lines[i + 1] || '').includes('use /login'))) return true;
    return lower.includes('api error:') && /\b401\b/.test(lower);
  });
}

// paneUnknownAPIErrorLine returns the first line of the visible tail that
// carries Claude Code's own error rendering — a line-leading "● API Error:" —
// or null. Reached only after the three curated detectors above have NOT
// matched (classifyTmuxPane's ordering), so a hit here is an API failure the
// tables cannot name (kubestellar/hive#5121): a 400, a 404, a 429 phrased in a
// way nobody anticipated, a brand-new gateway message.
//
// The anchor is deliberately STRICTER than the curated detectors' anywhere-in-
// the-line match. They pair the chrome with a known pattern, which is already
// two independent signals; this one has no pattern to pair with, so the chrome
// must be the CLI's own rendering — the ● bullet at line start is how Claude
// Code prints its errors — or an agent whose completed-turn prose merely
// mentions "API Error: 418" would be held and retried instead of credited.
// The residual is an agent whose rendered message BEGINS with the literal
// string "API Error:", which is as narrow as this can get from pane text.
//
// Returning the line (not a boolean) is the instrumentation half of #5121:
// every hit is logged verbatim at the call site, so the curated lists can be
// grown from what actually occurs in the wild instead of from guesses.
function paneUnknownAPIErrorLine(text) {
  const lines = paneTail(text, TRANSIENT_API_ERROR_TAIL_LINES).split('\n');
  for (const line of lines) {
    if (/^\s*●\s*API Error:/i.test(line)) return line.trim();
  }
  return null;
}

// The two rows claude draws the count on: the footer ("⏵⏵ auto mode on ·
// 1 shell · …") and the turn summary ("✻ Worked for 4s · 3 shells, 1 monitor
// still running"). Both are anchored to claude's glyphs so prose cannot match.
const CLAUDE_BACKGROUND_WORK = [
  /^\s*⏵⏵.*·\s*\d+ (?:shells?|monitors?)\b/,
  /^\s*[✻✶✽] .*\b\d+ (?:shells?|monitors?) still running\b/,
];

// paneShowsBackgroundWork reports whether claude says a background shell or
// monitor it started is still running (hivecommons/hive#25699). It says
// nothing about the turn: classifyPane() still owns that (#5162).
function paneShowsBackgroundWork(text, backend) {
  if (normalizePaneBackend(backend) !== 'claude') return false;
  return String(text || '').split('\n').slice(-15)
    .some(line => CLAUDE_BACKGROUND_WORK.some(re => re.test(line)));
}

function classifyPane(text, backend, deps = {}) {
  backend = normalizePaneBackend(backend);
  if (backend === 'codex' && codexQuotaExhaustion(text)) return PANE_STATE_FATAL_API_ERROR;
  let hasIdlePrompt, hasCompletionMarker, isWorking;

  if (backend === 'claude') {
    const claudeTail = text.split('\n').slice(-15).join('\n');
    // Claude's optional footer hints change when a background shell is still
    // running. Its own state markers do not: an in-flight turn renders
    // "esc to interrupt", while an idle turn retains the ⏵⏵ / agents chrome.
    // Prefer those markers over transcript verbs, which may describe finished
    // work. Keep the verb heuristic only for an unrecognised footer so an
    // unknown Claude UI still errs toward busy.
    hasIdlePrompt = /⏵⏵|← for agents|bypass permissions|shift\+tab to cycle/.test(claudeTail);
    hasCompletionMarker = /[✻✶✽] \S+ed for \d+[ms]|Honking|tokens\)/.test(text);
    // #5654: Claude Code retries a dropped API connection SILENTLY — no
    // "● API Error:" chrome, just a spinner-glyph countdown line:
    //
    //   ✻ Waiting for API response · will retry in 1m 57s · check your network
    //
    // That pane is mid-turn, but every gate below said otherwise: no busy
    // marker, no recognised error line, and the persistent ⏵⏵ footer plus a
    // PREVIOUS turn's "✻ Worked for …" summary satisfied the completion test —
    // the ✻ glyph is Claude's spinner, not a completion signal — so a stalled
    // agent could be booked IDLE_COMPLETE mid-turn. A retry countdown is the
    // CLI saying it is still working, so it counts as a BUSY marker: the task
    // stays WORKING, nothing is typed into the pane (interrupting a self-
    // recovering retry would cause the stall it prevents — see the ordering
    // note above paneShowsUnretryableAPIError below), and a retry loop that
    // never resolves is bounded by the existing stall backstop and
    // MAX_TASK_DURATION rather than mis-booked here.
    //
    // The two halves of the line are matched independently because a narrow
    // pane wraps it; the digit anchor on "will retry in" keeps completed-turn
    // prose ("the job will retry indefinitely") from pinning an idle pane, and
    // the tail scope — same window as every other marker in this branch —
    // keeps a scrolled-past mention from doing so either.
    const claudeRetryMarker = /Waiting for API response|will retry in \d/i.test(claudeTail);
    const claudeBusyMarker = /esc to interrupt/i.test(claudeTail) || claudeRetryMarker;
    isWorking = claudeBusyMarker ||
      (!hasIdlePrompt && (/─.*Bash\(|Reading|Editing|Writing|Searching/.test(claudeTail) || /ing…/.test(claudeTail)));
  } else if (backend === 'copilot') {
    hasIdlePrompt = COPILOT_IDLE_CHROME.test(text);
    hasCompletionMarker = true;
    isWorking = COPILOT_BUSY_CHROME.test(text);
  } else if (backend === 'gemini') {
    hasIdlePrompt = />\s*$|❯\s*$/.test(text);
    hasCompletionMarker = /completed|Done|finished/i.test(text);
    isWorking = /Thinking|Running|Searching/i.test(text);
  } else if (backend === 'goose') {
    hasIdlePrompt = /goose is ready|> Enter to send|>\s*$|goose>|G\s*>/.test(text);
    hasCompletionMarker = true;
    isWorking = /working|running|executing|calling/i.test(text);
  } else if (backend === 'bob') {
    const BOB_IDLE_CHROME = /Enter your prompt, \/ for commands|Auto-approve:|Tokens left:/;
    const BOB_SPINNER = /\(esc to cancel/;
    const bobRunning = deps.bobIsRunning ? deps.bobIsRunning() : false;
    hasIdlePrompt = BOB_IDLE_CHROME.test(text) || !bobRunning;
    hasCompletionMarker = true;
    isWorking = bobRunning && BOB_SPINNER.test(text);
  } else if (backend === 'codex') {
    // Codex retains prior tool rows in its long-lived pane.  Scope transient
    // activity words to the tail so an old "Running" row cannot pin a
    // completed turn in WORKING forever.
    //
    // paneTail (non-blank tail), not a raw slice(-15): tmux capture-pane -p
    // pads to the pane's full height, so on a tall pane with a short transcript
    // the last 15 raw rows are blank padding and "esc to interrupt" (rendered
    // near the top) is never seen — an in-flight turn is booked idle, the relay
    // types into a busy pane, and the turn is interrupted. Same defect as
    // #6413/#6438 for agy; surfaced for codex by #9082.
    const codexTail = paneTail(text, 15);
    // Same marker mismatch as getCLIState(): '›' (U+203A), not '>'.
    hasIdlePrompt = /codex>|›|>\s*$/.test(text);
    // Not a prose match. codex writes its own completion summary in whatever
    // words the work calls for, and requiring "completed|done|finished" makes
    // finishing a task depend on which English word it happened to reach for.
    //
    // Observed live: a task that ran to completion and opened
    // kubestellar/hive#4259 ready for review summarised itself as "Opened
    // ready-for-review PR #4259 … Conclusion: direct .kube reuse is not viable
    // … Branch is pushed and clean … Worked for 6m 22s". None of the three
    // words appear, and there is no no_work_needed verdict either (it shipped a
    // PR), so hasCompletionMarker was false, the IDLE_COMPLETE arm could not be
    // reached, and the pane fell through to PANE_STATE_WORKING with the agent
    // sitting idle at its prompt.
    //
    // The same reliance on prose in the other direction produced #4182 for agy.
    //
    // codex's real state signal is its status row, which isWorking below reads:
    // an in-flight turn renders "esc to interrupt", and an idle one does not.
    // hasIdlePrompt cannot carry that distinction here — codex draws its "›"
    // input line while it is working too — so gating completion on a completion
    // WORD added nothing except a way to miss finished work. copilot, goose,
    // agy and bob all set this true for the same reason.
    hasCompletionMarker = true;
    // Prefer codex's own status row over guessing from prose, exactly as the
    // agy branch below does after #4182.
    //
    // The bare verbs are matched case-insensitively against the tail, and codex
    // narrates in plain English — including in the summary it prints when a turn
    // FINISHES. A summary that happens to say "I'm running the tests" or
    // "executing the plan" pins a finished pane to WORKING, the relay keeps
    // renewing the lease, and the task dies at the stall backstop or
    // MAX_TASK_DURATION with its PR already open. That is #4182, which was the
    // same latent shape on agy until a summary tripped it.
    //
    // Captured from a live pane, codex's markers are:
    //
    //   working -> "• Working (46s • esc to interrupt)"  AND  "› Ask Codex to…"
    //   idle    ->                                             "› Ask Codex to…"
    //
    // so "esc to interrupt" is the ONLY discriminator; the "›" input line is
    // drawn in both states, which is why hasIdlePrompt cannot carry this and
    // why the verb list was doing the work.
    //
    // The second alternative keeps the protection the bare verbs were really
    // providing, without the prose exposure. codex marks an in-flight tool call
    // with its OWN bullet chrome — "• Running <cmd>", against "• Ran <cmd>" once
    // finished — so anchoring to the bullet distinguishes codex saying it is
    // running something from the model narrating that it ran something:
    //
    //   "• Running gh issue view 4066"        -> chrome, in flight   -> WORKING
    //   "- While running the tests I ..."     -> prose, in a summary -> not
    //
    // That matters beyond this bug: it is what stops a stale
    // "HIVE_VERDICT: no_work_needed" higher in the scrollback from being
    // reported as the completion of a turn that has since started new work.
    const codexBusyMarker = /esc to interrupt/i.test(codexTail) ||
      /(?:^|\n)\s*[•·▸]\s*(?:Running|Executing|Thinking)\b/i.test(codexTail);
    isWorking = codexBusyMarker;
  } else if (backend === 'pi') {
    hasIdlePrompt = /pi v\d|0\.0%|auto\)|\d+\.\d+%/.test(text);
    hasCompletionMarker = /completed|done|finished|tokens\)|\d+\.\d+%/i.test(text);
    isWorking = /Reading|Writing|Bash|Editing|thinking|running/i.test(text);
  } else if (backend === 'omp') {
    const ompTail = paneTail(text, 15);
    // Same persistent footer/input-box chrome as classifyReadiness above —
    // present whether the pane is idle or mid-turn, so isWorking below is
    // what actually carries the busy/idle distinction (same shape as
    // codex/agy in this file).
    hasIdlePrompt = /π\s*>|─+\d+%─|^\s*╰─/m.test(ompTail);
    hasCompletionMarker = true;
    // omp 18.1.x rendered "Working…" / "Running…" for live turns. omp 18.2.x
    // only shows that word briefly, then keeps the turn-live signal in the
    // activity row ("⎋ Reading …") and footer spinner/elapsed timer
    // ("⠧ 4m > …"). The footer and input corner remain present while working,
    // so these busy markers must win before IDLE_COMPLETE.
    isWorking = OMP_BUSY_STATUS_WORD_RE.test(ompTail) ||
      OMP_ACTIVITY_ROW_RE.test(ompTail) ||
      OMP_BRAILLE_SPINNER_ELAPSED_RE.test(ompTail);
  } else if (backend === 'agy') {
    // Scope the activity check to the TAIL, exactly as the claude branch above
    // does. agy narrates in plain English inside the transcript ("I am running
    // the pkg/agent tests…", "Analyzing…"), and those lines stay on screen after
    // the turn ends. A whole-pane, case-insensitive scan for bare verbs
    // therefore reads a FINISHED turn as still working — forever, since the
    // stale line never scrolls off on its own. Observed live: a pane with
    // hasIdlePrompt=true was pinned to WORKING by a single narration line left
    // over from the PREVIOUS task, so the relay never reported completion and
    // kept renewing the hub's task lease; the contributor had to Ctrl-C.
    //
    // The marker SET is deliberately unchanged — only the window it looks at.
    // Narrowing which verbs count would need a live agy turn to verify against,
    // and getting that wrong would be the opposite (and worse) bug: reporting a
    // busy agent as idle. The stall backstop in progressTick() covers whatever
    // this still misses.
    // paneTail (non-blank tail), not a raw slice(-15): tmux capture-pane -p pads its
    // output to the pane's full height, and agy renders inline near the top, so
    // on a short transcript a plain last-15-rows window is nothing but blank
    // padding (#6438 — the same defect #6413 fixed in getCLIState()).
    //
    // hasIdlePrompt's FIRST alternative reads the full text and so survives
    // that; its second — the one for builds that no longer print
    // "? for shortcuts", which is the current Gemini rendering described below
    // — reads this window and cannot match when it is blank. A finished turn
    // then classifies WORKING and stays there until progressTick()'s stall
    // backstop fails it as `environment`, which is exactly the #4127 incident
    // recorded below: that fix widened the regex, but left the window it is
    // applied to padding-blind.
    const agyTail = paneTail(text, 15);
    // agy formerly ended idle turns with "? for shortcuts". Current Gemini
    // builds render a bare input line followed by the model footer instead.
    // Keep the bare ">" constrained to that footer so a Markdown quote in
    // an in-flight response cannot be mistaken for an idle prompt.
    //
    // The input box is CLOSED by a second box-drawing rule between the ">" and
    // the footer, so the gap is not pure whitespace and "\s*" cannot cross it.
    // Observed live: a turn that finished and opened kubestellar/hive#4127 sat
    // at this exact idle chrome, classified WORKING, and was killed 20 minutes
    // later by the progressTick() stall backstop and reported as an
    // `environment` FAILURE — for a task that had shipped a real PR. Allow the
    // rule character (U+2500) in the gap so the footer is reachable.
    //
    // Safety direction is preserved by the footer itself: while a turn is in
    // flight agy renders "esc to cancel" on that same line, which is neither
    // whitespace nor a rule, so a busy pane still cannot match here.
    hasIdlePrompt = /\? for shortcuts/.test(text) ||
      /(?:^|\n)>\s*\n[\s─]*\n?\s*Gemini\b[^\n]*\s*$/m.test(agyTail);
    hasCompletionMarker = true;
    // Prefer agy's OWN state markers over guessing from prose.
    //
    // The bare verb scan below is a case-insensitive word match, and agy
    // narrates in plain English — including in the summary it prints when a
    // turn FINISHES. Observed live: a completed task that opened
    // kubestellar/hive#4181 ended with "Replaced inline token export
    // instructions with writing HIVE_GITHUB_TOKEN to a local .env file". That
    // "writing" is in the last 15 lines by construction (it is the summary),
    // so isWorking stayed true, and because isWorking short-circuits before
    // hasIdlePrompt is consulted the finished pane classified WORKING and the
    // stall backstop failed a task whose PR was already open.
    //
    // Narrowing the verb list is the wrong lever: any word list will collide
    // with prose eventually, and getting it wrong the other way (a busy agent
    // read as idle) is the worse bug. Use the status bar instead, which agy
    // renders itself and which says exactly one thing at a time:
    //   in flight -> "esc to cancel"
    //   at rest   -> "? for shortcuts", or the bare model footer
    //
    // Order matters. An explicit busy marker wins. Failing that, an explicit
    // idle prompt means not working, whatever the transcript above it says.
    // Only when neither marker is present — an agy build whose chrome we do
    // not recognise — fall back to the verb heuristic, so an unknown UI still
    // errs toward "busy" rather than reporting a working agent complete.
    const agyBusyMarker = /esc to cancel/.test(agyTail);
    isWorking = agyBusyMarker ||
      (!hasIdlePrompt && /Running|Searching|Reading|Writing|Editing/i.test(agyTail));
  } else {
    hasIdlePrompt = />\s*$|\$\s*$/.test(text);
    hasCompletionMarker = /completed|done|finished/i.test(text);
    isWorking = false;
  }

  if (paneLooksBlockedOnHuman(text)) return PANE_STATE_BLOCKED_ON_HUMAN;
  if (isWorking) return PANE_STATE_WORKING;
  // A turn that ended in a RETRYABLE API failure is not a completed turn
  // (kubestellar/hive#5094). This must sit above the completion test: the
  // completion markers below are "the turn stopped" signals — claude's
  // "✻ …ed for 9m 24s" duration summary is printed for an errored turn exactly
  // as for a successful one — so without this check an API error reads as
  // success and the task is reported complete having shipped nothing.
  //
  // Below isWorking, though: a CLI that is streaming or mid-retry (Claude Code
  // retries some failures itself, rendering a countdown) is left alone, because
  // interrupting that would CAUSE the stall this is meant to prevent.
  // Unretryable FIRST, so a pane carrying both signals fails rather than retries
  // — the veto has to win, or a 403 rendered under the same "API Error:" chrome
  // as a dropped connection would be nudged forever.
  //
  // Both branches exist for one reason: a turn that ended in an API error did not
  // complete. Closing only the retryable half (the original #5094 fix) left a 403
  // or an exhausted quota falling straight through to the completion test and
  // being booked as a finished task — the same defect, one branch over.
  if (paneShowsUnretryableAPIError(text)) {
    return PANE_STATE_FATAL_API_ERROR;
  }
  // Authentication (401 / "Please run /login") AFTER the fatal check — a line
  // carrying both a login hint and an authorization refusal must stay fatal,
  // because /login fixes a 401 and fixes nothing about a 403 (#4400). A human
  // logging in is the only recovery, so this is blocked-on-human, not an error
  // to retry or fail.
  if (paneShowsLoginRequiredError(text)) {
    return PANE_STATE_BLOCKED_ON_HUMAN;
  }
  if (paneShowsTransientAPIError(text)) {
    return PANE_STATE_TRANSIENT_API_ERROR;
  }
  // LAST of the error checks, FIRST before completion: an anchored API error
  // the curated lists cannot name (#5121). Order matters twice over — the
  // curated buckets get first claim on their lines, and a turn that ended in
  // ANY API error must not fall through to the completion test below, which is
  // exactly how #5094's false completions happened.
  if (paneUnknownAPIErrorLine(text) !== null) {
    return PANE_STATE_UNKNOWN_API_ERROR;
  }
  if (hasIdlePrompt && hasCompletionMarker) return PANE_STATE_IDLE_COMPLETE;
  return PANE_STATE_WORKING;
}

// ── Failure-reason classification (hivecommons/hive#22321, part of #22313) ───
//
// A task_failed the relay already declares failure_kind "environment" can say
// WHICH environment failed through a closed failure_reason code, so the hub's
// model rankings can stop charging harness, credential and provider failures
// to the model without echoing client free text. environmentFailureReason
// reads the failure's pane tail (the same capture failCurrentTask sends as
// tmux_output) and returns one of the seven codes, or null when the tail shows
// none of them — the caller then reports only what it knows from the exit
// condition.
//
// Precision over recall, exactly like the detectors above: an agent WORKING ON
// this very repository can print every string in these lists inside its task
// output, so worded patterns are gated on the CLI's own error chrome ("API
// Error:", a leading ● / ■ / ⚠ bullet, or an "ERROR:" / "Error:" prefix) and
// status codes additionally require the "API Error:" chrome with whole-token
// matching. Ordering matters and runs cheapest-signal-first: a login wall
// beats credentials beats quota beats a provider 5xx, so a line carrying both
// a 401 and an "API Error:" prefix lands on auth_required, not provider_5xx.
const FAILURE_REASON_TAIL_LINES = 15;
// The CLI's own error rendering. Two independent signals — chrome plus a
// known pattern — are what keep task output that merely QUOTES a refusal from
// being classified as the run's own failure.
const FAILURE_REASON_LINE_CHROME_RE = /^\s*(?:[●■⚠✖]|ERROR:|Error:)/;
const FAILURE_REASON_API_CHROME = 'api error:';
const FAILURE_REASON_AUTH_PATTERNS = [
  'please run /login',
  'use /login',
  'not logged in',
  'login expired',
  'oauth session expired',
  'oauth token has expired',
  'failed to authenticate',
];
const FAILURE_REASON_CREDENTIAL_PATTERNS = [
  'no api key found for',
  'invalid api key',
  'missing api key',
  'missing credential',
  'api key not set',
  'api key is required',
];
const FAILURE_REASON_QUOTA_PATTERNS = [
  'usage limit',
  'spend limit',
  'spending limit',
  'budget_exceeded',
  'budget has been exceeded',
  'out of usage credits',
  'quota reached',
  'quota exhausted',
  'quota exceeded',
  'rate limit',
  'rate limited',
];
// Whole tokens only, so a request id or token count under the same chrome
// cannot trip it (same rule as TRANSIENT_API_ERROR_STATUS_RE).
const FAILURE_REASON_QUOTA_STATUS_RE = /\b429\b/;
// 401 under the API-error chrome is authentication: /login fixes it (#4400).
const FAILURE_REASON_AUTH_STATUS_RE = /\b401\b/;
const FAILURE_REASON_5XX_PATTERNS = [
  'overloaded_error',
  'bad gateway',
  'service unavailable',
  'internal server error',
];
const FAILURE_REASON_5XX_STATUS_RE = /\b(?:500|502|503|504|529)\b/;
const FAILURE_REASON_TOOLCHAIN_PATTERNS = [
  'no space left on device',
  'cannot connect to the docker daemon',
  'is the docker daemon running',
  'oci runtime',
  'no such file or directory',
];

function environmentFailureReason(text) {
  const lines = paneTail(String(text || ''), FAILURE_REASON_TAIL_LINES).split('\n');
  for (const line of lines) {
    const lower = line.toLowerCase();
    const chromed = FAILURE_REASON_LINE_CHROME_RE.test(line);
    const apiChrome = lower.includes(FAILURE_REASON_API_CHROME);
    if (!chromed && !apiChrome) continue;
    if (FAILURE_REASON_AUTH_PATTERNS.some((pat) => lower.includes(pat))) return 'auth_required';
    if (apiChrome && FAILURE_REASON_AUTH_STATUS_RE.test(line)) return 'auth_required';
    if (FAILURE_REASON_CREDENTIAL_PATTERNS.some((pat) => lower.includes(pat))) return 'missing_credentials';
    if (FAILURE_REASON_QUOTA_PATTERNS.some((pat) => lower.includes(pat))) return 'quota_or_rate_limit';
    if (apiChrome && FAILURE_REASON_QUOTA_STATUS_RE.test(line)) return 'quota_or_rate_limit';
    if (FAILURE_REASON_5XX_PATTERNS.some((pat) => lower.includes(pat))) return 'provider_5xx';
    if (apiChrome && FAILURE_REASON_5XX_STATUS_RE.test(line)) return 'provider_5xx';
    if (FAILURE_REASON_TOOLCHAIN_PATTERNS.some((pat) => lower.includes(pat))) return 'container_or_toolchain';
  }
  // omp's "Error: No API key found for <provider>. Use /login, ..." is two
  // signals on one line and lands above; codex's ■ banner and agy's ⚠ banner
  // carry their own chrome. A quota banner with NO chrome at all is not
  // classified from text: better an unspecified failure than a guess.
  return null;
}

module.exports = {
  PANE_STATE_WORKING,
  PANE_STATE_BLOCKED_ON_HUMAN,
  PANE_STATE_IDLE_COMPLETE,
  PANE_STATE_TRANSIENT_API_ERROR,
  PANE_STATE_FATAL_API_ERROR,
  PANE_STATE_UNKNOWN_API_ERROR,
  TRANSIENT_API_ERROR_TAIL_LINES,
  BLOCKED_REASON_QUESTION,
  BLOCKED_REASON_MENU,
  BLOCKED_REASON_HUMAN_REQUIRED,
  blockingPromptKey,
  claudeBypassConsent,
  classifyReadiness,
  recentPaneLines,
  classifyBlockedOnHumanReason,
  paneLooksBlockedOnHuman,
  paneShowsOmpAskModal,
  paneTail,
  // An input widget still holding an unsubmitted prompt (#6717).
  PASTE_PLACEHOLDER_PATTERNS,
  INPUT_WIDGET_TAIL_LINES,
  paneHoldsUnsubmittedPrompt,
  paneShowsTransientAPIError,
  paneShowsUnretryableAPIError,
  headlessQuotaExhaustion,
  // Quota exhaustion as a distinct, TIME-BOUNDED sub-case of the unretryable
  // set (#6541) — what lets the relay stop asking for work and come back.
  paneQuotaExhaustion,
  parseQuotaResetMs,
  parseClaudeLimitResetMs,
  CLAUDE_LIMIT_RESET_MAX_MS,
  paneShowsLoginRequiredError,
  paneUnknownAPIErrorLine,
  // Failure-reason classification for task_failed (#22321, part of #22313).
  environmentFailureReason,
  classifyPane,
  paneShowsBackgroundWork,
};
