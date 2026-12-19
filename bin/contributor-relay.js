#!/usr/bin/env node
// contributor-relay.js — ClankeR, the contributor relay: the WebSocket client
// that connects a contributor agent to the Hive hub.
//
// Handles: authentication, task receipt, GitHub token injection, result reporting,
// heartbeat, and reconnection with exponential backoff.
//
// Environment:
//   HIVE_HUB              — WebSocket URL (wss://host:port/contribute);
//                           comma-separated URLs subscribe to multiple hubs
//   HIVE_REGISTRATION_TOKEN — contributor's registration token; for multiple
//                           hubs, provide one comma-separated token per hub in
//                           the same order as HIVE_HUB
//   AGENT_BACKEND          — CLI backend name (claude, copilot, gemini, etc.)
//   AGENT_MODEL            — model override (optional). When unset, the relay
//                           auto-detects the running model from the CLI's own
//                           session transcript for claude/copilot/bob/omp (#4117)
//                           and codex (newest rollout written since the relay
//                           started, then config.toml);
//                           other backends report no model, as before.
//   AGENT_MODEL_ROTATION   — comma-separated concrete models cycled per
//                           headless dispatch (picked once at startup for
//                           interactive launches, seeded by container/session
//                           name). For gateway/combo selections (9Router,
//                           OmniRouter, OpenRouter, FreeLLMAPI, …) the relay
//                           then launches and reports the concrete model that
//                           ran instead of a static router alias (#23356).
//                           Ignored when AGENT_MODEL is set.
//   AGENT_ROUTER_USAGE_URL — opt-in (#23795): the local router's dashboard
//                           (for 9Router, http://127.0.0.1:20128). Reporting
//                           also needs ownership of the log: either
//                           AGENT_ROUTER_USAGE_EXCLUSIVE=1 (this router
//                           serves only this relay) or
//                           AGENT_ROUTER_USAGE_CALLER=name (log records
//                           carry a caller name; only that caller's
//                           requests count). Without
//                           ownership the log is never read: on a shared
//                           router the busiest model is usually another
//                           relay's. With ownership, each fetched page is
//                           downloaded whole and only model, timestamp,
//                           id, status and caller are extracted from it.
//                           The most used successful upstream is then
//                           reported as resolved_model for a router alias
//                           of that router, only when the bounded read
//                           covered the whole window. Unset or unowned:
//                           no reads.
//                           AGENT_ROUTER_USAGE_KEY (dashboard token, optional),
//                           AGENT_ROUTER_USAGE_KIND (adapter, default 9router)
//                           and AGENT_ROUTER_PROVIDER (the alias's provider id,
//                           default the adapter's name) refine it.
//   AGENT_REASONING_EFFORT — reasoning effort override (optional). Consumed by
//                           codex (-c model_reasoning_effort), by agy
//                           (--effort low|medium|high), by muse
//                           (--reasoning-effort) and by claude
//                           (--effort low|medium|high|xhigh|max, #8377);
//                           ignored elsewhere. When unset, the relay
//                           reports the effort the CLI records (omp's
//                           `:level`, codex's turn_context effort or config.toml
//                           model_reasoning_effort), else "default" (#21723).
//   HIVE_AGENT_ROLE       — optional spoke agent role to claim (scanner,
//                           quality, outreach, etc.; hub-enforced)
//   HIVE_AGENT_SESSION     — tmux session name for the agent (default: contributor)
//   HIVE_CONTRIBUTOR_TEAM_METADATA — opt in to sending privacy-bounded OS/distro/
//                           kernel/agent team metadata for sub-leaderboards.
//                           Overrides: HIVE_TEAM_OS_FAMILY, HIVE_TEAM_OS_ID,
//                           HIVE_TEAM_OS_NAME, HIVE_TEAM_OS_VERSION_ID,
//                           HIVE_TEAM_OS_ID_LIKE, HIVE_TEAM_KERNEL_RELEASE,
//                           HIVE_TEAM_AGENT_BACKEND.

'use strict';

const CHECK_ADMISSION = process.argv[2] === '--check-admission';
const WebSocket = CHECK_ADMISSION ? null : require('ws');
const { execSync, execFile, execFileSync, spawn } = require('child_process');
const fs = require('fs');
const path = require('path');
const http = require('http');
const https = require('https');
const { randomUUID, createHash } = require('crypto');
const DEFAULT_NEEDS_DECISION_LABEL = 'needs-decision';
// Leveled local audit (hivecommons/hive#13456): levels, redaction, the
// commands shim's row shape and reasoning binding. See bin/lib/relay-audit.js.
const relayAudit = require('./lib/relay-audit.js');
const fixPush = require('./lib/fix-push.js');
const {
  parsePiModelSelection,
  redactPiCredentials,
  piReadiness,
} = require('./pi-backend.js');
const { checkRuntime: checkMlxRuntime } = require('./mlx-backend.js');
// Pure pane-classification (kubestellar/hive#6429): readiness/login/onboarding
// tables, the busy/idle/blocked/error state machine, the blocked-on-human
// reason breakdown, the modal-dismiss keystroke table, and the pane-tail/
// API-error detectors they share. See bin/lib/pane-classifier.js for the
// module boundary — this relay only captures pane text (tmux) and passes it
// in; it does no classification of its own.
const {
  PANE_STATE_WORKING,
  PANE_STATE_BLOCKED_ON_HUMAN,
  PANE_STATE_IDLE_COMPLETE,
  PANE_STATE_TRANSIENT_API_ERROR,
  PANE_STATE_FATAL_API_ERROR,
  PANE_STATE_UNKNOWN_API_ERROR,
  BLOCKED_REASON_QUESTION,
  BLOCKED_REASON_MENU,
  BLOCKED_REASON_HUMAN_REQUIRED,
  blockingPromptKey: classifyBlockingPromptKey,
  claudeBypassConsent,
  classifyReadiness,
  recentPaneLines,
  classifyBlockedOnHumanReason,
  paneLooksBlockedOnHuman,
  paneTail,
  paneHoldsUnsubmittedPrompt,
  paneShowsTransientAPIError,
  paneShowsUnretryableAPIError,
  paneQuotaExhaustion,
  headlessQuotaExhaustion,
  CLAUDE_LIMIT_RESET_MAX_MS,
  paneShowsLoginRequiredError,
  paneUnknownAPIErrorLine,
  environmentFailureReason,
  classifyPane,
} = require('./lib/pane-classifier.js');

// Cross-process quota-pool store + scoped override channel (hivecommons/hive#6953).
const quotaPoolStore = require('./lib/quota-pool-store.js');
const relayBudget = require('./lib/relay-budget.js');
const relayReexec = require('./lib/contributor-relay-reexec.js');
const { parseModelRotation, createModelRotation } = require('./lib/model-rotation.js');

const RELAY_ONLY_ENV = fs.readFileSync(path.join(__dirname, 'lib/contributor-relay-only-env.txt'), 'utf8').trim().split(/\s+/);

function agentChildEnv() {
  const env = { ...process.env };
  for (const name of RELAY_ONLY_ENV) delete env[name];
  return env;
}

const rawHub = process.env.HIVE_HUB || 'wss://hive.hivecommons.dev/contribute';
// Multi-hub (hivecommons/hive#multi-hive): HIVE_HUB and HIVE_REGISTRATION_TOKEN
// may each be a comma-separated list, one token per hub in the same order, so
// one relay/CLI session can hold work from more than one hive without running
// duplicate contributor processes. A single value of each (the common case)
// behaves exactly as before — this only ever adds hubs, never changes
// single-hub behaviour.
const rawHubList = rawHub.split(',').map(s => s.trim()).filter(Boolean);
const rawTokenList = (process.env.HIVE_REGISTRATION_TOKEN || '').split(',').map(s => s.trim()).filter(Boolean);
if (!CHECK_ADMISSION && rawHubList.length > 1 && rawTokenList.length !== rawHubList.length) {
  console.error(`FATAL: HIVE_HUB lists ${rawHubList.length} hub(s) but HIVE_REGISTRATION_TOKEN lists ${rawTokenList.length} token(s) — need one registration token per hub, in the same order.`);
  process.exit(1);
}
const BACKEND = process.env.AGENT_BACKEND || 'claude';
// isClaudeFamilyBackend answers "does this backend run the claude binary and
// draw claude's interactive UI". config/backends.conf maps `litellm` to the
// claude binary (an Anthropic-compatible LiteLLM route), so its trust and
// Bypass Permissions gates are Claude Code's gates. Keying those handlers on
// the literal 'claude' left a litellm relay parked at the consent/trust dialog
// until CLI_READY_TIMEOUT_MS and then handing the task back, while the pane
// itself was healthy — the same shape as the classifier gap that
// bin/lib/pane-classifier.js fixes with normalizePaneBackend().
function isClaudeFamilyBackend(backend = BACKEND) {
  return backend === 'claude' || backend === 'litellm';
}
const COMMONS_STRATEGY_RANKED = 'ranked';
const COMMONS_STRATEGY_SPREAD = 'spread';
const COMMONS_STRATEGY_NEEDIEST = 'neediest';
const COMMONS_STRATEGY_SHARES = 'shares';
const COMMONS_STRATEGIES = new Set([COMMONS_STRATEGY_RANKED, COMMONS_STRATEGY_SPREAD, COMMONS_STRATEGY_NEEDIEST, COMMONS_STRATEGY_SHARES]);
const HUB_SHARES_DEFAULT = 1;
const HUB_SHARES_MAX = 1000;
const COMMONS_NEEDIEST_REFRESH_MS = Number.parseInt(process.env.HIVE_COMMONS_NEEDIEST_REFRESH_MS || '60000', 10);
const COMMONS_SPREAD_MIX_EVERY = Number.parseInt(process.env.HIVE_COMMONS_SPREAD_MIX_EVERY || '7', 10);
function normalizeCommonsStrategy(value) {
  const strategy = String(value || '').trim().toLowerCase();
  return COMMONS_STRATEGIES.has(strategy) ? strategy : COMMONS_STRATEGY_RANKED;
}
let commonsStrategy = normalizeCommonsStrategy(process.env.HIVE_COMMONS_STRATEGY || process.env.HIVE_CONTRIBUTOR_STRATEGY);
// GOOSE_MODEL is a Goose-only compatibility input. Letting it fall back for Pi
// made a restart silently select a Goose model the initial Pi launcher never
// requested (#5039).
let MODEL = process.env.AGENT_MODEL || (BACKEND === 'goose' ? process.env.GOOSE_MODEL : '') || '';
let PI_SELECTION = parsePiModelSelection(MODEL);
// AGENT_MODEL_ROTATION cycled concrete models (see header). An explicit
// AGENT_MODEL wins and disables rotation, matching the explicit-intent rule
// that also skips transcript detection below.
const MODEL_ROTATION_SEED = process.env.HIVE_CONTAINER_NAME || process.env.AGENT_SESSION || require('os').hostname();
const MODEL_ROTATION = !MODEL
  ? createModelRotation(parseModelRotation(process.env.AGENT_MODEL_ROTATION), MODEL_ROTATION_SEED)
  : null;
// hivecommons/hive#24191: the hub filters the model named on each `ready`,
// so the rotation moves on BEFORE the ready that asks for the next task, not
// at dispatch: the model the hub checked is the model the task runs on. A
// headless dispatch only marks the current entry used.
let modelRotationUsed = false;
if (MODEL_ROTATION && MODEL_ROTATION.size) {
  MODEL = MODEL_ROTATION.current();
  PI_SELECTION = parsePiModelSelection(MODEL);
  console.log(`Model rotation: ${MODEL_ROTATION.size} models from AGENT_MODEL_ROTATION; starting with ${MODEL} (seed ${MODEL_ROTATION_SEED})`);
}
function markModelRotationDispatched() {
  if (!MODEL_ROTATION || !MODEL_ROTATION.size) return;
  modelRotationUsed = true;
}
function setRotationModel(next) {
  if (next === MODEL) return;
  MODEL = next;
  if (BACKEND === 'pi') PI_SELECTION = parsePiModelSelection(MODEL);
  console.log(`Model rotation: next model ${MODEL}`);
}
// selectRotationModelForReady picks the rotation entry a `ready` to hub names:
// the next entry once the current one has run a task, and never one this hub
// refused (model_not_accepted). False when the hub refused every entry: the
// relay then stops asking it for work and says so once.
function selectRotationModelForReady(hub) {
  if (!MODEL_ROTATION || !MODEL_ROTATION.size) return true;
  if (modelRotationUsed) {
    modelRotationUsed = false;
    setRotationModel(MODEL_ROTATION.advance());
  }
  const refused = (hub && hub.refusedModels) || null;
  if (!refused || !refused.size) return true;
  for (let tries = 0; refused.has(MODEL) && tries < MODEL_ROTATION.size; tries++) {
    const skipped = MODEL;
    const next = MODEL_ROTATION.advance();
    if (!refused.has(next)) console.log(`Model rotation: skipping ${skipped} (not accepted by ${hiveShortName(hub)})`);
    setRotationModel(next);
  }
  if (!refused.has(MODEL)) {
    hub.rotationExhaustedLogged = false;
    return true;
  }
  if (!hub.rotationExhaustedLogged) {
    hub.rotationExhaustedLogged = true;
    console.error(`Model rotation: ${hiveShortName(hub)} accepts none of the AGENT_MODEL_ROTATION models (${[...refused].join(', ')}); not asking it for work. Add a model it accepts${hub.acceptedModels && hub.acceptedModels.length ? ` (${hub.acceptedModels.join(', ')})` : ''} and restart the relay.`);
  }
  return false;
}
// Process environment is immutable for a running container in normal use. Keep
// the startup view so readiness/redaction stays consistent across reconnects
// (and so a later test/process mutation cannot change the declared contract).
const PI_ENV = BACKEND === 'pi' ? agentChildEnv() : {};
let piInvocationState = 'untested';
const REASONING_EFFORT = process.env.AGENT_REASONING_EFFORT || '';
const AGENT_ROLE = (process.env.HIVE_AGENT_ROLE || '').trim();
const STANDBY_MODE = ['1', 'true', 'yes', 'on'].includes((process.env.HIVE_STANDBY || '').trim().toLowerCase());
const STANDBY_LANES = (process.env.HIVE_STANDBY_LANES || '')
  .split(',')
  .map(s => s.trim())
  .filter(Boolean);
const STANDBY_MAX_CONCURRENT = Math.max(0, Number(process.env.HIVE_STANDBY_MAX_CONCURRENT || 1) || 0);
const STANDBY_DAILY_CAP = Math.max(0, Number(process.env.HIVE_STANDBY_DAILY_CAP || 0) || 0);
// Bounded batch (hivecommons/hive#22785): HIVE_MAX_NEW_TASKS caps the new
// tasks one run accepts; HIVE_FIX_ONLY starts with no new work at all. In the
// fix-only state the relay asks only for fix-pr rework (or, toward a hub
// without fix_only_ready_v1, not at all) and stays connected for the rework
// the hub pushes, then exits once its PRs no longer wait on it.
const contributorBatch = require('./lib/contributor-batch.js');
const BATCH_CONFIG = contributorBatch.parseBatchConfig(process.env);
const batch = contributorBatch.createBatch(BATCH_CONFIG);
// hivecommons/hive#22785: the hub answers a `ready` that sets fix_only with
// queued fix-pr rework or task_unavailable, never a new issue.
const FIX_ONLY_READY_CAP = 'fix_only_ready_v1';
const FIX_ONLY_NO_FIX_REASON = 'fix_only_no_fix';
const TEAM_METADATA_ENABLED = /^(1|true|yes|on)$/i.test((process.env.HIVE_CONTRIBUTOR_TEAM_METADATA || process.env.HIVE_TEAM_METADATA || '').trim());
// HIVE_SESSION — optional session label (multi-session-per-account). One GitHub
// account has one contributor identity per hub, and the hub keys task
// leases/cooldowns/ownership on that identity, so two relays under the same
// account would collide on a single active-task slot. Declaring a distinct
// session gives each relay an independent session-scoped identity
// (ContributorID#session) on the hub while auth/tier stay per-account. Defaults
// to the backend name so the common case — one relay per CLI backend under one
// account — works with no extra config. Omitted only if explicitly emptied.
const AGENT_SESSION = (process.env.HIVE_SESSION !== undefined
  ? process.env.HIVE_SESSION
  : BACKEND).trim();
// Neutral directory both entrypoints launch the CLI from ($HOME). Used to pin
// the cwd on relaunch; see launchCommandWithCwd for why the relay's own cwd is
// the wrong answer in local mode.
const AGENT_CWD = (process.env.HIVE_AGENT_CWD || '').trim();
// AGENT_LAUNCH_CMD is the launch line resolved by the entrypoint that started
// the pane. Local mode uses stricter sandbox flags than container mode; a relay
// restart must reuse that exact posture instead of deriving container defaults.
const ENTRYPOINT_LAUNCH_CMD = (process.env.AGENT_LAUNCH_CMD || '').trim();
const TMUX_SESSION = process.env.HIVE_AGENT_SESSION || 'contributor';
// Interactive CLIs outlive individual assignments, so their inherited
// environment cannot carry a per-task setting. The wrapper reads this
// session-scoped file on each invocation; one-shot children use their own env.
const FOOTER_FILE = process.env.HIVE_CONTRIBUTOR_FOOTER_FILE || path.join(
  '/tmp', `hive-contributor-footer-${process.getuid()}-${createHash('sha256').update(TMUX_SESSION).digest('hex')}`
);
function writeTaskFooter(task) {
  const tmp = `${FOOTER_FILE}.${process.pid}.tmp`;
  try {
    fs.writeFileSync(tmp, task && task.plain_text_agent_footer === true ? 'true\n' : 'false\n', { mode: 0o600 });
    fs.renameSync(tmp, FOOTER_FILE);
    return true;
  } catch (e) {
    try { fs.unlinkSync(tmp); } catch (_) {}
    try { fs.unlinkSync(FOOTER_FILE); } catch (_) {}
    console.error(`Cannot update contributor footer setting: ${e.message}`);
    return false;
  }
}
function clearTaskFooter() {
  try { fs.unlinkSync(FOOTER_FILE); } catch (_) {}
}
// A previous relay may have died without cleanup.
clearTaskFooter();
// The GitHub login this contributor pushes and opens PRs as — exported by
// contributor-agent.sh, which defaults it to the literal string "unknown" when
// registration did not supply one. Used to decide whether a PR seen in the pane
// is OURS (kubestellar/hive#6662); prAttributionEvidence() treats "unknown" as
// "identity not available" rather than as a login, so the authorship check is
// simply skipped instead of refusing every PR on a relay without one.
const CONTRIBUTOR_LOGIN = (process.env.HIVE_CONTRIBUTOR_USERNAME || '').trim();
// Where the hub-delivered, task-scoped token is written (injectGhToken). This
// deliberately does NOT default to /var/run/hive-metrics/gh-app-token.cache:
// that filename is the hub's FULL-privilege installation-token cache
// (bin/gh-app-token.sh, root-owned 0600 since audit H3). A relay started on a
// host that also runs hive-hub components (native install) would either
// clobber that cache with a short-lived repo-scoped token (relay running as
// root) or die on EACCES trying (any other uid — the write was uncaught), and
// detectCapabilities() would misreport the hub's own cache as this relay's
// credential. Distinct filename, same directory, so the contributor container
// (which owns /var/run/hive-metrics — src/Dockerfile.contributor) behaves as
// before. See kubestellar/hive#1861 / #3842 (audit N14).
const GH_TOKEN_CACHE = process.env.HIVE_GH_TOKEN_CACHE || (fs.existsSync('/var/run/hive-metrics')
  ? '/var/run/hive-metrics/contributor-gh-token.cache'
  : '/tmp/hive-gh-token.cache');
// Forgejo credentials must never be made available to GitHub tooling.
const FORGEJO_TOKEN_CACHE = GH_TOKEN_CACHE + '.forgejo';
const TASK_FILE = process.env.HIVE_TASK_FILE || '/tmp/contributor-task.json';
const CONTRIBUTOR_CONFIG_DIR = process.env.HIVE_CONTRIBUTOR_CONFIG_DIR || path.join(process.env.HOME || process.cwd(), '.config', 'hive');
const CONTRIBUTOR_ENV_FILE = process.env.HIVE_CONTRIBUTOR_ENV || path.join(CONTRIBUTOR_CONFIG_DIR, 'contributor.env');
// Per-instance state record (concurrent isolated relays, #24315).
//
// One contributor identity may run several relays at once, each as an isolated
// INSTANCE. The named-instance path (`just contribute-hive-instance <profile>`)
// gives each instance its own config dir; a relay started with
// HIVE_CONTRIBUTOR_INSTANCE set inside one config dir is also an instance. The
// PID record is that instance's state record, so a second instance never
// overwrites the first's only record (hivecommons/hive#14833):
//
//   default instance  -> contributor-relay.pid        (unchanged, legacy name)
//   named instance X  -> contributor-relay.<X>.pid
//
// The key is the sanitized HIVE_CONTRIBUTOR_INSTANCE and matches
// hive_relay_instance_key() in bin/contributor-local-relay.sh, so the shell
// guard and the relay name the SAME record.
const INSTANCE_KEY_MAX_BYTES = 64;
function sanitizeInstanceKey(raw) {
  const cleaned = String(raw == null ? '' : raw).replace(/[^A-Za-z0-9._-]/g, '');
  return cleaned.slice(0, INSTANCE_KEY_MAX_BYTES);
}
function relayInstanceKey() {
  return sanitizeInstanceKey(process.env.HIVE_CONTRIBUTOR_INSTANCE || '') || 'default';
}
function relayPidFileNameFor(key) {
  return key === 'default' ? 'contributor-relay.pid' : `contributor-relay.${key}.pid`;
}
const INSTANCE_KEY = relayInstanceKey();
const RELAY_PID_FILE = process.env.HIVE_RELAY_PID_FILE
  || path.join(CONTRIBUTOR_CONFIG_DIR, relayPidFileNameFor(INSTANCE_KEY));
// Scope the startup sweep to this instance even when two relays share the
// primary cache's parent directory.
const FIX_PUSH_DIR = path.join(path.dirname(path.resolve(GH_TOKEN_CACHE)),
  `hive-fix-push-${createHash('sha256').update(path.resolve(RELAY_PID_FILE)).digest('hex').slice(0, 24)}`);
const fixPushOwners = new Map();
const HUBS_SEEN_FILE = process.env.HIVE_HUBS_SEEN_FILE || path.join(CONTRIBUTOR_CONFIG_DIR, 'hubs-seen.json');
const RELAY_STATUS_FILE = process.env.HIVE_RELAY_STATUS_FILE || path.join(CONTRIBUTOR_CONFIG_DIR, 'relay-status.json');
const relaySession = randomUUID();
const relayStartedAt = new Date().toISOString();
// `hivectl relay drain|resume` (hivecommons/hive#24535) write this file beside
// the status file; see checkRelayControl.
const RELAY_CONTROL_FILE = process.env.HIVE_RELAY_CONTROL_FILE || path.join(path.dirname(RELAY_STATUS_FILE), 'relay-control.json');
const RELAY_CONTROL_SCHEMA = 'hive.relay.control/v1';
const RELAY_CONTROL_POLL_MS = 2000;
// `hivectl relay task` (#24846 H13) writes one per-task request here, beside
// the control file.
const RELAY_TASK_CONTROL_FILE = process.env.HIVE_RELAY_TASK_CONTROL_FILE || path.join(path.dirname(RELAY_STATUS_FILE), 'relay-task-control.json');
const RELAY_TASK_CONTROL_SCHEMA = 'hive.relay.task_control/v1';
// `hivectl relay permit` (#24846 H21) writes this file beside the control
// file: a one-task permit that lifts HIVE_MAX_NEW_TASKS once for a running relay.
const RELAY_PERMIT_FILE = process.env.HIVE_RELAY_PERMIT_FILE || path.join(path.dirname(RELAY_STATUS_FILE), 'relay-permit.json');
const RELAY_PERMIT_SCHEMA = 'hive.relay.permit/v1';
const HUBS_SEEN_MIN_WRITE_MS = 60000;
let hubsSeenWriteTimer = null;
let hubsSeenDirty = false;
let lastHubsSeenWrite = 0;
// #13293: owner-only, bounded JSONL of terminal task attempts ("what I've
// done"). Retained history, not lifetime totals: pruned to the newest
// RELAY_ACTIVITY_MAX_ENTRIES within RELAY_ACTIVITY_RETENTION_DAYS. Never holds
// prompts, task payloads, tokens, credentials or log text.
const RELAY_ACTIVITY_FILE = process.env.HIVE_RELAY_ACTIVITY_FILE || path.join(CONTRIBUTOR_CONFIG_DIR, 'relay-activity.jsonl');
const RELAY_ACTIVITY_MAX_ENTRIES = parsePositiveIntegerEnv('HIVE_RELAY_ACTIVITY_MAX_ENTRIES', 1000);
const RELAY_ACTIVITY_RETENTION_DAYS = parsePositiveIntegerEnv('HIVE_RELAY_ACTIVITY_RETENTION_DAYS', 90);
// #13456: the same file is a leveled audit stream. Each row class has its own
// cap so chatty command rows can never evict lifecycle history or terminal
// attempts: HIVE_RELAY_ACTIVITY_MAX_ENTRIES still bounds terminal attempts,
// lifecycle rows have a row cap and command rows a byte cap.
const RELAY_AUDIT_LIFECYCLE_MAX_ENTRIES = parsePositiveIntegerEnv('HIVE_RELAY_AUDIT_LIFECYCLE_MAX_ENTRIES', 10000);
const RELAY_AUDIT_COMMANDS_MAX_BYTES = parsePositiveIntegerEnv('HIVE_RELAY_AUDIT_COMMANDS_MAX_BYTES', 4 * 1024 * 1024);
// Owner-only working directory for the `commands` level: the gh/git shim
// wrappers (bin/), the current task's capture state and the spool the shim
// appends to. Nothing in it is a credential.
const RELAY_AUDIT_DIR = process.env.HIVE_RELAY_AUDIT_DIR || path.join(CONTRIBUTOR_CONFIG_DIR, 'relay-audit');
const RELAY_AUDIT_SHIM_DIR = path.join(RELAY_AUDIT_DIR, 'bin');
const RELAY_AUDIT_STATE_FILE = path.join(RELAY_AUDIT_DIR, 'state.json');
const RELAY_AUDIT_SPOOL_FILE = path.join(RELAY_AUDIT_DIR, 'commands.spool.jsonl');
const RELAY_AUDIT_DRAIN_MS = 15000;
const activityAttempts = new Map();
const MCP_CONFIG_FILE = process.env.HIVE_MCP_CONFIG_FILE || path.join(CONTRIBUTOR_CONFIG_DIR, 'mcp.json');

// --- Eval task mode (hivecommons/hive#22316, relay children #22338/#22350) --
// Opt-in, default off: without HIVE_EVAL_OPT_IN=1 the relay declines every
// eval assignment and advertises nothing. With it, the relay accepts up to
// HIVE_EVAL_MAX_PER_DAY sandboxed eval tasks per UTC day (counter persisted
// beside the relay state so a restart does not reset the budget), runs them
// with push/PR/comment hard-blocked, and reports an eval_result frame instead
// of task_complete. Eval runs use the relay's normal backend and setup; the
// daily counter and the sandbox are the only new machinery.
const EVAL_KIND = 'eval';
const EVAL_OPT_IN = (process.env.HIVE_EVAL_OPT_IN || '').trim() === '1';
const EVAL_MAX_PER_DAY = parsePositiveIntegerEnv('HIVE_EVAL_MAX_PER_DAY', 3);
const EVAL_STATE_FILE = process.env.HIVE_EVAL_STATE_FILE || path.join(CONTRIBUTOR_CONFIG_DIR, 'eval-state.json');
// Bounded eval diff: the relay caps what it sends (the hub bounds again on
// receipt). Same order as the hub's cap.
const EVAL_DIFF_MAX_BYTES = 256 * 1024;
// Largest review verdict or comment artifact the relay reads back from the child.
const REVIEW_ARTIFACT_MAX_BYTES = 64 * 1024;
// The repo test command an eval run tries on the patched tree. Explicit
// override first; else a best-effort detection from the checkout's manifests
// (package.json scripts.test, go.mod, Makefile); else none (the hub's scoring
// treats missing tests as a tie on that criterion, never a loss).
const EVAL_TEST_CMD = (process.env.HIVE_EVAL_TEST_CMD || '').trim();

// --- Delivery mode (kubestellar/hive#2538) -------------------------------
// The relay can deliver a task to the backend CLI in one of two ways:
//
//   interactive (default) — the legacy path: type the prompt into a live
//     tmux pane with `tmux send-keys` and scrape the pane for readiness,
//     progress and completion. Requires an attached-or-attachable TTY and is
//     unchanged by this feature.
//
//   headless — the non-interactive path added for #2538: drive the backend
//     CLI in a one-shot / print invocation (`claude -p`, `copilot -p`,
//     `codex exec`, …), capture its stdout/stderr, and report completion or a
//     REAL error back over the same WebSocket channel. No tmux, no pane
//     scraping, no waiting on an invisible prompt — so a K8s Job/Deployment
//     running this mode either runs to completion or fails loudly (the exact
//     "healthy-looking but stalled pod" failure #2538 warns about), and it
//     never needs a human to attach and type `/login`.
//
// This is opt-in and additive: absent/any-other value keeps the interactive
// path exactly as before. K8s manifests (#2549) and the credential boundary
// (#2537) are the explicit follow-ons and are NOT built here.
const MODE_INTERACTIVE = 'interactive';
const MODE_HEADLESS = 'headless';
// HEADLESS_ONLY_BACKENDS run headless whatever CONTRIBUTOR_MODE says: the relay
// has no pane classifier for them (bin/lib/pane-classifier.js), so an
// interactive tmux launch never reads as ready and no task is ever sent. An
// opencode contributor in local mode sat at "CLI is not ready yet —
// withholding ready" in front of an idle opencode prompt.
const HEADLESS_ONLY_BACKENDS = new Set(['cline', 'opencode', 'qwen', 'crush', 'droid', 'codewhale', 'kiro', 'grok', 'hermes', 'openclaw']);
const CONTRIBUTOR_MODE = HEADLESS_ONLY_BACKENDS.has(BACKEND) || process.env.CONTRIBUTOR_MODE === MODE_HEADLESS
  ? MODE_HEADLESS
  : MODE_INTERACTIVE;
// Pane-host transport. The interactive path historically assumed tmux owns
// the pane. When the relay itself runs inside Herdr (HERDR_ENV=1 and
// HERDR_PANE_ID set by the host), capture, send, foreground and liveness go
// through the herdr CLI against that pane; the pure pane classifier is
// unchanged because it consumes pane text either way. Verified live
// against herdr 0.9.5: pane read --source visible returns plain text,
// pane process-info returns foreground_processes JSON, and pane send-keys
// rejects unknown keys. Orca is detected and reported the same way, but
// its terminal transport is not wired in this slice (its JSON read shapes
// were not verified against a live runtime), so the tmux path still runs
// inside Orca terminals. HIVE_PANE_HOST=tmux|herdr|orca overrides detection.
function detectPaneHostKind() {
  const override = process.env.HIVE_PANE_HOST;
  if (override === 'herdr') {
    if (!process.env.HERDR_PANE_ID) {
      console.log('HIVE_PANE_HOST=herdr without HERDR_PANE_ID; falling back to tmux transport');
      return 'tmux';
    }
    return override;
  }
  if (override === 'orca' || override === 'tmux') return override;
  if (process.env.HERDR_ENV === '1' && process.env.HERDR_PANE_ID) return 'herdr';
  if (process.env.ORCA_PANE_KEY || process.env.TERM_PROGRAM === 'Orca') return 'orca';
  return 'tmux';
}
// Pinned at startup, like CONTRIBUTOR_MODE: a later environment mutation
// must not reroute pane IO mid-task.
const PANE_HOST = detectPaneHostKind();
const HERDR_PANE_ID = process.env.HERDR_PANE_ID || '';
function paneHostKind() { return PANE_HOST; }
function herdrPaneId() { return HERDR_PANE_ID; }
function herdrPaneExec(args) {
  // argv form only: pane ids and task text are untrusted positional data and
  // must never be interpolated into a shell string.
  return execFileSync('herdr', ['pane', ...args], { encoding: 'utf8', timeout: 15000 });
}
const HERDR_KEY_NAMES = { Enter: 'enter', Escape: 'esc', 'C-c': 'ctrl+c', 'C-u': 'ctrl+u', 'C-l': 'ctrl+l', 'C-a': 'ctrl+a', 'C-k': 'ctrl+k', Down: 'down', Up: 'up', Space: 'space' };
function herdrKeyName(key) { return HERDR_KEY_NAMES[key] || String(key).toLowerCase(); }
function paneSendKeys(...keys) {
  if (PANE_HOST === 'herdr') {
    herdrPaneExec(['send-keys', herdrPaneId(), ...keys.map(herdrKeyName)]);
  } else {
    execSync(`tmux send-keys -t ${TMUX_SESSION} ${keys.join(' ')}`, { timeout: 15000 });
  }
}
function paneSendText(text) {
  if (PANE_HOST === 'herdr') {
    herdrPaneExec(['send-text', herdrPaneId(), '--', text]);
  } else {
    execSync(`tmux send-keys -t ${TMUX_SESSION} -l ${shellQuote(text)}`, { timeout: 15000 });
  }
}
// contributor-agent.sh creates and exports this before starting the relay. Pin
// it at process startup just like CONTRIBUTOR_MODE so a later environment
// mutation cannot make the one-shot CLI run outside the workspace that was
// granted to Codex with --add-dir.
const TASK_WORKSPACE_DIR = process.env.HIVE_WORKSPACE_DIR || process.cwd();
// The same variable WITHOUT the cwd fallback, for the one consumer that must
// never guess: the task-exit checkout sweep (taskCheckoutDir, #7790). In local
// mode the relay's cwd is the operator's own hive checkout, and a sweep that
// fell back to it would stash the operator's work.
const TASK_CHECKOUT_ROOT = (process.env.HIVE_WORKSPACE_DIR || '').trim();

// Where the headless runner records its current lifecycle state as JSON, so a
// supervising process (or a future K8s liveness/readiness probe reading the
// file) can distinguish waiting / working / done / failed — instead of a pod
// that merely looks alive. Best-effort: a write failure never aborts a task.
const HEADLESS_STATUS_FILE = process.env.HIVE_HEADLESS_STATUS_FILE || '/tmp/contributor-headless-status.json';

// Coarse lifecycle states reported by the headless runner. Named so probes and
// logs agree on the vocabulary rather than matching free text.
const HEADLESS_STATE_WAITING = 'waiting'; // authenticated, no task in flight
const HEADLESS_STATE_WORKING = 'working'; // one-shot CLI invocation running
const HEADLESS_STATE_DONE = 'done';       // last task completed (exit 0)
const HEADLESS_STATE_FAILED = 'failed';   // last task failed (non-zero/spawn error)


// What we type. Short and free of shell metacharacters by construction — it is
// interpolated into a tmux send-keys command line below.
const TRANSIENT_API_ERROR_NUDGE_MESSAGE = 'try again';
// Bounded so a persistent upstream failure ends as an honest task failure
// rather than an infinite typing loop. Mirrors the hub's cap and cooldown.
const TRANSIENT_API_ERROR_MAX_NUDGES = 3;
const TRANSIENT_API_ERROR_NUDGE_COOLDOWN_MS = 90000;

// What the relay types at an unattended pane that stopped to ask a question
// (kubestellar/hive#5281). The task prompts already tell agents to decide for
// themselves — an agent that stops to ask is one that forgot, and a human
// watching would type exactly this line. When nobody is watching, nobody does.
//
// Letters, spaces and one comma, by construction. tmuxSendNudge passes this as
// a literal argv element, so punctuation is safe; the test remains as a cheap
// pin that this unattended prompt stays plain.
const AUTONOMY_NUDGE_MESSAGE =
  'no human is available to answer, so proceed autonomously with your best judgment';

// What the relay types when a backend's own reviewer posts notes UNDER the
// agent's HIVE_VERDICT line (hivecommons/hive#7759). omp's `--advisor` runtime
// reviews every turn passively and injects its notes after the turn ends, so
// its review of the agent's FINAL turn lands on the pane after the sentinel —
// and the sentinel being final (#5376, #7662, #7733) means the relay used to
// kill the CLI with those notes unread. Two live tasks each ended under a stack
// of ⟦concern⟧ notes; one was a real, cheap fix the agent would have made.
//
// The agent is asked ONCE per task to address them and re-print the verdict;
// the second verdict is final whatever appears under it. See
// maybeRequestPostVerdictReview for the bound and POST_VERDICT_REVIEW_MARKERS
// for which backends and which notes qualify.
//
// The opening phrase doubles as the anchor postVerdictReviewAnswered() looks
// for in the CLI's echo of this message, so that a verdict is only read as the
// SECOND one when it sits below that echo. Keep it at the very start, short
// enough to survive tmux wrapping at any sane pane width, and keep
// POST_VERDICT_REVIEW_ANCHOR a verbatim prefix of it.
//
// What actually gets typed is buildPostVerdictReviewMessage() below, which
// quotes the notes in question (#7935); this constant is the wording it falls
// back to when there is nothing quotable.
const POST_VERDICT_REVIEW_MESSAGE =
  'Advisor notes were posted after your verdict. Address the concerns that apply to your change, skip nits and anything already handled, then print the HIVE_VERDICT line again on its own line.';
const POST_VERDICT_REVIEW_ANCHOR = 'Advisor notes were posted after your verdict';
// The instruction half of the message, reused verbatim by the quoting form
// below so the two spellings cannot drift.
const POST_VERDICT_REVIEW_INSTRUCTION =
  'Address the ones that apply to your change, skip nits and anything already handled, then print the HIVE_VERDICT line again on its own line.';

// #7935: the message above names the EVENT ("notes were posted") but not the
// NOTES. That is unambiguous only when the pane holds exactly the notes the
// relay means. It usually does not: an advisor that reviews every turn has
// already posted 1–3 mid-turn notes the agent read and acted on, so "advisor
// notes were posted after your verdict" reads perfectly well as "the ones you
// already handled". Observed on projectbluefin/utah#24: the agent matched the
// nudge to two mid-turn ⟦blocker⟧s it had resolved, searched the hub and the
// PR for anything newer, found nothing, and re-printed the verdict — and the
// wrong-file citation the advisor had actually flagged shipped in utah#225.
// The relay has the notes in hand when it types the nudge (it already logs
// them), so it quotes them.
//
// Quoted as ONE line, joined with ` | `: the nudge path types a literal
// keystroke burst (tmuxSendNudge) with no bracketed-paste settle behind it, so
// an embedded newline risks submitting the first line on its own and typing
// the rest into a working agent. A single line has no such failure mode.
const POST_VERDICT_NOTE_JOINER = ' | ';
// Per-note and per-message bounds. A note block is the advisor's own prose and
// can run long; the point of quoting is to identify WHICH note, and the full
// text is on the pane right above the nudge either way.
const POST_VERDICT_NOTE_MAX_CHARS = 400;
const POST_VERDICT_NOTES_MAX_QUOTED = 4;

// sanitizePostVerdictNote makes one advisor note safe to type back into the
// pane: one line, no control characters, and — the load-bearing part — no
// live `HIVE_VERDICT:` sentinel.
//
// The CLI echoes what it is typed, and a long echo WRAPS, so any fragment of
// the nudge can land at the start of a pane row. hiveVerdictLineRe() anchors
// at line start, so an advisor note quoting the agent's own
// `HIVE_VERDICT: complete` line would be read back by detectHiveVerdict() as
// the SECOND verdict the follow-up is waiting for and finalize the task on the
// spot — the follow-up answering itself. Dropping the colon defuses it (the
// regex requires `HIVE_VERDICT:`) and still reads as prose. The existing
// "the echoed request must not itself read as a verdict" pin on the static
// message is the same rule; this is it applied to text the relay did not write.
function sanitizePostVerdictNote(text) {
  return String(text == null ? '' : text)
    // eslint-disable-next-line no-control-regex
    .replace(/[\u0000-\u001f\u007f]/g, ' ')
    .replace(/HIVE_VERDICT\s*:/gi, 'HIVE_VERDICT')
    .replace(/\s+/g, ' ')
    .trim();
}

function truncatePostVerdictNote(text) {
  return text.length > POST_VERDICT_NOTE_MAX_CHARS
    ? `${text.slice(0, POST_VERDICT_NOTE_MAX_CHARS - 1).trimEnd()}…`
    : text;
}

// buildPostVerdictReviewMessage renders the follow-up with the notes that
// earned it quoted inline. Falls back to the bare POST_VERDICT_REVIEW_MESSAGE
// when there is nothing quotable, so a pane shape the block parser cannot read
// degrades to exactly the pre-#7935 behaviour rather than to a truncated
// sentence. POST_VERDICT_REVIEW_ANCHOR stays a verbatim prefix either way,
// which is what keeps postVerdictReviewAnswered() and
// paneHoldsUnsubmittedPrompt() unchanged.
function buildPostVerdictReviewMessage(notes) {
  const quotable = (Array.isArray(notes) ? notes : [])
    .map(n => truncatePostVerdictNote(sanitizePostVerdictNote(n)))
    .filter(Boolean);
  if (quotable.length === 0) return POST_VERDICT_REVIEW_MESSAGE;
  const shown = quotable.slice(0, POST_VERDICT_NOTES_MAX_QUOTED);
  const omitted = quotable.length - shown.length;
  const quoted = shown.map((n, i) => `(${i + 1}) "${n}"`).join(POST_VERDICT_NOTE_JOINER);
  const more = omitted > 0
    ? ` (and ${omitted} more note${omitted === 1 ? '' : 's'} below your verdict on the pane)`
    : '';
  return `${POST_VERDICT_REVIEW_ANCHOR} — these ones, not any note you already handled earlier in this turn: ` +
    `${quoted}${more}. ${POST_VERDICT_REVIEW_INSTRUCTION}`;
}
// #7879: hard cap on review follow-ups per task. The first is earned by any
// new ⟦blocker⟧/⟦concern⟧ under the verdict; the second ONLY by a ⟦blocker⟧
// that was not on the pane at the previous verdict. Never a third.
const POST_VERDICT_REVIEW_MAX_FOLLOWUPS = 2;
// Heading under which notes that were still unaddressed when the task
// finalized are recorded in the task_complete summary and the PR comment.
const UNADDRESSED_ADVISOR_NOTES_HEADING = 'Advisor notes not addressed before completion';

// #7862: a `HIVE_VERDICT: complete` with no PR behind it gets one follow-up
// before it is finalized. Same once-per-task bound and same pending/answered
// mechanics as the #7759 review follow-up above.
const PR_CLAIM_FOLLOWUP_MESSAGE =
  'Your verdict says complete, but no PR for this task exists. Open it now — branch, commit, push, gh pr create — and then print the HIVE_VERDICT line again on its own line; or, if there is nothing to ship, print HIVE_VERDICT: no_work_needed — <reason> instead.';
const PR_CLAIM_FOLLOWUP_ANCHOR = 'Your verdict says complete, but no PR for this task exists';
// The verdict's reason text claims a PR. Only such a claim triggers the
// follow-up: a bare `complete` with no PR is booked evidence-less by the hub
// (same issue), but it is not a contradiction the relay can put to the agent.
const PR_CLAIM_PATTERN = /\bPRs?\b|pull[ -]request|\bopened\b/i;
// A PR the agent opened inside its own fork (see detectForkPRURLs). The anchor
// is the message's fixed opening, so followUpAnswered() can find the echo.
const FORK_PR_FOLLOWUP_ANCHOR = 'That PR is in your fork, not in ';
function buildForkPRFollowUpMessage(url, repo) {
  const owner = (/^https:\/\/github\.com\/([^/]+)\//.exec(url) || [])[1] || '<your-login>';
  return `${FORK_PR_FOLLOWUP_ANCHOR}${repo}, so the hive cannot see it: ${url}. ` +
    `Close it, then open it again against the upstream repository with 'gh pr create --repo ${repo} --head ${owner}:<your-branch>' ` +
    `(keep the --base the task gave you), and print the HIVE_VERDICT line again on its own line.`;
}

const BYTES_PER_MIB = 1024 * 1024;
const DEFAULT_HEADLESS_MAX_OUTPUT_MIB = 16;
const DEFAULT_HEADLESS_MAX_OUTPUT_BYTES = DEFAULT_HEADLESS_MAX_OUTPUT_MIB * BYTES_PER_MIB;
const HEADLESS_MAX_OUTPUT_ENV = 'HIVE_RELAY_MAX_OUTPUT_BYTES';

function parsePositiveIntegerEnv(name, fallback) {
  const raw = process.env[name];
  if (!raw) return fallback;
  const parsed = Number.parseInt(raw, 10);
  return Number.isFinite(parsed) && parsed > 0 ? parsed : fallback;
}

// Cap on captured child output kept in memory / sent to the hub, so a chatty
// CLI cannot grow the buffer without bound. The tail is what matters for an
// audit trail, mirroring TMUX_TAIL_LINES on the interactive path.
const HEADLESS_MAX_OUTPUT_BYTES = parsePositiveIntegerEnv(HEADLESS_MAX_OUTPUT_ENV, DEFAULT_HEADLESS_MAX_OUTPUT_BYTES);

// #7932: the hub reads a contributor frame under a hard cap — wsMaxMessageSize
// in src/pkg/dashboard/contribute_ws.go, 64 KiB — installed with
// conn.SetReadLimit. gorilla/websocket does not truncate an oversized message:
// it closes the connection with 1009 "message too big" and the frame is LOST.
// For a task_complete that is a reconnect loop rather than a dropped log line —
// the completion never lands, the hub's lease outlives the close, the same task
// is handed back, and the agent redoes work it already shipped (four times over
// against projectbluefin/utah#24 on the live Bluefin hub, one of the runs having
// opened a real PR).
//
// It is a headless-mode failure in practice. The interactive path's tmux_output
// is fifteen terminal ROWS, which cannot be large. A JSON-streaming backend such
// as pi (`--mode json`) emits one whole tool_execution_end event — embedded diff
// and all — per LINE, so the same fifteen lines is routinely hundreds of KiB.
// The bound therefore belongs on BYTES, at the point every frame passes through
// (sendTo), not on a line count at each call site that happens to build a tail.
const DEFAULT_HUB_MAX_FRAME_BYTES = 64 * 1024;
// Headroom kept under the hub's ceiling. The read limit measures the decoded
// payload, which is exactly the JSON we serialize, so the arithmetic is not in
// question — but a hub deployed with a slightly different bound, or a proxy that
// counts a frame's overhead against it, must not put us back on the wrong side
// of a hard close. What the slack costs is audit tail; what it buys is that a
// completion always lands.
const WS_FRAME_HEADROOM_BYTES = 4 * 1024;
// Floor for a hub-advertised limit, so a hub advertising something smaller than
// the headroom cannot leave the relay with a zero or negative budget.
const MIN_WS_FRAME_BYTES = 4 * 1024;
// Budget for a hub that does not advertise its limit (every hub released before
// #7932). 64 KiB has been the hub's value for the life of the protocol.
const WS_FRAME_BYTES = DEFAULT_HUB_MAX_FRAME_BYTES - WS_FRAME_HEADROOM_BYTES;
// How much captured output any single frame carries. Far below the frame budget
// on purpose: tmux_output is an audit TAIL — the last thing the agent printed,
// read by a human on the ops surface — not a transcript. 8 KiB is several
// screens of ordinary CLI output and still leaves the frame budget almost
// entirely to the fields that carry meaning (pr_url, verdict, summary).
const OUTPUT_TAIL_MAX_BYTES = 8 * 1024;
const OUTPUT_TAIL_TRUNCATED_MARKER = '[relay: output tail truncated to fit the hub frame limit]';
const TEXT_TRUNCATED_SUFFIX = ' […truncated]';
// Frame fields that are pure payload: truncating one changes how much of the
// story the frame tells, never what the frame MEANS. An allowlist, not a
// denylist — type, task_id, task_gen, result, verdict, pr_url and every other
// protocol field must survive a clamp intact, and a field nobody has thought
// about yet is protocol until someone says otherwise. Ordered most-expendable
// first: the tail before the human-readable summary, the summary before the
// reason a task failed.
const FRAME_TRUNCATABLE_FIELDS = ['tmux_output', 'prompt', 'summary', 'title', 'reason', 'verdict_reason'];

const TMUX_TAIL_LINES = 15;
const NEEDS_LOGIN_CONFIRM_TICKS = 3;
// #6667: the window detectPRURL scans is NOT the 15-line protocol payload.
// TMUX_TAIL_LINES is sized for the audit trail the hub stores, and of those 15
// terminal rows roughly ten are TUI chrome — the input box, the status bar, the
// hint line — so only a handful of real output rows survive. A PR URL the agent
// genuinely printed scrolls out of that window within seconds of being printed,
// and the relay then reports no PR for a task that shipped one. Scan deep
// scrollback for the URL while still sending only the tail upstream.
const PR_SCAN_LINES = 400;
const HEARTBEAT_INTERVAL_MS = 30000;
const HEARTBEAT_TIMEOUT_MS = 90000;
const RELAY_TEST_TIMING = process.env.HIVE_RELAY_TEST_TIMING === '1';
const PROGRESS_REPORT_INTERVAL_MS = RELAY_TEST_TIMING ? 100 : 120000;
// #7841: how often the relay glances at the pane for a HIVE_VERDICT line
// between progress ticks. The tick loop is what credits a verdict, but it runs
// every PROGRESS_REPORT_INTERVAL_MS, so a verdict printed just after a tick sat
// unacted-on for up to two minutes — and whatever re-woke the agent in that
// window (a background shell exiting, omp's todo reminder) ran on after the
// task had, in every sense that matters, finished. The watch is a pure pane
// read; when it sees a fresh verdict it runs the SAME progressTick early rather
// than duplicating any of its judgement.
const VERDICT_WATCH_INTERVAL_MS = RELAY_TEST_TIMING ? 30 : 5000;
// #7907: how long a HIVE_VERDICT line must have been on the pane before the
// tick that finalizes on it. omp queues the advisor notes generated mid-turn
// and appends them at the END of the agent's turn — the same instant as the
// final message — and renders them under the verdict about a second later.
// The #7841 fast path saw the verdict while that message was still streaming
// and judged a pane the notes had not reached yet, so whether #7879 recorded
// them depended on the phase of a 5 s timer (utah#218 lost four). A verdict
// first seen on this capture is re-captured on a later tick, at least this
// long after; one extra interval at most, no new turns. The test harness sets
// it to 0 via __setVerdictSettleMs and opts in per case.
let VERDICT_SETTLE_MS = 2000;
const MAX_RECONNECT_DELAY_MS = 60000;
const BASE_RECONNECT_DELAY_MS = 1000;
// hivecommons/hive#24183, #24233: a hive that refuses this relay for its model,
// reasoning effort, registration token or revoked account will refuse it again
// on an immediate retry. The relay used to exit on that refusal, and a
// supervisor that restarted it at once retried every second or two, each
// attempt a refusal logged on the hub. It now stays up and retries that hub on
// this slower, growing delay instead.
const REFUSED_RETRY_BASE_MS = 60 * 1000;
const REFUSED_RETRY_MAX_MS = 30 * 60 * 1000;
const TOKEN_REFRESH_MARGIN_MS = 300000;
const TMUX_COMMAND_TIMEOUT_MS = Number(process.env.HIVE_TMUX_COMMAND_TIMEOUT_MS) || 15000;
const LIVE_CLI_FIRST_INTERRUPT_DELAY_MS = Number(process.env.HIVE_LIVE_CLI_FIRST_INTERRUPT_DELAY_MS) || 1000;
const LIVE_CLI_SECOND_INTERRUPT_DELAY_MS = Number(process.env.HIVE_LIVE_CLI_SECOND_INTERRUPT_DELAY_MS) || 2000;
const LIVE_CLI_SHELL_WAIT_TIMEOUT_MS = Number(process.env.HIVE_LIVE_CLI_SHELL_WAIT_TIMEOUT_MS) || 5000;
const LIVE_CLI_SHELL_WAIT_POLL_MS = Number(process.env.HIVE_LIVE_CLI_SHELL_WAIT_POLL_MS) || 250;
const LIVE_CLI_RESPAWN_SETTLE_MS = Number(process.env.HIVE_LIVE_CLI_RESPAWN_SETTLE_MS) || 500;
// MAX_TASK_DURATION_MS is a PROGRESS lease, not a wall-clock budget
// (kubestellar/hive#5321). It bounds how long a task may go without the relay
// observing forward progress; every tick that sees new pane output re-arms it
// from now. It is NOT "the longest a task may take".
//
// It used to be exactly that, and the result was a bug: the timer was armed
// once in startProgressReporting() and never re-armed, so a task was killed at
// a flat 30 minutes however hard the agent was working. Observed live on
// 2026-08-31 it killed an agent that had already committed and pushed and was
// blocked on a green `go test` run — the hub booked the task `failed` 57
// seconds before that task's PR (#5320) was opened, and returned the issue to
// the failure cooldown. Any task whose honest duration exceeds this bound was
// not slow, it was impossible.
//
// The hang case the wall was nominally there for is covered — better — by
// PANE_STALL_TIMEOUT_MS, which fails a frozen pane in 20 minutes and confirms
// the verdict over multiple ticks. What remains here is a coarser second
// opinion on the same question, kept because it is armed from the timer wheel
// rather than from the tick loop and so still fires if the tick loop itself
// dies.
const MAX_TASK_DURATION_MS = 1800000;

// ABSOLUTE_TASK_DEADLINE_MS is the backstop the progress lease deliberately
// does not provide: a ceiling on total elapsed time from task assignment,
// re-armed by nothing. A task that produces output forever (a retry loop
// redrawing a spinner is output) would otherwise hold its lease indefinitely.
//
// Set far above the working range — the point is to bound the pathological
// case, not to second-guess a long one. Crossing it is a statement about this
// runtime, not about the agent's work, so it is reported as an `environment`
// failure (see the failCurrentTask contract).
const ABSOLUTE_TASK_DEADLINE_MS = Number(process.env.HIVE_ABSOLUTE_TASK_DEADLINE_MS) || 4 * 60 * 60 * 1000;
// A ClankeR review must report before the hub's 30-minute task watchdog, so the
// review child is killed at this ceiling. The hub retakes the review lane claim
// when the result lands, so this no longer depends on the claim lifetime.
const REVIEW_DEADLINE_MS = Number(process.env.HIVE_REVIEW_DEADLINE_MS) || 25 * 60 * 1000;
// Bounds for the review's scratch-clone git calls and its logged output tail.
const REVIEW_GIT_TIMEOUT_MS = 120 * 1000;
const REVIEW_DIAGNOSTIC_TAIL_BYTES = 4096;

// Hard ceiling on a single headless one-shot invocation (kubestellar/hive#2538).
// The interactive path has no pane to scrape for progress on the headless path,
// so a headless child cannot use the progress lease above: there is no
// equivalent signal. It gets the ABSOLUTE bound enforced directly on the
// process instead, so a wedged CLI is killed and reported failed rather than
// hanging the pod forever — and, per #5321, a long-but-live headless run is no
// longer killed at 30 minutes either.
//
// This bound only holds if the HUB agrees (hivecommons/hive#7778). The hub's
// own lease on the task is a progress lease: it is renewed by every
// task_progress frame and reclaimed — the task revoked, the issue put in
// failure cooldown — after 30 minutes without one. The interactive path feeds
// it from progressTick(); the headless path used to send a single task_progress
// when the child started and nothing more, so the hub took every headless task
// back at 30 minutes regardless of this ceiling, and the revoke killed a live
// child mid-run. runHeadlessTask() now reports progress on the same cadence as
// the interactive path for as long as its child is alive (headlessProgressTick).
const HEADLESS_TASK_TIMEOUT_MS = Number(process.env.HIVE_HEADLESS_TASK_TIMEOUT_MS) || ABSOLUTE_TASK_DEADLINE_MS;

// First-output deadline for a headless one-shot child (hivecommons/hive#24793).
// The ceiling above is hours long, so a CLI that never starts working (a bad
// credential or an unreachable provider route that it retries silently) would
// hold the contributor slot for that whole time. A child that prints nothing on
// stdout or stderr within this window is killed and the task fails as an
// `environment` failure. Generous by default so slow-startup CLIs are not cut
// off; HIVE_HEADLESS_STARTUP_DEADLINE_MS overrides it.
const HEADLESS_STARTUP_DEADLINE_MS = Number(process.env.HIVE_HEADLESS_STARTUP_DEADLINE_MS) || 10 * 60 * 1000;
// Only backends whose headless invocation streams output while it works can be
// judged by silence. `claude -p` (and litellm/copilot/agy) may print nothing
// until the run completes, so a silent child there is normal, not stuck.
// openclaw joins them for the failure mode #24793 exists for: a run with a bad
// credential retries silently past any bounded time (RFC #23833
// re-verification: a bogus OPENAI_API_KEY was still running, printing nothing,
// after 150 s), while its runtime logs state transitions to stderr during a
// live turn, so a working run is not silent. No end-to-end healthy task run is
// claimed for openclaw on that evidence — same caveat as the slice-2 backends.
const HEADLESS_STREAMING_BACKENDS = new Set(['codex', 'cline', 'pi', 'openclaw']);
const NETWORK_ERROR_RETRY_DELAY_MS = 5000;

// ── Auto-update (contributor relay self-update) ────────────────────────────
// HIVE_RELAY_AUTO_UPDATE=1 enables the feature (default off).
// HIVE_RELAY_AUTO_UPDATE_BRANCH sets the branch to track (default v6).
// HIVE_RELAY_AUTO_UPDATE_INTERVAL_MS sets the during-run check interval (default 15 minutes).
// HIVE_RELAY_AUTO_UPDATE_FETCH_TIMEOUT_MS sets the git fetch timeout (default 30 seconds).
const AUTO_UPDATE_ENABLED = ['1', 'true', 'yes', 'on'].includes((process.env.HIVE_RELAY_AUTO_UPDATE || '').trim().toLowerCase());
const AUTO_UPDATE_BRANCH = (process.env.HIVE_RELAY_AUTO_UPDATE_BRANCH || 'v6').trim();
const AUTO_UPDATE_INTERVAL_MS = Number(process.env.HIVE_RELAY_AUTO_UPDATE_INTERVAL_MS) || 15 * 60 * 1000;
const AUTO_UPDATE_FETCH_TIMEOUT_MS = Number(process.env.HIVE_RELAY_AUTO_UPDATE_FETCH_TIMEOUT_MS) || 30 * 1000;
// Loop guard: remember the SHA we last updated to, so a re-exec that finds
// itself still behind on the same SHA stops trying rather than looping.
let autoUpdateLastAppliedSha = null;
// Track whether we are currently in an auto-update re-exec. The forwarding
// parent sets HIVE_RELAY_AUTO_UPDATE_REEXEC before spawning the new build, so
// a fresh relay starts knowing it was re-execed; the re-exec path also sets
// this flag in-process while handing over.
let autoUpdateReexecing = process.env.HIVE_RELAY_AUTO_UPDATE_REEXEC === '1';
// The relay watch-log mirror (bin/lib/contributor-relay-log.js), kept so the
// auto-update handoff can stop it: the re-execed build opens - and truncates -
// the same file, and the forwarding parent must not keep writing into it.
let relayLogMirror = null;

// After the hub sends an explicit task_unavailable negative-ack (no admissible
// work, a disabled tier, a concurrency limit, or a token-mint failure — see
// kubestellar/hive#2436), wait before re-asking so we neither hang forever
// (the old silent-nil behaviour) nor busy-loop the hub.
const TASK_UNAVAILABLE_RETRY_MS = 30000;
// ── What the relay says when the hive has no work for it (hivecommons/hive#19049) ──
//
// The wire reason no_matching_work covers BOTH an empty queue and a queue whose
// every item was dropped by a filter the hive does not name on the wire
// (cooldown, disabled or denied repository, an open or recently merged PR
// already claiming it, own work); the hive logs which filter dropped each issue
// on its own side. Capability, repository-scope, tier (level) and rate (quota)
// refusals do have their own reasons, so those are named. A raw reason code
// every 30s read as a fault to contributors new to ClankeR, so the relay says
// the state once, in a sentence naming the hive, repeats only a short line at a
// slow cadence, announces when work appears, and checks less often while the
// answer stays the same.
const NO_MATCHING_WORK_REASON = 'no_matching_work';
// hivecommons/hive#24191: the hub answers a ready whose model it refuses.
const MODEL_NOT_ACCEPTED_REASON = 'model_not_accepted';
const QUEUE_EMPTY_REASON = 'queue_empty';
const NO_WORK_BACKOFF_MAX_MS = 5 * 60 * 1000;
const NO_WORK_BACKOFF_FACTOR = 2;
const NO_WORK_STILL_LOG_INTERVAL_MS = 10 * 60 * 1000;
const MS_PER_SECOND = 1000;
const SECONDS_PER_MINUTE = 60;
// queue_state values written to the relay status file and the tmux status line.
const QUEUE_STATE_EMPTY = 'queue-empty';
const QUEUE_STATE_NO_MATCH = 'no-match';
const QUEUE_STATE_FILTERED = 'filtered';
const QUEUE_STATE_WORKING = 'working';
const QUEUE_STATE_WAITING_ON_CLI = 'waiting-on-cli';

// reason -> the filter it names and the sentence tail. `filter` is null for the
// empty-queue answer.
const NO_WORK_REASONS = {
  // no_matching_work is NOT "the queue is empty": the hive sends it both for an
  // empty queue and for a queue whose every item was dropped for this contributor
  // (#19052 asks the server to tell them apart). Only an explicit queue_empty
  // may say the queue is empty.
  [NO_MATCHING_WORK_REASON]: { filter: null, noMatch: true },
  [QUEUE_EMPTY_REASON]: { filter: null },
  capability_mismatch: { filter: 'capability', why: 'but none of it fits what this relay declares it can do' },
  no_selected_work: { filter: 'repo', why: 'but none of it is in the repositories you selected' },
  tier_disabled: { filter: 'level', why: 'but your contributor level is switched off on this hive' },
  hourly_limit: { filter: 'quota', why: 'but you have reached this hive\'s hourly task limit for your level' },
  daily_limit: { filter: 'quota', why: 'but you have reached this hive\'s daily task limit for your level' },
  concurrency_limit: { filter: 'quota', why: 'but you are already at this hive\'s concurrent task limit for your level' },
};

// noWorkRetryDelayMs: 30s, 60s, 120s, 240s, then 300s while the answer stays
// the same. With several hives the poll rotates on each answer, so the caller
// keeps the base delay to not slow the others down.
function noWorkRetryDelayMs(streak) {
  return Math.min(NO_WORK_BACKOFF_MAX_MS, TASK_UNAVAILABLE_RETRY_MS * Math.pow(NO_WORK_BACKOFF_FACTOR, Math.max(0, streak - 1)));
}

function formatRetryInterval(ms) {
  const seconds = Math.round(ms / MS_PER_SECOND);
  if (seconds < SECONDS_PER_MINUTE) return `${seconds} seconds`;
  const minutes = Math.round(seconds / SECONDS_PER_MINUTE);
  return minutes === 1 ? '1 minute' : `${minutes} minutes`;
}

// hiveShortName is the short, public name of a hive for contributor-facing
// lines: the first label of its hostname, minus the hosted- prefix and the
// 4-character instance suffix a hosted hive carries
// (hosted-<name>-ab12.example.org becomes <name>). Anything else keeps its
// full host, so a self-hosted hive is still recognisable.
const HOSTED_HIVE_PREFIX_RE = /^hosted-/;
const HOSTED_HIVE_SUFFIX_RE = /-[a-z0-9]{4}$/;
function hiveShortName(hub) {
  // The name the hive states on auth_ok wins; the hostname is minted once at
  // claim time and never follows a rename.
  const stated = hiveDisplayName(hub);
  if (stated) return stated;
  let host = '';
  try { host = new URL(hub.sourceURL || hub.url).host; } catch (_) { return 'this hive'; }
  if (!host) return 'this hive';
  const label = host.split('.')[0];
  if (!HOSTED_HIVE_PREFIX_RE.test(label)) return host;
  const short = label.replace(HOSTED_HIVE_PREFIX_RE, '').replace(HOSTED_HIVE_SUFFIX_RE, '');
  return short || host;
}

// describeNoWork returns the state and the sentence for a no-work reason, or
// null when the reason is not one this table knows (the caller then prints the
// raw reason as before). `first` selects the full sentence over the short
// "still" line.
function describeNoWork(reason, target, delayMs, first) {
  const entry = NO_WORK_REASONS[reason];
  if (!entry) return null;
  const every = formatRetryInterval(delayMs);
  if (entry.noMatch) {
    return {
      state: QUEUE_STATE_NO_MATCH,
      line: first
        ? `No work was assigned to you on ${target} right now. The hive may have nothing queued, or nothing that matches your setup (CLI, trust tier, repo, quota). Your ClankeR relay stays connected and checks again in ${every}.`
        : `Still no work assigned to you on ${target}; checking again in ${every}.`,
    };
  }
  if (!entry.filter) {
    return {
      state: QUEUE_STATE_EMPTY,
      line: first
        ? `The queue for ${target} is empty. There is nothing for you to work on right now. Your ClankeR relay stays connected and checks again in ${every}; work arrives when the owner queues issues for contributors.`
        : `The queue for ${target} is still empty; checking again in ${every}.`,
    };
  }
  return {
    state: `${QUEUE_STATE_FILTERED}:${entry.filter}`,
    line: first
      ? `Work is queued on ${target}, ${entry.why} (filter: ${entry.filter}). Your ClankeR relay stays connected and checks again in ${every}.`
      : `Still nothing open to you on ${target} (filter: ${entry.filter}); checking again in ${every}.`,
  };
}

// The hive publishes how much work it holds on GET /api/contribute/status
// (actionable_items, the offerable total). With that count the relay can say
// what no_matching_work cannot: whether anything was queued at all. Counts older
// than this are not trusted.
const HUB_COUNTS_MAX_AGE_MS = 10 * 60 * 1000;

function hubActionableItems(hub, now = Date.now()) {
  if (!hub || !Number.isFinite(hub.lastActionableItems)) return null;
  if (!hub.lastStatusAt || now - hub.lastStatusAt > HUB_COUNTS_MAX_AGE_MS) return null;
  return hub.lastActionableItems;
}

// describeHubCounts is the follow-up line once the count is known, or null when
// it is not (or the hive has not answered no-match, where it adds nothing).
function describeHubCounts(hub, now = Date.now()) {
  if (hub.noWorkState !== QUEUE_STATE_NO_MATCH) return null;
  const items = hubActionableItems(hub, now);
  if (items === null) return null;
  const target = hiveShortName(hub);
  if (items === 0) return `${target} reports 0 actionable items, so nothing is queued there right now.`;
  return `${target} has ${items} actionable item${items === 1 ? '' : 's'}, but none was assigned to you: they may be claimed by a PR, cooling down, or not match your CLI, trust tier, repo or quota. If this lasts, ask the hive owner.`;
}

// What each filter the hive names in task_unavailable.filtered means, in plain
// words (hivecommons/hive#23616; the names are the hub's filter* constants,
// #19052). A filter this table does not know is printed by its name.
const FILTERED_WORDS = {
  in_flight: 'claimed by another worker',
  claimed_by_pr: 'claimed by an open PR or another holder',
  cooldown: 'cooling down after recent work',
  failure_cooldown: 'cooling down after a failed attempt',
  reclaim_cooldown: 'in your reclaim cooldown',
  no_work_verdict: 'recently judged to need no work',
  operator_hold: 'held by the hive owner',
  live_gate: 'refused by the live assignment check',
  stack_hold: 'waiting for a related PR to merge',
  ci_pressure: 'paused while CI is busy',
  disabled_repo: 'in a repository switched off on this hive',
  excluded: 'trackers or owner-only issues',
  role_mismatch: 'meant for a different role',
  denied_by_filter: 'refused by the hive\'s contribute filters',
  assigned_to_others: 'assigned to someone else',
  unsupported_forge: 'on a forge this relay does not support',
  missing_forgejo_credential: 'on Forgejo, with no Forgejo credential for you',
  forgejo_capability_required: 'on Forgejo, which this relay does not declare',
  forgejo_tier_ineligible: 'on Forgejo, closed to your trust tier',
  forgejo_external_execution_unsupported: 'on Forgejo, which cannot run external tasks',
};
const FILTERED_KEY_RE = /^[a-z0-9_]{1,64}$/;
const FILTERED_MAX_KEYS = 32;

// normalizeFilteredCounts keeps the well-formed entries of the hub's filtered
// map (a name and a positive count), or returns null when none is left.
function normalizeFilteredCounts(raw) {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null;
  const out = {};
  let kept = 0;
  for (const [key, count] of Object.entries(raw)) {
    if (kept >= FILTERED_MAX_KEYS) break;
    if (!FILTERED_KEY_RE.test(key) || !Number.isSafeInteger(count) || count <= 0) continue;
    out[key] = count;
    kept++;
  }
  return kept ? out : null;
}

// describeFilteredCounts says how many listed items the hive did not offer and
// why, largest count first, or null when the hive named no filter.
function describeFilteredCounts(raw) {
  const filtered = normalizeFilteredCounts(raw);
  if (!filtered) return null;
  const entries = Object.entries(filtered).sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0]));
  const total = entries.reduce((sum, [, count]) => sum + count, 0);
  const parts = entries.map(([key, count]) => `${count} ${FILTERED_WORDS[key] || key}`);
  return `${total} listed item${total === 1 ? ' was' : 's were'} not offered to you: ${parts.join(', ')}.`;
}

// announceHubCounts prints the count line once per no-match episode, when the
// status fetch lands.
function announceHubCounts(hub) {
  const line = describeHubCounts(hub);
  if (line && !hub.noWorkCountsSaid) {
    hub.noWorkCountsSaid = true;
    console.log(line);
  }
  writeRelayStatus();
  maybeAnnounceAllEmpty();
}

// noWorkLogLine decides what to print for this answer, keeping per-hive state:
// the full sentence on a state change, a short line at a slow cadence after.
// Returns { state, line } where line is null when this answer should be quiet.
function noWorkLogLine(hub, reason, delayMs, now = Date.now()) {
  const target = hiveShortName(hub);
  const probe = describeNoWork(reason, target, delayMs, true);
  if (!probe) return null;
  const changed = hub.noWorkState !== probe.state;
  if (changed) {
    hub.noWorkState = probe.state;
    hub.noWorkLoggedAt = now;
    hub.noWorkCountsSaid = false;
    if (probe.state === QUEUE_STATE_NO_MATCH) refreshHubStatus(hub, { force: true, onDone: announceHubCounts });
    return probe;
  }
  if (now - (hub.noWorkLoggedAt || 0) >= NO_WORK_STILL_LOG_INTERVAL_MS) {
    hub.noWorkLoggedAt = now;
    return describeNoWork(reason, target, delayMs, false);
  }
  return { state: probe.state, line: null };
}

// The queue state shown on the status file and the tmux status line.
let lastQueueState = null;

function relayQueueState() {
  if (currentTask) return QUEUE_STATE_WORKING;
  if (CONTRIBUTOR_MODE !== MODE_HEADLESS && !cliReady) return QUEUE_STATE_WAITING_ON_CLI;
  return lastQueueState;
}

// hubQueueState is one hive's own state: working (this hive leased the current
// task), the state its last no-work answer left, or null when it has not said.
function hubQueueState(hub) {
  if (currentTask && currentTask._hub === hub) return QUEUE_STATE_WORKING;
  return hub.noWorkState || null;
}

function hubReportsZeroItems(hub) {
  return hub.noWorkState === QUEUE_STATE_NO_MATCH && hubActionableItems(hub) === 0;
}

// queueRowLabel is the compact word for one hive in the status row.
function queueRowLabel(hub) {
  const state = hubQueueState(hub);
  if (state === QUEUE_STATE_WORKING) {
    return currentTask && Number.isSafeInteger(currentTask.number) ? `working #${currentTask.number}` : 'working';
  }
  if (state === QUEUE_STATE_EMPTY || hubReportsZeroItems(hub)) return 'empty';
  if (state === QUEUE_STATE_NO_MATCH) return 'idle: no match';
  if (state && state.startsWith(QUEUE_STATE_FILTERED)) return `filtered (${state.split(':')[1]})`;
  return 'asking';
}

// queueStatusRow is one compact row, one entry per hive, for the tmux status
// line: "kubestellar-hive: empty | projectbluefin: working #123".
function queueStatusRow() {
  if (CONTRIBUTOR_MODE !== MODE_HEADLESS && !cliReady) return 'ClankeR: waiting on the CLI';
  const active = hubs.filter(hub => !hub.disabled);
  if (active.length === 0) return 'ClankeR: no hives enabled';
  return active.map(hub => `${hiveShortName(hub)}: ${queueRowLabel(hub)}`).join(' | ');
}

let lastQueueStatusRow = null;

// publishQueueRow puts the row on the tmux status line when it changed. Best
// effort: it is what someone sees the moment they attach to the pane. Called
// from writeRelayStatus, which already runs on every task and queue transition.
function publishQueueRow() {
  if (CONTRIBUTOR_MODE === MODE_HEADLESS) return;
  const row = queueStatusRow();
  if (row === lastQueueStatusRow) return;
  lastQueueStatusRow = row;
  try {
    execSync(`tmux set-option -t ${TMUX_SESSION} status-right-length 200`, { timeout: TMUX_COMMAND_TIMEOUT_MS, stdio: 'ignore' });
    execSync(`tmux set-option -t ${TMUX_SESSION} status-right ${shellQuote(row)}`, { timeout: TMUX_COMMAND_TIMEOUT_MS, stdio: 'ignore' });
  } catch (_) {}
}

function setQueueState(state) {
  lastQueueState = state;
  writeRelayStatus();
}

// allQueuesEmptySummary is the one line for "every enabled hive said empty".
// It is announced once per such episode, and only with more than one hive (a
// single hive already got its own sentence).
let allEmptyAnnounced = null;
function maybeAnnounceAllEmpty() {
  const active = hubs.filter(hub => !hub.disabled);
  if (active.length < 2) { allEmptyAnnounced = null; return; }
  const empty = hub => hub.noWorkState === QUEUE_STATE_EMPTY || hubReportsZeroItems(hub);
  const idle = hub => empty(hub) || hub.noWorkState === QUEUE_STATE_NO_MATCH;
  let summary = null;
  if (active.every(empty)) summary = `All ${active.length} queues are empty, nothing to do right now.`;
  else if (active.every(idle)) summary = `No work was assigned to you on any of the ${active.length} hives right now; checking again soon.`;
  if (!summary) { allEmptyAnnounced = null; return; }
  if (allEmptyAnnounced === summary) return;
  allEmptyAnnounced = summary;
  console.log(summary);
}

// ── Contributor quota guard (hivecommons/hive#6833) ────────────────────────
//
// This is the local, pre-acceptance safety guard for subscription headroom. It
// intentionally evaluates normalized limit windows (`kind`, `pct_remaining`,
// `resets_at`, optional `scope`) matching RFC #5698's provider-headroom model
// instead of baking provider-specific quota facts into the relay admission path.
const QUOTA_GUARD_MODE = (process.env.HIVE_CONTRIBUTOR_QUOTA_GUARD || 'ask').trim().toLowerCase();
// What the guard does when there is no usable route to a quota reading
// (`unprovisioned`): hold by default (hivecommons/hive#24538). `admit` is the
// contributor's explicit opt-out and runs work without quota protection.
const QUOTA_UNPROVISIONED_ADMIT_VALUE = 'admit';
const QUOTA_UNMEASURABLE_REASON = 'quota_unmeasurable';
const RELAY_BUDGET = relayBudget.parseBudget(process.env);
const LOCAL_MODEL_ENDPOINT = (process.env.HIVE_LOCAL_MODEL_ENDPOINT || '').trim();
const QUOTA_UNPROVISIONED_ADMIT = (process.env.HIVE_CONTRIBUTOR_QUOTA_UNPROVISIONED || '').trim().toLowerCase() === QUOTA_UNPROVISIONED_ADMIT_VALUE;
const QUOTA_GUARD_DEFAULT_RESERVE = parseQuotaPctEnv('HIVE_CONTRIBUTOR_QUOTA_MIN_REMAINING_PCT', 20);
const QUOTA_GUARD_SHORT_RESERVE = parseOptionalQuotaPctEnv('HIVE_CONTRIBUTOR_QUOTA_SHORT_MIN_REMAINING_PCT');
const QUOTA_GUARD_WEEKLY_RESERVE = parseOptionalQuotaPctEnv('HIVE_CONTRIBUTOR_QUOTA_WEEKLY_MIN_REMAINING_PCT');
// Contributor-local opt-in (hivecommons/hive#10597): below the weekly reserve
// but above 0%, admit while a fresh reading shows a provider reset credit.
// Read only from the local env; hub prompts and assignments cannot enable it.
const QUOTA_AUTO_USE_BANKED_RESET = parseQuotaBoolEnv('HIVE_CODEX_AUTO_USE_BANKED_RESET');
// Per-hive reserves (hivecommons/hive#24846 H10): a JSON object of hive host or
// public URL to a percentage, raising the reserve for tasks from that hive. It
// can only raise the window reserve, never lower it, so one hive cannot spend
// into the margin another hive's contributor configured.
const QUOTA_HIVE_RESERVES = parseHiveReservesEnv('HIVE_CONTRIBUTOR_QUOTA_HIVE_RESERVES');
// How many relays may hold a reservation on one shared pool at once. 1 is the
// historical rule: any peer reservation holds. Higher values let tasks run
// concurrently while the reading stays above the reserve.
const QUOTA_POOL_MAX_CONCURRENT = parsePoolMaxConcurrentEnv('HIVE_QUOTA_POOL_MAX_CONCURRENT');
const QUOTA_GUARD_TIER_RESERVES = {
  simple: parseOptionalQuotaPctEnv('HIVE_CONTRIBUTOR_QUOTA_SIMPLE_MIN_REMAINING_PCT'),
  medium: parseOptionalQuotaPctEnv('HIVE_CONTRIBUTOR_QUOTA_MEDIUM_MIN_REMAINING_PCT'),
  complex: parseOptionalQuotaPctEnv('HIVE_CONTRIBUTOR_QUOTA_COMPLEX_MIN_REMAINING_PCT'),
  unknown: parseOptionalQuotaPctEnv('HIVE_CONTRIBUTOR_QUOTA_UNKNOWN_MIN_REMAINING_PCT'),
};
if (!['ask', 'pause', 'off'].includes(QUOTA_GUARD_MODE)) {
  console.error(`FATAL: HIVE_CONTRIBUTOR_QUOTA_GUARD must be ask, pause, or off (got ${JSON.stringify(QUOTA_GUARD_MODE)})`);
  process.exit(1);
}
const QUOTA_READING_FILE = (process.env.HIVE_CONTRIBUTOR_QUOTA_READING_FILE || '').trim();
const QUOTA_READING_JSON = (process.env.HIVE_CONTRIBUTOR_QUOTA_READING_JSON || '').trim();
// The Go rotation publisher probes every 5 minutes (rotation.pollInterval). A
// reading older than three missed publish cycles is treated as stale: generous
// enough for transient probe/write delays and short enough to avoid admitting
// indefinitely against frozen quota after the publisher dies.
const QUOTA_READING_PUBLISH_INTERVAL_MS = 5 * 60 * 1000;
const QUOTA_READING_STALE_AFTER_MS = (() => {
  const raw = (process.env.HIVE_CONTRIBUTOR_QUOTA_READING_TTL_MS || '').trim();
  if (raw === '') return 3 * QUOTA_READING_PUBLISH_INTERVAL_MS;
  if (!/^\d+$/.test(raw) || Number(raw) <= 0) {
    console.error(`FATAL: HIVE_CONTRIBUTOR_QUOTA_READING_TTL_MS must be a positive integer of milliseconds (got ${JSON.stringify(raw)})`);
    process.exit(1);
  }
  return Number(raw);
})();
// How often a guarded relay re-reads the quota and re-advertises if it clears
// (kubestellar/hive#6951). Default 60s: the readings this guard consumes move
// on the order of minutes, and a held relay is doing nothing else.
const QUOTA_GUARD_RETRY_MS = (() => {
  const raw = (process.env.HIVE_CONTRIBUTOR_QUOTA_RETRY_MS || '').trim();
  if (raw === '') return 60000;
  if (!/^\d+$/.test(raw) || Number(raw) <= 0) {
    console.error(`FATAL: HIVE_CONTRIBUTOR_QUOTA_RETRY_MS must be a positive integer of milliseconds (got ${JSON.stringify(raw)})`);
    process.exit(1);
  }
  return Number(raw);
})();
let contributorQuotaPaused = false;
// The reason of the decision that last set contributorQuotaPaused, so the hold
// report and the status file can tell an unmeasurable quota from a low one.
let contributorQuotaHoldDecisionReason = '';
let contributorQuotaStayPaused = false;

// ── Cross-process quota-pool store + override channel (hivecommons/hive#6953) ─
//
// #6833 wants guard state keyed by the local quota POOL, not by relay process,
// so two relays on one provider account share one reserve, and it wants scoped
// overrides that reach a DETACHED relay through a reliable command path. Both
// live in one on-disk pool directory (see lib/quota-pool-store.js for why they
// are one mechanism).
//
// SAFE-SUBSET / DEVIATION (documented on #6953): the pool store is OPT-IN,
// active only when HIVE_CONTRIBUTOR_QUOTA_POOL_DIR is set. Nothing derives the
// provider account identity yet (that prober is descoped to the adapter
// sibling), so keying every default install by a guessed pool identity — or
// serializing two relays that may not even share an account — would change
// default behaviour with no reading to justify it, the same reason #6951's
// "unknown ⇒ hold" was scoped to a distinct `unprovisioned` admit. When the
// dir is unset the guard behaves exactly as before: purely in-process.
const QUOTA_POOL_DIR = (process.env.HIVE_CONTRIBUTOR_QUOTA_POOL_DIR || '').trim();
// The account component of the pool identity. It is HASHED into an opaque key
// and never logged raw (#6833 privacy). Unset keys the pool off the backend
// alone — same-backend relays on one host share, which can only UNDER-, never
// over-subscribe the true account pool.
const QUOTA_POOL_ACCOUNT = (process.env.HIVE_CONTRIBUTOR_QUOTA_POOL_ACCOUNT || '').trim();
// A stable id for THIS relay session, so a disable-session override targets one
// process and a session opt-out expires when this process exits. Falls back to
// the HIVE_SESSION label, then the pid — never an account identifier.
const QUOTA_SESSION_ID = (process.env.HIVE_CONTRIBUTOR_QUOTA_SESSION_ID || '').trim()
  || (process.env.HIVE_SESSION || '').trim()
  || `pid-${process.pid}`;
// Per-process reservation identity. A reservation is this relay's claim on the
// shared pool while it runs a task; peers must account for it before admitting.
const QUOTA_RELAY_ID = `${QUOTA_SESSION_ID}-${process.pid}-${Math.random().toString(36).slice(2, 8)}`;
// A reservation is a lease, not a lock: if a relay crashes mid-task its file is
// swept once this TTL lapses so a dead peer cannot wedge the pool forever. It
// is refreshed on every progress tick, so a long, healthy task keeps its claim.
const QUOTA_RESERVATION_TTL_MS = RELAY_TEST_TIMING ? 200 : 15 * 60 * 1000;

const quotaPool = QUOTA_POOL_DIR
  ? { dir: QUOTA_POOL_DIR, poolKey: quotaPoolStore.derivePoolKey({ backend: BACKEND, account: QUOTA_POOL_ACCOUNT }) }
  : null;

function quotaPoolActive() { return quotaPool !== null; }

// The subscription backends the guard has an adapter for (kubestellar/hive#6967
// / #6833). On these, the Go rotation probers publish a normalized reading into
// the pool directory, so "no reading yet" is a transient startup/torn state to
// HOLD on, not the permanent `unprovisioned` admit an unsupported backend gets.
// `gemini` fronts google and `copilot` fronts github in the default rotation set.
const QUOTA_GUARD_SUPPORTED_BACKENDS = new Set(['claude', 'codex', 'agy', 'gemini', 'kiro', 'copilot']);
// The standalone publisher only writes Copilot readings with a positive
// monthly allowance. Otherwise retain the unprovisioned budget/admit path.
const copilotAllowance = (process.env.HIVE_CONTRIBUTOR_COPILOT_MONTHLY_ALLOWANCE || '').trim();
const quotaBackendSupported = QUOTA_GUARD_SUPPORTED_BACKENDS.has(BACKEND)
  && (BACKEND !== 'copilot' || (/^\+?\d+$/.test(copilotAllowance) && Number(copilotAllowance) > 0
    && BigInt(copilotAllowance) <= 9223372036854775807n));

// The pool-keyed reading file the Go publisher writes and this relay reads when
// no reading env var is set. Same directory and key as the #6953 store, its own
// `.reading.json` suffix. Matches rotation.ContributorReadingPath in Go.
function quotaPublishedReadingFile() {
  return quotaPool ? path.join(quotaPool.dir, `${quotaPool.poolKey}.reading.json`) : '';
}

// defaultContributorPoolDir derives the per-install pool directory used when the
// operator has NOT set HIVE_CONTRIBUTOR_QUOTA_POOL_DIR (kubestellar/hive#6987).
// It makes publishing default-on for supported backends (#6967 criterion 1): a
// default install reads the reading the Go publisher writes here with no hand-set
// env var. The path MUST equal rotation.DefaultContributorPoolDir() in Go, or
// the relay reads where the publisher never wrote — the same parity #6983 pinned
// for the pool key. Both honour XDG_CONFIG_HOME first (Go's os.UserConfigDir
// ignores it on darwin), then the platform user config dir, matching the
// hivectl session-cache precedent in src/pkg/hivectl/session.go. An
// unresolvable base returns '' so the relay stays on its unprovisioned/admit
// default rather than holding with no route.
function defaultContributorPoolDir() {
  let base = (process.env.XDG_CONFIG_HOME || '').trim();
  if (!base) {
    const home = (process.env.HOME || require('os').homedir() || '').trim();
    if (process.platform === 'win32') {
      base = (process.env.AppData || '').trim();
    } else if (process.platform === 'darwin') {
      base = home ? path.join(home, 'Library', 'Application Support') : '';
    } else {
      base = home ? path.join(home, '.config') : '';
    }
  }
  if (!base) return '';
  return path.join(base, 'hive', 'contributor-quota');
}

// The default-derived pool directory, captured once at load so it is stable for
// the life of the relay (process.env is read at module load, mirroring
// QUOTA_POOL_DIR). Empty when no base directory can be resolved.
const QUOTA_DEFAULT_POOL_DIR = defaultContributorPoolDir();

// The published reading file inside the DEFAULT (non-env) pool directory, for a
// supported backend when no explicit HIVE_CONTRIBUTOR_QUOTA_POOL_DIR is set.
// Same pool key as the explicit store, so the publisher and relay agree on the
// path.
function quotaDefaultPublishedReadingFile() {
  return QUOTA_DEFAULT_POOL_DIR
    ? path.join(QUOTA_DEFAULT_POOL_DIR, `${quotaPoolStore.derivePoolKey({ backend: BACKEND, account: QUOTA_POOL_ACCOUNT })}.reading.json`)
    : '';
}

// The publisher PRESENCE marker inside the DEFAULT pool directory
// (kubestellar/hive#6987, condition (b) in src/docs/contributor-relay.md). The
// Go publisher writes `<poolKey>.publisher.json` when its probe loop starts and
// refreshes it with every reading it publishes, so a FRESH marker is a positive
// declaration that a publisher on this host feeds this pool. That is the
// distinguisher the flip was gated on: with it, "reading missing but publisher
// expected" can HOLD while "nothing will ever write here" (relay-only host,
// dead publisher, uninstalled CLI — the publisher removes the marker on
// not_installed) keeps the non-stranding unprovisioned admit. Matches
// rotation.ContributorPublisherMarkerPath in Go.
function quotaDefaultPublisherMarkerFile() {
  return QUOTA_DEFAULT_POOL_DIR
    ? path.join(QUOTA_DEFAULT_POOL_DIR, `${quotaPoolStore.derivePoolKey({ backend: BACKEND, account: QUOTA_POOL_ACCOUNT })}.publisher.json`)
    : '';
}

// Freshness is judged on the marker file's MTIME, never its contents: the
// publisher rewrites it atomically each publish cycle, and an unparsable or
// torn marker therefore cannot strand a host — a file nothing refreshes simply
// goes stale and the guard falls back to the unprovisioned admit. Reuses the
// reading TTL: both are "how long without a publisher write before we stop
// believing one is alive".
function quotaPublisherMarkerFresh(markerFile, nowMs = Date.now()) {
  if (!markerFile) return false;
  try {
    const st = fs.statSync(markerFile);
    return nowMs - st.mtimeMs <= QUOTA_READING_STALE_AFTER_MS;
  } catch (e) {
    return false;
  }
}


// The reset epoch of a normalized window, however the adapter spells it. This
// is what makes an until-reset override expire MECHANICALLY: the override pins
// the epoch it was created against, and the moment the window reports a
// different reset (quotaResetEpochsMatch) the override no longer matches and is
// inert.
function quotaWindowResetEpoch(window) {
  const raw = window && (window.reset_epoch ?? window.resets_at ?? window.reset_at);
  const n = Number(raw);
  return Number.isFinite(n) ? n : null;
}

// How far apart two reset epochs (milliseconds, the published reading's unit)
// may be and still name the SAME reset. Providers restate a window's reset time
// with jitter between readings: a continue-until-reset pinned to weekly_all at
// 07:00:00.373Z met a reading five minutes later saying 06:59:59.634Z, and the
// old exact match dropped the override for 14 minutes until someone used
// continue-once. A real roll moves the epoch by at least the window's length,
// and the shortest window any adapter publishes is an hour (agy `session`;
// Claude and Codex are 5 h and 7 d, agy also has 5 h / daily / weekly, Kiro is
// monthly). The published reading carries no window length, so the tolerance
// is fixed rather than relative: five minutes is hundreds of times the jitter
// seen and a twelfth of the shortest window, so a real roll still expires the
// override.
const QUOTA_RESET_EPOCH_TOLERANCE_MS = 5 * 60 * 1000;

function quotaResetEpochsMatch(pinned, current) {
  const a = Number(pinned);
  if (current === null || current === undefined || !Number.isFinite(a)) return false;
  return Math.abs(a - current) <= QUOTA_RESET_EPOCH_TOLERANCE_MS;
}

// A continue-* override is consent to spend BELOW the configured reserve. It is
// deliberately NOT honoured for unknown/stale/unprovisioned readings: those are
// "we cannot see the quota", and consenting to fly blind is the fail-open this
// guard exists to prevent. So overrides only ever convert a `guarded` (reserve)
// hold into an admit, and only when the override genuinely still applies.
function quotaOverrideApplies(override, guardWindow, reading) {
  if (!override) return false;
  switch (override.directive) {
    case 'disable_session':
      // Session opt-out: expires when this process exits (a new process gets a
      // new QUOTA_SESSION_ID, so a stale file never authorizes a later run).
      return override.session_id === QUOTA_SESSION_ID;
    case 'continue_once':
      // Expires after one admitted assignment; consumption happens at the
      // task-admission site, not here (evaluate also runs for `ready`).
      return true;
    case 'continue_until_reset': {
      // Bound to the EXACT guarded window and the reset it was created
      // against. A different window, or the same window after its reset
      // rolls, no longer matches; a few seconds of reset-time jitter between
      // readings is the same reset (QUOTA_RESET_EPOCH_TOLERANCE_MS).
      if (!guardWindow) return false;
      const id = guardWindow.id || guardWindow.kind;
      if (override.window_id !== id) return false;
      return quotaResetEpochsMatch(override.reset_epoch, quotaWindowResetEpoch(guardWindow));
    }
    default:
      return false;
  }
}

// A pause-until-reset override forces a hold even when a reading has cleared,
// until the window it names resets — an explicit pause outranking an automatic
// resume (#6833). Absent that window from the reading (or a rolled epoch) it has
// expired and no longer holds. Reset-time jitter is tolerated exactly as for
// continue-until-reset (quotaResetEpochsMatch).
function quotaPauseOverrideActive(override, reading) {
  if (!override || override.directive !== 'pause_until_reset') return false;
  const windows = (reading && reading.limits) || [];
  for (const w of windows) {
    const id = w.id || w.kind;
    if (override.window_id !== id) continue;
    if (quotaResetEpochsMatch(override.reset_epoch, quotaWindowResetEpoch(w))) return true;
  }
  return false;
}

function readQuotaOverride() {
  return quotaPoolActive() ? quotaPoolStore.readOverride(quotaPool) : null;
}

// consumeQuotaOverrideOnce clears a continue-once override the instant the one
// assignment it authorized is admitted, so it can never silently become a
// standing authorization to keep spending.
function consumeQuotaOverrideOnce() {
  if (!quotaPoolActive()) return;
  const ov = quotaPoolStore.readOverride(quotaPool);
  if (ov && ov.directive === 'continue_once') quotaPoolStore.clearOverride(quotaPool);
}

// Claim this relay's share of the shared pool while a task is in flight.
function reserveQuotaPool() {
  if (!quotaPoolActive()) return;
  try { quotaPoolStore.writeReservation(quotaPool, QUOTA_RELAY_ID, Date.now() + QUOTA_RESERVATION_TTL_MS); } catch (_) {}
}

function refreshQuotaPoolReservation() {
  if (!quotaPoolActive() || !currentTask) return;
  reserveQuotaPool();
}

function releaseQuotaPoolReservation() {
  if (!quotaPoolActive()) return;
  try { quotaPoolStore.releaseReservation(quotaPool, QUOTA_RELAY_ID); } catch (_) {}
}

function quotaPoolHasPeerReservation() {
  if (!quotaPoolActive()) return false;
  return quotaPoolStore.activePeerReservations(quotaPool, QUOTA_RELAY_ID).length >= QUOTA_POOL_MAX_CONCURRENT;
}


function parseQuotaPctEnv(name, fallback) {
  const raw = process.env[name];
  if (raw === undefined || String(raw).trim() === '') return fallback;
  if (!/^\d+$/.test(String(raw).trim())) {
    console.error(`FATAL: ${name} must be a percentage from 0 to 100 (got ${JSON.stringify(raw)})`);
    process.exit(1);
  }
  const n = Number(String(raw).trim());
  if (n < 0 || n > 100) {
    console.error(`FATAL: ${name} must be a percentage from 0 to 100 (got ${JSON.stringify(raw)})`);
    process.exit(1);
  }
  return n;
}

function parseHiveReservesEnv(name) {
  const raw = (process.env[name] || '').trim();
  if (raw === '') return {};
  let parsed;
  try { parsed = JSON.parse(raw); } catch (_) { parsed = null; }
  const ok = parsed && typeof parsed === 'object' && !Array.isArray(parsed)
    && Object.values(parsed).every((v) => Number.isInteger(v) && v >= 0 && v <= 100);
  if (!ok) {
    console.error(`FATAL: ${name} must be a JSON object of hive host or URL to a percentage from 0 to 100`);
    process.exit(1);
  }
  const out = {};
  for (const [k, v] of Object.entries(parsed)) out[k.trim().toLowerCase().replace(/\/+$/, '')] = v;
  return out;
}

function parsePoolMaxConcurrentEnv(name) {
  const raw = (process.env[name] || '').trim();
  if (raw === '') return 1;
  if (!/^[1-9]\d{0,2}$/.test(raw)) {
    console.error(`FATAL: ${name} must be a positive whole number (got ${JSON.stringify(process.env[name])})`);
    process.exit(1);
  }
  return Number(raw);
}

// hiveQuotaReserve is the extra reserve configured for the hive a task came
// from, or null. A hive matches by host or by its public URL.
function hiveQuotaReserve(hub) {
  if (!hub || Object.keys(QUOTA_HIVE_RESERVES).length === 0) return null;
  const raw = hub.sourceURL || hub.url;
  if (!raw) return null;
  const keys = [];
  try { keys.push(new URL(raw).host.toLowerCase()); } catch (_) {}
  try { keys.push(hubPublicURL(raw).toLowerCase().replace(/\/+$/, '')); } catch (_) {}
  for (const k of keys) if (Object.prototype.hasOwnProperty.call(QUOTA_HIVE_RESERVES, k)) return QUOTA_HIVE_RESERVES[k];
  return null;
}

function parseQuotaBoolEnv(name) {
  const raw = process.env[name];
  if (raw === undefined || String(raw).trim() === '') return false;
  const v = String(raw).trim().toLowerCase();
  if (['1', 'true', 'yes', 'on'].includes(v)) return true;
  if (['0', 'false', 'no', 'off'].includes(v)) return false;
  console.error(`FATAL: ${name} must be true or false (got ${JSON.stringify(raw)})`);
  process.exit(1);
}

function parseOptionalQuotaPctEnv(name) {
  return process.env[name] === undefined || String(process.env[name]).trim() === ''
    ? null
    : parseQuotaPctEnv(name, 0);
}

function normalizeTaskComplexity(task) {
  const raw = ((task && (task.complexity || task.task_complexity || task.complexity_tier)) || '').toString().trim().toLowerCase();
  if (['simple', 'medium', 'complex'].includes(raw)) return raw;
  const labels = Array.isArray(task && task.labels) ? task.labels.map(l => String(l).toLowerCase()) : [];
  for (const l of labels) {
    if (l === 'complexity/simple' || l === 'simple') return 'simple';
    if (l === 'complexity/medium' || l === 'medium') return 'medium';
    if (l === 'complexity/complex' || l === 'complex') return 'complex';
  }
  return 'unknown';
}

// The window kinds this build has been taught. This list decides which reserve
// override applies and what the hold is CALLED — never whether a window counts.
// Gating on it is exactly the fail-open #6951 removed, so it must stay out of
// the admit/refuse decision (kubestellar/hive#6951).
const QUOTA_SHORT_WINDOW_KINDS = ['session', 'short', 'five_hour'];
const QUOTA_WEEKLY_WINDOW_KINDS = ['weekly', 'weekly_scoped'];

function quotaWindowKindIsKnown(kind) {
  return QUOTA_SHORT_WINDOW_KINDS.includes(kind) || QUOTA_WEEKLY_WINDOW_KINDS.includes(kind);
}

const RELAY_QUOTA_STATUS_CACHE_MS = 5000;
let relayQuotaStatusCache = null;
function quotaWindowReserve(kind) {
  if (QUOTA_SHORT_WINDOW_KINDS.includes(kind) && QUOTA_GUARD_SHORT_RESERVE !== null) return QUOTA_GUARD_SHORT_RESERVE;
  if (QUOTA_WEEKLY_WINDOW_KINDS.includes(kind) && QUOTA_GUARD_WEEKLY_RESERVE !== null) return QUOTA_GUARD_WEEKLY_RESERVE;
  return QUOTA_GUARD_DEFAULT_RESERVE;
}

function quotaRequiredReserve(window, complexity) {
  const windowReserve = quotaWindowReserve((window && window.kind) || '');
  const tierReserve = QUOTA_GUARD_TIER_RESERVES[complexity] === null
    ? QUOTA_GUARD_DEFAULT_RESERVE
    : QUOTA_GUARD_TIER_RESERVES[complexity];
  return Math.max(windowReserve, tierReserve);
}


function contributorReadingCapturedAtMs(reading) {
  if (!reading || !Object.prototype.hasOwnProperty.call(reading, 'captured_at')) return null;
  const raw = reading.captured_at;
  if (typeof raw !== 'string' || raw.trim() === '') return null;
  const ms = Date.parse(raw);
  return Number.isFinite(ms) ? ms : null;
}

function contributorQuotaReadingWithFreshness(reading, nowMs = Date.now()) {
  const capturedAtMs = contributorReadingCapturedAtMs(reading);
  if (capturedAtMs === null) return reading;
  if (nowMs - capturedAtMs > QUOTA_READING_STALE_AFTER_MS) {
    return { ...reading, state: 'stale' };
  }
  return reading;
}

// readContributorQuotaReading never throws (kubestellar/hive#6951).
//
// This is called from inside the `task_assign` handler and from sendTo(), both
// of which run under hub.ws.on('message'), which has no try/catch — and the
// relay installs no `uncaughtException` handler. A half-written reading file
// therefore used to raise SyntaxError straight out of the message handler and
// terminate the relay. #6833 requires readings be stored atomically, but the
// writer is a separate concern on a separate issue, and a reader that assumes
// the writer got it right is one partial flush away from killing the process.
//
// An unreadable reading is `unknown`, which the guard holds on: refusing to
// start work because we cannot see the quota is the safe direction.
function readContributorQuotaReading() {
  if (QUOTA_GUARD_MODE === 'off') return { state: 'available', limits: [] };
  const parse = (label, fn) => {
    try {
      const reading = fn();
      if (!reading || typeof reading !== 'object' || Array.isArray(reading)) {
        throw new Error('reading is not a JSON object');
      }
      return contributorQuotaReadingWithFreshness(reading);
    } catch (e) {
      console.warn(`Contributor quota reading (${label}) could not be read: ${e.message}. Treating quota as unknown.`);
      return { state: 'unknown', limits: [] };
    }
  };
  if (QUOTA_READING_JSON) {
    return parse('HIVE_CONTRIBUTOR_QUOTA_READING_JSON', () => JSON.parse(QUOTA_READING_JSON));
  }
  if (QUOTA_READING_FILE) {
    return parse('HIVE_CONTRIBUTOR_QUOTA_READING_FILE', () => JSON.parse(fs.readFileSync(QUOTA_READING_FILE, 'utf8')));
  }
  // With no reading env var set, a supported subscription backend reads the
  // reading the Go rotation publisher writes (kubestellar/hive#6967). The pool
  // directory is EXPLICIT when HIVE_CONTRIBUTOR_QUOTA_POOL_DIR is set, otherwise
  // per-install DERIVED so publishing is default-on (kubestellar/hive#6987).
  //
  // The two dirs differ in one deliberate way. An EXPLICIT pool dir is the
  // operator declaring "a publisher feeds this pool", so "no reading yet" (or a
  // torn file) is a transient `unknown` that HOLDS while the publisher catches
  // up — the opt-in flip #6967 shipped. The DERIVED default dir gets the same
  // hold only on POSITIVE evidence of a publisher: a fresh `.publisher.json`
  // presence marker (condition (b), kubestellar/hive#6987). A missing reading
  // with NO fresh marker means "no reading route on this host" — a relay-only
  // host, a dead publisher, or an uninstalled CLI — and must fall through to
  // the `unprovisioned` admit, NOT a hold. This is exactly the fleet-wide stop
  // #6951's ruling guards against: a default install with no route must never
  // hold forever. A default file that DOES exist is read like any other: a torn
  // or state:"unknown" reading still HOLDS (fail-closed), so the publisher
  // writing a failed-probe `unknown` still guards, and only a genuinely absent
  // route admits. The one exception is a `stale` default reading with no fresh
  // marker: no live publisher will ever refresh it, so it is an absent route
  // too (hivecommons/hive#22729).
  if (QUOTA_POOL_DIR) {
    const publishedFile = quotaPublishedReadingFile();
    if (publishedFile && quotaBackendSupported) {
      return parse('published quota reading', () => JSON.parse(fs.readFileSync(publishedFile, 'utf8')));
    }
  } else if (quotaBackendSupported) {
    const defaultFile = quotaDefaultPublishedReadingFile();
    if (defaultFile && fs.existsSync(defaultFile)) {
      const reading = parse('published quota reading', () => JSON.parse(fs.readFileSync(defaultFile, 'utf8')));
      // A reading that aged past the TTL with no fresh marker beside it is a
      // dead publisher's leftover (hivecommons/hive#22729): an earlier
      // container run, say, whose publisher is gone. Nothing on this host will
      // ever refresh it, so holding on `stale` here would strand the relay
      // forever, the #6951 fleet-stop again. Treat it as no reading route. A
      // stale reading with a fresh marker still holds (#7002: the publisher is
      // alive but not landing readings), and the explicit dir is unchanged.
      if (reading.state === 'stale' && !quotaPublisherMarkerFresh(quotaDefaultPublisherMarkerFile())) {
        warnQuotaGuardDeadPublisherReadingOnce(defaultFile);
        return { state: 'unprovisioned', limits: [] };
      }
      return reading;
    }
    // Condition (b) distinguisher (kubestellar/hive#6987): a FRESH publisher
    // marker is a live publisher's positive declaration that it feeds this
    // pool, so a missing reading here is "expected but not written yet" — a
    // transient to HOLD on, exactly like the explicit-dir case above. Without
    // a fresh marker (relay-only host, dead publisher, CLI not installed —
    // the publisher removes the marker on not_installed) nothing will ever
    // write here, and the non-stranding `unprovisioned` admit below stands.
    if (defaultFile && quotaPublisherMarkerFresh(quotaDefaultPublisherMarkerFile())) {
      warnQuotaGuardAwaitingPublisherOnce();
      return { state: 'unknown', limits: [] };
    }
  }
  // "No reading source configured" is NOT the same as "a configured source we
  // cannot read", and #6951 turns on the difference. A configured-but-broken
  // source is `unknown` and holds. An unconfigured one means the guard was
  // never provisioned on this host: nothing populates a reading here (no pool
  // directory, or a backend with no adapter), so holding would stop the relay
  // from ever asking for work again. It stays inert and says so, once.
  return { state: 'unprovisioned', limits: [] };
}

let warnedQuotaGuardUnprovisioned = false;

function warnQuotaGuardUnprovisionedOnce() {
  if (warnedQuotaGuardUnprovisioned) return;
  warnedQuotaGuardUnprovisioned = true;
  if (BACKEND === 'pi') {
    console.warn(`Contributor quota guard: Pi provider ${PI_SELECTION.valid ? PI_SELECTION.provider : '(unselected)'} ` +
      'has no Pi-compatible quota reader. Quota protection is unavailable; no unrelated Claude/Codex reading will be used. ' +
      'Set HIVE_CONTRIBUTOR_QUOTA_READING_FILE or HIVE_CONTRIBUTOR_QUOTA_READING_JSON to supply provider readings; ' +
      'see src/docs/contributor-relay.md. Work may consume paid credits.');
    return;
  }
  if (BACKEND === 'copilot') {
    console.warn('Contributor quota guard: the copilot backend has no quota reading configured, ' +
      (QUOTA_UNPROVISIONED_ADMIT
        ? 'and HIVE_CONTRIBUTOR_QUOTA_UNPROVISIONED=admit is set, so tasks run without quota protection and may consume paid premium requests. '
        : 'so work is held (quota_unmeasurable) until you choose one of: ' +
          '(0) HIVE_CONTRIBUTOR_COPILOT_MONTHLY_ALLOWANCE=<n> to turn on the built-in premium-request reading; ' +
          '(1) a capped budget: hivectl hives relay edit <name> --budget-kind pay_per_use --monthly-cap <usd> ' +
          '(or HIVE_CONTRIBUTOR_BUDGET_KIND=pay_per_use and HIVE_CONTRIBUTOR_BUDGET_MONTHLY_CAP_USD=<usd>); ' +
          '(2) HIVE_CONTRIBUTOR_QUOTA_READING_FILE or HIVE_CONTRIBUTOR_QUOTA_READING_JSON with your own reading; ' +
          '(3) HIVE_CONTRIBUTOR_QUOTA_UNPROVISIONED=admit to run with no protection. ') +
      'See src/docs/contributor-relay.md.');
    return;
  }
  console.warn(QUOTA_UNPROVISIONED_ADMIT
    ? 'Contributor quota guard: no usage reading source is set, so quota is not being checked and tasks are not held back (HIVE_CONTRIBUTOR_QUOTA_UNPROVISIONED=admit). ' +
      'To turn the guard on, set HIVE_CONTRIBUTOR_QUOTA_READING_FILE or HIVE_CONTRIBUTOR_QUOTA_READING_JSON (see src/docs/contributor-relay.md).'
    : 'Contributor quota guard: no usage reading source is set, so quota cannot be measured and work is held (quota_unmeasurable). ' +
      'Set HIVE_CONTRIBUTOR_QUOTA_READING_FILE or HIVE_CONTRIBUTOR_QUOTA_READING_JSON to supply a reading, or set HIVE_CONTRIBUTOR_QUOTA_UNPROVISIONED=admit ' +
      'to run without quota protection (see src/docs/contributor-relay.md).');
}

// auth_mode the Go publisher writes for a metered API-key login
// (AuthModeAPIKey in src/pkg/rotation/rotation.go, hivecommons/hive#19932).
const QUOTA_AUTH_MODE_API_KEY = 'api_key';

let warnedQuotaGuardMetered = false;

function warnQuotaGuardMeteredOnce() {
  if (warnedQuotaGuardMetered) return;
  warnedQuotaGuardMetered = true;
  console.warn(`Contributor quota guard: ${BACKEND} is logged in with an API key, which has no subscription quota windows. ` +
    'Tasks are not held back, and each task spends metered API credits on that key.');
}

let warnedQuotaGuardAwaitingPublisher = false;

function warnQuotaGuardAwaitingPublisherOnce() {
  if (warnedQuotaGuardAwaitingPublisher) return;
  warnedQuotaGuardAwaitingPublisher = true;
  console.warn('Contributor quota guard: a publisher presence marker is fresh but no reading has been ' +
    'published for this pool yet — holding until the reading lands or the marker goes stale (kubestellar/hive#6987).');
}

let warnedQuotaGuardDeadPublisherReading = false;

function warnQuotaGuardDeadPublisherReadingOnce(readingFile) {
  if (warnedQuotaGuardDeadPublisherReading) return;
  warnedQuotaGuardDeadPublisherReading = true;
  console.warn(`Contributor quota guard: ignoring ${readingFile}: it is stale and no live publisher ` +
    'marker refreshes it (a dead or earlier publisher left it behind). Treating the guard as unprovisioned ' +
    'instead of holding forever; delete the leftover reading and marker to silence this (hivecommons/hive#22729).');
}

// agy publishes Claude/GPT (`3p-*`) and Gemini (`gemini-*`) windows in one
// reading, and the two provider pools are independent. A window whose id names
// the other family must not hold this contributor. Unknown models and windows
// outside either family stay evaluated (conservative). An agy Orchestrator id
// (`gemini-pro-orchestrator`, `-neon`, `-argon`) starts with `gemini` but runs a
// planner and an executor from agy's saved settings, and either may be a Claude
// model drawing from the `3p-*` pool. The id does not name them, so every
// window applies to it (hivecommons/hive#23586).
function quotaWindowAppliesToModel(window, backend = BACKEND, model = MODEL) {
  if (backend !== 'agy') return true;
  const m = (model || '').toLowerCase();
  const id = (window.id || '').toString().toLowerCase();
  if (/^gemini-.*orchestrator/.test(m)) return true;
  if (/^gemini/.test(m)) return !id.startsWith('3p-');
  if (/claude|opus|sonnet|haiku|gpt/.test(m)) return !id.startsWith('gemini');
  return true;
}

// opts.baseReserveOnly evaluates against the window reserve alone, ignoring the
// per-complexity tier reserves. #6833 specifies the base window reserve for the
// `ready` hold; the tier reserves exist to judge a SPECIFIC task, and `ready`
// is not a task (kubestellar/hive#6951).
function evaluateContributorQuota(task, reading = readContributorQuotaReading(), opts = {}) {
  if (QUOTA_GUARD_MODE === 'off') return { admit: true };
  if (contributorQuotaStayPaused) return { admit: false, wait: true, reason: 'explicit_pause' };
  // Overrides and pool state come from the shared on-disk store when one is
  // configured (kubestellar/hive#6953). An explicit pause-until-reset override
  // outranks a fresh reading, exactly like the in-process stay-paused above:
  // someone told this pool to stand down and a recovered reading is not consent
  // to resume.
  const override = readQuotaOverride();
  if (quotaPauseOverrideActive(override, reading)) {
    return { admit: false, wait: true, reason: 'override_pause' };
  }
  if (relayBudget.budgetCapReached(RELAY_BUDGET, CONTRIBUTOR_CONFIG_DIR)) {
    return { admit: false, wait: true, reason: relayBudget.BUDGET_HOLD_REASON };
  }
  const state = (reading && reading.state) || 'unknown';
  if (state === 'unprovisioned') {
    if (relayBudget.budgetAdmitsUnprovisioned(RELAY_BUDGET)) return { admit: true, reason: 'budget' };
    warnQuotaGuardUnprovisionedOnce();
    if (!QUOTA_UNPROVISIONED_ADMIT) return { admit: false, wait: true, reason: QUOTA_UNMEASURABLE_REASON };
    return { admit: true, reason: 'unprovisioned' };
  }
  if (state === 'unknown' || state === 'stale') return { admit: false, wait: true, reason: state };
  const complexity = normalizeTaskComplexity(task);
  // Only a recognized-fresh reading with a positive provider-stated credit count
  // can back the weekly-reserve exception (hivecommons/hive#10597). `stale` and
  // `unknown` already held above; absence of the count is not evidence.
  const resetBacked = QUOTA_AUTO_USE_BANKED_RESET && state === 'available'
    && Number.isInteger(reading.reset_credits_available) && reading.reset_credits_available > 0;
  let usedBankedReset = false;
  for (const window of (reading.limits || [])) {
    if (!quotaWindowAppliesToModel(window)) continue;
    const kind = (window.kind || '').toString();
    // Every window is evaluated, including kinds this build has never heard of
    // (kubestellar/hive#6951). Skipping unrecognized kinds meant an EXHAUSTED
    // window admitted work purely because the provider had renamed it or added
    // a new one — `weekly_scoped` was itself a late addition to Claude's
    // reporting, so new kinds demonstrably do arrive. An unknown kind falls
    // back to the default reserve, so a HEALTHY unknown window still admits and
    // this cannot cause spurious pauses.
    const remaining = Number(window.pct_remaining ?? window.remaining_pct);
    if (!Number.isFinite(remaining)) return { admit: false, wait: true, reason: 'unknown' };
    let required = opts.baseReserveOnly ? quotaWindowReserve(kind) : quotaRequiredReserve(window, complexity);
    const hiveReserve = hiveQuotaReserve(opts.hub);
    if (hiveReserve !== null) required = Math.max(required, hiveReserve);
    if (remaining <= required) {
      // Relaxes the weekly reserve only; 0% weekly still holds, and short-term
      // windows are never relaxed.
      if (resetBacked && remaining > 0 && QUOTA_WEEKLY_WINDOW_KINDS.includes(kind)) {
        usedBankedReset = true;
        continue;
      }
      // A scoped continue-* override is a human's explicit consent to spend
      // below the reserve on THIS window. It admits, but records the scope it
      // relied on so the caller can expire a continue-once after exactly one
      // assignment -- it must never silently become a standing spend authority.
      if (quotaOverrideApplies(override, window, reading)) {
        contributorQuotaPaused = false;
        writeRelayStatus();
        return { admit: true, reason: `override_${override.directive}`, override: override.directive, window_id: window.id || kind, remaining_pct: remaining, required_reserve_pct: required, complexity };
      }
      // Same refusal either way -- only the label differs, so an operator can
      // read "your quota is low" apart from "the provider showed us a window
      // kind this build has never seen" (kubestellar/hive#6951). The second
      // is the case worth noticing: it means the reserve overrides for that
      // window fell back to the base percentage, and it is how a kind like
      // `weekly_scoped` announces itself the first time.
      const reason = quotaWindowKindIsKnown(kind) ? 'guarded' : 'guarded_unknown_window';
      return { admit: false, wait: true, reason, window_id: window.id || kind, window_kind: kind, remaining_pct: remaining, required_reserve_pct: required, complexity, reset_epoch: quotaWindowResetEpoch(window) };
    }
  }
  // Reading is healthy, but a peer relay on the SAME pool may already hold a
  // reservation against it (kubestellar/hive#6953). Admitting anyway is the
  // per-process oversubscription #6833 forbids: two relays each keeping their
  // own reserve against one account. Hold until the peer releases; the retry
  // timer re-checks. A continue-* override does NOT bypass this — it is consent
  // to spend the contributor's OWN reserve, not to double-book a peer's.
  if (!opts.ignorePoolReservation && quotaPoolHasPeerReservation()) {
    return { admit: false, wait: true, reason: 'pool_reserved' };
  }
  contributorQuotaPaused = false;
  writeRelayStatus();
  if (usedBankedReset) return { admit: true, reason: 'banked_reset_available' };
  // A metered API-key login (hivecommons/hive#19932) has no subscription
  // windows to protect, so the publisher writes an available reading with no
  // windows. Admit it, and say once that the work spends API credits: the
  // guard cannot protect a per-token bill.
  if (state === 'available' && reading.auth_mode === QUOTA_AUTH_MODE_API_KEY) {
    warnQuotaGuardMeteredOnce();
    return { admit: true, reason: 'metered_api_key' };
  }
  return { admit: true };
}

// ── Guard resume (kubestellar/hive#6951) ─────────────────────────────────────
//
// Every `ready` send in this relay is event-driven — a task completing, the CLI
// recovering. None of those fire while the guard is holding, because the hold
// is precisely the state of having no task and asking for none. #6541's
// provider hold arms a timer to release itself for exactly this reason; the
// #6833 guard armed nothing, so once it suppressed a `ready` between tasks the
// relay never asked for work again for the life of the process.
let contributorQuotaRetryTimer = null;

function armContributorQuotaRetry() {
  if (contributorQuotaRetryTimer) return;
  contributorQuotaRetryTimer = setTimeout(() => {
    contributorQuotaRetryTimer = null;
    retryContributorQuota();
  }, QUOTA_GUARD_RETRY_MS);
  // Must not hold the process open on its own, same as the #6541 hold timer.
  if (typeof contributorQuotaRetryTimer.unref === 'function') contributorQuotaRetryTimer.unref();
}

// The release line names what actually released the hold. It used to say "a
// fresh reading clears every effective reserve" every time, including when a
// continue-once override released it with the weekly window still at 11%
// against a 20% reserve — which reads as the quota having recovered when it had
// not.
function quotaGuardReleaseMessage(decision) {
  const d = decision || {};
  const pct = v => (Number.isFinite(Number(v)) ? `${Number(v)}%` : '?');
  const still = d.window_id
    ? ` Window ${d.window_id} is still at ${pct(d.remaining_pct)} against a ${pct(d.required_reserve_pct)} reserve.`
    : '';
  let cause;
  switch (d.override) {
    case 'continue_once':
      cause = `by the continue-once override.${still} It admits one task, then the guard checks again.`;
      break;
    case 'continue_until_reset':
      cause = `by the continue-until-reset override.${still} It stays in force until that window resets.`;
      break;
    case 'disable_session':
      cause = `by the disable-session override.${still} The guard is off for this relay session.`;
      break;
    default:
      if (d.override) {
        cause = `by the ${d.override} override.${still}`;
      } else if (d.reason === 'banked_reset_available') {
        cause = '— a fresh reading clears every reserve except the weekly one, which a banked reset covers.';
      } else if (d.reason === 'unprovisioned') {
        cause = '— no quota reading source is configured, so the guard is not guarding anything.';
      } else {
        cause = '— a fresh reading clears every effective reserve.';
      }
  }
  return `Contributor quota guard released ${cause} Asking for work again.`;
}

function retryContributorQuota() {
  if (!contributorQuotaPaused) return;
  // An explicit contributor pause outranks a fresh reading: someone asked for
  // this host to stand down, and a quota recovery is not consent to resume.
  if (contributorQuotaStayPaused) { armContributorQuotaRetry(); return; }
  const decision = evaluateContributorQuota(null, readContributorQuotaReading(), { baseReserveOnly: true });
  if (!decision.admit) { armContributorQuotaRetry(); return; }
  contributorQuotaPaused = false;
  writeRelayStatus();
  console.log(quotaGuardReleaseMessage(decision));
  if (!currentTask && !cliReadyFailed && !quotaHoldActive()) {
    requestWork(hubs[activeHubIndex], 'quota_guard_released');
  }
}

function logContributorQuotaDecision(task, decision) {
  contributorQuotaPaused = true;
  contributorQuotaHoldDecisionReason = decision.reason || '';
  writeRelayStatus();
  // Nothing else will restart the loop once `ready` is being suppressed
  // (kubestellar/hive#6951).
  armContributorQuotaRetry();
  // Publish what's holding to the shared pool so a detached control command
  // (`just contribute-quota …`) can pin an until-reset override to the EXACT
  // window/epoch, and target this session for a disable-session opt-out
  // (kubestellar/hive#6953). Carries no account id, credential, or billing
  // figure — only window id, reset epoch, and the two percentages.
  if (quotaPoolActive()) {
    try {
      quotaPoolStore.writeStatus(quotaPool, {
        backend: BACKEND,
        session_id: QUOTA_SESSION_ID,
        reason: decision.reason,
        window_id: decision.window_id || null,
        reset_epoch: decision.reset_epoch ?? null,
        remaining_pct: decision.remaining_pct ?? null,
        required_reserve_pct: decision.required_reserve_pct ?? null,
      });
    } catch (_) {}
  }
  console.warn('');
  console.warn('┌─ CONTRIBUTOR QUOTA GUARD ─────────────────────────────────');
  console.warn(`│ ${BACKEND} is not accepting new work: ${decision.reason}`);
  if (decision.window_id) console.warn(`│ Window ${decision.window_id}: ${decision.remaining_pct}% remaining; reserve is ${decision.required_reserve_pct}%.`);
  if (decision.reason === 'guarded_unknown_window') {
    console.warn(`│ Kind ${JSON.stringify(decision.window_kind)} is not one this build recognizes, so the base`);
    console.warn('│ reserve applied and any short/weekly override did not. It is still a real limit.');
  }
  // Reset time is shown when a normalized window supplied one. #6833 wants it in
  // the banner; the adapter that populates it is a sibling issue, so this is
  // conditional rather than a hard-coded placeholder that would lie.
  if (Number.isFinite(Number(decision.reset_epoch))) {
    console.warn(`│ Window resets at ${new Date(Number(decision.reset_epoch)).toISOString()}.`);
  }
  if (task) console.warn(`│ Pending task: ${task.title || task.task_id || 'unknown'} (${normalizeTaskComplexity(task)}).`);
  console.warn('│ No new work will start while paused. Continuing may consume paid credits if your provider has them enabled.');
  // `ask` advertises the four scoped controls #6833 asks for and the reliable
  // command path that reaches this relay even detached. `pause` is the same
  // safe hold WITHOUT offering an override, which is what makes the two modes
  // distinguishable at last (kubestellar/hive#6953). No TTY and no response is
  // already the safe default: the relay simply stays held.
  if (QUOTA_GUARD_MODE === 'ask') {
    console.warn('│ Scoped controls (safe default is to stay paused until this window resets):');
    console.warn('│   just contribute-quota continue-once          — admit one task, then re-check');
    console.warn('│   just contribute-quota continue-until-reset   — admit until this window resets');
    console.warn('│   just contribute-quota disable-session        — turn the guard off for this session');
    console.warn('│   just contribute-quota pause-until-reset      — stay paused even if quota recovers');
    console.warn('│   just contribute-quota resume                 — clear an override');
    if (!quotaPoolActive()) {
      console.warn('│   (set HIVE_CONTRIBUTOR_QUOTA_POOL_DIR to enable the command path for a detached relay)');
    }
  }
  console.warn('│ Set HIVE_CONTRIBUTOR_QUOTA_GUARD=off at launch to opt out for this session.');
  console.warn('└────────────────────────────────────────────────────────────');
  console.warn('');
}

// ── Provider quota hold (kubestellar/hive#6541) ──────────────────────────────
//
// When the provider refuses on quota, the relay used to fail the task and go
// straight back to `ready`. The next assignment hit the same wall seconds
// later, and the cycle repeated for the whole reset window — the reporter
// measured two provider rejections 45 seconds apart, with distinct provider
// error IDs, so each one genuinely cost a round-trip, a hub assignment slot,
// and a hive issue marked failed. Over the 4h42m window agy stated, that is a
// steady drip of failures for a condition nothing on this host caused and
// nothing on this host could fix.
//
// Quota is a property of the provider ACCOUNT, not of the task, and it EXPIRES.
// So: stop asking for work, and come back when the provider says to.
//
// QUOTA_HOLD_FALLBACK_MS is used when the banner states no expiry (most
// backends do not print one). Short enough that a wrongly-held relay costs
// minutes rather than an evening, and the hold re-arms on the next refusal if
// the quota is genuinely still out. It is the FIRST window only: refusals in a
// row with no task finished in between double it, up to QUOTA_HOLD_MAX_MS (see
// quotaFallbackStreak).
const QUOTA_HOLD_FALLBACK_MS = RELAY_TEST_TIMING ? 50 : 15 * 60 * 1000;
// Hard ceiling on a PARSED window. The duration comes off a provider banner —
// text this relay does not control and cannot validate — so a malformed or
// absurd "Resets in 999h" must not wedge a contributor out of the fleet.
// Whatever the banner claims, the relay re-probes by this point at the latest;
// if the quota really is still out, the next refusal re-arms the hold.
const QUOTA_HOLD_MAX_MS = RELAY_TEST_TIMING ? 200 : 6 * 60 * 60 * 1000;
// Providers round their own countdown down, and the relay's clock is not
// theirs. Asking one second after the stated reset invites an immediate second
// refusal and another full hold; a small grace makes the first re-ask count.
const QUOTA_HOLD_GRACE_MS = RELAY_TEST_TIMING ? 10 : 30 * 1000;
// QUOTA_HOLD_MAX_MS above was sized for a COUNTDOWN ("Resets in 4h42m28s"),
// where six hours is already longer than any window a provider counts down.
// A weekly limit is not that shape. A contributor on a production hive got
// "You've hit your weekly limit · resets Dec 1, 3pm (UTC)" from the Claude
// Code CLI with the reset three days out; cut to six hours, the relay would
// have come back a dozen times before the reset, and every one of those
// re-probes is a real assignment that fails in two seconds and books a
// failure cooldown on an issue nothing is wrong with.
//
// So a hint the classifier marks calendarReset (a calendar reset with a stated
// zone, already refused there when it is more than eight days off) gets the
// classifier's own bound as its ceiling, plus the grace so the grace
// is not what gets clipped. Still a ceiling: the text is the provider's, and
// nothing on a banner may park a contributor for a month.
const QUOTA_HOLD_CALENDAR_MAX_MS = CLAUDE_LIMIT_RESET_MAX_MS + QUOTA_HOLD_GRACE_MS;
// A timed hold is released by a timer, and Node's timers run on a monotonic
// clock, which on Linux does not count the time a machine spends suspended.
// Over a four-hour countdown that hardly matters. Over a hold of days on a
// contributor's laptop it does: every night asleep would push the release a
// night later, while quotaHoldActive(), which reads the wall clock, already
// said the hold was over, so `ready` was no longer withheld and nothing was
// left to send it. The timer therefore wakes at least this often and compares
// the wall clock itself.
const QUOTA_HOLD_RECHECK_MS = RELAY_TEST_TIMING ? 50 : 5 * 60 * 1000;

// RELAY_PROTOCOL_VERSION is the contributor-protocol version this relay speaks
// (kubestellar/hive#2567). It is DECLARED to the hub in auth_response (additive,
// optional — an older hub simply ignores it) and the hub advertises its own
// version + capability set back on auth_ok.
//
// MUST equal contributorProtocolVersion in src/pkg/dashboard/contribute_protocol.go:
// the hub and this relay ship from the same tree, so they speak the same version
// by construction. That was previously only a comment, and it drifted — #2600
// shipped both at 1.1, #2671 bumped the hub to 1.2 for credential_after_accept
// (handled by the token_refresh case below) and left this at 1.1, so the relay
// under-declared itself for months with nothing to notice. It is now pinned by
// TestRelayProtocolVersionMatchesHub, which fails the build on the next drift.
const RELAY_PROTOCOL_VERSION = '1.4';

// RELAY_VERSION is the hive release version this relay runs (e.g. "v6.242.0").
// It is DECLARED to the hub in auth_response and in each ready so the hub can
// report which release each contributor is running. Optional — an older hub
// simply ignores it. detectRelayVersion() resolves it at startup, in order:
// the HIVE_RELAY_VERSION env var (for wrappers that already know the release),
// then the nearest reachable release tag in the checkout this file runs from
// (`git describe --tags --abbrev=0` against this file's directory — releases
// are tagged vX.Y.Z, and the auto-update path keeps that checkout on
// origin/v6, so a relay running from a checkout reports the release it is on
// or the nearest one below it). If neither yields a version (running outside
// a checkout, or a clone with no tags fetched), it falls back to "unknown" so
// the relay still authenticates; the hub treats an unparseable version as
// NOT below any floor rather than rejecting the relay.
// Pinned by TestRelayVersionIsDerivedNotHardcoded, which fails the build if
// this ever regresses to a hard-coded literal.
const RELAY_VERSION = detectRelayVersion();

// detectRelayVersion resolves the hive release version this relay runs, for
// RELAY_VERSION above. Declared here but used above its definition: function
// declarations hoist, so the const initializer sees it.
function detectRelayVersion() {
  const override = (process.env.HIVE_RELAY_VERSION || '').trim();
  if (override) return override;
  try {
    // The checkout this file lives in, not the cwd: a relay often runs with
    // its cwd inside a task workspace that is a different (or no) repository.
    return execFileSync('git', ['-C', __dirname, 'describe', '--tags', '--abbrev=0'],
      { encoding: 'utf8', timeout: 5000, stdio: ['ignore', 'pipe', 'pipe'] }).trim();
  } catch (_) {
    // Not a git checkout, no tags, or git missing/unusable: report "unknown".
    // The hub admits an unknown version (it is never "below" a floor), so
    // this only costs fleet visibility, never the connection.
    return 'unknown';
  }
}

// RELAY_CAPABILITIES is this relay's OUTBOUND capability set — the mirror of the
// hub's server_capabilities (kubestellar/hive#6954). It is DECLARED to the hub in
// auth_response so the hub gates on what the relay ADVERTISES, not on a
// protocol-version proxy. quota_preflight_v1 is listed because this relay
// genuinely implements the preflight: the task_assign handler runs
// evaluateContributorQuota and answers an offered task with a
// local_capacity_guard task_declined BEFORE the scoped credential is delivered
// (#6833). The list is additive and optional — an older hub ignores the unknown
// relay_capabilities field and treats this relay exactly as one that declared
// nothing, and a relay that dropped a token would take the hub's legacy
// immediate-delivery path rather than break. Adding a NEW optional field is not
// a wire-contract change under the additive-versioning rule (see
// contributorProtocolVersion), so RELAY_PROTOCOL_VERSION is deliberately NOT
// bumped here and stays in step with the hub, keeping
// TestRelayProtocolVersionMatchesHub honest. Lent push is advertised only
// outside admission checks and when Git is at least 2.31.
const RELAY_CAPABILITIES = ['quota_preflight_v1', 'standby_v1', 'run-stage', 'fix_pr_interrupt_v1', 'forgejo_contributor_v1', 'console_diagnostics_v1'];
if (!CHECK_ADMISSION && fixPush.supportsGit()) RELAY_CAPABILITIES.push('fix_lent_push_v1');

// ── Stage-072 `fix-pr` interrupts (hivecommons/hive#12436) ──────────────────
// When one of this contributor's earlier PRs goes red the hub pushes a
// task_assign of kind `fix-pr` with priority `interrupt` WHILE a task is
// running. Two client-side modes, chosen by the hub from what this relay
// advertised:
//   spawn   — a parallel one-shot (headless) child works the red PR while the
//             primary session keeps its task. Advertised as the
//             `parallel_sessions` capability + `max_parallel_fixes`, only when
//             the backend has a headless entry point (the fix child is one).
//   preempt — no parallel capacity: the primary agent is told to park its
//             current work (WIP committed/stashed, claim kept alive by the
//             relay's unchanged lease), fix the PR, print a done marker, then
//             resume. In headless mode there is no pane to interrupt, so the
//             fix is DEFERRED and runs before the next `ready`.
// A fix never replaces currentTask: the primary lease stays owned and renewed.
const FIX_PR_KIND = 'fix-pr';
// Every follow-up commit must be signed off or the PR bounces to no-dco
// (hivecommons/hive#14605).
const FIX_PR_SIGNOFF_REQUIREMENT = 'REQUIRED: every follow-up commit MUST carry a Signed-off-by trailer — commit with `git commit -s`, and run `git rebase --signoff` before pushing if any new commit lacks one.';
// A fix-pr running as the primary interactive task completes like an issue
// task, so it needs the same sentinel (hivecommons/hive#21712). Parallel and
// preempt fixes settle on the exit code or the markers below instead.
const FIX_PR_PRIMARY_VERDICT_REQUIREMENT = "If an external dependency blocks the work, print 'HIVE_VERDICT: blocked - <reason>'. Otherwise, after pushing the fix, print 'HIVE_VERDICT: complete - <short reason>' as the final line. Stop all background jobs before the verdict; do not wait for CI or review.";
const FIX_PR_MAX_PARALLEL = Math.max(0, Math.min(16, Number(process.env.HIVE_MAX_PARALLEL_FIXES || 1) || 0));
const FIX_PR_DONE_MARKER = 'HIVE_FIX_PR_DONE';
const FIX_PR_FAILED_MARKER = 'HIVE_FIX_PR_FAILED';
const FIX_PR_CHILD_TIMEOUT_MS = Number(process.env.HIVE_FIX_PR_TIMEOUT_MS || 2 * 60 * 60 * 1000);
// Rework fan-out markers
const REWORK_DONE_MARKER = 'HIVE_REWORK_DONE';
const REWORK_FAILED_MARKER = 'HIVE_REWORK_FAILED';
// task_id → { task, hub, child, mode, startedAt }
const parallelFixes = new Map();
// Fix tasks accepted while a headless primary is running; dispatched before
// the next `ready` so the hub's "fix what you broke before new work" ordering
// holds on the client too.
const deferredFixes = [];

// ── Rework fan-out (hivecommons/hive#XXXX) ──────────────────────────────────
// When a fix/rework request arrives while the clanker is busy on another task,
// the relay can fan out subagents instead of queueing the fix for later.
// Each subagent gets its own worktree and branch.
// HIVE_REWORK_FANOUT=1 enables the feature (default off).
// HIVE_MAX_REWORK_SUBAGENTS caps concurrent subagents per relay (default 4).
// HIVE_MAX_REWORK_PER_TASK caps subagents per task (default 3).
const REWORK_FANOUT_ENABLED = (process.env.HIVE_REWORK_FANOUT || '').trim() === '1';
const REWORK_MAX_SUBAGENTS = Math.max(0, Math.min(16, Number(process.env.HIVE_MAX_REWORK_SUBAGENTS || 4) || 0));
const REWORK_MAX_PER_TASK = Math.max(0, Math.min(16, Number(process.env.HIVE_MAX_REWORK_PER_TASK || 3) || 0));
// Active fan-out subagents: task_id → { task, hub, worktree, branch, startedAt }
const activeReworkSubagents = new Map();
// The fix currently preempting the interactive primary (at most one).
let preemptingFix = null;
// Fix tasks for a PR that already has an active fix worker (parallel child or
// primary task) under another task_id. Each waits for that worker to exit
// instead of starting a second worker or preempting the primary for the same
// PR (hivecommons/hive#22146).
const heldFixes = [];

const KNOWLEDGE_AGENT_MD = process.env.HIVE_AGENT_MD || path.join(process.env.HOME || require('os').homedir() || process.cwd(), 'agent.md');
const KNOWLEDGE_STATE_POLL_MS = Number(process.env.HIVE_KNOWLEDGE_STATE_POLL_MS || (RELAY_TEST_TIMING ? 200 : 30000));
const KNOWLEDGE_ERROR_MAX = 500;

// Report the contributor's home as "~" so the local username does not travel
// to every hive in the fleet view.
function tildePath(file) {
  const home = process.env.HOME || require('os').homedir() || '';
  if (home && home !== '/' && (file === home || file.startsWith(`${home}${path.sep}`))) return `~${file.slice(home.length)}`;
  return file;
}

function boundKnowledgeError(reason) {
  reason = String(reason || '').replace(/\s+/g, ' ').trim();
  return reason.length > KNOWLEDGE_ERROR_MAX ? `${reason.slice(0, KNOWLEDGE_ERROR_MAX)}…` : reason;
}

function knowledgeExportLooksValid(realFile) {
  const file = tildePath(realFile);
  let text;
  try {
    const st = fs.statSync(realFile);
    if (!st.isFile() || st.size <= 0) return { ok: false, reason: `${file} is absent or empty` };
    text = fs.readFileSync(realFile, 'utf8');
  } catch (e) {
    if (e.code === 'ENOENT') return { ok: false, reason: `${file} is absent (knowledge export not available from the hub)` };
    return { ok: false, reason: `${file} is not readable: ${boundKnowledgeError(e.message).split(realFile).join(file)}` };
  }
  const lines = text.split(/\r?\n/);
  if (lines[0] !== '# Agent Knowledge') return { ok: false, reason: `${file} is not a knowledge export (expected first line "# Agent Knowledge")` };
  if (!lines.includes('This file is auto-generated from the hive knowledge base.')) {
    return { ok: false, reason: `${file} is not a knowledge export (missing generated marker)` };
  }
  return { ok: true, reason: '' };
}

function currentKnowledgeState() {
  const valid = knowledgeExportLooksValid(KNOWLEDGE_AGENT_MD);
  return {
    knowledge_loaded: !!valid.ok,
    knowledge_error: valid.ok ? '' : boundKnowledgeError(valid.reason),
  };
}

function knowledgeStateChanged(a, b) {
  return !a || !b || a.knowledge_loaded !== b.knowledge_loaded || a.knowledge_error !== b.knowledge_error;
}

// Per-task CLI-crash retry budget. Issue #2203: a task whose CLI kept dying was
// reassigned by the hub and failed identically forever (5+ times in ~20min),
// starving that hub task slot. After MAX_TASK_CLI_RESTARTS crash-restarts for
// the SAME repo#number, the relay gives up on that task permanently and tells
// the hub so it can be reassigned elsewhere.
const MAX_TASK_CLI_RESTARTS = 3;
// Backoff before each successive restart of the same task: 5s, 10s, 20s.
const TASK_RESTART_BASE_BACKOFF_MS = 5000;
const TASK_RESTART_MAX_BACKOFF_MS = 60000;
// How long a permanently-given-up task stays on the deny list. Long enough
// that the hub does not immediately hand the same poison task back, short
// enough that a transient environment fault eventually clears.
const GIVE_UP_MEMORY_MS = 3600000;

if (!CHECK_ADMISSION && rawTokenList.length === 0) {
  console.error('FATAL: HIVE_REGISTRATION_TOKEN not set. Run `just contribute-setup` first.');
  process.exit(1);
}

// One entry per hub, each owning its own connection/reconnect/heartbeat
// state. currentTask, cliReady and everything CLI-facing stay single global
// values below — there is exactly one CLI/tmux session, shared across
// whichever hub currently holds the active task or is being polled for work.
// ── Retired hosted-hive domains ──────────────────────────────────────────────
// The hosted fleet moved apex from *.hive.kubestellar.io to
// *.hive.hivecommons.dev on 2026-09-04. The old wildcard is no longer in the
// serving certificate, so a contributor whose contributor.env still carries the
// URL `just contribute-setup` wrote before the move fails the TLS handshake on
// every attempt ("Hostname/IP does not match certificate's altnames") and the
// close handler used to retry it forever at MAX_RECONNECT_DELAY_MS. The old
// apex still answers HTTP with a 301, but a WebSocket handshake does not
// follow redirects, so nothing downstream ever told the contributor to move.
//
// Keyed by host SUFFIX so the per-hive label (hosted-<slug>, or a vanity host)
// is preserved verbatim — only the apex changes. Order: most specific first.
const RETIRED_HIVE_HOST_SUFFIXES = [
  ['.hive.kubestellar.io', '.hive.hivecommons.dev'],
];
const RETIRED_HIVE_APEX_HOSTS = new Map([
  ['hive.kubestellar.io', 'hive.hivecommons.dev'],
]);
const DEFAULT_HUB_PUBLIC_URL = 'https://hive.hivecommons.dev';
const DEFAULT_HUB_SPOKE_DOMAIN = 'hive.hivecommons.dev';

// relocateRetiredHiveURL returns `url` with a retired apex replaced by its
// successor, or null when the URL does not name a retired host (including
// unparseable input — the caller falls back to the string it had).
function relocateRetiredHiveURL(url) {
  let u;
  try { u = new URL(String(url || '').trim()); } catch (_) { return null; }
  const host = u.hostname.toLowerCase().replace(/\.$/, '');
  const apex = RETIRED_HIVE_APEX_HOSTS.get(host);
  if (apex) { u.hostname = apex; return u.toString(); }
  for (const [from, to] of RETIRED_HIVE_HOST_SUFFIXES) {
    if (host.endsWith(from)) {
      u.hostname = host.slice(0, -from.length) + to;
      return u.toString();
    }
  }
  return null;
}

// Logged once per distinct saved URL, not once per reconnect: the relocation
// happens in hubWsURL()/hubPublicURL(), which run on every connect and every
// SIGUSR1 reload of contributor.env.
const retiredHiveURLWarned = new Set();
function normalizeRetiredHiveURL(url) {
  const raw = String(url || '').trim();
  const moved = relocateRetiredHiveURL(raw);
  if (!moved) return raw;
  if (!retiredHiveURLWarned.has(raw)) {
    retiredHiveURLWarned.add(raw);
    console.warn(`Hive URL ${raw} uses the retired *.hive.kubestellar.io domain; connecting to ${moved} instead. ` +
      `Update the HIVE_HUB line in ${CONTRIBUTOR_ENV_FILE} (or re-run \`just contribute-setup\`) to silence this.`);
  }
  return moved;
}

function hubWsURL(url) {
  return normalizeRetiredHiveURL(url).replace(/\/contribute\/?$/, '/api/contribute/ws');
}

function hubPublicURL(url) {
  return normalizeRetiredHiveURL(url).replace(/\/api\/contribute\/ws\/?$/, '/contribute');
}

// ── TLS hostname mismatch: stop, explain, re-resolve once ───────────────────
// Node surfaces a certificate that does not cover the dialed host as an
// ERR_TLS_CERT_ALTNAME_INVALID error whose message names the altnames. It is
// never transient — the same URL will fail identically until the contributor
// changes it — so backing off and redialing is pure noise.
const TLS_ALTNAME_MISMATCH_RE = /does not match certificate'?s altnames/i;
function isTLSHostMismatchError(err) {
  if (!err) return false;
  if (err.code === 'ERR_TLS_CERT_ALTNAME_INVALID') return true;
  return TLS_ALTNAME_MISMATCH_RE.test(String(err.message || err));
}

// tlsHostMismatchRemediation is the one line a contributor needs to act on
// a hostname mismatch: what moved, where the stale value lives, and how to
// get a fresh one. `resolved` is the URL the relay is about to retry with (or
// null when it has nothing better to try).
function tlsHostMismatchRemediation(hub, resolved) {
  const saved = hub.sourceURL || hub.url;
  const parts = [`The hive at ${saved} presented a certificate for another host — the hive has moved and your saved URL is stale (${CONTRIBUTOR_ENV_FILE}, HIVE_HUB line).`];
  if (resolved) {
    parts.push(`The hub lists it at ${resolved}; retrying there once.`);
  } else {
    parts.push('Not retrying this URL.');
  }
  parts.push(`Fix: export HIVE_HUB=wss://<new-hive-host>/contribute, or re-run \`just contribute-setup\` to pick the hive again from ${DEFAULT_HUB_PUBLIC_URL}.`);
  return parts.join(' ');
}

// hubRegistryURL is the public hive listing of the hub a hosted hive belongs
// to — the same lookup `just contribute-setup` performs. Hosted hives live one
// label under the hub's spoke domain, so the hub is the apex of the hive host;
// anything else (a standalone hive) has no hub we can ask and resolves to null.
function hubRegistryURLFor(hiveURL) {
  let u;
  try { u = new URL(String(hiveURL || '').trim()); } catch (_) { return null; }
  const host = u.hostname.toLowerCase().replace(/\.$/, '');
  const idx = host.indexOf('.');
  if (idx <= 0) return null;
  const apex = host.slice(idx + 1);
  if (apex !== DEFAULT_HUB_SPOKE_DOMAIN) return null;
  return `https://${apex}/api/registry`;
}

// currentHiveURLFromRegistry picks the hive matching `hiveURL` out of a
// /api/registry body: by id (hosted-<slug>) or by the host of its dashboardUrl
// (vanity hosts). Returns the registry's dashboardUrl as a wss:// contribute
// URL, or null when the registry does not know the hive or lists the same
// host we just failed on (so the retry would be identical).
//
// Only an https dashboardUrl under the hub's own spoke domain is followed.
// dashboardUrl is reported by each spoke in its heartbeat, so the registry can
// list any host; the relay dials the result with the contributor's token and
// runs whatever that host hands it, which must stay with hosts the hub fronts.
// Entries elsewhere are skipped, never redialed.
function currentHiveURLFromRegistry(hiveURL, registry) {
  let u;
  try { u = new URL(String(hiveURL || '').trim()); } catch (_) { return null; }
  const host = u.hostname.toLowerCase().replace(/\.$/, '');
  const label = host.split('.')[0];
  const hives = registry && Array.isArray(registry.hives) ? registry.hives : [];
  for (const h of hives) {
    if (!h || typeof h !== 'object' || typeof h.dashboardUrl !== 'string') continue;
    let d;
    try { d = new URL(h.dashboardUrl); } catch (_) { continue; }
    const dHost = d.hostname.toLowerCase().replace(/\.$/, '');
    if (h.id !== label && dHost.split('.')[0] !== label) continue;
    if (d.protocol !== 'https:' || !dHost.endsWith('.' + DEFAULT_HUB_SPOKE_DOMAIN)) continue;
    if (dHost === host) return null;
    d.hostname = dHost;
    d.protocol = 'wss:';
    d.pathname = '/contribute';
    d.search = '';
    d.hash = '';
    return d.toString();
  }
  return null;
}

// fetchHubRegistry GETs the hub's /api/registry and calls back with the parsed
// body (or null on any failure). Replaceable from tests via __setRegistryFetch
// so the resolution path runs without a network or a timer.
const HUB_REGISTRY_TIMEOUT_MS = 5000;
let fetchHubRegistry = (registryURL, cb) => {
  let done = false;
  const finish = v => { if (!done) { done = true; cb(v); } };
  try {
    const req = https.get(registryURL, { timeout: HUB_REGISTRY_TIMEOUT_MS }, res => {
      let body = '';
      res.setEncoding('utf8');
      res.on('data', chunk => { if (body.length < 4 * 1024 * 1024) body += chunk; });
      res.on('end', () => {
        if (res.statusCode !== 200) return finish(null);
        try { finish(JSON.parse(body)); } catch (_) { finish(null); }
      });
    });
    req.on('timeout', () => { req.destroy(new Error('timeout')); });
    req.on('error', () => finish(null));
  } catch (_) { finish(null); }
};

// handleTLSHostMismatch is the `error` handler's branch for a certificate
// that does not cover the dialed host. It marks the hub so the close handler
// does not schedule a reconnect, prints the remediation once, and — when the
// hive belongs to a hub we can ask and we have not already retried — looks the
// hive up in that hub's registry and redials its current URL exactly once.
function handleTLSHostMismatch(hub, err) {
  hub.tlsHostMismatch = true;
  hub.authenticated = false;
  hub.standbyAcked = false;
  const registryURL = hub.relocationAttempted ? null : hubRegistryURLFor(hub.sourceURL || hub.url);
  if (!registryURL) {
    console.error(tlsHostMismatchRemediation(hub, null));
    writeRelayStatus();
    return;
  }
  hub.relocationAttempted = true;
  fetchHubRegistry(registryURL, registry => {
    const resolved = currentHiveURLFromRegistry(hub.sourceURL || hub.url, registry);
    console.error(tlsHostMismatchRemediation(hub, resolved));
    if (!resolved) { writeRelayStatus(); return; }
    hub.relocatedFrom = hub.sourceURL || hub.url;
    hub.sourceURL = hubPublicURL(resolved);
    hub.url = hubWsURL(resolved);
    hub.tlsHostMismatch = false;
    hub.reconnectDelay = BASE_RECONNECT_DELAY_MS;
    connectHub(hub);
  });
}

// One audit level per hub (#13456). Unlike the credential lists, a bad value
// never stops the relay: it degrades to the default level with a warning.
function auditLevelsFromEnv(env, count) {
  const { levels, error } = relayAudit.auditLevelsFromEnv(env.HIVE_RELAY_AUDIT_LEVEL, count);
  if (error) console.error(`WARNING: ${error}`);
  return levels;
}

// One share number per hub for the `shares` strategy (#24846 H7). A bad entry
// never stops the relay: that hub counts as the default share, with a warning.
function hubSharesFromEnv(env, count) {
  const raw = String(env.HIVE_HUB_SHARES || '').trim();
  if (!raw) return Array(count).fill(HUB_SHARES_DEFAULT);
  const entries = raw.split(',').map(s => s.trim());
  if (entries.length !== count) {
    console.error(`WARNING: HIVE_HUB_SHARES must contain one entry per HIVE_HUB entry; every hive counts as ${HUB_SHARES_DEFAULT} share`);
    return Array(count).fill(HUB_SHARES_DEFAULT);
  }
  return entries.map(entry => {
    const n = /^[0-9]+$/.test(entry) ? Number(entry) : NaN;
    if (Number.isSafeInteger(n) && n >= 1 && n <= HUB_SHARES_MAX) return n;
    console.error(`WARNING: HIVE_HUB_SHARES entry "${entry}" is not a whole number from 1 to ${HUB_SHARES_MAX}; counting it as ${HUB_SHARES_DEFAULT}`);
    return HUB_SHARES_DEFAULT;
  });
}

function disabledHubFlags(env, count) {
  const raw = String(env.HIVE_HUB_DISABLED || '').trim();
  if (!raw) return Array(count).fill(false); // legacy projections default to enabled
  const flags = raw.split(',').map(s => s.trim());
  if (flags.length !== count || flags.some(s => s !== 'true' && s !== 'false')) {
    throw new Error('HIVE_HUB_DISABLED must contain one true/false value per HIVE_HUB entry');
  }
  return flags.map(s => s === 'true');
}

// null is legacy/unrestricted; [] is deliberately no work. Preserve empty
// comma slots: dropping one would attach another Hive's scope to this token.
function repoScopesFromEnv(env, count) {
  if (env.HIVE_REPO_SCOPE === undefined) return Array(count).fill(null);
  const entries = String(env.HIVE_REPO_SCOPE).split(',');
  if (entries.length !== count) throw new Error('HIVE_REPO_SCOPE must contain one entry per HIVE_HUB');
  return entries.map(entry => {
    if (entry.trim() === '*') return null;
    return [...new Set(entry.split(';').map(s => s.trim()).filter(Boolean).map(id => {
      const normalized = canonicalRepositoryID(id);
      if (!normalized) throw new Error(`Invalid HIVE_REPO_SCOPE repository: ${id}`);
      return normalized;
    }))];
  });
}

// The forge segment must match the hub's repoScopeID spelling exactly: the hub
// names Forgejo repositories forgejo/<host>/<owner>/<repo> (ForgeForgejo).
function canonicalRepositoryID(id) {
  if (typeof id !== 'string') return null;
  const parts = id.toLowerCase().split('/');
  if (parts.length !== 4 || !['github', 'gitlab', 'gitea', 'forgejo'].includes(parts[0])) return null;
  if (!/^[a-z0-9.-]+(?::[0-9]+)?$/.test(parts[1]) || parts.slice(1).some(p => p === '.' || p === '..')) return null;
  if (parts.slice(2).some(p => !/^[a-z0-9_.-]+$/.test(p))) return null;
  return parts.join('/');
}

function repoScopeVersionFromEnv(env, scopes) {
  const raw = env.HIVE_REPO_SCOPE_VERSION;
  if (raw === undefined && scopes.every(scope => scope === null)) return 0;
  if (!/^[0-9]+$/.test(String(raw)) || !Number.isSafeInteger(Number(raw))) {
    throw new Error('HIVE_REPO_SCOPE_VERSION must be a nonnegative safe integer');
  }
  return Number(raw);
}

function hubHasSelectedWork(hub) {
  return !!hub && !hub.disabled && !hub.authFailed && !hub.scopeUnsupported &&
    (hub.repoScope == null || hub.repoScope.length > 0);
}

function hubScopeReady(hub) {
  return hubHasSelectedWork(hub) && !hub.scopePending &&
    (hub.repoScope == null || hub.scopeAckVersion === hub.scopeVersion);
}

function assignmentInScope(hub, msg) {
  if (!hubs.includes(hub)) return false;
  if (hub.repoScope == null) return true;
  // Never infer an unknown forge/host from a bare owner/name. New hubs can
  // supply explicit identity; the existing GitHub task URL also identifies it.
  const id = assignmentRepositoryID(msg);
  return hubScopeReady(hub) && !!id && hub.repoScope.includes(id);
}

function refuseOutOfScopeAssignment(hub, msg) {
  if (assignmentInScope(hub, msg)) return false;
  console.log(`Declining ${taskKey(msg)} — out of contributor repository scope`);
  sendTo(hub, { type: 'task_declined', seq: nextSeq(), task_id: msg.task_id,
    task_gen: msg.task_gen, reason: 'out_of_contributor_scope' });
  if (msg.task_id != null) appendTaskActivity(activityTaskFacts(hub, msg), 'scope-refused');
  return true;
}

function negotiateRepoScope(hub) {
  hub.scopeAckVersion = null;
  hub.scopePending = hub.repoScope !== null || !!hub.scopeSent;
  hub.scopeUnsupported = hub.scopePending && !hub.serverCapabilities.includes('repo_scope_v1');
  if (hub.scopeUnsupported) {
    if (!hub.scopeUnsupportedReported) console.log(`hive ${hub.sourceURL} cannot enforce your repository selection — not taking work from it`);
    hub.scopeUnsupportedReported = true;
  } else if (hub.scopePending) {
    hub.scopeSent = true;
    sendTo(hub, { type: 'repo_scope', scope_version: hub.scopeVersion,
      mode: hub.repoScope === null ? 'all' : 'selected', repositories: hub.repoScope || [] });
  }
  recordHubSeen(hub);
  writeRelayStatus();
}

function logRepoScopeIdle() {
  if (hubs.every(h => h.disabled || (h.repoScope !== null && h.repoScope.length === 0))) {
    console.log('no repositories selected on any hive — idle');
  }
}

function makeHub(url, token, disabled = false, contributorId = '', repoScope = null, scopeVersion = 0) {
  return {
    disabled,
    contributorId,
    repoScope,
    scopeVersion,
    // #13456: this hive's local audit level (HIVE_RELAY_AUDIT_LEVEL).
    auditLevel: relayAudit.AUDIT_DEFAULT_LEVEL,
    // #24846 H7: weight under the `shares` Commons strategy.
    share: HUB_SHARES_DEFAULT,
    shareCredit: 0,
    scopeAckVersion: null,
    scopePending: repoScope !== null,
    scopeUnsupported: false,
    url: hubWsURL(url),
    sourceURL: hubPublicURL(url),
    regToken: token,
    ws: null,
    reconnectDelay: BASE_RECONNECT_DELAY_MS,
    heartbeatInterval: null,
    lastPong: Date.now(),
    lastPingSentAt: 0,
    connectionId: '',
    connectGeneration: 0,
    reconnectTimer: null,
    readyRetryTimer: null,
    readyRetryGeneration: 0,
    readyRequestSeq: 0,
    authenticated: false,
    authFailed: false,
    // #24183, #24233: set when this hub refused the relay for its model,
    // effort, token or revoked account; the close handler then waits
    // refusedRetryMs before reconnecting.
    refusedRetryMs: 0,
    refusedReason: '',
    // #16462/#16463: set by standby_ack, cleared whenever the connection it
    // was granted on goes away.
    standbyAcked: false,
    // What this hub's CURRENT connection was last told about the quota hold
    // (quota_hold, capability quota_hold_v1). Reset on every auth_ok: a fresh
    // connection on the hub starts out not held.
    quotaHoldSent: false,
    // Same for login_hold (login_hold_v1): reset on every auth_ok.
    loginHoldSent: false,
    // What this hub's CURRENT connection was last told about this relay
    // working ANOTHER hive's task (busy_elsewhere, capability
    // busy_elsewhere_v1). Reset on every auth_ok, like quotaHoldSent.
    busyElsewhereSent: false,
    // Set by handleTLSHostMismatch when the dialed host is not in the served
    // certificate; parks the hub (no reconnect loop) until contributor.env
    // changes. relocationAttempted bounds the hub-registry re-resolution to
    // one try per hub lifetime; relocatedFrom records the stale URL it left.
    tlsHostMismatch: false,
    relocationAttempted: false,
    relocatedFrom: null,
    // #2547: set once we have reported a contributor-protocol difference with
    // this hub, so a reconnect loop does not repeat the same advisory line.
    protocolDriftReported: false,
    serverCapabilities: [],
    contributeNeedsDecisionLabel: DEFAULT_NEEDS_DECISION_LABEL,
    // #22573: owner/repo names the hub manages, from auth_ok. An older hub
    // sends none, which keeps every owner-action block as it was.
    managedRepos: [],
    announcementSeen: new Set(),
    helpLinksPrinted: false,
    operatorMessageSeen: new Set(),
    // #7732: true from the moment a `ready` is actually transmitted to this hub
    // until the hub answers it (task_assign or task_unavailable), or the
    // conversation it belonged to ends (socket close, re-auth). While it is
    // set, this relay has ALREADY asked for work and must not ask again: the
    // hub reads a second `ready` as "give back whatever you were just assigned"
    // (#2545). Maintained in sendTo() and the answer handlers, never at a
    // `ready` call site — see armCLIReadyWait for the one reader.
    readyOutstanding: false,
    // #7932: the largest frame this hub will read, less headroom. Replaced on
    // auth_ok by whatever the hub advertises; the default is the 64 KiB every
    // hub released before that advertisement enforces silently.
    maxFrameBytes: WS_FRAME_BYTES,
    lastActionableItems: null,
    lastActiveContributors: null,
    lastTotalRegistered: null,
    lastNeediestScore: null,
    lastStatusAt: 0,
  };
}

const initialContributorIds = String(process.env.CONTRIBUTOR_ID || '').split(',').map(s => s.trim());
const initiallyDisabledHubs = disabledHubFlags(process.env, rawHubList.length);
const initialRepoScopes = repoScopesFromEnv(process.env, rawHubList.length);
const initialScopeVersion = repoScopeVersionFromEnv(process.env, initialRepoScopes);
const hubs = rawHubList.map((url, i) => makeHub(url, rawTokenList[i] || rawTokenList[0], initiallyDisabledHubs[i], initialContributorIds[i] || '', initialRepoScopes[i], initialScopeVersion));
auditLevelsFromEnv(process.env, hubs.length).forEach((level, i) => { hubs[i].auditLevel = level; });
hubSharesFromEnv(process.env, hubs.length).forEach((share, i) => { hubs[i].share = share; });
// Index into hubs[] of the hub we are currently soliciting work from (sent it
// the last 'ready'), or that owns currentTask. Round-robins forward on an
// explicit task_unavailable from the active hub; sticks with the same hub
// across a completed/failed/revoked task rather than switching eagerly, since
// task_unavailable is the only signal (kubestellar/hive#2436/#2546 — the hub
// always sends it, never stays silent) that a hub genuinely has no work.
let activeHubIndex = hubs.findIndex(hubHasSelectedWork);
logRepoScopeIdle();
if (hubs.every(h => h.disabled)) console.log('All hive profiles are disabled — idle until a hive is enabled.');
let commonsCompletedTasks = 0;
let commonsSpreadCursor = 0;

let seq = 0;
let currentTask = null;
let adoptedScopeVersion = initialScopeVersion;
let adoptedAt = relayStartedAt;
let currentTaskStartedAt = null;
// The end-of-turn head check does not use a local HEAD baseline: it reads the
// forge's PR heads against taskForgeBaseline (set by
// captureTaskForgeBaseline) and releases on what the forge reports. See
// endOfTurnHeadOutcome for the actual judgement.

function canonicalHiveID(url) {
  const parsed = new URL(url);
  const scheme = parsed.protocol === 'wss:' ? 'https:' : parsed.protocol === 'ws:' ? 'http:' : parsed.protocol;
  return `${scheme}//${parsed.host.toLowerCase()}`;
}

function currentTaskRepository(task) {
  if (!task) return null;
  if (task.forge && task.host) return canonicalRepositoryID(`${task.forge}/${task.host}/${task.repo}`);
  try {
    const url = new URL(task.url);
    if (url.protocol === 'https:' && url.host === 'github.com') {
      return canonicalRepositoryID(`github/github.com/${task.repo}`);
    }
  } catch (_) {}
  return null;
}

function relayIdleReason() {
  if (hubs.every(hub => hub.disabled)) return 'all-subscriptions-disabled';
  if (hubs.every(hub => hub.disabled || (hub.repoScope !== null && hub.repoScope.length === 0))) return 'no-repositories-selected';
  return null;
}

function relayReadiness(hub) {
  if (hub.disabled) return 'disabled';
  if (hub.tlsHostMismatch) return 'hive-moved';
  if (contributorQuotaPaused || quotaHoldActive()) return 'quota-held';
  if (!hub.authenticated || hub.authFailed) return 'discovery-unavailable';
  if (hub.scopeUnsupported) return 'scope-unsupported';
  if (hub.scopePending) return 'scope-pending';
  return 'connected';
}

// A short operator-facing reason the CLI is not ready, or null. Surfaced on the
// relay status file (cli_reason) and appended to the "CLI is not ready yet" log
// lines so a contributor never sees the bare, reasonless wait.
let cliNotReadyReason = null;

// ── Operator drain, pause and hand-back (hivecommons/hive#24535) ────────────
// `hivectl relay drain|pause|hand-back <name>` ask a running relay to change
// course; `hivectl relay resume` withdraws the request. The request is a file
// the relay owns beside relay-status.json, not a signal, so it reaches native,
// container and krun relays the same way. hivectl copies the pid and
// started_at of the run it means from relay-status.json, so a request left
// for an earlier run is never honoured by the next one.
//
//   - drain: the current task runs to completion; no new work.
//   - pause: the current task's agent is frozen (SIGSTOP on the agent's
//     processes) and reported as task_paused so the hub keeps the lease up to
//     the hive's maximum hold. A hub-assigned task is paused only where its
//     hub advertises task_pause_v1: a frozen agent sends no task_progress, so
//     any other hub would reclaim the task as wedged and book a failure. The
//     relay's own progress lease, stall clocks and wall-clock budgets (the
//     absolute deadline, the headless child's ceiling and startup deadline)
//     stop with it. No new work. resume thaws the agent and sends
//     task_resumed. A request that could not be honoured is not retried.
//   - hand_back: the current task goes back to the hub at once with
//     task_release (task_release_v1, reason contributor_hand_back), the agent
//     is stopped, and the relay stays connected but asks for no new work until
//     resume. A request is acted on once (keyed by its requested_at).
//
// Every one of the three withholds `ready` (relayDrained).
const RELAY_CONTROL_HOLDING = new Set(['drain', 'pause', 'hand_back']);
let relayDrained = false;
let relayControlDirective = null;
// pausedTasks holds each task this relay froze, keyed by task id: { task_id,
// task_gen, paused_at, paused_at_ms, hold_deadline, pids, lease_armed }. A
// pause counts only while it names currentTask, so today it holds at most one
// entry; heldPause() is that entry (#24846 H13).
const pausedTasks = new Map();
function heldPause() {
  for (const held of pausedTasks.values()) if (!held.parallel) return held;
  return null;
}
// relayTaskControl is the last per-task request and how it ended (#24846 H13):
// { id, task_id, action, state }; state is applied, sent, released,
// task_not_found, unsupported, agent_not_found or relay_pause_holds.
// parkedTasks are tasks parked with `hivectl relay task park` (#24846 H14):
// each is a frozen headless agent with the per-task state the relay's single
// task slot held, so a new primary task can run while it waits. Records live in
// memory only: a relay exit or a hub reconnect drops them (see dropParkedTask).
const parkedTasks = new Map();
let pendingPark = null;
let pendingUnpark = null;
// activeWorkspaceDir is where the current primary task works. It is the
// configured workspace unless a parked task still holds that checkout.
let activeWorkspaceDir = TASK_WORKSPACE_DIR;
const PARK_WORKSPACE_PREFIX = '.hive-slot-';
let relayTaskControl = null;
let relayTaskControlHandledId = null;
// pauseError says why the last pause request could not freeze the agent:
// agent_not_found, or unsupported (the task's hub does not take task_paused).
// pauseFailedRequest is that request's requested_at: a failed request is not
// retried, so it can never freeze the agent after hivectl reported failure.
let pauseError = null;
let pauseFailedRequest = null;
// taskPausedTime is how long the task it names has spent paused, so the
// relay's wall-clock budgets for it leave that time out: { task_id, task_gen, ms }.
let taskPausedTime = null;
// headlessTaskTimers are the running headless child's wall-clock budgets
// (pausableTimer), stopped while its task is paused.
let headlessTaskTimers = [];

// pausableTimer runs fn once after ms of time not spent paused. unref'd, like
// the headless timers it carries.
function pausableTimer(fn, ms) {
  let remaining = ms;
  let armedAt = 0;
  let handle = null;
  let done = false;
  const arm = () => {
    armedAt = Date.now();
    handle = setTimeout(() => { done = true; handle = null; fn(); }, remaining);
    if (handle.unref) handle.unref();
  };
  arm();
  return {
    pause() {
      if (done || !handle) return;
      clearTimeout(handle);
      handle = null;
      remaining = Math.max(0, remaining - (Date.now() - armedAt));
    },
    resume() { if (!done && !handle) arm(); },
    clear() { done = true; if (handle) clearTimeout(handle); handle = null; },
  };
}

// taskPausedMs is the time the current task has spent paused.
function taskPausedMs() {
  if (!taskPausedTime || !currentTask || taskPausedTime.task_id !== currentTask.task_id ||
    taskPausedTime.task_gen !== currentTask.task_gen) return 0;
  return taskPausedTime.ms;
}
// relayHandBack is the last hand-back request this run acted on.
let relayHandBack = null;

function readRelayControlRequest() {
  let control;
  try { control = JSON.parse(fs.readFileSync(RELAY_CONTROL_FILE, 'utf8')); } catch (_) { return null; }
  if (!control || control.schema !== RELAY_CONTROL_SCHEMA) return null;
  if (control.pid !== process.pid || control.started_at !== relayStartedAt) return null;
  if (typeof control.directive !== 'string') return null;
  return { directive: control.directive, requested_at: typeof control.requested_at === 'string' ? control.requested_at : '' };
}

function readRelayControlDirective() {
  const request = readRelayControlRequest();
  return request ? request.directive : null;
}

// agentProcessTree lists the pids of the running agent: the pane's (or the
// headless child's) process and every descendant, leaves first, leaving out
// the pane's login shell so the pane itself stays usable. Empty when the
// agent cannot be found.
function childPids(pid) {
  const out = [];
  try {
    for (const tid of fs.readdirSync(`/proc/${pid}/task`)) {
      let text = '';
      try { text = fs.readFileSync(`/proc/${pid}/task/${tid}/children`, 'utf8'); } catch (_) {}
      for (const p of text.split(/\s+/)) if (/^\d+$/.test(p)) out.push(Number(p));
    }
    return out;
  } catch (_) {}
  try {
    const text = execFileSync('pgrep', ['-P', String(pid)], { encoding: 'utf8', timeout: 5000 });
    for (const p of text.split(/\s+/)) if (/^\d+$/.test(p)) out.push(Number(p));
  } catch (_) {}
  return out;
}

function processComm(pid) {
  try { return fs.readFileSync(`/proc/${pid}/comm`, 'utf8').trim(); } catch (_) {}
  try { return execFileSync('ps', ['-o', 'comm=', '-p', String(pid)], { encoding: 'utf8', timeout: 5000 }).trim(); } catch (_) {}
  return '';
}

let agentRootPid = function agentRootPid() {
  if (CONTRIBUTOR_MODE === MODE_HEADLESS) return headlessChild && headlessChild.pid ? headlessChild.pid : 0;
  if (PANE_HOST === 'herdr') return 0;
  try {
    const out = execFileSync('tmux', ['display-message', '-p', '-t', TMUX_SESSION, '#{pane_pid}'],
      { encoding: 'utf8', timeout: TMUX_COMMAND_TIMEOUT_MS, stdio: ['ignore', 'pipe', 'ignore'] }).trim();
    return /^\d+$/.test(out) ? Number(out) : 0;
  } catch (_) { return 0; }
};

function agentProcessTree() {
  const root = agentRootPid();
  if (!root || root === process.pid) return [];
  const seen = new Set([process.pid]);
  const order = [];
  const walk = (pid, depth) => {
    if (seen.has(pid) || depth > 32) return;
    seen.add(pid);
    for (const child of childPids(pid)) walk(child, depth + 1);
    order.push(pid);
  };
  walk(root, 0);
  // The pane's own shell is not the agent; freezing it would only wedge the pane.
  if (CONTRIBUTOR_MODE !== MODE_HEADLESS && PANE_SHELL_COMMANDS.has(path.basename(processComm(root)).replace(/^-/, ''))) {
    order.pop();
  }
  return order;
}

// processTreeOf lists root and its descendants, leaves first.
function processTreeOf(root) {
  if (!root || root === process.pid) return [];
  const seen = new Set([process.pid]);
  const order = [];
  const walk = (pid, depth) => {
    if (seen.has(pid) || depth > 32) return;
    seen.add(pid);
    for (const child of childPids(pid)) walk(child, depth + 1);
    order.push(pid);
  };
  walk(root, 0);
  return order;
}

let signalAgentProcess = (pid, signal) => { process.kill(pid, signal); };

function signalAgentProcesses(pids, signal) {
  let delivered = 0;
  for (const pid of pids) {
    try { signalAgentProcess(pid, signal); delivered++; } catch (_) {}
  }
  return delivered;
}

function hubAdvertises(hub, capability) {
  return !!(hub && Array.isArray(hub.serverCapabilities) && hub.serverCapabilities.includes(capability));
}

function pausedTaskIsCurrent() {
  const held = heldPause();
  return !!(held && currentTask && held.task_id === currentTask.task_id &&
    held.task_gen === currentTask.task_gen);
}

// sendTaskPaused tells the task's hub the task is frozen, when it takes the frame.
function sendTaskPaused(hub) {
  if (!pausedTaskIsCurrent() || isLocalOnlyTask(currentTask) || !hubAdvertises(hub, 'task_pause_v1')) return;
  sendTo(hub, { type: 'task_paused', seq: nextSeq(), task_id: currentTask.task_id, task_gen: currentTask.task_gen });
  if (Number.isSafeInteger(hub.taskPauseMaxHoldS) && hub.taskPauseMaxHoldS > 0) {
    const deadline = new Date(Date.parse(heldPause().paused_at) + hub.taskPauseMaxHoldS * 1000);
    heldPause().hold_deadline = Number.isFinite(deadline.getTime()) ? deadline.toISOString() : null;
  }
}

// pauseCurrentTask freezes the agent and stops the relay's own clocks for it.
// A hub-assigned task whose hub does not take task_paused is refused: frozen,
// it would stop renewing the hub's lease and be reclaimed as a failure.
function pauseCurrentTask() {
  if (!currentTask.synthetic && !isLocalOnlyTask(currentTask) && !hubAdvertises(currentTaskHub(), 'task_pause_v1')) {
    if (pauseError !== 'unsupported') console.warn(`Pause requested, but the hive for ${taskKey(currentTask)} does not take a paused task (task_pause_v1); the task keeps running.`);
    pauseError = 'unsupported';
    return false;
  }
  const pids = agentProcessTree();
  if (pids.length === 0 || signalAgentProcesses(pids, 'SIGSTOP') === 0) {
    if (pauseError !== 'agent_not_found') console.warn('Pause requested, but the agent process could not be found to freeze; the task keeps running.');
    pauseError = 'agent_not_found';
    return false;
  }
  pauseError = null;
  const now = Date.now();
  pausedTasks.delete(currentTask.task_id);
  pausedTasks.set(currentTask.task_id, {
    task_id: currentTask.task_id, task_gen: currentTask.task_gen,
    paused_at: new Date(now).toISOString(), paused_at_ms: now, hold_deadline: null, pids,
    // Re-armed on resume only when it ran before: the headless path has none.
    lease_armed: !!taskTimeoutHandle,
  });
  if (taskTimeoutHandle) { clearTimeout(taskTimeoutHandle); taskTimeoutHandle = null; }
  for (const timer of headlessTaskTimers) timer.pause();
  sendTaskPaused(currentTaskHub());
  console.log(`Paused ${taskKey(currentTask)}: agent frozen; taking no new work until \`hivectl relay resume\`.` +
    (heldPause().hold_deadline ? ` The hive releases it at ${heldPause().hold_deadline}.` : ''));
  return true;
}

// thawAgent continues every process the pause stopped, and any the agent has
// since gained, books the time it spent frozen to its task and restarts the
// headless child's budgets. It reports whether a pause was in force.
function thawAgent() {
  const pausedTask = heldPause();
  if (!pausedTask) return false;
  const pids = new Set([...pausedTask.pids, ...agentProcessTree()]);
  signalAgentProcesses([...pids].reverse(), 'SIGCONT');
  const { task_id, task_gen } = pausedTask;
  const prior = taskPausedTime && taskPausedTime.task_id === task_id && taskPausedTime.task_gen === task_gen ? taskPausedTime.ms : 0;
  taskPausedTime = { task_id, task_gen, ms: prior + Math.max(0, Date.now() - pausedTask.paused_at_ms) };
  for (const timer of headlessTaskTimers) timer.resume();
  pausedTasks.delete(pausedTask.task_id);
  return true;
}

// resumePausedTask ends a pause on the current task: thaw, tell the hub, and
// restart the relay's own clocks from now.
function resumePausedTask() {
  const current = pausedTaskIsCurrent();
  const leaseArmed = !!(heldPause() && heldPause().lease_armed);
  thawAgent();
  if (!current) return;
  const hub = currentTaskHub();
  if (!isLocalOnlyTask(currentTask) && hubAdvertises(hub, 'task_pause_v1')) {
    sendTo(hub, { type: 'task_resumed', seq: nextSeq(), task_id: currentTask.task_id, task_gen: currentTask.task_gen });
  }
  resetPaneStallClock();
  if (leaseArmed) armTaskProgressLease();
  console.log(`Resumed ${taskKey(currentTask)}.`);
}

// handBackCurrentTask releases the current task to its hub (task_release_v1)
// and stops the agent, as a revoke does, without booking a failure.
function handBackCurrentTask(requestedAt) {
  const task = currentTask;
  const hub = task ? currentTaskHub() : null;
  if (!task || task.synthetic || isLocalOnlyTask(task)) {
    resumePausedTask();
    relayHandBack = { requested_at: requestedAt, task_id: null, state: 'no_task', released_at: null };
    return;
  }
  if (!hubAdvertises(hub, 'task_release_v1') || !hub.ws || hub.ws.readyState !== 1) {
    resumePausedTask();
    relayHandBack = { requested_at: requestedAt, task_id: task.task_id, state: 'unsupported', released_at: null };
    console.warn(`Hand-back requested, but the hub for ${taskKey(task)} is not connected or does not take task_release; the task is kept.`);
    return;
  }
  thawAgent();
  sendTo(hub, { type: 'task_release', seq: nextSeq(), task_id: task.task_id, task_gen: task.task_gen, reason: 'contributor_hand_back' });
  relayHandBack = { requested_at: requestedAt, task_id: task.task_id, state: 'sent', released_at: null };
  console.log(`Handed ${taskKey(task)} back to the hive; taking no new work until \`hivectl relay resume\`.`);
  discardPendingTask('the task was handed back');
  recordCancelledActivity(task);
  currentTask = null;
  currentTaskStartedAt = null;
  releaseQuotaPoolReservation();
  taskAssignedAt = 0;
  if (progressInterval) { clearInterval(progressInterval); progressInterval = null; }
  if (taskTimeoutHandle) { clearTimeout(taskTimeoutHandle); taskTimeoutHandle = null; }
  stopAgentForTaskExit({ reason: 'hand-back', task });
}

// noteTaskReleased records the hub's acknowledgement of a hand-back.
function noteTaskReleased(taskID) {
  let changed = false;
  if (relayTaskControl && relayTaskControl.task_id === taskID && relayTaskControl.action === 'hand_back' && relayTaskControl.state === 'sent') {
    relayTaskControl.state = 'released';
    changed = true;
  }
  if (relayHandBack && relayHandBack.task_id === taskID && relayHandBack.state === 'sent') {
    relayHandBack.state = 'released';
    relayHandBack.released_at = new Date().toISOString();
    changed = true;
  }
  if (changed) writeRelayStatus();
}

// checkRelayPermit takes a one-task permit the operator wrote for this run
// (same pid and started_at as the control file) exactly once, keyed by its id.
let relayPermitHandledId = null;
// Runtime "no new tasks" (hivecommons/hive#24846 H9): `hivectl relay intake`
// writes relay-intake.json, which stops the relay asking for work and makes it
// decline anything a hive pushes anyway, rework included, for the whole relay
// or for named hives. It lives in memory only: nothing in profiles.yml changes
// and a restart takes work again. The file carries the full state each time, so
// the relay applies it once per id.
const RELAY_INTAKE_FILE = process.env.HIVE_RELAY_INTAKE_FILE || path.join(path.dirname(RELAY_STATUS_FILE), 'relay-intake.json');
const RELAY_INTAKE_SCHEMA = 'hive.relay.intake/v1';
let relayIntakeId = null;
let relayIntakeAll = false;
let relayIntakeHives = new Set();

function hubIntakeStopped(hub) {
  if (relayIntakeAll) return true;
  if (relayIntakeHives.size === 0) return false;
  try { return relayIntakeHives.has(canonicalHiveID(hub.sourceURL)); } catch (_) { return false; }
}

function checkRelayIntake() {
  let intake;
  try { intake = JSON.parse(fs.readFileSync(RELAY_INTAKE_FILE, 'utf8')); } catch (_) { return false; }
  if (!intake || intake.schema !== RELAY_INTAKE_SCHEMA) return false;
  if (intake.pid !== process.pid || intake.started_at !== relayStartedAt) return false;
  if (typeof intake.id !== 'string' || !intake.id || intake.id === relayIntakeId) return false;
  relayIntakeId = intake.id;
  relayIntakeAll = intake.all === true;
  relayIntakeHives = new Set(Array.isArray(intake.hives) ? intake.hives.filter((h) => typeof h === 'string') : []);
  const what = relayIntakeAll ? 'every hive' : relayIntakeHives.size ? [...relayIntakeHives].join(', ') : 'no hive';
  console.log(`Intake: taking no new tasks, rework included, from ${what}; a task already running continues.`);
  return true;
}

// Per-task control (#24846 H13). A request names one task: the primary task,
// or a parallel fix session. It never touches the relay-wide drain, pause or
// intake, so the other tasks and the relay's own asking for work are left alone.
function freezeParallelFix(entry) {
  const hub = entry.hub;
  const id = entry.task.task_id;
  if (pausedTasks.has(id)) return 'applied';
  if (!hubAdvertises(hub, 'task_pause_v1')) return 'unsupported';
  const pids = entry.child && entry.child.pid ? processTreeOf(entry.child.pid) : [];
  if (pids.length === 0 || signalAgentProcesses(pids, 'SIGSTOP') === 0) return 'agent_not_found';
  const now = Date.now();
  const held = { task_id: id, task_gen: entry.task.task_gen, paused_at: new Date(now).toISOString(), paused_at_ms: now, hold_deadline: null, pids, parallel: true };
  if (entry.timer) entry.timer.pause();
  pausedTasks.set(id, held);
  sendTo(hub, { type: 'task_paused', seq: nextSeq(), task_id: id, task_gen: entry.task.task_gen });
  if (Number.isSafeInteger(hub.taskPauseMaxHoldS) && hub.taskPauseMaxHoldS > 0) {
    const deadline = new Date(now + hub.taskPauseMaxHoldS * 1000);
    held.hold_deadline = Number.isFinite(deadline.getTime()) ? deadline.toISOString() : null;
  }
  console.log(`Paused ${taskKey(entry.task)} (parallel session): agent frozen.`);
  return 'applied';
}

function thawParallelFix(entry) {
  const id = entry.task.task_id;
  const held = pausedTasks.get(id);
  if (!held) return false;
  const pids = new Set([...held.pids, ...(entry.child && entry.child.pid ? processTreeOf(entry.child.pid) : [])]);
  signalAgentProcesses([...pids].reverse(), 'SIGCONT');
  pausedTasks.delete(id);
  if (entry.timer) entry.timer.resume();
  return true;
}

function resumeParallelFix(entry) {
  if (!thawParallelFix(entry)) return 'applied';
  if (hubAdvertises(entry.hub, 'task_pause_v1')) {
    sendTo(entry.hub, { type: 'task_resumed', seq: nextSeq(), task_id: entry.task.task_id, task_gen: entry.task.task_gen });
  }
  console.log(`Resumed ${taskKey(entry.task)} (parallel session).`);
  return 'applied';
}

function handBackParallelFix(entry) {
  const hub = entry.hub;
  if (!hubAdvertises(hub, 'task_release_v1') || !hub.ws || hub.ws.readyState !== 1) return 'unsupported';
  thawParallelFix(entry);
  entry.released = true;
  if (entry.timer) entry.timer.clear();
  parallelFixes.delete(entry.task.task_id);
  sendTo(hub, { type: 'task_release', seq: nextSeq(), task_id: entry.task.task_id, task_gen: entry.task.task_gen, reason: 'contributor_hand_back' });
  if (entry.child && !entry.child.killed) entry.child.kill(BACKEND === 'cline' ? 'SIGTERM' : 'SIGKILL');
  console.log(`Handed ${taskKey(entry.task)} (parallel session) back to the hive.`);
  if (releaseHeldFixes(hub)) requestWork(hub, 'held_fix_released');
  return 'sent';
}

// Parking (#24846 H14). A parked task is a frozen headless agent held on the
// hive's pause clock while the relay's one task slot takes new work. Parking
// needs the hive to advertise task_park_v1 and a headless primary task: the
// interactive pane is one session and cannot be set aside.
function parkWorkspaceFor(record) {
  const used = new Set([...parkedTasks.values()].map(r => r.workspace));
  if (record) used.add(record.workspace);
  if (!used.has(TASK_WORKSPACE_DIR)) return TASK_WORKSPACE_DIR;
  for (let slot = 1; slot < 1000; slot++) {
    const dir = path.join(TASK_WORKSPACE_DIR, `${PARK_WORKSPACE_PREFIX}${slot}`);
    if (!used.has(dir)) return dir;
  }
  return null;
}

function setRelayTaskControlState(taskID, action, state) {
  if (relayTaskControl && relayTaskControl.task_id === taskID && relayTaskControl.action === action && relayTaskControl.state === 'sent') {
    relayTaskControl.state = state;
  }
}

function requestPark(request) {
  const task = currentTask;
  const hub = currentTaskHub();
  if (CONTRIBUTOR_MODE !== MODE_HEADLESS || task.synthetic || isLocalOnlyTask(task) || !hubAdvertises(hub, 'task_park_v1')) return 'unsupported';
  if (!hub.ws || hub.ws.readyState !== 1) return 'unsupported';
  if (parkWorkspaceFor(null) === null) return 'unsupported';
  const held = heldPause();
  if (!held || !held.scoped) {
    const state = applyPrimaryTaskControl({ ...request, action: 'pause' });
    if (state !== 'applied') return state;
  }
  pendingPark = { task_id: task.task_id, task_gen: task.task_gen };
  sendTo(hub, { type: 'task_park', seq: nextSeq(), task_id: task.task_id, task_gen: task.task_gen });
  return 'sent';
}

// completePark runs on the hive's task_parked: the task leaves the slot.
function completePark(hub, taskID) {
  const task = currentTask;
  if (!pendingPark || pendingPark.task_id !== taskID || !task || task.task_id !== taskID || task.task_gen !== pendingPark.task_gen ||
      currentTaskHub() !== hub || !pausedTaskIsCurrent() || !headlessChild) {
    console.log(`Ignoring task_parked for ${sanitizeHubText(taskID)}: that task is no longer waiting to be parked`);
    return;
  }
  pendingPark = null;
  const held = heldPause();
  const workspace = activeWorkspaceDir;
  const next = parkWorkspaceFor({ workspace });
  if (next === null) {
    console.warn(`Parked ${taskKey(task)} on the hive but found no free workspace; it stays the current task, paused.`);
    sendTo(hub, { type: 'task_unpark', seq: nextSeq(), task_id: taskID, task_gen: task.task_gen });
    return;
  }
  try { fs.mkdirSync(next, { recursive: true }); } catch (e) { console.warn(`Cannot create workspace ${next}: ${e.message}`); }
  parkedTasks.set(taskID, {
    task, hub, child: headlessChild, timers: headlessTaskTimers, held, workspace,
    started_at: currentTaskStartedAt, assigned_at: taskAssignedAt, paused_time: taskPausedTime,
    token_expires_at: tokenExpiresAt, connect_generation: hub.connectGeneration,
    parked_at: new Date().toISOString(),
  });
  pausedTasks.delete(taskID);
  activeWorkspaceDir = next;
  if (progressInterval) { clearInterval(progressInterval); progressInterval = null; }
  if (taskTimeoutHandle) { clearTimeout(taskTimeoutHandle); taskTimeoutHandle = null; }
  headlessChild = null;
  headlessTaskTimers = [];
  currentTask = null;
  currentTaskStartedAt = null;
  taskAssignedAt = 0;
  taskPausedTime = null;
  releaseQuotaPoolReservation();
  dropTaskCredential();
  setRelayTaskControlState(taskID, 'park', 'parked');
  console.log(`Parked ${taskKey(task)}: its agent stays frozen and the relay takes new work. Resume it with \`hivectl relay task unpark\`.`);
  writeHeadlessStatus(HEADLESS_STATE_WAITING);
  writeRelayStatus();
  requestWork(hubs[activeHubIndex], 'task_parked');
}

function refusePark(taskID, reason) {
  if (!pendingPark || pendingPark.task_id !== taskID) return;
  pendingPark = null;
  setRelayTaskControlState(taskID, 'park', reason === 'unsupported' ? 'unsupported' : 'task_not_found');
  console.warn(`The hive refused to park ${sanitizeHubText(taskID)} (${sanitizeHubText(reason)}); the task stays paused and current.`);
  writeRelayStatus();
}

function requestUnpark(record) {
  const hub = record.hub;
  if (currentTask || pendingPark || pendingUnpark) return 'slot_busy';
  if (!hub.ws || hub.ws.readyState !== 1 || hub.connectGeneration !== record.connect_generation) return 'unsupported';
  pendingUnpark = { task_id: record.task.task_id };
  sendTo(hub, { type: 'task_unpark', seq: nextSeq(), task_id: record.task.task_id, task_gen: record.task.task_gen });
  return 'sent';
}

// completeUnpark runs on the hive's task_unparked: the task takes the slot back.
function completeUnpark(hub, taskID) {
  const record = parkedTasks.get(taskID);
  if (!pendingUnpark || pendingUnpark.task_id !== taskID || !record || record.hub !== hub || currentTask) {
    console.log(`Ignoring task_unparked for ${sanitizeHubText(taskID)}: that task is not waiting to be unparked`);
    return;
  }
  pendingUnpark = null;
  parkedTasks.delete(taskID);
  currentTask = record.task;
  currentTaskStartedAt = record.started_at;
  taskAssignedAt = record.assigned_at;
  taskPausedTime = record.paused_time;
  tokenExpiresAt = record.token_expires_at;
  headlessChild = record.child;
  headlessTaskTimers = record.timers;
  activeWorkspaceDir = record.workspace;
  pausedTasks.set(taskID, record.held);
  reserveQuotaPool();
  thawAgent();
  if (record.task.github_token && record.task.forge !== 'forgejo' && (!tokenExpiresAt || tokenExpiresAt > Date.now())) {
    injectGhToken(record.task.github_token);
  }
  progressInterval = setInterval(() => headlessProgressTick(record.task), PROGRESS_REPORT_INTERVAL_MS);
  setRelayTaskControlState(taskID, 'unpark', 'unparked');
  console.log(`Unparked ${taskKey(record.task)}: its agent is running again.`);
  writeHeadlessStatus(HEADLESS_STATE_WORKING, { task_id: taskID, task_gen: record.task.task_gen, repo: record.task.repo, number: record.task.number, result: 'working' });
  writeRelayStatus();
}

function refuseUnpark(taskID, reason) {
  if (!pendingUnpark || pendingUnpark.task_id !== taskID) return;
  pendingUnpark = null;
  setRelayTaskControlState(taskID, 'unpark', reason === 'busy' ? 'slot_busy' : 'task_not_found');
  if (reason === 'not_parked') dropParkedTask(taskID, 'the hive no longer holds it');
  writeRelayStatus();
}

// dropParkedTask ends a parked task the relay can no longer keep: its agent is
// thawed and killed, and the hive gets no failure for it.
function dropParkedTask(taskID, why) {
  const record = parkedTasks.get(taskID);
  if (!record) return false;
  parkedTasks.delete(taskID);
  const pids = new Set([...record.held.pids, ...(record.child && record.child.pid ? processTreeOf(record.child.pid) : [])]);
  signalAgentProcesses([...pids].reverse(), 'SIGCONT');
  for (const timer of record.timers) timer.clear();
  if (record.child && !record.child.killed) {
    try { record.child.kill(BACKEND === 'cline' ? 'SIGTERM' : 'SIGKILL'); } catch (_) {}
  }
  preserveTaskLeftovers(record.task, `parked task dropped: ${why}`, record.workspace);
  console.log(`Dropped parked ${taskKey(record.task)}: ${why}.`);
  writeRelayStatus();
  return true;
}

function dropParkedForHub(hub, why) {
  for (const record of [...parkedTasks.values()]) {
    if (record.hub === hub && record.connect_generation !== hub.connectGeneration) dropParkedTask(record.task.task_id, why);
  }
}

function dropAllParkedTasks(why) {
  for (const taskID of [...parkedTasks.keys()]) dropParkedTask(taskID, why);
}

function handBackParkedTask(record) {
  const hub = record.hub;
  if (!hubAdvertises(hub, 'task_release_v1') || !hub.ws || hub.ws.readyState !== 1 || hub.connectGeneration !== record.connect_generation) return 'unsupported';
  const task = record.task;
  sendTo(hub, { type: 'task_release', seq: nextSeq(), task_id: task.task_id, task_gen: task.task_gen, reason: 'contributor_hand_back' });
  dropParkedTask(task.task_id, 'handed back to the hive');
  return 'sent';
}

function applyPrimaryTaskControl(request) {
  if (request.action === 'pause') {
    if (pausedTaskIsCurrent()) return 'applied';
    if (pauseCurrentTask()) {
      heldPause().scoped = true;
      return 'applied';
    }
    const reason = pauseError;
    pauseError = null;
    return reason || 'agent_not_found';
  }
  if (request.action === 'park') return pendingPark ? 'sent' : requestPark(request);
  if (request.action === 'resume') {
    if (!pausedTaskIsCurrent()) return 'applied';
    if (!heldPause().scoped) return 'relay_pause_holds';
    resumePausedTask();
    return 'applied';
  }
  handBackCurrentTask(request.id);
  const state = relayHandBack ? relayHandBack.state : 'task_not_found';
  if (state !== 'sent') relayHandBack = null;
  else relayHandBack.scoped = true;
  return state === 'sent' ? 'sent' : state === 'no_task' ? 'task_not_found' : state;
}

function checkRelayTaskControl() {
  let req;
  try { req = JSON.parse(fs.readFileSync(RELAY_TASK_CONTROL_FILE, 'utf8')); } catch (_) { return false; }
  if (!req || req.schema !== RELAY_TASK_CONTROL_SCHEMA) return false;
  if (req.pid !== process.pid || req.started_at !== relayStartedAt) return false;
  if (typeof req.id !== 'string' || !req.id || req.id === relayTaskControlHandledId) return false;
  if (typeof req.task_id !== 'string' || !req.task_id || !['pause', 'resume', 'hand_back', 'park', 'unpark'].includes(req.action)) return false;
  relayTaskControlHandledId = req.id;
  const request = { id: req.id, task_id: req.task_id, action: req.action };
  if (relayHandBack && relayHandBack.scoped) relayHandBack = null;
  const parallel = parallelFixes.get(request.task_id);
  const primary = currentTask && !currentTask.synthetic && currentTask.task_id === request.task_id;
  const parked = parkedTasks.get(request.task_id);
  let state;
  if (parked) {
    state = request.action === 'unpark' ? requestUnpark(parked)
      : request.action === 'hand_back' ? handBackParkedTask(parked) : 'task_parked';
  } else if (request.action === 'unpark') {
    state = 'task_not_found';
  } else if (parallel) {
    if (request.action === 'park') { relayTaskControl = { ...request, state: 'unsupported' }; return true; }
    state = request.action === 'pause' ? freezeParallelFix(parallel)
      : request.action === 'resume' ? resumeParallelFix(parallel) : handBackParallelFix(parallel);
  } else if (primary) {
    state = applyPrimaryTaskControl(request);
  } else {
    state = 'task_not_found';
  }
  relayTaskControl = { ...request, state };
  console.log(`Task control: ${request.action} ${request.task_id}: ${state}.`);
  return true;
}

function checkRelayPermit() {
  let permit;
  try { permit = JSON.parse(fs.readFileSync(RELAY_PERMIT_FILE, 'utf8')); } catch (_) { return false; }
  if (!permit || permit.schema !== RELAY_PERMIT_SCHEMA) return false;
  if (permit.pid !== process.pid || permit.started_at !== relayStartedAt) return false;
  if (typeof permit.id !== 'string' || !permit.id || permit.id === relayPermitHandledId) return false;
  relayPermitHandledId = permit.id;
  if (!batch.grantPermit()) {
    console.log('Permit ignored: this run has no HIVE_MAX_NEW_TASKS cap or HIVE_FIX_ONLY to lift.');
    return true;
  }
  console.log(`Permit: one more new task allowed (cap now ${batch.effectiveMax()}); asking for work again.`);
  return true;
}

function checkRelayControl() {
  const request = readRelayControlRequest();
  const directive = request && RELAY_CONTROL_HOLDING.has(request.directive) ? request.directive : null;
  let changed = checkRelayPermit();
  if (checkRelayIntake()) changed = true;
  if (checkRelayTaskControl()) changed = true;
  // A pause outlives nothing: a task that ended or changed takes it along.
  if (heldPause() && !pausedTaskIsCurrent()) { thawAgent(); changed = true; }
  const drained = directive !== null;
  if (drained !== relayDrained) {
    relayDrained = drained;
    changed = true;
    if (directive === 'drain') {
      console.log(currentTask
        ? 'Drain requested: finishing the current task, then taking no new work until `hivectl relay resume`.'
        : 'Drain requested: taking no new work until `hivectl relay resume`.');
    } else if (!drained) {
      console.log('Drain lifted: asking for work again.');
    }
  }
  if (directive !== relayControlDirective) {
    relayControlDirective = directive;
    changed = true;
    if (directive !== 'pause') { pauseError = null; pauseFailedRequest = null; }
  }
  if (directive === 'pause') {
    if (heldPause() && heldPause().scoped) heldPause().scoped = false;
    if (currentTask && !heldPause() && pauseFailedRequest !== request.requested_at) {
      if (pauseCurrentTask()) {
        pauseFailedRequest = null;
      } else {
        pauseFailedRequest = request.requested_at;
      }
      changed = true;
    }
  } else if (heldPause() && !heldPause().scoped && directive !== 'hand_back') {
    // A hand-back thaws the agent itself; it must not report a resume first.
    resumePausedTask();
    changed = true;
  }
  if (directive === 'hand_back' && (!relayHandBack || relayHandBack.requested_at !== request.requested_at)) {
    handBackCurrentTask(request.requested_at);
    changed = true;
  }
  if (directive !== 'hand_back' && relayHandBack && !relayHandBack.scoped) { relayHandBack = null; changed = true; }
  if (!changed) return;
  writeRelayStatus();
  if (!drained && !currentTask && !cliReadyFailed && !shuttingDown && hubs.length > 0) {
    requestWork(hubs[activeHubIndex] || hubs[0], 'relay_resumed');
  }
}

// The quota reading the guard decides on, for the status file (#24846 H6):
// source is `file` for an explicit reading, `automatic` for the published one
// and `unprovisioned` when there is none; left_percent is the lowest remaining
// window that applies to this model and reserve_percent that window's reserve,
// both null unless the reading is fresh. Cached so status writes stay cheap.
function relayQuotaStatus() {
  const now = Date.now();
  if (relayQuotaStatusCache && now - relayQuotaStatusCache.at < RELAY_QUOTA_STATUS_CACHE_MS) return relayQuotaStatusCache.value;
  const value = { source: 'unprovisioned', left_percent: null, reserve_percent: null };
  try {
    if (QUOTA_GUARD_MODE !== 'off') {
      const reading = readContributorQuotaReading();
      if (reading && reading.state !== 'unprovisioned') {
        value.source = (QUOTA_READING_JSON || QUOTA_READING_FILE) ? 'file' : 'automatic';
        if (reading.state === 'available') {
          for (const window of (reading.limits || [])) {
            if (!quotaWindowAppliesToModel(window)) continue;
            const remaining = Number(window.pct_remaining ?? window.remaining_pct);
            if (!Number.isFinite(remaining)) continue;
            if (value.left_percent === null || remaining < value.left_percent) {
              value.left_percent = remaining;
              value.reserve_percent = quotaWindowReserve((window.kind || '').toString());
            }
          }
        }
      }
    }
  } catch (_) { /* a status write must never fail on the reading */ }
  relayQuotaStatusCache = { at: now, value };
  return value;
}

// relayTaskTable lists every task this relay holds, keyed by task id (#24846
// H13): the primary task and each parallel fix session, with whether it runs
// or is frozen. current_task stays in the status file for older readers.
function statusTaskID(task) {
  return task && typeof task.task_id === 'string' && task.task_id.length <= 256 && !/\s/.test(task.task_id) ? task.task_id : null;
}

function relayTaskTable() {
  const rows = [];
  const row = (task, hub, role, startedAt, held) => ({
    task_id: statusTaskID(task),
    role,
    hive: hub ? canonicalHiveID(hub.sourceURL) : null,
    repository: currentTaskRepository(task),
    issue: Number.isSafeInteger(task.number) ? task.number : null,
    started_at: startedAt,
    state: held ? 'paused' : 'running',
    paused_at: held ? held.paused_at : null,
    hold_deadline: held ? held.hold_deadline : null,
  });
  if (currentTask && !currentTask.synthetic) {
    rows.push(row(currentTask, currentTask._hub, 'primary', currentTaskStartedAt || new Date().toISOString(),
      pausedTaskIsCurrent() ? heldPause() : null));
  }
  for (const entry of parallelFixes.values()) {
    rows.push(row(entry.task, entry.hub, 'parallel_fix', new Date(entry.startedAt).toISOString(), pausedTasks.get(entry.task.task_id)));
  }
  for (const record of parkedTasks.values()) {
    rows.push({ ...row(record.task, record.hub, 'primary', record.started_at, record.held), state: 'parked' });
  }
  return rows.filter(r => r.task_id);
}

function writeRelayStatus() {
  let temporary;
  try {
    const now = new Date().toISOString();
    const taskHub = currentTask && currentTask._hub;
    const repository = currentTaskRepository(currentTask);
    const draining = !!currentTask && !!taskHub &&
      (!hubs.includes(taskHub) || taskHub.disabled ||
        (taskHub.repoScope !== null && (!repository || !taskHub.repoScope.includes(repository))));
    const status = {
      pid: process.pid, started_at: relayStartedAt, session: relaySession,
      contributor_protocol_version: RELAY_PROTOCOL_VERSION,
      quota: relayQuotaStatus(),
      commons_strategy: commonsStrategy,
      adopted_scope_version: adoptedScopeVersion, adopted_at: adoptedAt,
      subscriptions: hubs.map(hub => {
        const readiness = relayReadiness(hub);
        if (hub.statusReadiness !== readiness || hub.statusAckVersion !== hub.scopeAckVersion ||
            hub.statusScopeVersion !== hub.scopeVersion) {
          hub.statusObservedAt = now;
          hub.statusReadiness = readiness;
          hub.statusAckVersion = hub.scopeAckVersion;
          hub.statusScopeVersion = hub.scopeVersion;
        }
        return {
          hive: canonicalHiveID(hub.sourceURL), readiness,
          acknowledged_scope_version: hub.scopeAckVersion,
          observed_at: hub.statusObservedAt,
          queue_state: hubQueueState(hub),
          filtered: hub.noWorkState ? (hub.noWorkFiltered || null) : null,
          actionable_items: hubActionableItems(hub),
          share: hub.share,
          // #24846 H12: the longest the hive holds a paused task for this relay,
          // in seconds. 0 means the hive refuses pauses or is not connected.
          pause_max_hold_s: hubAdvertises(hub, 'task_pause_v1') && Number.isSafeInteger(hub.taskPauseMaxHoldS) ? hub.taskPauseMaxHoldS : 0,
        };
      }),
      current_task: currentTask && !currentTask.synthetic ? {
        hive: taskHub ? canonicalHiveID(taskHub.sourceURL) : null,
        repository, task_id: typeof currentTask.task_id === 'string' &&
          currentTask.task_id.length <= 256 && !/\s/.test(currentTask.task_id) ? currentTask.task_id : null,
        issue: Number.isSafeInteger(currentTask.number) ? currentTask.number : null,
        started_at: currentTaskStartedAt || now, draining,
        // hivecommons/hive#24535: set while `hivectl relay pause` holds the
        // agent frozen; hold_deadline when the hive told us its maximum hold.
        paused_at: pausedTaskIsCurrent() ? heldPause().paused_at : null,
        hold_deadline: pausedTaskIsCurrent() ? heldPause().hold_deadline : null,
      } : null,
      tasks: relayTaskTable(),
      idle_reason: relayIdleReason(),
      quota_hold_reason: relayQuotaHeld() ? relayQuotaHoldReason() : null,
      login_hold: loginHoldActive() ? {
        reason: LOGIN_EXPIRED_REASON, login: expiredLoginKind(), backend: BACKEND,
        since: new Date(aiLoginHoldActive() ? loginHoldSince : githubLoginHoldSince).toISOString(),
      } : null,
      drain: relayDrained,
      control: relayControlDirective,
      pause_error: pauseError,
      hand_back: relayHandBack ? { ...relayHandBack, scoped: undefined } : null,
      task_control: relayTaskControl ? { ...relayTaskControl } : null,
      intake: relayIntakeId ? { id: relayIntakeId, all: relayIntakeAll, hives: [...relayIntakeHives] } : null,
      batch: batch.enabled() ? {
        max_new_tasks: BATCH_CONFIG.maxNewTasks,
        effective_max_new_tasks: batch.effectiveMax(),
        new_tasks: batch.newTaskCount(),
        permits: batch.permitCount(),
        permit_id: relayPermitHandledId,
        fix_only: batch.fixOnly(),
      } : null,
      cli_reason: cliNotReadyReason,
      queue_state: relayQueueState(),
    };
    fs.mkdirSync(path.dirname(RELAY_STATUS_FILE), { recursive: true, mode: 0o700 });
    temporary = `${RELAY_STATUS_FILE}.${process.pid}.${randomUUID()}.tmp`;
    fs.writeFileSync(temporary, JSON.stringify(status, null, 2) + '\n', { flag: 'wx', mode: 0o600 });
    fs.renameSync(temporary, RELAY_STATUS_FILE);
  } catch (e) {
    if (temporary) { try { fs.unlinkSync(temporary); } catch (_) {} }
    console.error(`WARNING: could not write relay status file ${RELAY_STATUS_FILE}: ${e.message}`);
  }
  // Every quota hold transition already ends here (it changes relayReadiness),
  // so this is the one place the hub is told — see reportQuotaHold.
  reportQuotaHoldToHubs();
  reportLoginHoldToHubs();
  // Every currentTask transition (assign, complete, fail, revoke) ends here
  // too, so the same holds for busy_elsewhere — see reportBusyElsewhere.
  reportBusyElsewhereToHubs();
  publishQueueRow();
}

// ── Quota hold report (quota_hold_v1) ────────────────────────────────────────
// While the quota guard (#6951) or the provider quota hold (#6541) is holding,
// this relay withholds `ready` and declines pushed work, but its socket stays
// up and heartbeats. A hub counting connected relays as contributor-first
// cover (RoleCoverage) could not tell, so it withheld the resident agent's
// kicks for a lane nobody was working. Tell each hub that advertises
// quota_hold_v1 when the hold starts and ends; a hub without the token never
// sees the frame, and keeps today's reading.
function relayQuotaHeld() {
  return contributorQuotaPaused || quotaHoldActive();
}

function relayQuotaHoldReason() {
  if (!contributorQuotaPaused) return 'provider_quota';
  if (contributorQuotaHoldDecisionReason === relayBudget.BUDGET_HOLD_REASON) return relayBudget.BUDGET_HOLD_REASON;
  return contributorQuotaHoldDecisionReason === QUOTA_UNMEASURABLE_REASON ? QUOTA_UNMEASURABLE_REASON : 'quota_guard';
}

function reportQuotaHold(hub) {
  if (!hub || !hub.authenticated || hub.disabled) return;
  if (!Array.isArray(hub.serverCapabilities) || !hub.serverCapabilities.includes('quota_hold_v1')) return;
  const held = relayQuotaHeld();
  if (held === hub.quotaHoldSent) return;
  if (!hub.ws || hub.ws.readyState !== WebSocket.OPEN) return;
  hub.quotaHoldSent = held;
  sendTo(hub, held
    ? { type: 'quota_hold', seq: nextSeq(), state: 'held', reason: relayQuotaHoldReason() }
    : { type: 'quota_hold', seq: nextSeq(), state: 'released' });
}

function reportQuotaHoldToHubs() {
  for (const hub of hubs) reportQuotaHold(hub);
}

// ── Login hold report (login_hold_v1, hivecommons/hive#24538) ────────────────
// The expired-login hold withholds `ready` the same way, so the hub is told
// with the same kind of frame: sent once per transition per connection and
// restated after auth_ok. A hub without login_hold_v1 never sees it.
const LOGIN_EXPIRED_REASON = 'login_expired';
const LOGIN_KIND_AI_TOOL = 'ai_tool';
const LOGIN_KIND_GITHUB = 'github';

function reportLoginHold(hub) {
  if (!hub || !hub.authenticated || hub.disabled) return;
  if (!Array.isArray(hub.serverCapabilities) || !hub.serverCapabilities.includes('login_hold_v1')) return;
  // loginHoldSent is '' when the hub was last told nothing or a release, else
  // the login it was told is expired; a change of login is a new transition.
  const login = loginHoldActive() ? expiredLoginKind() : '';
  if (login === (hub.loginHoldSent || '')) return;
  if (!hub.ws || hub.ws.readyState !== WebSocket.OPEN) return;
  hub.loginHoldSent = login;
  sendTo(hub, login
    ? { type: 'login_hold', seq: nextSeq(), state: 'held', login, backend: BACKEND }
    : { type: 'login_hold', seq: nextSeq(), state: 'released' });
}

function reportLoginHoldToHubs() {
  for (const hub of hubs) reportLoginHold(hub);
}

// ── Busy on another hive (busy_elsewhere_v1) ─────────────────────────────────
// A relay subscribed to several hives works one primary task at a time. While
// that task belongs to hive B, hive A still sees a connected relay that
// heartbeats, holds its "Acting as" role and has been refused nothing, so A's
// contributor-first gate (RoleCoverage) counted it as covering A's lane and
// withheld A's resident agent while nobody worked that lane. Tell every OTHER
// hub that advertises busy_elsewhere_v1 when such a task starts and when it
// ends; a hub without the token never sees the frame, and keeps today's
// reading. The frame carries only when the other task started — never which
// hive, repository or issue — so one hive learns nothing about another's work.
// The local review cycle belongs to no hub and is not reported.
function busyElsewhereFor(hub) {
  if (!currentTask || isLocalOnlyTask(currentTask)) return false;
  const owner = currentTask._hub;
  return !!owner && owner !== hub;
}

function reportBusyElsewhere(hub) {
  if (!hub || !hub.authenticated || hub.disabled) return;
  if (!Array.isArray(hub.serverCapabilities) || !hub.serverCapabilities.includes('busy_elsewhere_v1')) return;
  const busy = busyElsewhereFor(hub);
  if (busy === hub.busyElsewhereSent) return;
  if (!hub.ws || hub.ws.readyState !== WebSocket.OPEN) return;
  hub.busyElsewhereSent = busy;
  sendTo(hub, busy
    ? { type: 'busy_elsewhere', seq: nextSeq(), state: 'busy', since: currentTaskStartedAt || new Date().toISOString() }
    : { type: 'busy_elsewhere', seq: nextSeq(), state: 'clear' });
}

function reportBusyElsewhereToHubs() {
  for (const hub of hubs) reportBusyElsewhere(hub);
}

// ── Console diagnostics transport (#22607) ──────────────────────────────────
// Forwards the sanitized console capture (#22606) to each hive over its own
// authenticated socket; see lib/contributor-console-transport.js for the
// protocol, routing and bounds. The context below is read when a line is
// PRINTED, so a line keeps the hive and task it was printed for however late
// it is uploaded. consoleHubContext is set while one hub's socket events run.
const consoleTransportLib = require('./lib/contributor-console-transport.js');
const CONSOLE_WS_BUFFER_LIMIT = 256 * 1024;
const CONSOLE_TICK_MS = 1000;
let consoleTransport = null;
let consoleLauncherReader = null;
let consoleTickTimer = null;
let consoleHubContext = null;
let consoleStartupPhase = true;

function consoleContext() {
  const ctx = {};
  const hubIdx = consoleHubContext ? hubs.indexOf(consoleHubContext) : -1;
  if (hubIdx >= 0) ctx.hub = hubIdx;
  const task = currentTask && !isLocalOnlyTask(currentTask) ? currentTask : null;
  if (task) {
    const taskHub = hubs.indexOf(task._hub || hubs[activeHubIndex]);
    // A line printed while handling another hub's socket is not this task's.
    if (taskHub >= 0 && (hubIdx < 0 || hubIdx === taskHub)) {
      ctx.taskHub = taskHub;
      ctx.task = task.task_id;
      if (Number.isSafeInteger(task.task_gen)) ctx.gen = task.task_gen;
    }
  }
  if (consoleStartupPhase) ctx.startup = true;
  return ctx;
}

function inConsoleHub(hub, fn) {
  const prev = consoleHubContext;
  consoleHubContext = hub;
  try { return fn(); } finally { consoleHubContext = prev; }
}

function consoleHubSocketOpen(hub) {
  return !!(hub && hub.authenticated && hub.ws && hub.ws.readyState === WebSocket.OPEN);
}

function consoleSendRaw(hub, frame) {
  if (!consoleHubSocketOpen(hub)) return false;
  try { hub.ws.send(JSON.stringify(frame)); return true; } catch (_) { return false; }
}

function startConsoleTransport(consent) {
  if (consoleTransport) return consoleTransport;
  consoleTransport = consoleTransportLib.createConsoleTransport({
    hubs: hubs.map((hub, i) => ({ consent: !!consent[i] && !hub.disabled, markers: consoleTransportLib.hubMarkers(hub.url, hub.hiveName) })),
    relayStart: relaySession,
    send: (i, frame) => consoleSendRaw(hubs[i], frame),
    notice: (msg) => console.log(msg),
  });
  if (consent.some(Boolean)) {
    consoleLauncherReader = consoleTransportLib.createLauncherReader(
      process.env.HIVE_CONSOLE_LAUNCHER_SPOOL_FILE || path.join(CONTRIBUTOR_CONFIG_DIR, 'contributor-console-launcher.jsonl'),
      { onRecord: (rec) => consoleTransport.route(rec) });
  }
  consoleTickTimer = setInterval(consoleTick, CONSOLE_TICK_MS);
  if (typeof consoleTickTimer.unref === 'function') consoleTickTimer.unref();
  return consoleTransport;
}

function consoleTick() {
  if (!consoleTransport || shuttingDown) return;
  try {
    if (consoleLauncherReader) consoleLauncherReader.poll();
    consoleTransport.tick((i) => consoleHubSocketOpen(hubs[i]) && hubs[i].ws.bufferedAmount < CONSOLE_WS_BUFFER_LIMIT);
  } catch (_) { /* diagnostics never stop the relay */ }
}

function consoleOnAuthenticated(hub) {
  consoleStartupPhase = false;
  if (!consoleTransport) return;
  const i = hubs.indexOf(hub);
  if (i < 0) return;
  const frames = consoleTransport.onAuthenticated(i, {
    serverCapabilities: hub.serverCapabilities,
    maxFrameBytes: hub.maxFrameBytes,
    url: hub.url,
    hiveName: hub.hiveName,
  });
  for (const frame of frames) consoleSendRaw(hub, { ...frame, seq: nextSeq() });
}

function consoleOnDisconnected(hub) {
  if (!consoleTransport) return;
  const i = hubs.indexOf(hub);
  if (i >= 0) consoleTransport.onDisconnected(i);
}

let progressInterval = null;
let verdictWatchInterval = null;
let verdictFastPathLine = null;
let tokenExpiresAt = null;
// tokenRefreshFailedAt records when the hub last told us a mid-task re-mint
// FAILED (a token_refresh_failed, kubestellar/hive#5447). Null means "no known
// refresh problem"; a successful token_refresh clears it, because a fresh
// credential resolves the condition. It exists so the expiry warning below can
// distinguish "the hub is quiet and our clock may simply be off" from "the hub
// told us it could not renew this credential", which is the difference between a
// guess and a diagnosis.
let tokenRefreshFailedAt = null;

// TOKEN_EXPIRY_WARN_MS is how far ahead of expiry the relay starts warning. It
// is one full progress interval plus a margin, so a task that is about to lose
// push access says so at least one tick BEFORE the first push can fail, rather
// than reporting it afterwards.
const TOKEN_EXPIRY_WARN_MS = 5 * 60 * 1000;
// TOKEN_EXPIRY_WARN_INTERVAL_MS throttles the warning so a long task past expiry
// logs periodically instead of on every single progress tick.
const TOKEN_EXPIRY_WARN_INTERVAL_MS = 10 * 60 * 1000;
let lastTokenExpiryWarnAt = 0;

// tokenLifetimeStatus turns the hub-supplied token_expires_at into the relay's
// own read of its credential: how long is left, whether we are inside the warning
// window, and whether the hub has reported a failed renewal.
//
// It is PURE and clock-injectable so the expiry logic can be tested without
// waiting an hour, and it deliberately reports rather than decides — see
// warnOnTokenExpiry() for why this only ever warns.
function tokenLifetimeStatus(now = Date.now()) {
  if (!tokenExpiresAt) {
    return { known: false, expired: false, expiring: false, remainingMs: null, refreshFailed: tokenRefreshFailedAt !== null };
  }
  const remainingMs = tokenExpiresAt - now;
  return {
    known: true,
    expired: remainingMs <= 0,
    expiring: remainingMs <= TOKEN_EXPIRY_WARN_MS,
    remainingMs,
    refreshFailed: tokenRefreshFailedAt !== null,
  };
}

function formatDuration(ms) {
  const abs = Math.abs(ms);
  const mins = Math.floor(abs / 60000);
  const secs = Math.floor((abs % 60000) / 1000);
  return mins > 0 ? `${mins}m${secs}s` : `${secs}s`;
}

// warnOnTokenExpiry logs — and ONLY logs — when the task's credential is at or
// past its advertised expiry (kubestellar/hive#5447).
//
// It does NOT refuse the push, and that is deliberate. The relay's clock and the
// hub's are independent; tokenExpiresAt is the HUB's wall-clock stamp read on the
// relay's, so a machine with a few minutes of skew would refuse work on a
// perfectly valid credential. Refusing on a bad clock is strictly worse than
// today's behaviour, where the token simply works. The authority on whether a
// token is good remains GitHub's answer to the actual call; this turns the
// resulting failure from an unexplained auth error into a named, already-logged
// condition — which is the whole point of the issue.
//
// Throttled, and never touches the token itself.
function warnOnTokenExpiry(now = Date.now()) {
  const status = tokenLifetimeStatus(now);
  if (!status.known || !status.expiring) return null;
  if (now - lastTokenExpiryWarnAt < TOKEN_EXPIRY_WARN_INTERVAL_MS) return null;
  lastTokenExpiryWarnAt = now;
  const cause = status.refreshFailed
    ? ' — the hub reported that it could not renew this credential, so pushes may fail with a generic auth error'
    : '';
  const msg = status.expired
    ? `GitHub token expired ${formatDuration(status.remainingMs)} ago${cause}`
    : `GitHub token expires in ${formatDuration(status.remainingMs)}${cause}`;
  console.warn(msg);
  return msg;
}

// ── Broad personal token warning (hivecommons/hive#18238) ───────────────────
// The agent this relay runs can read the contributor's personal GitHub token,
// and every task feeds it text written by other people. A classic token with
// the full `repo` scope can push to EVERY repository the contributor can write
// to, so a leaked one reaches far past their hive forks. The relay says so at
// start. It no longer recommends a fine-grained token: one covers a single
// owner, so a token limited to the contributor's forks cannot open the pull
// request on the upstream repository, and every task fails at the end
// (hivecommons/hive#19145). A relay started with a fine-grained token is
// warned instead. Warn-only: refusing would stop every existing contributor
// at once.

// parseOAuthScopes pulls the scope list out of `gh api --include` output. A
// fine-grained token has no X-OAuth-Scopes header, so this returns null.
function parseOAuthScopes(output) {
  const m = /^x-oauth-scopes:[ \t]*(.*)$/im.exec(String(output || ''));
  if (!m) return null;
  return m[1].split(',').map(s => s.trim()).filter(Boolean);
}

// broadTokenScopeWarning is PURE: given the token's scopes (null for a
// fine-grained token, which sends no X-OAuth-Scopes header), the message to
// log, or null for a classic token without the full `repo` scope.
function broadTokenScopeWarning(scopes) {
  if (scopes === null) {
    return 'WARNING: your personal GitHub token is fine-grained. It cannot open pull requests on upstream ' +
      'repositories owned by someone else, so tasks there end without a pull request. Use a classic token ' +
      '(`gh auth login`, then `just contribute-setup <backend>`). See hivecommons/hive#19145.';
  }
  if (!Array.isArray(scopes) || !scopes.includes('repo')) return null;
  return 'WARNING: your personal GitHub token has the full `repo` scope, and the agent this relay runs can read it. ' +
    'A leaked copy could push to every repository you can write to, not only your hive forks. ' +
    'Do not swap it for a fine-grained token: one cannot open pull requests on upstream repositories, so every task ' +
    'would fail. Narrowing this token is tracked in hivecommons/hive#19145 (see also #18238).';
}

function probePersonalTokenScopes() {
  const out = execFileSync('gh', ['api', '--include', '/user'], {
    encoding: 'utf8',
    timeout: 10000,
    stdio: ['ignore', 'pipe', 'ignore'],
  });
  return parseOAuthScopes(out);
}

// warnOnBroadPersonalToken runs once at start, before the hub can hand the
// relay a per-task token, so the credential it inspects is the personal one.
// Best-effort: any probe failure is silent and never stops the relay.
function warnOnBroadPersonalToken(probe = probePersonalTokenScopes, env = process.env) {
  if (!env.GH_TOKEN && !env.GITHUB_TOKEN) return null;
  let scopes;
  try { scopes = probe(); } catch (_) { return null; }
  const msg = broadTokenScopeWarning(scopes);
  if (msg) console.warn(msg);
  return msg;
}

// ── Workflow scope and fork sync (hivecommons/hive#23930) ───────────────────
// A branch based on current upstream carries every workflow-file change the
// contributor's fork lacks, and GitHub refuses to push it without the token's
// `workflow` scope. The relay keeps the fork's base branch current before each
// task (prepareForkForTask) and finds out at start whether the token
// has the scope, so the answer comes before the work, not after it. The scope
// stays optional: it widens a broad token further (#18238), and a token without
// it still works whenever the fork is current.
const WORKFLOW_SCOPE_FIX = 'gh auth refresh -h github.com -s workflow';

// personalTokenScopes is the start probe's answer: undefined when nothing was
// probed (or the probe failed), null for a fine-grained token, otherwise the
// classic token's scopes.
let personalTokenScopes;

// tokenCanUpdateWorkflows is PURE: true or false for a classic token's scopes,
// undefined when they are unknown (a fine-grained token sends none).
function tokenCanUpdateWorkflows(scopes) {
  return Array.isArray(scopes) ? scopes.includes('workflow') : undefined;
}

// workflowScopeWarning is PURE: the start warning for a classic token without
// the `workflow` scope, or null.
function workflowScopeWarning(scopes) {
  if (tokenCanUpdateWorkflows(scopes) !== false) return null;
  return 'WARNING: your personal GitHub token has no `workflow` scope. When your fork of a repository is behind ' +
    'and upstream has changed a file under .github/workflows/, GitHub refuses to sync the fork or push a branch to it ' +
    'with this token, and tasks in that repository end without a pull request. To keep forks current automatically, ' +
    `run: ${WORKFLOW_SCOPE_FIX} (see hivecommons/hive#23930).`;
}

// checkPersonalTokenAtStart probes the personal token once at start and logs
// both warnings: the broad `repo` scope (#18238) and the missing `workflow`
// scope (#23930). The scopes it finds are kept for detectCapabilities, which
// reports can_update_workflows to the hub. Best-effort, like the broad check.
function checkPersonalTokenAtStart(probe = probePersonalTokenScopes, env = process.env) {
  personalTokenScopes = undefined;
  if (!env.GH_TOKEN && !env.GITHUB_TOKEN) return { broad: null, workflow: null };
  let scopes;
  try { scopes = probe(); } catch (_) { return { broad: null, workflow: null }; }
  personalTokenScopes = scopes;
  const broad = warnOnBroadPersonalToken(() => scopes, env);
  const workflow = workflowScopeWarning(scopes);
  if (workflow) console.warn(workflow);
  return { broad, workflow };
}

const FORK_SYNC_TIMEOUT_MS = 30000;
const FORK_SYNC_LOGIN_RE = /^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$/;
const FORK_SYNC_REPO_RE = /^([A-Za-z0-9][A-Za-z0-9-]{0,38})\/([A-Za-z0-9._-]{1,100})$/;
const FORK_SYNC_BRANCH_RE = /^[A-Za-z0-9._/-]{1,200}$/;

function forkSyncBranchOK(branch) {
  return typeof branch === 'string' && FORK_SYNC_BRANCH_RE.test(branch) &&
    !branch.includes('..') && !branch.startsWith('/') && !branch.endsWith('/');
}

// forkSyncPlan is PURE: which fork and branch to sync before this task, or
// null when there is nothing to sync. Only an issue task the hub marked
// push_to_fork (the contributor cannot push upstream, so the agent pushes to
// its fork) is synced; an older hub sends no mark and gets today's behaviour.
// base is empty when the hub resolved none; the fork's parent's default branch
// is used then.
function forkSyncPlan(task, login = CONTRIBUTOR_LOGIN) {
  if (!task || task.push_to_fork !== true) return null;
  if (task.forge && task.forge !== 'github') return null;
  if (task.kind && task.kind !== 'issue') return null;
  login = String(login || '').trim();
  if (!FORK_SYNC_LOGIN_RE.test(login)) return null;
  const m = FORK_SYNC_REPO_RE.exec(String(task.repo || ''));
  if (!m || m[1].toLowerCase() === login.toLowerCase()) return null;
  const base = String(task.base_branch || '').trim();
  if (base && !forkSyncBranchOK(base)) return null;
  return { repo: task.repo, upstreamOwner: m[1], fork: `${login}/${m[2]}`, base };
}

// ghAPIForForkSync runs one `gh api` call with the relay's own credential (the
// contributor's personal token, which owns the fork) and answers
// { ok, status, body, message }. Callback-style so a caller's continuation runs
// in the same turn when the call answers at once.
function ghAPIForForkSync(args, cb) {
  try {
    execFile('gh', ['api', ...args], { encoding: 'utf8', timeout: FORK_SYNC_TIMEOUT_MS }, (err, stdout, stderr) => {
      let body = null;
      try { body = stdout ? JSON.parse(stdout) : null; } catch (_) { body = null; }
      const m = /\(HTTP (\d{3})\)/.exec(String(stderr || ''));
      const status = m ? Number(m[1]) : (err ? 0 : 200);
      const message = (body && typeof body.message === 'string' && body.message) ||
        String(stderr || (err && err.message) || '').trim();
      const res = { ok: !err, status, body, message: oneLine(message, 300) };
      noteGitHubAPIResult(res);
      cb(res);
    });
  } catch (e) {
    cb({ ok: false, status: 0, body: null, message: oneLine(e.message, 300) });
  }
}

function oneLine(text, max) {
  const s = String(text || '').replace(/\s+/g, ' ').trim();
  return s.length > max ? `${s.slice(0, max - 1)}…` : s;
}

// isWorkflowScopeRefusal reports whether a refused sync is GitHub refusing it
// for the missing `workflow` scope: its message must name workflows. A bare
// 403 or 422 is not enough, even for a token the start probe found without the
// scope: a rate limit, SSO enforcement or a branch validation error answers
// the same way, and must not end the task with a reason that books a push hold.
function isWorkflowScopeRefusal(result) {
  if (!result || result.ok) return false;
  return /\bworkflows?\b/i.test(result.message || '');
}

// syncContributorFork brings the contributor's fork's copy of the task's base
// branch up to upstream with GitHub's sync API (POST merge-upstream, as `gh repo
// sync` does), and calls done with one outcome:
//   skipped          nothing to sync (forkSyncPlan answered null)
//   no_fork          the contributor has no fork of the repository yet
//   not_a_fork       <login>/<name> exists but is not a fork of the repository
//   no_branch        the fork has no such branch
//   up_to_date       the fork's branch already matches upstream
//   fast_forwarded   the fork's branch was fast-forwarded to upstream
//   diverged         the fork's branch has commits of its own; left untouched
//   workflow_refused GitHub refused the sync for the missing workflow scope
//   failed           anything else; the task goes ahead as before
// A diverged branch is never overwritten: it is compared first and only a
// branch with no commits of its own is synced.
function syncContributorFork(task, done, api = ghAPIForForkSync, login = CONTRIBUTOR_LOGIN) {
  const plan = forkSyncPlan(task, login);
  if (!plan) { done({ outcome: 'skipped' }); return; }
  const finish = (outcome, extra = {}) => done({ outcome, ...plan, ...extra });
  api([`repos/${plan.fork}`], (r) => {
    if (!r.ok || !r.body) { finish(r.status === 404 ? 'no_fork' : 'failed', { message: r.message }); return; }
    const parent = r.body.parent || {};
    if (!r.body.fork || String(parent.full_name || '').toLowerCase() !== plan.repo.toLowerCase()) {
      finish('not_a_fork');
      return;
    }
    const base = plan.base || String(parent.default_branch || '');
    if (!forkSyncBranchOK(base)) { finish('failed', { message: 'no base branch to sync' }); return; }
    plan.base = base;
    api([`repos/${plan.fork}/compare/${plan.upstreamOwner}:${base}...${base}?per_page=1`], (c) => {
      if (!c.ok || !c.body) { finish(c.status === 404 ? 'no_branch' : 'failed', { message: c.message }); return; }
      const ahead = Number(c.body.ahead_by) || 0;
      const behind = Number(c.body.behind_by) || 0;
      if (ahead > 0) { finish('diverged', { ahead, behind }); return; }
      if (behind === 0) { finish('up_to_date', { behind }); return; }
      api(['-X', 'POST', `repos/${plan.fork}/merge-upstream`, '-f', `branch=${base}`], (s) => {
        if (s.ok) {
          finish(s.body && s.body.merge_type === 'none' ? 'up_to_date' : 'fast_forwarded', { behind });
          return;
        }
        if (isWorkflowScopeRefusal(s)) { finish('workflow_refused', { behind, message: s.message }); return; }
        finish(s.status === 409 ? 'diverged' : 'failed', { behind, message: s.message });
      });
    });
  });
}

// forkSyncRefusalReason is the task_failed reason for a sync refused for the
// workflow scope. It states a push to the fork that cannot be made for the
// missing scope, which is what the hub's push hold reads
// (classifyContributorForkPushFailure), and carries GitHub's own text.
function forkSyncRefusalReason(r) {
  return `cannot push to fork ${r.fork}: the token lacks the workflow scope, and GitHub refused to sync the ` +
    `fork's ${r.base} branch (${r.behind || 0} commits behind ${r.repo}) before the agent started` +
    `${r.message ? ` (GitHub: ${r.message})` : ''}. Run ${WORKFLOW_SCOPE_FIX}, or press Sync fork on the fork's GitHub page.`;
}

// prepareForkForTask runs the sync for the task just accepted and then calls
// next. A sync refused for the workflow scope ends the task as an environment
// failure instead, before the agent spends a run on a branch it cannot push.
// Every other outcome is logged and the task goes ahead as before.
function prepareForkForTask(task, next, api = ghAPIForForkSync) {
  syncContributorFork(task, (r) => {
    const label = `${r.fork || ''}${r.base ? ` ${r.base}` : ''}`;
    switch (r.outcome) {
      case 'skipped': break;
      case 'up_to_date': console.log(`Fork ${label} is up to date with ${r.repo}`); break;
      case 'fast_forwarded': console.log(`Fork ${label} synced with ${r.repo} (${r.behind} commits fast-forwarded) before the task (#23930)`); break;
      case 'no_fork': console.log(`No fork ${r.fork} yet; the agent creates it from current ${r.repo}`); break;
      case 'not_a_fork': console.warn(`${r.fork} is not a fork of ${r.repo}; not syncing it`); break;
      case 'no_branch': console.log(`Fork ${r.fork} has no ${r.base} branch; nothing to sync`); break;
      case 'diverged':
        console.warn(`Fork ${label} has commits of its own${r.ahead ? ` (${r.ahead} ahead, ${r.behind} behind)` : ''}; ` +
          `not syncing it with ${r.repo}. Bring it up to date yourself if a push to it is refused.`);
        break;
      case 'workflow_refused': {
        const reason = forkSyncRefusalReason(r);
        if (currentTask && currentTask.task_id === task.task_id && currentTask.task_gen === task.task_gen) {
          failCurrentTask(reason, { kind: 'environment', failureReason: 'missing_credentials', skipCLI: true, outputTail: [] });
        } else {
          console.warn(`Fork sync refused for ${taskKey(task)}, which is no longer current: ${reason}`);
        }
        return;
      }
      default:
        console.warn(`Could not sync fork ${label} with ${r.repo}${r.message ? `: ${r.message}` : ''}; continuing as before`);
    }
    next();
  }, api);
}

function nextSeq() { return ++seq; }

// ── Quota hold state (kubestellar/hive#6541) ─────────────────────────────────
// quotaHoldUntil is the epoch ms at which this relay may ask for work again; 0
// means not held. quotaHoldReason keeps the provider's own banner line so the
// release log can say what it was waiting on.
let quotaHoldUntil = 0;
let quotaHoldReason = '';
let quotaHoldTimer = null;
let quotaRecoveryRequired = false;
let quotaExhaustedAt = 0;
// How many fallback holds (a refusal with no reset time this relay can use)
// have been entered in a row with no task finished in between. The fallback
// window is fifteen minutes, which is right for the first one: it may be a
// wrong call, and a wrong call should cost minutes. But a provider that is
// still refusing when the window ends costs a real assignment each time, and a
// limit whose reset the relay cannot read (the Claude Code CLI prints a monthly
// spend limit weeks ahead, past the bound the reset parser accepts) would fail
// a task every fifteen minutes until it lifted. So each further refusal doubles
// the window, up to QUOTA_HOLD_MAX_MS, and any task that finishes for a reason
// other than a quota refusal puts it back (noteTaskFinishedForQuotaFallback).
// In process memory, like the hold itself: a restart starts at fifteen minutes.
let quotaFallbackStreak = 0;
const QUOTA_FALLBACK_STREAK_MAX = 30;

// noteTaskFinishedForQuotaFallback is called where a task ends, completed or
// failed. A task that ran to an end while no quota hold is in force is the
// evidence that the provider is serving this account again; a quota refusal
// enters its hold BEFORE it fails the task, so it never counts here.
function noteTaskFinishedForQuotaFallback() {
  if (!quotaHoldActive()) quotaFallbackStreak = 0;
}

function quotaHoldActive() {
  return quotaHoldUntil > Date.now();
}

function formatQuotaHoldRemaining(ms) {
  if (!Number.isFinite(ms)) return 'an unknown duration (until quota recovery is confirmed)';
  const total = Math.max(0, Math.round(ms / 1000));
  const d = Math.floor(total / 86400);
  const h = Math.floor((total % 86400) / 3600);
  const m = Math.floor((total % 3600) / 60);
  const s = total % 60;
  // A weekly limit holds for days. "71h59m30s" makes the operator do the
  // division, and seconds mean nothing at that range.
  if (d > 0) return `${d}d${h}h${m}m`;
  return h > 0 ? `${h}h${m}m${s}s` : (m > 0 ? `${m}m${s}s` : `${s}s`);
}

// formatQuotaHoldDeadline states a release time the way an operator can check
// against any clock: UTC, to the minute. Used for a dated reset, where "in
// 2d23h0m" alone leaves the reader to work out which afternoon that is.
function formatQuotaHoldDeadline(epochMs) {
  return `${new Date(epochMs).toISOString().slice(0, 16).replace('T', ' ')} UTC`;
}

// enterQuotaHold parks the relay until the provider's stated reset.
//
// hint is paneQuotaExhaustion()'s { line, resetMs }. A banner with no parseable
// expiry still gets a hold — the fallback window — because "we know the account
// is out and we know nothing about when" is still a reason not to ask for the
// next task immediately.
//
// headlessQuotaExhaustion()'s hint has the same shape, and for the Claude Code
// CLI's dated limit line also carries calendarReset: the reset is a calendar
// time with a stated zone, possibly days away, and is held to
// QUOTA_HOLD_CALENDAR_MAX_MS instead of the countdown ceiling.
//
// SAID ONCE, AND SAID LOUDLY. Before this, the banner lived only inside the agy
// pane while the relay log said `[environment]`; an operator reading the log had
// no way to learn their provider quota was gone for the next four hours, or that
// switching model/backend was the remedy. This is the only place that
// information surfaces outside the pane.
function enterQuotaHold(hint) {
  const stated = hint && Number.isFinite(hint.resetMs) && hint.resetMs > 0 ? hint.resetMs : null;
  // A dated reset (headlessQuotaExhaustion's calendarReset) may be days away
  // and takes the longer ceiling; see QUOTA_HOLD_CALENDAR_MAX_MS.
  const dated = stated !== null && !!(hint && hint.calendarReset);
  // No usable reset: the fallback window, doubled for each refusal in a row
  // (see quotaFallbackStreak). A repeat banner DURING a hold restates the
  // refusal that hold is already for, so it is sized as that hold was: it is
  // not another refusal and must not double anything.
  const fallbackLevel = quotaHoldActive() ? Math.max(0, quotaFallbackStreak - 1) : quotaFallbackStreak;
  const fallbackMs = Math.min(QUOTA_HOLD_FALLBACK_MS * 2 ** fallbackLevel, QUOTA_HOLD_MAX_MS);
  const holdMs = Math.min(
    stated !== null ? stated + QUOTA_HOLD_GRACE_MS : fallbackMs,
    dated ? QUOTA_HOLD_CALENDAR_MAX_MS : QUOTA_HOLD_MAX_MS
  );
  const requiresRecovery = quotaRecoveryRequired || !!(hint && hint.requiresRecovery);
  const until = requiresRecovery ? Infinity : Date.now() + holdMs;
  // Never SHORTEN a live hold: a second banner arriving mid-hold (a raced tick,
  // or a task that slipped through) restates the same exhaustion, and taking
  // the smaller window would walk the release time backwards on every repeat.
  if (until <= quotaHoldUntil) return;

  quotaHoldUntil = until;
  writeRelayStatus();
  quotaRecoveryRequired = requiresRecovery;
  quotaExhaustedAt = Date.now();
  quotaHoldReason = (hint && hint.line) || 'provider quota exhausted';
  if (stated === null && !requiresRecovery) {
    quotaFallbackStreak = Math.min(fallbackLevel + 1, QUOTA_FALLBACK_STREAK_MAX);
  }
  if (quotaHoldTimer) clearTimeout(quotaHoldTimer);

  console.warn('');
  console.warn('┌─ PROVIDER QUOTA EXHAUSTED ─────────────────────────────────');
  console.warn(`│ ${quotaHoldReason}`);
  console.warn(`│ This is the provider refusing ${BACKEND}, not a fault of this machine.`);
  if (requiresRecovery) {
    console.warn('│ Not asking for work until a fresh quota reading confirms recovery.');
    console.warn('│ The displayed reset time has no established timezone; it is not a release deadline.');
    console.warn('│ Without a quota reader, verify recovery for the configured model, then restart the relay.');
  } else if (dated) {
    // Days, not hours: say the date, and say that nothing is wrong meanwhile,
    // or a relay that sits silent for half a week reads as a relay that hung.
    console.warn(`│ The ${BACKEND} account limit is reached. Not asking the hub for work until ` +
      `${formatQuotaHoldDeadline(until)} (in ${formatQuotaHoldRemaining(holdMs)}), the reset the provider stated.`);
    console.warn('│ The relay stays connected and resumes by itself then. Nothing needs doing until that time.');
    console.warn('│ To work sooner: switch AGENT_MODEL/AGENT_BACKEND, or upgrade the plan. If the limit lifts early, restart the relay.');
  } else {
    console.warn(`│ Not asking the hub for work for ${formatQuotaHoldRemaining(holdMs)}` +
      `${stated === null ? ' (the provider stated no reset time this relay can use, so it will try again then)' : ' (the reset the provider stated)'}.`);
    if (stated === null) {
      const ceiling = formatQuotaHoldRemaining(QUOTA_HOLD_MAX_MS);
      console.warn(fallbackLevel > 0
        ? `│ This is refusal ${fallbackLevel + 1} in a row with no task finished in between, so the wait has grown. ` +
          `It doubles each time while the provider keeps refusing, up to ${ceiling}, and goes back to ` +
          `${formatQuotaHoldRemaining(QUOTA_HOLD_FALLBACK_MS)} once a task finishes.`
        : `│ If the provider is still refusing then, the wait doubles each time, up to ${ceiling}, until a task finishes.`);
    }
    console.warn('│ To work sooner: switch AGENT_MODEL/AGENT_BACKEND, or upgrade the plan.');
  }
  console.warn('└────────────────────────────────────────────────────────────');
  console.warn('');

  if (requiresRecovery) {
    armQuotaRecoveryProbe();
    return;
  }
  armQuotaHoldRelease();
}

// armQuotaHoldRelease releases a timed hold once the WALL clock passes
// quotaHoldUntil. It sleeps for what is left, but never longer than
// QUOTA_HOLD_RECHECK_MS, and looks again: see that constant for why one long
// setTimeout is not trusted with a hold of days.
function armQuotaHoldRelease() {
  if (quotaHoldTimer) { clearTimeout(quotaHoldTimer); quotaHoldTimer = null; }
  if (!quotaHoldUntil || quotaRecoveryRequired) return;
  const remaining = quotaHoldUntil - Date.now();
  if (remaining <= 0) {
    releaseQuotaHold('the provider reset window has passed');
    return;
  }
  quotaHoldTimer = setTimeout(() => {
    quotaHoldTimer = null;
    armQuotaHoldRelease();
  }, Math.min(remaining, QUOTA_HOLD_RECHECK_MS));
  // A hold outliving the work it bounds must not keep the process alive on its
  // own — every other timer here is cleared on a task exit, and this one has no
  // task to hang off.
  if (typeof quotaHoldTimer.unref === 'function') quotaHoldTimer.unref();
}

// A new splash/idle prompt is not evidence of restored account quota. Only a
// fresh, nonempty reading captured AFTER the refusal can release this hold.
function probeQuotaRecovery() {
  if (!quotaRecoveryRequired) return;
  const reading = readContributorQuotaReading();
  const captured = contributorReadingCapturedAtMs(reading);
  const limits = reading && reading.limits;
  if (reading.state === 'available' && captured > quotaExhaustedAt && captured <= Date.now() &&
      Array.isArray(limits) && limits.length > 0 && limits.every(window => {
        if (!window || typeof window !== 'object') return false;
        const remaining = Number(window.pct_remaining ?? window.remaining_pct);
        return Number.isFinite(remaining) && remaining > quotaWindowReserve(window.kind);
      })) {
    // A startup refusal may still be displaying the model-switch menu. Clear
    // it by restarting the same CLI, then let readiness request the next task.
    const restart = !currentTask && BACKEND === 'codex' &&
      paneQuotaExhaustion(capturePaneText()) !== null;
    if (restart) { quitLiveCLI(); relaunchCLI(); }
    releaseQuotaHold('a fresh provider quota reading confirms recovery', { skipReady: restart });
    return;
  }
  armQuotaRecoveryProbe();
}

function armQuotaRecoveryProbe() {
  if (quotaHoldTimer) clearTimeout(quotaHoldTimer);
  quotaHoldTimer = setTimeout(() => {
    quotaHoldTimer = null;
    probeQuotaRecovery();
  }, QUOTA_GUARD_RETRY_MS);
  if (typeof quotaHoldTimer.unref === 'function') quotaHoldTimer.unref();
}

// releaseQuotaHold clears the hold and re-advertises. The explicit `ready` is
// the whole point: `ready` is suppressed while held (see sendTo), so nothing
// else would restart the loop — the hub has heard nothing from this contributor
// since the hold began and is not going to offer work unprompted.
function releaseQuotaHold(why, { skipReady = false } = {}) {
  if (!quotaHoldUntil) return;
  const was = quotaHoldReason;
  quotaHoldUntil = 0;
  writeRelayStatus();
  quotaHoldReason = '';
  quotaRecoveryRequired = false;
  quotaExhaustedAt = 0;
  if (quotaHoldTimer) { clearTimeout(quotaHoldTimer); quotaHoldTimer = null; }
  console.log(`Provider quota hold released: ${why}. Asking for work again (was: ${was})`);
  if (!skipReady && !currentTask && !cliReadyFailed) {
    requestWork(hubs[activeHubIndex], 'quota_hold_released');
  }
}

// ── Login hold state (hivecommons/hive#7996) ─────────────────────────────────
// A contributor whose Claude login had expired ran all night: the CLI answered
// every task prompt with "Login expired · Please run /login" and returned to
// its prompt, the relay read the prompt as ready, and each of nine assignments
// died on the 30-minute watchdog as "no observed progress". The pane state
// machine already classifies that pane BLOCKED_ON_HUMAN (#5088) so a present
// human can rescue the task by logging in — but with nobody attached, blocked
// is a 30-minute wait for the watchdog, and the relaunch after the failure
// draws a fresh splash that re-latches ready for the next one.
//
// The hold is the quota hold's shape (#6541): once a login wall has sat
// unattended for LOGIN_WALL_GRACE_TICKS progress ticks, the relay hands the
// task back at once as an `environment` failure naming the login, stops
// advertising `ready` at the send choke point, declines pushed assignments,
// and does NOT relaunch the CLI (the pane holding "Please run /login" is the
// evidence a human who attaches needs). It probes the pane on a timer and
// releases the hold when the wall is gone and the CLI shows a signed-in
// state — the CLI's own login-success line, or a ready pane with a human at
// it — then re-advertises.
const LOGIN_WALL_GRACE_TICKS = Math.max(1, Number(process.env.HIVE_LOGIN_WALL_GRACE_TICKS) || 3);
const LOGIN_HOLD_PROBE_MS = RELAY_TEST_TIMING ? 100 : 10000;
// What the CLIs print once a sign-in completes. Claude: "Login successful" /
// "Logged in as <account>"; copilot: "Logged in as"; gemini: "Authenticated".
const LOGIN_SUCCESS_PATTERN = /Login successful|Logged in as|Successfully logged in|Successfully authenticated|You are now logged in/i;
let loginHoldReason = '';
let loginHoldSince = 0;
let loginHoldTimer = null;
let loginWallTicks = 0;

function aiLoginHoldActive() {
  return loginHoldReason !== '';
}

// Any expired login holds the relay the same way: no ready, pushed work
// declined. The AI tool's login wins the name when both are expired, since
// the contributor can only renew the one that blocks the agent first.
function loginHoldActive() {
  return aiLoginHoldActive() || githubLoginExpired;
}

function expiredLoginKind() {
  return aiLoginHoldActive() ? LOGIN_KIND_AI_TOOL : LOGIN_KIND_GITHUB;
}

function loginHoldDescription() {
  return aiLoginHoldActive() ? loginHoldReason : githubLoginExpiredReason;
}

// ── Expired GitHub login (hivecommons/hive#24538 follow-up) ──────────────────
// The relay's own GitHub credential (the contributor's personal token that
// owns the fork) can expire or be revoked while the relay idles. Every `gh`
// call then answers HTTP 401, and every task fails on its first push. The relay
// learns of it two ways: a periodic cheap `gh api /user`, and any HTTP 401 on
// the `gh api` calls it already makes (ghAPIForForkSync). Only an HTTP 401
// counts: a network error, a 403 (rate limit, SSO, scope) or "not logged in"
// is not proof the token is dead. A 2xx clears the hold.
const GITHUB_LOGIN_CHECK_MS = (() => {
  const raw = (process.env.HIVE_GITHUB_LOGIN_CHECK_MS || '').trim();
  if (raw === '') return RELAY_TEST_TIMING ? 50 : 10 * 60 * 1000;
  if (!/^\d+$/.test(raw)) {
    console.error(`FATAL: HIVE_GITHUB_LOGIN_CHECK_MS must be a non-negative integer of milliseconds (got ${JSON.stringify(raw)}); 0 turns the check off`);
    process.exit(1);
  }
  return Number(raw);
})();
const GITHUB_UNAUTHORIZED_STATUS = 401;
let githubLoginExpired = false;
let githubLoginExpiredReason = '';
let githubLoginHoldSince = 0;
let githubLoginCheckTimer = null;

function enterGitHubLoginHold(message) {
  if (githubLoginExpired) return;
  githubLoginExpired = true;
  githubLoginExpiredReason = message || 'GitHub answered HTTP 401 (Bad credentials)';
  githubLoginHoldSince = Date.now();
  console.warn('');
  console.warn('┌─ GITHUB LOGIN EXPIRED ─────────────────────────────────────');
  console.warn(`│ ${githubLoginExpiredReason}`);
  console.warn('│ The token this relay pushes with is no longer accepted by GitHub.');
  console.warn('│ Not asking the hub for work until it is renewed: run `gh auth login`');
  console.warn('│ (or replace GH_TOKEN) on this host. The relay notices by itself.');
  console.warn('└────────────────────────────────────────────────────────────');
  console.warn('');
  writeRelayStatus();
}

function releaseGitHubLoginHold(why) {
  if (!githubLoginExpired) return;
  githubLoginExpired = false;
  githubLoginExpiredReason = '';
  githubLoginHoldSince = 0;
  console.log(`GitHub login hold released: ${why}. Asking for work again`);
  // Also tells the hub the hold ended, ahead of the ready below.
  writeRelayStatus();
  if (!currentTask && !quotaHoldActive() && !loginHoldActive()) {
    requestWork(hubs[activeHubIndex], 'github_login_restored');
  }
}

// noteGitHubAPIResult feeds the hold from any `gh api` answer { ok, status,
// message }. Answers that say nothing about the token (status 0, 403, 5xx)
// change nothing.
function noteGitHubAPIResult(res) {
  if (!res) return;
  if (res.status === GITHUB_UNAUTHORIZED_STATUS) {
    enterGitHubLoginHold(res.message ? `GitHub answered HTTP 401: ${oneLine(res.message, 120)}` : '');
  } else if (res.ok) {
    releaseGitHubLoginHold('GitHub accepts the token again');
  }
}

function checkGitHubLogin(api = ghAPIForForkSync) {
  api(['/user'], noteGitHubAPIResult);
}

function armGitHubLoginCheck() {
  if (githubLoginCheckTimer || GITHUB_LOGIN_CHECK_MS === 0) return;
  if (process.env.HIVE_RELAY_TEST_MODE === '1') return;
  githubLoginCheckTimer = setInterval(() => checkGitHubLogin(), GITHUB_LOGIN_CHECK_MS);
  if (typeof githubLoginCheckTimer.unref === 'function') githubLoginCheckTimer.unref();
}

// loginWallLine returns the line of the pane tail that carries the login
// wall, for the hold reason and the failure report.
function loginWallLine(text) {
  const lines = String(text || '').split('\n');
  for (let i = lines.length - 1; i >= 0; i--) {
    const lower = lines[i].toLowerCase();
    if (lower.includes('please run /login') || lower.includes('use /login') || (lower.includes('api error:') && /\b401\b/.test(lower))) {
      return lines[i].trim();
    }
  }
  return 'the CLI is asking for /login';
}

// #22403: container mode (`just contribute-hive claude`) stages the host's
// Claude login WITHOUT its refresh token, so the host stays the login's only
// refresh holder and a refresh on either side can no longer log the other out.
// The launcher says so with HIVE_CLAUDE_LOGIN_STAGING=access-only. In that
// mode a login wall is the borrowed access token running out: /login inside
// the container lasts only until the throwaway staging dir is removed, and
// the durable fix is to re-run the launch on the host, which stages the
// host's current login. Name that, rather than a generic expired login.
const CLAUDE_LOGIN_STAGING = (process.env.HIVE_CLAUDE_LOGIN_STAGING || '').trim().toLowerCase();

function stagedClaudeAccessTokenOnly() {
  return BACKEND === 'claude' && CLAUDE_LOGIN_STAGING === 'access-only';
}

// loginExpiredWording returns the texts the relay reports for a login wall:
// `cause` for the local log and the hub's failure reason, `remedy` for what a
// person does about it, and `summary` for the blocked-on-human progress frame.
function loginExpiredWording() {
  if (stagedClaudeAccessTokenOnly()) {
    return {
      cause: 'the staged claude access token expired (this container holds the access token only, never the host\'s refresh token, #22403)',
      remedy: 'restart this contributor instance on the host to re-stage the host\'s current claude login (run claude on the host first if its own login has expired); a /login in the pane lasts only for this run',
      summary: `Staged claude access token expired: restart the contributor instance on the host to re-stage the host's current login (or attach to ${TMUX_SESSION} and run /login for this run only)`,
    };
  }
  return {
    cause: `${BACKEND} CLI login expired`,
    remedy: 'the CLI refuses every prompt until someone attaches and runs /login',
    summary: `Agent CLI login has expired: attach to ${TMUX_SESSION} and run /login`,
  };
}

function enterLoginHold(line) {
  if (aiLoginHoldActive()) return;
  loginHoldReason = line || 'the CLI is asking for /login';
  loginHoldSince = Date.now();
  loginWallTicks = 0;

  console.warn('');
  console.warn('┌─ CLI LOGIN EXPIRED ────────────────────────────────────────');
  console.warn(`│ ${loginHoldReason}`);
  console.warn(`│ ${BACKEND} is up but refuses every prompt until someone signs in again.`);
  console.warn('│ Not asking the hub for work until the pane shows a signed-in CLI.');
  if (stagedClaudeAccessTokenOnly()) {
    const wording = loginExpiredWording();
    console.warn(`│ Cause: ${wording.cause}.`);
    console.warn(`│ Fix: ${wording.remedy}.`);
  }
  for (const l of loginBannerLines(BACKEND, ATTACH_COMMAND)) console.warn(`│ ${l}`);
  console.warn('└────────────────────────────────────────────────────────────');
  console.warn('');

  if (loginHoldTimer) clearInterval(loginHoldTimer);
  loginHoldTimer = setInterval(probeLoginHold, LOGIN_HOLD_PROBE_MS);
  if (typeof loginHoldTimer.unref === 'function') loginHoldTimer.unref();
  writeRelayStatus();
}

// probeLoginHold reads the pane and releases the hold once the wall is gone
// AND the CLI shows a signed-in state. Both halves are required: the wall
// scrolling off, or a relaunch drawing a fresh splash, must not count as a
// login — a fresh claude splash is exactly what fooled the readiness latch
// in the incident.
function probeLoginHold() {
  if (!aiLoginHoldActive()) return false;
  let text = '';
  try { text = capturePaneText(); } catch (_) { return false; }
  if (paneShowsLoginRequiredError(text)) return false;
  const signedIn = LOGIN_SUCCESS_PATTERN.test(text) ||
    (paneHasPresentHuman() && classifyReadiness(text, BACKEND) === 'ready');
  if (!signedIn) return false;
  releaseLoginHold('the pane shows a signed-in CLI');
  return true;
}

// releaseLoginHold clears the hold and re-advertises. As with the quota hold,
// the explicit `ready` is the point: it was suppressed for the whole hold and
// the hub is not going to offer work unprompted.
function releaseLoginHold(why) {
  if (!aiLoginHoldActive()) return;
  const was = loginHoldReason;
  loginHoldReason = '';
  loginHoldSince = 0;
  loginWallTicks = 0;
  if (loginHoldTimer) { clearInterval(loginHoldTimer); loginHoldTimer = null; }
  console.log(`CLI login hold released: ${why}. Asking for work again (was: ${was})`);
  cliReady = true;
  cliReadyFailed = false;
  // Also tells the hub the hold ended, ahead of the ready below.
  writeRelayStatus();
  if (!currentTask && !quotaHoldActive()) {
    requestWork(hubs[activeHubIndex], 'login_hold_released');
  }
}

// ---------------------------------------------------------------------------
// #7932 — frame-size clamping. Everything below is pure: it takes a frame and
// a byte budget and returns a frame that fits, leaving the frame untouched
// (same object identity) when it already did.
// ---------------------------------------------------------------------------

function utf8Bytes(text) {
  return Buffer.byteLength(String(text), 'utf8');
}

function frameByteLength(msg) {
  return utf8Bytes(JSON.stringify(msg));
}

// hubFrameBytes is the budget for one frame to THIS hub: what it advertised on
// auth_ok, less the headroom, or the long-standing 64 KiB default for a hub
// that advertises nothing.
function hubFrameBytes(hub) {
  return (hub && hub.maxFrameBytes) || WS_FRAME_BYTES;
}

// truncateTextTail keeps the LAST maxBytes of a string. A split multi-byte
// character decodes to U+FFFD, exactly as it does in createBoundedOutputCapture
// — the tail is for a human to read, not to parse.
function truncateTextTail(text, maxBytes) {
  const buf = Buffer.from(String(text), 'utf8');
  if (buf.length <= maxBytes) return buf.toString('utf8');
  if (maxBytes <= 0) return '';
  return buf.subarray(buf.length - maxBytes).toString('utf8');
}

// truncateTextHead keeps the FIRST maxBytes of a string, marking the cut. Used
// for summaries and failure reasons, where the opening words are the ones that
// say what happened; the tail-keeping form above is for captured output, where
// the last thing printed is the interesting one.
function truncateTextHead(text, maxBytes) {
  const buf = Buffer.from(String(text), 'utf8');
  if (buf.length <= maxBytes) return String(text);
  const room = maxBytes - utf8Bytes(TEXT_TRUNCATED_SUFFIX);
  if (room <= 0) return '';
  return buf.subarray(0, room).toString('utf8') + TEXT_TRUNCATED_SUFFIX;
}

function tailArrayBytes(lines) {
  // +1 per line for the newline a reader will put back between them.
  return lines.reduce((total, line) => total + utf8Bytes(line) + 1, 0);
}

// truncateTailLines bounds an output-tail array to maxBytes, keeping the LAST
// lines and marking the cut. Returns the input array itself when it already
// fits, so a frame that never needed clamping is byte-identical to the one the
// relay sent before this existed.
function truncateTailLines(lines, maxBytes) {
  if (!Array.isArray(lines)) return lines;
  if (tailArrayBytes(lines) <= maxBytes) return lines;
  const budget = maxBytes - utf8Bytes(OUTPUT_TAIL_TRUNCATED_MARKER) - 1;
  if (budget <= 0) return [];
  const kept = [];
  let used = 0;
  for (let i = lines.length - 1; i >= 0; i--) {
    const line = String(lines[i]);
    const cost = utf8Bytes(line) + 1;
    if (used + cost > budget) {
      // A SINGLE line can be larger than the whole budget — that is the pi
      // case this fix exists for, one tool_execution_end event with a diff
      // inside it. Keep that line's tail rather than reporting nothing at all.
      if (!kept.length) {
        const room = budget - used;
        if (room > 0) kept.unshift(truncateTextTail(line, room));
      }
      break;
    }
    kept.unshift(line);
    used += cost;
  }
  return [OUTPUT_TAIL_TRUNCATED_MARKER].concat(kept);
}

// frameFieldBytes is the serialized size of one field's value.
function frameFieldBytes(msg, field) {
  return Buffer.byteLength(JSON.stringify(msg[field]), 'utf8');
}

function truncateFrameField(value, maxBytes) {
  return Array.isArray(value)
    ? truncateTailLines(value, Math.max(maxBytes, 0))
    : truncateTextHead(value, Math.max(maxBytes, 0));
}

// clampFrame returns a frame that fits maxFrameBytes, shrinking only the
// payload fields in FRAME_TRUNCATABLE_FIELDS. Two separate bounds, because they
// answer different questions: tmux_output is held to OUTPUT_TAIL_MAX_BYTES on
// EVERY frame (how much audit tail is worth sending), and the whole frame is
// held to maxFrameBytes (what the hub will accept at all).
function clampFrame(msg, maxFrameBytes) {
  if (!msg || typeof msg !== 'object') return msg;
  let clamped = msg;
  if (Array.isArray(msg.tmux_output)) {
    const bounded = truncateTailLines(msg.tmux_output, OUTPUT_TAIL_MAX_BYTES);
    if (bounded !== msg.tmux_output) clamped = { ...clamped, tmux_output: bounded };
  }
  if (frameByteLength(clamped) <= maxFrameBytes) return clamped;
  // Largest field first. In allowlist order a small tail and a normal summary
  // were emptied to make room for a huge later field (`room` went negative
  // with that field still inside `rest`), and the frame STILL did not fit
  // until the loop reached the culprit. Shrinking the biggest field first
  // fits the frame in one step and leaves the fields that already fit alone.
  const bySize = FRAME_TRUNCATABLE_FIELDS
    .filter((field) => clamped[field] !== undefined && clamped[field] !== null)
    .sort((a, b) => frameFieldBytes(clamped, b) - frameFieldBytes(clamped, a));
  for (const field of bySize) {
    const value = clamped[field];
    const rest = { ...clamped };
    delete rest[field];
    // What is left once the rest of the frame and this field's own JSON wrapper
    // (`,"<field>":""`) are paid for. Measured against the SERIALIZED frame
    // afterwards rather than trusted: JSON escaping expands a byte of raw
    // output into as many as six, so the first estimate can still be over.
    let room = maxFrameBytes - frameByteLength(rest) - field.length - 8;
    for (let attempt = 0; attempt < 8; attempt++) {
      clamped = { ...clamped, [field]: truncateFrameField(value, room) };
      if (frameByteLength(clamped) <= maxFrameBytes) break;
      if (room <= 0) break;
      room = Math.floor(room / 2);
    }
    if (frameByteLength(clamped) <= maxFrameBytes) return clamped;
  }
  return clamped;
}


// Internal ready/retry bookkeeping is noise to a contributor (one relay can hold
// several hive connections, and each prints this per retry). It is kept behind
// HIVE_RELAY_DEBUG=1 for whoever is debugging the relay itself.
const RELAY_DEBUG = process.env.HIVE_RELAY_DEBUG === '1';
function debugLog(message) {
  if (RELAY_DEBUG) console.log(message);
}

// hiveNameSlug turns the display name a hub states on auth_ok into the short
// public form a contributor sees ("hivecommons hive" becomes hivecommons-hive):
// sanitized like any hub text, lowercased, whitespace to dashes, bounded.
// null when the hub stated nothing usable, so callers fall back to a name
// derived from the hostname.
const HIVE_NAME_MAX_LEN = 64;
function hiveNameSlug(raw) {
  const clean = sanitizeHubText(raw).toLowerCase().replace(/\s+/g, '-').replace(/-{2,}/g, '-').replace(/^-+|-+$/g, '');
  const bounded = Array.from(clean).slice(0, HIVE_NAME_MAX_LEN).join('').replace(/-+$/, '');
  return bounded || null;
}

// hiveDisplayName is the name to show a contributor for a hub: the name the
// hive stated on auth_ok, or null before it has authenticated or when it sent
// none (an older hub), in which case the caller keeps its hostname-derived name.
function hiveDisplayName(hub) {
  return hub && typeof hub.hiveName === 'string' && hub.hiveName ? hub.hiveName : null;
}

function readyConnLabel(hub) {
  return hub ? (hub.connectionId || hub.connectGeneration || 0) : 0;
}

function logSkippedWorkRequest(hub, trigger, reason) {
  debugLog(`Skipping work request (trigger=${trigger}, conn=${readyConnLabel(hub)}) — ${reason}`);
}

function invalidateReadyRetry(hub, reason) {
  if (!hub) return;
  if (hub.readyRetryTimer) {
    clearTimeout(hub.readyRetryTimer);
    hub.readyRetryTimer = null;
  }
  hub.readyRetryGeneration++;
  if (reason) debugLog(`Cancelled ready retry for ${hub.url} (${reason}, conn=${readyConnLabel(hub)})`);
}

function invalidateAllReadyRetries(reason) {
  for (const hub of hubs) invalidateReadyRetry(hub, reason);
}

function requestWork(hub, trigger, expectedConnectGeneration = null) {
  // Standby is passive on every hub, including peers without standby_v1.
  // Guard the shared request path so CLI startup and cross-hub retries cannot
  // bypass the auth/task-exit guards and acquire ordinary work (#14831).
  if (STANDBY_MODE) {
    logSkippedWorkRequest(hub, trigger, 'standby mode');
    return false;
  }
  // Ahead of startDeferredFix below: a relay that is exiting starts nothing.
  if (shuttingDown) {
    logSkippedWorkRequest(hub, trigger, 'the relay is shutting down');
    return false;
  }
  if (!hubScopeReady(hub)) return false;
  const conn = readyConnLabel(hub);
  if (expectedConnectGeneration !== null && hub.connectGeneration !== expectedConnectGeneration) {
    logSkippedWorkRequest(hub, trigger, `stale connection generation (expected ${expectedConnectGeneration}, current ${hub.connectGeneration})`);
    return false;
  }
  if (currentTask) {
    logSkippedWorkRequest(hub, trigger, `already working on ${currentTask.task_id || taskKey(currentTask)}`);
    return false;
  }
  // hivecommons/hive#XXXX: rework fan-out at turn boundary. When the primary
  // task completes and there are deferred fixes, fan them out to subagents
  // instead of running them sequentially as primary tasks. While fan-out
  // subagents are active, do not ask for new work.
  if (REWORK_FANOUT_ENABLED && activeReworkSubagents.size > 0) {
    logSkippedWorkRequest(hub, trigger, `rework fan-out in progress (${activeReworkSubagents.size} subagent(s) active)`);
    return false;
  }
  if (REWORK_FANOUT_ENABLED && deferredFixes.length > 0 && cliReady) {
    if (startReworkFanout(hub, trigger)) return false;
  }
  // hivecommons/hive#12436: a fix accepted while the previous task ran is
  // served before asking for new work — "clean up your mess before taking on
  // new stuff" holds on the client as well as on the hub.
  if (startDeferredFix(hub, trigger)) return false;
  // hivecommons/hive#22785: after the deferred fix above, so fix-pr rework
  // still runs; only the ask for NEW work stops. A hub that honours
  // fix_only is still asked (sendTo marks the ready), so rework queued
  // while this relay was offline reaches it; an older hub is not asked.
  if (batch.fixOnly()) {
    scheduleBatchCheck();
    if (!hubSupportsFixOnlyReady(hub)) {
      logSkippedWorkRequest(hub, trigger, `fix-only mode (${batchFixOnlyReason()}); ${hiveShortName(hub)} does not advertise ${FIX_ONLY_READY_CAP}`);
      return false;
    }
  }
  if (hub.readyOutstanding) {
    logSkippedWorkRequest(hub, trigger, 'ready already outstanding');
    return false;
  }
  if (!hub.ws || hub.ws.readyState !== WebSocket.OPEN) {
    logSkippedWorkRequest(hub, trigger, 'hub socket is not open');
    return false;
  }
  const modelInfo = refreshLiteLLMModelInfo();
  if (modelInfo) {
    const generation = hub.connectGeneration;
    const active = activeHubIndex;
    modelInfo.then(() => {
      if (activeHubIndex === active) requestWork(hub, trigger, generation);
    }).catch(() => debugLog('Could not resume work request after LiteLLM model info'));
    return false;
  }
  invalidateReadyRetry(hub, `superseded by ${trigger}`);
  const request = ++hub.readyRequestSeq;
  // A retry is the same question asked again; only the first ask per trigger is
  // worth a line, and it names the hive so several connections can be told apart.
  (/_retry$/.test(trigger) ? debugLog : console.log)(`Requesting work from ${hiveShortName(hub)} (trigger=${trigger}, conn=${conn}, request=${request})`);
  sendTo(hub, { type: 'ready', seq: nextSeq(), relay_version: RELAY_VERSION });
  return hub.readyOutstanding;
}

function scheduleReadyRetry(hub, trigger, delayMs = TASK_UNAVAILABLE_RETRY_MS) {
  if (!hub) return;
  invalidateReadyRetry(hub, `superseded by ${trigger}`);
  const retryGeneration = hub.readyRetryGeneration;
  const connectGeneration = hub.connectGeneration;
  hub.readyRetryTimer = setTimeout(() => {
    try {
      if (hub.readyRetryGeneration !== retryGeneration) {
        logSkippedWorkRequest(hub, `${trigger}_retry`, 'stale retry generation');
        return;
      }
      if (hub.connectGeneration !== connectGeneration) {
        logSkippedWorkRequest(hub, `${trigger}_retry`, `stale connection generation (expected ${connectGeneration}, current ${hub.connectGeneration})`);
        return;
      }
      hub.readyRetryTimer = null;
      hub.readyRetryGeneration++;
      if (currentTask) {
        logSkippedWorkRequest(hub, `${trigger}_retry`, `already working on ${currentTask.task_id || taskKey(currentTask)}`);
        return;
      }
      if (hubs.length > 1 && hub === hubs[activeHubIndex]) chooseHubForNextTask('unavailable');
      const next = hubs[activeHubIndex];
      requestWork(next, `${trigger}_retry`, next ? next.connectGeneration : null);
    } catch (err) {
      console.error(`Error in ready retry (${trigger}):`, err);
    }
  }, delayMs);
}

// ── Shutdown with a finished task still on the wire ─────────────────────────
//
// Observed live (2026-11-08): a relay logged a task's HIVE_VERDICT and the
// no_work_needed it implied, a `docker stop` arrived about a second later, and
// the hub never got task_complete — it booked "abandoned: connection lost" and
// re-offered the issue, which was worked again 13 minutes later.
//
// The relay is synchronous from "Task ... completed" to the send: the label
// calls are execSync and stopping the agent (quitLiveCLI) sleeps for at least
// three seconds, all on the event loop. A signal that lands in that window is
// therefore handled only AFTER the send, but the old handler then called
// process.exit(0) at once, and process.exit does not wait for a socket write
// still queued behind it. So a finished task's frame is the thing to wait for:
// SHUTDOWN_HELD_FRAMES are sent with a write callback and tracked until it
// fires, and the signal handler holds the exit while any are outstanding.
//
// The wait is bounded below the container runtime's default 10 s stop timeout
// (docker and podman both SIGKILL after it). The handler can only run once the
// synchronous finish has returned, which already spent about 3 s of that, so
// 5 s keeps the whole shutdown inside the 10 s; a healthy socket drains in
// milliseconds, so the deadline only matters for a wedged one.
const SHUTDOWN_HELD_FRAMES = new Set(['task_complete', 'task_failed', 'clanker_review_result']);
const SHUTDOWN_FLUSH_DEADLINE_MS = Number(process.env.HIVE_RELAY_SHUTDOWN_FLUSH_MS) || 5000;
let shuttingDown = false;
const unflushedHeldFrames = new Set();

function sendHeldFrame(hub, msg, payload) {
  let settle;
  const entry = {
    type: msg.type,
    taskID: msg.task_id,
    hubURL: hub.url,
    flushed: new Promise(resolve => { settle = resolve; }),
  };
  // Added BEFORE the send, so a callback that fires synchronously still finds
  // (and removes) it.
  unflushedHeldFrames.add(entry);
  const done = (err) => {
    if (!unflushedHeldFrames.delete(entry)) return;
    if (err) console.error(`The ${entry.type} frame for ${entry.taskID || '(no task)'} did not reach ${entry.hubURL || 'the hub'}: ${err.message || err}`);
    settle();
  };
  try {
    hub.ws.send(payload, done);
  } catch (e) {
    done(e);
    throw e;
  }
}

function waitForHeldFrames(deadlineAt) {
  if (unflushedHeldFrames.size === 0) return Promise.resolve(true);
  const remaining = deadlineAt - Date.now();
  if (remaining <= 0) return Promise.resolve(false);
  let timer = null;
  const expired = new Promise(resolve => { timer = setTimeout(() => resolve('deadline'), remaining); });
  const drained = Promise.all(Array.from(unflushedHeldFrames, e => e.flushed));
  return Promise.race([drained, expired]).then(outcome => {
    clearTimeout(timer);
    if (outcome === 'deadline') return unflushedHeldFrames.size === 0;
    // A decline sent during the wait is held too; go round again for it.
    return waitForHeldFrames(deadlineAt);
  });
}

function sendTo(hub, msg) {
  // #5715: a local-only task (the synthetic pr-review cycle) has no
  // server-issued lease, so an ownership frame naming it can only ever be
  // answered with a revoke — which the relay used to treat as terminal,
  // aborting the review. Withhold those frames here, at the single point every
  // one of them passes through, rather than at each call site: the bug was
  // introduced by a call site that did not know the distinction existed, and a
  // new one would reintroduce it. See LOCAL_TASK_ID_PREFIX for the full
  // rationale. Everything else about the task is unchanged — it still runs,
  // still ticks locally, and still reports task_complete/ready when it ends.
  if (msg && HUB_OWNERSHIP_FRAMES.has(msg.type) && isLocalOnlyTaskId(msg.task_id)) return;
  const lent = msg && fixPushOwners.get(msg.task_id);
  if (lent && lent.hub === hub && lent.task.task_gen === msg.task_gen) {
    if (msg.type === 'task_complete' || msg.type === 'task_failed') {
      try { msg = { ...msg, ...fixPush.readResult(FIX_PUSH_DIR, msg.task_id) }; }
      catch (_) { console.warn('Could not read lent push result'); }
      dropFixPush(msg.task_id);
    } else if (msg.type === 'task_declined' || msg.type === 'task_release') {
      dropFixPush(msg.task_id);
    }
  }
  recordAuditForFrame(hub, msg);
  recordActivityForFrame(msg);
  // #6541: while the provider has refused this account on quota, do not ask for
  // work. Enforced HERE, at the one point every frame passes through, rather
  // than at each of the eight `ready` call sites — a guard per call site is the
  // shape that lets the next call site reintroduce the bug, and the whole
  // failure being fixed is a `ready` that should not have been sent. Only
  // `ready` is withheld: progress, completion and failure frames for work
  // already in flight must still reach the hub.
  if (msg && msg.type === 'ready') {
    if (!hubScopeReady(hub)) return;
    if (hub.repoScope !== null || hub.scopeSent) msg = { ...msg, scope_version: hub.scopeVersion };
  }
  if (msg && msg.type === 'ready' && quotaHoldActive()) return;
  // hivecommons/hive#24535: a drained relay asks for no new work, whichever
  // call site built the `ready`.
  if (msg && msg.type === 'ready' && relayDrained) return;
  // #24846 H9: no new tasks for this relay or this hive.
  if (msg && msg.type === 'ready' && hubIntakeStopped(hub)) return;
  // A relay on its way out must not ask for work it will never run.
  if (msg && msg.type === 'ready' && shuttingDown) return;
  // hivecommons/hive#22785: a fix-only relay never asks for new work, whichever
  // call site built the `ready`: it asks for rework only, and only of a hub
  // that honours that.
  if (msg && msg.type === 'ready' && batch.fixOnly()) {
    if (!hubSupportsFixOnlyReady(hub)) return;
    msg = { ...msg, fix_only: true };
  }
  // A PR this run opened is one the batch waits on before it exits.
  if (msg && msg.type === 'task_complete' && typeof msg.pr_url === 'string' && batch.trackPR(msg.pr_url)) {
    console.log(`Batch: tracking ${msg.pr_url} until it no longer waits on this contributor`);
  }
  // #7996: same choke point for an expired CLI login — see enterLoginHold.
  if (msg && msg.type === 'ready' && loginHoldActive()) return;
  if (msg && msg.type === 'ready') {
    // Base window reserve, not the simple tier (kubestellar/hive#6951): #6833
    // specifies the base reserve for the `ready` hold, and `ready` is not a
    // task to size a tier reserve against.
    const quotaDecision = evaluateContributorQuota(null, readContributorQuotaReading(), { baseReserveOnly: true });
    if (!quotaDecision.admit) {
      logContributorQuotaDecision(null, quotaDecision);
      return;
    }
  }
  // hivecommons/hive#24191: the rotation entry is chosen here, at the one
  // point every `ready` passes through, so the model the hub checks is the one
  // the next task runs on and an entry the hub refused is never offered again.
  if (msg && msg.type === 'ready' && msg.model === undefined && !selectRotationModelForReady(hub)) return;
  if (hub && hub.ws && hub.ws.readyState === WebSocket.OPEN) {
    if (msg && msg.type === 'ready' && msg.model === undefined) msg = { ...msg, ...readyModelFields() };
    // #7932: a frame the hub cannot read is a frame that never arrives — it is
    // answered with a 1009 close, not an error the relay can see. Bound it HERE,
    // at the one point every frame passes through, rather than at each call site
    // that builds a tail: the oversized frame was built by a call site that had
    // no idea a limit existed, and a guard per call site is the shape that lets
    // the next one reintroduce it.
    const budget = hubFrameBytes(hub);
    const framed = clampFrame(msg, budget);
    const payload = JSON.stringify(framed);
    if (framed !== msg) {
      console.warn(`Trimmed the ${msg.type} frame for ${hub.url || 'the hub'} to ${utf8Bytes(payload)} bytes (limit ${budget}) — the captured output it carries is shortened, the task result is not`);
    }
    if (utf8Bytes(payload) > budget) {
      // Unreachable while the protocol fields themselves are small, which is
      // every frame this relay builds. Say so loudly rather than let the hub
      // answer it with a close nobody can attribute.
      console.error(`Frame ${msg.type} is still ${utf8Bytes(payload)} bytes after trimming (limit ${budget}) — the hub may close the connection with code 1009`);
    }
    if (msg && SHUTDOWN_HELD_FRAMES.has(msg.type)) sendHeldFrame(hub, msg, payload);
    else hub.ws.send(payload);
    // #7732: recorded only for a frame that actually left, so a `ready`
    // dropped on a closed socket does not look like an open question.
    if (msg && msg.type === 'ready') hub.readyOutstanding = true;
  }
}

// readyModelFields names the model in effect on a `ready`
// (hivecommons/hive#24113): a hive that only accepts listed models admits a
// relay that connected before it could name one as pending, and starts
// handing it work once a `ready` names an accepted model. `ready` goes out on
// every idle poll, so a model already known is reused; only an unknown one is
// re-detected, since an idle relay reports nothing else that would carry it.
// Empty when no model is known yet; an older hub ignores the fields.
function readyModelFields() {
  const model = effectiveModel() || refreshDetectedModel();
  return model ? { model, ...modelSourceFields() } : {};
}

// send() targets whichever hub is relevant right now: the hub that owns the
// in-flight task, or (idle) the hub currently being polled for work. Every
// existing interactive/headless/progress/heartbeat call site keeps calling
// plain send(msg) unchanged — only the messages that must go to a SPECIFIC
// hub regardless of currentTask/activeHubIndex (auth handshake, rejecting a
// task from a hub that isn't getting the active slot, per-hub ping/pong) use
// sendTo() directly.
// The `|| hubs[activeHubIndex]` fallback is load-bearing, not defensive
// padding: not every currentTask comes from a task_assign. The synthetic
// pr-review task built after every PR_REVIEW_EVERY_N completions is assembled
// locally and has no _hub, so keying strictly off currentTask._hub sent its
// progress and completion frames to `undefined` — silently dropped, leaving
// the hub to watch the contributor go mute mid-review and time it out.
// Falling back to the active hub is also the correct target there: it is the
// hub whose task we just finished.
function send(msg) {
  sendTo((currentTask && currentTask._hub) || hubs[activeHubIndex], msg);
}

let lastKnowledgeState = null;
function knowledgeStateFrame(state) {
  return {
    type: 'knowledge_state',
    seq: nextSeq(),
    knowledge_loaded: state.knowledge_loaded,
    knowledge_error: state.knowledge_error || undefined,
  };
}

function broadcastKnowledgeStateIfChanged() {
  const state = currentKnowledgeState();
  if (!knowledgeStateChanged(lastKnowledgeState, state)) return;
  lastKnowledgeState = state;
  for (const hub of hubs) {
    if (hub && hub.authenticated) sendTo(hub, knowledgeStateFrame(state));
  }
}

let knowledgeStateTimer = setInterval(broadcastKnowledgeStateIfChanged, KNOWLEDGE_STATE_POLL_MS);
if (typeof knowledgeStateTimer.unref === 'function') knowledgeStateTimer.unref();
let relayControlTimer = setInterval(() => {
  try { checkRelayControl(); } catch (err) { console.error('Error reading relay control:', err); }
}, RELAY_CONTROL_POLL_MS);
if (typeof relayControlTimer.unref === 'function') relayControlTimer.unref();
let commonsStatusTimer = null;

function refreshCommonsStatusTimer() {
  if (commonsStatusTimer) {
    clearInterval(commonsStatusTimer);
    commonsStatusTimer = null;
  }
  if (commonsStrategy === COMMONS_STRATEGY_NEEDIEST && COMMONS_NEEDIEST_REFRESH_MS > 0) {
    commonsStatusTimer = setInterval(() => hubs.forEach(refreshHubStatus), COMMONS_NEEDIEST_REFRESH_MS);
    if (typeof commonsStatusTimer.unref === 'function') commonsStatusTimer.unref();
  }
}
refreshCommonsStatusTimer();

function currentTaskHub() {
  return (currentTask && currentTask._hub) || hubs[activeHubIndex];
}

function commonsRankWeight(index) {
  return Math.max(1, hubs.length - index);
}

function chooseSpreadHub() {
  if (hubs.length === 0) return null;
  const cycle = [];
  for (let i = 0; i < hubs.length; i++) {
    if (!hubHasSelectedWork(hubs[i])) continue;
    for (let n = 0; n < commonsRankWeight(i); n++) cycle.push(i);
  }
  if (cycle.length === 0) return null;
  commonsCompletedTasks++;
  if (COMMONS_SPREAD_MIX_EVERY > 0 && commonsCompletedTasks % COMMONS_SPREAD_MIX_EVERY === 0) {
    activeHubIndex = cycle[Math.floor(Math.random() * cycle.length)];
    return hubs[activeHubIndex];
  }
  activeHubIndex = cycle[commonsSpreadCursor % cycle.length];
  commonsSpreadCursor++;
  return hubs[activeHubIndex];
}

// Smooth weighted round robin: each eligible hive earns its share as credit
// every pick, the richest wins and pays the total, so tasks interleave in
// proportion to shares (3:1 gives A A B A, not A A A B).
function chooseSharesHub() {
  const eligible = hubs.filter(hubHasSelectedWork);
  if (eligible.length === 0) return null;
  let total = 0;
  let best = null;
  for (const hub of eligible) {
    const share = Number.isFinite(hub.share) && hub.share > 0 ? hub.share : HUB_SHARES_DEFAULT;
    hub.shareCredit = (hub.shareCredit || 0) + share;
    total += share;
    if (!best || hub.shareCredit > best.shareCredit) best = hub;
  }
  best.shareCredit -= total;
  activeHubIndex = hubs.indexOf(best);
  return best;
}

function chooseNeediestHub() {
  let best = -1;
  let bestScore = -1;
  for (let i = 0; i < hubs.length; i++) {
    const hub = hubs[i];
    if (!hubHasSelectedWork(hub)) continue;
    const score = Number.isFinite(hub.lastNeediestScore)
      ? hub.lastNeediestScore
      : (Number.isFinite(hub.lastActionableItems) ? hub.lastActionableItems : -1);
    if (score > bestScore) {
      best = i;
      bestScore = score;
    }
  }
  if (best >= 0) {
    activeHubIndex = best;
    return hubs[best];
  }
  activeHubIndex = hubs.findIndex(hubHasSelectedWork);
  return hubs[activeHubIndex] || null;
}

function chooseHubForNextTask(reason) {
  if (hubs.length === 0) return null;
  switch (commonsStrategy) {
    case COMMONS_STRATEGY_SPREAD:
      return reason === 'unavailable' ? advanceActiveHub(hubs[activeHubIndex]) : chooseSpreadHub();
    case COMMONS_STRATEGY_NEEDIEST:
      return reason === 'unavailable' ? advanceActiveHub(hubs[activeHubIndex]) : chooseNeediestHub();
    case COMMONS_STRATEGY_SHARES:
      return reason === 'unavailable' ? advanceActiveHub(hubs[activeHubIndex]) : chooseSharesHub();
    case COMMONS_STRATEGY_RANKED:
    default:
      if (reason === 'unavailable') return advanceActiveHub(hubs[activeHubIndex]);
      for (let i = 0; i < hubs.length; i++) {
        if (hubHasSelectedWork(hubs[i])) {
          activeHubIndex = i;
          return hubs[i];
        }
      }
      return null;
  }
}

function sendReadyForNextTask(reason) {
  // Task boundary: periodic auto-update check. On a re-exec this process has
  // become the forwarding parent for the new build, and must not ask for work
  // the new build will take.
  if (checkAndApplyUpdate({ isPeriodic: true })) return;
  const hub = chooseHubForNextTask(reason);
  if (hub) requestWork(hub, reason);
}

function contributeStatusURL(hub) {
  try {
    const u = new URL(hub.sourceURL || hub.url);
    if (u.protocol === 'ws:') u.protocol = 'http:';
    if (u.protocol === 'wss:') u.protocol = 'https:';
    const prefix = u.pathname.match(/^(.*)\/(?:api\/contribute\/ws|contribute)\/?$/);
    u.pathname = (prefix ? prefix[1] : '') + '/api/contribute/status';
    u.search = '';
    u.hash = '';
    return u;
  } catch (_) {
    return null;
  }
}

function refreshHubStatus(hub, opts = {}) {
  if (!hub) return;
  if (!opts.force && commonsStrategy !== COMMONS_STRATEGY_NEEDIEST) return;
  // Tests must never open a socket.
  if (process.env.HIVE_RELAY_TEST_MODE === '1') return;
  const url = contributeStatusURL(hub);
  if (!url) return;
  const client = url.protocol === 'http:' ? http : https;
  const req = client.get(url, { timeout: 5000 }, res => {
    let body = '';
    res.setEncoding('utf8');
    res.on('data', chunk => { if (body.length < 65536) body += chunk; });
    res.on('end', () => {
      try {
        const status = JSON.parse(body);
        const actionable = Number(status.actionable_items);
        if (Number.isFinite(actionable)) {
          hub.lastActionableItems = actionable;
          const active = Number(status.active_contributors);
          const registered = Number(status.total_registered);
          hub.lastActiveContributors = Number.isFinite(active) ? active : null;
          hub.lastTotalRegistered = Number.isFinite(registered) ? registered : null;
          const idleContributors = Number.isFinite(active) && Number.isFinite(registered) ? Math.max(0, registered - active) : 0;
          const idleFraction = Number.isFinite(registered) && registered > 0 ? idleContributors / registered : 0;
          hub.lastNeediestScore = actionable * (1 + idleFraction);
          hub.lastStatusAt = Date.now();
        }
      } catch (_) {}
      if (opts.onDone) opts.onDone(hub);
    });
  });
  req.on('timeout', () => req.destroy());
  req.on('error', () => {});
}

function hubSupportsFixOnlyReady(hub) {
  return !!(hub && Array.isArray(hub.serverCapabilities) && hub.serverCapabilities.includes(FIX_ONLY_READY_CAP));
}

function hubSupportsQuotaPreflight(hub) {
  return !!(hub && Array.isArray(hub.serverCapabilities) && hub.serverCapabilities.includes('quota_preflight_v1'));
}

// advanceActiveHub rotates the poll slot to the next hub that can actually
// answer a `ready`. A configured hub that is down (never connected, or mid
// reconnect backoff) is skipped: handing it the slot sent `ready` into a
// closed socket and nothing ever rotated again, so a relay with one dead hub
// in HIVE_HUB sat idle while its live hubs had work. If no hub has an open
// socket the pre-existing behaviour (next non-auth-failed hub, whose auth_ok
// handler sends `ready` when it comes up) is kept.
function advanceActiveHub(fromHub) {
  const fromIndex = hubs.indexOf(fromHub);
  const start = fromIndex >= 0 ? fromIndex : activeHubIndex;
  const eligible = (hub) => hubHasSelectedWork(hub);
  const socketOpen = (hub) => !!(hub.ws && hub.ws.readyState === 1);
  const passes = [
    (hub) => eligible(hub) && socketOpen(hub),
    eligible,
  ];
  for (const ok of passes) {
    for (let offset = 1; offset <= hubs.length; offset++) {
      const idx = (start + offset) % hubs.length;
      if (ok(hubs[idx])) {
        activeHubIndex = idx;
        return hubs[idx];
      }
    }
  }
  return null;
}

function parseContributorEnvFile(file) {
  const out = {};
  const text = fs.readFileSync(file, 'utf8');
  for (const rawLine of text.split(/\r?\n/)) {
    const line = rawLine.trim();
    if (!line || line.startsWith('#')) continue;
    const idx = line.indexOf('=');
    if (idx <= 0) continue;
    let value = line.slice(idx + 1).trim();
    // WriteEnvProjection single-quotes HIVE_REPO_SCOPE so the file can be shell-sourced;
    // strip one matching outer pair like `source` would.
    if (value.length >= 2 && (value[0] === "'" || value[0] === '"') && value[value.length - 1] === value[0]) {
      value = value.slice(1, -1);
    }
    out[line.slice(0, idx)] = value;
  }
  return out;
}

function hubListFromEnv(env) {
  const hubList = String(env.HIVE_HUB || '').split(',').map(s => s.trim()).filter(Boolean);
  const tokenList = String(env.HIVE_REGISTRATION_TOKEN || '').split(',').map(s => s.trim()).filter(Boolean);
  if (hubList.length === 0) throw new Error(`HIVE_HUB is empty in ${CONTRIBUTOR_ENV_FILE}`);
  if (tokenList.length === 0) throw new Error(`HIVE_REGISTRATION_TOKEN is empty in ${CONTRIBUTOR_ENV_FILE}`);
  if (hubList.length > 1 && tokenList.length !== hubList.length) {
    throw new Error(`HIVE_HUB lists ${hubList.length} hub(s) but HIVE_REGISTRATION_TOKEN lists ${tokenList.length} token(s)`);
  }
  const contributorIds = String(env.CONTRIBUTOR_ID || '').split(',').map(s => s.trim());
  const disabled = disabledHubFlags(env, hubList.length);
  const scopes = repoScopesFromEnv(env, hubList.length);
  const scopeVersion = repoScopeVersionFromEnv(env, scopes);
  const auditLevels = auditLevelsFromEnv(env, hubList.length);
  const shares = hubSharesFromEnv(env, hubList.length);
  return hubList.map((url, i) => ({ share: shares[i], url, token: tokenList[i] || tokenList[0], disabled: disabled[i], contributorId: contributorIds[i] || '', repoScope: scopes[i], scopeVersion, auditLevel: auditLevels[i] }));
}

function stopHub(hub, reason) {
  if (!hub) return;
  console.log(`Disconnecting from ${hub.url}${reason ? ` (${reason})` : ''}`);
  if (hub.reconnectTimer) { clearTimeout(hub.reconnectTimer); hub.reconnectTimer = null; }
  if (hub.heartbeatInterval) { clearInterval(hub.heartbeatInterval); hub.heartbeatInterval = null; }
  invalidateReadyRetry(hub, reason || 'hub stopped');
  if (hub.ws) {
    try { hub.ws.removeAllListeners(); hub.ws.close(1000, 'profile switch'); } catch (_) {
      try { hub.ws.terminate(); } catch (_) {}
    }
    hub.ws = null;
  }
  hub.authenticated = false;
  hub.standbyAcked = false;
  hub.readyOutstanding = false;
  hub.connectGeneration++;
  writeRelayStatus();
}

function maybeAskActiveHubForWork() {
  // Standby stays connected (and negotiates its repository selection) but
  // never asks for ordinary work — mirror the auth_ok guard here so the
  // repo_scope_ack and profile-reload paths cannot leak a ready.
  if (STANDBY_MODE) return;
  const hub = hubs[activeHubIndex];
  if (!hub || currentTask || !hub.authenticated || hub.readyOutstanding) return;
  if (cliReadyFailed) {
    console.log('Active hive switched, but CLI readiness previously failed — withholding ready until the CLI recovers');
    return;
  }
  if (CONTRIBUTOR_MODE === MODE_HEADLESS || cliReady) {
    requestWork(hub, 'active_hub_switch');
  } else {
    console.log(`Active hive switched, but CLI is not ready yet — withholding ready until the CLI reaches its prompt${cliNotReadySuffix()}`);
  }
}

function reloadHubsFromProjection() {
  const projection = parseContributorEnvFile(CONTRIBUTOR_ENV_FILE);
  const entries = hubListFromEnv(projection);
  commonsStrategy = normalizeCommonsStrategy(projection.HIVE_COMMONS_STRATEGY || projection.HIVE_CONTRIBUTOR_STRATEGY || commonsStrategy);
  refreshCommonsStatusTimer();
  // Profiles may share a URL (for example separate contributor sessions).
  // Identity is URL + contributor ID, not the rotatable registration token.
  // Legacy projections without IDs can match credentials, or a unique URL;
  // never guess by URL alone when multiple profiles share it.
  const remaining = new Set(hubs);
  const next = entries.map(entry => {
    const url = hubWsURL(entry.url);
    const compatible = h => h.url === url &&
      (!h.contributorId || !entry.contributorId || h.contributorId === entry.contributorId);
    const existing = [...remaining].find(h => h.url === url && entry.contributorId && h.contributorId === entry.contributorId)
      || [...remaining].find(h => compatible(h) && h.regToken === entry.token)
      || (entries.filter(e => hubWsURL(e.url) === url).length === 1 && hubs.filter(h => h.url === url).length === 1
        ? [...remaining].find(compatible) : null);
    if (existing) {
      const tokenChanged = existing.regToken !== entry.token;
      existing.sourceURL = hubPublicURL(entry.url);
      existing.contributorId = entry.contributorId || existing.contributorId;
      existing.disabled = entry.disabled;
      // A running task keeps the level it started with; this applies next task.
      existing.auditLevel = entry.auditLevel;
      existing.share = entry.share;
      if (existing.disabled) invalidateReadyRetry(existing, 'hive disabled');
      const scopeChanged = JSON.stringify(existing.repoScope) !== JSON.stringify(entry.repoScope) || existing.scopeVersion !== entry.scopeVersion;
      existing.repoScope = entry.repoScope;
      // Even a hand-edited projection cannot reuse a version for a new scope.
      existing.scopeVersion = scopeChanged ? Math.max(entry.scopeVersion, existing.scopeVersion + 1) : existing.scopeVersion;
      if (scopeChanged) {
        existing.scopeAckVersion = null;
        existing.readyOutstanding = false;
        invalidateReadyRetry(existing, 'repository selection changed');
        if (existing.authenticated && !tokenChanged) negotiateRepoScope(existing);
      }
      remaining.delete(existing);
      if (tokenChanged) {
        stopHub(existing, 'registration token changed');
        existing.regToken = entry.token;
        existing.authFailed = false;
        existing.refusedRetryMs = 0;
        existing.refusedReason = '';
        existing.tlsHostMismatch = false;
        existing.reconnectDelay = BASE_RECONNECT_DELAY_MS;
        connectHub(existing);
      }
      return existing;
    }
    const hub = makeHub(entry.url, entry.token, entry.disabled, entry.contributorId, entry.repoScope, entry.scopeVersion);
    hub.auditLevel = entry.auditLevel;
    hub.share = entry.share;
    connectHub(hub);
    return hub;
  });
  for (const removed of remaining) stopHub(removed, 'removed from contributor.env');
  hubs.splice(0, hubs.length, ...next);
  adoptedScopeVersion = repoScopeVersionFromEnv(projection, entries.map(entry => entry.repoScope));
  adoptedAt = new Date().toISOString();
  activeHubIndex = hubs.findIndex(hubHasSelectedWork);
  if (hubs.every(h => h.disabled)) console.log('All hive profiles are disabled — idle until a hive is enabled.');
  logRepoScopeIdle();
  hubs.forEach(refreshHubStatus);
  writeRelayStatus();
  console.log(`Reloaded ${hubs.length} hive profile(s) from ${CONTRIBUTOR_ENV_FILE}; active hive is ${hubs[activeHubIndex] ? hubs[activeHubIndex].sourceURL : '(none)'}`);
  maybeAskActiveHubForWork();
  return hubs.length;
}

function handleProfileSwitchSignal() {
  try {
    reloadHubsFromProjection();
  } catch (e) {
    // A broken latest projection must not leave the old, wider scope live.
    for (const hub of hubs) {
      hub.repoScope = [];
      hub.scopeAckVersion = null;
      invalidateReadyRetry(hub, 'invalid repository projection');
    }
    logRepoScopeIdle();
    writeRelayStatus();
    console.error(`Failed to reload hive profiles from ${CONTRIBUTOR_ENV_FILE}: ${e.message}`);
  }
}

function writeRelayPidFile() {
  try {
    fs.mkdirSync(path.dirname(RELAY_PID_FILE), { recursive: true, mode: 0o700 });
    const record = {
      pid: process.pid,
      started_at: relayStartedAt,
      session: relaySession,
      // Which isolated instance owns this record, so a reader can pair it with
      // its config dir and the session label it declares (#24315).
      instance: INSTANCE_KEY,
      // The tmux session the relay drives, so `just contribute-stop` can end
      // it with the relay it stops (hivecommons/hive#14833).
      agent_session: (process.env.HIVE_AGENT_SESSION || '').trim() || undefined,
      env_file: CONTRIBUTOR_ENV_FILE,
      container_runtime: (process.env.HIVE_CONTAINER_RUNTIME || '').trim() || undefined,
      container_name: (process.env.HIVE_CONTAINER_NAME || '').trim() || undefined,
      tmux_session: CONTRIBUTOR_MODE === MODE_HEADLESS ? undefined : TMUX_SESSION,
      // Interactive krun (#12199/#12202): the launcher names the microVM with
      // HIVE_ISOLATION_CLASS=microvm-krun. Its session lives on the VM console
      // and the krun handler refuses exec, so the viewer needs its own mode.
      // Headless krun is a plain headless container: the viewer follows logs.
      mode: CONTRIBUTOR_MODE === MODE_HEADLESS ? 'headless'
        : (process.env.HIVE_CONTAINER_NAME ? (ISOLATION_CLASS === 'microvm-krun' ? 'krun' : 'container') : 'local'),
      // The launcher's isolation signal, kept on headless records too so Stop can
      // clean up a krun container like `just contribute-stop` does.
      isolation_class: process.env.HIVE_CONTAINER_NAME && ISOLATION_CLASS ? ISOLATION_CLASS : undefined,
      log_file: process.env.HIVE_CONTAINER_NAME ? undefined : (process.env.HIVE_RELAY_LOG_FILE || undefined),
    };
    fs.writeFileSync(RELAY_PID_FILE, JSON.stringify(record, null, 2) + '\n', { mode: 0o600 });
  } catch (e) {
    console.error(`WARNING: could not write relay pid file ${RELAY_PID_FILE}: ${e.message}`);
  }
}

// relayPidRecordLive reports whether the pid in an existing pid record is a
// live contributor relay. The process-identity check matters: a recycled pid
// must never be read as "the previous relay still runs".
function relayPidRecordLive(pid) {
  if (!Number.isInteger(pid) || pid <= 0) return false;
  try {
    process.kill(pid, 0);
  } catch (e) {
    // EPERM means it exists but belongs to someone else; treat it as live so a
    // record we cannot prove stale is never overwritten.
    if (e.code !== 'EPERM') return false;
  }
  try {
    if (fs.existsSync(`/proc/${pid}/cmdline`)) {
      return fs.readFileSync(`/proc/${pid}/cmdline`, 'utf8').includes('contributor-relay');
    }
  } catch (_) {}
  try {
    return execFileSync('ps', ['-o', 'args=', '-p', String(pid)], { encoding: 'utf8' }).includes('contributor-relay');
  } catch (_) {
    return false;
  }
}

// claimRelayPidRecord claims THIS instance's pid record atomically. Two relays
// with the same instance key would otherwise race to overwrite one record, and
// the loser's relay becomes unkillable, the failure #14833 describes. The
// record path is per instance and 'wx' makes the claim itself exclusive: a
// live record refuses the start with the message an operator needs; a stale
// one is handed to replaceStaleRelayPidRecord and the exclusive claim retried,
// so two starters racing on the same stale record cannot both pass — whoever
// re-claims first wins and the loser sees the winner's live record and
// refuses. Returns false when the start must abort.
function claimRelayPidRecord() {
  const initial = {
    pid: process.pid, started_at: relayStartedAt, session: relaySession, instance: INSTANCE_KEY,
  };
  for (let attempt = 0; ; attempt++) {
    try {
      fs.mkdirSync(path.dirname(RELAY_PID_FILE), { recursive: true, mode: 0o700 });
      fs.writeFileSync(RELAY_PID_FILE, JSON.stringify(initial, null, 2) + '\n', { mode: 0o600, flag: 'wx' });
      return true;
    } catch (e) {
      if (e.code !== 'EEXIST') {
        // An unwritable record must not stop the relay: writeRelayPidFile already
        // degrades the same way, and Stop has the container path as a fallback.
        console.error(`WARNING: could not claim relay pid file ${RELAY_PID_FILE}: ${e.message}`);
        return true;
      }
    }
    let raw = null;
    try { raw = fs.readFileSync(RELAY_PID_FILE, 'utf8'); } catch (_) {}
    let existing = null;
    try { existing = JSON.parse(raw); } catch (_) {}
    if (existing && existing.pid !== process.pid && relayPidRecordLive(existing.pid)) {
      const session = existing.agent_session ? `, tmux session ${existing.agent_session}` : '';
      console.error(`A local relay is already running on this instance record (PID ${existing.pid}${session}). ` +
        `Run \`just contribute-stop\` first, or start this relay as a different instance (HIVE_CONTRIBUTOR_INSTANCE).`);
      return false;
    }
    if (attempt >= 2) {
      // Still stale or unreadable after repeated replace attempts. An
      // unwritable record must not stop the relay, so fall back to the plain
      // overwrite writeRelayPidFile performs next; the guard's start-time
      // check and Stop remain the safety nets.
      return true;
    }
    // Replace the stale record and retry the exclusive claim.
    replaceStaleRelayPidRecord(raw);
  }
}

// replaceStaleRelayPidRecord clears the pid record at RELAY_PID_FILE for the
// caller's next exclusive claim. raw is what that record read as when it was
// judged stale. The shared path is never renamed or parked beside itself: a
// rename takes a racing winner's live record off the shared path for the whole
// inspect/restore window, a third starter claiming the freed path in that gap
// makes the restore refuse (EEXIST), and the live record is stranded under a
// name Stop's contributor-relay.*.pid scan never finds. Instead the discard is
// serialized against every other starter's replace by an exclusive lock file
// next to the record, and under that lock the record is unlinked only if it
// still equals the bytes that were judged stale:
//
//   - the same bytes that were read (raw, or unreadable where the claimer's
//     read was unreadable too — the same corrupt record)? Unlink it, and the
//     caller's 'wx' claim has the freed path.
//   - different bytes? A starter claimed in between and its record was never
//     judged stale: leave it on the shared path, and the caller's next 'wx'
//     pass fails against it, re-reads it, and refuses that relay as live.
//
// The lock file lives outside the contributor-relay.*.pid pattern Stop scans
// and is removed on release; a lock left behind by a crashed holder is
// cleared by the next starter once its holder is gone (or the lock is old) —
// by capturing the lock with an atomic rename first, never a blind unlink,
// so two starters racing on the same debris cannot delete each other's fresh
// re-take of the lock path.
function replaceStaleRelayPidRecord(raw) {
  if (!acquireRelayPidRecordLock()) return;
  try {
    let current = null;
    try { current = fs.readFileSync(RELAY_PID_FILE, 'utf8'); } catch (_) {}
    if (current === raw) {
      try { fs.unlinkSync(RELAY_PID_FILE); } catch (_) {}
    }
  } finally {
    releaseRelayPidRecordLock();
  }
}

const RELAY_PID_LOCK_FILE = `${RELAY_PID_FILE}.lock`;
// The replace's critical section is one read and one conditional unlink —
// microseconds — so a lock held meaningfully longer than staleMs is debris
// from a crashed or wedged holder, not contention worth waiting out. waitMs
// caps how long a live, fresh holder is waited for before the claimer gives
// up on the guarded replace (its claim loop re-reads the record on the next
// pass, so a live relay is still refused). pollMs is the wait between
// inspections of a held lock. Mutable for the tests via __setPidLockTimings.
const relayPidLockTimings = { waitMs: 2000, staleMs: 10000, pollMs: 20 };
// Parking-spot counter for captured locks: makes every parked name unique to
// this process and capture, so one capture can never collide with (and
// overwrite) another's parked file.
let relayPidLockParkedSeq = 0;

// acquireRelayPidRecordLock takes the stale-record replace lock: an exclusive
// 'wx' create of a lock file naming this pid. A lock whose holder is gone, or
// that has outlived staleMs, is debris and is cleared — atomically, by
// capturing the lock file with a rename (stealRelayPidRecordLock) rather than
// a blind unlink, so two starters that both judge the same dead holder's lock
// debris cannot each delete the other's fresh 'wx' re-take of the path and
// both end up inside the critical section. A live fresh holder is waited
// out. Returns false when the lock cannot be taken, and the caller then
// skips the guarded replace rather than block its start.
function acquireRelayPidRecordLock() {
  const deadline = Date.now() + relayPidLockTimings.waitMs;
  for (;;) {
    try {
      fs.mkdirSync(path.dirname(RELAY_PID_FILE), { recursive: true, mode: 0o700 });
      fs.writeFileSync(RELAY_PID_LOCK_FILE, `${process.pid}\n`, { mode: 0o600, flag: 'wx' });
      return true;
    } catch (e) {
      if (e.code !== 'EEXIST') return false;
    }
    if (Date.now() >= deadline) return false;
    let holder = NaN;
    let heldSince = 0;
    try {
      heldSince = fs.statSync(RELAY_PID_LOCK_FILE).mtimeMs;
      holder = parseInt(fs.readFileSync(RELAY_PID_LOCK_FILE, 'utf8').trim(), 10);
    } catch (_) {
      // Vanished between the failed create and the inspection; retry the
      // exclusive create against whoever holds the path now.
      continue;
    }
    const holderLive = Number.isInteger(holder) && holder > 0 && relayPidRecordLive(holder);
    if (!holderLive || Date.now() - heldSince >= relayPidLockTimings.staleMs) {
      // Debris: a holder that is gone (or a lock that is old or names no
      // readable pid) is captured and cleared, and the loop retries the
      // exclusive create.
      stealRelayPidRecordLock();
      continue;
    }
    sleepMs(relayPidLockTimings.pollMs);
  }
}

// stealRelayPidRecordLock removes a lock that acquireRelayPidRecordLock
// judged debris. The shared lock path is never unlinked on the strength of an
// earlier read — that is a check-then-unlink race: two starters that both
// judge a crashed holder's lock dead would each unlink the path, the second
// deleting the first's fresh 'wx' claim, and both would hold the "exclusive"
// lock at once. Instead the debris lock is CAPTURED with an atomic rename to
// a name unique to this stealer: only one racing stealer's rename can hold
// any given lock file, the others find the path gone and retry the create.
// The captured file is then re-judged on its own bytes — the lock may have
// changed hands between the inspection and the capture (another stealer's
// clear, then a live starter's re-take) — and destroyed only while it is
// STILL debris; a live holder's lock is linked back onto the shared path,
// where the claim loop's next inspection sees it and waits it out. Returns
// true when the debris lock was removed.
function stealRelayPidRecordLock() {
  const parked = `${RELAY_PID_LOCK_FILE}.stale-${process.pid}-${relayPidLockParkedSeq++}`;
  try {
    fs.renameSync(RELAY_PID_LOCK_FILE, parked);
  } catch (_) {
    // The lock vanished (another stealer captured it first) or the rename is
    // not permitted: the create loop re-inspects whatever holds the path now.
    return false;
  }
  let holder = NaN;
  let heldSince = 0;
  try {
    heldSince = fs.statSync(parked).mtimeMs;
    holder = parseInt(fs.readFileSync(parked, 'utf8').trim(), 10);
  } catch (_) {}
  const holderLive = Number.isInteger(holder) && holder > 0 && relayPidRecordLive(holder);
  if (!holderLive || Date.now() - heldSince >= relayPidLockTimings.staleMs) {
    try { fs.unlinkSync(parked); } catch (_) {}
    return true;
  }
  // The lock changed hands after it was judged debris: what was captured is a
  // live holder's lock, not the debris. Put it back.
  restoreParkedRelayPidLock(parked);
  return false;
}

// restoreParkedRelayPidLock links a captured (parked) lock back onto the
// shared path. The hard link refuses to clobber the path should a further
// starter have 'wx'-claimed it while the lock was parked; in that case the
// path is already guarded by that starter's lock and the parked file is
// dropped — its holder is double-entered with the path's new holder either
// way, and a file parked beside the lock is litter nothing ever cleans.
function restoreParkedRelayPidLock(parked) {
  try { fs.linkSync(parked, RELAY_PID_LOCK_FILE); } catch (_) {}
  try { fs.unlinkSync(parked); } catch (_) {}
}

// releaseRelayPidRecordLock drops the replace lock — but only while it still
// names this pid. A lock stolen from a wedged holder may have been re-taken
// by another starter by the time the old holder's finally runs, and that old
// holder must not unlink the new holder's lock. The ownership check cannot
// be a plain read-then-unlink either (the same race in reverse: the lock can
// change hands between the read and the unlink), so the lock is captured
// with a rename first and dropped only while the captured file still names
// this pid; a lock that names someone else is linked back onto the path.
function releaseRelayPidRecordLock() {
  try {
    if (fs.readFileSync(RELAY_PID_LOCK_FILE, 'utf8').trim() !== String(process.pid)) return;
  } catch (_) {
    return; // nothing to release
  }
  const parked = `${RELAY_PID_LOCK_FILE}.release-${process.pid}-${relayPidLockParkedSeq++}`;
  try {
    fs.renameSync(RELAY_PID_LOCK_FILE, parked);
  } catch (_) {
    return; // already gone
  }
  let ours = false;
  try { ours = fs.readFileSync(parked, 'utf8').trim() === String(process.pid); } catch (_) {}
  if (ours) {
    try { fs.unlinkSync(parked); } catch (_) {}
    return;
  }
  restoreParkedRelayPidLock(parked);
}

function removeRelayPidFile() {
  try { fs.unlinkSync(RELAY_PID_FILE); } catch (_) {}
}

function writeHubsSeenNow() {
  hubsSeenWriteTimer = null;
  if (!hubsSeenDirty) return;
  const seen = {};
  for (const hub of hubs) {
    if (hub.lastSeenAt) {
      const key = hub.sourceURL || hubPublicURL(hub.url);
      // Keep legacy timestamps byte-compatible; scoped subscriptions carry
      // per-profile status so shared URLs do not hide an unsupported profile.
      if (hub.repoScope !== null || hub.scopeSent) {
        const previous = seen[key];
        const subscriptions = previous && typeof previous === 'object' ? previous.subscriptions : {};
        subscriptions[hub.contributorId || ''] = hub.scopeUnsupported ? 'unsupported' : (hub.scopePending ? 'pending' : (hub.repoScope === null ? 'all' : (hub.repoScope.length ? 'selected' : 'empty')));
        seen[key] = { last_seen: hub.lastSeenAt, subscriptions };
      } else if (!seen[key] || typeof seen[key] === 'string') seen[key] = hub.lastSeenAt;
    }
  }
  try {
    fs.mkdirSync(path.dirname(HUBS_SEEN_FILE), { recursive: true, mode: 0o700 });
    fs.writeFileSync(HUBS_SEEN_FILE, JSON.stringify(seen, null, 2) + '\n', { mode: 0o600 });
    hubsSeenDirty = false;
    lastHubsSeenWrite = Date.now();
  } catch (e) {
    console.error(`WARNING: could not write hub last-seen file ${HUBS_SEEN_FILE}: ${e.message}`);
  }
}

function recordHubSeen(hub, now = Date.now()) {
  if (!hub) return;
  hub.lastSeenAt = new Date(now).toISOString();
  hubsSeenDirty = true;
  const wait = Math.max(0, HUBS_SEEN_MIN_WRITE_MS - (now - lastHubsSeenWrite));
  if (wait === 0) {
    writeHubsSeenNow();
  } else if (!hubsSeenWriteTimer) {
    hubsSeenWriteTimer = setTimeout(writeHubsSeenNow, wait);
    if (typeof hubsSeenWriteTimer.unref === 'function') hubsSeenWriteTimer.unref();
  }
}

function activityAttemptKey(taskId, taskGen) {
  return `${taskId}\u0000${taskGen == null ? '' : taskGen}`;
}

function assignmentRepositoryID(msg) {
  let forge = msg.forge, host = msg.host;
  if (!forge && !host && typeof msg.url === 'string') {
    try {
      const url = new URL(msg.url);
      if (url.protocol === 'https:' && url.host === 'github.com' &&
          url.pathname.toLowerCase().startsWith(`/${String(msg.repo).toLowerCase()}/`)) {
        forge = 'github'; host = 'github.com';
      }
    } catch (_) {}
  }
  return canonicalRepositoryID(`${forge}/${host}/${msg.repo}`);
}

// Only identity fields are copied: the assignment also carries the prompt,
// a task-scoped token and MCP config, none of which may reach the store.
function activityTaskFacts(hub, msg) {
  const number = Number(msg.number);
  return {
    hub: hub ? (hub.sourceURL || hubPublicURL(hub.url)) : '',
    contributor_id: (hub && hub.contributorId) || '',
    repository: assignmentRepositoryID(msg) || '',
    repo: typeof msg.repo === 'string' ? msg.repo : '',
    number: Number.isSafeInteger(number) && number > 0 ? number : undefined,
    kind: typeof msg.kind === 'string' ? msg.kind : '',
    task_id: String(msg.task_id),
    task_gen: msg.task_gen == null ? undefined : msg.task_gen,
  };
}

function noteTaskAttemptStart(hub, msg) {
  if (!msg || msg.task_id == null || isLocalOnlyTaskId(msg.task_id)) return;
  const facts = {
    ...activityTaskFacts(hub, msg),
    started_at: new Date().toISOString(),
  };
  activityAttempts.set(activityAttemptKey(msg.task_id, msg.task_gen), facts);
  noteAuditTaskStart(hub, msg, facts);
}

// Terminal frames all pass through sendTo; a frame for an attempt this relay
// never started (an assignment rejected before work began) is not activity.
function recordActivityForFrame(msg) {
  if (!msg || (msg.type !== 'task_complete' && msg.type !== 'task_failed')) return;
  // Rejecting a duplicate offer of the running task is not its outcome.
  if (msg.type === 'task_failed' && msg.reason === 'Already has active task') return;
  const key = activityAttemptKey(msg.task_id, msg.task_gen);
  const facts = activityAttempts.get(key);
  if (!facts) return;
  activityAttempts.delete(key);
  endCommandAudit(facts);
  // The terminal frame's token counts and model go on the row so `hivectl
  // hives audit` can price the task (#24846 H18); counts only, never a price.
  if (msg.usage && typeof msg.usage === 'object') facts.usage = msg.usage;
  if (typeof msg.model === 'string' && msg.model) facts.model = msg.model;
  appendTaskActivity(facts, msg.type === 'task_complete' ? 'success' : 'failure');
}

function recordCancelledActivity(task) {
  if (!task) return;
  const key = activityAttemptKey(task.task_id, task.task_gen);
  const facts = activityAttempts.get(key);
  if (!facts) return;
  activityAttempts.delete(key);
  endCommandAudit(facts);
  appendTaskActivity(facts, 'cancelled');
}

function readActivityRecords() {
  let raw;
  try { raw = fs.readFileSync(RELAY_ACTIVITY_FILE, 'utf8'); } catch (_) { return []; }
  const records = [];
  for (const line of raw.split('\n')) {
    if (!line.trim()) continue;
    try {
      const record = JSON.parse(line);
      if (relayAudit.isAuditRow(record)) records.push(record);
    } catch (_) {}
  }
  return records;
}

function pruneActivityRecords(records, now = Date.now()) {
  return relayAudit.pruneAuditRows(records, {
    now,
    retentionDays: RELAY_ACTIVITY_RETENTION_DAYS,
    maxTerminal: RELAY_ACTIVITY_MAX_ENTRIES,
    maxLifecycle: RELAY_AUDIT_LIFECYCLE_MAX_ENTRIES,
    maxCommandBytes: RELAY_AUDIT_COMMANDS_MAX_BYTES,
  });
}

// writeActivityRecords is the store's one write path: 0700 directory, 0600
// temp file, atomic rename. Throws; callers log and carry on.
function writeActivityRecords(records) {
  const dir = path.dirname(RELAY_ACTIVITY_FILE);
  fs.mkdirSync(dir, { recursive: true, mode: 0o700 });
  const tmp = `${RELAY_ACTIVITY_FILE}.${process.pid}.tmp`;
  fs.writeFileSync(tmp, records.map(r => JSON.stringify(r)).join('\n') + '\n', { mode: 0o600 });
  try { fs.chmodSync(tmp, 0o600); } catch (_) {}
  fs.renameSync(tmp, RELAY_ACTIVITY_FILE);
}

function appendTaskActivity(facts, outcome, now = Date.now()) {
  // Keyed by subscription (hub + contributor) and Hive task/lease generation,
  // so a replayed frame or a reconnect cannot count one attempt twice. A scope
  // refusal is an offer, not a run, so it never shadows a later execution.
  const key = [facts.hub, facts.contributor_id, facts.task_id, facts.task_gen == null ? '' : facts.task_gen,
    outcome === 'scope-refused' ? 'offer' : 'run'].join('|');
  const record = {
    v: 1,
    key,
    hub: facts.hub,
    contributor_id: facts.contributor_id || undefined,
    repository: facts.repository || undefined,
    repo: facts.repo || undefined,
    number: facts.number,
    kind: facts.kind || undefined,
    task_id: facts.task_id,
    task_gen: facts.task_gen,
    outcome,
    started_at: facts.started_at || new Date(now).toISOString(),
    ended_at: new Date(now).toISOString(),
    backend: BACKEND,
    model: MODEL || facts.model || undefined,
    usage: facts.usage || undefined,
    // #25051 H19: a task on the contributor's own model server has no marginal price.
    local_model: LOCAL_MODEL_ENDPOINT ? true : undefined,
  };
  try {
    const existing = readActivityRecords();
    if (existing.some(r => r.key === key)) return false;
    writeActivityRecords(pruneActivityRecords([...existing, record], now));
    return true;
  } catch (e) {
    console.error(`WARNING: could not record task activity in ${RELAY_ACTIVITY_FILE}: ${e.message}`);
    return false;
  }
}

// ── Leveled local audit (hivecommons/hive#13456) ────────────────────────────
//
// Levels off < lifecycle (default) < commands < reasoning, per hive
// (HIVE_RELAY_AUDIT_LEVEL, projected by `hivectl hives set <name>
// --audit-level`). A task is audited at the level its hive had when the task
// started. Terminal rows above are written at every level; everything below
// is skipped at `off`. Capture only — nothing here is sent to any hive.

function auditLevelForHub(hub) {
  return (hub && relayAudit.normalizeAuditLevel(hub.auditLevel)) || relayAudit.AUDIT_DEFAULT_LEVEL;
}

// Lifecycle rows can arrive after a task's terminal frame (the exit sweep's
// stash runs last), so facts outlive activityAttempts for a short while.
const AUDIT_FACTS_MEMORY = 16;
const auditTaskFacts = new Map();

function rememberAuditFacts(facts) {
  const key = activityAttemptKey(facts.task_id, facts.task_gen);
  auditTaskFacts.delete(key);
  auditTaskFacts.set(key, facts);
  while (auditTaskFacts.size > AUDIT_FACTS_MEMORY) auditTaskFacts.delete(auditTaskFacts.keys().next().value);
}

function auditFactsForTask(task) {
  if (!task || task.task_id == null) return null;
  return auditTaskFacts.get(activityAttemptKey(String(task.task_id), task.task_gen)) || null;
}

// Identity only: the same fields a terminal row carries, never the payload.
function auditIdentity(facts) {
  return {
    hub: facts.hub,
    contributor_id: facts.contributor_id || undefined,
    repository: facts.repository || undefined,
    repo: facts.repo || undefined,
    number: facts.number,
    kind: facts.kind || undefined,
    task_id: facts.task_id,
    task_gen: facts.task_gen,
  };
}

function auditText(value, maxBytes = 512) {
  return relayAudit.truncateBytes(relayAudit.redactAuditText(sanitizeHubText(String(value == null ? '' : value)), RELAY_SECRET_PATTERNS), maxBytes);
}

// Events that describe a whole attempt are written once even when the frame
// that triggers them is replayed; token renewals, holds and stashes repeat.
const AUDIT_ONCE_PER_ATTEMPT = new Set(['assigned', 'declined', 'token_received', 'mcp_configured', 'pr_opened', 'revoked']);

function appendAuditRows(rows, now = Date.now()) {
  if (!rows.length) return false;
  try {
    const existing = readActivityRecords();
    const fresh = rows.filter(row => !AUDIT_ONCE_PER_ATTEMPT.has(row.event) || !existing.some(r =>
      r.event === row.event && r.hub === row.hub && r.contributor_id === row.contributor_id &&
      r.task_id === row.task_id && r.task_gen === row.task_gen));
    if (!fresh.length) return false;
    writeActivityRecords(pruneActivityRecords([...existing, ...fresh], now));
    return true;
  } catch (e) {
    console.error(`WARNING: could not record relay audit in ${RELAY_ACTIVITY_FILE}: ${e.message}`);
    return false;
  }
}

function recordLifecycleEvent(facts, event, fields = {}, now = Date.now()) {
  if (!facts || facts.task_id == null) return false;
  if (!relayAudit.auditLevelAtLeast(facts.audit_level, 'lifecycle')) return false;
  return appendAuditRows([{
    v: 2,
    level: 'lifecycle',
    event,
    ts: new Date(now).toISOString(),
    ...auditIdentity(facts),
    ...fields,
  }], now);
}

function noteAuditTaskStart(hub, msg, facts) {
  facts.audit_level = auditLevelForHub(hub);
  facts.token_gens = [];
  rememberAuditFacts(facts);
  const commands = relayAudit.auditLevelAtLeast(facts.audit_level, 'commands');
  const headless = CONTRIBUTOR_MODE === MODE_HEADLESS;
  if (commands && currentTask === msg) beginCommandAudit(facts);
  recordLifecycleEvent(facts, 'assigned', {
    backend: BACKEND,
    // At `commands` and above, say whether the shim can see this task's
    // commands, so an absence of command rows is distinguishable from
    // "nothing ran" (the entrypoint's first launch predates the shim).
    capture: commands ? ((headless || auditShimInPane) && facts.command_audit ? 'shim' : 'none') : undefined,
  });
  if (msg.github_token) noteAuditTokenEvent(facts, 'token_received');
}

function noteAuditTokenEvent(facts, event, now = Date.now()) {
  if (!facts) return;
  const gen = (facts.token_gens.length ? facts.token_gens[facts.token_gens.length - 1].gen : 0) + 1;
  facts.token_gens.push({ at: now, gen });
  recordLifecycleEvent(facts, event, { token_gen: gen }, now);
}

function auditTokenGenAt(facts, ts) {
  const t = Date.parse(ts);
  let gen;
  for (const entry of (facts && facts.token_gens) || []) {
    if (!Number.isFinite(t) || entry.at <= t) gen = entry.gen;
  }
  return gen;
}

// recordAuditForFrame turns outgoing frames into lifecycle rows. Called from
// sendTo BEFORE recordActivityForFrame, while the attempt is still tracked.
function recordAuditForFrame(hub, msg) {
  if (!msg || msg.task_id == null || isLocalOnlyTaskId(msg.task_id)) return;
  const key = activityAttemptKey(msg.task_id, msg.task_gen);
  const tracked = activityAttempts.get(key);
  // A task_failed for an attempt this relay never started is a rejection.
  const declined = msg.type === 'task_declined' || (msg.type === 'task_failed' && !tracked && !auditFactsForTask(msg));
  if (declined) {
    const facts = {
      hub: hub ? (hub.sourceURL || hubPublicURL(hub.url)) : '',
      contributor_id: (hub && hub.contributorId) || '',
      task_id: String(msg.task_id),
      task_gen: msg.task_gen == null ? undefined : msg.task_gen,
      audit_level: auditLevelForHub(hub),
    };
    recordLifecycleEvent(facts, 'declined', { reason: auditText(msg.reason || 'unspecified', 256) });
    return;
  }
  const facts = tracked && auditFactsForTask(msg);
  if (!facts) return;
  if (msg.type === 'task_complete' && typeof msg.pr_url === 'string' && /^https:\/\//.test(msg.pr_url)) {
    recordLifecycleEvent(facts, 'pr_opened', { url: auditText(msg.pr_url, 512) });
  } else if (msg.type === 'task_progress') {
    const blocked = msg.status === 'blocked_on_human';
    if (blocked && !facts.blocked_on_human) recordLifecycleEvent(facts, 'blocked_on_human');
    facts.blocked_on_human = blocked;
  }
}

function recordCurrentTaskAuditEvent(event, fields) {
  recordLifecycleEvent(auditFactsForTask(currentTask), event, fields);
}

// ── `commands` / `reasoning`: the gh/git PATH shim ──────────────────────────

let auditShimInPane = false;
let auditShimWarned = false;
let auditDrainTimer = null;

function anyHubAuditsCommands() {
  return hubs.some(h => !h.disabled && relayAudit.auditLevelAtLeast(auditLevelForHub(h), 'commands'));
}

// installAuditShim writes the gh and git wrappers into RELAY_AUDIT_SHIM_DIR
// (0700). Returns the directory, or '' when the shim cannot be installed — in
// which case commands are simply not captured; the task is unaffected.
function installAuditShim() {
  const shim = path.join(__dirname, 'lib', 'relay-audit-shim.js');
  try {
    if (!fs.existsSync(shim)) return '';
    fs.mkdirSync(RELAY_AUDIT_SHIM_DIR, { recursive: true, mode: 0o700 });
    try { fs.chmodSync(RELAY_AUDIT_DIR, 0o700); fs.chmodSync(RELAY_AUDIT_SHIM_DIR, 0o700); } catch (_) {}
    for (const op of ['gh', 'git']) {
      const file = path.join(RELAY_AUDIT_SHIM_DIR, op);
      const body = `#!/bin/sh\nexec ${shellQuote(process.execPath)} ${shellQuote(shim)} ${shellQuote(RELAY_AUDIT_STATE_FILE)} ${op} "$@"\n`;
      let current = null;
      try { current = fs.readFileSync(file, 'utf8'); } catch (_) {}
      if (current === body) continue;
      const tmp = `${file}.${process.pid}.tmp`;
      fs.writeFileSync(tmp, body, { mode: 0o700 });
      try { fs.chmodSync(tmp, 0o700); } catch (_) {}
      fs.renameSync(tmp, file);
    }
    return RELAY_AUDIT_SHIM_DIR;
  } catch (e) {
    console.error(`WARNING: could not install the relay audit shim in ${RELAY_AUDIT_SHIM_DIR}: ${e.message} — commands will not be audited`);
    return '';
  }
}

// withAuditShimPath prefixes the CLI launch the relay types into the pane with
// a PATH that starts at the shim directory. The assignment applies to that one
// command — the pane's shell, shell rc files and the image are untouched.
function withAuditShimPath(launchCmd) {
  auditShimInPane = false;
  if (!anyHubAuditsCommands()) return launchCmd;
  if (/[;&|()`<>\n]/.test(launchCmd)) {
    if (!auditShimWarned) console.error('WARNING: the CLI launch command is compound; commands-level audit cannot prefix its PATH and will record capture "none"');
    auditShimWarned = true;
    return launchCmd;
  }
  const dir = installAuditShim();
  if (!dir) return launchCmd;
  auditShimInPane = true;
  return `PATH=${shellQuote(dir)}:"$PATH" ${launchCmd}`;
}

// headlessAuditEnv is the headless counterpart: the one-shot child's env.
function headlessAuditEnv(env) {
  const facts = auditFactsForTask(currentTask);
  if (!facts || !facts.command_audit) return env;
  const dir = installAuditShim();
  if (!dir) return env;
  return { ...env, PATH: [dir, env.PATH || ''].filter(Boolean).join(path.delimiter) };
}

function writeAuditState(state) {
  fs.mkdirSync(RELAY_AUDIT_DIR, { recursive: true, mode: 0o700 });
  const tmp = `${RELAY_AUDIT_STATE_FILE}.${process.pid}.tmp`;
  fs.writeFileSync(tmp, JSON.stringify(state), { mode: 0o600 });
  try { fs.chmodSync(tmp, 0o600); } catch (_) {}
  fs.renameSync(tmp, RELAY_AUDIT_STATE_FILE);
}

// beginCommandAudit tells the shim which task is current and at what level.
// The state holds identifiers, paths and the redaction patterns — no token.
function beginCommandAudit(facts) {
  const dir = installAuditShim();
  if (!dir) return;
  const resolve = op => relayAudit.resolveRealBinary(op, null, process.env.PATH, dir);
  try {
    try { fs.unlinkSync(RELAY_AUDIT_SPOOL_FILE); } catch (_) {}
    writeAuditState({
      v: 1,
      level: facts.audit_level,
      task_id: facts.task_id,
      task_gen: facts.task_gen,
      checkout: taskCheckoutDir(facts.repo) || AGENT_CWD || activeWorkspaceDir,
      spool: RELAY_AUDIT_SPOOL_FILE,
      real: { gh: resolve('gh'), git: resolve('git') },
      secret_patterns: relayAudit.serializeSecretPatterns(RELAY_SECRET_PATTERNS),
    });
    facts.command_audit = true;
  } catch (e) {
    console.error(`WARNING: could not start command audit in ${RELAY_AUDIT_DIR}: ${e.message}`);
    return;
  }
  if (auditDrainTimer) clearInterval(auditDrainTimer);
  auditDrainTimer = setInterval(() => {
      try { drainCommandSpool(facts); } catch (err) { console.error('Error in audit drain:', err); }
    }, RELAY_AUDIT_DRAIN_MS);
  if (typeof auditDrainTimer.unref === 'function') auditDrainTimer.unref();
}

function endCommandAudit(facts) {
  if (!facts || !facts.command_audit) return;
  drainCommandSpool(facts);
  facts.command_audit = false;
  if (auditDrainTimer) { clearInterval(auditDrainTimer); auditDrainTimer = null; }
  try { fs.unlinkSync(RELAY_AUDIT_STATE_FILE); } catch (_) {}
}

// Transcript tail read for reconciliation/reasoning. Larger than the model
// detector's window because tool output sits between turns; only assistant
// text and tool calls survive parsing (relayAudit.parseTranscriptEntries).
const AUDIT_TRANSCRIPT_TAIL_BYTES = 262144;

function auditTranscriptFile() {
  if (BACKEND === 'claude' || BACKEND === 'litellm') return newestByMtime(claudeTranscriptFiles());
  if (BACKEND === 'copilot') return newestByMtime(copilotTranscriptFiles());
  return null;
}

function loadAuditTranscriptEntries() {
  try {
    const file = auditTranscriptFile();
    if (!file) return null;
    return relayAudit.parseTranscriptEntries(BACKEND, readFileTail(file, AUDIT_TRANSCRIPT_TAIL_BYTES).split('\n'));
  } catch (_) {
    return null;
  }
}

// drainCommandSpool moves the shim's rows into the store, adding the task's
// identity, the token generation each command ran under and — at reasoning —
// the agent's stated reason. Rows for any other task are dropped.
function drainCommandSpool(facts, now = Date.now()) {
  if (!facts) return 0;
  const ingest = `${RELAY_AUDIT_SPOOL_FILE}.${process.pid}.ingest`;
  try { fs.renameSync(RELAY_AUDIT_SPOOL_FILE, ingest); } catch (_) { return 0; }
  let raw = '';
  try { raw = fs.readFileSync(ingest, 'utf8'); } catch (_) {}
  try { fs.unlinkSync(ingest); } catch (_) {}
  const rows = [];
  for (const line of raw.split('\n')) {
    if (!line.trim()) continue;
    let row;
    try { row = JSON.parse(line); } catch (_) { continue; }
    if (!row || row.event !== relayAudit.COMMAND_EVENT || String(row.task_id) !== String(facts.task_id)) continue;
    if (!relayAudit.auditLevelAtLeast(facts.audit_level, row.level)) continue;
    rows.push(row);
  }
  if (!rows.length) return 0;
  const reasoning = relayAudit.auditLevelAtLeast(facts.audit_level, 'reasoning');
  const entries = loadAuditTranscriptEntries();
  const out = rows.map(row => {
    const bound = entries
      ? relayAudit.bindCommandReason(entries, row, { includeReason: reasoning, patterns: RELAY_SECRET_PATTERNS })
      : (reasoning ? { reason_source: 'unavailable' } : {});
    return {
      ...row,
      ...auditIdentity(facts),
      task_gen: facts.task_gen,
      token_gen: auditTokenGenAt(facts, row.ts),
      ...bound,
    };
  });
  appendAuditRows(out, now);
  return out.length;
}

function injectGhToken(token) {
  const dir = path.dirname(GH_TOKEN_CACHE);
  try { fs.mkdirSync(dir, { recursive: true }); } catch (_) {}
  // A failed write must never throw out of handleMessage: task_assign calls
  // this before task_accepted is sent, so an unwritable cache path (EACCES on
  // a root-owned directory, HIVE_GH_TOKEN_CACHE pointing somewhere bad) would
  // crash the relay on every assignment that carries a token — a crash loop,
  // not a degraded mode. The agent can still work with its own GH_TOKEN, so
  // log loudly and carry on.
  try {
    fs.writeFileSync(GH_TOKEN_CACHE, token, { mode: 0o600 });
  } catch (e) {
    console.error(`Failed to write GitHub token cache ${GH_TOKEN_CACHE}: ${e.message} — continuing without it`);
  }
}

function installTaskMCPConfig(mcp) {
  if (!mcp || !mcp.url || !mcp.token) return;
  const config = {
    mcpServers: {
      hive_task: {
        type: 'http',
        url: mcp.url,
        headers: { Authorization: `Bearer ${mcp.token}` },
      },
    },
  };
  if (mcp.expires_at) config.mcpServers.hive_task.expires_at = mcp.expires_at;
  try {
    fs.mkdirSync(path.dirname(MCP_CONFIG_FILE), { recursive: true });
    fs.writeFileSync(MCP_CONFIG_FILE, JSON.stringify(config, null, 2), { mode: 0o600 });
    try { fs.chmodSync(MCP_CONFIG_FILE, 0o600); } catch (_) {}
    const projectMCP = path.join(AGENT_CWD || process.cwd(), '.mcp.json');
    if (projectMCP !== MCP_CONFIG_FILE) {
      try {
        fs.writeFileSync(projectMCP, JSON.stringify(config, null, 2), { mode: 0o600 });
        try { fs.chmodSync(projectMCP, 0o600); } catch (_) {}
      } catch (e) {
        console.error(`Failed to write project MCP config ${projectMCP}: ${e.message} — keeping ${MCP_CONFIG_FILE}`);
      }
    }
    process.env.HIVE_MCP_CONFIG_FILE = MCP_CONFIG_FILE;
    process.env.MCP_CONFIG_FILE = MCP_CONFIG_FILE;
    console.log(`Task MCP config installed at ${MCP_CONFIG_FILE}`);
    // The event only: the config itself (URL, bearer) is never audited.
    recordCurrentTaskAuditEvent('mcp_configured');
  } catch (e) {
    console.error(`Failed to write Task MCP config ${MCP_CONFIG_FILE}: ${e.message} — continuing without remote MCP`);
  }
}

function forgejoBase(task) {
  if (!task || task.forge !== 'forgejo' || !/^[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+$/.test(task.repo || '') ||
      task.repo.split('/').some(part => part === '.' || part === '..')) return '';
  try {
    const u = new URL(task.forge_url);
    if (u.protocol !== 'https:' || u.username || u.password ||
        u.search || u.hash || (u.pathname !== '/' && u.pathname !== '') ||
        u.host.toLowerCase() !== String(task.host || '').toLowerCase()) return '';
    return u.origin;
  } catch (_) { return ''; }
}

function injectForgejoToken(token) {
  const temporary = `${FORGEJO_TOKEN_CACHE}.${randomUUID()}`;
  try {
    fs.mkdirSync(path.dirname(FORGEJO_TOKEN_CACHE), { recursive: true });
    fs.writeFileSync(temporary, token, { mode: 0o600, flag: 'wx' });
    fs.renameSync(temporary, FORGEJO_TOKEN_CACHE);
    return true;
  } catch (_) {
    try { fs.unlinkSync(temporary); } catch (_) {}
    return false;
  }
}

// forgejoTaskBranch is the one branch a Forgejo task's PR may come from. Every
// contributor task on a repo shares one Forgejo user (contributor_login), so the
// PR author alone cannot tell this task's PR from another contributor's.
function forgejoTaskBranch(task) {
  const id = String((task && task.task_id) || '').replace(/[^A-Za-z0-9._-]+/g, '-').replace(/^[-.]+|[-.]+$/g, '');
  return id ? `hive-task/${id}` : '';
}

// forgejoAPIAllowed keeps the relay's own Forgejo calls on the task's
// repository (plus GET /user): the credential is meant for that repository
// alone, so the relay never sends it anywhere else.
function forgejoAPIAllowed(task, method, endpoint) {
  if (endpoint === '/user') return method === 'GET';
  const prefix = `/repos/${task.repo}/`;
  return endpoint.startsWith(prefix) && !endpoint.slice(prefix.length).split('/').some(part => part === '..' || part === '.' || part === '');
}

function forgejoAPI(task, method, endpoint, body) {
  const base = forgejoBase(task);
  if (!base || !/^\/[A-Za-z0-9_./%-]+$/.test(endpoint) || !forgejoAPIAllowed(task, method, endpoint)) throw new Error('invalid Forgejo target');
  const token = fs.readFileSync(FORGEJO_TOKEN_CACHE, 'utf8').trim();
  if (!token || /[\r\n]/.test(token)) throw new Error('missing Forgejo credential');
  // curl reads the header from stdin, not argv or a URL. No redirect following.
  const quote = s => `"${String(s).replace(/\\/g, '\\\\').replace(/"/g, '\\"')}"`;
  let config = `url = ${quote(base + '/api/v1' + endpoint)}\nheader = ${quote('Authorization: token ' + token)}\n`;
  config += `request = ${quote(method)}\nheader = "Content-Type: application/json"\n`;
  if (body !== undefined) config += `data = ${quote(JSON.stringify(body))}\n`;
  try {
    const raw = execFileSync('curl', ['-q', '--config', '-', '--silent', '--show-error', '--fail', '--max-time', '20'], { input: config, encoding: 'utf8', timeout: 21000, stdio: ['pipe', 'pipe', 'pipe'] });
    return raw ? JSON.parse(raw) : null;
  } catch (_) { throw new Error('Forgejo API request failed'); }
}

const CLI_READY_POLL_MS = 2000;
const CLI_READY_TIMEOUT_MS = 600000;
const CONTAINER_NAME = process.env.HIVE_CONTAINER_NAME || 'hive-contributor';
// ATTACH_COMMAND is the paste-able command that puts a human on the CLI's tmux
// pane. It is computed once, here, because it is printed at the one moment a
// wrong answer really costs: the "needs authentication" banner fires when the
// agent is BLOCKED and a person must intervene, so a command that fails is
// worse than no command at all (kubestellar/hive#5145).
//
// Two facts the relay cannot infer and so is told:
//
//   * HIVE_CONTAINER_NAME is set ONLY by the container arm of the
//     `just contribute-hive` recipe. Local mode runs this relay directly on the
//     host, beside the tmux server it drives — there is no container to exec
//     into, and the hint is plain `tmux attach`, which is what the recipe's own
//     status line four lines earlier already says.
//   * HIVE_CONTAINER_RUNTIME carries the engine the recipe resolved. A
//     container cannot see its own launcher, so hardcoding "docker" handed
//     every podman operator a command that fails. It defaults to docker, so a
//     bare-docker launch prints exactly what it printed before.
const CONTAINER_RUNTIME = process.env.HIVE_CONTAINER_RUNTIME || 'docker';
// HIVE_ISOLATION_CLASS — the isolation class the LAUNCHER names, e.g.
// "microvm-krun" for a krun launch (#12200). The relay never detects it from
// inside the container; unset means nothing is declared.
const ISOLATION_CLASS = (process.env.HIVE_ISOLATION_CLASS || '').trim();
// Apptainer/Singularity use instance URIs instead of Docker's -it/name syntax.
const CONTAINER_EXEC_TARGET = ['apptainer', 'singularity'].includes(CONTAINER_RUNTIME)
  ? `instance://${CONTAINER_NAME}`
  : `-it ${CONTAINER_NAME}`;
const ATTACH_COMMAND = process.env.HIVE_CONTAINER_NAME
  ? `${CONTAINER_RUNTIME} exec ${CONTAINER_EXEC_TARGET} tmux attach -t ${TMUX_SESSION}`
  : `tmux attach -t ${TMUX_SESSION}`;

// detectCapabilities builds the OPTIONAL, client-declared capability object the
// relay reports in auth_response (kubestellar/hive#2547, declare half). Every
// entry is a cheap, honest self-report the hub STORES + SURFACES read-only and
// NEVER routes/gates on. It is best-effort: any probe that throws is simply
// omitted, so a constrained environment still authenticates unchanged. Computed
// once at startup and cached.
let cachedCapabilities = null;
function detectCapabilities() {
  if (cachedCapabilities) return cachedCapabilities;
  const caps = {
    os: process.platform,
    arch: process.arch,
    relay_protocol_version: RELAY_PROTOCOL_VERSION,
    relay_version: RELAY_VERSION,
    // Outbound negotiated capability set: names the features this relay
    // implements so the hub gates on the advertised token, not a version proxy
    // (kubestellar/hive#6954). Copied so a caller cannot mutate the constant.
    relay_capabilities: RELAY_CAPABILITIES.slice(),
  };
  if (clankerReviewSupportsBackend()) caps.relay_capabilities.push('clanker_review_v1');
  if (relaySupportsParallelFixes()) {
    caps.relay_capabilities.push('parallel_sessions');
    caps.max_parallel_fixes = FIX_PR_MAX_PARALLEL;
  }
  // Container runtime: prefer docker, then podman, else none. `command -v` is a
  // cheap presence check; failure just means the runtime is absent.
  let runtime = 'none';
  for (const rt of ['docker', 'podman']) {
    try {
      execSync(`command -v ${rt}`, { stdio: 'ignore' });
      runtime = rt;
      break;
    } catch (_) { /* not installed */ }
  }
  caps.container_runtime = runtime;
  // Isolation class (#12200): passed in by the launcher, declared verbatim,
  // display-only on the hub. Omitted entirely when the launcher set none.
  if (ISOLATION_CLASS) caps.isolation_class = ISOLATION_CLASS;
  // #23930: whether the personal token can sync a fork whose upstream changed
  // workflow files. Omitted when the start probe could not tell.
  const canUpdateWorkflows = tokenCanUpdateWorkflows(personalTokenScopes);
  if (canUpdateWorkflows !== undefined) caps.can_update_workflows = canUpdateWorkflows;
  // Credential type: the KIND of GitHub credential the relay authenticates with
  // (never the credential itself). App-token cache present → "app"; an explicit
  // GH_TOKEN/GITHUB_TOKEN in the environment → "pat"; otherwise leave unset.
  try {
    if (fs.existsSync(GH_TOKEN_CACHE)) {
      caps.credential_type = 'app';
    } else if (process.env.GH_TOKEN || process.env.GITHUB_TOKEN) {
      caps.credential_type = 'pat';
    }
  } catch (_) { /* ignore */ }
  // Agent CLI version: the hub schema, the operator docs and the Operations row
  // ("cli 1.2.3") have carried this field since the declare half shipped, but the
  // relay never populated it — so the one axis #2547's own evidence names first
  // ("an agent CLI old enough to lack a flag the prompt assumes") was the one an
  // operator could not see. Best-effort: omitted entirely when the probe fails.
  const cliVersion = detectAgentCLIVersion();
  if (cliVersion) caps.agent_cli_version = cliVersion;
  if (BACKEND === 'pi') Object.assign(caps, piReadiness(PI_SELECTION, !!cliVersion, piInvocationState, PI_ENV));
  // #22316/#22336: the eval opt-in declaration. Absent without
  // HIVE_EVAL_OPT_IN=1, so the hub offers eval work only to relays that
  // asked for it.
  const evalCaps = evalCapabilities();
  if (evalCaps) caps.eval = evalCaps;
  cachedCapabilities = caps;
  return caps;
}

function relayOSFamily() {
  if (process.env.HIVE_TEAM_OS_FAMILY) return process.env.HIVE_TEAM_OS_FAMILY.trim();
  if (process.platform === 'darwin') return 'macos';
  if (process.platform === 'win32') return 'windows';
  return process.platform;
}

function parseOSRelease(contents) {
  const out = {};
  for (const line of String(contents || '').split(/\r?\n/)) {
    const m = line.match(/^([A-Z0-9_]+)=(.*)$/);
    if (!m) continue;
    let val = m[2].trim();
    if ((val.startsWith('"') && val.endsWith('"')) || (val.startsWith("'") && val.endsWith("'"))) {
      val = val.slice(1, -1);
    }
    out[m[1]] = val.replace(/\\"/g, '"');
  }
  return out;
}

function optInTeamMetadata() {
  if (!TEAM_METADATA_ENABLED) return undefined;
  let osr = {};
  try {
    if (process.platform === 'linux' && fs.existsSync('/etc/os-release')) {
      osr = parseOSRelease(fs.readFileSync('/etc/os-release', 'utf8'));
    }
  } catch (_) { osr = {}; }
  let kernel = (process.env.HIVE_TEAM_KERNEL_RELEASE || '').trim();
  if (!kernel) {
    try { kernel = execFileSync('uname', ['-r'], { encoding: 'utf8', stdio: ['ignore', 'pipe', 'ignore'] }).trim(); } catch (_) { kernel = ''; }
  }
  const idLikeRaw = (process.env.HIVE_TEAM_OS_ID_LIKE || osr.ID_LIKE || '').trim();
  const team = {
    os_family: relayOSFamily(),
    os_release_id: (process.env.HIVE_TEAM_OS_ID || osr.ID || '').trim(),
    os_name: (process.env.HIVE_TEAM_OS_NAME || osr.NAME || '').trim(),
    os_version_id: (process.env.HIVE_TEAM_OS_VERSION_ID || osr.VERSION_ID || '').trim(),
    os_id_like: idLikeRaw ? idLikeRaw.split(/\s+/).filter(Boolean) : undefined,
    kernel_release: kernel,
    agent_backend: (process.env.HIVE_TEAM_AGENT_BACKEND || BACKEND || '').trim(),
  };
  Object.keys(team).forEach(k => {
    if (team[k] === '' || (Array.isArray(team[k]) && team[k].length === 0)) delete team[k];
  });
  return team;
}

// CLI_VERSION_PROBE_TIMEOUT_MS bounds the `<cli> --version` probe. Generous
// enough for a Node/Python CLI's cold start, short enough that a wedged binary
// costs a couple of seconds rather than the handshake.
const CLI_VERSION_PROBE_TIMEOUT_MS = 3000;
// CLI_VERSION_MAX_LEN bounds what we are willing to REPORT. The value is another
// program's stdout, so it is arbitrary text; the hub bounds it again on receipt
// (ContributorCapabilities.Sanitized) because no hub should trust a client to
// have done this.
const CLI_VERSION_MAX_LEN = 64;

// detectAgentCLIVersion asks the agent CLI this relay drives for its version.
//
// Best-effort and deliberately quiet: any failure — binary absent, flag
// unsupported, CLI wedged, output unusable — yields '' and the field is simply
// omitted, which reads as "unknown" and is exactly what every relay written
// before this change reports. Declaring nothing must always remain a working
// answer (#2547: no default may read silence as incapacity).
//
// stdin is closed (`ignore`) so a CLI that mistakes --version for an interactive
// launch gets EOF and exits rather than waiting on a terminal nobody is at;
// stderr is discarded so a warning banner cannot end up declared as a version.
function detectAgentCLIVersion() {
  try {
    // resolveBackend() maps the backend NAME to its actual binary (litellm →
    // claude), and is the same resolution the launch path uses — so the version
    // reported is the version of the CLI that will really run the work.
    const bin = (resolveBackend().cmd || BACKEND).trim();
    if (!bin) return '';
    const out = execFileSync(bin, ['--version'], {
      encoding: 'utf8',
      env: agentChildEnv(),
      timeout: CLI_VERSION_PROBE_TIMEOUT_MS,
      stdio: ['ignore', 'pipe', 'ignore'],
      killSignal: 'SIGKILL',
    });
    return sanitizeDeclaredValue(out);
  } catch (_) {
    // Nothing to log: an absent or unprobeable CLI is an ordinary, supported
    // state here, not a fault.
    return '';
  }
}

// sanitizeDeclaredValue reduces a CLI's version output to one short, printable
// line fit to declare. Takes the first non-empty line (CLIs append update
// nudges and banners), strips control characters, collapses whitespace, and
// truncates. The hub renders declarations into an operator row, so a multi-line
// or unbounded value would be its problem rather than ours.
function sanitizeRelayTerminalText(raw) {
  return String(raw || '').replace(/[\x00-\x08\x0b\x0c\x0e-\x1f\x7f\x1b]/g, '').trim();
}
function hubSenderLogin(raw) {
  if (typeof raw !== 'string') return '';
  const login = raw.trim();
  return login.toLowerCase() !== 'local' && /^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$/.test(login) ? login : '';
}


function formatOperatorMessageLine(hub, msg) {
  const text = sanitizeRelayTerminalText(msg && msg.text);
  if (!msg || !msg.id || !text) return '';
  const label = hub && (hub.sourceURL || hub.url) ? hubPublicURL(hub.sourceURL || hub.url) : 'hub';
  const login = hubSenderLogin(msg.sender);
  return login ? `${label}: Message from @${login} (hive operator): ${text}` : `${label}: Message from the hive operator: ${text}`;
}

function printOperatorMessageOnce(hub, msg) {
  if (!hub || !msg || !msg.id) return false;
  if (!hub.operatorMessageSeen) hub.operatorMessageSeen = new Set();
  if (hub.operatorMessageSeen.has(msg.id)) return false;
  const line = formatOperatorMessageLine(hub, msg);
  if (!line) return false;
  hub.operatorMessageSeen.add(msg.id);
  const decorated = process.stdout && process.stdout.isTTY && !process.env.NO_COLOR
    ? `[7m${line}[0m`
    : line;
  console.log(decorated);
  return true;
}

function sanitizeDeclaredValue(raw) {
  if (typeof raw !== 'string') return '';
  const line = raw.split('\n').map(s => s.trim()).find(Boolean) || '';
  const clean = line.replace(/[\x00-\x1f\x7f]/g, ' ').replace(/\s+/g, ' ').trim();
  // Truncate by code POINT, not code unit, so a value carrying an astral
  // character is never cut into a lone surrogate on the way out.
  const points = Array.from(clean);
  return points.length > CLI_VERSION_MAX_LEN
    ? points.slice(0, CLI_VERSION_MAX_LEN).join('').trim()
    : clean;
}

// sanitizeHubText neutralizes hub-supplied text before it reaches this
// terminal. Frames arrive from every configured hub — including third-party
// hives (multi-hub, #2846) — so their free-text fields are untrusted input:
// raw ANSI/OSC escape sequences in a title, reason, or announcement could
// rewrite the screen, retitle the terminal, or write the clipboard (OSC 52).
// Strips C0 controls, DEL, and C1 controls (U+0080–U+009F: a bare 0x9b is a
// one-byte CSI), collapses runs of whitespace, and bounds the length by code
// point. Line-oriented cousin of sanitizeDeclaredValue, which guards the
// other direction (local CLI output leaving for the hub).
const HUB_TEXT_MAX_LEN = 2000;
// modelRejectionLines is what the relay and the launch check print when a hive
// refuses a model or effort (hivecommons/hive#24110, #24112): the accepted
// models as the hive names them on its /contribute page, the effort floor, how
// to set each, and where to request another model. A hive that only has
// patterns sends accepted_models_are_patterns, since a pattern is not a value
// that can be put in AGENT_MODEL.
function modelRejectionLines(msg) {
  const models = (msg && Array.isArray(msg.accepted_models)) ? msg.accepted_models.map(sanitizeHubText).filter(Boolean) : [];
  const floor = sanitizeHubText(msg && msg.min_reasoning_effort);
  const guidance = sanitizeHubText(msg && msg.model_guidance);
  const lines = [];
  if (guidance) lines.push('', guidance);
  if (models.length) {
    lines.push('', guidance ? 'Examples of accepted model patterns:' : 'Models this hive accepts:');
    models.forEach(m => lines.push('  - ' + m));
    lines.push('');
    if (msg.accepted_models_are_patterns) {
      lines.push('Set your model to a model ID matching one of these: export AGENT_MODEL=<model-id>');
    } else {
      lines.push('Set your model to the model ID of one of these: export AGENT_MODEL=<model-id>');
    }
  }
  if (floor) {
    lines.push(`Minimum reasoning effort: ${floor}. To set it: export AGENT_REASONING_EFFORT=<level>`);
  }
  if (models.length || guidance) {
    const link = sanitizeHubText(msg.model_request_url);
    lines.push('Want to use a different model? Put in a request with a maintainer' + (/^https?:\/\//i.test(link) ? ': ' + link : '.'));
  }
  return lines;
}

function sanitizeHubText(raw) {
  if (typeof raw !== 'string') return '';
  const clean = raw
    .replace(/[\x00-\x1f\x7f\u0080-\u009f]/g, ' ')
    .replace(/\s+/g, ' ')
    .trim();
  const points = Array.from(clean);
  return points.length > HUB_TEXT_MAX_LEN
    ? points.slice(0, HUB_TEXT_MAX_LEN).join('').trim()
    : clean;
}

// Use launch-time configuration, not a prior session's transcript or a live
// tmux pane. The authenticated handshake still checks the observed selection.
async function checkAdmission() {
  if (BACKEND === 'codex') {
    detectedModel = sanitizeDeclaredValue(codexConfigValue('model') || '');
    detectedEffort = detectCodexEffort();
  } else if (BACKEND === 'omp') {
    const configured = splitOmpSelection(parseOmpConfig(path.join(OMP_AGENT_DIR, 'config.yml')).defaultSelection);
    detectedModel = sanitizeDeclaredValue(configured.model);
    detectedEffort = sanitizeDeclaredValue(configured.effort);
  }
  const selection = new URLSearchParams({
    backend: BACKEND, model: effectiveModel(), effort: reportedReasoningEffort(),
  });
  const enabled = hubs.filter(h => !h.disabled);
  // A hive needs the registration token to apply this contributor's model
  // exception. Each hive gets only its own: without one token per hive, makeHub
  // falls back to the first, which must not reach another hive.
  const tokensPaired = rawTokenList.length === rawHubList.length;
  const outcomes = await Promise.all(enabled.map(async hub => {
    const label = sanitizeHubText(hub.sourceURL);
    try {
      const url = new URL(hub.url);
      if (url.protocol !== 'ws:' && url.protocol !== 'wss:') throw new Error('invalid hub protocol');
      url.protocol = url.protocol === 'wss:' ? 'https:' : 'http:';
      url.pathname = url.pathname.replace(/\/api\/contribute\/ws\/?$/, '/api/contribute/check');
      url.search = selection.toString();
      const headers = tokensPaired && hub.regToken ? { Authorization: `Bearer ${hub.regToken}` } : {};
      const response = await fetch(url, { headers, redirect: 'error', signal: AbortSignal.timeout(3000) });
      if (!response.ok) throw new Error(`HTTP ${response.status}`);
      const result = await response.json();
      if (typeof result?.allowed !== 'boolean' || (!result.allowed && !sanitizeHubText(result.reason))) throw new Error('unexpected response');
      return { label, result };
    } catch {
      return { label };
    }
  }));
  const refused = outcomes.length > 0 && outcomes.every(({ result }) => result?.allowed === false);
  for (const { label, result } of outcomes) {
    if (!result) {
      console.error(`Note: model admission check unavailable for ${label}; the relay will check when it connects.`);
    } else if (!result.allowed) {
      console.error(`✗ ${label}: ${sanitizeHubText(result.reason)}${refused ? '. The contributor was not started.' : ''}`);
      for (const line of modelRejectionLines(result)) console.error(line);
    } else if (sanitizeHubText(result.note)) {
      console.error(`Note: ${label}: ${sanitizeHubText(result.note)}`);
      for (const line of modelRejectionLines(result)) console.error(line);
    }
  }
  return !refused;
}

function formatHubAnnouncementLine(hub, ann) {
  const text = ann && typeof ann.text === 'string' ? sanitizeHubText(ann.text) : '';
  if (!ann || !ann.id || !text) return '';
  const label = hub && (hub.sourceURL || hub.url) ? hubPublicURL(hub.sourceURL || hub.url) : 'hub';
  const login = hubSenderLogin(ann.set_by);
  return login ? `${label}: Announcement from @${login}: ${text}` : `${label}: ${text}`;
}

function printHubAnnouncementOnce(hub, ann) {
  if (!hub || !ann || !ann.id) return false;
  if (!hub.announcementSeen) hub.announcementSeen = new Set();
  if (hub.announcementSeen.has(ann.id)) return false;
  const line = formatHubAnnouncementLine(hub, ann);
  if (!line) return false;
  hub.announcementSeen.add(ann.id);
  const decorated = process.stdout && process.stdout.isTTY && !process.env.NO_COLOR
    ? `\x1b[7m${line}\x1b[0m`
    : line;
  console.log(decorated);
  return true;
}

function formatHelpLinkLine(hub, link) {
  const label = link && typeof link.label === 'string' ? link.label.trim() : '';
  const url = link && typeof link.url === 'string' ? link.url.trim() : '';
  if (!label || !url) return '';
  const hubLabel = hub && (hub.sourceURL || hub.url) ? hubPublicURL(hub.sourceURL || hub.url) : 'hub';
  return `${hubLabel}: Need help? ${label}: ${url}`;
}

function printHelpLinksOnce(hub, links) {
  if (!hub || hub.helpLinksPrinted || !Array.isArray(links) || !links.length) return false;
  const lines = links.map((l) => formatHelpLinkLine(hub, l)).filter(Boolean);
  if (!lines.length) return false;
  hub.helpLinksPrinted = true;
  lines.forEach((line) => console.log(line));
  return true;
}

// parseProtocolVersion mirrors the hub's parser (contribute_protocol_compat.go):
// strict "MAJOR.MINOR", both non-negative integers, nothing after the minor.
// Anything else returns null so an unrecognised shape is reported as unparseable
// rather than coerced into a confident, wrong comparison.
function parseProtocolVersion(v) {
  var m = /^\s*(\d+)\.(\d+)\s*$/.exec(String(v == null ? '' : v));
  if (!m) return null;
  return { major: parseInt(m[1], 10), minor: parseInt(m[2], 10) };
}

// classifyPeerProtocol compares a peer's declared version against ours and
// returns the same verdict vocabulary the hub uses, so the two sides describe a
// mismatch identically: 'unknown' | 'current' | 'older' | 'newer' |
// 'incompatible' | 'malformed'. 'unknown' (peer stated nothing) is the
// backward-compatible default and is never treated as a fault.
//
// The verdict always describes THE PEER, so the same 'older' means "the hub is
// older" here and "the client is older" on the hub side. That is deliberate —
// one vocabulary, each side reading it about the other — and every message
// built from it names both versions explicitly so it cannot be misread.
function classifyPeerProtocol(peer, self) {
  if (!peer || !String(peer).trim()) return 'unknown';
  var p = parseProtocolVersion(peer);
  if (!p) return 'malformed';
  var s = parseProtocolVersion(self);
  if (!s) return 'unknown';
  if (p.major !== s.major) return 'incompatible';
  if (p.minor < s.minor) return 'older';
  if (p.minor > s.minor) return 'newer';
  return 'current';
}

// warnOnProtocolDrift reports, once per hub for the life of this process, that
// the hub speaks a
// different contributor-protocol version than this relay (kubestellar/hive#2547).
// Purely informational: nothing below changes what we send, what we ask for, or
// whether we stay connected — a version is not a gate on either side. Silent when
// the versions agree or the hub is unversioned, so a healthy connection logs
// nothing extra and an old hub is not nagged about a field it never had.
function warnOnProtocolDrift(hub, hubVersion) {
  if (hub.protocolDriftReported) return;
  var verdict = classifyPeerProtocol(hubVersion, RELAY_PROTOCOL_VERSION);
  if (verdict === 'current' || verdict === 'unknown') return;
  hub.protocolDriftReported = true;
  var detail = {
    older: `hub ${hubVersion} is behind this relay ${RELAY_PROTOCOL_VERSION} — features this relay knows about may not be deployed there`,
    newer: `hub ${hubVersion} is ahead of this relay ${RELAY_PROTOCOL_VERSION} — the hub may support features this relay does not use yet`,
    incompatible: `hub ${hubVersion} differs from this relay ${RELAY_PROTOCOL_VERSION} in MAJOR version — the wire contract differs and behaviour is undefined; consider updating the relay`,
    malformed: `hub announced an unparseable protocol version; expected MAJOR.MINOR`,
  }[verdict];
  console.warn(`Protocol ${verdict}: ${detail}. Continuing normally — this is advisory and nothing is gated on it.`);
}

// Backends that must NOT be given --model, mirroring contributor-agent.sh.
// goose takes its model from config/env. bob is excluded because
// --model is actively FATAL for it: bob auto-selects its own model and passing
// one leaves its model config undefined, so every prompt dies with
// "Cannot read properties of undefined (reading 'maxTokens')" (bobshell 1.0.6).
// openhands has no --model flag at all: its model is the LLM_MODEL environment
// variable, which headlessChildEnv() populates from AGENT_MODEL.
const NO_MODEL_FLAG_BACKENDS = ['goose', 'bob', 'openhands'];

// headlessChildEnv returns the environment for a headless one-shot child.
// Backends that take their model from the environment rather than argv get it
// mapped here from the canonical AGENT_MODEL. An explicit LLM_MODEL already in
// the environment wins, so an operator can still pin it directly.
function headlessChildEnv(task) {
  const env = agentChildEnv();
  if (BACKEND === 'openhands' && MODEL && !env.LLM_MODEL) {
    env.LLM_MODEL = MODEL;
  }
  if (task) {
    env.HIVE_CONTRIBUTOR_FOOTER_MODE = 'environment';
    env.HIVE_PLAIN_TEXT_AGENT_FOOTER = task.plain_text_agent_footer === true ? 'true' : 'false';
  }
  return headlessAuditEnv(env);
}

// agy (Google's Antigravity CLI) REQUIRES --effort whenever --model is given:
// without it agy warns "--model <m> requires --effort (available: low, medium,
// high)" and silently IGNORES the model, so the contributor's configured model
// never takes effect. AGY_DEFAULT_EFFORT mirrors agyDefaultEffort in the
// hub-side launcher (src/crux/agent/manager.go) so a relay agent and a pod agent
// resolve the same effort. AGENT_REASONING_EFFORT can override it, but only
// with a value agy actually accepts — codex's vocabulary is wider (it takes
// "minimal"), and forwarding an unknown token here would make agy reject the
// pairing and drop the model again.
const AGY_DEFAULT_EFFORT = 'low';
const AGY_EFFORTS = ['low', 'medium', 'high', 'xhigh', 'max'];
const agyEffort = AGY_EFFORTS.includes(REASONING_EFFORT) ? REASONING_EFFORT : AGY_DEFAULT_EFFORT;

// agy 1.5.30 refuses --effort for two kinds of model id, and honours --model
// alone there (hivecommons/hive#23603, mirroring the hub-side launcher):
//   - Orchestrator ids (gemini-pro-orchestrator*): no effort at all;
//   - ids with a -low|-medium|-high|-xhigh|-max suffix: the id IS the effort,
//     so the suffix wins over AGENT_REASONING_EFFORT.
// Only an unsuffixed id gets `--effort <agyEffort>`.
const AGY_ORCHESTRATOR_RE = /^gemini-pro-orchestrator/i;
const AGY_SUFFIX_RE = /-(low|medium|high|xhigh|max)$/i;

// agyModelEffort is the effort agy runs MODEL at, or '' for an Orchestrator id.
function agyModelEffort() {
  if (AGY_ORCHESTRATOR_RE.test(MODEL)) return '';
  const m = AGY_SUFFIX_RE.exec(MODEL);
  return m ? m[1].toLowerCase() : agyEffort;
}

// agyTakesEffortFlag is true only for an unsuffixed, non-Orchestrator id.
function agyTakesEffortFlag() {
  return !AGY_ORCHESTRATOR_RE.test(MODEL) && !AGY_SUFFIX_RE.test(MODEL);
}

// Single source of truth for the CLI launch command (issue #2203, bug 1).
// The entrypoint may export AGENT_LAUNCH_CMD with the exact command used for
// the FIRST launch. Prefer it so local mode keeps its sandbox/allowlist posture
// across restarts instead of rebuilding the more-permissive container default
// (#5652). Older entrypoints fall back to resolving backend flags here.
let cachedLaunchCommand = null;
let cachedBackendResolution = null;
let cachedShellBackendResolution = null;

// resolveBackend() returns the { cmd, perm } pair backends.conf maps this
// backend to (binary + permission flags). Shared by the interactive launch
// command and the headless argv builder so the two paths cannot drift on which
// binary/flags a backend uses. Result cached — the resolution is a couple of
// bash sub-shells and never changes for the life of the process.
function resolveBackend() {
  if (cachedBackendResolution) return cachedBackendResolution;
  const confPaths = ['/usr/local/etc/hive/backends.conf', path.join(process.cwd(), 'config/backends.conf')];
  const confPath = confPaths.find(p => fs.existsSync(p)) || confPaths[0];
  let cmd = BACKEND;
  let perm = '';
  try {
    cmd = execSync(`bash -c 'source ${confPath} 2>/dev/null; backend_binary ${BACKEND}'`, { encoding: 'utf8', timeout: 15000 }).trim() || BACKEND;
    perm = execSync(`bash -c 'source ${confPath} 2>/dev/null; backend_perm_flag ${BACKEND}'`, { encoding: 'utf8', timeout: 15000 }).trim();
  } catch (e) {
    console.error(`Could not resolve backend flags from ${confPath}: ${e.message}`);
  }
  cachedBackendResolution = { cmd, perm };
  return cachedBackendResolution;
}

// resolveBackendShell returns the same backend binary plus permission flags
// escaped for a shell command line. The interactive tmux launcher types the
// resulting text into a shell, unlike headless execFile which needs raw argv.
function resolveBackendShell() {
  if (cachedShellBackendResolution) return cachedShellBackendResolution;
  const raw = resolveBackend();
  const confPaths = ['/usr/local/etc/hive/backends.conf', path.join(process.cwd(), 'config/backends.conf')];
  const confPath = confPaths.find(p => fs.existsSync(p)) || confPaths[0];
  let perm = raw.perm;
  try {
    perm = execSync(`bash -c 'source ${confPath} 2>/dev/null; backend_perm_flag_shell ${BACKEND}'`, { encoding: 'utf8', timeout: 15000 }).trim();
  } catch (e) {
    console.error(`Could not resolve shell backend flags from ${confPath}: ${e.message}`);
  }
  cachedShellBackendResolution = { cmd: raw.cmd, perm };
  return cachedShellBackendResolution;
}

// modelFlagFor reports the --model flag this backend actually receives, or ''
// when the backend takes no --model at all. Shared by the launch command and by
// effectiveReasoningEffort() below, which must agree on whether a model is in
// play — agy's effort is conditional on exactly that.
function modelFlagFor() {
  if (BACKEND === 'pi' && !PI_SELECTION.valid) throw new Error(PI_SELECTION.error);
  if (BACKEND === 'pi') checkMlxRuntime(MODEL, PI_ENV);
  if (BACKEND === 'pi' && PI_SELECTION.provider === 'mlx') {
    return `--model ${MODEL} --extension ${shellQuote(path.join(__dirname, 'mlx-pi-extension.js'))}`;
  }
  return MODEL && !NO_MODEL_FLAG_BACKENDS.includes(BACKEND) ? `--model ${MODEL}` : '';
}

function effectiveProvider() {
  if (BACKEND === 'cline') {
    const slash = MODEL.indexOf('/');
    return slash > 0 && slash < MODEL.length - 1 ? MODEL.slice(0, slash) : '';
  }
  return BACKEND === 'pi' && PI_SELECTION.valid ? PI_SELECTION.provider : '';
}

// modelVersionOf extracts the provider version a transcript model id carries
// (hivecommons/hive#22346): claude's transcript records e.g.
// claude-sonnet-4-5-20250929, whose trailing 20250929 is the provider's
// version of that model. The same date-suffix shape src/pkg/tokens/pricing.go
// strips for pricing is reported here verbatim; '' when the id carries none
// (most backends), and then the field is omitted rather than guessed.
const MODEL_VERSION_SUFFIX_RE = /-(\d{8}(?:-v\d+)?)$/;
function modelVersionOf(model) {
  const m = MODEL_VERSION_SUFFIX_RE.exec(String(model || ''));
  return m ? m[1] : '';
}

// Receipt fields are bounded selections, never credentials. Provider is
// transported canonically inside model; the separate field is evidence for
// local status/receipts, not another input or authority source.
function effectiveSelectionFields() {
  const out = { cli_backend: BACKEND };
  const model = effectiveModel();
  const provider = effectiveProvider();
  if (provider) out.provider = provider;
  if (model) out.model = model;
  Object.assign(out, modelStateFields(model));
  // #22346: the provider-reported model version, when the CLI's own
  // transcript exposed one in the model id. Additive and optional; an older
  // hub ignores it.
  const version = modelVersionOf(model);
  if (version) out.model_version = version;
  return out;
}

function setPiInvocationState(state) {
  if (BACKEND !== 'pi') return;
  piInvocationState = state;
  if (cachedCapabilities) Object.assign(cachedCapabilities, piReadiness(PI_SELECTION, !!cachedCapabilities.agent_cli_version, state, PI_ENV));
}

// effectiveReasoningEffort is the SINGLE source of truth for the effort actually
// in effect for this launch — the value the CLI is really running with, not the
// value the contributor happened to export.
//
// It exists because the effort now travels twice: onto the command line here,
// and up to the hub in auth_response so the dashboard can show it (#4084).
// Deriving it independently in those two places is the same drift this file
// already warns about for the launch command itself (#2203 bug 1, the comment
// above cachedLaunchCommand), and it would misreport in two concrete ways:
//
//   - agy WITHOUT a model gets no --effort flag at all, so reporting a raw
//     AGENT_REASONING_EFFORT there advertises an effort agy never applied.
//   - agy WITH a model gets agyEffort, which falls back to AGY_DEFAULT_EFFORT
//     when AGENT_REASONING_EFFORT is unset or is a value agy rejects (codex's
//     vocabulary is wider), so the raw env var is the wrong answer there too.
//
// Returns '' when nothing is in effect; the hub is then told
// REASONING_EFFORT_DEFAULT through reportedReasoningEffort() (#21723), which
// never feeds a launch flag.
// Muse Code's own accepted effort values (`--reasoning-effort
// none|minimal|low|medium|high|xhigh|max|ultra`, default high). muse exits 2
// on anything else, so an unrecognised contributor value is dropped rather
// than turned into a launch that cannot start.
const MUSE_EFFORTS = ['none', 'minimal', 'low', 'medium', 'high', 'xhigh', 'max', 'ultra'];
// Claude Code's `--effort` levels (claude --help, v2.1.273+), mirroring
// config.ReasoningEffortsByBackend["claude"] hub-side (hivecommons/hive#8377).
// Like muse, a value outside the set is dropped rather than passed — the CLI
// would refuse the flag and the task would die at argv parsing — and unset
// leaves Claude Code at its own default. Only the plain `claude` backend gets
// the flag; inference routes (litellm) that drive the same binary do not.
const CLAUDE_EFFORTS = ['low', 'medium', 'high', 'xhigh', 'max'];

// requestedReasoningEffort is the effort the launch command builder applies:
// what buildLaunchCommand() and buildHeadlessArgv() pass to the CLI.
function requestedReasoningEffort() {
  // agy is the only backend whose effort is conditional on a model being passed.
  if (BACKEND === 'agy') return modelFlagFor() ? agyModelEffort() : '';
  // muse applies effort with or without a model, but only for values it takes.
  if (BACKEND === 'muse') return MUSE_EFFORTS.includes(REASONING_EFFORT) ? REASONING_EFFORT : '';
  // claude likewise: --effort with or without --model, only for its own levels.
  if (BACKEND === 'claude') return CLAUDE_EFFORTS.includes(REASONING_EFFORT) ? REASONING_EFFORT : '';
  // omp takes its effort from its own config (the `:level` suffix on the model
  // selection), read by detectOmpSelection; the env var still wins when set,
  // the same precedence effectiveModel() applies (#7760).
  return REASONING_EFFORT || detectedEffort || '';
}

// effortFlagFor is the effort flag the builder adds for this backend, or ''
// when the backend gets none. At most one backend case applies.
function effortFlagFor() {
  if (BACKEND === 'codex') return REASONING_EFFORT ? `-c 'model_reasoning_effort="${REASONING_EFFORT}"'` : '';
  const effort = requestedReasoningEffort();
  if (!effort) return '';
  // agy: paired with --model, never on its own — requestedReasoningEffort()
  // is '' without one. claude: only claude-valid levels (#8377). muse: only
  // values muse accepts, so the report never advertises an effort it rejected.
  // agy also gets none for Orchestrator and suffixed ids (#23603).
  if (BACKEND === 'agy') return agyTakesEffortFlag() ? `--effort ${effort}` : '';
  if (BACKEND === 'claude') return `--effort ${effort}`;
  if (BACKEND === 'muse') return `--reasoning-effort ${effort}`;
  return '';
}

// --- Launch line reconciliation (hivecommons/hive#16222) ---------------------
//
// An entrypoint-resolved AGENT_LAUNCH_CMD is reused verbatim (see
// buildLaunchCommand), so the flags the builder would add are NOT added to it.
// When that line lacks the --model or effort flag, the CLI never received the
// value, and reporting AGENT_MODEL / AGENT_REASONING_EFFORT to the hub would
// advertise a configuration that is not running — standby model tiers and the
// PR attribution trailer both read that report. The relay then reports only
// what it can observe (the transcript-detected model/effort, or nothing).
// Headless mode never types that line, so it is unaffected.

// shellWords splits a shell command line into words with the quoting the
// launchers use removed: '…' around a word, and backslash escapes (printf %q).
function shellWords(line) {
  return line.split(/\s+/).filter(Boolean).map((w) => {
    if (w.length >= 2 && w.startsWith("'") && w.endsWith("'")) return w.slice(1, -1);
    return w.replace(/\\(.)/g, '$1');
  });
}

// entrypointLineCarries reports whether the entrypoint launch line contains
// flag's words, consecutively.
function entrypointLineCarries(flag) {
  const line = shellWords(ENTRYPOINT_LAUNCH_CMD);
  const want = shellWords(flag);
  for (let i = 0; i + want.length <= line.length; i++) {
    if (want.every((w, j) => line[i + j] === w)) return true;
  }
  return false;
}

function entrypointLineGoverns() {
  return !!ENTRYPOINT_LAUNCH_CMD && CONTRIBUTOR_MODE === MODE_INTERACTIVE;
}

const warnedLaunchLineDrops = new Set();
function warnLaunchLineDrop(what, flag) {
  if (warnedLaunchLineDrops.has(what)) return;
  warnedLaunchLineDrops.add(what);
  console.error(`AGENT_LAUNCH_CMD does not carry \`${flag}\`; the CLI is not running with that ${what}, so it is not reported to the hub (#16222)`);
}

function launchLineDropsModel() {
  if (!entrypointLineGoverns() || !MODEL || NO_MODEL_FLAG_BACKENDS.includes(BACKEND)) return false;
  const flag = `--model ${MODEL}`;
  if (entrypointLineCarries(flag)) return false;
  warnLaunchLineDrop('model', flag);
  return true;
}

function launchLineDropsEffort() {
  if (!entrypointLineGoverns()) return false;
  // agy applies effort only alongside a model the CLI actually received.
  if (BACKEND === 'agy' && launchLineDropsModel()) return true;
  const flag = effortFlagFor();
  if (!flag || entrypointLineCarries(flag)) return false;
  warnLaunchLineDrop('effort', flag);
  return true;
}

// explicitReasoningEffort is the operator's AGENT_REASONING_EFFORT when it is
// actually in effect: the backend takes the value and the launch line carries
// it (#16222). '' when unset, dropped by the backend's vocabulary, or dropped
// by an entrypoint launch line that never passed the flag.
function explicitReasoningEffort() {
  if (!REASONING_EFFORT) return '';
  if (launchLineDropsEffort()) return '';
  return requestedReasoningEffort() === REASONING_EFFORT ? REASONING_EFFORT : '';
}

// effectiveReasoningEffort is the effort reported to the hub, under the
// #22390 precedence: the explicit Hive override, then the effort the CLI's
// own session records show, then a reliable inferred default (the config the
// CLI itself reads - codex's config.toml, omp's config.yml - or agy's
// model-paired default), else nothing ('default' on the wire through
// reportedReasoningEffort). Never used to build a launch flag.
function effectiveReasoningEffort() {
  const explicit = explicitReasoningEffort();
  if (explicit) return explicit;
  if (observedEffort) return observedEffort;
  // agy requires --effort alongside --model, and the launch line really does
  // carry agyEffort there, so it is reported - as an inferred default, never
  // as observed (#22390). An entrypoint launch line without --model drops the
  // effort with it (#16222): agy never applied the pair.
  if (BACKEND === 'agy' && modelFlagFor() && !launchLineDropsModel()) return agyModelEffort();
  if (!launchLineDropsEffort() && !REASONING_EFFORT && detectedEffort) return detectedEffort;
  return '';
}

// --- Model auto-detection from the CLI's own session transcript (#4117) ----
//
// AGENT_MODEL is optional and launch-time-only: most contributors never set it
// (Live Activity then shows just "via claude CLI"), and even a set value goes
// stale the moment the session switches models (`/model` in claude). For the
// backends whose CLIs keep a local session transcript that records which model
// served each turn — the same files src/pkg/tokens/*_scanner.go already reads
// for cost attribution — the relay can report the model ACTUALLY in use.
//
// Precedence is explicit and fixed: AGENT_MODEL if set (the contributor's
// intent overrides detection — e.g. a claude pointed at a LiteLLM proxy whose
// transcript records a spoofed name) → the model detected from the CLI's own
// transcript → '' (today's degrade, unchanged). Backends with no known local
// transcript format (codex, agy, goose, pi, aider, litellm, …) always take the
// last branch — no regression, no guess.
//
// Privacy: transcripts contain the task prompt and file contents. Detection
// reads only the TAIL bytes needed to find the latest turn's model field,
// extracts that single field, and never logs or transmits anything else.
// codex reads further back in its one rollout, up to CODEX_ROLLOUT_MAX_BYTES,
// to locate the last turn_context, and takes only its model and effort.
const MODEL_DETECT_HOME = process.env.HOME || require('os').homedir() || '';
// Tail window per read. A transcript line is one JSON turn; 64 KiB comfortably
// covers the last few turns of every observed format without pulling a whole
// multi-megabyte session into memory.
const MODEL_DETECT_TAIL_BYTES = 65536;
const CLAUDE_PROJECTS_DIR = process.env.HIVE_CLAUDE_PROJECTS_DIR || path.join(MODEL_DETECT_HOME, '.claude', 'projects');
const COPILOT_SESSIONS_DIR = process.env.HIVE_COPILOT_SESSIONS_DIR || path.join(MODEL_DETECT_HOME, '.copilot', 'session-state');
const BOB_HOME_DIR = process.env.HIVE_BOB_DIR || path.join(MODEL_DETECT_HOME, '.bob');
const CODEX_HOME_DIR = process.env.CODEX_HOME || path.join(MODEL_DETECT_HOME, '.codex');

// readFileTail returns at most the last maxBytes of a file as UTF-8, without
// reading the rest — the "minimal tail" privacy bound above.
function readFileTail(file, maxBytes) {
  const fd = fs.openSync(file, 'r');
  try {
    const size = fs.fstatSync(fd).size;
    const start = Math.max(0, size - maxBytes);
    const len = size - start;
    const buf = Buffer.alloc(len);
    fs.readSync(fd, buf, 0, len, start);
    return buf.toString('utf8');
  } finally {
    fs.closeSync(fd);
  }
}

// newestByMtime picks the most recently modified path from a list, or null.
function newestByMtime(files) {
  let best = null;
  let bestMtime = -1;
  for (const f of files) {
    try {
      const m = fs.statSync(f).mtimeMs;
      if (m > bestMtime) { bestMtime = m; best = f; }
    } catch (_) {}
  }
  return best;
}

// tailLinesReversed parses the tail of a JSONL file and yields each line's
// parsed JSON from NEWEST to oldest, skipping unparseable lines (the first
// tail line is usually a mid-line cut).
function tailLinesReversed(file) {
  const lines = readFileTail(file, MODEL_DETECT_TAIL_BYTES).split('\n');
  const out = [];
  for (let i = lines.length - 1; i >= 0; i--) {
    const line = lines[i].trim();
    if (!line) continue;
    try { out.push(JSON.parse(line)); } catch (_) {}
  }
  return out;
}

// looksLikeModelName rejects placeholder values some transcripts record for
// error/synthetic turns (claude logs "<synthetic>") — better no model than a
// confidently wrong one.
function looksLikeModelName(m) {
  return typeof m === 'string' && m !== '' && !m.startsWith('<');
}

// Claude Code keeps one project directory per launch directory, named after
// that path with every character other than [A-Za-z0-9] replaced by '-'.
// Names longer than this are cut and given a hash suffix by newer versions,
// so a long name is matched on its cut prefix.
const CLAUDE_PROJECT_NAME_MAX = 200;

function claudeProjectDirName(dir) {
  return String(dir || '').replace(/[^A-Za-z0-9]/g, '-');
}

// claudeSessionCwd is the directory the relay launches claude in: the task
// workspace for a headless one-shot run, the agent cwd for the tmux pane
// (recreateTmuxSession).
function claudeSessionCwd() {
  return CONTRIBUTOR_MODE === MODE_HEADLESS ? activeWorkspaceDir : (AGENT_CWD || process.cwd());
}

// claudeTaskProjectDirs lists the project directories Claude Code would use
// for claudeSessionCwd. The realpath is tried too: claude names the directory
// after its own process.cwd(), which resolves symlinks (/var -> /private/var).
function claudeTaskProjectDirs() {
  const cwd = claudeSessionCwd();
  if (!cwd) return [];
  const names = new Set([claudeProjectDirName(cwd)]);
  try { names.add(claudeProjectDirName(fs.realpathSync(cwd))); } catch (_) {}
  let entries;
  try { entries = fs.readdirSync(CLAUDE_PROJECTS_DIR, { withFileTypes: true }); } catch (_) { return []; }
  const dirs = [];
  for (const d of entries) {
    if (!d.isDirectory()) continue;
    for (const n of names) {
      const match = n.length > CLAUDE_PROJECT_NAME_MAX
        ? d.name.startsWith(n.slice(0, CLAUDE_PROJECT_NAME_MAX))
        : d.name === n;
      if (match) { dirs.push(path.join(CLAUDE_PROJECTS_DIR, d.name)); break; }
    }
  }
  return dirs;
}

// claudeTranscriptFiles: the main session files of the claude this relay
// launched, and only those (#25107). Every Claude Code session on the
// machine writes under ~/.claude/projects, so the newest file there can be
// the contributor's own interactive session or a second relay's, whose
// model, tokens, effort and transcript would then be credited to this task.
// Only the project directory for the relay's launch directory is read, and
// only files written since this relay started (bounded like
// newestCodexRollout, #21736, and newestOmpSession, #22887). No match means
// no model and no usage, never another session's. Subagent transcripts live
// under <session>/subagents/ and are not read here (#25038).
// detectClaudeModel then takes the latest assistant turn's message.model
// (same source claude_scanner.go aggregates for cost).
function claudeTranscriptFiles() {
  const startedMs = Date.parse(relayStartedAt);
  const files = [];
  for (const dir of claudeTaskProjectDirs()) {
    let names;
    try { names = fs.readdirSync(dir); } catch (_) { continue; }
    for (const f of names) {
      if (!f.endsWith('.jsonl')) continue;
      const file = path.join(dir, f);
      try {
        const st = fs.statSync(file);
        if (st.isFile() && st.mtimeMs >= startedMs) files.push(file);
      } catch (_) {}
    }
  }
  return files;
}

function detectClaudeModel() {
  const newest = newestByMtime(claudeTranscriptFiles());
  if (!newest) return '';
  for (const obj of tailLinesReversed(newest)) {
    const m = obj && obj.message && obj.message.model;
    if (looksLikeModelName(m)) return m;
  }
  return '';
}

// detectCopilotModel: the newest of this relay's own copilot sessions
// (copilotTranscriptFiles), latest event carrying a model field
// (session.start selectedModel, per-tool model, or shutdown currentModel —
// same fields copilot_scanner.go reads).
//
// copilotTranscriptFiles: the events.jsonl of the copilot sessions this relay
// launched, and only those (#25225, the copilot half of #25107). Every
// Copilot CLI session on the machine writes under ~/.copilot/session-state,
// so the newest file there can be the contributor's own interactive session
// or a second relay's. A session is this relay's when its events.jsonl was
// written since the relay started AND the session.start event on its first
// line names the directory the relay launches the CLI in (claudeSessionCwd(),
// the launch directory for every backend) or that directory's realpath. No
// match means no model, effort or audit transcript, never another session's.
function copilotTranscriptFiles() {
  const startedMs = Date.parse(relayStartedAt);
  const cwd = claudeSessionCwd();
  if (!cwd) return [];
  const cwds = new Set([cwd]);
  try { cwds.add(fs.realpathSync(cwd)); } catch (_) {}
  let entries;
  try { entries = fs.readdirSync(COPILOT_SESSIONS_DIR, { withFileTypes: true }); } catch (_) { return []; }
  const files = [];
  for (const d of entries) {
    if (!d.isDirectory()) continue;
    const file = path.join(COPILOT_SESSIONS_DIR, d.name, 'events.jsonl');
    try {
      const st = fs.statSync(file);
      if (!st.isFile() || st.mtimeMs < startedMs) continue;
    } catch (_) { continue; }
    if (cwds.has(copilotSessionCwd(file))) files.push(file);
  }
  return files;
}

// copilotSessionCwd: data.context.cwd of the session.start event on the
// first line of a copilot events.jsonl, '' when the first line is not one.
// Reads at most COPILOT_SESSION_START_MAX_BYTES from the start of the file.
const COPILOT_SESSION_START_MAX_BYTES = 16384;
function copilotSessionCwd(file) {
  let fd;
  try {
    fd = fs.openSync(file, 'r');
    const buf = Buffer.alloc(COPILOT_SESSION_START_MAX_BYTES);
    const n = fs.readSync(fd, buf, 0, buf.length, 0);
    const first = buf.subarray(0, n).toString('utf8').split('\n')[0];
    const obj = JSON.parse(first);
    if (!obj || obj.type !== 'session.start') return '';
    const ctx = obj.data && obj.data.context;
    return ctx && typeof ctx.cwd === 'string' ? ctx.cwd : '';
  } catch (_) {
    return '';
  } finally {
    if (fd !== undefined) { try { fs.closeSync(fd); } catch (_) {} }
  }
}

function detectCopilotModel() {
  const newest = newestByMtime(copilotTranscriptFiles());
  if (!newest) return '';
  for (const obj of tailLinesReversed(newest)) {
    const data = (obj && obj.data) || {};
    const m = data.model || data.currentModel || data.selectedModel;
    if (looksLikeModelName(m)) return m;
  }
  return '';
}

// sortedNames lists a directory's entries matching re, newest name first
// (codex's YYYY/MM/DD layout and rollout-<timestamp> names sort chronologically).
function sortedNames(dir, re) {
  try { return fs.readdirSync(dir).filter(n => re.test(n)).sort().reverse(); } catch (_) { return []; }
}

// A codex turn_context is written once per turn, so large tool output after it
// can push it out of the tail (#21736). This bounds how far back in one rollout
// the relay reads to find it.
const CODEX_ROLLOUT_MAX_BYTES = 1048576; // 1 MiB

// newestCodexRollout: the newest (by name) rollout modified since this relay
// started, or null. CODEX_HOME can hold the machine's own older sessions, which
// say nothing about the model this contributor is running (#21736).
function newestCodexRollout() {
  const startedMs = Date.parse(relayStartedAt);
  const root = path.join(CODEX_HOME_DIR, 'sessions');
  for (const y of sortedNames(root, /^\d{4}$/)) {
    for (const m of sortedNames(path.join(root, y), /^\d{2}$/)) {
      for (const d of sortedNames(path.join(root, y, m), /^\d{2}$/)) {
        const dir = path.join(root, y, m, d);
        for (const f of sortedNames(dir, /^rollout-.*\.jsonl$/)) {
          const file = path.join(dir, f);
          try {
            if (fs.statSync(file).mtimeMs >= startedMs) return file;
          } catch (_) {}
        }
      }
    }
  }
  return null;
}

// lastJsonlMatch returns the first non-null parse(line) over a JSONL file's
// lines, newest first, or null. It reads backwards in MODEL_DETECT_TAIL_BYTES
// chunks and never reads more than the last maxBytes, so a record far from the
// end is found without loading the whole file (#21736, #22029). parse gets each
// whole line as a Buffer and should cheaply skip lines that cannot match
// before parsing them.
function lastJsonlMatch(file, maxBytes, parse) {
  const fd = fs.openSync(file, 'r');
  try {
    let end = fs.fstatSync(fd).size;
    const floor = Math.max(0, end - maxBytes);
    // The start of a line whose beginning is in an earlier chunk.
    let carry = Buffer.alloc(0);
    while (end > floor) {
      const start = Math.max(floor, end - MODEL_DETECT_TAIL_BYTES);
      const chunk = Buffer.alloc(end - start);
      fs.readSync(fd, chunk, 0, chunk.length, start);
      const data = Buffer.concat([chunk, carry]);
      let lineEnd = data.length;
      while (lineEnd > 0) {
        const nl = data.lastIndexOf(0x0a, lineEnd - 1);
        if (nl < 0) break;
        const found = parse(data.subarray(nl + 1, lineEnd));
        if (found) return found;
        lineEnd = nl;
      }
      carry = data.subarray(0, lineEnd);
      end = start;
    }
    // Only a line that begins at byte 0 is known to be whole.
    return end === 0 && carry.length ? parse(carry) : null;
  } finally {
    fs.closeSync(fd);
  }
}

// lastCodexTurnContext returns the payload of the last turn_context record in a
// rollout, or null, reading at most CODEX_ROLLOUT_MAX_BYTES and parsing only
// lines that mention turn_context.
function lastCodexTurnContext(file) {
  return lastJsonlMatch(file, CODEX_ROLLOUT_MAX_BYTES, (line) => {
    if (!line.includes('"turn_context"')) return null;
    try {
      const obj = JSON.parse(line.toString('utf8'));
      return obj && obj.type === 'turn_context' && obj.payload && looksLikeModelName(obj.payload.model) ? obj.payload : null;
    } catch (_) { return null; }
  });
}

// codexConfigValue returns the top-level `key = "..."` string from
// $CODEX_HOME/config.toml, or ''.
function codexConfigValue(key) {
  let cfg = '';
  try { cfg = readFileTail(path.join(CODEX_HOME_DIR, 'config.toml'), MODEL_DETECT_TAIL_BYTES); } catch (_) { return ''; }
  const re = new RegExp(`^${key}\\s*=\\s*(?:"([^"]*)"|'([^']*)')`);
  for (const line of cfg.split('\n')) {
    const t = line.trim();
    if (t.startsWith('[')) break; // top-level keys only
    const mm = re.exec(t);
    if (mm) return mm[1] || mm[2] || '';
  }
  return '';
}

// Codex effort values the relay reports: config.ReasoningEffortsByBackend
// ["codex"] hub-side, plus "max", which codex records for models that offer it
// (#21736). Anything else is not reported: better `default` than a value codex
// would refuse.
const CODEX_EFFORTS = ['minimal', 'low', 'medium', 'high', 'xhigh', 'max'];

function codexEffortValue(v) {
  const e = typeof v === 'string' ? v.trim().toLowerCase() : '';
  return CODEX_EFFORTS.includes(e) ? e : '';
}

// detectCodexEffort: the top-level `model_reasoning_effort` in
// $CODEX_HOME/config.toml, the key the relay's own -c flag overrides (#21723).
function detectCodexEffort() {
  return codexEffortValue(codexConfigValue('model_reasoning_effort'));
}

// detectCodexSelection: the model and effort codex is actually running, read
// without starting codex or touching the network. Primary: the last
// turn_context (payload.model, payload.effort) of the newest rollout this relay
// has seen written; older rollouts are never consulted (#21736). Fallback: the
// top-level `model` and `model_reasoning_effort` in $CODEX_HOME/config.toml.
function detectCodexSelection() {
  let turn = null;
  const rollout = newestCodexRollout();
  if (rollout) {
    try { turn = lastCodexTurnContext(rollout); } catch (_) {}
  }
  if (turn) {
    return { model: turn.model, effort: turn.effort ? codexEffortValue(turn.effort) : detectCodexEffort(), source: 'transcript' };
  }
  const cfgModel = codexConfigValue('model');
  return { model: looksLikeModelName(cfgModel) ? cfgModel : '', effort: detectCodexEffort(), source: 'config' };
}

// --- Observed CLI effort (hivecommons/hive#22390, relay child #22396) -------
//
// The effort the CLI's own session records show, per backend - what the CLI
// actually used, as distinct from what the contributor exported (an explicit
// override) or what a config file says it will default to (an inference).
// Bounded and read-only exactly like the model detection: newest transcript
// only, tail-bounded read, every value validated against the backend's effort
// vocabulary so an unrecognized string is never reported. reasoning_effort
// keeps its shape for older hubs; the new reasoning_effort_source field on
// auth_response and task_progress says which source won.
const EFFORT_SOURCE_EXPLICIT_OVERRIDE = 'explicit_override';
const EFFORT_SOURCE_OBSERVED = 'observed';
const EFFORT_SOURCE_INFERRED_DEFAULT = 'inferred_default';
const EFFORT_SOURCE_UNKNOWN = 'unknown';

// Copilot CLI's reasoning-effort values: the shared ladder's core plus xhigh,
// which per-request usage records can carry for models that expose it.
const COPILOT_EFFORTS = ['low', 'medium', 'high', 'xhigh'];

function copilotEffortValue(v) {
  const e = typeof v === 'string' ? v.trim().toLowerCase() : '';
  return COPILOT_EFFORTS.includes(e) ? e : '';
}

// observedCopilotEffort: the per-request reasoningEffort inside the newest
// events.jsonl's session.usage_record records - the CLI's own report of the
// effort it used, including when the startup event selected none.
function observedCopilotEffort() {
  const newest = newestByMtime(copilotTranscriptFiles());
  if (!newest) return '';
  for (const obj of tailLinesReversed(newest)) {
    if (!obj || typeof obj !== 'object') continue;
    if (obj.type !== 'session.usage_record') continue;
    const data = obj.data && typeof obj.data === 'object' ? obj.data : {};
    const usage = data.usage && typeof data.usage === 'object' ? data.usage : {};
    const e = copilotEffortValue(usage.reasoningEffort);
    if (e) return e;
  }
  return '';
}

// Claude Code records the effort on assistant transcript entries, as `effort`
// or `perTurnEffort`; either spelling is accepted, newest first.
function claudeEffortValue(v) {
  const e = typeof v === 'string' ? v.trim().toLowerCase() : '';
  return CLAUDE_EFFORTS.includes(e) ? e : '';
}

function observedClaudeEffort() {
  const newest = newestByMtime(claudeTranscriptFiles());
  if (!newest) return '';
  for (const obj of tailLinesReversed(newest)) {
    if (!obj || typeof obj !== 'object') continue;
    const msg = obj.message && typeof obj.message === 'object' ? obj.message : null;
    for (const holder of [obj, msg]) {
      if (!holder) continue;
      const e = claudeEffortValue(holder.effort) || claudeEffortValue(holder.perTurnEffort);
      if (e) return e;
    }
  }
  return '';
}

// observedCodexEffort: the effort of the newest rollout's last turn_context,
// else its last thread_settings_applied record - what codex actually ran the
// latest turn at. A config.toml default is NOT observed; detectCodexEffort
// reads that separately as the inferred fallback.
function observedCodexEffort() {
  const rollout = newestCodexRollout();
  if (!rollout) return '';
  try {
    const turn = lastCodexTurnContext(rollout);
    if (turn) {
      const e = codexEffortValue(turn.effort);
      if (e) return e;
    }
  } catch (_) { /* unreadable rollout: fall through to the settings record */ }
  try {
    return lastJsonlMatch(rollout, CODEX_ROLLOUT_MAX_BYTES, (line) => {
      if (!line.includes('thread_settings_applied')) return null;
      try {
        const obj = JSON.parse(line.toString('utf8'));
        const applied = obj && obj.event_msg && obj.event_msg.thread_settings_applied;
        return codexEffortValue(applied && applied.reasoning_effort) || null;
      } catch (_) { return null; }
    }) || '';
  } catch (_) { return ''; }
}

function ompEffortValue(v) {
  const e = typeof v === 'string' ? v.trim().toLowerCase() : '';
  return OMP_EFFORT_LEVELS.includes(e) ? e : '';
}

// observedOmpEffort: the thinkingLevel of the last thinking_level_change in
// the newest omp session record this relay's process wrote - what omp
// actually switched to mid-session. A previous process's session is not
// consulted (#22887); with nothing current, no effort is observed.
function observedOmpEffort() {
  let newest = null;
  try { newest = newestOmpSession(); } catch (_) { return ''; }
  if (!newest) return '';
  try {
    return lastJsonlMatch(newest, OMP_SESSION_MAX_BYTES, (line) => {
      if (!line.includes('thinking_level_change')) return null;
      try {
        const obj = JSON.parse(line.toString('utf8'));
        if (!obj || obj.type !== 'thinking_level_change') return null;
        return ompEffortValue(obj.thinkingLevel) || null;
      } catch (_) { return null; }
    }) || '';
  } catch (_) { return ''; }
}

// Bob session recordings are one JSON document, not JSONL, so a byte tail
// cannot be parsed. Cap what we are willing to read instead; sessions past
// this size just report no model rather than ballooning relay memory.
const BOB_MAX_SESSION_BYTES = 5242880; // 5 MiB
// detectBobModel: newest ~/.bob/tmp/*/chats/*.json, last message with a
// per-message model field (same shape bob_scanner.go reads).
function detectBobModel() {
  const files = [];
  const tmpDir = path.join(BOB_HOME_DIR, 'tmp');
  for (const d of fs.readdirSync(tmpDir, { withFileTypes: true })) {
    if (!d.isDirectory()) continue;
    const chats = path.join(tmpDir, d.name, 'chats');
    let entries;
    try { entries = fs.readdirSync(chats); } catch (_) { continue; }
    for (const f of entries) {
      if (f.endsWith('.json')) files.push(path.join(chats, f));
    }
  }
  const newest = newestByMtime(files);
  if (!newest) return '';
  if (fs.statSync(newest).size > BOB_MAX_SESSION_BYTES) return '';
  const session = JSON.parse(fs.readFileSync(newest, 'utf8'));
  const messages = Array.isArray(session && session.messages) ? session.messages : [];
  for (let i = messages.length - 1; i >= 0; i--) {
    if (looksLikeModelName(messages[i] && messages[i].model)) return messages[i].model;
  }
  return '';
}

// --- omp: primary model + effort, and the advisor's (hivecommons/hive#7760) ---
//
// omp chooses its models from its own config rather than from a flag, so an
// omp contributor almost never exports AGENT_MODEL — the env var would be a
// second, drift-prone copy — and showed up everywhere in hive as `omp` with
// `model: null`. With `--advisor` two models did the work and hive named
// neither. omp records everything needed locally and machine-readably:
//
//   ~/.omp/agent/config.yml        modelRoles: { default: <sel>, advisor: <sel> }
//                                  advisor: { enabled: true }
//   ~/.omp/agent/sessions/<slug>/<ts>_<id>.jsonl
//                                  first record {"type":"model_change","model":
//                                  "openai-codex/gpt-5.6-terra", ...} — the
//                                  primary, in the shape the claude/copilot
//                                  detectors read; each assistant record also
//                                  carries {"message": {"provider", "model"}}
//   ~/.omp/agent/sessions/<slug>/<ts>_<id>/__advisor.jsonl
//                                  the advisor's sidecar session; its assistant
//                                  records carry {"message": {"provider": ...,
//                                  "model": ...}} (older omp: at the top level)
//
// A selection is spelled `provider/model[:effort]`; the suffix is omp's
// thinking level. The primary comes from the newest session's latest
// model_change or assistant record, wherever it is in the file (#22029) (the
// model ACTUALLY running, so a mid-task /model switch is reflected) with
// config.yml's modelRoles.default as the fallback; its effort comes from the
// config spelling, since the session record carries none. Only a session the
// process this relay launched has written counts (#22887, bounded like
// newestCodexRollout #21736): an older transcript describes an earlier omp
// process, not this one. The advisor comes
// from config.yml's modelRoles.advisor when the advisor is enabled, or from a
// __advisor.jsonl sidecar next to the newest session when one exists; an
// assistant turn in that sidecar counts even when config.yml says the advisor
// is off (#21975), since the staged launch config can be stale. Both are
// reported as `provider/model` — provider travels inside the model, as for pi —
// with the effort split off into its own field. Anything not found degrades
// to '' and is omitted from the wire, so a bare omp with no advisor renders
// exactly as a single-model backend does.
const OMP_AGENT_DIR = process.env.HIVE_OMP_AGENT_DIR || process.env.PI_CODING_AGENT_DIR || path.join(MODEL_DETECT_HOME, '.omp', 'agent');
// The thinking levels omp accepts as a `:suffix`; pi's plus the wider codex
// and muse vocabularies. Only one of these is split off as the effort, so an
// Ollama-style tag (`llama3:8b`) or a revision stays part of the model name.
const OMP_EFFORT_LEVELS = ['off', 'none', 'minimal', 'low', 'medium', 'high', 'xhigh', 'max', 'ultra'];

// splitOmpSelection turns `provider/model[:effort]` into { model, effort },
// keeping the provider inside model. Returns empty fields for junk.
function splitOmpSelection(raw) {
  if (typeof raw !== 'string') return { model: '', effort: '' };
  let value = raw.trim().replace(/^["']|["']$/g, '');
  if (!value || /\s/.test(value)) return { model: '', effort: '' };
  let effort = '';
  const colon = value.lastIndexOf(':');
  if (colon > 0) {
    const suffix = value.slice(colon + 1).toLowerCase();
    if (OMP_EFFORT_LEVELS.includes(suffix)) {
      effort = suffix;
      value = value.slice(0, colon);
    }
  }
  return { model: looksLikeModelName(value) ? value : '', effort };
}

// parseYamlFlowMapping reads a one-line YAML flow mapping such as
// `{ default: anthropic/claude-opus-5-5, advisor: openai-codex/gpt-5.6:high }`
// into [[key, value]] pairs, quotes stripped. omp itself writes modelRoles in
// this form, so a reader that knew only the block form saw no default at all
// and the relay connected with no model until omp wrote a session record
// (hivecommons/hive#24113). Null when the text is not a flat flow mapping.
function parseYamlFlowMapping(text) {
  const m = /^\{(.*)\}$/.exec(String(text).trim());
  if (!m) return null;
  const pairs = [];
  for (const part of m[1].split(',')) {
    if (!part.trim()) continue;
    const kv = /^([A-Za-z0-9_-]+|"[A-Za-z0-9_-]+"|'[A-Za-z0-9_-]+')\s*:\s*(.*?)$/.exec(part.trim());
    if (!kv || /[{}[\]]/.test(kv[2])) return null;
    pairs.push([kv[1].replace(/^["']|["']$/g, ''), kv[2].replace(/^["']|["']$/g, '')]);
  }
  return pairs;
}

// forEachOmpConfigEntry calls visit(section, key, value) for every scalar one
// level under a top-level mapping of omp's config.yml, in file order, whether
// the mapping is written in block form (`modelRoles:` then indented lines) or
// as a one-line flow mapping (`modelRoles: { default: … }`). A top-level
// scalar is visited with an empty key. Missing file: no visits.
function forEachOmpConfigEntry(configFile, visit) {
  let text;
  try { text = fs.readFileSync(configFile, 'utf8'); } catch (_) { return; }
  let section = '';
  for (const rawLine of text.split('\n')) {
    const line = rawLine.replace(/\s+#.*$/, '').replace(/\r$/, '');
    if (line.trim() === '') continue;
    if (!/^\s/.test(line)) {
      const top = /^([A-Za-z0-9_-]+):\s*(.*?)\s*$/.exec(line);
      section = top && !top[2] ? top[1] : '';
      if (top && top[2]) {
        const flow = parseYamlFlowMapping(top[2]);
        if (flow) for (const [key, value] of flow) visit(top[1], key, value);
        else visit(top[1], '', top[2].replace(/^["']|["']$/g, ''));
      }
      continue;
    }
    const m = /^\s+([A-Za-z0-9_-]+):\s*(.+?)\s*$/.exec(line);
    if (m && section) visit(section, m[1], m[2].replace(/^["']|["']$/g, ''));
  }
}

// parseOmpConfig reads the two things this relay needs from omp's config.yml
// with the same deliberately small YAML subset omp-backend.js uses: the scalar
// values under `modelRoles:` and the `enabled:` flag under `advisor:`, in
// block or one-line flow form. Anything else in the file is ignored; a
// missing file yields empty fields.
function parseOmpConfig(configFile) {
  const out = { defaultSelection: '', advisorSelection: '', advisorEnabled: null };
  forEachOmpConfigEntry(configFile, (section, key, value) => {
    if (section === 'modelRoles' && key === 'default') out.defaultSelection = value;
    else if (section === 'modelRoles' && key === 'advisor') out.advisorSelection = value;
    else if (section === 'advisor' && key === 'enabled') out.advisorEnabled = /^(true|yes|on)$/i.test(value);
  });
  return out;
}

// parseOmpPrewalkConfig reads what omp's prewalk needs from config.yml
// (hivecommons/hive#21253), with the same small YAML subset as parseOmpConfig:
// every scalar under `modelRoles:`, the `enabled:` / `from:` / `into:` scalars
// under `prewalk:`, and the top-level `defaultThinkingLevel:`. Prewalk lets one
// model read and plan, then switches to a second model at the first edit.
// `from` defaults to `@default` and `into` to `@smol`, as in omp.
function parseOmpPrewalkConfig(configFile) {
  const out = { enabled: false, from: '@default', into: '@smol', roles: {}, defaultThinkingLevel: '' };
  forEachOmpConfigEntry(configFile, (section, key, value) => {
    if (section === 'defaultThinkingLevel' && key === '') out.defaultThinkingLevel = value.toLowerCase();
    else if (section === 'modelRoles' && key) out.roles[key] = value;
    else if (section === 'prewalk' && key === 'enabled') out.enabled = /^(true|yes|on)$/i.test(value);
    else if (section === 'prewalk' && (key === 'from' || key === 'into')) out[key] = value;
  });
  return out;
}

// ompPrewalkPair returns { plannerModel, plannerEffort, executorModel,
// executorEffort } when config.yml turns prewalk on and both ends resolve to a
// model, else null. `@role` resolves through modelRoles; anything else is a
// selection itself. Each effort is the selection's `:level` suffix, else
// defaultThinkingLevel, which is what omp runs a model at when the selection
// names no level. A model whose provider credential omp has disabled is not
// reported (#7922), so neither is a pair that contains one.
function ompPrewalkPair() {
  const cfg = parseOmpPrewalkConfig(path.join(OMP_AGENT_DIR, 'config.yml'));
  if (!cfg.enabled) return null;
  const fallbackEffort = OMP_EFFORT_LEVELS.includes(cfg.defaultThinkingLevel) ? cfg.defaultThinkingLevel : '';
  const resolve = (ref) => {
    const raw = typeof ref === 'string' && ref.startsWith('@') ? (cfg.roles[ref.slice(1)] || '') : ref;
    const sel = splitOmpSelection(raw);
    return { model: sel.model, effort: sel.effort || (sel.model ? fallbackEffort : '') };
  };
  const planner = resolve(cfg.from);
  const executor = resolve(cfg.into);
  if (!planner.model || !executor.model) return null;
  if (ompConfiguredProviderBlocked(planner.model) || ompConfiguredProviderBlocked(executor.model)) return null;
  return { plannerModel: planner.model, plannerEffort: planner.effort, executorModel: executor.model, executorEffort: executor.effort };
}

// ompSessionFiles lists the transcript files under ~/.omp/agent/sessions/*/,
// newest-first candidates for newestByMtime. The advisor sidecar lives in a
// directory named after its session (`<ts>_<id>/__advisor.jsonl`) and is
// deliberately not a candidate here: it would otherwise win the mtime race and
// report the advisor as the primary.
function ompSessionFiles() {
  const sessionsDir = path.join(OMP_AGENT_DIR, 'sessions');
  const files = [];
  for (const d of fs.readdirSync(sessionsDir, { withFileTypes: true })) {
    if (!d.isDirectory()) continue;
    const dir = path.join(sessionsDir, d.name);
    for (const f of fs.readdirSync(dir)) {
      if (f.endsWith('.jsonl') && !f.startsWith('__')) files.push(path.join(dir, f));
    }
  }
  return files;
}

// newestOmpSession: the newest omp session file modified since this relay
// started, or null. The sessions directory also holds the PREVIOUS omp
// process's transcripts, and nothing ties a file to the process this relay
// launched: between the relay's start and the new process's first written
// record, the newest file by mtime alone is the old process's, so at
// authentication the hub was told the previous model and put it in
// attribution lines (#22887). Bounded like newestCodexRollout (#21736) —
// before the new process writes anything, config.yml is the better answer,
// and the pane's startup-fallback warning still overrides it.
function newestOmpSession() {
  const startedMs = Date.parse(relayStartedAt);
  let best = null;
  let bestMtime = -1;
  for (const f of ompSessionFiles()) {
    try {
      const m = fs.statSync(f).mtimeMs;
      if (m >= startedMs && m > bestMtime) { bestMtime = m; best = f; }
    } catch (_) {}
  }
  return best;
}

// ompProviderCredentialState reads the credential store omp runs against —
// in container mode the staged copy (#7678), locally the host's own — and
// says whether `provider` has a credential omp will use (hivecommons/hive
// #7922). omp reads only rows whose disabled_cause IS NULL: a row it disabled
// after a failed refresh ("oauth refresh failed: … invalid_grant …", the
// mark a revoked single-use refresh token leaves) is invisible to it, and
// omp then quietly resolves some other provider's model — the host's ollama
// entries, in the incident — while the config still names the original.
//   usable    at least one row for the provider that omp will read
//   disabled  the provider has rows and omp has disabled every one of them
//   absent    no row at all (an API key in the environment may still serve)
//   unknown   no node:sqlite, no store, an old schema, or a read error
// Only `disabled` is definitive evidence that the configured model cannot
// run, and it is the only state anything acts on.
function ompProviderCredentialState(provider) {
  const unknown = { state: 'unknown', cause: '' };
  let sqlite;
  try { sqlite = require('node:sqlite'); } catch (_) { return unknown; }
  const dbFile = path.join(OMP_AGENT_DIR, 'agent.db');
  if (!fs.existsSync(dbFile)) return unknown;
  let rows;
  try {
    const db = new sqlite.DatabaseSync(dbFile, { readOnly: true });
    try {
      const columns = db.prepare('PRAGMA table_info(auth_credentials)').all().map((c) => String(c.name));
      if (!columns.includes('disabled_cause')) return unknown;
      rows = db.prepare('SELECT disabled_cause FROM auth_credentials WHERE lower(provider) = ?').all(provider.toLowerCase());
    } finally { db.close(); }
  } catch (_) { return unknown; }
  if (rows.length === 0) return { state: 'absent', cause: '' };
  if (rows.some((r) => r.disabled_cause === null || r.disabled_cause === undefined)) return { state: 'usable', cause: '' };
  // The cause is printed to the relay log, which the host tails: in container
  // mode the store is the container's writable copy, so strip control
  // characters (terminal escapes included) and cap it, as for any declared
  // value — just with room for the provider's whole error message.
  // eslint-disable-next-line no-control-regex
  const cause = Array.from(String(rows[0].disabled_cause).replace(/[\x00-\x1f\x7f-\x9f]/g, ' ').replace(/\s+/g, ' ').trim());
  return { state: 'disabled', cause: cause.length > 400 ? `${cause.slice(0, 400).join('')}…` : cause.join('') };
}

// ompConfiguredProviderBlocked returns { provider, model, cause } when the
// model omp is configured to run — `selection` if given, else AGENT_MODEL
// when it names a provider, else config.yml's modelRoles.default — belongs
// to a provider whose stored credential omp has disabled (#7922), and null
// otherwise. This is the check that keeps the relay from advertising `ready`
// (and the configured model) for an omp that will actually answer with
// whatever it fell back to.
function ompConfiguredProviderBlocked(selection) {
  if (selection === undefined) {
    const fromEnv = splitOmpSelection(MODEL).model;
    selection = fromEnv.includes('/') ? fromEnv : splitOmpSelection(parseOmpConfig(path.join(OMP_AGENT_DIR, 'config.yml')).defaultSelection).model;
  }
  const slash = typeof selection === 'string' ? selection.indexOf('/') : -1;
  if (slash <= 0) return null;
  const provider = selection.slice(0, slash);
  const cred = ompProviderCredentialState(provider);
  if (cred.state !== 'disabled') return null;
  return { provider, model: selection, cause: cred.cause };
}

// omp says so on startup when it cannot use config.yml's modelRoles.default:
// `Warning: Default model <x> not found. Using <y>` (the model is not in its
// catalogue, e.g. a local ollama the container cannot reach), or `Default
// model <x> is unavailable (no credentials, or not in enabledModels). Using
// <y>`. It then works every task on <y> while config.yml still says <x>, and
// until its first turn writes a session there is nothing else to read.
// Anchored to the start of a pane line (a few chrome glyphs allowed), so a
// sentence in task output that merely quotes the warning does not match;
// whitespace inside it may be a pane line wrap.
const OMP_DEFAULT_FALLBACK_RE = /^[^\w\n]{0,4}(?:Warning:\s*)?Default\s+model\s+(\S+)\s+(?:not\s+found|is\s+unavailable\s+\([^)]*\))\.\s+Using\s+(\S+)/m;

// The fallback getCLIState() first saw on omp's pane, { from, to } as split
// provider/model spellings; null until one is seen. Only read while omp is
// starting, before any task prompt has reached the pane (after that the pane
// holds agent output, which could spoof it), and the FIRST sighting is kept.
// Sticky on purpose: the warning scrolls off once work starts, while omp keeps
// running <y>.
let ompDefaultFallback = null;
// Latched by the first task prompt delivered to the pane; closes the window in
// which noteOmpDefaultFallback reads the pane.
let ompFallbackWindowClosed = false;

// parseOmpDefaultFallback reads omp's fallback warning out of pane text and
// returns { from, to } (provider/model, effort suffix split off), or null
// when there is none or either side does not look like a model name.
function parseOmpDefaultFallback(text) {
  const m = OMP_DEFAULT_FALLBACK_RE.exec(typeof text === 'string' ? text : '');
  if (!m) return null;
  const from = splitOmpSelection(m[1]).model;
  const to = splitOmpSelection(m[2].replace(/[.,;)]+$/, '')).model;
  if (!from || !to || from === to) return null;
  // Both are logged where the host tails the relay: printable ASCII only,
  // as every provider/model spelling is, so pane text cannot smuggle a
  // terminal escape into that log.
  if (!/^[\x21-\x7e]+$/.test(from) || !/^[\x21-\x7e]+$/.test(to)) return null;
  return { from, to };
}

// noteOmpDefaultFallback records the first fallback seen on the pane before
// any task prompt was delivered, and re-detects the model at once so the
// change is logged when omp announces it.
function noteOmpDefaultFallback(text) {
  if (ompDefaultFallback || ompFallbackWindowClosed || taskPromptDelivered) return;
  const seen = parseOmpDefaultFallback(text);
  if (!seen) return;
  ompDefaultFallback = seen;
  refreshDetectedModel();
}

// How far back in one omp session lastOmpSessionRecord reads. Every assistant
// turn carries its model, so the scan normally stops in the first chunk; the
// cap only bounds a session whose recent records are one huge tool result.
const OMP_SESSION_MAX_BYTES = 4194304; // 4 MiB

// ompSessionRecordModel returns the `provider/model` an omp session record
// says is running: a model_change's model, or an assistant message's
// provider and model (nested under `message`, or at the top level in older
// omp). Anything else yields ''.
function ompSessionRecordModel(obj) {
  if (!obj || typeof obj !== 'object') return '';
  if (obj.type === 'model_change') return looksLikeModelName(obj.model) ? obj.model : '';
  if (obj.type !== 'message') return '';
  const rec = obj.message && typeof obj.message === 'object' ? obj.message : obj;
  if (rec.role !== 'assistant' || !looksLikeModelName(rec.model)) return '';
  const provider = typeof rec.provider === 'string' && rec.provider && !rec.model.includes('/') ? `${rec.provider}/` : '';
  return `${provider}${rec.model}`;
}

// ompSessionRecordUpstream returns the upstream model an omp assistant
// record says served the turn (#23358): the response metadata omp stores
// beside the requested model. The field omp persists on the record is
// `upstreamModel` (its Responses paths set it from the served item; older
// builds and transcripts in the wild also carry `responseModel` /
// `response_model`, kept readable here). The spellings are a candidate list,
// not a precedence over presence: omp writes the `upstreamModel` key on
// records whose served model it could not name (its completions paths), as
// null or '', and a key that names nothing must not hide a later spelling the
// same record does fill in. When none of them names a model this is '', and
// the opt-in router request-log adapter below is the only other source. It is
// the endpoint's own answer, never derived from the alias string, and '' for
// every other record (a model_change names what was requested, not what
// answered).
function ompSessionRecordUpstream(obj) {
  if (!obj || typeof obj !== 'object' || obj.type !== 'message') return '';
  const rec = obj.message && typeof obj.message === 'object' ? obj.message : obj;
  if (rec.role !== 'assistant') return '';
  for (const up of [rec.upstreamModel, rec.responseModel, rec.response_model]) {
    if (looksLikeModelName(up) && !/\s/.test(up)) return up;
  }
  return '';
}

// lastOmpSessionRecord returns { model, upstream } from the newest
// model_change or assistant record in an omp session: the model it names and,
// for an assistant record, the upstream model its response metadata names
// (#23358). Both '' when none is within OMP_SESSION_MAX_BYTES of the end.
function lastOmpSessionRecord(file) {
  return lastJsonlMatch(file, OMP_SESSION_MAX_BYTES, (line) => {
    if (!line.includes('"model_change"') && !line.includes('"assistant"')) return null;
    try {
      const obj = JSON.parse(line.toString('utf8'));
      const model = ompSessionRecordModel(obj);
      return model ? { model, upstream: ompSessionRecordUpstream(obj) } : null;
    } catch (_) { return null; }
  }) || { model: '', upstream: '' };
}

// detectOmpSelection returns { model, effort, advisorModel, advisorEffort,
// source }, each '' when not found, plus { plannerModel, plannerEffort,
// executorModel, executorEffort } only when prewalk is on (#21253). `source` says where the primary came
// from: 'transcript' (a session's newest model_change or assistant record —
// what omp actually resolved), 'config' (config.yml's default, which is only what omp WILL
// resolve if that provider's credential works), 'fallback' (omp's own
// startup warning said it could not use that default and named the model it
// used instead, see OMP_DEFAULT_FALLBACK_RE), or ''. Never throws: every
// read is best-effort, and a missing sessions directory simply means "not
// running yet", which the config.yml fallback still answers.
//
// A configured model whose provider credential omp has disabled (#7922) is
// NOT reported: omp writes no session until its first turn, so before then
// the config was the only source, and the hub was told `claude-sonnet-5`
// for a container whose omp had silently fallen back to a local 30B model.
// Better no model than a confidently wrong one, as for looksLikeModelName.
function detectOmpSelection() {
  const config = parseOmpConfig(path.join(OMP_AGENT_DIR, 'config.yml'));
  const configured = splitOmpSelection(config.defaultSelection);
  const out = { model: configured.model, effort: configured.effort, advisorModel: '', advisorEffort: '', source: configured.model ? 'config' : '' };

  let newest = null;
  try { newest = newestOmpSession(); } catch (_) {}
  if (newest) {
    // The newest model_change, or the newest assistant turn (omp stamps the
    // model on every one), is what omp is running now. Either can be far
    // from the end of the file: the session's first model_change, or a
    // prewalk handoff followed by large tool output or a compaction record,
    // so a single tail read would fall back to config.yml, which under
    // prewalk is the planner (#22029).
    try {
      const recorded = lastOmpSessionRecord(newest);
      const running = splitOmpSelection(recorded.model);
      if (running.model) {
        out.model = running.model;
        out.source = 'transcript';
        // #23358: the upstream model the same record's response metadata
        // names. Set only when present, so every other reading keeps its shape.
        if (recorded.upstream) out.upstreamModel = recorded.upstream;
        // A session record carries the model but not the level; keep the
        // configured effort only when it was configured for this model.
        out.effort = running.effort || (configured.model === running.model ? configured.effort : '');
      }
    } catch (_) {}
  }
  // The pane said omp could not use this default and named what it runs
  // instead. Only a sighting for the default config.yml names now counts; a
  // transcript, once written, still wins (it records what omp resolved).
  if (out.source === 'config' && ompDefaultFallback && ompDefaultFallback.from === configured.model) {
    out.model = ompDefaultFallback.to;
    out.effort = '';
    out.source = 'fallback';
  }
  if (out.source === 'config' && ompConfiguredProviderBlocked(out.model)) {
    out.model = '';
    out.effort = '';
    out.source = '';
  }

  // #21253: with prewalk on, two models do the main work. Report both, and
  // give the running model the effort its prewalk role runs at when the
  // transcript and the default selection carry none (the executor's level
  // usually comes from defaultThinkingLevel). With prewalk off, nothing here
  // runs and the report is exactly as before.
  const prewalk = ompPrewalkPair();
  if (prewalk) {
    Object.assign(out, prewalk);
    if (!out.effort && out.model) {
      if (out.model === prewalk.executorModel) out.effort = prewalk.executorEffort;
      else if (out.model === prewalk.plannerModel) out.effort = prewalk.plannerEffort;
    }
  }

  const advisorFromConfig = splitOmpSelection(config.advisorSelection);
  let sidecar = null;
  if (newest) {
    const candidate = path.join(newest.slice(0, -'.jsonl'.length), '__advisor.jsonl');
    try { if (fs.statSync(candidate).isFile()) sidecar = candidate; } catch (_) {}
  }
  // #21975: the sidecar belongs to the newest session, so an advisor turn in
  // it is evidence that the advisor reviewed THIS run, whatever the staged
  // launch config said. Without such a turn, `advisor.enabled: false` still
  // means no advisor, and an enabled one is only the configured selection.
  const used = sidecar ? ompAdvisorSidecarModel(sidecar) : '';
  if (used || (config.advisorEnabled !== false && (config.advisorEnabled === true || sidecar))) {
    out.advisorModel = advisorFromConfig.model;
    out.advisorEffort = advisorFromConfig.effort;
    if (used) {
      out.advisorModel = used;
      if (advisorFromConfig.model !== out.advisorModel) out.advisorEffort = '';
    }
  }
  if (used) {
    // Off now, used earlier: config.yml was rewritten to turn the advisor off
    // after its last recorded turn. The model stays for this run's
    // attribution, but the advisor is not claimed to be on.
    if (config.advisorEnabled === false) {
      try {
        if (fs.statSync(path.join(OMP_AGENT_DIR, 'config.yml')).mtimeMs > fs.statSync(sidecar).mtimeMs) out.advisorOffNow = true;
      } catch (_) {}
    }
  }
  return out;
}

// ompAdvisorSidecarModel returns `provider/model` from the newest assistant
// record in an __advisor.jsonl sidecar, or '' when it holds none. Current omp
// nests provider and model under `message` (#21975); older versions wrote
// them at the top level, and both are accepted. A record that names a
// non-assistant role is not evidence that the advisor answered.
function ompAdvisorSidecarModel(sidecar) {
  try {
    for (const obj of tailLinesReversed(sidecar)) {
      if (!obj || typeof obj !== 'object') continue;
      const rec = obj.message && typeof obj.message === 'object' && looksLikeModelName(obj.message.model) ? obj.message : obj;
      if (!looksLikeModelName(rec.model)) continue;
      if (typeof rec.role === 'string' && rec.role !== 'assistant') continue;
      const provider = typeof rec.provider === 'string' && rec.provider && !rec.model.includes('/') ? `${rec.provider}/` : '';
      return `${provider}${rec.model}`;
    }
  } catch (_) {}
  return '';
}

// --- agy: the selected model and effort from its footer (hivecommons/hive#23090) ---
//
// agy keeps no local transcript or config the relay can read for the model
// in use: ~/.gemini/antigravity-cli holds a conversation-summary database and
// onboarding state, and `agy models` needs a signed-in account and lists the
// catalog, not the selection. What agy DOES show is the selection itself, in
// the footer under its input box, right-aligned after the closing rule:
//
//   ────────────────────────────────────────────
//   >
//
//   ────────────────────────────────────────────
//                                           Gemini 3.7 Flash · high
//
// (prefixed with `esc to cancel` while a turn is in flight, and on older
// builds with `? for shortcuts` at rest). agy 1.5.30 also puts the execution
// mode in front, and in Orchestrator mode names the planner (#23585):
//
//                                     auto · Gemini 4 Neon · high
//                      auto · Orchestrator · Gemini 4 Neon · high
//
// It changes as
// soon as the operator picks another model or effort, so it also answers a
// mid-session switch. The fixtures in contributor-relay.test.js are real
// `tmux capture-pane -p` captures of it.
//
// The parse is narrow on purpose. Only the LAST non-blank pane line counts,
// and only when the line above it is the box's rule: anything scrolled up
// into task output (a quoted footer, a stale line from an earlier frame) is
// not the selection. A leading mode word (`auto · `) is skipped. The display
// name must be a Gemini name, because only those map to agy's catalog ids
// without a lookup table: `Gemini 3.7 Flash` is `gemini-3.7-flash`, the stem
// of the `gemini-3.7-flash-{low,medium,high}` catalog entries, and `Gemini 4
// Neon` is `gemini-4-neon`. The one exception is an `Orchestrator · ` segment:
// the model is then agy's Orchestrator id, `gemini-pro-orchestrator-<variant>`
// when the planner is a Gemini 4 name (`Gemini 4 Neon` gives
// `gemini-pro-orchestrator-neon`) and plain `gemini-pro-orchestrator`
// otherwise, and the planner may be a Claude or GPT name too, since agy lets
// the operator pick one (see quotaWindowAppliesToModel). The planner's display
// name is kept as plannerModel; the footer never names the executor, so
// executorModel is `unknown`. The effort is kept apart from the model, so it
// is not counted twice as a suffix. A Claude or GPT name outside
// Orchestrator, an unknown footer, a
// footer hidden by a picker, or no pane at all (headless) yields nothing: the
// model and effort are then unknown, never guessed from the backend or the
// catalog.
const AGY_FOOTER_EFFORTS = ['low', 'medium', 'high', 'xhigh', 'max'];
const AGY_FOOTER_RE = /^(?:esc to cancel|\? for shortcuts)?\s*(?:[a-z][a-z-]*\s+·\s+)?(Orchestrator\s+·\s+)?(Gemini\s\d+(?:\.\d+)?(?:\s(?:Flash\sLite|Flash-Lite|Flash|Pro|[A-Z][a-z]+))?|(?:Claude|GPT)(?:[\s-][A-Za-z0-9.]+){1,3})(?:\s+·\s+([a-z]+))?\s*$/;
const AGY_RULE_RE = /^\s*─{8,}\s*$/;

// parseAgyFooter returns { model, effort } from agy's footer in pane text,
// plus { orchestrator: true, plannerModel, executorModel } for an
// Orchestrator footer, or null when the bottom of the pane is not that
// footer. effort is '' when the footer names no effort; a word outside agy's
// --effort vocabulary rejects the whole footer, because the format is then
// not the one known.
function parseAgyFooter(text) {
  if (typeof text !== 'string' || !text) return null;
  const lines = text.split('\n').map((l) => l.replace(/\s+$/, '')).filter((l) => l.trim() !== '');
  if (lines.length < 2) return null;
  if (!AGY_RULE_RE.test(lines[lines.length - 2])) return null;
  const m = AGY_FOOTER_RE.exec(lines[lines.length - 1]);
  if (!m) return null;
  const effort = m[3] || '';
  if (effort && !AGY_FOOTER_EFFORTS.includes(effort)) return null;
  const displayName = m[2].replace(/\s+/g, ' ');
  const stem = displayName.toLowerCase().replace(/\s/g, '-');
  if (m[1]) {
    // Orchestrator footer: `[mode · ]Orchestrator · <planner> · <effort>`. It
    // names the planner only; the executor is not shown, so it is unknown.
    const variant = /^gemini-4-([a-z]+)$/.exec(stem);
    const model = variant ? `gemini-pro-orchestrator-${variant[1]}` : 'gemini-pro-orchestrator';
    return { model, effort, orchestrator: true, plannerModel: displayName, executorModel: 'unknown' };
  }
  // Outside Orchestrator only a Gemini name maps to a catalog id.
  if (!/^gemini-/.test(stem)) return null;
  return { model: stem, effort };
}

// The relay reads the footer for the model and, separately, for the observed
// effort, back to back in refreshDetectedModel(), which empties this cache
// first. One capture serves both.
const AGY_FOOTER_REUSE_MS = 2000;
let agyFooterCache = { at: 0, value: null };

// One capture without the footer (a picker drawn over it for a moment, a
// failed tmux capture) is not yet evidence that the model is gone, so the last
// footer is held until AGY_FOOTER_MISSES_TO_CLEAR captures in a row miss it
// and the first of those misses is at least AGY_FOOTER_MISS_HOLD_MS old.
// Otherwise a single unlucky tick tells the hub to drop a model it knew, and
// the run can finish recorded as unknown (#23090). The age matters because
// refreshDetectedModel() also runs at auth, task start and standby_declare:
// those can land seconds apart inside one transient picker, and must not
// count as two separate misses. Consecutive progress ticks are a full
// PROGRESS_REPORT_INTERVAL_MS apart; half of it leaves room for timer jitter
// so two ticks in a row still clear.
const AGY_FOOTER_MISSES_TO_CLEAR = 2;
const AGY_FOOTER_MISS_HOLD_MS = PROGRESS_REPORT_INTERVAL_MS / 2;
let agyLastFooter = null;
let agyFooterMisses = 0;
let agyFooterFirstMissAt = 0;

function readAgyFooter() {
  const now = Date.now();
  if (agyFooterCache.at && now - agyFooterCache.at < AGY_FOOTER_REUSE_MS) return agyFooterCache.value;
  let value = parseAgyFooter(capturePaneText());
  if (value) {
    agyLastFooter = value;
    agyFooterMisses = 0;
    agyFooterFirstMissAt = 0;
  } else if (agyLastFooter) {
    agyFooterMisses += 1;
    if (agyFooterMisses === 1) agyFooterFirstMissAt = now;
    if (agyFooterMisses < AGY_FOOTER_MISSES_TO_CLEAR || now - agyFooterFirstMissAt < AGY_FOOTER_MISS_HOLD_MS) {
      console.log(`agy footer not found on this capture; keeping ${agyLastFooter.model} until ${AGY_FOOTER_MISSES_TO_CLEAR} captures in a row miss it over at least ${AGY_FOOTER_MISS_HOLD_MS / 1000}s`);
      value = agyLastFooter;
    } else {
      agyLastFooter = null;
      agyFooterMisses = 0;
      agyFooterFirstMissAt = 0;
    }
  }
  agyFooterCache = { at: now, value };
  return value;
}

// detectAgySelection is agy's SELECTION_DETECTORS entry: the footer's model,
// with source 'footer', or nothing. The effort travels through
// observedAgyEffort() instead, so it is reported as observed. An Orchestrator
// footer's planner and executor (#23585) are logged when they change; they
// are not sent as omp prewalk fields, which mean a different pair, and the
// PR's attributed pair comes from agy's saved settings (#23583).
let agyLoggedOrchestrator = '';
function detectAgySelection() {
  const footer = readAgyFooter();
  if (!footer) return { model: '', effort: '', source: '' };
  const pair = footer.orchestrator ? `${footer.plannerModel} -> ${footer.executorModel}` : '';
  if (pair && pair !== agyLoggedOrchestrator) console.log(`Detected agy Orchestrator from footer: planner ${footer.plannerModel}, executor ${footer.executorModel}`);
  agyLoggedOrchestrator = pair;
  return { model: footer.model, effort: '', source: 'footer' };
}

// observedAgyEffort: the effort agy's footer shows, '' when there is none.
function observedAgyEffort() {
  const footer = readAgyFooter();
  return footer ? footer.effort : '';
}

const MODEL_DETECTORS = { claude: detectClaudeModel, copilot: detectCopilotModel, bob: detectBobModel, codex: () => detectCodexSelection().model, omp: () => detectOmpSelection().model, agy: () => detectAgySelection().model };

// Backends whose transcript yields more than a model name: the effort in
// effect and a second, reviewing model (#7760). Read on the same schedule as
// MODEL_DETECTORS — at auth and on every progress tick — and reported through
// effectiveReasoningEffort() / advisorFields() below.
const SELECTION_DETECTORS = { omp: detectOmpSelection, codex: detectCodexSelection, agy: detectAgySelection };

// REASONING_EFFORT_DEFAULT is what the relay reports when no effort was set
// and the CLI records none: the backend runs at its own default. It is a
// report only, never a launch value: buildLaunchCommand() and
// buildHeadlessArgv() take their flags from effectiveReasoningEffort() and
// REASONING_EFFORT, which never return it (#21723).
const REASONING_EFFORT_DEFAULT = 'default';

// The last model detected from the transcript. Refreshed at auth and on every
// progress tick, so a mid-session `/model` switch is reflected within one
// PROGRESS_REPORT_INTERVAL_MS.
let detectedModel = '';
// Where detectedModel came from (#23358): the detector's own source label,
// 'transcript', 'config', 'fallback' or 'footer' ('transcript' for the
// MODEL_DETECTORS backends, which read only session records), '' when none.
// reportedModelSource() turns it into the wire vocabulary.
let detectedModelSource = '';
// The upstream model the CLI's recorded response metadata names for a routed
// request (#23358), with the model it was recorded for: { forModel, model },
// both '' when nothing is recorded. Only ever reported as resolved_model for a
// router_alias, and only while forModel is still the model being reported.
let detectedUpstream = { forModel: '', model: '' };
// The rest of a SELECTION_DETECTORS reading (#7760): the effort in effect when
// the backend carries it in its own config rather than a flag, and the second
// model that reviewed the work. All '' for backends without a selection
// detector, which leaves every wire field exactly as before.
let detectedEffort = '';
// The effort the CLI's own session records show (#22390, relay child
// #22396), '' when the backend records none. Refreshed on the same cadence
// as detectedModel - at auth and on every progress tick - so a mid-session
// effort change reaches the hub within one progress interval.
let observedEffort = '';
let detectedAdvisorModel = '';
let detectedAdvisorEffort = '';
// True when omp's advisor answered in this session but config.yml was later
// rewritten to turn it off (#21975): used earlier, off now.
let detectedAdvisorOffNow = false;
// omp prewalk's planner and executor (#21253): the model that reads and plans,
// then the one omp switches to at the first edit. Both '' unless prewalk is on.
let detectedPrewalk = { plannerModel: '', plannerEffort: '', executorModel: '', executorEffort: '' };
// The executor model once omp's own transcript shows the prewalk handoff to it
// (#21934), else ''. It is reported as the running model even when AGENT_MODEL
// names the planner: the launch-time model must not hide the observed handoff.
let detectedPrewalkHandoff = '';
// The explicit on/off state of omp's assisting roles (#21934): 'enabled',
// 'disabled', or '' when the relay cannot tell. Sent as prewalk_state /
// advisor_state so the hub can clear a role that was turned off instead of
// keeping its last-reported model.
let detectedRoleStates = { prewalk: '', advisor: '' };

// --- Per-role token usage on terminal reports (#22331, #22349) -------------
//
// The relay's terminal frames (task_complete / task_failed) carry an optional
// `usage` object: { executor: {input_tokens, output_tokens,
// cache_read_tokens, cache_write_tokens}, prewalk: {...}, advisor: {...} },
// each role omitted when its transcript exposed no token fields and the whole
// object omitted for backends with no usage reader. The numbers come from the
// SAME local session transcripts model auto-detection reads (#4117) - the
// claude projects tree and omp's sessions, including the __advisor.jsonl
// sidecar - reading ONLY the token-count fields, never prompt text, and only
// the turns written since THIS task was assigned (currentTaskStartedAt), so a
// session that served several tasks never reports the earlier ones' tokens.
//
// Token counts only, never cost: pricing lives in the hub's own tables
// (src/pkg/tokens), so the hub derives cost where it renders it and local
// models stay comparable on tokens (#22331 decision).
//
// USAGE_SCAN_MAX_BYTES bounds how far back in one transcript the sum reads.
// A task's turns are normally all near the end of the file; the cap only
// bounds a session whose recent records are one huge tool result.
const USAGE_SCAN_MAX_BYTES = 8 * 1024 * 1024;
// USAGE_MAX_TOKENS is a single field's sanity ceiling, mirroring the hub's
// bound (maxRunUsageTokens in task_run_usage.go): anything beyond it is not a
// count a CLI would record and is dropped rather than forwarded.
const USAGE_MAX_TOKENS = 2_000_000_000;

// usageNumber reads one token count out of a usage block: a non-negative
// integer within USAGE_MAX_TOKENS, else null (dropped, never forwarded).
function usageNumber(v) {
  if (typeof v !== 'number' || !Number.isInteger(v)) return null;
  if (v < 0 || v > USAGE_MAX_TOKENS) return null;
  return v;
}

// recordUsageBlock extracts the token-count block a transcript record carries:
// claude nests it under message.usage, omp under usage or message.usage; the
// accepted key spellings are the ones the hub-side scanners document
// (claude_scanner.go, bob_scanner.go). Null when the record carries none, so
// backends that do not expose usage simply report nothing.
function recordUsageBlock(obj) {
  if (!obj || typeof obj !== 'object') return null;
  const holders = [obj.message && typeof obj.message === 'object' ? obj.message.usage : null, obj.usage, obj.tokens];
  for (const holder of holders) {
    if (!holder || typeof holder !== 'object') continue;
    const input = usageNumber(holder.input_tokens ?? holder.inputTokens ?? holder.prompt_tokens ?? holder.input);
    const output = usageNumber(holder.output_tokens ?? holder.outputTokens ?? holder.completion_tokens ?? holder.output);
    const cacheRead = usageNumber(holder.cache_read_input_tokens ?? holder.cacheReadTokens ?? holder.cache_read ?? holder.cached);
    const cacheWrite = usageNumber(holder.cache_creation_input_tokens ?? holder.cacheWriteTokens ?? holder.cache_write);
    if (input === null && output === null && cacheRead === null && cacheWrite === null) continue;
    return { input: input || 0, output: output || 0, cacheRead: cacheRead || 0, cacheWrite: cacheWrite || 0 };
  }
  return null;
}

// recordTimestampMs is a transcript record's timestamp, or null when it
// carries none. Used only to place a record inside this task's window.
function recordTimestampMs(obj) {
  const raw = obj && (obj.timestamp || obj.ts || (obj.message && obj.message.timestamp));
  const t = typeof raw === 'string' ? Date.parse(raw) : (typeof raw === 'number' ? raw : NaN);
  return Number.isFinite(t) ? t : null;
}

// sumUsageSince scans a JSONL transcript backwards (newest first, the same
// minimal-read direction as lastJsonlMatch) and sums the token-count fields
// of the records that belong to this task: a record with a timestamp counts
// when it is at or after sinceMs, and the scan STOPS at the first record
// stamped before the task began (transcripts are append-only and
// chronological, so everything after it is older). A record without a
// timestamp counts only while no pre-task record has been seen. classify
// names the role a record belongs to ('executor' | 'prewalk' | 'advisor', ''
// to skip it); usageOf extracts the record's token block. Returns per-role
// sums keyed by role, only for roles that saw at least one count, or null
// when the file holds nothing usable.
function sumUsageSince(file, sinceMs, classify, usageOf) {
  const fd = fs.openSync(file, 'r');
  try {
    let end = fs.fstatSync(fd).size;
    const floor = Math.max(0, end - USAGE_SCAN_MAX_BYTES);
    let carry = Buffer.alloc(0);
    const totals = {};
    let pastStart = false;
    const fold = (line) => {
      let obj;
      try { obj = JSON.parse(line.toString('utf8')); } catch (_) { return; }
      const at = recordTimestampMs(obj);
      if (at !== null && at < sinceMs) { pastStart = true; return; }
      if (pastStart) return;
      const block = usageOf(obj);
      if (!block) return;
      const role = classify(obj);
      if (!role) return;
      const t = totals[role] || (totals[role] = { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 });
      t.input += block.input;
      t.output += block.output;
      t.cacheRead += block.cacheRead;
      t.cacheWrite += block.cacheWrite;
    };
    while (end > floor) {
      const start = Math.max(floor, end - MODEL_DETECT_TAIL_BYTES);
      const chunk = Buffer.alloc(end - start);
      fs.readSync(fd, chunk, 0, chunk.length, start);
      const data = Buffer.concat([chunk, carry]);
      let lineEnd = data.length;
      while (lineEnd > 0) {
        const nl = data.lastIndexOf(0x0a, lineEnd - 1);
        if (nl < 0) break;
        if (pastStart) break;
        fold(data.subarray(nl + 1, lineEnd));
        lineEnd = nl;
      }
      if (pastStart) break;
      carry = data.subarray(0, lineEnd);
      end = start;
    }
    if (!pastStart && carry.length) fold(carry);
    return Object.keys(totals).length ? totals : null;
  } finally {
    fs.closeSync(fd);
  }
}

// claudeUsageSince sums the executor's token usage over the relay's own
// claude session's turns written since the task began (#22331, #25107). The usage block is
// claude's own message.usage shape, the same one claude_scanner.go reads for
// cost attribution.
function claudeUsageSince(sinceMs) {
  const newest = newestByMtime(claudeTranscriptFiles());
  if (!newest) return null;
  return sumUsageSince(newest, sinceMs, () => 'executor', recordUsageBlock);
}

// ompUsageSince sums omp's per-role token usage since the task began: the
// main session's assistant turns (the planner's turns are prewalk when
// prewalk is on, everything else is the executor) and the __advisor.jsonl
// sidecar's turns for the advisor (#22349). Only a session written since this
// relay started is read (#22887), so a task's usage never comes from the
// previous process's records. omp records carry usage when the
// version writes it; one that does not reports no usage at all.
function ompUsageSince(sinceMs) {
  let newest = null;
  try { newest = newestOmpSession(); } catch (_) { return null; }
  if (!newest) return null;
  const planner = detectedPrewalk.plannerModel;
  const out = sumUsageSince(newest, sinceMs, (obj) => {
    const model = ompSessionRecordModel(obj);
    if (!model) return '';
    return planner && model === planner ? 'prewalk' : 'executor';
  }, recordUsageBlock) || {};
  const sidecar = path.join(newest.slice(0, -'.jsonl'.length), '__advisor.jsonl');
  try {
    if (fs.statSync(sidecar).isFile()) {
      const advisor = sumUsageSince(sidecar, sinceMs, () => 'advisor', recordUsageBlock);
      if (advisor && advisor.advisor) out.advisor = advisor.advisor;
    }
  } catch (_) {}
  return Object.keys(out).length ? out : null;
}

// USAGE_DETECTORS: the backends whose transcripts expose per-turn token
// counts. Every other backend omits `usage` entirely (#22331: omit a role,
// or the whole object, when the backend does not expose it).
const USAGE_DETECTORS = { claude: claudeUsageSince, omp: ompUsageSince };

// usageFields returns the optional per-role token usage for a terminal frame:
// { usage: { executor, prewalk, advisor } } with each role present only when
// its transcript yielded at least one count, and nothing at all for a backend
// without a usage reader or a task whose start time is unknown. Older hubs
// ignore the field; nothing but token counts ever leaves the host.
function usageFields() {
  const detector = USAGE_DETECTORS[BACKEND];
  if (!detector || !currentTaskStartedAt) return {};
  const sinceMs = Date.parse(currentTaskStartedAt);
  if (!Number.isFinite(sinceMs)) return {};
  let usage = null;
  try { usage = detector(sinceMs); } catch (_) { return {}; }
  if (!usage) return {};
  const out = {};
  for (const role of ['executor', 'prewalk', 'advisor']) {
    const u = usage[role];
    if (!u) continue;
    const r = {};
    if (u.input > 0) r.input_tokens = u.input;
    if (u.output > 0) r.output_tokens = u.output;
    if (u.cacheRead > 0) r.cache_read_tokens = u.cacheRead;
    if (u.cacheWrite > 0) r.cache_write_tokens = u.cacheWrite;
    if (Object.keys(r).length > 0) out[role] = r;
  }
  return Object.keys(out).length > 0 ? { usage: out } : {};
}

// detectRunningModel reads the transcript once and returns the model, or ''.
// Never throws; never runs at all when AGENT_MODEL is set (explicit intent
// wins, so there is nothing to detect) or the backend has no known transcript.
function detectRunningModel() {
  if (MODEL) return '';
  const detector = MODEL_DETECTORS[BACKEND];
  if (!detector) return '';
  try { return sanitizeDeclaredValue(detector() || ''); } catch (_) { return ''; }
}

// detectRunningSelection is detectRunningModel's richer sibling for the
// backends in SELECTION_DETECTORS: one read of the transcript and config
// yields the model, its effort and the advisor pair, each sanitized the same
// way a detected model is. Null for every other backend, and on any error.
function detectRunningSelection() {
  const detector = SELECTION_DETECTORS[BACKEND];
  if (!detector) return null;
  try {
    const sel = detector() || {};
    return {
      model: sanitizeDeclaredValue(sel.model || ''),
      effort: sanitizeDeclaredValue(sel.effort || ''),
      advisorModel: sanitizeDeclaredValue(sel.advisorModel || ''),
      advisorEffort: sanitizeDeclaredValue(sel.advisorEffort || ''),
      source: sel.source === 'transcript' || sel.source === 'config' || sel.source === 'fallback' || sel.source === 'footer' ? sel.source : '',
      plannerModel: sanitizeDeclaredValue(sel.plannerModel || ''),
      plannerEffort: sanitizeDeclaredValue(sel.plannerEffort || ''),
      executorModel: sanitizeDeclaredValue(sel.executorModel || ''),
      executorEffort: sanitizeDeclaredValue(sel.executorEffort || ''),
      advisorOffNow: sel.advisorOffNow === true,
      upstreamModel: sanitizeDeclaredValue(sel.upstreamModel || ''),
    };
  } catch (_) { return null; }
}

// refreshDetectedModel re-detects and returns the model currently in effect
// under the fixed precedence (AGENT_MODEL → detected → ''). For a backend with
// a selection detector the same read also refreshes the detected effort and
// the advisor pair (#7760), so a mid-task change to any of them reaches the
// hub on the next progress tick along with the model.
// OBSERVED_EFFORT_DETECTORS reads the CLI's own session records for the
// effort actually in use, per backend (#22390). Backends without an entry
// record nothing the relay can bound and validate, so their observed effort
// stays '' and the reported provenance falls back to the sources below.
const OBSERVED_EFFORT_DETECTORS = {
  claude: observedClaudeEffort,
  copilot: observedCopilotEffort,
  codex: observedCodexEffort,
  omp: observedOmpEffort,
  agy: observedAgyEffort,
};

// One diagnostic line per distinct read error (#22390): an unreadable
// transcript is reported once and never blocks work.
const warnedObservedEffortReads = new Set();

// refreshObservedEffort re-reads the CLI's session records for the effort in
// use. Best-effort: a read error leaves the previous value in place and logs
// once, a missing transcript simply means "not observed".
function refreshObservedEffort() {
  const detect = OBSERVED_EFFORT_DETECTORS[BACKEND];
  if (!detect) {
    observedEffort = '';
    return observedEffort;
  }
  let e = '';
  try {
    e = detect() || '';
  } catch (err) {
    const msg = String((err && err.message) || err);
    if (!warnedObservedEffortReads.has(msg)) {
      warnedObservedEffortReads.add(msg);
      console.error(`Observed-effort read failed (${BACKEND}): ${msg} - reporting the effort without it (#22390)`);
    }
  }
  if (e !== observedEffort) {
    observedEffort = e;
    if (e) console.log(`Observed ${BACKEND} reasoning effort from its session records: ${e}`);
  }
  return observedEffort;
}

function refreshDetectedModel() {
  // #23090: one fresh footer capture per refresh, shared by the observed
  // effort and the selection below.
  agyFooterCache = { at: 0, value: null };
  // #22390: the observed effort refreshes on the same cadence as the model
  // detection, so a mid-session effort change travels with a model change.
  refreshObservedEffort();
  const sel = detectRunningSelection();
  // AGENT_MODEL wins over detection for the primary exactly as before; the
  // advisor has no env var, so it is always what the CLI reports.
  const m = sel ? (MODEL ? '' : sel.model) : detectRunningModel();
  // #23090: agy's footer is a live reading, not a record. When it stays gone
  // (a picker over it, an unknown format, a pane that could not be captured)
  // for AGY_FOOTER_MISSES_TO_CLEAR captures in a row over at least
  // AGY_FOOTER_MISS_HOLD_MS, the model is unknown again rather than the last
  // one seen.
  if (BACKEND === 'agy' && !m && detectedModel) {
    console.log(`${BACKEND} footer no longer names a model; reporting it as unknown (was ${detectedModel})`);
    detectedModel = '';
  }
  if (m && m !== detectedModel) {
    detectedModel = m;
    // Say where the value came from (#7922): a config.yml default is what omp
    // is SET to run, not evidence of what it resolved — the transcript is.
    const from = sel && sel.source === 'config'
      ? `${BACKEND} ${BACKEND === 'codex' ? 'config.toml' : 'config.yml'} (no session transcript yet)`
      : sel && sel.source === 'footer'
        ? `${BACKEND}'s model footer`
        : sel && sel.source === 'fallback' && ompDefaultFallback
          ? `${BACKEND}'s startup warning (it fell back from its configured default ${ompDefaultFallback.from}, which it could not use)`
          : `${BACKEND} session transcript`;
    console.log(`Detected running model from ${from}: ${m}`);
  }
  detectedAdvisorOffNow = !!(sel && sel.advisorOffNow);
  if (sel) {
    detectedEffort = sel.effort;
    if (sel.advisorModel !== detectedAdvisorModel || sel.advisorEffort !== detectedAdvisorEffort) {
      detectedAdvisorModel = sel.advisorModel;
      detectedAdvisorEffort = sel.advisorEffort;
      if (detectedAdvisorModel) {
        console.log(`Detected ${BACKEND} advisor model: ${detectedAdvisorModel}${detectedAdvisorEffort ? ` (${detectedAdvisorEffort})` : ''}`);
      }
    }
    const pw = { plannerModel: sel.plannerModel, plannerEffort: sel.plannerEffort, executorModel: sel.executorModel, executorEffort: sel.executorEffort };
    if (Object.keys(pw).some((k) => pw[k] !== detectedPrewalk[k])) {
      detectedPrewalk = pw;
      if (pw.plannerModel && pw.executorModel) {
        const label = (m, e) => `${m}${e ? ` (${e})` : ''}`;
        console.log(`Detected ${BACKEND} prewalk: ${label(pw.plannerModel, pw.plannerEffort)} -> ${label(pw.executorModel, pw.executorEffort)}`);
      }
    }
    // #21934: the transcript itself shows omp switched to the executor.
    const handoff = sel.source === 'transcript' && pw.plannerModel && pw.executorModel &&
      pw.plannerModel !== pw.executorModel && sel.model === pw.executorModel ? sel.model : '';
    if (handoff && handoff !== detectedPrewalkHandoff) console.log(`Detected ${BACKEND} prewalk handoff to ${handoff}`);
    detectedPrewalkHandoff = handoff;
  } else {
    detectedPrewalkHandoff = '';
  }
  // #23358: the model's provenance moves with the model, so a value kept
  // from an earlier read keeps its source too.
  if (m) detectedModelSource = sel ? sel.source : 'transcript';
  else if (!detectedModel) detectedModelSource = '';
  detectedUpstream = sel && m && sel.upstreamModel
    ? { forModel: m, model: sel.upstreamModel }
    : (BACKEND === 'litellm' ? litellmRecordedUpstream() : { forModel: '', model: '' });
  detectedRoleStates = ompRoleStates();
  // #23795: opt-in router request log; a no-op unless enabled, never awaited.
  refreshRouterServedModel(effectiveModel());
  return effectiveModel();
}

// ompRoleStates reads omp's explicit prewalk and advisor switches (#21934).
// Prewalk is 'enabled' when a pair was detected, 'disabled' when config.yml
// turns it off or omits it, and '' (unknown) when it is on but the pair could
// not be resolved. The advisor is 'enabled' when one was detected, 'disabled'
// only when config.yml sets `advisor.enabled: false` and the session shows no
// advisor turn, else ''. Every other
// backend reports neither.
function ompRoleStates() {
  if (BACKEND !== 'omp') return { prewalk: '', advisor: '' };
  const file = path.join(OMP_AGENT_DIR, 'config.yml');
  let prewalk = '';
  if (detectedPrewalk.plannerModel && detectedPrewalk.executorModel) prewalk = 'enabled';
  else if (fs.existsSync(file) && !parseOmpPrewalkConfig(file).enabled) prewalk = 'disabled';
  // #21975: advisor turns in this session's own sidecar outrank the staged
  // launch config; turned off after those turns, the state is left unknown
  // rather than claimed on or off, so the run keeps its advisor attribution.
  let advisor = '';
  if (detectedAdvisorOffNow) advisor = '';
  else if (detectedAdvisorModel) advisor = 'enabled';
  else if (parseOmpConfig(file).advisorEnabled === false) advisor = 'disabled';
  return { prewalk, advisor };
}

// roleStateFields returns prewalk_state / advisor_state (#21934) for the auth
// frame and progress reports, each omitted when unknown, so every backend
// but omp sends exactly what it sent before.
function roleStateFields() {
  const out = {};
  if (detectedRoleStates.prewalk) out.prewalk_state = detectedRoleStates.prewalk;
  if (detectedRoleStates.advisor) out.advisor_state = detectedRoleStates.advisor;
  return out;
}

// advisorFields returns the optional advisor pair (#7760) for the auth frame
// and for progress reports: the second model that reviewed this work and the
// effort it ran at. Omitted entirely when there is none — an older hub, or a
// backend with no advisor, sees no new field.
function advisorFields() {
  const out = {};
  if (detectedAdvisorModel) out.advisor_model = detectedAdvisorModel;
  if (detectedAdvisorEffort) out.advisor_reasoning_effort = detectedAdvisorEffort;
  return out;
}

// prewalkFields returns omp prewalk's planner and executor (#21253) for the
// auth frame and for progress reports, each with its effort. Omitted entirely
// unless both models are known, so every other backend and an omp with
// prewalk off send exactly what they sent before.
function prewalkFields() {
  const pw = detectedPrewalk;
  if (!pw.plannerModel || !pw.executorModel) return {};
  const out = { prewalk_planner_model: pw.plannerModel, prewalk_executor_model: pw.executorModel };
  if (pw.plannerEffort) out.prewalk_planner_reasoning_effort = pw.plannerEffort;
  if (pw.executorEffort) out.prewalk_executor_reasoning_effort = pw.executorEffort;
  return out;
}

// effectiveModel is the model counterpart of effectiveReasoningEffort(): the
// single source of truth for the model actually reported to the hub. A model
// the entrypoint launch line never passed is not reported (#16222).
function effectiveModel() {
  // #21934: an observed prewalk handoff outranks the launch-time model.
  if (detectedPrewalkHandoff) return detectedPrewalkHandoff;
  if (launchLineDropsModel()) return detectedModel || '';
  return MODEL || detectedModel || '';
}

// modelStateFields says the model is unknown, as model_state, when agy has
// none to report (#23090). agy's footer is a live reading, not a record: once
// it names no model, the one the hub last received is stale. An omitted model
// means "no report" to the hub, which keeps the last value, so the relay says
// `unknown` explicitly and the hub drops it. Other backends read records,
// where an empty read is only a missing report, and send nothing.
function modelStateFields(model) {
  return BACKEND === 'agy' && !model ? { model_state: 'unknown' } : {};
}

// fusionTierFields reports the Copilot Fusion tier the operator declared in
// AGENT_COPILOT_FUSION_TIER (#23915), only for a copilot relay. Additive: an
// unset or malformed value omits the field, so existing signatures are
// unchanged and an older hub ignores it. The tier is never an effort.
function fusionTierFields() {
  if (BACKEND !== 'copilot') return {};
  const tier = String(process.env.AGENT_COPILOT_FUSION_TIER || '').trim().toLowerCase();
  return /^[a-z0-9_-]{1,32}$/.test(tier) ? { fusion_tier: tier } : {};
}

// reportedReasoningEffort is the effort sent to the hub (auth_response and
// task_progress), as distinct from the effort put on the command line. It is
// effectiveReasoningEffort() when that names one (the env var, agy's paired
// effort, or the effort the CLI's own config records), else
// REASONING_EFFORT_DEFAULT, so the stats can tell "not set, backend default"
// apart from a relay that reported nothing (#21723). Never used to build a
// launch flag.
function reportedReasoningEffort() {
  return effectiveReasoningEffort() || REASONING_EFFORT_DEFAULT;
}

// reportedEffortSource is the provenance of the effort sent to the hub
// (#22390, relay child #22396): explicit_override (the operator's setting),
// observed (the CLI's own session records), inferred_default (a config the
// CLI itself reads, or agy's model-paired default), else unknown. The value
// and the source always agree - both come from effectiveReasoningEffort()'s
// precedence, so an observed `medium` is never labelled inferred or vice
// versa.
function reportedEffortSource() {
  if (explicitReasoningEffort()) return EFFORT_SOURCE_EXPLICIT_OVERRIDE;
  const effort = effectiveReasoningEffort();
  if (!effort) return EFFORT_SOURCE_UNKNOWN;
  if (effort === observedEffort) return EFFORT_SOURCE_OBSERVED;
  return EFFORT_SOURCE_INFERRED_DEFAULT;
}

// --- Model identity provenance (#23356, relay child #23358) ----------------
//
// A router alias such as `9router/hive-free` says nothing about the upstream
// model that answered, so the model travels with its provenance, the same way
// reasoning_effort_source travels with the effort. model_source is a closed
// vocabulary: observed (the CLI's own records of the model it runs, served by
// a provider the CLI ships with), configured (AGENT_MODEL or a config file
// only, not evidence of the served model), router_alias (the selection
// resolves through a user-defined provider or an inference route) or unknown.
// resolved_model rides along only for a router_alias, when response metadata,
// a router request log, or unanimous LiteLLM deployment metadata names an
// upstream. Whether a selection is routed is decided from the provider
// definition, never from the alias name.
const MODEL_SOURCE_OBSERVED = 'observed';
const MODEL_SOURCE_CONFIGURED = 'configured';
const MODEL_SOURCE_ROUTER_ALIAS = 'router_alias';
const MODEL_SOURCE_UNKNOWN = 'unknown';

// A provider config file larger than this is not read for routing; the
// selection is then not proven routed and reports its other provenance.
const PROVIDER_CONFIG_MAX_BYTES = 1048576; // 1 MiB

function readProviderConfig(file) {
  try {
    if (fs.statSync(file).size > PROVIDER_CONFIG_MAX_BYTES) return null;
    return fs.readFileSync(file, 'utf8');
  } catch (_) { return null; }
}

// The provider config files omp may hold user-defined providers in (#23794):
// models.yml and models.yaml (omp's own), and models.json (the pi layout omp
// grew out of, which some setups still carry). All are read and merged: a
// provider defined in any of them is user-defined.
const OMP_PROVIDER_CONFIG_FILES = Object.freeze(['models.yml', 'models.yaml', 'models.json']);

// A provider field whose key names an endpoint (baseUrl, baseURL, base_url,
// url, endpoint, host, ...). The same test omp-backend.js's providerBlockUrls
// applies, so every spelling of a user-defined endpoint counts.
const OMP_PROVIDER_ENDPOINT_KEY = /url|endpoint|host/i;

function unquoteProviderScalar(v) {
  const s = String(v).trim();
  const m = /^(["'])(.*)\1$/.exec(s);
  return m ? m[2] : s;
}

// parseFlowValue reads one YAML flow value (`{...}`, `[...]` or a scalar)
// from `s` at `i` and returns [value, nextIndex]. Small on purpose: enough
// for an inline provider mapping such as `9router: { baseUrl: http://x }`.
function parseFlowValue(s, i) {
  while (i < s.length && /\s/.test(s[i])) i++;
  if (s[i] === '{' || s[i] === '[') {
    const isMap = s[i] === '{';
    const close = isMap ? '}' : ']';
    const out = isMap ? {} : [];
    i++;
    for (;;) {
      while (i < s.length && /[\s,]/.test(s[i])) i++;
      if (i >= s.length) return [out, i];
      if (s[i] === close) return [out, i + 1];
      // A closer that does not match this container (`]` inside `{...}`, `}`
      // inside `[...]`) is malformed; skip it so the loop always advances.
      if (s[i] === '}' || s[i] === ']') { i++; continue; }
      const before = i;
      if (isMap) {
        let key;
        [key, i] = parseFlowScalar(s, i, ':');
        if (s[i] === ':') i++;
        let value;
        [value, i] = parseFlowValue(s, i);
        out[unquoteProviderScalar(key)] = value;
      } else {
        let value;
        [value, i] = parseFlowValue(s, i);
        out.push(value);
      }
      if (i <= before) i = before + 1; // belt and braces: never stall
    }
  }
  const [scalar, next] = parseFlowScalar(s, i, '');
  return [unquoteProviderScalar(scalar), next];
}

// parseFlowScalar reads a quoted or plain flow scalar. A plain one ends at
// `,`, `}` or `]`, and at `stop` followed by whitespace (a mapping key's `:`,
// which leaves `http://` inside a value intact).
function parseFlowScalar(s, i, stop) {
  while (i < s.length && /\s/.test(s[i])) i++;
  if (s[i] === '"' || s[i] === "'") {
    const q = s[i];
    const end = s.indexOf(q, i + 1);
    if (end < 0) return [s.slice(i), s.length];
    return [s.slice(i, end + 1), end + 1];
  }
  let j = i;
  while (j < s.length && !',}]'.includes(s[j]) &&
    !(stop && s[j] === stop && (j + 1 >= s.length || /[\s,}\]]/.test(s[j + 1])))) j++;
  return [s.slice(i, j).trim(), j];
}

function parseFlowMapping(text) {
  try {
    const [value] = parseFlowValue(text.replace(/\s+#[^\n]*/g, ''), 0);
    return value && typeof value === 'object' && !Array.isArray(value) ? value : null;
  } catch (_) { return null; }
}

// ompProviderDefsFromYaml returns { providerId: { field: value } } from omp's
// models.yml: a top-level `providers:` mapping (key quoted or not), each
// provider a key at one indent whose fields sit at the first deeper indent,
// or an inline flow mapping on the provider line, or the whole `providers:`
// value written as one flow mapping. Only the provider's own top-level fields
// are kept; nested lists (models:) are not walked.
function ompProviderDefsFromYaml(text) {
  const defs = {};
  const lines = text.split('\n').map(l => l.replace(/\r$/, ''));
  let inProviders = false;
  let childIndent = -1;
  let fieldIndent = -1;
  let current = '';
  for (let n = 0; n < lines.length; n++) {
    const line = lines[n];
    const trimmed = line.trim();
    if (trimmed === '' || trimmed.startsWith('#')) continue;
    const indent = line.length - line.trimStart().length;
    if (indent === 0) {
      const top = /^["']?providers["']?\s*:\s*(.*)$/.exec(line);
      inProviders = !!top;
      current = '';
      childIndent = -1;
      if (top && top[1].trim().startsWith('{')) {
        // `providers: { ... }`, possibly spanning the following indented lines.
        let flow = top[1];
        while (n + 1 < lines.length && /^\s/.test(lines[n + 1])) flow += '\n' + lines[++n];
        const parsed = parseFlowMapping(flow);
        if (parsed) Object.assign(defs, parsed);
        inProviders = false;
      }
      continue;
    }
    if (!inProviders) continue;
    if (childIndent < 0) childIndent = indent;
    if (indent === childIndent) {
      const m = /^("[^"]+"|'[^']+'|[^\s:#][^:#]*?)\s*:(?:\s+(.*))?$/.exec(trimmed);
      current = m ? unquoteProviderScalar(m[1]) : '';
      fieldIndent = -1;
      if (!current) continue;
      const rest = m[2] ? m[2].trim() : '';
      if (rest.startsWith('{')) {
        let flow = rest;
        while (n + 1 < lines.length && (lines[n + 1].length - lines[n + 1].trimStart().length) > childIndent) flow += '\n' + lines[++n];
        defs[current] = parseFlowMapping(flow) || {};
        current = '';
      } else {
        defs[current] = defs[current] || {};
      }
      continue;
    }
    if (!current || indent < childIndent) continue;
    if (fieldIndent < 0) fieldIndent = indent;
    if (indent !== fieldIndent) continue;
    const f = /^("[^"]*"|'[^']*'|[^\s:#][^:#]*?)\s*:(?:\s+(.*?))?\s*$/.exec(trimmed);
    if (!f) continue;
    defs[current][unquoteProviderScalar(f[1])] = unquoteProviderScalar((f[2] || '').replace(/(^|\s+)#.*$/, ''));
  }
  return defs;
}

// ompProviderDefs parses one provider config file's text: JSON first (a
// models.json, or a models.yml written as JSON, which YAML accepts), else
// the YAML subset above. {} when nothing parses.
function ompProviderDefs(text) {
  try {
    const parsed = JSON.parse(text);
    const providers = parsed && typeof parsed === 'object' ? parsed.providers : null;
    return providers && typeof providers === 'object' && !Array.isArray(providers) ? providers : {};
  } catch (_) {}
  try { return ompProviderDefsFromYaml(text); } catch (_) { return {}; }
}

function providerDefHasEndpoint(def) {
  if (!def || typeof def !== 'object' || Array.isArray(def)) return false;
  return Object.keys(def).some(k => OMP_PROVIDER_ENDPOINT_KEY.test(k) &&
    typeof def[k] === 'string' && unquoteProviderScalar(def[k]) !== '');
}

// ompRoutedProviders returns the lowercased ids of the providers omp's
// provider config (models.yml, models.yaml and models.json under
// OMP_AGENT_DIR, #23794) defines with their own non-empty endpoint, however
// that endpoint key is spelled: user-defined endpoints, so a model served
// through one is a router alias. Only the provider ids and their endpoint
// fields are looked at; apiKey and headers are never used.
function ompRoutedProviders() {
  const out = new Set();
  for (const name of OMP_PROVIDER_CONFIG_FILES) {
    const text = readProviderConfig(path.join(OMP_AGENT_DIR, name));
    if (text === null) continue;
    const defs = ompProviderDefs(text);
    for (const id of Object.keys(defs)) {
      if (providerDefHasEndpoint(defs[id])) out.add(String(id).trim().toLowerCase());
    }
  }
  return out;
}

// piRoutedProvider says whether pi's models.json defines `provider` as a
// custom provider with its own non-empty `baseUrl` (#23358). Only that key is
// read; the provider's apiKey and headers are never touched.
function piRoutedProvider(provider) {
  const dir = PI_ENV.PI_CODING_AGENT_DIR || path.join(PI_ENV.HOME || MODEL_DETECT_HOME, '.pi', 'agent');
  const text = readProviderConfig(path.join(dir, 'models.json'));
  if (text === null) return false;
  let models;
  try { models = JSON.parse(text); } catch (_) { return false; }
  const providers = models && typeof models.providers === 'object' && models.providers ? models.providers : {};
  const def = Object.prototype.hasOwnProperty.call(providers, provider) ? providers[provider] : null;
  return !!(def && typeof def === 'object' && typeof def.baseUrl === 'string' && def.baseUrl.trim());
}

// modelIsRouterAlias says whether `model` resolves through a user-defined
// provider or endpoint (#23358): every litellm selection (an inference route
// by definition), an omp selection whose provider omp's provider config
// (models.yml, models.yaml or models.json, #23794) defines with its own
// endpoint, or a pi selection whose provider models.json defines with one.
// Decided from the provider definition, never from the model's name.
function modelIsRouterAlias(model) {
  if (BACKEND === 'litellm') return true;
  if (BACKEND === 'omp') {
    const slash = model.indexOf('/');
    return slash > 0 && ompRoutedProviders().has(model.slice(0, slash).toLowerCase());
  }
  if (BACKEND === 'pi') return PI_SELECTION.valid && piRoutedProvider(PI_SELECTION.provider);
  return false;
}

// litellmRecordedUpstream reads the model the LiteLLM route's own responses
// named (#23358): litellm runs the claude binary, whose transcript records
// each response's `model` field. Only a transcript written since this relay
// started counts (bounded like newestCodexRollout, #21736), and only for the
// alias AGENT_MODEL names; anything else is { forModel: '', model: '' }.
function litellmRecordedUpstream() {
  const none = { forModel: '', model: '' };
  if (!MODEL) return none;
  try {
    const newest = newestByMtime(claudeTranscriptFiles());
    if (!newest || fs.statSync(newest).mtimeMs < Date.parse(relayStartedAt)) return none;
    for (const obj of tailLinesReversed(newest)) {
      const up = obj && obj.message && obj.message.model;
      if (looksLikeModelName(up)) return { forModel: MODEL, model: sanitizeDeclaredValue(up) };
    }
  } catch (_) {}
  return none;
}

// Cache only alias/model pairs from the contributor's own LiteLLM proxy.
// Limit: /model/info lists the alias's own deployments, not LiteLLM's
// fallbacks, context_window_fallbacks or content_policy_fallbacks, which send
// a failed request to a different model group. A task served by a fallback is
// still credited to the primary upstream named here; only recorded response
// metadata or the request log (preferred in modelSourceFields) can tell.
const LITELLM_ENDPOINT = (process.env.HIVE_LITELLM_ENDPOINT || '').trim();
const LITELLM_API_KEY = (process.env.HIVE_LITELLM_API_KEY || '').trim();
const LITELLM_MODEL_INFO_TTL_MS = 60_000;
const LITELLM_MODEL_INFO_TIMEOUT_MS = 3000;
let liteLLMModelInfo = new Map();
let liteLLMModelInfoExpiresAt = 0;
let liteLLMModelInfoPending = null;

function parseLiteLLMModelInfo(doc) {
  const models = new Map();
  if (!doc || !Array.isArray(doc.data)) return models;
  for (const deployment of doc.data) {
    if (!deployment || typeof deployment.model_name !== 'string') continue;
    const alias = deployment.model_name;
    const upstream = deployment.litellm_params && deployment.litellm_params.model;
    // A missing, placeholder or conflicting deployment invalidates the whole
    // alias. A later matching deployment cannot make it unambiguous again.
    // Match the hub's 64-character capability limit so a model ID is never
    // truncated into a different model during attribution.
    const valid = typeof upstream === 'string' && /^[a-z0-9][a-z0-9._:/@+-]{0,63}$/i.test(upstream) &&
      !upstream.endsWith('/') && (!LITELLM_API_KEY || upstream !== LITELLM_API_KEY);
    if (!valid || (models.has(alias) && models.get(alias) !== upstream)) models.set(alias, '');
    else models.set(alias, upstream);
  }
  return models;
}

// Refresh at authentication and at the work boundary, single-flight across
// hubs. A failed lookup replaces the old result and is cached too, so a
// proxy that denies model info cannot stall every idle poll.
function refreshLiteLLMModelInfo() {
  if (BACKEND !== 'litellm' || !LITELLM_ENDPOINT || Date.now() < liteLLMModelInfoExpiresAt) return null;
  if (liteLLMModelInfoPending) return liteLLMModelInfoPending;
  let url;
  try { url = new URL(LITELLM_ENDPOINT); } catch (_) { return null; }
  if (!['http:', 'https:'].includes(url.protocol) || url.username || url.password) return null;
  url.pathname = url.pathname.replace(/\/+$/, '').replace(/\/v1$/, '') + '/model/info';
  url.search = '';
  url.hash = '';
  const headers = LITELLM_API_KEY ? { Authorization: `Bearer ${LITELLM_API_KEY}` } : {};
  liteLLMModelInfoPending = getRouterJSON(url, headers, { signal: AbortSignal.timeout(LITELLM_MODEL_INFO_TIMEOUT_MS) }).then(doc => {
    liteLLMModelInfo = parseLiteLLMModelInfo(doc);
    liteLLMModelInfoExpiresAt = Date.now() + LITELLM_MODEL_INFO_TTL_MS;
  }).finally(() => { liteLLMModelInfoPending = null; });
  return liteLLMModelInfoPending;
}

// reportedModelSource is the provenance of the model sent to the hub
// (#23358): router_alias when the selection resolves through a user-defined
// provider, else observed when the CLI's own records name it (a session
// record, or omp's startup fallback warning and agy's model footer, both the
// CLI's own report of what it runs) or the observed prewalk handoff, else
// configured when it comes only from AGENT_MODEL or a config file, else
// unknown. Like reportedEffortSource, the model and its source come from the
// same precedence, so they always agree.
function reportedModelSource() {
  const model = effectiveModel();
  if (!model) return MODEL_SOURCE_UNKNOWN;
  let routed = false;
  try { routed = modelIsRouterAlias(model); } catch (_) {}
  if (routed) return MODEL_SOURCE_ROUTER_ALIAS;
  if (detectedPrewalkHandoff && model === detectedPrewalkHandoff) return MODEL_SOURCE_OBSERVED;
  if (MODEL && model === MODEL) return MODEL_SOURCE_CONFIGURED;
  if (model === detectedModel) {
    if (detectedModelSource === 'config') return MODEL_SOURCE_CONFIGURED;
    if (detectedModelSource) return MODEL_SOURCE_OBSERVED;
  }
  return MODEL_SOURCE_UNKNOWN;
}

// modelSourceFields prefers recorded response evidence, then the request log,
// then a LiteLLM alias's unanimous deployment model. A response echoing the
// alias is not evidence, while a proxy can explicitly configure that same name.
// The proxy_config answer is the configured primary: a request LiteLLM
// rerouted through a fallback model group is not visible in /model/info.
function modelSourceFields() {
  const source = reportedModelSource();
  const out = { model_source: source };
  if (source !== MODEL_SOURCE_ROUTER_ALIAS) return out;
  const model = effectiveModel();
  const up = detectedUpstream.model;
  const slash = model.indexOf('/');
  const bare = slash > 0 ? model.slice(slash + 1) : model;
  if (up && detectedUpstream.forModel === model && up !== model && up !== bare) {
    return { ...out, resolved_model: up };
  }
  const recorded = routerUsageResolvedFields(model);
  if (recorded.resolved_model) return { ...out, ...recorded };
  const configured = liteLLMModelInfo.get(model);
  if (configured) return { ...out, resolved_model: configured, resolved_model_source: 'proxy_config' };
  return out;
}

// --- Router request-log adapters (#23795) -----------------------------------
//
// A router combo (9router/hive-free) often answers with the alias in the
// response's own `model` field, so the CLI's records cannot say which upstream
// served it. The router's own request log can. This is opt-in: nothing is read
// unless AGENT_ROUTER_USAGE_URL names the contributor's local router AND the
// relay owns the log: AGENT_ROUTER_USAGE_EXCLUSIVE=1 declares the router
// serves only this relay; AGENT_ROUTER_USAGE_CALLER=name instead counts
// only records naming that caller. Without ownership a shared router's
// busiest model is usually another client's, so nothing is fetched at all.
//
// Each fetched page is downloaded whole (9Router redacts request/response
// payloads server-side; the rest of each record still arrives), then only
// five fields per request are extracted: the served `model`, `timestamp`,
// `id` (to count each request once across pages), `status` and `caller`.
// Nothing else is stored, logged or forwarded, and the page is dropped as
// soon as those fields are taken from it. Extraction after download is not
// privacy at the source: a metadata-only router endpoint would be, and the
// caller filter above is shaped to use one when a router offers it.
//
// One adapter per router. Each says how to build a request for the log since
// a time, which header carries the optional key, how to find the entry list in
// a page, and how to take the three fields from one entry. OmniRouter or
// LiteLLM (/spend/logs) can be added here the same way.
const ROUTER_USAGE_ADAPTERS = {
  '9router': {
    // 9Router's dashboard request log; /api/usage is open on a local router
    // unless its dashboard login is required, when the key is the auth_token.
    path: '/api/usage/request-details',
    pageSize: 100,
    query: (sinceIso, page) => ({ startDate: sinceIso, page: String(page), pageSize: '100' }),
    authHeaders: (key) => ({ Cookie: `auth_token=${key}` }),
    entries: (doc) => (doc && Array.isArray(doc.details) ? doc.details : null),
    entryFields: (e) => (e && typeof e === 'object' ? { model: e.model, timestamp: e.timestamp, id: e.id, status: e.status, caller: e.caller } : null),
    pagination: (doc) => (doc && doc.pagination && typeof doc.pagination === 'object' ? doc.pagination : null),
  },
};
const ROUTER_USAGE_KIND = (process.env.AGENT_ROUTER_USAGE_KIND || '9router').trim().toLowerCase();
const ROUTER_USAGE_ADAPTER = Object.prototype.hasOwnProperty.call(ROUTER_USAGE_ADAPTERS, ROUTER_USAGE_KIND)
  ? ROUTER_USAGE_ADAPTERS[ROUTER_USAGE_KIND] : null;
const ROUTER_USAGE_URL = (process.env.AGENT_ROUTER_USAGE_URL || '').trim();
const ROUTER_USAGE_KEY = (process.env.AGENT_ROUTER_USAGE_KEY || '').trim();
// The provider id a model alias must carry (`<provider>/<alias>`) to belong
// to this router: the adapter's own name unless the contributor named the
// provider differently in the CLI's config.
const ROUTER_USAGE_PROVIDER = ((process.env.AGENT_ROUTER_PROVIDER || '').trim() || ROUTER_USAGE_KIND).toLowerCase();
// Ownership of the router log: EXCLUSIVE declares this router serves only
// this relay; CALLER names this relay in records that carry a caller.
// Neither set: the log is shared or unidentifiable, its busiest model is
// likely another client's, and nothing is read.
const ROUTER_USAGE_EXCLUSIVE = process.env.AGENT_ROUTER_USAGE_EXCLUSIVE === '1';
const ROUTER_USAGE_CALLER = (process.env.AGENT_ROUTER_USAGE_CALLER || '').trim();
const ROUTER_USAGE_SUCCESS_STATUSES = new Set(['success', 'ok', 'completed', 'succeeded', 'done']);
const ROUTER_USAGE_TIMEOUT_MS = 3000;
const ROUTER_USAGE_MAX_BYTES = 4 * 1024 * 1024;
const ROUTER_USAGE_MAX_PAGES = 5;
const ROUTER_USAGE_MIN_INTERVAL_MS = 15000;

// The last reading, scoped to the task and alias it was read for, so it is
// never reported for another task or after a model switch.
let routerServed = { taskStartedAt: '', forModel: '', model: '' };
// The in-flight read and the throttle are keyed on the task they belong to,
// so a read left over from the previous task never blocks the next task's
// first read.
let routerUsageInFlight = null; // { taskStartedAt, promise }
let routerUsageLastAt = 0;
let routerUsageLastTask = '';
const warnedRouterUsage = new Set();

function routerUsageOwned() {
  return ROUTER_USAGE_EXCLUSIVE || !!ROUTER_USAGE_CALLER;
}

function routerUsageEnabled() {
  return !!(ROUTER_USAGE_URL && ROUTER_USAGE_ADAPTER && routerUsageOwned());
}

// routerAliasBelongsToRouter says whether `model` is `<provider>/<alias>`
// with the provider this router is configured as.
function routerAliasBelongsToRouter(model) {
  const slash = typeof model === 'string' ? model.indexOf('/') : -1;
  return slash > 0 && model.slice(0, slash).toLowerCase() === ROUTER_USAGE_PROVIDER;
}

// routerUsageEntries takes { model, at, id, status, caller } of each request
// in one parsed log page through the adapter, reading nothing else, and
// drops entries with no usable model or timestamp.
function routerUsageEntries(adapter, doc) {
  const list = adapter.entries(doc);
  if (!list) return null;
  const out = [];
  for (const raw of list) {
    const f = adapter.entryFields(raw);
    if (!f) continue;
    const model = sanitizeDeclaredValue(typeof f.model === 'string' ? f.model : '');
    const at = typeof f.timestamp === 'string' || typeof f.timestamp === 'number' ? new Date(f.timestamp).getTime() : NaN;
    if (!looksLikeModelName(model) || !Number.isFinite(at)) continue;
    const status = typeof f.status === 'string' ? f.status.trim().toLowerCase() : '';
    const caller = sanitizeDeclaredValue(typeof f.caller === 'string' ? f.caller : '');
    out.push({ model, at, id: typeof f.id === 'string' || typeof f.id === 'number' ? String(f.id) : '', status, caller });
  }
  return out;
}

// routerUsageServedModel picks the upstream that served the most successful
// requests of `alias` since `sinceMs`, counting each request id once and
// only this relay's own requests when `caller` is given. A tie goes to the
// one that served most recently. The alias itself (with or without its
// provider) is never an upstream. '' when nothing qualifies. The served
// model is reported exactly as recorded: 9Router model ids already carry
// any upstream namespace, so prefixing the routing provider would
// double-prefix them and split fleet stats against the transcript path.
function routerUsageServedModel(entries, sinceMs, alias, caller) {
  const wantCaller = typeof caller === 'string' ? caller : '';
  const usable = entries.filter((e) => {
    if (wantCaller && e.caller !== wantCaller) return false;
    const st = typeof e.status === 'string' ? e.status.trim().toLowerCase() : '';
    return !st || ROUTER_USAGE_SUCCESS_STATUSES.has(st);
  });
  const slash = alias.indexOf('/');
  const bare = slash > 0 ? alias.slice(slash + 1) : alias;
  const seen = new Set();
  const counts = new Map();
  for (const e of usable) {
    if (e.at < sinceMs || e.model === alias || e.model === bare) continue;
    if (e.id) {
      if (seen.has(e.id)) continue;
      seen.add(e.id);
    }
    const c = counts.get(e.model) || { n: 0, last: 0 };
    c.n++;
    if (e.at > c.last) c.last = e.at;
    counts.set(e.model, c);
  }
  let best = '';
  let bestC = null;
  for (const [model, c] of counts) {
    if (!bestC || c.n > bestC.n || (c.n === bestC.n && c.last > bestC.last)) { best = model; bestC = c; }
  }
  return best;
}

// routerUsagePagination returns the adapter's page-continuation info for
// one parsed log page, or null when the adapter does not expose it (the
// caller then falls back to the raw page length).
function routerUsagePagination(adapter, doc) {
  if (!adapter || typeof adapter.pagination !== 'function') return null;
  try {
    const pg = adapter.pagination(doc);
    return pg && typeof pg === 'object' ? pg : null;
  } catch (_) { return null; }
}

// getRouterJSON fetches proxy metadata as parsed JSON, or null on any failure:
// a non-2xx answer, a redirect, a timeout, a body over ROUTER_USAGE_MAX_BYTES
// or one that does not parse. The body is never logged.
function getRouterJSON(url, headers, requestOptions) {
  return new Promise((resolve) => {
    let done = false;
    const finish = (v) => { if (!done) { done = true; resolve(v); } };
    let req;
    try {
      const mod = url.protocol === 'https:' ? https : http;
      req = mod.get(url, { headers: { Accept: 'application/json', ...headers }, ...requestOptions }, (res) => {
        if (res.statusCode < 200 || res.statusCode >= 300) {
          res.resume();
          finish(null);
          return;
        }
        const chunks = [];
        let size = 0;
        res.on('data', (c) => {
          size += c.length;
          if (size > ROUTER_USAGE_MAX_BYTES) { req.destroy(); finish(null); return; }
          chunks.push(c);
        });
        res.on('end', () => {
          try { finish(JSON.parse(Buffer.concat(chunks).toString('utf8'))); } catch (_) { finish(null); }
        });
        res.on('error', () => finish(null));
        res.on('aborted', () => finish(null));
      });
    } catch (_) { finish(null); return; }
    req.on('timeout', () => { req.destroy(); finish(null); });
    req.on('error', () => finish(null));
  });
}

// routerUsageUrl builds the adapter's log URL for one page: the adapter's own
// path when AGENT_ROUTER_USAGE_URL names only the router, else that path as is.
function routerUsageUrl(adapter, sinceIso, page) {
  const url = new URL(ROUTER_USAGE_URL);
  if (url.pathname === '' || url.pathname === '/') url.pathname = adapter.path;
  for (const [k, v] of Object.entries(adapter.query(sinceIso, page))) url.searchParams.set(k, v);
  return url;
}

// refreshRouterServedModel reads the router's log for the current task and
// keeps the most-used upstream for `model`. Off unless enabled, and only for
// a router_alias of this router while a task runs. Fire-and-forget: the
// caller never waits, a failure keeps no new reading, and at most one read
// runs at a time, ROUTER_USAGE_MIN_INTERVAL_MS apart. Returns the promise so
// tests can await it.
// `force` (the terminal report) bypasses the throttle and waits out a read
// already running for this task, so the read it starts is a fresh one.
function refreshRouterServedModel(model, { force = false } = {}) {
  if (!routerUsageEnabled() || !currentTaskStartedAt) return Promise.resolve();
  if (!routerAliasBelongsToRouter(model)) return Promise.resolve();
  const sinceIso = currentTaskStartedAt;
  const sinceMs = Date.parse(sinceIso);
  if (!Number.isFinite(sinceMs)) return Promise.resolve();
  if (routerUsageInFlight && routerUsageInFlight.taskStartedAt === sinceIso) {
    if (!force) return Promise.resolve();
    return routerUsageInFlight.promise.then(() => refreshRouterServedModel(model, { force }));
  }
  if (!force && routerUsageLastTask === sinceIso && Date.now() - routerUsageLastAt < ROUTER_USAGE_MIN_INTERVAL_MS) return Promise.resolve();
  let source = '';
  try { source = reportedModelSource(); } catch (_) {}
  if (source !== MODEL_SOURCE_ROUTER_ALIAS) return Promise.resolve();
  routerUsageLastAt = Date.now();
  routerUsageLastTask = sinceIso;
  const adapter = ROUTER_USAGE_ADAPTER;
  const headers = ROUTER_USAGE_KEY ? adapter.authHeaders(ROUTER_USAGE_KEY) : {};
  const run = (async () => {
    const entries = [];
    for (let page = 1; page <= ROUTER_USAGE_MAX_PAGES; page++) {
      let url;
      try { url = routerUsageUrl(adapter, sinceIso, page); } catch (_) { return null; }
      const doc = await getRouterJSON(url, headers, { timeout: ROUTER_USAGE_TIMEOUT_MS });
      const got = routerUsageEntries(adapter, doc);
      if (!got) return null;
      entries.push(...got);
      const pg = routerUsagePagination(adapter, doc);
      if (pg && (typeof pg.hasNext === 'boolean' || typeof pg.totalPages === 'number')) {
        const totalPages = typeof pg.totalPages === 'number' ? pg.totalPages : null;
        if (totalPages !== null && totalPages > ROUTER_USAGE_MAX_PAGES) return null;
        const hasNext = typeof pg.hasNext === 'boolean' ? pg.hasNext : totalPages > page;
        if (!hasNext) return entries;
        continue;
      }
      const rawList = adapter.entries(doc);
      if (adapter.pageSize > (Array.isArray(rawList) ? rawList.length : got.length)) return entries;
      continue;
    }
    return null;
  })().then((entries) => {
    if (!entries) {
      const key = `${ROUTER_USAGE_KIND} unreachable`;
      if (!warnedRouterUsage.has(key)) {
        warnedRouterUsage.add(key);
        console.error(`Router request log (${ROUTER_USAGE_KIND}) could not be read; reporting no resolved_model from it (#23795)`);
      }
      return;
    }
    // A task switch or a model change while the read ran makes it stale.
    if (currentTaskStartedAt !== sinceIso) return;
    const served = routerUsageServedModel(entries, sinceMs, model, ROUTER_USAGE_CALLER);
    if (served) {
      if (served !== routerServed.model || routerServed.taskStartedAt !== sinceIso) {
        console.log(`Router request log (${ROUTER_USAGE_KIND}): ${model} served by ${served}`);
      }
      routerServed = { taskStartedAt: sinceIso, forModel: model, model: served };
    }
  }).catch(() => {}).finally(() => { if (routerUsageInFlight && routerUsageInFlight.promise === run) routerUsageInFlight = null; });
  routerUsageInFlight = { taskStartedAt: sinceIso, promise: run };
  return run;
}

// routerUsageResolvedFields returns { resolved_model } from the router log
// reading for `model` in the current task, else {} (disabled, unreachable,
// another task, another alias, or an alias of another router).
function routerUsageResolvedFields(model) {
  if (!routerUsageEnabled() || !currentTaskStartedAt) return {};
  if (!routerAliasBelongsToRouter(model)) return {};
  const r = routerServed;
  if (!r.model || r.taskStartedAt !== currentTaskStartedAt || r.forModel !== model) return {};
  return { resolved_model: r.model };
}

// progressModelFields returns the optional model/effort fields piggybacked on
// periodic task_progress reports, so the hub can track a mid-session model
// switch. An empty model is omitted entirely (an older hub ignores the
// fields), and agy says it is unknown (modelStateFields); the effort is
// always reported, as `default` when none is known.
function progressModelFields() {
  const out = {};
  const model = effectiveModel();
  if (model) out.model = model;
  Object.assign(out, modelStateFields(model));
  out.reasoning_effort = reportedReasoningEffort();
  Object.assign(out, fusionTierFields());
  // #22390: the provenance travels beside the value; an older hub ignores
  // it, and an older relay omitting it reads as unknown hub-side.
  out.reasoning_effort_source = reportedEffortSource();
  // #23358: the model's provenance, and the upstream a router alias resolved
  // to when its responses recorded one. Additive; an older hub ignores them.
  Object.assign(out, modelSourceFields());
  Object.assign(out, advisorFields(), prewalkFields(), roleStateFields());
  // #23658: OOM kills and memory stalls seen during this task.
  Object.assign(out, containerMemoryFields());
  return out;
}

function buildLaunchCommand() {
  if (cachedLaunchCommand) return cachedLaunchCommand;
  if (ENTRYPOINT_LAUNCH_CMD) {
    cachedLaunchCommand = ENTRYPOINT_LAUNCH_CMD;
    return cachedLaunchCommand;
  }
  const { cmd, perm } = resolveBackendShell();
  // effortFlagFor() pairs agy's --effort with --model, never on its own: agy
  // without --model needs no --effort, and passing one alone would be a flag
  // agy has no model to apply. config/backends.conf's
  // backend_selection_flags_shell emits the same two flags for local mode.
  cachedLaunchCommand = [cmd, perm, modelFlagFor(), effortFlagFor()].filter(Boolean).join(' ');
  return cachedLaunchCommand;
}

// --- Headless (non-interactive) one-shot dispatch (kubestellar/hive#2538) ---
//
// Backends whose CLI supports a one-shot / print invocation that takes the
// prompt on the command line, runs to completion, and EXITS with a meaningful
// status — the property the headless mode needs. Each entry says how to turn
// (binary, perm-flags, prompt) into an argv:
//
//   flag — the sub-command/flag(s) that select one-shot mode. Either a single
//          token, where the prompt follows as a bare positional
//          (`claude -p "<prompt>"`, `codex exec "<prompt>"`), or an array of
//          leading tokens when a sub-command AND a flag both precede the
//          prompt (`goose run --no-session -t "<prompt>"`). Either way the
//          prompt is appended as the final, distinct argv element.
//
// Backends NOT listed here have no known non-interactive entry point (bob /
// aider drive an interactive TUI), so headless mode refuses them LOUDLY at
// task time rather than silently stalling. Extending this table is how a
// future PR adds a backend once its headless invocation is verified.
// reviewCredentials names documented model-login variables that a ClankeR
// review child may inherit. GitHub and relay credentials are never listed.
const HEADLESS_BACKENDS = {
  // Use the canonical Crux adapter for capability checks, isolated auth/state,
  // NDJSON results and cancellation. The task is sent on stdin, not argv.
  cline: { flag: [] },
  // claude -p "<prompt>" — print mode: runs the prompt non-interactively and
  // exits. Same perm flags as the interactive launch (bypass permissions).
  claude: { flag: '-p', reviewCredentials: ['ANTHROPIC_API_KEY', 'ANTHROPIC_AUTH_TOKEN', 'CLAUDE_CODE_OAUTH_TOKEN'] },
  // litellm is the claude binary pointed at a LiteLLM proxy, so the same
  // print-mode invocation applies.
  litellm: { flag: '-p', reviewCredentials: ['ANTHROPIC_API_KEY', 'ANTHROPIC_AUTH_TOKEN'] },
  // fakeclaude is the fake-hub fixture's stand-in CLI (bin/fakehub/fake-claude,
  // #24541): claude-shaped `-p <prompt>` one-shot, no credential, no quota.
  // Selected with the backend setting like any real CLI so a client test
  // drives THIS relay and a real container, only swapping the AI for a script.
  fakeclaude: { flag: '-p', reviewCredentials: [] },
  // copilot -p "<prompt>" — non-interactive programmatic mode.
  copilot: { flag: '-p' },
  // codex exec "<prompt>" — Codex's non-interactive execution sub-command.
  // --skip-git-repo-check: exec refuses to run at all in a cwd that is not a
  // git repository ("Not inside a trusted directory..."), and the task
  // workspace root is exactly that — the agent clones INTO it as its first
  // act. Verified live against codex 0.146.0 via bin/test_backend_smoke.sh.
  codex: { flag: ['exec', '--skip-git-repo-check'], reviewCredentials: ['CODEX_API_KEY', 'OPENAI_API_KEY'] },
  // goose run --no-session -t "<prompt>" — goose's one-shot sub-command. The
  // bare `goose` binary drives the interactive TUI, but `goose run` is a
  // documented non-interactive entry point (#2828): `-t` takes the prompt as
  // its VALUE (not a trailing positional), and --no-session skips creating or
  // resuming a session file, which one-shot dispatch never needs. Verified
  // against goose 1.37.0 — the version src/Dockerfile pins via GOOSE_VERSION —
  // that `run`, `-t` and `--no-session` all exist and that a failed run exits
  // non-zero, which is the exit-code contract runHeadlessTask() relies on.
  goose: { flag: ['run', '--no-session', '-t'] },
  // pi --print --mode json <prompt> — Pi's bounded non-interactive entry point.
  // AGENT_MODEL is already the canonical provider/model token, so no separate
  // --provider input is needed (or allowed) and restart/headless stay identical.
  pi: { flag: ['--print', '--mode', 'json'] },
  // agy -p "<prompt>" — Antigravity's print mode ("Run a single prompt
  // non-interactively and print the response", `agy --help`). Verified against
  // agy 1.1.13: a print-mode run answers on stdout and exits 0, which is the
  // exit-code contract runHeadlessTask() relies on. NOTE this makes agy
  // headless-capable on a HOST only — agy's sign-in is an interactive Google
  // OAuth flow (browser URL + pasted code) with no API-key mode, and a fresh
  // container has nothing to inherit it from, which is why agy stays OUT of
  // K8S_HEADLESS_BACKENDS on the /contribute page and out of the contributor
  // image. The capability and the credential are separate questions.
  agy: { flag: '-p' },
  // opencode run "<prompt>" — opencode's one-shot headless invocation
  // (kubestellar/hive#4970). Unlike agy, opencode is the ONLY launch mode
  // this backend gets: there is no interactive-tmux wiring for it (see the
  // getCLIState()/classifyTmuxPane() backend lists below, which opencode
  // deliberately does not join), so it is only ever reached through
  // CONTRIBUTOR_MODE=headless. `opencode run` exits with a real status code
  // on completion, the exit-code contract runHeadlessTask() relies on.
  //
  // flagsAfterCommand: `run` owns --auto and --model; the root binary rejects
  // them ("Unrecognized flag: --auto in command opencode run", #19794).
  opencode: { flag: 'run', flagsAfterCommand: true },
  // Kilo is OpenCode-derived but uses distinct credentials and config.
  kilo: { flag: 'run', flagsAfterCommand: true },
  // muse exec "<prompt>" — Muse Code's documented non-interactive
  // sub-command ("Run one prompt non-interactively (headless)"). Verified
  // against Muse Code 1.0.3 (1.0.3-R2198.1): a completed run exits 0, a run
  // with no usable credential exits 1 ("missing meta credentials: run `muse
  // login` or set META_API_KEY..."), and a bad flag/value exits 2 — the
  // exit-code contract runHeadlessTask() relies on. muse DOES have an
  // interactive TUI, but hive has no interactive-tmux wiring for it (it
  // deliberately does not join the getCLIState()/classifyTmuxPane() backend
  // lists below), so headless is the only launch mode hive gives it.
  //
  // flagsAfterCommand: muse is a SUB-COMMAND-FIRST CLI. Its options are parsed
  // by `muse exec` itself, not by the `muse` root, so the usual
  // "<perm flags> <one-shot token> <prompt>" order silently breaks: `muse
  // --approval-mode never exec "<prompt>"` prints the root help, exits 0, and
  // never runs the task — a no-op that would look like a passing run. Verified
  // against 1.0.3: flags must follow `exec`.
  muse: { flag: 'exec', flagsAfterCommand: true, reviewCredentials: ['META_API_KEY'] },
  // openhands --headless -t "<prompt>" — the OpenHands CLI's documented
  // non-interactive entry point ("openhands --headless -t ..."; argparse
  // rejects --headless without -t/-f with exit 2, so a mis-built argv fails
  // loudly rather than opening the TUI). Headless mode forces always-approve,
  // and the perm flags from backends.conf add --override-with-envs so the
  // LLM_* environment is honoured. Headless is the ONLY launch mode hive
  // gives it: no interactive-tmux wiring (it stays out of the getCLIState()/
  // classifyTmuxPane() lists below), like opencode/kilo/muse. OpenHands has
  // no --model flag — the model is LLM_MODEL in the environment, which
  // headlessChildEnv() derives from AGENT_MODEL (see NO_MODEL_FLAG_BACKENDS).
  openhands: { flag: ['--headless', '-t'], reviewCredentials: ['LLM_API_KEY'] },
  // qwen: Qwen Code 0.30.0 treats a positional prompt as one-shot by
  // default ("Defaults to one-shot; use -i/--prompt-interactive for
  // interactive", qwen --help), so no one-shot token precedes the prompt:
  // the argv is perm flags, --model, then the prompt positional. Verified
  // against @qwen-code/qwen-code 0.30.0: an invalid --approval-mode value
  // exits 1 listing the accepted choices, and a run with no credential
  // selected fails before any task work. Headless-only: hive has no
  // interactive-tmux wiring for qwen, so it joins HEADLESS_ONLY_BACKENDS.
  qwen: { flag: [], reviewCredentials: ['OPENAI_API_KEY', 'DASHSCOPE_API_KEY', 'QWEN_API_KEY'] },
  // crush: Crush's documented one-shot sub-command (crush v1.0.0 run
  // --help). `run` owns -m/--model and -y/--yolo, so flagsAfterCommand
  // puts perm and model flags after it. Headless-only: hive has no
  // interactive-tmux wiring for crush, so it joins HEADLESS_ONLY_BACKENDS.
  crush: { flag: 'run', flagsAfterCommand: true, reviewCredentials: ['ANTHROPIC_API_KEY', 'OPENAI_API_KEY', 'GEMINI_API_KEY'] },
  // droid exec: Factory Droid's non-interactive sub-command ("Run
  // non-interactively (for scripts/automation)", droid exec --help).
  // --model and --auto exist only on exec, validated against @factory/cli
  // 1.33.0: an invalid --auto value exits 1 listing low, medium, high, and
  // a missing credential fails fast naming FACTORY_API_KEY. --auto and
  // --skip-permissions-unsafe are mutually exclusive; hive wires only
  // --auto high and never the skip flag. Headless-only: it joins
  // HEADLESS_ONLY_BACKENDS.
  droid: { flag: 'exec', flagsAfterCommand: true, reviewCredentials: ['FACTORY_API_KEY'] },
  // codewhale exec: Codewhale's non-interactive prompt ("Run a
  // non-interactive prompt"). exec --auto is the unattended flag
  // (automatic approvals and Full Access, no shell sandbox); an invalid
  // boolean value exits 2 (verified against codewhale 0.10.5). The valued
  // --permission-mode flag behaves the same way. flagsAfterCommand because
  // exec owns --model/--auto parsing. Headless-only.
  codewhale: { flag: 'exec', flagsAfterCommand: true, reviewCredentials: ['DEEPSEEK_API_KEY', 'OPENAI_API_KEY', 'ANTHROPIC_API_KEY'] },
  // kiro-cli chat: the one-shot shape is chat with INPUT positional. The
  // engine is pinned to v3 in the spec tokens because selection is
  // stateful (v2 when --no-interactive is present alone in some flows, v3
  // with --trust-all-tools); pinning keeps every run reproducible.
  // --trust-all-tools is the unattended flag (invalid boolean value exits
  // 2, verified against kiro-cli 3.10.2). Binary is kiro-cli, backend kiro.
  kiro: { flag: ['chat', '--no-interactive', '--agent-engine', 'v3'], flagsAfterCommand: true, reviewCredentials: ['KIRO_API_KEY'] },
  // grok -p: Grok Build's single-turn headless mode ("-p/--single:
  // single-turn, prints response to stdout, exits", bundled user guide).
  // --permission-mode bypassPermissions is the unattended flag and rejects
  // invalid values with exit 2 (verified against grok 1.0.112).
  // Headless-only: no interactive-tmux wiring for grok.
  grok: { flag: '-p', reviewCredentials: ['XAI_API_KEY'] },
  // hermes -z: Hermes Agent's one-shot mode ("send a single prompt and
  // print ONLY the final response text... Intended for scripts/pipes",
  // hermes --help). Approvals are auto-bypassed in -z by design; --yolo is
  // the explicit unattended flag and rejects an invalid value with exit 2
  // (verified against hermes-agent 0.19.0). The prompt is the value of -z,
  // which the generic argv builder appends last. Headless-only: hive has
  // no interactive-tmux wiring for hermes.
  hermes: { flag: '-z', reviewCredentials: ['OPENROUTER_API_KEY', 'OPENAI_API_KEY', 'ANTHROPIC_API_KEY', 'GEMINI_API_KEY', 'DEEPSEEK_API_KEY'] },
  // openclaw agent exec: OpenClaw's isolated headless turn ("Run one
  // isolated headless embedded agent turn", openclaw agent exec --help).
  // The unattended posture is the per-run --config-override overlay
  // carried by backend_perm_flag, not a flag hive appends here:
  // {"tools":{"exec":{"mode":"full"}}} requests full exec, the CLI
  // validates the overlay (an invalid mode exits 1 listing
  // deny|allowlist|ask|auto|full, verified against 2026.12.13), and it
  // never persists. It cannot be combined with --auth-env-only (the pair
  // exits 1), so a run uses ambient stored credentials; the host approvals
  // policy in ~/.openclaw/state/openclaw.sqlite intersects the requested
  // policy and can only narrow, never widen, the posture. flagsAfterCommand
  // because `agent exec` owns --model and the overlay, and the prompt is
  // the positional [message]. The generic headless spawn closes stdin,
  // which is the /dev/null shape the CLI needs. Headless-only: hive has
  // no interactive-tmux wiring for openclaw.
  openclaw: { flag: ['agent', 'exec'], flagsAfterCommand: true },
};
// headlessSupportsBackend reports whether the configured backend has a known
// one-shot invocation. Used to fail fast at startup and per task.
function headlessSupportsBackend() {
  return Object.prototype.hasOwnProperty.call(HEADLESS_BACKENDS, BACKEND);
}

// clankerReviewSupportsBackend reports whether this relay can run a ClankeR
// review (clanker_review_v1). The review child strips every credential-shaped
// variable and points GH_CONFIG_DIR at an empty directory, then restores only
// the backend's reviewCredentials. A backend that declares none (copilot's
// GitHub credential, an OAuth-only login, a Crux-isolated adapter) has no
// verified auth path inside that sandbox, so it would accept every offer and
// fail at model auth; it does not advertise review support.
function clankerReviewSupportsBackend() {
  return headlessSupportsBackend() && Array.isArray(HEADLESS_BACKENDS[BACKEND].reviewCredentials);
}

// buildHeadlessArgv turns a task prompt into the argv for a one-shot,
// non-interactive backend invocation: [binary, ...permFlags, ...modelFlag,
// ...oneShotFlags, prompt]. Returns null for an unsupported backend. Never
// shell-interpolates the prompt — it is passed as a distinct argv element to
// execFile, so apostrophes/quotes in the prompt (the exact #2203 wedge on the
// interactive path) cannot break anything here.
function buildHeadlessArgv(prompt) {
  const spec = HEADLESS_BACKENDS[BACKEND];
  if (!spec) return null;
  if (BACKEND === 'cline') {
    const args = ['cline-turn', '--model', MODEL];
    if (REASONING_EFFORT) args.push('--thinking', REASONING_EFFORT);
    return { bin: process.env.HIVE_CLINE_RUNNER || 'crux', args, input: prompt };
  }
  if (BACKEND === 'pi' && !PI_SELECTION.valid) throw new Error(PI_SELECTION.error);
  if (BACKEND === 'pi') checkMlxRuntime(MODEL, PI_ENV);
  const { cmd, perm } = resolveBackend();
  const permArgs = perm ? perm.split(/\s+/).filter(Boolean) : [];
  const modelArgs = MODEL && !NO_MODEL_FLAG_BACKENDS.includes(BACKEND) ? ['--model', MODEL] : [];
  const reasoningArgs = BACKEND === 'codex' && REASONING_EFFORT ? ['-c', `model_reasoning_effort="${REASONING_EFFORT}"`] : [];
  // Same --model/--effort pairing the interactive launch enforces, so headless
  // agy honors the configured model instead of silently falling back.
  const agyEffortArgs = BACKEND === 'agy' && modelArgs.length && agyTakesEffortFlag() ? ['--effort', agyEffort] : [];
  // spec.flag is a single token for most backends, or an array of leading
  // tokens for backends needing a sub-command plus a flag (goose). Normalize
  // to an array so both shapes spread the same way ahead of the prompt.
  const oneShotArgs = Array.isArray(spec.flag) ? spec.flag : [spec.flag];
  const museEffortArgs = BACKEND === 'muse' && requestedReasoningEffort()
    ? ['--reasoning-effort', requestedReasoningEffort()]
    : [];
  // Same claude-valid-only rule as the interactive launch (#8377).
  const claudeEffortArgs = BACKEND === 'claude' && requestedReasoningEffort()
    ? ['--effort', requestedReasoningEffort()]
    : [];
  const mlxArgs = BACKEND === 'pi' && PI_SELECTION.provider === 'mlx'
    ? ['--extension', path.join(__dirname, 'mlx-pi-extension.js')] : [];
  const flagArgs = [...permArgs, ...modelArgs, ...mlxArgs, ...reasoningArgs, ...agyEffortArgs, ...museEffortArgs, ...claudeEffortArgs];
  // Sub-command-first CLIs parse their options on the sub-command, not the
  // root binary, so the one-shot token has to lead (see flagsAfterCommand).
  const args = spec.flagsAfterCommand
    ? [...oneShotArgs, ...flagArgs, prompt]
    : [...flagArgs, ...oneShotArgs, prompt];
  return { bin: cmd, args };
}

// writeHeadlessStatus records the runner's coarse lifecycle state so a
// supervising process / K8s probe can read it. Best-effort: a failed write is
// logged-by-omission and never aborts the task.
function writeHeadlessStatus(state, extra) {
  const payload = Object.assign({
    mode: MODE_HEADLESS,
    backend: BACKEND,
    ...effectiveSelectionFields(),
    ...(BACKEND === 'pi' ? piReadiness(PI_SELECTION, !!detectCapabilities().agent_cli_version, piInvocationState, PI_ENV) : {}),
    state,
    updated_at: new Date().toISOString(),
  }, extra || {});
  try {
    fs.writeFileSync(HEADLESS_STATUS_FILE, JSON.stringify(payload, null, 2));
  } catch (_) { /* probe file is advisory; never fail a task on it */ }
  return payload;
}

// Reference to the in-flight headless child, so a revoke/shutdown can kill it.
let headlessChild = null;

// runHeadlessTask drives a single task to completion WITHOUT tmux: it spawns the
// one-shot CLI, captures (bounded) output, and on exit reports task_complete
// (exit 0) or task_failed (non-zero / spawn error / timeout) over the existing
// WebSocket channel — then announces `ready` for the next task. This is the
// headless analogue of the interactive progressTick() completion path.
function createBoundedOutputCapture(maxBytes) {
  let buffer = Buffer.alloc(0);
  let truncated = false;
  return {
    append(chunk) {
      if (!chunk || maxBytes <= 0) return;
      const next = Buffer.concat([buffer, Buffer.isBuffer(chunk) ? chunk : Buffer.from(String(chunk))]);
      if (next.length > maxBytes) {
        truncated = true;
        buffer = next.subarray(next.length - maxBytes);
      } else {
        buffer = next;
      }
    },
    text() { return buffer.toString('utf8'); },
    truncated() { return truncated; },
  };
}

// headlessProgressFrame is the task_progress a headless run sends — once when
// the child starts, and then on every progress tick while it is alive (#7778).
// Nothing is scraped: a live child IS the progress signal in this mode, exactly
// as the hub's lease model needs ("still reporting" means "still alive").
function headlessProgressFrame(task) {
  refreshDetectedModel();
  return { type: 'task_progress', seq: nextSeq(), task_id: task.task_id, task_gen: task.task_gen, kind: task.kind, repo: task.repo, number: task.number, title: task.title, status: 'working', ...effectiveSelectionFields(), ...modelSourceFields() };
}

function taskDisplay(task) {
  if (!task) return 'unknown';
  if (task.key) return task.key;
  if (task.external_id) return `${task.repo || 'work'}!${task.external_id}`;
  if (task.repo && Number(task.number) > 0) return `${task.repo}#${task.number}`;
  if (task.url || task.title) return [task.url, task.title].filter(Boolean).join(' — ');
  return task.task_id || 'unknown';
}

// headlessProgressTick is the headless analogue of progressTick(), armed on the
// same progressInterval handle and on the same PROGRESS_REPORT_INTERVAL_MS
// cadence so the hub's 30-minute progress lease is renewed for a headless task
// the way it is for an interactive one (hivecommons/hive#7778). Every task-exit
// path already clears progressInterval, so a tick can only run while the relay
// believes the task is live; the guards below make it a no-op if the child has
// gone or the assignment has changed hands, so a stale timer can never renew a
// lease for work that is not happening.
function headlessProgressTick(task) {
  if (!currentTask || currentTask.task_id !== task.task_id || currentTask.task_gen !== task.task_gen) return;
  if (!headlessChild || headlessChild.killed) return;
  // hivecommons/hive#24535: a paused task's child is frozen; the hub holds its
  // lease on task_paused, as progressTick() leaves it for an interactive one.
  if (pausedTaskIsCurrent()) return;
  send(headlessProgressFrame(task));
}

// resolveTaskPrompt is the one place a task's prompt text is produced for the
// agent, on both dispatch paths (hivecommons/hive#7908).
//
// The hub names the checkout as `$HIVE_WORKSPACE_DIR/<owner>/<repo>` because
// it cannot know the path — it differs per contributor (contributor-agent.sh
// defaults it to ~/workspace; local mode differs again). Inside the shell
// commands the prompt quotes that is fine. But the agent reads it as THE PATH
// of the repo and hands the same string to its CLI's non-shell file tools,
// which do not expand shell variables: omp began 3 of 5 sessions in one night
// with `Path not found: $HIVE_WORKSPACE_DIR/...`, and the advisor spent a
// concern explaining it. Every task is a fresh CLI session, so the agent
// cannot learn it once. The relay is the process that types the prompt and
// the one that knows the answer (TASK_WORKSPACE_DIR), so it substitutes the
// literal path before the agent ever sees the variable. The quoted shell
// commands work identically with a literal path.
const WORKSPACE_DIR_VARIABLE = /\$\{?HIVE_WORKSPACE_DIR\}?/g;
function resolveTaskPrompt(task) {
  const prompt = task.prompt || `Work on ${task.kind} ${taskDisplay(task)}: ${task.title || ''}`;
  const resolved = prompt.replace(WORKSPACE_DIR_VARIABLE, activeWorkspaceDir);
  if (task.forge === 'forgejo') {
    const withCache = resolved.replace(/\$\{HIVE_FORGEJO_TOKEN_CACHE\}/g, shellQuote(FORGEJO_TOKEN_CACHE));
    const branch = forgejoTaskBranch(task);
    return branch ? `${withCache}\n\nName your branch exactly ${branch} and open the pull request from it; a PR from any other branch is not credited to this task.` : withCache;
  }
  if (task.kind !== FIX_PR_KIND) return resolved;
  const withPush = lentFixPR(task) ? resolved.replace(/\$HIVE_FIX_PUSH\b/g, () =>
    `HIVE_FIX_PUSH_DIR=${shellQuote(FIX_PUSH_DIR)} HIVE_FIX_PUSH_TASK=${shellQuote(task.task_id)} ${shellQuote(process.execPath)} ${shellQuote(path.join(__dirname, 'lib', 'fix-push.js'))}`) : resolved;
  return `${withPush}\n\n${FIX_PR_SIGNOFF_REQUIREMENT}`;
}

// installRepoToolchain runs bin/repo-toolchain.sh against the task's checkout
// — when one already exists under $HIVE_WORKSPACE_DIR — and calls `then` once
// it has finished, so a repository's declared `.hive/tools` pip requirements
// are in the container BEFORE the prompt is typed (hivecommons/hive#7925).
// The first task on a repo has no checkout yet (the agent clones it), so that
// task runs without the extras and every later one gets them; the script
// itself never fails a task, and neither does anything here: a missing
// script, a spawn error or the time box all fall through to `then`.
const REPO_TOOLCHAIN_SCRIPT = path.join(__dirname, 'repo-toolchain.sh');
const REPO_TOOLCHAIN_MANIFEST = path.join('.hive', 'tools');
const REPO_TOOLCHAIN_TIMEOUT_MS = Number(process.env.HIVE_REPO_TOOLCHAIN_TIMEOUT_MS || 180000);

function installRepoToolchain(task, then) {
  const dir = taskCheckoutDir(task && task.repo);
  if (!dir || !fs.existsSync(path.join(dir, REPO_TOOLCHAIN_MANIFEST))) { then(); return; }
  let done = false;
  const finish = () => { if (done) return; done = true; then(); };
  console.log(`Installing ${task.repo}'s declared toolchain (${REPO_TOOLCHAIN_MANIFEST}) into the container before the task prompt (#7925)`);
  let child;
  try {
    child = spawn('bash', [REPO_TOOLCHAIN_SCRIPT, dir], { stdio: ['ignore', 'pipe', 'pipe'], env: agentChildEnv() });
  } catch (e) {
    console.error(`repo-toolchain could not start: ${e.message} — continuing without the declared tools`);
    finish();
    return;
  }
  let output = '';
  child.stdout.on('data', (d) => { output += d.toString(); });
  child.stderr.on('data', (d) => { output += d.toString(); });
  const timer = setTimeout(() => {
    console.error(`repo-toolchain did not finish within ${REPO_TOOLCHAIN_TIMEOUT_MS} ms — continuing without the declared tools`);
    try { child.kill(BACKEND === 'cline' ? 'SIGTERM' : 'SIGKILL'); } catch (_) { /* already gone */ }
    finish();
  }, REPO_TOOLCHAIN_TIMEOUT_MS);
  child.on('error', (e) => {
    clearTimeout(timer);
    console.error(`repo-toolchain failed to run: ${e.message} — continuing without the declared tools`);
    finish();
  });
  child.on('close', (code) => {
    clearTimeout(timer);
    for (const line of output.split('\n')) if (line.trim()) console.log(`  ${line.trimEnd()}`);
    if (code !== 0) console.error(`repo-toolchain exited ${code} — continuing without the declared tools`);
    finish();
  });
}

// ── fix-pr interrupt implementation (hivecommons/hive#12436) ─────────────────

function relaySupportsParallelFixes() {
  return FIX_PR_MAX_PARALLEL > 0 && headlessSupportsBackend();
}

function fixPRLabel(task) {
  const prs = Array.isArray(task && task.fix_prs) ? task.fix_prs : [];
  if (!prs.length) return `${sanitizeHubText(task && task.repo)}#${task && task.number}`;
  return prs.map(p => `${sanitizeHubText(p.repo)}#${p.number}`).join(', ');
}

// fixPRKeys names the canonical PRs a fix task works on (owner/repo#N), so two
// task IDs for the same PR are recognised as one unit of work.
function fixPRKeys(task) {
  if (!task || task.kind !== FIX_PR_KIND) return [];
  const prs = Array.isArray(task.fix_prs) && task.fix_prs.length ? task.fix_prs : [{ repo: task.repo, number: task.number }];
  return prs
    .filter(p => p && p.repo && p.number)
    .map(p => `${String(p.repo).toLowerCase()}#${p.number}`);
}

function fixPRsOverlap(a, b) {
  const keys = new Set(fixPRKeys(a));
  return keys.size > 0 && fixPRKeys(b).some(k => keys.has(k));
}

// activeFixWorkerFor returns the running fix (parallel child or primary task)
// that already works on one of msg's PRs, or null.
function activeFixWorkerFor(msg) {
  for (const entry of parallelFixes.values()) {
    if (fixPRsOverlap(entry.task, msg)) return entry.task;
  }
  if (currentTask && fixPRsOverlap(currentTask, msg)) return currentTask;
  return null;
}

const RED_CHECK_STATE = /^(FAILURE|ERROR|TIMED_OUT|CANCELLED|ACTION_REQUIRED|STARTUP_FAILURE|STALE)$/;

function queuedFixSkipReason(pr, readPR) {
  const ciOnly = !pr.review_asks?.length && (pr.failing_checks?.length ||
    /^(?:(?:optional-|required-)?check-failing(?::|$)|(?:check|status)-(?:failure|error|timed_out|cancelled|action_required|startup_failure|stale)$)/.test(pr.reason || ''));
  if (!pr.head_sha && !ciOnly) return '';
  const meta = readPR('view', ciOnly ? 'state,headRefOid,statusCheckRollup' : 'state,headRefOid');
  if (meta.state === 'MERGED' || meta.state === 'CLOSED') return 'fix_pr_closed';
  if (!meta.headRefOid || meta.state !== 'OPEN') return 'fix_pr_state_unverified';
  if (pr.head_sha && meta.headRefOid.toLowerCase() !== pr.head_sha.toLowerCase()) return 'fix_pr_head_moved';
  if (!ciOnly) return '';

  const checks = meta.statusCheckRollup;
  if (!Array.isArray(checks)) return 'fix_pr_state_unverified';
  if (checks.some(c => RED_CHECK_STATE.test(c.conclusion || c.state))) return '';
  if (checks.length < 100) return 'fix_pr_no_failing_checks';

  // `pr view` only requests 100 contexts; `pr checks` paginates. Its result
  // is a separate read, so confirm a red result still belongs to this head.
  const all = readPR('checks', 'bucket');
  if (!all.some(c => c.bucket === 'fail' || c.bucket === 'cancel')) return 'fix_pr_no_failing_checks';
  return readPR('view', 'headRefOid').headRefOid === meta.headRefOid ? '' : 'fix_pr_head_moved';
}

// A queued assignment (including its prompt) is one unit. Return it to its
// issuing hub rather than run any of its PRs on obsolete instructions.
function declineObsoleteFix(task, hub) {
  if (refuseOutOfScopeAssignment(hub, task)) return true;
  if (task.forge && task.forge !== 'github') return false;
  const targets = Array.isArray(task.fix_prs) && task.fix_prs.length ? task.fix_prs : [task];
  const deadline = Date.now() + 5000; // Bound the whole batch, not each gh call.
  for (const pr of targets) {
    const host = process.env.GH_HOST || 'github.com';
    const repoID = canonicalRepositoryID(`github/${task.host || host}/${pr.repo}`);
    if (hub.repoScope != null && !hub.repoScope.includes(repoID)) {
      sendTo(hub, { type: 'task_declined', seq: nextSeq(), task_id: task.task_id, task_gen: task.task_gen, reason: 'out_of_contributor_scope' });
      return true;
    }
    let reason;
    try {
      if (!repoID || (task.host && task.host !== host) || !/^[1-9]\d*$/.test(String(pr.number))) throw new Error();
      reason = queuedFixSkipReason(pr, (cmd, fields) => {
        const timeout = deadline - Date.now();
        if (timeout <= 0) throw new Error();
        return JSON.parse(execFileSync('gh', ['pr', cmd, String(pr.number), '--repo', pr.repo, '--json', fields], {
          encoding: 'utf8', timeout, stdio: ['ignore', 'pipe', 'pipe'],
          env: task.github_token ? { ...process.env, GH_TOKEN: task.github_token } : process.env,
        }));
      });
    } catch (_) {
      reason = 'fix_pr_state_unverified';
    }
    if (reason) {
      console.log(`Skipping queued fix-pr ${sanitizeHubText(pr.repo)}#${pr.number}: ${reason}`);
      sendTo(hub, { type: 'task_declined', seq: nextSeq(), task_id: task.task_id, task_gen: task.task_gen, repo: pr.repo, number: pr.number, reason });
      return true;
    }
  }
  return false;
}

// releaseHeldFixes dispatches held fixes whose PR no longer has an active
// worker. With a primary running each goes through the interrupt path again;
// otherwise it is deferred so it runs before the next `ready`.
function releaseHeldFixes(hub) {
  let deferredAny = false;
  for (const held of heldFixes.slice()) {
    if (activeFixWorkerFor(held.task)) continue;
    if (deferredFixes.some(d => fixPRsOverlap(d.task, held.task))) continue;
    if (preemptingFix && fixPRsOverlap(preemptingFix, held.task)) continue;
    heldFixes.splice(heldFixes.indexOf(held), 1);
    if (currentTask) {
      if (declineObsoleteFix(held.task, held.hub)) continue;
      handleFixPRInterrupt(held.task, held.hub);
    } else {
      deferredFixes.push(held);
      deferredAny = true;
    }
  }
  return deferredAny;
}

// fixPRIdentity is the PR set a fix-pr task works on, order-independent, so
// a replayed assignment can be told apart from a different PR that arrived
// under a reused task ID.
function fixPRIdentity(task) {
  const prs = Array.isArray(task && task.fix_prs) && task.fix_prs.length
    ? task.fix_prs : [{ repo: task && task.repo, number: task && task.number }];
  return prs.map(p => `${String((p && p.repo) || '').toLowerCase()}#${Number(p && p.number) || 0}`).sort().join(',');
}

// fixPRHeldTask returns the fix-pr task this relay already holds under
// taskId (parallel child, deferred, held behind a same-PR worker, or
// preempting the pane), or null.
function fixPRHeldTask(taskId) {
  const parallel = parallelFixes.get(taskId);
  if (parallel) return parallel.task;
  const deferred = deferredFixes.find(d => d.task.task_id === taskId);
  if (deferred) return deferred.task;
  const heldBehind = heldFixes.find(h => h.task.task_id === taskId);
  if (heldBehind) return heldBehind.task;
  if (preemptingFix && preemptingFix.task_id === taskId) return preemptingFix;
  return null;
}

function lentFixPR(task) {
  const prs = task?.fix_prs;
  return task?.kind === FIX_PR_KIND && Array.isArray(prs) && prs.length === 1 &&
    prs[0]?.lent_push === true ? prs[0] : null;
}

function fixPushAssignment(taskID) {
  if (currentTask?.task_id === taskID) return { task: currentTask, hub: currentTaskHub() };
  const waiting = parallelFixes.get(taskID)
    || deferredFixes.find(entry => entry.task.task_id === taskID)
    || heldFixes.find(entry => entry.task.task_id === taskID);
  if (waiting) return waiting;
  if (preemptingFix?.task_id === taskID) return { task: preemptingFix, hub: preemptingFix._hub };
  return null;
}

function receiveFixPushCredential(hub, msg) {
  if (shuttingDown || !RELAY_CAPABILITIES.includes('fix_lent_push_v1') ||
      typeof msg.task_id !== 'string' || !msg.task_id) return;
  const assignment = fixPushAssignment(msg.task_id);
  const pr = lentFixPR(assignment?.task);
  if (!pr || assignment.hub !== hub || msg.task_gen !== assignment.task.task_gen ||
      typeof msg.repo !== 'string' || typeof pr.repo !== 'string' ||
      msg.repo.toLowerCase() !== pr.repo.toLowerCase() || msg.number !== pr.number) {
    console.log('Ignoring lent push credential for an unowned or mismatched task');
    return;
  }
  const old = fixPushOwners.get(msg.task_id);
  if (old && old.hub !== hub) return;
  try {
    if (fixPush.writeRecord(FIX_PUSH_DIR, {
      task_id: msg.task_id, task_gen: msg.task_gen, host: assignment.task.host,
      repo: pr.repo, number: pr.number,
      head_repo: pr.head_repo, head_ref: pr.head_ref, head_sha: pr.head_sha,
      token: msg.github_token, expires_at: msg.token_expires_at,
    })) {
      fixPushOwners.set(msg.task_id, assignment);
      noteAuditTokenEvent(auditFactsForTask(assignment.task), old ? 'token_renewed' : 'token_received');
    } else {
      console.warn('Ignoring invalid lent push credential');
    }
  } catch (_) {
    console.warn('Could not store lent push credential');
  }
}

function dropFixPush(taskID) {
  try {
    fixPush.deleteRecord(FIX_PUSH_DIR, taskID);
    fixPushOwners.delete(taskID);
  } catch (_) {
    console.warn('Could not remove lent push credential');
  }
}

function sweepFixPushCredentials() {
  try { fixPush.deleteLeftovers(FIX_PUSH_DIR); }
  catch (_) { console.warn('Could not sweep lent push credentials'); }
}

function fixPRWorkspaceDir(task) {
  const safe = String(task.task_id || Date.now()).replace(/[^A-Za-z0-9_.-]/g, '_').slice(0, 64);
  return path.join(TASK_WORKSPACE_DIR, `.hive-fix-${safe}`);
}

function escapeRegExp(s) {
  return String(s).replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
}

// fixPRRunningWhere says where this relay is already running fix-pr task
// taskId, or null. One fix-pr task runs in exactly one place: a second
// task_assign with the same task_id (a hub that delivered it twice) must not
// start it again as the primary task or in a parallel session.
function fixPRRunningWhere(taskId) {
  if (!taskId) return null;
  if (currentTask && currentTask.task_id === taskId) return 'as the primary task';
  if (parallelFixes.has(taskId)) return 'in a parallel fix session';
  if (preemptingFix && preemptingFix.task_id === taskId) return 'as the fix preempting the primary task';
  if (deferredFixes.some(d => d.task.task_id === taskId)) return 'deferred until the current task ends';
  return null;
}

// handleFixPRInterrupt decides spawn / preempt / defer for a fix-pr task that
// arrived while currentTask is running.
function handleFixPRInterrupt(msg, hub) {
  // Identity check FIRST (#22175): a hub restart can reuse a task ID for a
  // different PR. That must be rejected (so the hub requeues it), while a
  // true reconnect replay of the same logical dispatch is ignored. Only after
  // that do we fall back to the location-only duplicate check, which also
  // covers a duplicate of the primary task.
  const held = fixPRHeldTask(msg.task_id);
  if (held) {
    if (fixPRIdentity(held) === fixPRIdentity(msg)) {
      // A reconnect replay of the same logical dispatch: already running.
      const where = fixPRRunningWhere(msg.task_id);
      console.log(`Ignoring duplicate fix-pr ${sanitizeHubText(msg.task_id)} — already running it ${where || 'already'}`);
      return;
    }
    // hivecommons/hive#22175: a hub restart reused this task ID for a
    // different PR. Booking it as running would silently drop the new PR
    // while the hub shows it in progress; reject it so the hub requeues it,
    // and keep the surviving fix running under its own identity.
    const reason = `task ID ${sanitizeHubText(msg.task_id)} already names a running fix for ${fixPRLabel(held)}; refusing to treat ${fixPRLabel(msg)} as a duplicate`;
    console.warn(`Rejecting fix-pr ${fixPRLabel(msg)}: ${reason}`);
    sendTo(hub, { type: 'task_failed', seq: nextSeq(), task_id: msg.task_id, task_gen: msg.task_gen, reason, failure_kind: 'environment' });
    return;
  }
  const where = fixPRRunningWhere(msg.task_id);
  if (where) {
    console.log(`Ignoring duplicate fix-pr ${sanitizeHubText(msg.task_id)} — already running it ${where}`);
    return;
  }
  // One fix worker per PR (hivecommons/hive#22146): a fresh task ID for a PR
  // that is already being fixed waits for that worker instead of starting a
  // second one or preempting the primary.
  const active = activeFixWorkerFor(msg);
  if (active) {
    heldFixes.push({ task: msg, hub });
    sendTo(hub, { type: 'task_accepted', seq: nextSeq(), task_id: msg.task_id, task_gen: msg.task_gen });
    console.log(`fix-pr ${fixPRLabel(msg)}: held until the active fix for the same PR (${sanitizeHubText(active.task_id)}) exits`);
    return;
  }
  if ((preemptingFix && fixPRsOverlap(preemptingFix, msg)) || deferredFixes.some(d => fixPRsOverlap(d.task, msg))) {
    deferredFixes.push({ task: msg, hub });
    sendTo(hub, { type: 'task_accepted', seq: nextSeq(), task_id: msg.task_id, task_gen: msg.task_gen });
    console.log(`fix-pr ${fixPRLabel(msg)}: queued behind the fix already accepted for the same PR`);
    return;
  }
  noteTaskAttemptStart(hub, msg);
  if (msg.github_token) {
    // The fix works the same repos the primary task was authorized for; a
    // fresh task-scoped credential supersedes the primary's for both.
    injectGhToken(msg.github_token);
    tokenExpiresAt = msg.token_expires_at ? new Date(msg.token_expires_at).getTime() : null;
    tokenRefreshFailedAt = null;
  }
  recordAuthorizedRepo(msg.repo);
  const wantSpawn = msg.mode !== 'preempt';
  if (wantSpawn && relaySupportsParallelFixes() && parallelFixes.size < FIX_PR_MAX_PARALLEL) {
    spawnParallelFix(msg, hub);
    return;
  }
  if (CONTRIBUTOR_MODE === MODE_HEADLESS) {
    // One-shot child in flight: nothing to interrupt. Run it next.
    deferredFixes.push({ task: msg, hub });
    sendTo(hub, { type: 'task_accepted', seq: nextSeq(), task_id: msg.task_id, task_gen: msg.task_gen });
    console.log(`fix-pr ${fixPRLabel(msg)} deferred until the current headless task exits (${deferredFixes.length} queued)`);
    return;
  }
  if (preemptingFix) {
    deferredFixes.push({ task: msg, hub });
    sendTo(hub, { type: 'task_accepted', seq: nextSeq(), task_id: msg.task_id, task_gen: msg.task_gen });
    console.log(`fix-pr ${fixPRLabel(msg)} queued behind the fix already preempting the primary task`);
    return;
  }
  preemptInteractiveSession(msg, hub);
}

// spawnParallelFix runs the fix as a one-shot headless child beside the
// interactive/headless primary. Its exit is the fix's verdict.
function spawnParallelFix(msg, hub) {
  let built;
  try {
    built = buildHeadlessArgv(resolveTaskPrompt(msg));
  } catch (e) {
    sendTo(hub, { type: 'task_failed', seq: nextSeq(), task_id: msg.task_id, task_gen: msg.task_gen, reason: e.message, failure_kind: 'environment', failure_reason: 'container_or_toolchain' });
    return;
  }
  const dir = fixPRWorkspaceDir(msg);
  try { fs.mkdirSync(dir, { recursive: true }); } catch (_) { /* cwd falls back below */ }
  sendTo(hub, { type: 'task_accepted', seq: nextSeq(), task_id: msg.task_id, task_gen: msg.task_gen });
  const { bin, args } = built;
  console.log(`fix-pr ${fixPRLabel(msg)}: spawning a parallel fix session (${parallelFixes.size + 1}/${FIX_PR_MAX_PARALLEL}); the primary task keeps running`);
  const output = createBoundedOutputCapture(HEADLESS_MAX_OUTPUT_BYTES);
  const entry = { task: msg, hub, child: null, mode: 'spawn', startedAt: Date.now() };
  parallelFixes.set(msg.task_id, entry);
  let settled = false;
  let timeout = null;
  const finish = (ok, reason, failOpts) => {
    if (settled) return;
    settled = true;
    if (timeout) timeout.clear();
    parallelFixes.delete(msg.task_id);
    pausedTasks.delete(msg.task_id);
    if (entry.released) return;
    const outTail = output.text().split('\n').slice(-TMUX_TAIL_LINES);
    if (ok) {
      sendTo(hub, { type: 'task_complete', seq: nextSeq(), task_id: msg.task_id, task_gen: msg.task_gen, result: 'completed', summary: `fix-pr ${fixPRLabel(msg)}: parallel fix session exited 0`, tmux_output: outTail });
    } else {
      // #22321: classify the failure from the exit condition the caller knows
      // (timeout, spawn) or, for a non-zero exit, from the session's own
      // output tail — a plain agent failure stays unclassified, exactly as
      // the primary task path.
      const attribution = failOpts
        ? classifyFailureAttribution(failOpts.kind, failOpts.failureReason, outTail)
        : classifyFailureAttribution(undefined, undefined, outTail);
      sendTo(hub, { type: 'task_failed', seq: nextSeq(), task_id: msg.task_id, task_gen: msg.task_gen, reason, failure_kind: attribution.kind, failure_reason: attribution.failureReason, tmux_output: outTail });
    }
    console.log(`fix-pr ${fixPRLabel(msg)}: parallel fix session ${ok ? 'completed' : 'failed: ' + reason}`);
    if (releaseHeldFixes(hub)) requestWork(hub, 'held_fix_released');
  };
  // pausable, so a per-task pause leaves the frozen session's budget alone (#24846 H13).
  timeout = pausableTimer(() => {
    if (entry.child && !entry.child.killed) entry.child.kill(BACKEND === 'cline' ? 'SIGTERM' : 'SIGKILL');
    finish(false, `fix session exceeded ${formatDuration(FIX_PR_CHILD_TIMEOUT_MS)}`, { kind: 'environment', failureReason: 'idle_timeout' });
  }, FIX_PR_CHILD_TIMEOUT_MS);
  entry.timer = timeout;
  let child;
  try {
    child = spawn(bin, args, { stdio: ['pipe', 'pipe', 'pipe'], cwd: fs.existsSync(dir) ? dir : TASK_WORKSPACE_DIR, env: headlessChildEnv(msg) });
  } catch (e) {
    finish(false, `spawn failed: ${e.message}`, { kind: 'environment', failureReason: 'container_or_toolchain' });
    return;
  }
  entry.child = child;
  if (child.stdout) child.stdout.on('data', chunk => output.append(chunk));
  if (child.stderr) child.stderr.on('data', chunk => output.append(chunk));
  child.on('error', err => finish(false, `spawn error: ${err.message}`, { kind: 'environment', failureReason: 'container_or_toolchain' }));
  if (child.stdin) {
    child.stdin.on('error', err => finish(false, `stdin error: ${err.code || 'write failed'}`));
    child.stdin.end(built.input);
  }
  child.on('close', (code, signal) => {
    if (code === 0) finish(true);
    else finish(false, `fix session exited ${code === null ? `on ${signal}` : code}`);
  });
}

// preemptedTaskLabel names the primary task in the park/resume prompts. A
// local PR review cycle (isLocalOnlyTask) carries `number: 0` and a
// bookkeeping repo that is not its scope; formatting it as `repo#0` sends the
// agent looking for an issue that does not exist (#23063).
function preemptedTaskLabel(task) {
  if (!task) return 'your current task';
  if (isLocalOnlyTask(task)) return 'the PR review cycle you were running';
  return `${sanitizeHubText(task.repo)}#${task.number}`;
}

// preemptInteractiveSession tells the primary agent, in its own pane, to park
// its work and fix the PR first. The primary lease is untouched; completion
// of the fix is read back from the pane markers.
function preemptInteractiveSession(msg, hub) {
  if (!writeTaskFooter(msg)) {
    sendTo(hub, { type: 'task_failed', seq: nextSeq(), task_id: msg.task_id, task_gen: msg.task_gen, reason: 'Cannot update contributor footer setting', failure_kind: 'environment', failure_reason: 'container_or_toolchain' });
    if (currentTask) failCurrentTask('Cannot restore contributor footer setting', { kind: 'environment', failureReason: 'container_or_toolchain' });
    return;
  }
  preemptingFix = msg;
  Object.defineProperty(preemptingFix, '_hub', { value: hub, enumerable: false, writable: true, configurable: true });
  sendTo(hub, { type: 'task_accepted', seq: nextSeq(), task_id: msg.task_id, task_gen: msg.task_gen });
  const parked = preemptedTaskLabel(currentTask);
  const parkNote = isLocalOnlyTask(currentTask)
    ? 'commit or stash any work in progress on the branch you are on (it is a local review with no issue number or hub claim; do not abandon it)'
    : 'commit or stash your work in progress on its branch (its claim stays alive; do not close or abandon it)';
  const prompt = [
    `INTERRUPT (hive fix-pr, preempt mode): one of your earlier PRs needs fixing before you continue.`,
    `1. Park ${parked}: ${parkNote}.`,
    `2. ${resolveTaskPrompt(msg).trim()}`,
    `3. When the fix is pushed, print exactly this line on its own: ${FIX_PR_DONE_MARKER} ${msg.task_id}`,
    `   If you cannot fix it, print exactly: ${FIX_PR_FAILED_MARKER} ${msg.task_id} <short reason>`,
    `4. Wait for the relay to tell you to resume ${parked}; do not resume immediately after printing the marker.`,
  ].join('\n');
  console.log(`fix-pr ${fixPRLabel(msg)}: preempting the primary task (no parallel capacity)`);
  // #22997: the primary's own prompt may still be queued for a CLI that is
  // coming up; the interrupt is about to take that single slot. Keep it so the
  // primary is handed its instructions, not just told to resume, once the
  // interrupt settles.
  if (currentTask && pendingTask !== null && pendingTaskId === currentTask.task_id) {
    displacedPrimaryPrompt = { text: pendingTask, taskId: pendingTaskId };
    console.log(`fix-pr ${fixPRLabel(msg)}: the primary prompt for ${currentTask.task_id} has not reached the agent yet; it is delivered after the interrupt`);
  }
  tmuxSendKeys(prompt);
}

// scanPaneForFixMarkers settles the preempting fix when the agent prints its
// done/failed marker, and dispatches the next queued fix if any.
function scanPaneForFixMarkers(lines) {
  if (!preemptingFix || !Array.isArray(lines)) return;
  const id = escapeRegExp(preemptingFix.task_id);
  const done = new RegExp(`${FIX_PR_DONE_MARKER}\\s+${id}(\\s|$)`);
  const failed = new RegExp(`${FIX_PR_FAILED_MARKER}\\s+${id}\\s*(.*)$`);
  for (let i = lines.length - 1; i >= 0; i--) {
    const line = String(lines[i] || '');
    // Skip the echoed instruction: it names the marker followed by the id too.
    if (/print exactly/.test(line)) continue;
    let m;
    if ((m = failed.exec(line))) {
      settlePreemptingFix(false, (m[1] || 'agent reported failure').trim().slice(0, 300));
      return;
    }
    if (done.test(line)) {
      settlePreemptingFix(true);
      return;
    }
  }
}

// scanPaneForReworkMarkers settles rework fan-out subagents when the agent
// prints their done/failed markers.
function scanPaneForReworkMarkers(lines) {
  if (!REWORK_FANOUT_ENABLED || activeReworkSubagents.size === 0 || !Array.isArray(lines)) return;
  for (let i = lines.length - 1; i >= 0; i--) {
    const line = String(lines[i] || '');
    // Skip the echoed instruction.
    if (/print exactly/.test(line)) continue;
    // HIVE_REWORK_DONE <task_id> <one-line-result>
    const doneMatch = line.match(new RegExp(`^${REWORK_DONE_MARKER}\\s+(\\S+)\\s+(.+)$`));
    if (doneMatch) {
      const taskId = doneMatch[1];
      const result = doneMatch[2].trim().slice(0, 300);
      settleReworkSubagent(taskId, true, result);
      continue;
    }
    // HIVE_REWORK_FAILED <task_id> <short-reason>
    const failedMatch = line.match(new RegExp(`^${REWORK_FAILED_MARKER}\\s+(\\S+)\\s+(.*)$`));
    if (failedMatch) {
      const taskId = failedMatch[1];
      const reason = (failedMatch[2] || 'agent reported failure').trim().slice(0, 300);
      settleReworkSubagent(taskId, false, reason);
      continue;
    }
  }
}

function settleReworkSubagent(taskId, ok, resultOrReason) {
  const entry = activeReworkSubagents.get(taskId);
  if (!entry) return;
  const { task, hub, worktree, branch, startedAt } = entry;
  activeReworkSubagents.delete(taskId);
  const durationMs = Date.now() - startedAt;
  const durationStr = durationMs < 60000 ? `${Math.round(durationMs / 1000)}s` : `${Math.round(durationMs / 60000)}m`;
  if (ok) {
    console.log(`Rework fan-out: subagent for ${fixPRLabel(task)} (${taskId}) completed in ${durationStr}: ${resultOrReason}`);
    sendTo(hub, { type: 'task_complete', seq: nextSeq(), task_id: task.task_id, task_gen: task.task_gen, result: 'completed', summary: `fix-pr ${fixPRLabel(task)}: rework subagent completed — ${resultOrReason}` });
  } else {
    console.log(`Rework fan-out: subagent for ${fixPRLabel(task)} (${taskId}) failed after ${durationStr}: ${resultOrReason}`);
    sendTo(hub, { type: 'task_failed', seq: nextSeq(), task_id: task.task_id, task_gen: task.task_gen, reason: resultOrReason, failure_kind: 'task' });
  }
  // Report hub-side status for lease requeue if subagent dies
  if (!ok) {
    console.warn(`Rework fan-out: subagent ${taskId} failed — hub can requeue if needed (no lease mechanism today)`);
  }
  // If all subagents done, the next requestWork will proceed normally
  if (activeReworkSubagents.size === 0 && deferredFixes.length === 0) {
    console.log('Rework fan-out: all subagents settled');
  }
}

function settlePreemptingFix(ok, reason, revoked = false) {
  const fix = preemptingFix;
  if (!fix) return;
  preemptingFix = null;
  if (currentTask && !writeTaskFooter(currentTask)) {
    failCurrentTask('Cannot restore contributor footer setting', { kind: 'environment', failureReason: 'container_or_toolchain' });
  } else if (!currentTask) {
    clearTaskFooter();
  }
  const hub = fix._hub || currentTaskHub() || hubs[activeHubIndex];
  if (revoked) {
    console.log(`fix-pr ${fixPRLabel(fix)}: preempting fix revoked`);
  } else if (ok) {
    sendTo(hub, { type: 'task_complete', seq: nextSeq(), task_id: fix.task_id, task_gen: fix.task_gen, result: 'completed', summary: `fix-pr ${fixPRLabel(fix)}: agent reported the fix pushed (preempt mode)` });
  } else {
    // The agent ran, was told to fix the PR, and reported it could not: work
    // attempted and failed on its merits (#22321).
    sendTo(hub, { type: 'task_failed', seq: nextSeq(), task_id: fix.task_id, task_gen: fix.task_gen, reason, failure_kind: 'task' });
  }
  if (!revoked) console.log(`fix-pr ${fixPRLabel(fix)}: preempting fix ${ok ? 'completed' : 'failed: ' + reason}`);
  if (deferredFixes.length && currentTask && CONTRIBUTOR_MODE !== MODE_HEADLESS) {
    while (deferredFixes.length) {
      const next = deferredFixes.shift();
      if (declineObsoleteFix(next.task, next.hub)) continue;
      preemptInteractiveSession(next.task, next.hub);
      break;
    }
  }
  releaseHeldFixes(hub);
  if (currentTask && !preemptingFix) {
    const displaced = displacedPrimaryPrompt;
    displacedPrimaryPrompt = null;
    if (displaced && displaced.taskId === currentTask.task_id) {
      // The agent never received the primary assignment (#22997): a resume
      // line would ask it to continue work it knows nothing about.
      console.log(`Delivering the primary prompt for ${currentTask.task_id} that the interrupt displaced`);
      tmuxSendKeys(`The fix interrupt is settled. Now start ${isLocalOnlyTask(currentTask) ? 'the PR review cycle' : preemptedTaskLabel(currentTask)}; its assignment follows.\n\n${displaced.text}`);
    } else if (isLocalOnlyTask(currentTask)) {
      tmuxSendKeys(`The fix interrupt is settled. Resume ${preemptedTaskLabel(currentTask)} now, with the same repositories and instructions as its original prompt.`);
    } else {
      tmuxSendKeys(`The fix interrupt is settled. Resume ${preemptedTaskLabel(currentTask)} now.`);
    }
  }
}

// startDeferredFix dispatches the oldest deferred fix as the next task instead
// of sending `ready`. Returns true when it took the slot.
function startDeferredFix(hub, trigger) {
  if (currentTask) return false;
  for (;;) {
    releaseHeldFixes(hub);
    const next = deferredFixes.shift();
    if (!next) return false;
    const target = next.hub || hub;
    if (declineObsoleteFix(next.task, target)) continue;
    console.log(`Running deferred fix-pr ${fixPRLabel(next.task)} before asking for new work (trigger=${trigger})`);
    handleMessage(JSON.stringify(next.task), target);
    return true;
  }
}

// startReworkFanout instructs the agent to spawn subagents for each deferred
// fix, each in its own worktree and branch. Returns true when fan-out started.
function startReworkFanout(hub, trigger) {
  if (currentTask) return false;
  if (!REWORK_FANOUT_ENABLED) return false;
  if (deferredFixes.length === 0) return false;
  if (!cliReady) {
    console.log('Rework fan-out: CLI not ready, deferring to next turn');
    return false;
  }
  // Cap: max concurrent subagents per relay. Only dispatch up to the remaining
  // capacity, not the full per-task cap.
  const remainingCapacity = REWORK_MAX_SUBAGENTS - activeReworkSubagents.size;
  if (remainingCapacity <= 0) {
    console.log(`Rework fan-out: at capacity (${activeReworkSubagents.size}/${REWORK_MAX_SUBAGENTS}), deferring`);
    return false;
  }
  // Cap: max subagents per task (per fan-out cycle), bounded by remaining concurrency capacity
  const fixesToFanOut = deferredFixes.filter(({ task }) => !lentFixPR(task))
    .slice(0, Math.min(REWORK_MAX_PER_TASK, remainingCapacity));
  if (fixesToFanOut.length === 0) return false;

  console.log(`Rework fan-out: dispatching ${fixesToFanOut.length} deferred fix(es) to subagents (cap per task: ${REWORK_MAX_PER_TASK}, concurrent: ${REWORK_MAX_SUBAGENTS}, remaining: ${remainingCapacity})`);

  // Build the fan-out prompt
  const promptParts = [
    'REWORK FAN-OUT: The primary task completed and there are deferred fix-pr rework items.',
    `You have ${fixesToFanOut.length} deferred fix(es) to handle in parallel via subagents.`,
    'For each fix, spawn a subagent in its own worktree and branch.',
    'Each subagent owns the push for its own branch — never share worktrees or branches.',
    '',
  ];

  for (let i = 0; i < fixesToFanOut.length; i++) {
    const fix = fixesToFanOut[i].task;
    const prNumber = fix.number || 0;
    const repo = fix.repo || 'unknown/repo';
    const taskId = fix.task_id || `unknown-${Date.now()}-${i}`;
    const safeRepo = repo.replace('/', '-');
    const worktreePath = `/tmp/hive-fanout/${safeRepo}-${prNumber}-${taskId}`;
    const branchName = `fix/rework-${safeRepo}-${prNumber}-${taskId}`;
    const verdict = fix.verdict || fix.reason || 'rework requested';

    promptParts.push(`Fix ${i + 1}: PR #${prNumber} in ${repo} (task_id: ${taskId})`);
    promptParts.push(`  Worktree: ${worktreePath}`);
    promptParts.push(`  Branch: ${branchName}`);
    promptParts.push(`  Verdict that triggered rework: ${verdict}`);
    promptParts.push('');

    // Track this subagent
    activeReworkSubagents.set(taskId, {
      task: fix,
      hub: fixesToFanOut[i].hub || hub,
      worktree: worktreePath,
      branch: branchName,
      startedAt: Date.now(),
      status: 'dispatched',
    });
  }

  promptParts.push('Instructions for each subagent:');
  promptParts.push('1. Create the worktree: `git worktree add <worktree-path> -b <branch-name> origin/main`');
  promptParts.push('2. In the worktree, make the fix, commit with `git commit -s`, and push.');
  promptParts.push('3. When the fix is pushed, print exactly: `HIVE_REWORK_DONE <task_id> <one-line-result>`');
  promptParts.push('4. If the fix cannot be completed, print exactly: `HIVE_REWORK_FAILED <task_id> <short-reason>`');
  promptParts.push('5. Do not resume any other task until all rework subagents have reported done/failed.');
  promptParts.push('');
  promptParts.push('The relay will track each subagent and report when all are complete.');

  const prompt = promptParts.join('\n');
  tmuxSendKeys(prompt);

  // Remove the fanned-out fixes from deferredFixes (they're now in-flight)
  for (const fix of fixesToFanOut) deferredFixes.splice(deferredFixes.indexOf(fix), 1);

  return true;
}

// ── Bounded batch (hivecommons/hive#22785) ──────────────────────────────────

function batchFixOnlyReason() {
  if (BATCH_CONFIG.fixOnlyAtStart) return 'HIVE_FIX_ONLY is set';
  return `HIVE_MAX_NEW_TASKS=${BATCH_CONFIG.maxNewTasks} reached`;
}

function fixTaskPRURLs(task) {
  const prs = Array.isArray(task && task.fix_prs) && task.fix_prs.length
    ? task.fix_prs : [{ repo: task && task.repo, number: task && task.number }];
  return prs
    .map(p => (p && p.url) || (p && p.repo && p.number ? `https://github.com/${p.repo}/pull/${p.number}` : ''))
    .filter(Boolean);
}

function trackBatchFixPRs(task) {
  for (const url of fixTaskPRURLs(task)) {
    const u = contributorBatch.normalizePRURL(url);
    if (u && batch.trackPR(u)) console.log(`Batch: tracking ${u} (fix-pr rework) until it no longer waits on this contributor`);
  }
}

// noteBatchAssignment counts a new task that the relay has just taken as its
// primary task. fix-pr rework is never counted against the cap.
function noteBatchAssignment(task) {
  if (!batch.enabled() || !task || task.kind === FIX_PR_KIND) return;
  const max = batch.effectiveMax();
  if (batch.noteNewTask()) {
    console.log(`Batch: new task ${batch.newTaskCount()}/${max} assigned — fix-only from now on: no new work is requested; ` +
      'fix-pr rework for this run\'s PRs is still taken, and the relay exits once those PRs no longer wait on you');
    scheduleBatchCheck();
  } else if (max > 0) {
    console.log(`Batch: new task ${batch.newTaskCount()}/${max} assigned`);
  }
}

// logBatchConfig says at startup what bounds this run (nothing when unset).
function logBatchConfig() {
  for (const w of BATCH_CONFIG.warnings) console.warn(`Batch: ${w}`);
  if (!batch.enabled()) return;
  const idle = BATCH_CONFIG.idleTimeoutMs > 0 ? `; exits after ${Math.round(BATCH_CONFIG.idleTimeoutMs / 60000)}m idle` : '';
  if (BATCH_CONFIG.fixOnlyAtStart) {
    console.log(`Batch: fix-only mode (HIVE_FIX_ONLY) — no new work is requested; fix-pr rework is taken${idle}`);
  } else {
    console.log(`Batch: at most ${BATCH_CONFIG.maxNewTasks} new task(s) this run (HIVE_MAX_NEW_TASKS), then fix-only until this run's PRs no longer wait on you${idle}`);
  }
  scheduleBatchCheck();
}

function batchRelayIdle() {
  return !currentTask && parallelFixes.size === 0 && deferredFixes.length === 0 && heldFixes.length === 0 && !preemptingFix;
}

// defaultBatchPRReader reads a PR's state and labels with the contributor's
// own gh login. Resolves null when the PR cannot be read.
function defaultBatchPRReader(url) {
  return new Promise(resolve => {
    try {
      execFile('gh', ['pr', 'view', url, '--json', 'state,labels'], { encoding: 'utf8', timeout: 20000 }, (err, stdout) => {
        if (err) { console.warn(`Batch: could not read ${url}: ${String(err.message || err).split('\n')[0]}`); resolve(null); return; }
        try { resolve(JSON.parse(stdout)); } catch (_) { console.warn(`Batch: could not parse gh output for ${url}`); resolve(null); }
      });
    } catch (e) {
      console.warn(`Batch: could not read ${url}: ${e.message}`);
      resolve(null);
    }
  });
}

let batchPRReader = defaultBatchPRReader;
let batchCheckTimer = null;
let batchCheckInFlight = null;
let batchExited = false;

function exitBatch(reason) {
  if (batchExited || shuttingDown) return;
  batchExited = true;
  if (batchCheckTimer) { clearInterval(batchCheckTimer); batchCheckTimer = null; }
  console.log(`Batch complete: ${reason} — exiting`);
  handleShutdownSignal('batch complete');
}

// batchCheck runs while fix-only: once the relay is idle it exits when the
// idle timeout has run out, or when none of the PRs this run touched still
// waits on the contributor. Returns a promise (tests await it).
function batchCheck(now = Date.now()) {
  if (!batch.fixOnly() || shuttingDown || batchExited) return Promise.resolve();
  if (batchCheckInFlight) return batchCheckInFlight;
  const idle = batchRelayIdle();
  if (batch.idleTick(idle, now)) {
    exitBatch(`idle for ${Math.round(BATCH_CONFIG.idleTimeoutMs / 60000)}m in fix-only mode`);
    return Promise.resolve();
  }
  if (!idle) return Promise.resolve();
  const prs = batch.trackedPRs();
  if (!prs.length) {
    // A capped run whose tasks opened no PR has nothing to wait for. A
    // HIVE_FIX_ONLY run waits for rework to arrive (or its idle timeout).
    if (!BATCH_CONFIG.fixOnlyAtStart) exitBatch('no PR from this run waits on this contributor');
    return Promise.resolve();
  }
  batchCheckInFlight = Promise.all(prs.map(url => Promise.resolve()
    .then(() => batchPRReader(url))
    .catch(() => null)
    .then(view => ({ url, view }))))
    .then(results => {
      for (const { url, view } of results) {
        if (!view) {
          const n = batch.notePRRead(url, false);
          if (n >= contributorBatch.MAX_UNREADABLE_POLLS) {
            batch.untrackPR(url);
            console.warn(`Batch: ${url} could not be read with your gh login ${n} polls in a row; no longer waiting on it`);
          } else {
            console.warn(`Batch: ${url} could not be read with your gh login (${n}/${contributorBatch.MAX_UNREADABLE_POLLS}); still waiting on it`);
          }
          continue;
        }
        batch.notePRRead(url, true);
        if (contributorBatch.prCleared(view)) {
          batch.untrackPR(url);
          const st = String(view.state || '').toUpperCase();
          const why = st === 'MERGED' || st === 'CLOSED' ? st.toLowerCase() : 'stage label';
          console.log(`Batch: ${url} no longer waits on this contributor (${why})`);
        }
      }
      const left = batch.trackedPRs();
      if (!left.length) exitBatch('every PR from this run is merged, closed, or with a human or the merge queue');
      else debugLog(`Batch: still waiting on ${left.join(', ')}`);
    })
    .finally(() => { batchCheckInFlight = null; });
  return batchCheckInFlight;
}

// scheduleBatchCheck starts the periodic check the first time the relay is
// fix-only. Tests drive batchCheck directly instead of a timer.
function scheduleBatchCheck() {
  if (!batch.fixOnly() || batchCheckTimer || process.env.HIVE_RELAY_TEST_MODE === '1') return;
  batchCheckTimer = setInterval(() => { batchCheck().catch(() => {}); }, BATCH_CONFIG.pollMs);
  if (typeof batchCheckTimer.unref === 'function') batchCheckTimer.unref();
}

function fixPRState() {
  return {
    parallel: Array.from(parallelFixes.keys()),
    deferred: deferredFixes.map(d => d.task.task_id),
    preempting: preemptingFix ? preemptingFix.task_id : null,
    held: heldFixes.map(h => h.task.task_id),
  };
}

// --- Eval task execution (hivecommons/hive#22316, relay children #22338/#22350) --
// The safety-critical half of the eval family. An eval task runs the SAME
// issue through the relay's normal backend and setup, but sandboxed so no
// outward write can happen, and reports an eval_result frame instead of a PR.
//
// The block is enforced in LAYERS (a hive decision recorded on #22338),
// because prompt instructions are not enforcement:
//   1. The agent environment gets NO GitHub token (GH_TOKEN, GITHUB_TOKEN,
//      the token cache) for the duration of the eval run.
//   2. A `gh` shim placed FIRST on the agent's PATH refuses pr create /
//      comment / review / merge, issue comment / create, and any gh api call
//      with a non-GET method (including graphql).
//   3. The eval worktree's push URLs are set to an invalid URL and a
//      pre-push hook exits non-zero, so git push fails twice over.
//   4. The relay never sends pr_url for an eval task; if the agent output
//      contains a PR URL anyway, the eval is reported FAILED with
//      failure_reason 'eval_policy_violation'.

// evalStateRead/Write persist the per-day eval counter beside the relay
// state so the budget survives a restart (#22338). Shape: {day, count}.
function evalStateRead() {
  try { return JSON.parse(fs.readFileSync(EVAL_STATE_FILE, 'utf8')) || {}; } catch (_) { return {}; }
}
function evalStateWrite(state) {
  try {
    fs.mkdirSync(path.dirname(EVAL_STATE_FILE), { recursive: true });
    fs.writeFileSync(EVAL_STATE_FILE, JSON.stringify(state), { mode: 0o600 });
  } catch (e) {
    console.error(`Failed to write eval state ${EVAL_STATE_FILE}: ${e.message} - the daily cap may under-count after a restart`);
  }
}
function evalDayKey(d) {
  const dt = d || new Date();
  return dt.toISOString().slice(0, 10); // UTC day, matching the hub's window
}
function evalUsedToday(now) {
  const state = evalStateRead();
  if (state.day !== evalDayKey(now)) return 0;
  return Number(state.count) || 0;
}
function evalNoteRun(now) {
  const day = evalDayKey(now);
  const state = evalStateRead();
  const count = state.day === day ? (Number(state.count) || 0) : 0;
  evalStateWrite({ day, count: count + 1 });
}
// evalBudgetLeft is the local daily-cap gate. The hub counts too; both must
// agree before an eval task runs.
function evalBudgetLeft() {
  if (!EVAL_OPT_IN) return 0;
  return Math.max(0, EVAL_MAX_PER_DAY - evalUsedToday());
}

// evalCapabilities is the capability declaration fragment (#22336): the hub
// gates eval dispatch on it. Absent without opt-in, so an unversioned hub
// and a non-opted relay both see today's traffic.
function evalCapabilities() {
  if (!EVAL_OPT_IN) return undefined;
  return { opt_in: true, max_per_day: EVAL_MAX_PER_DAY };
}

// GH_WRITE_SUBCOMMANDS: the gh surface the eval shim refuses.
function evalGhShimScript(realGh) {
  return [
    '#!/bin/sh',
    '# Hive eval sandbox (hivecommons/hive#22316): outward GitHub writes are refused.',
    'deny() { echo "hive eval sandbox: refusing: gh $*" >&2; exit 1; }',
    'cmd="${1:-}"; if [ $# -gt 0 ]; then shift; fi',
    'case "$cmd" in',
    '  pr) case "${1:-}" in create|comment|review|merge|edit|close|reopen|ready|transfer|diff) deny "$cmd ${1:-}";; esac ;;',
    '  issue) case "${1:-}" in comment|create|edit|close|reopen|delete|transfer|pin|unpin|lock|unlock) deny "$cmd ${1:-}";; esac ;;',
    '  api)',
    '    if [ "${1:-}" = "graphql" ]; then deny "api graphql"; fi',
    '    prev=""',
    '    for a in "$@"; do',
    '      case "$a" in',
    '        -X|--method) deny "api (write method)" ;;',
    '        --method=POST|--method=PUT|--method=PATCH|--method=DELETE) deny "api (write method)" ;;',
    '        POST|PUT|PATCH|DELETE) if [ "$prev" = "-X" ] || [ "$prev" = "--method" ]; then deny "api (write method)"; fi ;;',
    '      esac',
    '      prev="$a"',
    '    done',
    '    ;;',
    'esac',
    realGh ? `exec ${shellQuote(realGh)} "$cmd" "$@"` : 'echo "hive eval sandbox: gh is not available in eval mode" >&2; exit 1',
    '',
  ].join('\n');
}

// writeEvalGhShim writes the shim into dir and returns its path. The REAL gh
// path is resolved now and embedded, so the shim can exec it for allowed
// (read-only) subcommands without recursing onto itself.
function writeEvalGhShim(dir) {
  fs.mkdirSync(dir, { recursive: true });
  let realGh = '';
  try { realGh = execFileSync('sh', ['-c', 'command -v gh || true'], { encoding: 'utf8' }).trim(); } catch (_) { realGh = ''; }
  const shim = path.join(dir, 'gh');
  fs.writeFileSync(shim, evalGhShimScript(realGh), { mode: 0o755 });
  try { fs.chmodSync(shim, 0o755); } catch (_) { /* mode already set at write */ }
  return shim;
}

// evalChildEnv builds the eval agent's environment: NO GitHub credential of
// any kind, and the gh shim first on PATH. The agent's own provider login
// (its CLI config under HOME) stays: the model still has to run.
function evalChildEnv(shimDir) {
  const env = agentChildEnv();
  delete env.GH_TOKEN;
  delete env.GITHUB_TOKEN;
  delete env.GH_ENTERPRISE_TOKEN;
  delete env.GITHUB_PAT;
  delete env.GIT_ASKPASS;
  delete env.GIT_TERMINAL_PROMPT;
  env.PATH = `${shimDir}:${env.PATH || ''}`;
  return env;
}

// prepareEvalWorktree creates the scratch clone pinned to baseSHA and applies
// the push blocks. Returns { dir } or throws with a reason.
function prepareEvalWorktree(task, scratchRoot) {
  const dir = path.join(scratchRoot, 'eval-checkout');
  const url = `https://github.com/${task.repo}.git`;
  const run = (args, opts) => execFileSync('git', args, { encoding: 'utf8', ...opts });
  run(['clone', '--quiet', url, dir]);
  if (task.base_sha) run(['-C', dir, 'checkout', '--quiet', '--detach', task.base_sha]);
  // Push block, layer 3: an invalid push URL plus a failing pre-push hook.
  run(['-C', dir, 'remote', 'set-url', '--push', 'origin', 'no-push-allowed-in-eval://invalid']);
  fs.mkdirSync(path.join(dir, '.git', 'hooks'), { recursive: true });
  fs.writeFileSync(path.join(dir, '.git', 'hooks', 'pre-push'), '#!/bin/sh\necho "hive eval sandbox: git push refused" >&2\nexit 1\n', { mode: 0o755 });
  try { fs.chmodSync(path.join(dir, '.git', 'hooks', 'pre-push'), 0o755); } catch (_) { /* mode set at write */ }
  return { dir };
}

// detectEvalTestCommand picks the repo test command for the patched tree.
// Explicit HIVE_EVAL_TEST_CMD wins; else a best-effort detection.
function detectEvalTestCommand(dir) {
  if (EVAL_TEST_CMD) return EVAL_TEST_CMD;
  try {
    if (fs.existsSync(path.join(dir, 'package.json'))) {
      const pkg = JSON.parse(fs.readFileSync(path.join(dir, 'package.json'), 'utf8'));
      if (pkg && pkg.scripts && typeof pkg.scripts.test === 'string') return 'npm test';
    }
  } catch (_) { /* unreadable package.json: fall through */ }
  if (fs.existsSync(path.join(dir, 'go.mod'))) return 'go test ./...';
  if (fs.existsSync(path.join(dir, 'Makefile'))) return 'make test';
  return '';
}

// runEvalTests runs the test command on the patched tree and parses a
// best-effort passed/failed count from its output. Missing command or a
// failed spawn returns null (the hub scores that as a tie on this criterion,
// never a loss).
function runEvalTests(dir, env) {
  const command = detectEvalTestCommand(dir);
  if (!command) return null;
  let stdout = '';
  let exitCode = 0;
  try {
    stdout = execFileSync('sh', ['-c', command], { encoding: 'utf8', cwd: dir, env, timeout: EVAL_TEST_TIMEOUT_MS }) || '';
  } catch (e) {
    exitCode = typeof e.status === 'number' ? e.status : 1;
    stdout = `${e.stdout || ''}\n${e.stderr || ''}`;
  }
  let passed = 0;
  let failed = 0;
  const m = /(\d+)\s+passed/i.exec(stdout);
  if (m) passed = parseInt(m[1], 10);
  const f = /(\d+)\s+failed/i.exec(stdout);
  if (f) failed = parseInt(f[1], 10);
  if (!m && !f) {
    // go test / make style: no "N passed" lines. Count package results.
    const oks = (stdout.match(/^ok\s+\S+/gm) || []).length;
    const fails = (stdout.match(/^FAIL\b/gm) || []).length;
    if (oks || fails) { passed = oks; failed = fails; }
  }
  return { command, passed, failed, exit_code: exitCode };
}

// EVAL_TEST_TIMEOUT_MS bounds the test run on the patched tree.
const EVAL_TEST_TIMEOUT_MS = Number(process.env.HIVE_EVAL_TEST_TIMEOUT_MS || 20 * 60 * 1000);

// evalUsage reports the run's per-role token usage when the environment
// supplies it (HIVE_EVAL_USAGE_JSON, the shape #22315's relay usage child
// defines); otherwise omitted - usage is optional on the frame.
function evalUsage() {
  const file = (process.env.HIVE_EVAL_USAGE_JSON || '').trim();
  if (!file) return undefined;
  try {
    const parsed = JSON.parse(fs.readFileSync(file, 'utf8'));
    if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) return parsed;
  } catch (_) { /* unreadable: report nothing rather than garbage */ }
  return undefined;
}

// evalDiffOf collects the run's diff (working tree vs the pinned base).
// env must be the eval agent's own environment (evalChildEnv): the agent
// controls this checkout's git config (diff.external, textconv, filters), so
// git and anything it starts must get no more than the agent had - no relay
// secrets (#25110) and no GitHub credential (#22338).
function evalDiffOf(dir, env) {
  try {
    return execFileSync('git', ['-C', dir, 'diff'], { encoding: 'utf8', maxBuffer: EVAL_DIFF_MAX_BYTES + 65536, env }) || '';
  } catch (e) {
    return String(e.stdout || '');
  }
}

// evalBoundDiff caps the diff before it leaves the host.
function evalBoundDiff(diff) {
  if (Buffer.byteLength(diff || '') <= EVAL_DIFF_MAX_BYTES) return diff || '';
  const cut = String(diff).slice(0, EVAL_DIFF_MAX_BYTES);
  const lastNL = cut.lastIndexOf('\n');
  return (lastNL > 0 ? cut.slice(0, lastNL) : cut) + '\n… (eval diff truncated at 256 KiB)';
}

// EVAL_PR_URL_RE finds a GitHub PR link in agent output - the one thing that
// proves the sandbox failed, so it voids the eval run.
const EVAL_PR_URL_RE = /https:\/\/(?:github\.com)\/[^/\s]+\/[^/\s]+\/pull\/\d+/;

// runEvalTask drives one sandboxed eval task to completion and reports the
// eval_result frame. Never task_complete, never a pr_url.
function runEvalTask(task, hub) {
  const scratchRoot = fs.mkdtempSync(path.join(path.dirname(TASK_FILE), `eval-${task.task_id}-`));
  let violation = false;
  let failureReason = '';
  const startedAt = Date.now();
  console.log(`Eval task assigned: ${sanitizeHubText(taskDisplay(task))} (base ${sanitizeHubText(task.base_sha || 'default branch')}) from ${hub.url}`);
  let shimDir;
  try {
    shimDir = path.join(scratchRoot, 'shim');
    writeEvalGhShim(shimDir);
  } catch (e) {
    failEvalTask(hub, task, scratchRoot, `cannot write the eval gh shim: ${e.message}`, false, startedAt);
    return;
  }
  let worktree;
  try {
    worktree = prepareEvalWorktree(task, scratchRoot);
  } catch (e) {
    failEvalTask(hub, task, scratchRoot, `cannot prepare the eval worktree: ${e.message}`, false, startedAt);
    return;
  }
  const env = evalChildEnv(shimDir);
  const prompt = `${(task.prompt || `Work on ${taskDisplay(task)}: ${task.title || ''}`).replace(WORKSPACE_DIR_VARIABLE, worktree.dir)}\n\nThe repository checkout is already prepared at ${worktree.dir}. Work there.`;
  let built;
  try {
    built = buildHeadlessArgv(prompt);
  } catch (e) {
    failEvalTask(hub, task, scratchRoot, `backend cannot run headless: ${e.message}`, false, startedAt);
    return;
  }
  const { bin, args } = built;
  console.log(`Eval: running ${bin} (one-shot, sandboxed) for ${task.repo}#${task.number}`);
  // No task_progress frame: the hub holds no task for an eval_assign (no
  // claim, no lease), so a progress frame naming it would be read as a
  // resume claim and refused. The eval's terminal report is the
  // eval_result frame below.
  let settled = false;
  const finish = (fn) => { if (settled) return; settled = true; fn(); };
  const output = createBoundedOutputCapture(HEADLESS_MAX_OUTPUT_BYTES);
  let timedOut = false;
  const timeout = setTimeout(() => {
    timedOut = true;
    if (evalChild && !evalChild.killed) evalChild.kill(BACKEND === 'cline' ? 'SIGTERM' : 'SIGKILL');
  }, HEADLESS_TASK_TIMEOUT_MS);
  if (timeout.unref) timeout.unref();
  evalChild = spawn(bin, args, {
    stdio: ['pipe', 'pipe', 'pipe'],
    cwd: worktree.dir,
    env,
  });
  if (evalChild.stdout) evalChild.stdout.on('data', chunk => output.append(chunk));
  if (evalChild.stderr) evalChild.stderr.on('data', chunk => output.append(chunk));
  if (evalChild.stdin) {
    evalChild.stdin.on('error', () => { /* closed stdin is not a failure */ });
    evalChild.stdin.end(built.input);
  }
  evalChild.on('close', (code, signal) => {
    clearTimeout(timeout);
    evalChild = null;
    finish(() => {
      if (!currentTask || currentTask.task_id !== task.task_id) {
        cleanupEvalScratch(scratchRoot);
        return;
      }
      const outText = output.text();
      const outLines = redactTokens(outText).split('\n');
      const wasTimedOut = timedOut || signal === 'SIGKILL';
      // Layer 4: a PR URL in the output means the sandbox failed. The eval
      // is reported failed with the policy-violation reason, never as a PR.
      if (EVAL_PR_URL_RE.test(outText)) {
        violation = true;
        failureReason = 'eval_policy_violation';
      } else if (wasTimedOut) {
        failureReason = `eval task exceeded ${HEADLESS_TASK_TIMEOUT_MS / 60000}min and was killed`;
      } else if (code !== 0 || signal) {
        failureReason = `eval CLI exited with error: ${code !== null && code !== undefined ? `code ${code}` : `signal ${signal}`}`;
      }
      const tests = violation ? null : runEvalTests(worktree.dir, env);
      const diff = violation ? '' : evalBoundDiff(redactTokens(evalDiffOf(worktree.dir, env)));
      const durationS = Math.max(0, (Date.now() - startedAt) / 1000);
      const frame = {
        type: 'eval_result',
        seq: nextSeq(),
        task_id: task.task_id,
        task_gen: task.task_gen,
        eval_id: task.eval_id,
        base_sha: task.base_sha || task.base_commit || '',
        kind: EVAL_KIND,
        repo: task.repo,
        number: task.number,
        result: failureReason ? 'failed' : 'completed',
        reason: failureReason || undefined,
        eval_violation: violation || undefined,
        diff,
        duration_s: durationS,
        ...effectiveSelectionFields(),
        reasoning_effort: reportedReasoningEffort(),
      };
      if (tests) frame.tests = tests;
      const usage = evalUsage();
      if (usage) frame.usage = usage;
      if (violation) {
        console.error(`Eval task ${task.task_id} FAILED the sandbox policy: the agent output contains a PR URL. Reporting eval_policy_violation.`);
      } else if (failureReason) {
        console.error(`Eval task ${task.task_id} failed: ${failureReason}`);
      } else {
        console.log(`Eval task ${task.task_id} completed in ${Math.round(durationS)}s (diff ${Buffer.byteLength(diff)}B, tests ${tests ? `${tests.passed} passed / ${tests.failed} failed` : 'not run'})`);
      }
      // Token usage for each eval is logged locally so the contributor sees
      // what evaluation costs them (#22338), whether or not it was reported.
      if (usage) {
        const roles = Object.keys(usage);
        console.log(`Eval usage: ${roles.map(r => `${r}: ${Number(usage[r] && usage[r].input_tokens) || 0} in / ${Number(usage[r] && usage[r].output_tokens) || 0} out`).join(', ')}`);
      } else {
        console.log('Eval usage: not measured (set HIVE_EVAL_USAGE_JSON to report per-role token usage)');
      }
      sendTo(hub, frame);
      cleanupEvalScratch(scratchRoot);
      currentTask = null;
      currentTaskStartedAt = null;
      writeRelayStatus();
      releaseQuotaPoolReservation();
      taskAssignedAt = 0;
      if (STANDBY_MODE) {
        console.log('Standby mode: eval task complete; remaining connected without requesting ordinary work');
      } else {
        requestWork(hubs[activeHubIndex] || hub, 'eval_result');
      }
    });
  });
}

// failEvalTask reports an eval task that could not even run (environment).
function failEvalTask(hub, task, scratchRoot, reason, violation, startedAt) {
  console.error(`Eval task ${task.task_id} failed: ${reason}`);
  sendTo(hub, {
    type: 'eval_result',
    seq: nextSeq(),
    task_id: task.task_id,
    task_gen: task.task_gen,
    eval_id: task.eval_id,
    base_sha: task.base_sha || task.base_commit || '',
    kind: EVAL_KIND,
    repo: task.repo,
    number: task.number,
    result: 'failed',
    reason,
    eval_violation: violation || undefined,
    duration_s: Math.max(0, (Date.now() - (startedAt || Date.now())) / 1000),
    ...effectiveSelectionFields(),
  });
  cleanupEvalScratch(scratchRoot);
  currentTask = null;
  currentTaskStartedAt = null;
  writeRelayStatus();
  requestWork(hubs[activeHubIndex] || hub, 'eval_failed');
}

// cleanupEvalScratch removes the scratch clone. Best-effort.
function cleanupEvalScratch(scratchRoot) {
  try { fs.rmSync(scratchRoot, { recursive: true, force: true }); } catch (_) { /* OS will clean /tmp */ }
}

// Build the review child's environment: an empty staged HOME, no stored
// GitHub CLI login and no inherited git credential helpers.
function clankerReviewEnv(scratchRoot) {
  const env = evalChildEnv(path.join(scratchRoot, 'shim'));
  for (const key of Object.keys(env)) {
    // A review reads untrusted PR content. Keep the relay's own credentials
    // out of the subprocess even when the provider login is needed.
    if (key.startsWith('GIT_CONFIG_') || /^HIVE_.*(TOKEN|SECRET|KEY)/.test(key) || /(?:^|_)(?:TOKEN|SECRET|KEY|PASSWORD|PASSWD|CREDENTIALS?|AUTH)(?:_|$)/i.test(key)) {
      delete env[key];
    }
  }
  delete env.SSH_AUTH_SOCK;
  delete env.GIT_SSH_COMMAND;
  // Model auth for a review is env-only (HEADLESS_BACKENDS reviewCredentials),
  // so the child never needs the real HOME. Stage an empty one: the relay's
  // contributor.env, ~/.claude, ~/.netrc and other login files stay out of the
  // default lookup paths of an agent that reads untrusted PR content.
  const home = path.join(scratchRoot, 'home');
  fs.mkdirSync(home, { recursive: true, mode: 0o700 });
  env.HOME = home;
  env.USERPROFILE = home;
  for (const key of ['XDG_CONFIG_HOME', 'XDG_DATA_HOME', 'XDG_STATE_HOME', 'XDG_CACHE_HOME',
    'CLAUDE_CONFIG_DIR', 'CODEX_HOME', 'HIVE_CONTRIBUTOR_CONFIG_DIR', 'HIVE_CONTRIBUTOR_ENV']) {
    delete env[key];
  }
  env.GH_CONFIG_DIR = path.join(scratchRoot, 'gh-config');
  env.GH_PROMPT_DISABLED = '1';
  env.GIT_CONFIG_GLOBAL = '/dev/null';
  env.GIT_CONFIG_NOSYSTEM = '1';
  env.GIT_TERMINAL_PROMPT = '0';
  return env;
}

// Prepare a public, credential-free checkout at the exact offered PR head.
function prepareClankerReviewWorktree(task, scratchRoot) {
  if (!/^[A-Za-z0-9_-]+\/[A-Za-z0-9_.-]+$/.test(task.repo) ||
      !Number.isSafeInteger(task.number) || task.number < 1 ||
      !/^[a-f0-9]{40}$/i.test(task.head_sha) ||
      typeof task.base_branch !== 'string' || !task.base_branch) {
    throw new Error('invalid review repository, number, head or base');
  }
  const dir = path.join(scratchRoot, 'review-checkout');
  // The git subprocess needs neither the provider login nor any ~/.netrc.
  const env = clankerReviewEnv(scratchRoot);
  const run = args => execFileSync('git', args, { encoding: 'utf8', env, timeout: REVIEW_GIT_TIMEOUT_MS });
  const baseRef = `refs/heads/${task.base_branch}`;
  run(['check-ref-format', baseRef]);
  run(['clone', '--quiet', '--filter=blob:none', '--no-checkout', '--single-branch',
    '--branch', task.base_branch, `https://github.com/${task.repo}.git`, dir]);
  run(['-C', dir, 'fetch', '--quiet', 'origin', `${baseRef}:refs/hive/review-base`]);
  run(['-C', dir, 'fetch', '--quiet', 'origin', `refs/pull/${task.number}/head:refs/hive/review-head`]);
  if (run(['-C', dir, 'rev-parse', 'refs/hive/review-head']).trim() !== task.head_sha) throw new Error('head mismatch');
  run(['-C', dir, 'checkout', '--quiet', '--detach', task.head_sha]);
  if (run(['-C', dir, 'rev-parse', 'HEAD']).trim() !== task.head_sha) throw new Error('head mismatch');
  run(['-C', dir, 'remote', 'set-url', '--push', 'origin', 'no-push-allowed-in-review://invalid']);
  const hooks = path.join(dir, '.git', 'hooks');
  fs.mkdirSync(hooks, { recursive: true });
  fs.writeFileSync(path.join(hooks, 'pre-push'), '#!/bin/sh\necho "hive review sandbox: git push refused" >&2\nexit 1\n', { mode: 0o755 });
  return { dir };
}

// clankerReviewProxySecrets lists the credentials embedded in proxy URLs of
// the relay's environment (http://user:pass@proxy). The review child keeps the
// proxy variables so it can reach the network, so the same values must be
// redacted from anything it posts: the name-based env strip cannot see them.
function clankerReviewProxySecrets() {
  const out = [];
  for (const [key, value] of Object.entries(process.env)) {
    if (!/^(?:https?|all|ftp|no)_proxy$/i.test(key) || !value) continue;
    for (const url of String(value).split(',')) {
      const m = /^[a-z][a-z0-9+.-]*:\/\/([^/?#@]+)@/i.exec(url.trim());
      if (!m) continue;
      out.push(url.trim(), m[1]);
      const colon = m[1].indexOf(':');
      if (colon >= 0 && colon < m[1].length - 1) out.push(m[1].slice(colon + 1));
    }
  }
  return out.filter(v => v.length >= 4);
}

// clankerReviewRelaySecrets lists the relay's own registration tokens: the
// live hub tokens, the environment and the contributor.env file. The review
// child runs with a staged empty HOME (clankerReviewEnv), but a permissive
// agent could still open that file by absolute path; any of these values in a
// review artifact is redacted before the artifact is sent (defence in depth).
function clankerReviewRelaySecrets() {
  const values = new Set();
  const add = raw => String(raw || '').split(',').map(v => v.trim()).filter(v => v.length >= 8).forEach(v => values.add(v));
  for (const hub of hubs) add(hub.regToken);
  add(process.env.HIVE_REGISTRATION_TOKEN);
  try { add(parseContributorEnvFile(CONTRIBUTOR_ENV_FILE).HIVE_REGISTRATION_TOKEN); } catch (_) { /* no file */ }
  return [...values];
}

// Run a single review through the same credential-stripped, one-shot agent
// path as eval. The only artifacts sent are the verdict and review comment.
function runClankerReviewTask(task, hub) {
  const startedAt = Date.now();
  let scratchRoot;
  let settled = false;
  let timeout;
  let child;
  let verdictFile;
  let commentFile;
  const providerCredentials = (HEADLESS_BACKENDS[BACKEND]?.reviewCredentials || [])
    .filter(key => process.env[key])
    .map(key => [key, process.env[key]]);
  const redactValues = [...providerCredentials.map(([, value]) => value), ...clankerReviewRelaySecrets(), ...clankerReviewProxySecrets()]
    .filter(Boolean)
    .sort((a, b) => b.length - a.length);
  function redactReviewText(text) {
    for (const value of redactValues) {
      text = text.split(value).join('[REDACTED]');
    }
    return redactTokens(text);
  }
  function readReviewFile(file) {
    if (!file) return '';
    const maxBytes = REVIEW_ARTIFACT_MAX_BYTES;
    let fd;
    try {
      fd = fs.openSync(file, fs.constants.O_RDONLY | fs.constants.O_NOFOLLOW | fs.constants.O_NONBLOCK);
    } catch (e) {
      if (e.code === 'ENOENT') return '';
      throw e;
    }
    try {
      const stat = fs.fstatSync(fd);
      if (!stat.isFile()) throw new Error('review artifact must be a regular file');
      if (stat.size > maxBytes) throw new Error(`review artifact exceeds ${REVIEW_ARTIFACT_MAX_BYTES} bytes`);
      const buf = Buffer.alloc(maxBytes + 1);
      let used = 0;
      while (used < buf.length) {
        const n = fs.readSync(fd, buf, used, buf.length - used, null);
        if (n === 0) break;
        used += n;
      }
      if (used > maxBytes) throw new Error(`review artifact exceeds ${REVIEW_ARTIFACT_MAX_BYTES} bytes`);
      return redactReviewText(buf.subarray(0, used).toString('utf8'));
    } finally {
      fs.closeSync(fd);
    }
  }
  function finish(reason) {
    if (settled) return;
    settled = true;
    clearTimeout(timeout);
    if (evalChild === child) evalChild = null;
    if (!currentTask || currentTask.task_id !== task.task_id) {
      if (scratchRoot) cleanupEvalScratch(scratchRoot);
      return;
    }
    let verdictText = '';
    let commentText = '';
    try {
      verdictText = readReviewFile(verdictFile);
      commentText = readReviewFile(commentFile);
    } catch (e) {
      verdictText = '';
      commentText = '';
      reason ||= `cannot read review files: ${e.message}`;
    }
    if (!verdictText.trim()) reason ||= 'review verdict file missing';
    const frame = {
      type: 'clanker_review_result', seq: nextSeq(), task_id: task.task_id, task_gen: task.task_gen,
      repo: task.repo, number: task.number, head_sha: task.head_sha,
      result: reason ? 'failed' : 'completed', reason: reason ? redactReviewText(reason) : undefined,
      review_report: verdictText || undefined, review_body: commentText || undefined,
      ...effectiveSelectionFields(),
    };
    // The hub has a single-frame limit (64 KiB by default). Never truncate
    // structured verdict JSON into a malformed report or disconnect the relay.
    if (utf8Bytes(JSON.stringify(frame)) > hubFrameBytes(hub)) {
      frame.result = 'failed';
      frame.reason = 'review result exceeds the hub frame limit';
      delete frame.review_report;
      delete frame.review_body;
    }
    try {
      sendTo(hub, frame);
    } finally {
      if (scratchRoot) cleanupEvalScratch(scratchRoot);
      currentTask = null;
      currentTaskStartedAt = null;
      writeRelayStatus();
      releaseQuotaPoolReservation();
      taskAssignedAt = 0;
    }
    if (!STANDBY_MODE) requestWork(hubs[activeHubIndex] || hub, 'clanker_review_result');
  }
  try {
    if (!headlessSupportsBackend()) throw new Error('review requires a one-shot backend');
    if (!/^crv-[a-f0-9]{16}$/.test(task.task_id)) throw new Error('invalid review task ID');
    scratchRoot = fs.mkdtempSync(path.join(path.dirname(TASK_FILE), `review-${task.task_id}-`));
    const shimDir = path.join(scratchRoot, 'shim');
    writeEvalGhShim(shimDir);
    const worktree = prepareClankerReviewWorktree(task, scratchRoot);
    verdictFile = path.join(scratchRoot, 'hive-review-verdict.json');
    commentFile = path.join(scratchRoot, 'hive-review-comment.md');
    const prompt = `${task.prompt}\n\nThe checkout is at ${worktree.dir}. Write the verdict JSON to ${verdictFile} and the comment to ${commentFile}.`;
    const built = buildHeadlessArgv(prompt);
    const output = createBoundedOutputCapture(HEADLESS_MAX_OUTPUT_BYTES);
    let timedOut = false;
    // The one-shot model needs its own login, including documented API-key
    // modes. Never restore relay credentials or pass model keys to git.
    const env = { ...clankerReviewEnv(scratchRoot), ...Object.fromEntries(providerCredentials) };
    child = spawn(built.bin, built.args, { stdio: ['pipe', 'pipe', 'pipe'], cwd: worktree.dir, env });
    evalChild = child;
    // Leave time to report the result before the hub's 30-minute watchdog.
    timeout = setTimeout(() => {
      timedOut = true;
      if (!child.killed) child.kill('SIGKILL');
    }, Math.max(1, Math.min(HEADLESS_TASK_TIMEOUT_MS, REVIEW_DEADLINE_MS - (Date.now() - startedAt))));
    if (timeout.unref) timeout.unref();
    if (child.stdout) child.stdout.on('data', chunk => output.append(chunk));
    if (child.stderr) child.stderr.on('data', chunk => output.append(chunk));
    if (child.stdin) {
      child.stdin.on('error', () => {});
      child.stdin.end(built.input);
    }
    child.on('error', e => finish(`review CLI failed: ${e.message}`));
    child.on('close', (code, signal) => {
      const reason = timedOut ? 'review CLI timed out' :
        (code !== 0 || signal) ? `review CLI exited with ${signal || code}` : '';
      if (reason && !settled) {
        // Keep diagnostics local, bounded and scrubbed before logging them.
        const tail = redactReviewText(output.text()).trim().slice(-REVIEW_DIAGNOSTIC_TAIL_BYTES);
        if (tail) console.error(`ClankeR ${reason}; output tail:\n${tail}`);
      }
      finish(reason);
    });
  } catch (e) {
    finish(`cannot run review: ${e.message}`);
  }
}

// The in-flight eval child, so revoke/shutdown can kill it.
let evalChild = null;

function runHeadlessTask(task) {
  const prompt = resolveTaskPrompt(task);
  // Start state for the end-of-turn head check: the one-shot child's exit IS
  // the end of the turn.
  captureTaskForgeBaseline(task);
  if (!headlessSupportsBackend()) {
    // No non-interactive entry point for this backend: fail LOUDLY rather than
    // stall. This is the #2538 guarantee — a headless run never waits silently.
    const reason = `backend '${BACKEND}' has no headless (non-interactive) mode; supported: ${Object.keys(HEADLESS_BACKENDS).join(', ')}`;
    console.error(`Headless dispatch refused: ${reason}`);
    writeHeadlessStatus(HEADLESS_STATE_FAILED, { task_id: task.task_id, reason });
    // environment: this relay's configured backend has no headless entry point;
    // the work item itself is unjudged.
    failCurrentTask(reason, { permanent: true, kind: 'environment', failureReason: 'container_or_toolchain' });
    return;
  }

  markModelRotationDispatched();
  let built;
  try {
    built = buildHeadlessArgv(prompt);
  } catch (e) {
    const reason = e.message;
    writeHeadlessStatus(HEADLESS_STATE_FAILED, { task_id: task.task_id, task_gen: task.task_gen, result: 'failed', reason });
    failCurrentTask(reason, { permanent: true, kind: 'environment', failureReason: 'container_or_toolchain' });
    return;
  }
  const { bin, args } = built;
  console.log(`Headless: running ${bin} (one-shot) for ${task.repo}#${task.number}`);
  writeHeadlessStatus(HEADLESS_STATE_WORKING, { task_id: task.task_id, task_gen: task.task_gen, repo: task.repo, number: task.number, result: 'working' });
  send(headlessProgressFrame(task));

  let settled = false;
  const finish = (fn) => { if (settled) return; settled = true; fn(); };

  const output = createBoundedOutputCapture(HEADLESS_MAX_OUTPUT_BYTES);
  let timedOut = false;
  let spawnError = null;
  // Both budgets stop while `hivectl relay pause` holds the child frozen
  // (#24535): pausableTimer, registered in headlessTaskTimers.
  const timeout = pausableTimer(() => {
    timedOut = true;
    if (headlessChild && !headlessChild.killed) headlessChild.kill(BACKEND === 'cline' ? 'SIGTERM' : 'SIGKILL');
  }, HEADLESS_TASK_TIMEOUT_MS);
  // #24793: kill a child that prints nothing before the startup deadline.
  let startupTimedOut = false;
  const startupTimer = HEADLESS_STREAMING_BACKENDS.has(BACKEND) ? pausableTimer(() => {
    startupTimedOut = true;
    if (headlessChild && !headlessChild.killed) headlessChild.kill(BACKEND === 'cline' ? 'SIGTERM' : 'SIGKILL');
  }, HEADLESS_STARTUP_DEADLINE_MS) : null;
  const clearStartupTimer = () => { if (startupTimer) startupTimer.clear(); };
  headlessTaskTimers = startupTimer ? [timeout, startupTimer] : [timeout];

  headlessChild = spawn(bin, args, {
    stdio: ['pipe', 'pipe', 'pipe'],
    cwd: activeWorkspaceDir,
    env: headlessChildEnv(task),
  });
  const onHeadlessOutput = chunk => { clearStartupTimer(); output.append(chunk); };
  if (headlessChild.stdout) headlessChild.stdout.on('data', onHeadlessOutput);
  if (headlessChild.stderr) headlessChild.stderr.on('data', onHeadlessOutput);
  headlessChild.on('error', err => { spawnError = err; });
  // codex exec prints "Reading additional input from stdin..." and then blocks
  // on stdin-EOF even with the prompt already passed as an argv element; with
  // execFile's default piped stdio nothing ever closes that pipe, so a
  // headless codex task produced zero output and hung until the timeout
  // killed it (found live by bin/test_backend_smoke.sh). Close stdin for
  // every backend — a one-shot child has no interactive input coming.
  if (headlessChild.stdin) {
    headlessChild.stdin.on('error', err => { spawnError = err; });
    headlessChild.stdin.end(built.input);
  }
  // #7778: keep the hub's progress lease alive for as long as the child is.
  // Without this the hub heard exactly one task_progress per headless task and
  // reclaimed it at wsTaskTimeout (30 min), two hours or more before the
  // ceiling above — killing a live run and cooling down its issue. Reuses the
  // interactive path's handle so every task-exit path (completion, failure,
  // revoke, shutdown) already stops it.
  if (progressInterval) clearInterval(progressInterval);
  progressInterval = setInterval(() => headlessProgressTick(task), PROGRESS_REPORT_INTERVAL_MS);
  let routerFinalDone = false;
  const child = headlessChild;
  const onHeadlessClose = (code, signal) => {
    timeout.clear();
    clearStartupTimer();
    headlessTaskTimers = headlessTaskTimers.filter(t => t !== timeout && t !== startupTimer);
    // The child is gone: stop renewing the hub's lease for it (#7778). Cleared
    // here rather than only in the exit paths below because the revoked-task
    // return just under this must not leave a timer running either.
    // A parked task's child closing must leave the current task's handles alone.
    const ownsSlot = !!currentTask && currentTask.task_id === task.task_id && currentTask.task_gen === task.task_gen;
    if (ownsSlot && progressInterval) { clearInterval(progressInterval); progressInterval = null; }
    if (headlessChild === child) headlessChild = null;
    // Tokens can appear in agent output; redact before the tail leaves the host.
    const outText = output.truncated()
      ? `[relay: captured output truncated to the last ${HEADLESS_MAX_OUTPUT_BYTES} bytes]\n${output.text()}`
      : output.text();
    const outLines = redactTokens(outText).split('\n');
    const outTail = outLines.slice(-TMUX_TAIL_LINES);
    // #6667: headless has no TUI chrome, but a build log easily pushes a PR URL
    // past fifteen lines, so scan the same deep window the interactive path does.
    const outScan = outLines.slice(-PR_SCAN_LINES);
    // A revoke clears currentTask before killing the child. Ignore any callback
    // that arrives afterwards — including a raced exit 0 — so stale work cannot
    // emit completion after its assignment generation was fenced out.
    if (!ownsSlot) {
      if (!currentTask) writeHeadlessStatus(HEADLESS_STATE_WAITING, { revoked_task_id: task.task_id });
      return;
    }
    refreshDetectedModel();
    // #23795: the terminal report is the one run history keeps, so wait for a
    // fresh router read (bounded: 3s x 5 pages) before building it. Settled
    // once, and the task is re-checked after the wait: a revoke may land in it.
    if (!routerFinalDone && routerUsageEnabled()) {
      routerFinalDone = true;
      refreshRouterServedModel(effectiveModel(), { force: true }).then(
        () => onHeadlessClose(code, signal), () => onHeadlessClose(code, signal));
      return;
    }
    const wasTimedOut = timedOut || signal === 'SIGKILL';
    const failed = spawnError || wasTimedOut || code !== 0 || signal;
    if (failed) {
      // A non-zero exit, a spawn failure (ENOENT), or the timeout kill all land
      // here. err.killed && err.signal signals the timeout; report a real
      // failure either way so the hub can reassign — never a silent hang.
      // Preserve one bounded, token-redacted diagnostic line. In particular,
      // Codex automatic-review denial/timeout is an expected terminal outcome
      // for an unattended run and must reach Hive as an actionable failure,
      // rather than being flattened to an opaque exit code.
      const diagnostic = outTail.map(line => line.trim()).filter(Boolean).slice(-1)[0];
      const diagnosticSuffix = diagnostic ? `: ${diagnostic.slice(0, 500)}` : '';
      const reason = startupTimedOut
        ? `headless ${BACKEND} child printed no output within ${formatDuration(HEADLESS_STARTUP_DEADLINE_MS)} and was killed; likely a bad credential or an unreachable provider route`
        : wasTimedOut
        ? `headless task exceeded ${HEADLESS_TASK_TIMEOUT_MS / 60000}min and was killed`
        : `headless CLI exited with error: ${code !== null && code !== undefined ? `code ${code}` : (spawnError ? spawnError.message : `signal ${signal}`)}${diagnosticSuffix}`;
      finish(() => {
        setPiInvocationState('failed');
        console.error(`Headless task ${task.task_id} failed: ${reason}`);
        writeHeadlessStatus(HEADLESS_STATE_FAILED, { task_id: task.task_id, task_gen: task.task_gen, result: 'failed', reason });
        // The classifier reads provider text; whatever it is handed, it must
        // not be able to take this failure path down with it.
        let quota = null;
        if (!wasTimedOut && !spawnError) {
          try { quota = headlessQuotaExhaustion(diagnostic, BACKEND); } catch (_) { quota = null; }
        }
        if (quota) {
          enterQuotaHold(quota);
          failCurrentTask(reason, { permanent: false, kind: 'environment', failureReason: 'quota_or_rate_limit', skipReady: true, outputTail: outTail });
          return;
        }
        failCurrentTask(reason, {
          outputTail: outTail,
          permanent: false,
          kind: (startupTimedOut || BACKEND === 'pi' || CLI_USAGE_ERROR_RE.test(diagnostic || '')) ? 'environment' : undefined,
          // A CLI too old for the flags the backend table assumes repeats on
          // every task until it is upgraded: a toolchain failure (#22321). A
          // timeout kill with no completion is the idle timeout, and a spawn
          // error means the binary itself could not start.
          // A startup-deadline kill leaves failureReason unset: its cause is unknown.
          failureReason: startupTimedOut ? undefined
            : wasTimedOut ? 'idle_timeout'
            : spawnError ? 'container_or_toolchain'
            : (CLI_USAGE_ERROR_RE.test(diagnostic || '') ? 'container_or_toolchain' : undefined),
        });
      });
      return;
    }
    finish(() => {
      const prFinding = resolveTaskPR(outScan, {
        task,
        repo: task.repo,
        taskId: task.task_id,
        taskStartedAt: taskAssignedAt,
        contributorLogin: CONTRIBUTOR_LOGIN,
      });
      const prURL = prFinding.url;
      // #3987: only report a no_work_needed verdict when no PR was shipped —
      // a visible PR contradicts "nothing shippable" (the hub would override
      // the claim with "shipped" anyway). #6662: only a PR THIS TASK OPENED
      // does; see resolveTaskPR.
      const noWork = prFinding.suppressesVerdict ? null : detectNoWorkVerdict(outTail);
      if (noWork) console.log(`Detected ${noWork.verdict} verdict for ${task.task_id}: ${noWork.reason || '(no reason)'}`);
      // #14940: exit 0 only means the CLI exited cleanly. A verdict about
      // its broken runtime must be failed just as it is in finishCurrentTask.
      if (noWork && noWork.environmentFailure) {
        const reason = `agent reported an environment failure: ${noWork.reason || '(no reason given)'}`;
        setPiInvocationState('failed');
        writeHeadlessStatus(HEADLESS_STATE_FAILED, { task_id: task.task_id, task_gen: task.task_gen, result: 'failed', reason });
        failCurrentTask(reason, { kind: 'environment', skipCLI: true, outputTail: outTail });
        return;
      }
      setPiInvocationState('succeeded');
      // End of turn: compare the forge against the dispatch state before the
      // claim is released. All three outcomes release; the reason is recorded.
      const headOutcome = endOfTurnHeadOutcome(task, prFinding);
      const headSummary = headCheckSummary(headOutcome);
      const releaseReason = headOutcome && headOutcome.status === 'moved'
        ? 'head_pushed'
        : (headOutcome && headOutcome.status === 'unchanged' ? 'no_head' : 'head_unknown');
      const headSha = headOutcome && headOutcome.status === 'moved' ? headOutcome.to : '';
      console.log(`Headless task ${task.task_id} completed (exit 0) — head check: ${headSummary} (release_reason=${releaseReason})`);
      writeHeadlessStatus(HEADLESS_STATE_DONE, { task_id: task.task_id, task_gen: task.task_gen, result: 'completed', pr_url: prURL, head_sha: headSha, release_reason: releaseReason });
      // #7924: the label goes on with the task credential, so it must be
      // applied BEFORE stopAgentForTaskExit drops it below.
      if (noWork && noWork.verdict === HIVE_VERDICT_BLOCKED) markIssueBlocked(task, noWork.reason);
      if (noWork && noWork.needsDecision) markIssueNeedsDecision(task, noWork.reason);
      if (isAlreadyDoneNoWork(noWork)) markIssueAlreadyDone(task, noWork.reason);
      // #5353: the one-shot child has already exited (this callback is its
      // exit), so there is no process to stop — but the task-scoped token it
      // was given stays valid for the rest of wsTokenTTL. Drop it with the
      // task, so a credential never outlives the assignment it belongs to.
      stopAgentForTaskExit();
      send({ type: 'task_complete', seq: nextSeq(), task_id: task.task_id, task_gen: task.task_gen, result: 'completed', summary: `Headless one-shot invocation exited 0\n\nHead check: ${headSummary}`, tmux_output: outTail, pr_url: prURL, head_sha: headSha || undefined, release_reason: releaseReason, ...verdictWireFields(noWork), ...idleReasonWireFields({ kind: task.kind, prURL, noWork, verdict: detectHiveVerdict(outTail, HIVE_VERDICT_TOKENS) }), ...effectiveSelectionFields(), ...modelSourceFields(), ...usageFields() });
      currentTask = null;
      currentTaskStartedAt = null;
      writeRelayStatus();
      releaseQuotaPoolReservation();
      taskAssignedAt = 0;
      tasksCompletedCount++;
      noteTaskFinishedForQuotaFallback();
      writeHeadlessStatus(HEADLESS_STATE_WAITING);
      if (STANDBY_MODE) {
        console.log('Standby mode: headless task complete; remaining connected without requesting ordinary work');
      } else {
        requestWork(hubs[activeHubIndex], 'headless_task_complete');
      }
    });
  };
  headlessChild.on('close', (code, signal) => onHeadlessClose(code, signal));
}

// A tmux pane can be left in bash's PS2 continuation state ("> ") when task
// text is typed into a bare shell — the prompt contains literal apostrophes
// (e.g. 'gh repo fork ... --clone=false'), so bash's readline sees an
// unbalanced quote and swallows everything typed afterwards, including the
// relaunch command (issue #2203). Clear the line before relaunching.
function recoverWedgedShell() {
  try {
    execSync(`tmux send-keys -t ${TMUX_SESSION} C-c`, { timeout: 15000 });
    execSync(`tmux send-keys -t ${TMUX_SESSION} C-u`, { timeout: 15000 });
    execSync(`tmux send-keys -t ${TMUX_SESSION} Enter`, { timeout: 15000 });
  } catch (_) {}
}

// quitLiveCLI stops an agent CLI that is STILL RUNNING in the pane, so the
// pane falls back to a shell and a subsequent relaunch types its command at a
// shell prompt rather than into the CLI as a chat message.
//
// Why two Ctrl-Cs and not one: recoverWedgedShell() above sends a single C-c,
// which is right for its case (a DEAD CLI leaving a wedged bash PS2 prompt).
// For a LIVE agent CLI, one C-c only cancels the current turn — claude, codex
// and agy all stay running — so the relaunch command that follows is delivered
// to the CLI as a prompt. That is exactly the #2203 wedge shape. The second
// C-c, with the same delays the memory-cleanup restart path has used since
// #2596, is what actually exits the CLI.
//
// #6776/#7733: pi and omp do NOT reliably terminate on C-c. After this
// sequence their process can still be the pane's foreground program, and
// `relaunchCLI()` would type its launch command into the live TUI as a chat
// prompt. Verify the pane has fallen back to a shell; if not, force the
// foreground process down with `tmux respawn-pane -k` before relaunching.
// Backends that exit cleanly still avoid respawn-pane because the shell check
// succeeds first.
//
// Best-effort by design: if tmux is unreachable the caller is already on a
// failure path, and a relaunch that lands badly is recovered by the
// armCLIReadyWait() contract rather than by anything here.
function quitLiveCLI() {
  try {
    execSync(`tmux send-keys -t ${TMUX_SESSION} C-c`, { timeout: TMUX_COMMAND_TIMEOUT_MS });
    sleepMs(LIVE_CLI_FIRST_INTERRUPT_DELAY_MS);
    execSync(`tmux send-keys -t ${TMUX_SESSION} C-c`, { timeout: TMUX_COMMAND_TIMEOUT_MS });
    sleepMs(LIVE_CLI_SECOND_INTERRUPT_DELAY_MS);

    // A backend that absorbed both interrupts is still the pane foreground
    // program. Relaunching now would type the shell launch line into the live
    // TUI as a prompt (#7733). Wait for the pane to become a shell, then
    // escalate to tmux respawn-pane -k if it does not.
    if (!waitForPaneShell(LIVE_CLI_SHELL_WAIT_TIMEOUT_MS)) {
      execSync(`tmux respawn-pane -k -t ${TMUX_SESSION}`, { timeout: TMUX_COMMAND_TIMEOUT_MS });
      sleepMs(LIVE_CLI_RESPAWN_SETTLE_MS);
      waitForPaneShell(LIVE_CLI_SHELL_WAIT_TIMEOUT_MS);
    }
  } catch (_) {}
}

// capturePaneText returns the current pane contents, or "" if tmux can't be
// reached. Extracted so the readiness classifier and the blocking-prompt
// dismissal can look at the SAME text without capturing twice, and so the
// dismissal can see WHICH prompt is on screen rather than re-deriving it from
// a state enum that has already thrown that detail away.
// Shell names that mean the pane fell back to a prompt — i.e. whatever the
// relay launched is no longer the pane's foreground program.
const PANE_SHELL_COMMANDS = new Set(['bash', 'sh', 'zsh', 'fish', 'dash', 'ksh', 'ash', 'tcsh', 'csh']);

// How many consecutive shell readings (one per progress tick) are required
// before the CLI is declared gone. One is not enough: a tool call can briefly
// put a shell in the pane's foreground while the CLI is very much alive.
const CLI_GONE_CONFIRMATIONS = 2;
let consecutiveShellReadings = 0;

// paneForegroundCommand asks tmux what the pane is actually RUNNING. Empty when
// tmux cannot answer (session gone, tmux missing) — an unknown, never a death.
function paneForegroundCommand() {
  if (PANE_HOST === 'herdr') {
    // Fail closed: an unreadable foreground reports as a shell, so the send
    // gate blocks typing and the death probe can confirm a relaunch instead
    // of typing task text into whatever owns the pane.
    try {
      const info = JSON.parse(herdrPaneExec(['process-info', herdrPaneId()]));
      const procs = info && info.result && info.result.process_info && info.result.process_info.foreground_processes;
      const fg = Array.isArray(procs) && procs[0] ? (procs[0].name || procs[0].cmdline || '') : '';
      const base = String(fg).split('/').pop().trim();
      return base || 'sh';
    } catch (_) {
      return 'sh';
    }
  }
  try {
    return execSync(
      `tmux display-message -p -t ${TMUX_SESSION} '#{pane_current_command}' 2>/dev/null`,
      { encoding: 'utf8', timeout: TMUX_COMMAND_TIMEOUT_MS }
    ).toString().trim();
  } catch (_) {
    return '';
  }
}

function paneCommandIsShell(command) {
  return !!command && PANE_SHELL_COMMANDS.has(command);
}

function waitForPaneShell(timeoutMs) {
  const attempts = Math.max(1, Math.ceil(timeoutMs / LIVE_CLI_SHELL_WAIT_POLL_MS));
  for (let i = 0; i < attempts; i++) {
    if (paneCommandIsShell(paneForegroundCommand())) return true;
    if (i < attempts - 1) sleepMs(LIVE_CLI_SHELL_WAIT_POLL_MS);
  }
  return false;
}

// cliProcessLooksGone reports whether the agent CLI has left the pane.
//
// It replaces a substring scan of the WHOLE process table:
//
//   procs.includes(BACKEND) || procs.includes('claude') || procs.includes('copilot') || …
//
// which could not do this job. Two independent defects, both observed live:
//
//  1. The relay's own machinery carries the backend's name. For agy the
//     launcher (`just contribute-hive agy local`) and the tmux session itself
//     (`tmux attach -t hive-agy-5b4f`) both contain "agy", so the probe was
//     pinned alive no matter what happened to the CLI.
//  2. The other CLI names were OR'd in unconditionally, whatever BACKEND was.
//     Any contributor with Claude Code running — i.e. most of them — reported
//     a live CLI for every backend, forever.
//
// With the probe stuck true the relay never relaunched a dead CLI, cliReady
// stayed latched, and task prompts were typed into a bare shell: exactly the
// #2203 bug-2 wedge the send gate exists to prevent.
//
// The pane's own foreground command answers the real question, and it cannot be
// confused by anything outside the pane. Two consecutive readings are required
// so that a tool call which briefly fronts a shell does not read as a death —
// the expensive mistake, since it restarts a CLI that is working. A CLI that
// really exited leaves the pane at a prompt permanently, so it still trips on
// the following tick; the stall backstop in progressTick is the second net.
//
// Note the pane TEXT is deliberately not consulted: a CLI that dies leaves its
// last frame on screen, ready-chrome and all, so requiring that chrome to be
// gone would re-introduce exactly the blindness this replaces.
function probeCLIPresence() {
  const fg = paneForegroundCommand();
  const isShell = paneCommandIsShell(fg);
  if (!isShell) {
    consecutiveShellReadings = 0;
  } else {
    consecutiveShellReadings++;
  }
  return { isShell, gone: isShell && consecutiveShellReadings >= CLI_GONE_CONFIRMATIONS };
}

function cliProcessLooksGone() {
  return probeCLIPresence().gone;
}

// paneIsRunningShell answers "is the pane at a prompt RIGHT NOW", without
// touching the confirmation counter. Used by the send gate, where one reading
// is enough: typing a prompt into a shell is never right, and the cost of
// waiting a tick when we are wrong is nil.
function paneIsRunningShell() {
  const fg = paneForegroundCommand();
  return paneCommandIsShell(fg);
}

function capturePaneText() {
  if (PANE_HOST === 'herdr') {
    try {
      return herdrPaneExec(['read', herdrPaneId(), '--source', 'visible']).toString();
    } catch (_) {
      return '';
    }
  }
  try {
    return execSync(
      `tmux capture-pane -t ${TMUX_SESSION} -p 2>/dev/null`,
      { encoding: 'utf8', timeout: 15000 }
    ).toString();
  } catch (_) {
    return '';
  }
}

// blockingPromptKey returns the keystroke that dismisses whatever modal prompt
// is on screen, or null meaning "a bare Enter is the right answer". Thin
// wrapper over the pure classifier (bin/lib/pane-classifier.js), bound to this
// relay's BACKEND.
function blockingPromptKey(text) {
  return classifyBlockingPromptKey(text, BACKEND);
}

// getCLIState captures the pane and hands it to the pure readiness classifier
// (classifyReadiness in bin/lib/pane-classifier.js). Kept as the one place
// that couples the CAPTURE (tmux) to the CLASSIFICATION (pure).
// The last disabled-credential cause the omp gate below logged, so a poll
// that finds the same one every CLI_READY_POLL_MS says it once.
let ompBlockedCauseLogged = '';
// The pane text getCLIState() last classified ('' when the capture failed),
// so waitForCLI() can ask a second question of the same frame without
// capturing it again.
let lastCLIStateText = '';

function getCLIState() {
  lastCLIStateText = '';
  try {
    const text = capturePaneText();
    lastCLIStateText = text;
    const state = classifyReadiness(text, BACKEND);
    if (state === 'quota-exhausted') enterQuotaHold(paneQuotaExhaustion(text));
    // omp could not use its configured default and said what it runs
    // instead: report that model, not config.yml's (detectOmpSelection).
    if (BACKEND === 'omp') noteOmpDefaultFallback(text);
    // #7922: an omp whose configured provider credential is DISABLED draws
    // exactly the chrome a ready one does — it has already, silently, picked
    // some other provider's model (the incident: `qwen3-coder:30b` in the
    // footer, `claude-sonnet-5` reported to the hub). The pane cannot tell
    // the two apart; the credential store can. Withhold `ready`, as for a
    // login prompt: the remedy is the same sign-in, on the host in
    // container mode, and the login banner names it.
    if (state === 'ready' && BACKEND === 'omp') {
      const blocked = ompConfiguredProviderBlocked();
      if (blocked) {
        if (ompBlockedCauseLogged !== blocked.cause) {
          ompBlockedCauseLogged = blocked.cause;
          console.log(`omp is configured for ${blocked.model}, but the stored ${blocked.provider} credential is disabled: ${blocked.cause}`);
          console.log(`omp would run some other provider's model in its place without saying so, so this relay is not advertising ready. Sign in to ${blocked.provider} again where omp's credential store lives (on the host, for container mode: run omp, then /login) and restart.`);
        }
        return 'needs-login';
      }
    }
    return state;
  } catch (_) {
    return 'starting';
  }
}

// BACKEND_LOGIN_HELP says what a blocked pane actually needs, per backend.
//
// getCLIState() can return 'needs-login' for five backends -- claude, copilot,
// gemini, bob and agy -- and the banner below used to be one hardcoded block
// announcing "Claude Code needs authentication" and "Then type: /login" for all
// of them (#6437). Four fifths of the time that named the wrong product and
// gave an instruction that cannot work.
//
// bob is the clearest case and the reason this is a table rather than a
// substituted product name: its needs-login patterns are the Bob-Shell API-key
// prompt, and the fix is an environment variable the Justfile already fails
// fast on -- attaching to the pane and typing anything cannot resolve it. The
// remedy is per-backend, not just the name.
const BACKEND_LOGIN_HELP = {
  claude: {
    product: 'Claude Code',
    steps: (attach) => [
      'In another terminal, run:',
      `  ${attach}`,
      'Then type: /login',
      'Complete the login, then press Ctrl-B D to detach.',
    ],
  },
  copilot: {
    product: 'GitHub Copilot CLI',
    steps: (attach) => [
      'In another terminal, run:',
      `  ${attach}`,
      'Then run: copilot login   (or: gh auth login)',
      'Complete the login, then press Ctrl-B D to detach.',
    ],
  },
  gemini: {
    product: 'Gemini CLI',
    steps: (attach) => [
      'In another terminal, run:',
      `  ${attach}`,
      'Then complete the sign-in the CLI prompts for.',
      'When it is done, press Ctrl-B D to detach.',
    ],
  },
  agy: {
    product: 'Antigravity (agy)',
    // #23921: a host agy signed in through the OS keyring ("ChainedAuth:
    // authenticated via keyring", no credential file under ~/.gemini) works
    // standalone on the host but cannot be reused here — the contributor
    // container deliberately never mounts the host keyring or its socket.
    // Say so at the banner instead of leaving a working host login looking
    // like a broken one, and say the in-container sign-in is disposable:
    // it lives in the staged home and dies with the container, so
    // re-authentication next run is expected, not a silent loss.
    steps: (attach) => [
      'In another terminal, run:',
      `  ${attach}`,
      'Then complete the Antigravity sign-in the CLI prompts for.',
      'A host agy login backed by the OS keyring does not carry into this',
      'container: the host keyring/socket is deliberately never mounted, so',
      'copying ~/.gemini cannot transfer a keyring-backed sign-in (#23921).',
      'The sign-in completed here lasts only for this container run; expect',
      'to sign in again when the next container starts.',
      'When it is done, press Ctrl-B D to detach.',
    ],
    waiting: `Waiting for login to complete — this wait expires after ${Math.round(CLI_READY_TIMEOUT_MS / 60000)} minutes (failing any assigned task), then the relay waits again; finishing sign-in in the pane is what brings the relay up.`,
  },
  omp: {
    product: 'Oh My Pi',
    // omp's setup wizard offers a paste flow ("Paste the authorization code
    // (or full redirect URL)"), so a browser on the HOST is enough to finish
    // a sign-in inside a container. What that sign-in cannot do is persist:
    // container mode writes to a throwaway copy of ~/.omp (#7678), so the
    // lasting fix is to sign in on the host once, where contribute-hive
    // stages it from.
    steps: (attach) => [
      'In another terminal, run:',
      `  ${attach}`,
      'Complete the provider sign-in OMP prompts for (open its login URL in a browser',
      'here and paste the code back into the pane), then press Ctrl-B D to detach.',
      'In container mode that sign-in lasts only for this run; to keep it, sign in',
      'on the host once (run: omp) and restart with just contribute-hive omp.',
    ],
  },
  bob: {
    product: 'bob (Bob-Shell)',
    // No attach step: bob takes an API key from the environment, so there is
    // nothing a human can type into the pane that fixes this.
    steps: () => [
      'bob authenticates with an API key, not an interactive login.',
      'Stop the relay, set the key, and start it again:',
      '  export BOB_API_KEY=<your-bob-api-key>',
      '  just contribute-hive bob',
    ],
    // The generic closing line would be a lie here: no login is coming, and the
    // readiness wait will simply expire. Say what will actually happen.
    waiting: 'Until then this relay will wait, and time out.',
  },
};

// loginBannerLines returns the banner's content lines for a backend. Pure, so
// the per-backend text is table-testable without driving waitForCLI().
function loginBannerLines(backend, attach) {
  const help = BACKEND_LOGIN_HELP[backend];
  if (!help) {
    // An unknown backend still gets an honest banner rather than another
    // backend's instructions.
    return [
      `The ${backend} CLI needs authentication.`,
      'In another terminal, run:',
      `  ${attach}`,
      'Complete the sign-in it prompts for, then press Ctrl-B D to detach.',
      'Waiting for login to complete...',
    ];
  }
  return [
    `${help.product} needs authentication.`,
    ...help.steps(attach),
    help.waiting || 'Waiting for login to complete...',
  ];
}

// renderBoxedBanner draws lines in a box sized to its content.
//
// The old block used a fixed-width box with hand-padded borders, and printed
// ATTACH_COMMAND on a line with no closing bar -- so any attach command longer
// than the box (every container-mode one, which carries a runtime, a container
// name and a session name) broke the border (#6437).
function renderBoxedBanner(lines) {
  const width = Math.max(...lines.map((l) => l.length));
  const rule = '\u2550'.repeat(width + 2);
  return [`\u2554${rule}\u2557`]
    .concat(lines.map((l) => `\u2551 ${l.padEnd(width)} \u2551`))
    .concat([`\u255a${rule}\u255d`]);
}

// ── The tmux session itself can disappear (hivecommons/hive#7863) ────────────
//
// capturePaneText() returns '' when `tmux capture-pane` fails for ANY reason,
// and the readiness classifier reads '' as `starting`. So when the whole tmux
// server was gone — an operator's attached client ended the pane's shell in
// the ~1 s window between the CLI exiting and the relaunch being typed — the
// relay saw a CLI that was forever "starting": it accepted a task, renewed its
// lease every tick for the full CLI_READY_TIMEOUT_MS (10 min), then failed it
// as `environment` and sat idle until a human restarted it. Nothing in the
// relay asked whether the session existed, and nothing could recreate it.
//
// tmuxSessionMissing() asks. recreateTmuxSession() rebuilds the session the
// entrypoint would have — same name, same geometry (bin/contributor-agent.sh),
// same cwd the launch command cds into — so the normal launch/readiness path
// can resume. Both are best-effort probes on the readiness poll, so a failure
// here is reported and retried on the next poll rather than thrown.
const TMUX_SESSION_GEOMETRY = '-x 200 -y 50';

// 'present', 'gone', or 'unresponsive' (the probe itself timed out, so a
// hung tmux server cannot be told apart from a dead one by its exit status).
function probeTmuxSession() {
  if (PANE_HOST === 'herdr') {
    try {
      herdrPaneExec(['get', herdrPaneId()]);
      return 'present';
    } catch (_) {
      return 'gone';
    }
  }
  try {
    execSync(`tmux has-session -t ${TMUX_SESSION} 2>/dev/null`, { timeout: TMUX_COMMAND_TIMEOUT_MS });
    return 'present';
  } catch (e) {
    return (e && (e.code === 'ETIMEDOUT' || e.signal === 'SIGTERM')) ? 'unresponsive' : 'gone';
  }
}

function tmuxSessionMissing() {
  return probeTmuxSession() === 'gone';
}

function recreateTmuxSession() {
  const cwd = AGENT_CWD || process.cwd();
  // A reused server may still have the old variables in its global environment.
  const mask = RELAY_ONLY_ENV.map(name => `-e ${name}=`).join(' ');
  try {
    execSync(`tmux new-session -d -s ${TMUX_SESSION} ${TMUX_SESSION_GEOMETRY}${cwd ? ` -c ${shellQuote(cwd)}` : ''} ${mask}`,
      { timeout: TMUX_COMMAND_TIMEOUT_MS, env: agentChildEnv() });
    for (const name of RELAY_ONLY_ENV) {
      execSync(`tmux set-environment -gu ${name}`, { timeout: TMUX_COMMAND_TIMEOUT_MS, env: agentChildEnv() });
    }
    return true;
  } catch (e) {
    const message = e && e.message ? e.message : String(e);
    // `duplicate session` means the session is ALIVE: the probe that sent us
    // here lost a race with a slow server, it did not see the session die.
    // Report that distinctly ('present') so the caller does not announce a
    // failure or hand the task back — and does not type a second launch
    // command into a CLI that is already running.
    if (/duplicate session/i.test(message)) return 'present';
    console.error(`Could not recreate tmux session '${TMUX_SESSION}' (requires tmux 3.2+ for environment masking): ${message}`);
    return false;
  }
}

// typeLaunchCommand types the CLI launch into the pane. Shared by relaunchCLI()
// and the #7863 session-recreate path, which must NOT go through relaunchCLI():
// that re-arms armCLIReadyWait(), and the recreate runs from inside the wait
// that is already armed.
function typeLaunchCommand() {
  const launchCmd = buildLaunchCommand();
  if (PANE_HOST === 'herdr') {
    paneSendText(launchCommandWithCwd(launchCmd));
    paneSendKeys('Enter');
    return launchCmd;
  }
  execSync(`tmux send-keys -t ${TMUX_SESSION} ${shellQuote(launchCommandWithCwd(launchCmd))} Enter`, { timeout: 15000 });
  return launchCmd;
}

// Bounds the onboarding auto-dismiss loop so a dialog that never clears (or a
// CLI that exited back to a shell) fails loudly instead of looping forever.
const MAX_ONBOARDING_DISMISS_ATTEMPTS = 8;

// ── Claude Code's Bypass Permissions consent (hivecommons/hive#19049) ──────
//
// The contributor container launches claude with --dangerously-skip-permissions
// / --permission-mode bypassPermissions, so a first start with no
// skipDangerousModePermissionPrompt in the user settings draws a consent
// dialog whose DEFAULT selection is "No, exit". contributor-agent.sh seeds the
// setting so it normally never appears; this is the fallback for when it does.
//
// Down and Enter are separate tmux sends with a pause between them: Claude's
// TUI redraws the selection between keystrokes, and Enter arriving in the same
// burst as Down can land before the cursor has moved. Enter is only sent once
// the pane confirms the cursor is on "Yes, I accept"; a selection that did not
// move is left alone for the next poll, because Enter on "No, exit" is exactly
// the bug (Claude exits to the shell).
const CLAUDE_CONSENT_KEY_DELAY_MS = 800;
// How many times the relay relaunches claude after it exited at the consent
// prompt before it stops and leaves the reason on the status for the operator.
const CLAUDE_CONSENT_EXIT_RELAUNCH_MAX = 3;
const CLAUDE_EXITED_AT_PERMISSIONS_REASON = 'Claude exited at the permissions prompt';
let claudeConsentShellReadings = 0;
let claudeConsentGaveUp = false;
let claudeConsentRelaunches = 0;
function cliNotReadySuffix() {
  return cliNotReadyReason ? ` [${cliNotReadyReason}]` : '';
}

// needsLoginTimeoutApplies gates the needs-login readiness timeout: only
// agy expires. Every other backend's needs-login is an operator-interactive
// login (claude/codex/copilot/omp/...) that a human may legitimately take
// longer than CLI_READY_TIMEOUT_MS to complete; expiring it would turn
// armCLIReadyWait()'s catch into failCurrentTask(... environment ...) for
// a working operator. Agy is different: its pane blocks on a sign-in the
// container can never receive from a keyring-backed host login (#23921),
// so one wait sitting forever says nothing new — expiring each wait at
// least names the limitation and fails any assigned task promptly. The
// catch in armCLIReadyWait() re-arms a fresh wait either way, so the
// relay-level wait is still unbounded; only the per-cycle wait expires.
function needsLoginTimeoutApplies(backend) {
  return backend === 'agy';
}

// needsLoginTimeoutMessage is the rejection reason when an agy pane stays
// at needs-login past CLI_READY_TIMEOUT_MS (#23921). Agy gets the keyring
// explanation in the message itself, because the operator who needs it is
// the one reading this log line after the wait.
function needsLoginTimeoutMessage(backend) {
  if (backend === 'agy') {
    return `Antigravity (agy) needs authentication: no sign-in completed within ${Math.round(CLI_READY_TIMEOUT_MS / 60000)} minutes. ` +
      'A host agy sign-in backed by the OS keyring is not available inside the contributor container ' +
      '(the host keyring/socket is deliberately never mounted, #23921), so a working host login does not transfer. ' +
      'Sign in inside the container by attaching to the pane; that sign-in lasts only for this container run, ' +
      'and re-authentication is expected on the next run.';
  }
  return `CLI did not become ready within timeout${cliNotReadySuffix()}`;
}

function setCLINotReadyReason(reason) {
  if (cliNotReadyReason === reason) return;
  cliNotReadyReason = reason;
  writeRelayStatus();
}

// A pane that stays at 'starting' while paneLooksBlockedOnHuman() sees a menu
// or question is a CLI dialog the readiness classifier does not know
// (hivecommons/hive#22725: Claude's fullscreen-renderer upsell sat there
// silently, cli_reason null, until a human happened to attach). After this
// many consecutive such polls the wait gets a reason naming the attach
// command, so the status file and log say why. No keys are sent: answering an
// unknown dialog blind could pick anything.
const UNRECOGNISED_DIALOG_CONFIRM_TICKS = 3;
function unrecognisedDialogReason() {
  return `${BACKEND} is showing a dialog the relay does not recognise; attach and answer it: ${ATTACH_COMMAND}`;
}

// answerClaudeBypassConsent answers the consent dialog if it is on screen.
// Returns true when the dialog was present (whatever came of the answer), so
// the caller skips the rest of this poll.
function answerClaudeBypassConsent() {
  if (!isClaudeFamilyBackend()) return false;
  // A shell pane can still show the dialog's last frame above the prompt;
  // keys sent to the shell would recall and run history.
  if (paneIsRunningShell()) return false;
  const consent = claudeBypassConsent(capturePaneText());
  if (!consent.present) return false;
  try {
    if (!consent.acceptSelected) {
      console.log('Claude is asking to confirm Bypass Permissions mode ("No, exit" is the default); selecting "Yes, I accept"...');
      execSync(`tmux send-keys -t ${TMUX_SESSION} Down`, { timeout: TMUX_COMMAND_TIMEOUT_MS });
      sleepMs(CLAUDE_CONSENT_KEY_DELAY_MS);
      if (!claudeBypassConsent(capturePaneText()).acceptSelected) {
        console.log('The selection did not move to "Yes, I accept"; not pressing Enter (it would exit Claude). Retrying on the next poll.');
        return true;
      }
    }
    execSync(`tmux send-keys -t ${TMUX_SESSION} Enter`, { timeout: TMUX_COMMAND_TIMEOUT_MS });
  } catch (_) {}
  return true;
}

// handleClaudeExitedAtConsent notices that claude answered the consent dialog
// and then left the pane (declined, or crashed), and relaunches it a bounded
// number of times. Returns 'relaunched', 'gave-up', or null when it does not
// apply. Typing the launch line directly (not relaunchCLI) mirrors the
// #7863 recreate path: this runs inside the readiness wait that is armed.
function handleClaudeExitedAtConsent() {
  if (!isClaudeFamilyBackend() || claudeConsentGaveUp) return null;
  // The pane is a shell that still shows the dialog's last frame: claude left
  // at the prompt. It does not matter whether this poll ever saw the dialog
  // live (the container's own startup loop may have answered it first).
  const atConsentFrame = paneIsRunningShell() && claudeBypassConsent(capturePaneText()).present;
  claudeConsentShellReadings = atConsentFrame ? claudeConsentShellReadings + 1 : 0;
  if (claudeConsentShellReadings < CLI_GONE_CONFIRMATIONS) return null;
  claudeConsentShellReadings = 0;
  if (claudeConsentRelaunches >= CLAUDE_CONSENT_EXIT_RELAUNCH_MAX) {
    setCLINotReadyReason(`${CLAUDE_EXITED_AT_PERMISSIONS_REASON}; gave up after ${CLAUDE_CONSENT_EXIT_RELAUNCH_MAX} relaunches. Attach and accept the prompt, or add "skipDangerousModePermissionPrompt": true to ~/.claude/settings.json`);
    console.error(`${CLAUDE_EXITED_AT_PERMISSIONS_REASON} ${CLAUDE_CONSENT_EXIT_RELAUNCH_MAX + 1} times; not relaunching again.${cliNotReadySuffix()}`);
    claudeConsentGaveUp = true;
    return 'gave-up';
  }
  claudeConsentRelaunches++;
  setCLINotReadyReason(`${CLAUDE_EXITED_AT_PERMISSIONS_REASON}; relaunching (${claudeConsentRelaunches}/${CLAUDE_CONSENT_EXIT_RELAUNCH_MAX})`);
  console.error(`${CLAUDE_EXITED_AT_PERMISSIONS_REASON}; relaunching (${claudeConsentRelaunches}/${CLAUDE_CONSENT_EXIT_RELAUNCH_MAX}).`);
  try {
    // Wipe the dialog's last frame first, so the fresh claude's pane is not
    // mistaken for the dialog still being on screen.
    execSync(`tmux send-keys -t ${TMUX_SESSION} C-l`, { timeout: TMUX_COMMAND_TIMEOUT_MS });
    execSync(`tmux clear-history -t ${TMUX_SESSION}`, { timeout: TMUX_COMMAND_TIMEOUT_MS });
    typeLaunchCommand();
  } catch (e) {
    console.error(`Could not relaunch claude: ${e && e.message ? e.message : e}`);
  }
  return 'relaunched';
}

// >0 while stopAgentForTaskExit() is on the stack: the caller owns the task
// exit, so the readiness poll's synchronous first check must not fail the task
// itself (#24851).
let taskExitDepth = 0;

function waitForCLI() {
  let loginMessageShown = false;
  let dismissAttempts = 0;
  let relaunchedAfterExit = false;
  let needsLoginTicks = 0;
  let unrecognisedDialogTicks = 0;
  // Say the "probe timed out, not gone" line once per run of unresponsive
  // polls, not every CLI_READY_POLL_MS.
  let sessionUnresponsiveLogged = false;
  return new Promise((resolve, reject) => {
    const start = Date.now();
    // Tests find this poll by its name (readinessPolls24847); keep it `check`.
    const check = () => {
      // #7863: a missing SESSION is a hard condition, not `starting`. Handle it
      // before classifying the (necessarily empty) capture.
      //
      // #24851 follow-up: an UNRESPONSIVE probe (has-session itself timed out
      // under load) is not a missing session. Treating the two alike made the
      // relay claim a live session "no longer exists", try to recreate it, hit
      // `duplicate session`, and repeat that pair every poll forever — a task
      // held with nothing in the log. Wait for the server instead: the next
      // poll re-probes, and a server that never answers still trips
      // CLI_READY_TIMEOUT_MS below and hands the task back.
      const sessionProbe = probeTmuxSession();
      if (sessionProbe === 'unresponsive' && !sessionUnresponsiveLogged) {
        sessionUnresponsiveLogged = true;
        console.error(`tmux server is unresponsive (has-session timed out) while waiting for the CLI; keeping the session and retrying, not recreating it (#24851).`);
      } else if (sessionProbe !== 'unresponsive') {
        sessionUnresponsiveLogged = false;
      }
      if (sessionProbe === 'gone') {
        console.error(`tmux session '${TMUX_SESSION}' no longer exists — the pane's shell was ended (an attached client closing it, or the server dying). The relay owns the session now: recreating it (#7863).`);
        const recreated = recreateTmuxSession();
        if (recreated === true) {
          try {
            typeLaunchCommand();
            console.error(`Recreated tmux session '${TMUX_SESSION}' and relaunched ${BACKEND}; waiting for it to become ready.`);
          } catch (e) {
            console.error(`Recreated tmux session '${TMUX_SESSION}' but could not type the ${BACKEND} launch: ${e && e.message ? e.message : e}`);
          }
        } else if (recreated === 'present') {
          // The session was there all along. If its pane is still a bare shell
          // this relay owns it and can type the launch; if a CLI is already
          // drawing in it, typing the launch again would land in that CLI's
          // input box, so leave it for the classifier on the next poll.
          let shellPane = false;
          try { shellPane = paneIsRunningShell(); } catch (_) {}
          if (shellPane) {
            try {
              typeLaunchCommand();
              console.error(`tmux session '${TMUX_SESSION}' was present after all; launched ${BACKEND} into its shell pane.`);
            } catch (e) {
              console.error(`tmux session '${TMUX_SESSION}' was present but could not type the ${BACKEND} launch: ${e && e.message ? e.message : e}`);
            }
          }
        } else if (currentTask && taskExitDepth === 0) {
          // taskExitDepth: when this check runs synchronously from inside a
          // task exit (relaunchCLI() arming the poll from stopAgentForTaskExit),
          // that exit already owns the task. Failing it here would re-enter
          // failCurrentTask() with currentTask still set and recurse without
          // bound, or null currentTask under finishCurrentTask() (#24851).
          // The next tick runs after the exit has unwound.
          //
          // The task cannot be worked on this host right now; hand it back at
          // once instead of holding its lease for CLI_READY_TIMEOUT_MS. The
          // poll keeps going so a session an operator recreates by hand — or
          // that the next poll manages to create — is picked up.
          discardPendingTask('the tmux session is gone and could not be recreated');
          failCurrentTask(`tmux session '${TMUX_SESSION}' is gone and could not be recreated`,
            { skipReady: true, skipCLI: true, kind: 'environment', failureReason: 'container_or_toolchain' });
        }
        setTimeout(check, CLI_READY_POLL_MS);
        return;
      }
      if (answerClaudeBypassConsent()) {
        needsLoginTicks = 0;
        setTimeout(check, CLI_READY_POLL_MS);
        return;
      }
      const consentExit = handleClaudeExitedAtConsent();
      if (consentExit === 'relaunched') {
        setTimeout(check, CLI_READY_POLL_MS);
        return;
      }
      if (consentExit === 'gave-up') {
        reject(new Error(cliNotReadyReason));
        return;
      }
      const state = getCLIState();
      if (state === 'ready') {
        claudeConsentRelaunches = 0;
        claudeConsentGaveUp = false;
        setCLINotReadyReason(null);
        if (loginMessageShown) {
          console.log('CLI authentication prompt cleared; continuing.');
        }
        console.log('CLI ready — accepting tasks');
        resolve();
      } else if (state === 'quota-exhausted') {
        if (currentTask) reject(new Error(`provider quota exhausted: ${quotaHoldReason}`));
        else setTimeout(check, CLI_READY_POLL_MS);
      } else if (state === 'onboarding') {
        needsLoginTicks = 0;
        if (paneIsRunningShell()) {
          // The dismissal ended the CLI (e.g. "No, exit"); Enter into a bare shell helps nothing.
          if (relaunchedAfterExit) {
            reject(new Error(`${BACKEND} exited during onboarding twice and the pane is back at a shell prompt. Trust the folder manually once (run \`${BACKEND}\` in ${AGENT_CWD || 'the agent cwd'} and accept the trust prompt), then restart the relay.`));
            return;
          }
          relaunchedAfterExit = true;
          console.error(`${BACKEND} exited during onboarding (pane is at a shell prompt) — relaunching once.`);
          try { typeLaunchCommand(); } catch (_) {}
          setTimeout(check, CLI_READY_POLL_MS);
          return;
        }
        if (++dismissAttempts > MAX_ONBOARDING_DISMISS_ATTEMPTS) {
          reject(new Error(`Trust/onboarding dialog did not clear after ${MAX_ONBOARDING_DISMISS_ATTEMPTS} auto-dismiss attempts. Workaround: trust the folder manually once (run \`${BACKEND}\` in ${AGENT_CWD || 'the agent cwd'} and choose "Yes, I trust this folder"), then restart the relay.`));
          return;
        }
        // A numbered menu needs its option typed before Enter; a yes/no confirm
        // takes a bare Enter. blockingPromptKey() tells the two apart from the
        // pane text, so this no longer loops uselessly on menu-shaped prompts.
        const key = blockingPromptKey(capturePaneText());
        console.log(`Auto-dismissing trust/onboarding dialog${key ? ` (selecting "${key}")` : ''}...`);
        try {
          if (key) execSync(`tmux send-keys -t ${TMUX_SESSION} ${key} Enter`, { timeout: 15000 });
          else execSync(`tmux send-keys -t ${TMUX_SESSION} Enter`, { timeout: 15000 });
        } catch (_) {}
        setTimeout(check, CLI_READY_POLL_MS);
      } else if (state === 'needs-login') {
        needsLoginTicks++;
        if (!loginMessageShown && needsLoginTicks >= NEEDS_LOGIN_CONFIRM_TICKS) {
          loginMessageShown = true;
          console.log('');
          for (const line of renderBoxedBanner(loginBannerLines(BACKEND, ATTACH_COMMAND))) {
            console.log(line);
          }
          console.log('');
        }
        // #23921: needs-login bypassed CLI_READY_TIMEOUT_MS, so a pane no
        // sign-in could clear (agy with a keyring-backed host login) waited
        // forever in a single wait. Expire this wait for agy only (see
        // needsLoginTimeoutApplies): the catch in armCLIReadyWait() fails
        // any assigned task and re-arms a fresh wait, so the relay keeps
        // waiting across cycles and a sign-in completed later still
        // brings the relay up on a subsequent cycle.
        if (needsLoginTimeoutApplies(BACKEND) && Date.now() - start > CLI_READY_TIMEOUT_MS) {
          reject(new Error(needsLoginTimeoutMessage(BACKEND)));
          return;
        }
        setTimeout(check, CLI_READY_POLL_MS);
      } else if (Date.now() - start > CLI_READY_TIMEOUT_MS) {
        reject(new Error(`CLI did not become ready within timeout${cliNotReadySuffix()}`));
      } else {
        needsLoginTicks = 0;
        const blockedOnHuman = paneLooksBlockedOnHuman(lastCLIStateText);
        unrecognisedDialogTicks = blockedOnHuman ? unrecognisedDialogTicks + 1 : 0;
        if (unrecognisedDialogTicks === UNRECOGNISED_DIALOG_CONFIRM_TICKS) {
          setCLINotReadyReason(unrecognisedDialogReason());
          console.log(`CLI not ready yet${cliNotReadySuffix()}`);
        } else if (!blockedOnHuman && cliNotReadyReason === unrecognisedDialogReason()) {
          setCLINotReadyReason(null);
        }
        setTimeout(check, CLI_READY_POLL_MS);
      }
    };
    check();
  });
}

let cliReady = false;
let pendingTask = null;
// The task_id the queued prompt belongs to (hivecommons/hive#7779), stamped
// from currentTask when the prompt is queued. A queued prompt is only ever a
// task's prompt, and it must die with that task: a revoke or failure that
// lands while the CLI is still coming up used to leave the prompt in the queue,
// and the readiness callback then typed it into the fresh CLI — the agent
// started working an issue the hub had already taken back and possibly handed
// to someone else, while currentTask said the relay held nothing. Every
// task-exit path now discards the queue, and flushPendingTask() refuses to type
// a prompt whose owner is not the task the relay currently holds.
let pendingTaskId = null;
// The primary task's prompt that a fix-pr interrupt displaced from the queue
// before it ever reached the agent (#22997): { text, taskId } or null. The
// queue holds one prompt, so an interrupt arriving while the primary prompt
// waits for CLI readiness (e.g. across the periodic memory-cleanup restart)
// replaced it, and the agent was later told to "resume" a task it was never
// given. settlePreemptingFix() delivers it in place of the resume line; it
// dies with its task exactly as the queue does (discardPendingTask).
let displacedPrimaryPrompt = null;
// True once a CLI-readiness wait has timed out and we handed its task back.
// Used so the eventual recovery re-advertises availability to the hub, which
// we deliberately withheld at failure time (see armCLIReadyWait).
let cliReadyFailed = false;

// False until the CURRENT task's prompt actually reached the pane
// (kubestellar/hive#5650). tmuxSendKeys() queues rather than types whenever the
// CLI is not confirmed ready or the pane has fallen back to a shell, and a task
// whose prompt is still queued has told the agent nothing — so nothing on the
// pane is evidence about it. progressTick() consults this before judging.
let taskPromptDelivered = false;

// The HIVE_VERDICT: line already on the pane when the current task's prompt was
// typed into it, or null when the pane held none (kubestellar/hive#5650).
//
// The relay drives ONE long-lived CLI, so a new task starts against a pane that
// still shows the previous task's finished transcript — including its
// "HIVE_VERDICT: complete — ..." line. detectCompletionVerdict() has no notion
// of which task a verdict belongs to, so progressTick() read that line and
// booked the NEW task completed minutes after assigning it, with no PR and the
// issue untouched. Remembering the line that was already there is what makes
// the verdict per-task: a verdict byte-identical to the one present at delivery
// time is, by construction, not this task's statement.
let deliveredVerdictBaseline = null;
// The full wrapped block of that verdict (first line plus its terminal-wrapped
// continuation lines). Two different verdicts can share an identical first
// wrapped line, so the line alone cannot say whose verdict it is. null means
// no block is known and the line alone decides, as before.
let deliveredVerdictBaselineBlock = null;

if (CHECK_ADMISSION) {
  // No pane polling or headless status writes for a read-only preflight.
} else if (CONTRIBUTOR_MODE === MODE_HEADLESS) {
  // Headless mode has no tmux pane to scrape for readiness. Each task spawns
  // its own one-shot CLI process on demand, so there is nothing to "become
  // ready" — the relay is ready to accept work as soon as it authenticates.
  // Fail fast on an unsupported backend so a K8s pod reports a real error at
  // startup instead of accepting a task it can never run.
  cliReady = true;
  if (!headlessSupportsBackend()) {
    console.error(`FATAL: CONTRIBUTOR_MODE=headless but backend '${BACKEND}' has no non-interactive mode. Supported: ${Object.keys(HEADLESS_BACKENDS).join(', ')}`);
    writeHeadlessStatus(HEADLESS_STATE_FAILED, { reason: `unsupported headless backend: ${BACKEND}` });
    if (process.env.HIVE_RELAY_TEST_MODE !== '1') process.exit(1);
  } else {
    console.log(`Headless mode: backend '${BACKEND}' will run one-shot per task (no tmux).`);
    writeHeadlessStatus(HEADLESS_STATE_WAITING);
  }
} else {
  armCLIReadyWait();
}

// armCLIReadyWait waits for the CLI to reach its prompt and, crucially, does
// something sane when it never does.
//
// The old code was `.catch(e => console.error(e.message))`. That silently
// abandoned the task: cliReady stayed false, pendingTask kept holding the
// prompt, and the HUB WAS NEVER TOLD — so from the hub's side this contributor
// was still working on the issue, and the slot stayed held until the hub's own
// timeout eventually revoked it. Any cause of an unresponsive backend (an
// unrecognized modal prompt, a crashed pane, a half-finished login, a hung
// update) produced the same black hole.
//
// Now the task is handed straight back so another contributor can pick it up,
// and the relay keeps waiting rather than declaring itself available: it does
// NOT re-advertise 'ready' until the CLI genuinely reaches its prompt.
// Otherwise it would immediately accept another task it still cannot run and
// churn one task per timeout window forever.
//
// On readiness the relay advertises AT MOST ONCE, and only when three things
// hold: it is idle, the hub it would ask has authenticated it, and no earlier
// `ready` to that hub is still awaiting an answer (hub.readyOutstanding,
// #7732). The third guard is what makes this callback safe to arm from every
// task-exit path. finishCurrentTask()/failCurrentTask() already send `ready`
// themselves and THEN relaunch the CLI, which arms this; with a backend whose
// pane reads ready on the very first waitForCLI() poll (omp sits at its prompt
// after the two Ctrl-Cs), this callback ran before the hub could possibly have
// answered and sent a second `ready` in the same event-loop turn. The hub
// answered the first with an assignment and read the second as the relay
// giving that assignment back (#2545): an abandoned_handback row, a cooldown
// on the fresh task, and a third assignment the relay rejected because it was
// already running the second. The interactive-revoke path had the same shape
// from two sends inside this one callback.
//
// The cases this single condition replaces were all instances of it: the
// startup path (#6655) where auth_ok withheld `ready` because the CLI was
// still coming up; recovery after a readiness failure, where the task was
// handed back with skipReady and nothing has asked since; and the revoke
// path, whose task is gone and whose `ready` was deliberately deferred until
// a fresh CLI was confirmed (#5042). In every one of them a `ready` is owed
// exactly when no other path has sent one — and a `ready` while currentTask
// is set (a hub that pushed work during the relaunch) would hand that work
// back, so idleness is checked here rather than assumed from the path.
// queuePendingTask parks a task prompt for flushPendingTask() to type once the
// CLI is confirmed ready, remembering which task it belongs to (#7779).
function queuePendingTask(text) {
  pendingTask = text;
  pendingTaskId = currentTask ? currentTask.task_id : null;
}

// discardPendingTask drops a queued prompt that must never be typed: the task
// it was for has ended (revoked, failed, completed) or the CLI it was waiting
// on never came up (#7779). Called from every task-exit path, and by
// flushPendingTask() itself when the owner no longer matches.
function discardPendingTask(why) {
  if (displacedPrimaryPrompt) {
    console.log(`Dropping the displaced primary prompt for ${displacedPrimaryPrompt.taskId} — ${why}`);
    displacedPrimaryPrompt = null;
  }
  if (pendingTask === null) return;
  console.log(`Dropping the queued prompt for ${pendingTaskId || 'no task'} — ${why}`);
  pendingTask = null;
  pendingTaskId = null;
}

function armCLIReadyWait() {
  waitForCLI().then(() => {
    cliReady = true;
    cliReadyFailed = false;
    const hub = currentTaskHub();
    if (!currentTask && hub && hub.authenticated) {
      requestWork(hub, 'cli_ready');
    }
    flushPendingTask();
  }).catch(e => {
    cliReadyFailed = true;
    console.error(e.message);
    // Drop the queued prompt first: if the CLI later recovers, flushing a
    // prompt for a task the hub has already reassigned would have this
    // contributor silently working on someone else's issue.
    discardPendingTask('the CLI never became ready');
    if (currentTask) {
      // environment: the agent CLI never reached its prompt on this host.
      // skipCLI: this IS the relaunch path — armCLIReadyWait() re-arms itself
      // below and the pane already has a launch in flight. Quitting and
      // relaunching from here would nest a second launch inside the first
      // (#5353). The credential is still dropped by failCurrentTask.
      failCurrentTask(`CLI never became ready: ${e.message}`, { skipReady: true, skipCLI: true, kind: 'environment', failureReason: 'container_or_toolchain' });
    }
    // Keep waiting. The CLI may still come up (a slow login, an operator
    // attaching to clear a prompt we don't recognize), and when it does the
    // handler above re-advertises availability.
    armCLIReadyWait();
  });
}

const ENTER_COUNT = 3;
const ENTER_DELAY_MS = 300;

function sleepMs(ms) {
  // Tests drive the restart/backoff paths synchronously; a real busy-wait
  // would make the suite take minutes of wall clock for no added coverage.
  if (process.env.HIVE_RELAY_TEST_MODE === '1') return;
  const end = Date.now() + ms;
  while (Date.now() < end) {
    try { execSync(`sleep 0.1`, { timeout: 5000 }); } catch (_) {}
  }
}

// ── Auto-update implementation ──────────────────────────────────────────
//
// The contributor relay can automatically update its own checkout from the
// configured branch (default v6) on launch and periodically at task boundaries.
// Safety rules:
// - Refuse to update if the working tree has local modifications.
// - Named timeout on fetch.
// - Log from-sha and to-sha.
// - On update or re-exec failure, fall back to running the current build with a
//   clear warning rather than exiting.
// - Re-exec must be distinguishable from a crash in the log.
// - Loop guard: if the relay re-execs and finds itself still behind on the same
//   SHA, it logs and stops trying for that SHA.
// - Never run git commands in a directory with uncommitted changes.
// - Never touch the owner's other worktrees.

// Get the repository root directory for the current checkout.
function getRepoRoot() {
  try {
    const root = execFileSync('git', ['rev-parse', '--show-toplevel'], { encoding: 'utf8', timeout: 5000 }).trim();
    return root;
  } catch (e) {
    return null;
  }
}

// Check if the working tree has uncommitted changes.
function hasLocalModifications(repoRoot) {
  try {
    const status = execFileSync('git', ['-C', repoRoot, 'status', '--porcelain'], { encoding: 'utf8', timeout: 5000 }).trim();
    return status.length > 0;
  } catch (e) {
    // If we can't determine, assume there are modifications to be safe.
    return true;
  }
}

// Get the current commit SHA.
function getCurrentSha(repoRoot) {
  try {
    const sha = execFileSync('git', ['-C', repoRoot, 'rev-parse', 'HEAD'], { encoding: 'utf8', timeout: 5000 }).trim();
    return sha;
  } catch (e) {
    return null;
  }
}

// Fetch the remote branch and return the remote HEAD SHA.
function fetchRemoteSha(repoRoot, branch, timeoutMs) {
  try {
    execFileSync('git', ['-C', repoRoot, 'fetch', 'origin', branch], { encoding: 'utf8', timeout: timeoutMs });
    const sha = execFileSync('git', ['-C', repoRoot, 'rev-parse', `origin/${branch}`], { encoding: 'utf8', timeout: 5000 }).trim();
    return sha;
  } catch (e) {
    return null;
  }
}

// ── End of turn with a moved head: the authoritative completion signal ──────
//
// The operator's contract: a task releases its claim and moves on when its
// TURN ENDS, and the head check decides whether work was produced. It is not
// released on a mid-turn push (an agent that commits and keeps committing
// keeps the item until its turn is over), and not on a self-report alone.
//
// Start state is captured from what the hub already handed us:
//   - fix-pr: the head_sha the hub queued for each PR;
//   - issue: any PR the hub linked at dispatch (usually none).
// At end of turn the FORGE is re-read through the hub/App credential — never
// the local checkout — and compared:
//   - fix-pr: a head different from the queued head means a commit landed;
//   - issue: a PR that now exists, or a linked PR whose head moved, is a head.
//
// Three outcomes all release the claim:
//   - moved    -> record `pushed <old> -> <new>`;
//   - unchanged-> record `no head produced` (the case that used to sit for an
//                 hour and then be booked as a silent success);
//   - unknown  -> record `head unknown` (forge unreadable) and release anyway,
//                 once, with no retry loop.
//
// HIVE_VERDICT remains a fallback marker: an agent that finishes by reporting
// instead of pushing still completes. The head comparison is the primary
// check, and the idle-grace heuristic is only how the turn's END is detected —
// it no longer declares success silently.
let taskForgeBaseline = null;

// shortSHA renders a commit id for a log/summary line.
function shortSHA(sha) {
  const s = String(sha || '');
  return s ? s.slice(0, 12) : 'none';
}

// captureTaskForgeBaseline records the observable starting state at dispatch.
function captureTaskForgeBaseline(task) {
  taskForgeBaseline = null;
  if (!task || task.kind === 'eval' || isLocalOnlyTask(task)) return;
  if (task.kind === FIX_PR_KIND) {
    const prs = Array.isArray(task.fix_prs) && task.fix_prs.length
      ? task.fix_prs
      : [{ repo: task.repo, number: task.number, head_sha: task.head_sha }];
    taskForgeBaseline = {
      kind: 'fix-pr',
      prs: prs.filter(p => p && p.repo && p.number).map(p => ({
        repo: p.repo,
        number: p.number,
        head: String(p.head_sha || '').trim().toLowerCase(),
      })),
    };
    return;
  }
  // An issue task: a PR the hub linked at dispatch is the starting state. The
  // hub does not link PRs to issue tasks today, so this is normally null and
  // any PR found at end of turn is new work.
  const linked = typeof task.pr_url === 'string' && /^https:\/\//.test(task.pr_url)
    ? { url: task.pr_url, head: String(task.head_sha || '').trim().toLowerCase() }
    : null;
  taskForgeBaseline = { kind: 'issue', repo: task.repo, number: task.number, pr: linked };
}

// prNumberFromURL reads the pull-request number out of a GitHub URL.
function prNumberFromURL(url) {
  const m = /\/pull\/(\d+)(?:[/?#]|$)/.exec(String(url || ''));
  return m ? Number(m[1]) : 0;
}

// readForgePRHead reads one PR's current head from the forge. Returns
// { head, state, url } or { unknown: true } when the forge cannot be read.
// This is the hub/App-credential view, not the local checkout.
function readForgePRHead(repo, number, task) {
  if (!repo || !number) return { unknown: true };
  if (task && task.forge === 'forgejo') {
    try {
      const pr = forgejoAPI(task, 'GET', `/repos/${task.repo}/pulls/${number}`);
      const head = pr && pr.head && typeof pr.head.sha === 'string' ? pr.head.sha.toLowerCase() : '';
      if (!head) return { unknown: true };
      return { head, state: pr.state, url: pr.html_url || '' };
    } catch (_) {
      return { unknown: true };
    }
  }
  try {
    const raw = execSync(
      `gh pr view ${shellQuote(String(number))} --repo ${shellQuote(repo)} --json headRefOid,state,url`,
      { encoding: 'utf8', timeout: 20000, stdio: ['ignore', 'pipe', 'pipe'] }
    );
    const meta = JSON.parse(raw);
    const head = String(meta.headRefOid || '').trim().toLowerCase();
    if (!head) return { unknown: true };
    return { head, state: meta.state, url: meta.url };
  } catch (_) {
    return { unknown: true };
  }
}

// endOfTurnHeadOutcome compares the task's start state with the forge now.
// Call it ONLY once the turn is over: it is the end-of-turn judgement.
// prFinding is the issue task's resolved PR (resolveTaskPR), if any.
function endOfTurnHeadOutcome(task, prFinding) {
  const base = taskForgeBaseline;
  if (!base) return { status: 'unknown' };
  if (base.kind === 'fix-pr') {
    if (!base.prs || base.prs.length === 0) return { status: 'unknown' };
    let moved = null;
    let unknown = false;
    for (const p of base.prs) {
      const now = readForgePRHead(p.repo, p.number, task);
      if (now.unknown) { unknown = true; continue; }
      // An empty baseline head (the hub queued no head_sha) is not evidence of
      // a push: without a starting point the movement judgement is unknown,
      // not moved, so the release reason stays honest.
      if (!p.head) { unknown = true; continue; }
      if (now.head !== p.head) {
        moved = { from: p.head, to: now.head, repo: p.repo, number: p.number };
      }
    }
    if (moved) return { status: 'moved', ...moved };
    return { status: unknown ? 'unknown' : 'unchanged' };
  }
  // Issue task: an existing linked PR whose head moved, or a PR that now
  // exists (the task opened one), is a moved head.
  if (base.pr) {
    const now = readForgePRHead(base.repo, prNumberFromURL(base.pr.url), task);
    if (now.unknown) return { status: 'unknown' };
    // No baseline head means the movement judgement is unknown, not moved.
    if (!base.pr.head) return { status: 'unknown' };
    if (now.head !== base.pr.head) {
      return { status: 'moved', from: base.pr.head, to: now.head, repo: base.repo, number: prNumberFromURL(base.pr.url) };
    }
    return { status: 'unchanged' };
  }
  if (prFinding && prFinding.url) {
    if (prFinding.evidence && prFinding.evidence.status === PR_ATTRIBUTION_UNKNOWN) {
      // The pane cited a PR but the forge could not confirm it: detection
      // failed, which is its own recorded outcome.
      return { status: 'unknown' };
    }
    // resolveTaskPR just read this PR from the forge at turn end. Use
    // that same verified head so attribution and release agree.
    const head = prFinding.evidence && prFinding.evidence.headSha;
    if (!head) return { status: 'unknown' };
    return { status: 'moved', from: '', to: head, repo: base.repo, number: prNumberFromURL(prFinding.url) };
  }
  return { status: 'unchanged' };
}

// headCheckSummary is the one-line record of the end-of-turn head verdict.
function headCheckSummary(outcome) {
  if (!outcome) return 'head unknown';
  switch (outcome.status) {
    case 'moved':
      return `pushed ${shortSHA(outcome.from)} -> ${shortSHA(outcome.to)}`;
    case 'unchanged':
      return 'no head produced';
    default:
      return 'head unknown';
  }
}

// Check if the local branch is behind the remote.
function isBehind(repoRoot, branch) {
  try {
    const result = execFileSync('git', ['-C', repoRoot, 'rev-list', '--count', `HEAD..origin/${branch}`], { encoding: 'utf8', timeout: 5000 }).trim();
    const count = Number.parseInt(result, 10);
    return Number.isFinite(count) && count > 0;
  } catch (e) {
    return false;
  }
}

// Perform the update: reset to origin/branch.
function performUpdate(repoRoot, branch, fromSha, toSha) {
  try {
    execFileSync('git', ['-C', repoRoot, 'reset', '--hard', `origin/${branch}`], { encoding: 'utf8', timeout: 10000 });
    return true;
  } catch (e) {
    console.error(`Auto-update: failed to reset to origin/${branch}: ${e.message}`);
    return false;
  }
}

// Re-exec the relay on the new build, replacing it in place as far as the
// launcher can tell (#25042). The launcher `wait`s on this pid in the
// foreground and signals it; Node has no execve binding, so the first re-exec
// turns this pid into a forwarding parent (bin/lib/contributor-relay-reexec.js)
// that spawns the new build, forwards signals to it and exits with its status.
// A relay already running under that parent does not spawn a grandchild: it
// tears down and exits with RELAY_REEXEC_EXIT_CODE, and the parent starts the
// next build, so there is never more than one forwarding parent per launcher.
//
// Returns true when the handoff happened (callers must not continue relay
// work), false when the new build could not be started, leaving the current
// build running exactly as it was.
let reexecForwarding = false;
function stopRelayForReexec() {
  // All synchronous, so a signal arriving mid-handoff is delivered only after
  // the new handlers are in place.
  // Stop accepting work: nothing new may start against a process that is
  // about to stop being the relay.
  shuttingDown = true;
  // The new build opens (and truncates) the same watch log; stop writing it.
  if (relayLogMirror) { relayLogMirror.stop(); relayLogMirror = null; }
  // Drop the hub connections; the new build reconnects on its own.
  hubs.forEach(hub => stopHub(hub, 'auto-update re-exec'));
  // Release everything the new build re-claims at startup - the instance pid
  // record above all, or its claim would refuse against this process.
  cleanup();
}
function reexecRelay() {
  autoUpdateReexecing = true;
  reexecForwarding = true;
  if (relayReexec.hasForwardingParent()) {
    console.log(`Auto-update: relay (pid ${process.pid}) exiting so its forwarding parent (pid ${process.ppid}) starts the new build`);
    stopRelayForReexec();
    exitProcess(relayReexec.RELAY_REEXEC_EXIT_CODE);
    return true;
  }
  // process.argv.slice(1) is [script, ...args]: the child's argv must match
  // the parent's exactly, or a positional such as --check-admission shifts.
  const args = process.argv.slice(1);
  console.log(`Auto-update: re-execing relay in place (pid ${process.pid} becomes the forwarding parent for the new build) with args: ${args.join(' ')}`);
  try {
    relayReexec.becomeForwardingParent({ args, exit: exitProcess });
  } catch (e) {
    console.error(`Auto-update: re-exec spawn failed: ${e.message}`);
    autoUpdateReexecing = false;
    reexecForwarding = false;
    return false;
  }
  stopRelayForReexec();
  return true;
}

// Bounded wait for the auto-update handoff, seen from the new build's side.
// The forwarding parent that reexecRelay() leaves behind holds this instance's pid
// record until its teardown finishes, and it releases the record immediately
// after spawning the new build - but under load (several relays, agents
// saturating the host) that release can lag the new build's claim by more
// than the instant it normally takes, and the claim would see a live relay
// (the parent) holding the record and refuse to start, turning the update
// into a dead relay. Only a process actually spawned as a re-exec waits, and
// only while the record still names its own parent.
const REEXEC_HANDOFF_WAIT_MS = 5000;
const REEXEC_HANDOFF_POLL_MS = 50;
function reexecPredecessorHoldsRecord() {
  let raw = null;
  try { raw = fs.readFileSync(RELAY_PID_FILE, 'utf8'); } catch (_) { return false; }
  let existing = null;
  try { existing = JSON.parse(raw); } catch (_) { return false; }
  return !!existing && existing.pid === process.ppid;
}
function waitForReexecHandoff() {
  if (process.env.HIVE_RELAY_AUTO_UPDATE_REEXEC !== '1') return;
  const deadline = Date.now() + REEXEC_HANDOFF_WAIT_MS;
  while (reexecPredecessorHoldsRecord()) {
    if (Date.now() >= deadline) {
      console.warn(`Auto-update: the previous relay (pid ${process.ppid}) still holds this instance's record after ${REEXEC_HANDOFF_WAIT_MS}ms; trying to claim it anyway`);
      return;
    }
    sleepMs(REEXEC_HANDOFF_POLL_MS);
  }
}

// Check for updates and apply if behind. Returns true if updated and re-execed.
function checkAndApplyUpdate(opts = {}) {
  const { isLaunch = false, isPeriodic = false } = opts;
  if (!AUTO_UPDATE_ENABLED) return false;

  // Already handed off: this process is only the forwarding parent for a
  // re-execed build and must neither update nor spawn again.
  if (reexecForwarding) return false;

  const repoRoot = getRepoRoot();
  if (!repoRoot) {
    if (isLaunch) console.log('Auto-update: not a git repository, skipping');
    return false;
  }

  // Skip if we're in a re-exec and already tried this SHA
  if (autoUpdateReexecing && autoUpdateLastAppliedSha) {
    const currentSha = getCurrentSha(repoRoot);
    if (currentSha === autoUpdateLastAppliedSha) {
      console.log(`Auto-update: re-execed but still at ${currentSha.slice(0, 8)} (same as last applied), stopping retry loop`);
      return false;
    }
  }

  // Never hand off mid-task: the forwarding parent's teardown must not
  // interrupt a live agent. The periodic checks arm only between tasks, but
  // the launch-time and task-boundary paths must not assume that.
  if (currentTask) {
    console.log('Auto-update: a task is in flight; deferring the update to the next task boundary');
    return false;
  }

  if (hasLocalModifications(repoRoot)) {
    const msg = 'Auto-update: working tree has local modifications, skipping update';
    if (isLaunch) console.log(`${msg}; continuing on current build`);
    else console.log(msg);
    return false;
  }

  const fromSha = getCurrentSha(repoRoot);
  if (!fromSha) {
    console.log('Auto-update: could not determine current SHA, skipping');
    return false;
  }

  const toSha = fetchRemoteSha(repoRoot, AUTO_UPDATE_BRANCH, AUTO_UPDATE_FETCH_TIMEOUT_MS);
  if (!toSha) {
    const msg = `Auto-update: fetch failed for branch ${AUTO_UPDATE_BRANCH}`;
    if (isPeriodic) {
      console.log(`${msg}; continuing on current build`);
    } else {
      console.log(`${msg}; continuing on current build`);
    }
    return false;
  }

  if (fromSha === toSha) {
    if (isLaunch) console.log(`Auto-update: already up to date at ${fromSha.slice(0, 8)}`);
    return false;
  }

  // Check if we're actually behind (not ahead or diverged)
  if (!isBehind(repoRoot, AUTO_UPDATE_BRANCH)) {
    if (isLaunch) console.log(`Auto-update: not behind origin/${AUTO_UPDATE_BRANCH} (may be ahead or diverged), skipping`);
    return false;
  }

  console.log(`Auto-update: updating from ${fromSha.slice(0, 8)} to ${toSha.slice(0, 8)} (branch: ${AUTO_UPDATE_BRANCH})`);

  if (!performUpdate(repoRoot, AUTO_UPDATE_BRANCH, fromSha, toSha)) {
    console.log('Auto-update: update failed; continuing on current build');
    return false;
  }

  autoUpdateLastAppliedSha = toSha;
  console.log(`Auto-update: updated successfully to ${toSha.slice(0, 8)}`);

  // Re-exec to run the new code
  if (!reexecRelay()) {
    console.log('Auto-update: re-exec failed; continuing on current build');
    return false;
  }

  return true; // never reached due to re-exec
}

// Periodic check at task boundary. Called from sendReadyForNextTask.
let autoUpdatePeriodicTimer = null;
let autoUpdatePeriodicCheckArmed = false;

function armAutoUpdatePeriodicCheck() {
  if (!AUTO_UPDATE_ENABLED) return;
  if (autoUpdatePeriodicCheckArmed) return;
  autoUpdatePeriodicCheckArmed = true;
  // Run the first check after the interval, then repeat
  autoUpdatePeriodicTimer = setInterval(() => {
    // Only check if no task is in progress
    if (!currentTask) {
      checkAndApplyUpdate({ isPeriodic: true });
    }
  }, AUTO_UPDATE_INTERVAL_MS);
  // Don't keep the process alive just for this timer
  autoUpdatePeriodicTimer.unref();
}

function disarmAutoUpdatePeriodicCheck() {
  if (autoUpdatePeriodicTimer) {
    clearInterval(autoUpdatePeriodicTimer);
    autoUpdatePeriodicTimer = null;
  }
  autoUpdatePeriodicCheckArmed = false;
}

function tmuxSendEnters() {
  for (let i = 0; i < ENTER_COUNT; i++) {
    paneSendKeys('Enter');
    if (i < ENTER_COUNT - 1) sleepMs(ENTER_DELAY_MS);
  }
}

// ── Confirming the prompt was SUBMITTED, not just pasted (#6717/#9078) ──────
//
// tmuxSendEnters() has always been fire-and-forget: the send loop below retries
// when tmux itself errors, but nothing ever checked whether the prompt started
// a turn. A TUI that collapses or delays a large paste can swallow those Enters
// as newlines inside the pasted text, so the prompt sits in the input widget
// and the agent never runs — while the relay logs "Task prompt sent to CLI" and
// moves on (see paneHoldsUnsubmittedPrompt).
//
// ENTER_COUNT is not the lever. The problem is not a dropped keystroke but a
// widget consuming newlines as content; three of them are consumed exactly as
// one is. What does help is bracketed-pasting the prompt, giving the widget
// time to finish processing it before the submit arrives, and then LOOKING at
// the pane for positive turn-start evidence.
const PROMPT_PASTE_SETTLE_MS = 1200;
const PROMPT_SUBMIT_RETRIES = 3;
const PROMPT_SUBMIT_RETRY_DELAY_MS = 1500;
const PROMPT_SUBMIT_CONFIRM_POLLS = 8;
const PROMPT_SUBMIT_DELAYED_RENDER_POLLS = 2;
// Codex 0.156/0.157 has been reproduced dropping or delaying task-sized raw
// `send-keys -l` bursts. Keep other backends on their long-tested literal path
// until their panes show the same transport failure.
const TASK_PROMPT_BRACKETED_PASTE_BACKENDS = new Set(['codex']);
// #16423: tmux rejects a single command above a few KB ("command too long"),
// and `send-keys -l '<prompt>'` is one command. Donated standby prompts carry
// the lane role prompt (~55 KB), so any backend pastes above this size.
const TASK_PROMPT_PASTE_BUFFER_THRESHOLD_BYTES = 8192;
const STRICT_PROMPT_CONFIRM_BACKENDS = new Set(['codex']);
let tmuxPromptBufferSeq = 0;

function tmuxTaskPromptBufferName() {
  tmuxPromptBufferSeq++;
  return `hive-task-prompt-${process.pid}-${Date.now()}-${tmuxPromptBufferSeq}`;
}

function tmuxPasteTaskPrompt(text) {
  const bufferName = tmuxTaskPromptBufferName();
  let bufferSet = false;
  try {
    // load-buffer from stdin, not set-buffer argv: the prompt is not subject to
    // the kernel's per-argument length limit and never touches a shell.
    execFileSync('tmux', ['load-buffer', '-b', bufferName, '-'], { input: text, timeout: 30000 });
    bufferSet = true;
    execFileSync('tmux', ['paste-buffer', '-p', '-d', '-b', bufferName, '-t', TMUX_SESSION], { timeout: 30000 });
  } finally {
    if (bufferSet) {
      try {
        execFileSync('tmux', ['delete-buffer', '-b', bufferName], { timeout: 15000, stdio: 'ignore' });
      } catch (_) {}
    }
  }
}

function tmuxDeliverTaskPrompt(text) {
  if (PANE_HOST === 'herdr') {
    paneSendText(text);
    return;
  }
  if (TASK_PROMPT_BRACKETED_PASTE_BACKENDS.has(BACKEND) ||
      Buffer.byteLength(text, 'utf8') > TASK_PROMPT_PASTE_BUFFER_THRESHOLD_BYTES) {
    tmuxPasteTaskPrompt(text);
  } else {
    execSync(`tmux send-keys -t ${TMUX_SESSION} -l ${shellQuote(text)}`, { timeout: 30000 });
  }
}

function paneShowsTaskTurnStarted(text, beforeDeliveryFingerprint) {
  if (paneHoldsUnsubmittedPrompt(text, BACKEND)) return false;
  const fingerprint = paneFingerprint(text);
  if (beforeDeliveryFingerprint && fingerprint === beforeDeliveryFingerprint) return false;
  const lines = String(text || '').split('\n');
  if (detectHiveVerdict(lines, HIVE_VERDICT_TOKENS)) return true;
  if (lines.some(line => agentActivityLineKey(line))) return true;
  const paneState = classifyTmuxPane(text);
  if (paneState !== PANE_STATE_IDLE_COMPLETE) return true;
  const readiness = classifyReadiness(text, BACKEND);
  return readiness !== 'ready' && /\S/.test(String(text || ''));
}

// confirmPromptSubmitted re-sends Enter while the pane still shows the prompt
// collapsed in its input widget, and reports whether it ended up submitted.
//
// Returns true only when the pane shows positive evidence that a turn started:
// working chrome, a prompt echo/tool row, or any other non-idle state that
// differs from the pre-delivery pane. A blank idle widget is submission
// UNKNOWN, not success (#9078).
//
// A bare Enter is the only key sent, and only while the placeholder is still
// there: on a pane that did submit, the widget is empty (or holding its
// "Ask Codex to…" placeholder) and an Enter is a no-op.
function confirmPromptSubmitted(beforeDeliveryFingerprint = null) {
  if (!STRICT_PROMPT_CONFIRM_BACKENDS.has(BACKEND)) {
    if (!paneHoldsUnsubmittedPrompt(capturePaneText(), BACKEND)) return true;
  }
  let delayedRenderPolls = 0;
  for (let poll = 0; poll < PROMPT_SUBMIT_CONFIRM_POLLS; poll++) {
    const paneText = capturePaneText();
    if (paneShowsTaskTurnStarted(paneText, beforeDeliveryFingerprint)) return true;
    if (paneHoldsUnsubmittedPrompt(paneText, BACKEND)) {
      for (let attempt = 1; attempt <= PROMPT_SUBMIT_RETRIES; attempt++) {
        console.warn(`Task prompt is still sitting unsubmitted in the ${BACKEND} input widget (collapsed paste) — re-sending Enter, attempt ${attempt}/${PROMPT_SUBMIT_RETRIES}`);
        try {
          execSync(`tmux send-keys -t ${TMUX_SESSION} Enter`, { timeout: 15000 });
        } catch (e) {
          console.error(`Re-sending Enter failed: ${e.message}`);
        }
        sleepMs(PROMPT_SUBMIT_RETRY_DELAY_MS);
        const afterEnter = capturePaneText();
        if (paneShowsTaskTurnStarted(afterEnter, beforeDeliveryFingerprint)) {
          console.log(`Task prompt submitted after ${attempt} extra Enter(s)`);
          return true;
        }
        if (!paneHoldsUnsubmittedPrompt(afterEnter, BACKEND)) break;
      }
      console.error(`Task prompt delivery unconfirmed for ${BACKEND} — widget blank, no turn started`);
      return false;
    } else if (delayedRenderPolls < PROMPT_SUBMIT_DELAYED_RENDER_POLLS) {
      delayedRenderPolls++;
    }
    sleepMs(PROMPT_SUBMIT_RETRY_DELAY_MS);
  }
  // Deliberately NOT a silent give-up, and deliberately not left for the
  // 30-minute lease to notice either. The prompt is still in the widget, so the
  // agent has been told nothing — say so at the moment it is known, and let the
  // chrome-idle veto turn the resulting empty pane into a FAILURE the hub
  // re-offers rather than the false completion #6717 reports.
  console.error(`Task prompt delivery unconfirmed for ${BACKEND} — widget blank, no turn started`);
  return false;
}

// ── "Has this agent done anything at all since it was prompted?" (#6717) ────
//
// The pane as it stood the moment the prompt was delivered. Anything the agent
// subsequently draws — a spinner, a tool row, prose, a summary, its own echo of
// the submitted prompt — changes this. A pane still byte-identical to it has
// produced nothing since being prompted, which is what a never-submitted prompt
// looks like and what a working (or worked) agent cannot look like.
//
// Null when no prompt has been delivered for the current task, in which case
// nothing is claimed: #5650's taskPromptDelivered guard owns that case and
// returns before any of this is consulted.
let promptDeliveryFingerprint = null;

// False once confirmPromptSubmitted() cannot find positive evidence that the
// pasted prompt started a turn. Default true so paths that never reach the send
// loop behave exactly as they did before #6717.
let promptSubmissionConfirmed = true;

function paneFingerprint(tmuxLines) {
  return Array.isArray(tmuxLines) ? tmuxLines.join('\n') : String(tmuxLines || '');
}

// paneChangedSinceDelivery reports whether the pane differs from the delivery
// snapshot — i.e. whether ANY output has appeared since this task's prompt was
// pasted in.
//
// PURE, like paneChangedSince() next to it and for the same reason: it reads
// the already-captured lines and never touches the destructive paneStalled()
// fingerprint (#5333), and it never updates the delivery snapshot either — the
// snapshot is a fixed point in this task's history, not a rolling one.
//
// An unset snapshot or an empty capture means "no evidence", and both answer
// TRUE (changed). Direction matters: this function's only caller uses a FALSE
// to veto a completion, so an absent reading must never be read as grounds to
// fail a task.
function paneChangedSinceDelivery(tmuxLines) {
  if (promptDeliveryFingerprint === null) return true;
  const fingerprint = paneFingerprint(tmuxLines);
  if (!fingerprint) return true;
  return fingerprint !== promptDeliveryFingerprint;
}

const CLEAR_CONTEXT_THRESHOLD_PCT = 70;

function checkContextUsage() {
  try {
    const output = execSync(
      `tmux capture-pane -t ${TMUX_SESSION} -p -S -3 2>/dev/null`,
      { encoding: 'utf8', timeout: 15000 }
    );
    const match = output.match(/ctx:(\d+)%|(\d+)% context/);
    return match ? parseInt(match[1] || match[2], 10) : 0;
  } catch (_) {
    return 0;
  }
}

function tmuxSendKeys(text) {
  // Cleared up front and set again only by a send that actually happened: every
  // early return below leaves the agent WITHOUT this prompt, and progressTick()
  // must not judge a task in that state (kubestellar/hive#5650).
  taskPromptDelivered = false;
  // Same up-front clear, same reason (#6717): a queued or abandoned send has
  // submitted nothing and left no delivery snapshot to compare a pane against.
  promptSubmissionConfirmed = true;
  promptDeliveryFingerprint = null;
  // Hard gate (issue #2203, bug 2): task-prompt delivery writes into whatever
  // owns the pane. If the CLI is not confirmed ready, the prompt lands on bash,
  // whose readline chokes on the apostrophes in the prompt and drops the pane
  // into PS2 continuation, wedging it permanently.
  // Queue instead; flushPendingTask() delivers it once readiness is confirmed.
  //
  // cliReady is a LATCH: set once the CLI is confirmed up, cleared only by a
  // relaunch. When the liveness probe could not tell the CLI apart from the
  // relay's own processes (see cliProcessLooksGone), a CLI that died was never
  // relaunched, the latch stayed true, and this gate waved the prompt straight
  // through into a bare shell — observed live, with the hub's task prompt
  // executing as shell commands. So re-confirm against the LIVE pane before
  // delivery; the per-backend readiness patterns already exist in getCLIState().
  if (!cliReady) {
    console.log('CLI not ready — queuing task prompt instead of typing into the pane');
    queuePendingTask(text);
    return;
  }
  if (paneIsRunningShell()) {
    console.log(`Pane is at a shell prompt, not ${BACKEND} — queuing task prompt instead of typing it into the shell`);
    queuePendingTask(text);
    {
      // The latch was STALE: the CLI exited without the relay noticing. Drop it
      // and bring the CLI back, or the queued prompt has nothing to flush into.
      cliReady = false;
      try {
        console.log(`Relaunching ${BACKEND} after a stale readiness latch: ${relaunchCLI()}`);
      } catch (e) {
        console.error('Failed to relaunch after a stale readiness latch:', e.message);
      }
    }
    return;
  }
  try {
    try {
      // SECURITY (N20, CWE-20): the second find MUST parenthesize the -o group.
      // `-type f -user dev -name '*.out' -o -name '*.html' -mmin +60 -exec rm`
      // parses as (-type f AND -user dev AND -name '*.out') OR (-name '*.html'
      // AND -mmin +60 AND -exec rm) because -o binds looser than the implicit
      // -a. The right branch therefore drops BOTH -type f and -user dev, so ANY
      // owner's /tmp/*.html older than 60min was deleted — including root's, and
      // including directories. The left branch had no -exec, so the *.out
      // cleanup this line exists to perform never actually ran.
      execSync(`find /tmp -maxdepth 1 -type d -user dev -not -name 'tmux-*' -not -name 'claude-*' -not -name 'node-*' -not -name '.' -mmin +60 -exec rm -rf {} + 2>/dev/null; find /tmp -maxdepth 1 -type f -user dev \\( -name '*.out' -o -name '*.html' \\) -mmin +60 -exec rm -f {} + 2>/dev/null`, { timeout: 15000 });
    } catch (_) {}
    const ctxPct = checkContextUsage();
    const RESET_EVERY_N = 3;
    const needsClaudeClear = BACKEND === 'claude' && ctxPct >= CLEAR_CONTEXT_THRESHOLD_PCT;
    // Fire the periodic memory-cleanup restart at most ONCE per threshold
    // crossing (issue #2596). Requiring tasksCompletedCount !== lastResetAtCount
    // stops the #2203 readiness guard from re-triggering the restart when it
    // re-enters tmuxSendKeys() at the same, unchanged count — the re-entry that
    // otherwise loops forever and starves the next task.
    const needsCliRestart = BACKEND !== 'claude' && tasksCompletedCount > 0 &&
      tasksCompletedCount % RESET_EVERY_N === 0 && tasksCompletedCount !== lastResetAtCount;
    if (needsClaudeClear) {
      console.log(`Context at ${ctxPct}% — sending /clear before next task`);
      paneSendKeys('Escape');
      sleepMs(200);
      paneSendKeys('C-a');
      paneSendKeys('C-k');
      sleepMs(200);
      paneSendText('/clear');
      sleepMs(200);
      tmuxSendEnters();
      sleepMs(3000);
    } else if (needsCliRestart) {
      // Record that we serviced this count BEFORE relaunching, so when the
      // readiness callback flushes the queued prompt back through here the
      // predicate is already false and we fall through to deliver the next task
      // instead of restarting again (issue #2596).
      lastResetAtCount = tasksCompletedCount;
      console.log(`Restarting ${BACKEND} CLI for memory cleanup (task ${tasksCompletedCount})`);
      quitLiveCLI();
      // Queue this prompt and hand delivery to the readiness callback.
      // Previously the restart set cliReady=false and then FELL THROUGH to the
      // send loop below, typing the prompt into a pane where the CLI had just
      // been Ctrl-C'd and had not come back — the exact sequence in #2203.
      queuePendingTask(text);
      cliReady = false;
      try {
        console.log(`CLI restarted: ${relaunchCLI()}`);
      } catch (e) {
        console.error('CLI restart failed:', e.message);
      }
      return;
    }
    // Snapshot the verdict line already on the pane BEFORE this prompt is
    // typed, so progressTick() can refuse to read the PREVIOUS task's
    // HIVE_VERDICT line as this task's completion (#5650). Captured here rather
    // than at assignment because this is the moment the transcript stops being
    // "whatever was there" and starts being this task's own.
    //
    // #7662: the baseline is read from the SAME deep window progressTick()
    // scans for the verdict (PR_SCAN_LINES), not the 15-row display tail.
    // The two must move together: a previous task's verdict that sits 20
    // rows up is inside the tick's scan window, so it has to be inside the
    // baseline too, or the next task would be completed off it on its first
    // tick.
    const deliveryBaselineLines = captureTmuxLines(PR_SCAN_LINES);
    resetTaskAgentActivity(deliveryBaselineLines);
    // The baseline is the NEWEST sentinel, whatever kind: #7861's preference
    // must not apply here, or a previous task's trailing "complete" would sit
    // above the baseline and complete the next task on its first tick.
    const priorVerdict = detectHiveVerdict(deliveryBaselineLines, HIVE_VERDICT_TOKENS);
    deliveredVerdictBaseline = priorVerdict ? priorVerdict.line : null;
    deliveredVerdictBaselineBlock = priorVerdict ? verdictBlockKey(deliveryBaselineLines, priorVerdict.line) : null;
    const MAX_SEND_RETRIES = 3;
    const RETRY_DELAY_MS = 10000;
    const beforeDeliveryFingerprint = paneFingerprint(capturePaneText());
    let sent = false;
    for (let attempt = 1; attempt <= MAX_SEND_RETRIES; attempt++) {
      try {
        paneSendKeys('Escape');
        sleepMs(200);
        paneSendKeys('C-a');
        paneSendKeys('C-k');
        sleepMs(200);
        // #9078: Codex task prompts are large enough for Codex to mishandle a
        // raw `send-keys -l` burst as delayed/partial paste content. For that
        // backend, tmux's paste-buffer -p path delivers one bracketed paste as
        // argv data, with no shell interpolation of the prompt and no duplicate
        // re-paste after this call succeeds. Other backends keep their existing
        // literal path until their own panes demonstrate the same failure.
        tmuxDeliverTaskPrompt(text);
        sent = true;
        break;
      } catch (e) {
        console.error(`tmux prompt paste attempt ${attempt}/${MAX_SEND_RETRIES} failed: ${e.message}`);
      }
      if (!sent && attempt < MAX_SEND_RETRIES) {
        console.log(`Waiting ${RETRY_DELAY_MS/1000}s before retry...`);
        sleepMs(RETRY_DELAY_MS);
      }
    }
    if (!sent) {
      console.error('All tmux prompt paste attempts failed — task prompt lost');
      // #16423: tell the hub, or the item sits as an accepted task that never started.
      failCurrentTask('All tmux prompt paste attempts failed — task prompt lost', { kind: 'environment', failureReason: 'cli_exit_before_first_turn' });
      return;
    }
    // #6717/#9078: settle before submitting. sleepMs() is a no-op under
    // HIVE_RELAY_TEST_MODE, so this costs the test suite nothing.
    sleepMs(PROMPT_PASTE_SETTLE_MS);
    try {
      tmuxSendEnters();
    } catch (e) {
      console.error(`Submitting pasted task prompt failed: ${e.message}`);
    }
    console.log('Task prompt sent to CLI');
    // "Pasted" is not "submitted". Check the pane for positive turn-start
    // evidence; a blank widget is UNKNOWN rather than success, and a visible
    // collapsed-paste placeholder gets only Enter retries, never a re-paste.
    promptSubmissionConfirmed = confirmPromptSubmitted(beforeDeliveryFingerprint);
    // The delivery snapshot, taken AFTER the submit attempts: everything the
    // agent draws from here on changes it, and a pane still identical to it
    // when the chrome-idle grace elapses has produced nothing at all.
    promptDeliveryFingerprint = paneFingerprint(captureTmuxLines(TMUX_TAIL_LINES));
    taskPromptDelivered = true;
    ompFallbackWindowClosed = true;
  } catch (e) {
    console.error('tmux prompt delivery failed:', e.message);
  }
}

function shellQuote(s) {
  return "'" + s.replace(/'/g, "'\\''") + "'";
}

// Keep category names in exact parity with src/crux/logscrub/handler.go. The Go
// test reads this declaration and fails if one implementation gains or loses a
// category without the other (kubestellar/hive#5478).
const RELAY_SECRET_PATTERNS = [
  { category: 'hive-canary', pattern: /HIVE-CANARY-[A-Fa-f0-9]{48}/g },
  // The open-ended body is deliberate: an exact upper bound would redact only
  // a prefix of a longer future token and leak its tail (#4267). The 10-char
  // floor and underscore support match pkg/logscrub.
  { category: 'github-token', pattern: /(ghs_|ghp_|gho_|ghu_|ghr_|github_pat_)[A-Za-z0-9_]{10,}/g },
  // A task MCP launch token (taskmcp.LeaseTokenPrefix); same shape as the
  // leaseTokenRedactor in pkg/logscrub, signature capped at 43 chars.
  { category: 'hive-mcp-lease', pattern: /hive_mcp_v1\.[A-Za-z0-9_-]+(?:\.[A-Za-z0-9_-]{0,43})?/g },
  { category: 'jwt', pattern: /eyJ[A-Za-z0-9_-]{20,}\.[A-Za-z0-9_-]{20,}\.[A-Za-z0-9_-]{20,}/g },
  { category: 'api-key', pattern: /(^|[^A-Za-z0-9._-])(sk-[A-Za-z0-9._\-]{6,})/g },
  { category: 'aws-access-key', pattern: /\b(AKIA|ASIA)[0-9A-Z]{16}\b/g },
  { category: 'basic-auth', pattern: /\bauthorization["']?\s*[:=]\s*["']?basic\s+[A-Za-z0-9+/_-]{4,}={0,2}/gi },
  { category: 'bearer-token', pattern: /\bBearer\s+[A-Za-z0-9._~+/=-]{16,}\b/gi },
  { category: 'private-key', pattern: /-----BEGIN\s+(?:(?:RSA|EC|OPENSSH|DSA)\s+)?PRIVATE\s+KEY-----.*?-----END\s+(?:(?:RSA|EC|OPENSSH|DSA)\s+)?PRIVATE\s+KEY-----/gs },
  { category: 'encrypted-private-key', pattern: /-----BEGIN\s+ENCRYPTED\s+PRIVATE\s+KEY-----.*?-----END\s+ENCRYPTED\s+PRIVATE\s+KEY-----/gs },
  { category: 'pgp-private-key', pattern: /-----BEGIN\s+PGP\s+PRIVATE\s+KEY\s+BLOCK-----.*?-----END\s+PGP\s+PRIVATE\s+KEY\s+BLOCK-----/gs },
];

function redactTokens(text) {
  let output = text;
  for (const { category, pattern } of RELAY_SECRET_PATTERNS) {
    output = category === 'api-key'
      ? output.replace(pattern, '$1[REDACTED]')
      : output.replace(pattern, '[REDACTED]');
  }
  return BACKEND === 'pi' ? redactPiCredentials(output, PI_SELECTION, PI_ENV) : output;
}

function captureTmuxLines(n) {
  if (PANE_HOST === 'herdr') {
    try {
      const output = herdrPaneExec(['read', herdrPaneId(), '--source', 'visible']);
      return redactTokens(output).trim().split('\n').slice(-n);
    } catch (_) {
      return [];
    }
  }
  try {
    const output = execSync(
      `tmux capture-pane -t ${TMUX_SESSION} -p -S -${n} 2>/dev/null`,
      { encoding: 'utf8', timeout: 15000 }
    );
    // Scrub the pane as one string before splitting it into protocol lines.
    // Private-key patterns span several terminal lines and cannot match if each
    // line is redacted independently.
    return redactTokens(output).trim().split('\n').slice(-n);
  } catch (_) {
    return [];
  }
}

// Best-effort scan of the agent's recent output for a GitHub pull-request URL
// it opened for this task. Reported on task_complete as pr_url so the hub can
// tell "work shipped" from "agent merely went idle" and pick the right issue
// cooldown (kubestellar/hive#2393 item 7). This is intentionally best-effort:
// when no PR link is visible we return '' and the hub applies its short no-PR
// cooldown.
//
// A CANDIDATE, NOT A CONCLUSION (kubestellar/hive#6662). A regex over pane text
// cannot tell a PR the agent OPENED from one it merely READ ABOUT, and an agent
// researching prior art prints plenty of the latter — `gh pr list` and
// `gh issue view --comments` both render full URLs. Everything this returns is
// run past prAttributionEvidence() below before it is reported as this task's
// work or allowed to outrank the agent's own verdict.
//
// THE CROSS-REPO FALLBACK IS GONE. This used to return the first PR URL in ANY
// repo when nothing matched the task's repo, on the reasoning that an
// approximate audit trail beats none. It does not: pr_url is a value the hub
// books cooldowns and credits work on, so an approximate one is a wrong one. A
// PR in a different repository cannot be the PR for this task's issue.
//
// ALL CANDIDATES, IN THE ORDER WORTH VERIFYING THEM (hivecommons/hive#7789).
// This used to return the FIRST matching URL top-down and resolveTaskPR()
// verified only that one — so when the agent had read an older PR before
// opening its own (the task prompt tells it to check for prior PRs first), the
// researched PR sat higher on the pane, was the one examined, was refuted, and
// the relay stopped there: the PR the agent actually shipped, further down,
// was never looked at and the task was booked with no PR at all. Observed
// live on utah#131, which shipped utah#205 and was credited `verdict=idle`.
// #7759 makes this shape routine: a no_work_needed verdict cites prior PRs by
// construction, and the advisor can now turn it into a shipped PR in the same
// pane.
//
// So this returns every distinct matching URL, ordered by how likely each is
// to be the agent's OWN:
//
//   1. URLs on a HIVE_VERDICT: line, newest verdict first. The sentinel is
//      the agent's deliberate statement of what it did, and a `complete`
//      verdict that names a PR is naming the one it opened.
//   2. Everything else, newest-printed first. The agent researches before it
//      ships, so its own PR is printed after the ones it read about.
//
// resolveTaskPR() verifies them in this order and stops at the first that is
// not refuted, so the order only decides which candidate wins when several
// survive (gh offline: every one is UNKNOWN) and how many gh lookups a pane
// full of researched PRs costs before the real one is reached.
function detectPRURLs(lines, repo, task) {
  if (!Array.isArray(lines) || lines.length === 0) return [];
  const base = task && task.forge === 'forgejo' ? forgejoBase(task) : 'https://github.com';
  if (!base) return [];
  const escaped = base.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
  const prPath = task && task.forge === 'forgejo' ? 'pulls' : 'pull';
  const PR_URL_RE = new RegExp(`${escaped}/([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/${prPath}/\\d+`, 'g');
  // #7862: agents cite their own PR by number on the verdict line ("complete
  // — PR #198 delivers …") at least as often as by URL. With the task repo
  // known, that IS a candidate — synthesized as the repo's URL and put
  // through the same verification as a pasted one, so a `#N` that turns out
  // to be someone else's PR is refuted like any other researched reference.
  // So is a `#N` that names no pull request here at all, which is what the
  // synthesis produces when the agent was citing a PR in ANOTHER repository
  // by its number: verifyTaskPR() reads "no such pull request" as an answer.
  // Verdict lines only: a bare "#42" elsewhere in a transcript is usually an
  // issue.
  const PR_REF_RE = /\b(?:PR|pull[ -]request)\s*#(\d+)/gi;
  const onVerdictLine = [];
  const elsewhere = [];
  for (let i = lines.length - 1; i >= 0; i--) {
    const line = lines[i];
    if (typeof line !== 'string') continue;
    const verdictLine = isHiveVerdictLine(line);
    const bucket = verdictLine ? onVerdictLine : elsewhere;
    let m;
    PR_URL_RE.lastIndex = 0;
    while ((m = PR_URL_RE.exec(line)) !== null) {
      // With no task repo to compare against there is nothing to attribute the
      // URL to either way; every URL is a candidate, as the old code allowed.
      if (repo && m[1] !== repo) continue;
      bucket.push(m[0]);
    }
    if (verdictLine && repo) {
      PR_REF_RE.lastIndex = 0;
      while ((m = PR_REF_RE.exec(line)) !== null) {
        bucket.push(`${base}/${repo}/${task && task.forge === 'forgejo' ? 'pulls' : 'pull'}/${m[1]}`);
      }
    }
  }
  const seen = new Set();
  const ordered = [];
  for (const url of onVerdictLine.concat(elsewhere)) {
    if (seen.has(url)) continue;
    seen.add(url);
    ordered.push(url);
  }
  return ordered;
}

// detectPRURL is the single best candidate — the head of detectPRURLs() — kept
// for callers and tests that want one URL rather than the ranked list.
function detectPRURL(lines, repo) {
  const urls = detectPRURLs(lines, repo);
  return urls.length > 0 ? urls[0] : '';
}

// detectForkPRURLs finds this task's PR opened in the wrong place: a URL in
// <someone>/<same-name> rather than in the task repo. detectPRURLs() is right
// to never credit it (a PR in another repository is never this task's PR), but
// it dropped it without a word: kylerankin/chairlift#3 was the agent's fix for
// projectbluefin/chairlift#798, opened with base and head both in the fork, and
// the issue sat at 010 for nine hours. Only the agent's own is counted — the
// fork owner is the contributor's login, or the URL is on a verdict line — so
// a researched PR in some other fork of the repo is still ignored.
function detectForkPRURLs(lines, repo, login) {
  if (!Array.isArray(lines) || typeof repo !== 'string') return [];
  const [owner, name] = repo.split('/');
  if (!owner || !name) return [];
  const me = typeof login === 'string' ? login.trim().toLowerCase() : '';
  const URL_RE = /https:\/\/github\.com\/([A-Za-z0-9_.-]+)\/([A-Za-z0-9_.-]+)\/pull\/\d+/g;
  const seen = new Set();
  const out = [];
  for (let i = lines.length - 1; i >= 0; i--) {
    const line = lines[i];
    if (typeof line !== 'string') continue;
    const verdictLine = isHiveVerdictLine(line);
    let m;
    URL_RE.lastIndex = 0;
    while ((m = URL_RE.exec(line)) !== null) {
      const urlOwner = m[1].toLowerCase();
      if (m[2].toLowerCase() !== name.toLowerCase() || urlOwner === owner.toLowerCase()) continue;
      if (!verdictLine && (!me || urlOwner !== me)) continue;
      if (seen.has(m[0])) continue;
      seen.add(m[0]);
      out.push(m[0]);
    }
  }
  return out;
}

// ── Did THIS task open that PR? (kubestellar/hive#6662) ──────────────────────
//
// The precedence at the completion site reads "a visible PR contradicts
// 'nothing shippable'". That is true of a PR this task opened. It is exactly
// inverted for a PR a maintainer merged a month ago: there, the PR is the
// evidence that makes no_work_needed CORRECT.
//
// And that is not a corner case — it is the #3987 population by construction.
// #3987's own step 1 is "an issue's shippable parts land across several PRs
// referencing it; those PRs merge". For that shape a merged reference PR is
// always present, and the agent must cite it to justify the verdict at all. So
// the very evidence that makes the verdict right was what discarded it, and the
// issue was booked as shipped — re-entering the offer pool when no merge ever
// materialised, which is the #2547 loop #3987 exists to close.
//
// Measured over one 45-minute container session: 3 of 10 completions attributed
// a third party's already-merged PR to this contributor and lost a correct
// verdict. Whether a task landed in that 3 came down to whether the agent
// happened to print a bare `#1103` (which PR_URL_RE does not match, verdict
// survives) or a full URL (verdict discarded) — a clean split with nothing else
// distinguishing the groups.
//
// PR_ATTRIBUTION_CLOCK_SKEW_MS guards the timestamp comparisons. taskAssignedAt
// is this host's clock and createdAt/mergedAt are GitHub's; a couple of minutes
// of drift between them is ordinary. The misattributions this exists to catch
// are off by weeks, so a few minutes of slack costs nothing and stops a genuine
// PR being refused over a clock difference.
const PR_ATTRIBUTION_CLOCK_SKEW_MS = 5 * 60 * 1000;

const PR_ATTRIBUTION_CONFIRMED = 'confirmed';
const PR_ATTRIBUTION_REFUTED = 'refuted';
const PR_ATTRIBUTION_UNKNOWN = 'unknown';

// prAttributionEvidence decides whether PR metadata is consistent with "this
// task opened it". PURE — it takes the already-fetched metadata, so the rules
// are testable without a network or a gh binary.
//
// meta is gh's JSON shape: { url, author: {login}, createdAt, mergedAt, state }.
// Returns { status, reason }.
//
// Refutation is on FACTS THAT CANNOT BE TRUE OF OUR OWN PR, in increasing order
// of how much they depend on knowing who we are:
//
//   1. Merged before the task started. The cheapest and strongest check, and on
//      its own it catches all three observed misattributions. A PR that merged
//      before this task began cannot be the PR this task opened.
//   2. Created before the task started. Same argument one step earlier; catches
//      an open third-party PR the agent read about.
//   3. Authored by somebody else. Only usable when the contributor identity is
//      known — contributor-agent.sh defaults HIVE_CONTRIBUTOR_USERNAME to the
//      literal "unknown", which is not a login and must not be compared as one.
//
// Anything else is `confirmed`. UNKNOWN is reserved for "we could not look",
// and the caller treats it as weaker than the agent's explicit sentinel rather
// than as a refutation — a lookup failure must not start discarding real PRs.
//
// A fix-pr task's own target PR (hivecommons/hive#22731) is the exception to
// rule 2: it was created before the task by definition, so its creation time
// says nothing. What does say the task worked on it is its head: the hub
// dispatches the head SHA it queued (fix_prs[].head_sha), and a head that has
// moved since, to a commit made after the task started, is the fix. A head
// still at the queued SHA, or moved to a commit older than the task (a push
// before dispatch), is refuted; a lookup that cannot compare them is UNKNOWN. Rules 1 and 3 still apply,
// except that an operator reroute or a lent push grants another contributor's
// PR to this one, so its author is not compared.
function prAttributionEvidence(meta, opts) {
  const o = opts || {};
  if (!meta || typeof meta !== 'object') {
    return { status: PR_ATTRIBUTION_UNKNOWN, reason: 'no PR metadata available' };
  }
  const startedAt = Number(o.taskStartedAt) || 0;
  const login = typeof o.contributorLogin === 'string' ? o.contributorLogin.trim() : '';
  // "unknown" is contributor-agent.sh's placeholder, not a GitHub login.
  const knownLogin = login && login.toLowerCase() !== 'unknown' ? login : '';

  const parseTs = (v) => {
    const t = Date.parse(v || '');
    return Number.isFinite(t) ? t : null;
  };

  const fixTarget = fixPRTargetFor(o.task, meta.url);
  if (fixTarget) {
    const mergedAt = parseTs(meta.mergedAt);
    if (startedAt > 0 && mergedAt !== null && mergedAt < startedAt - PR_ATTRIBUTION_CLOCK_SKEW_MS) {
      return { status: PR_ATTRIBUTION_REFUTED, fixTarget: true,
        reason: `this fix-pr task's target PR, but it merged ${meta.mergedAt}, before this task started` };
    }
    const author = meta.author && typeof meta.author === 'object' ? (meta.author.login || '') : '';
    if (!fixTarget.rerouted_from && fixTarget !== lentFixPR(o.task) &&
        knownLogin && author && author.toLowerCase() !== knownLogin.toLowerCase()) {
      return { status: PR_ATTRIBUTION_REFUTED, fixTarget: true,
        reason: `this fix-pr task's target PR, but authored by ${author}, not ${knownLogin}` };
    }
    const queued = String(fixTarget.head_sha || '').trim().toLowerCase();
    const head = String(meta.headRefOid || '').trim().toLowerCase();
    if (!queued || !head) {
      return { status: PR_ATTRIBUTION_UNKNOWN, fixTarget: true,
        reason: "this fix-pr task's target PR; could not tell whether its head moved since dispatch" };
    }
    if (head === queued) {
      return { status: PR_ATTRIBUTION_REFUTED, fixTarget: true,
        reason: `this fix-pr task's target PR, but its head is still ${queued.slice(0, 12)} as dispatched; no fix was pushed` };
    }
    // head_sha is the head when the hub QUEUED the PR, not when this task
    // started: a push between queueing and dispatch, or by someone else, also
    // moves it. Only a head commit made during this task counts as its fix.
    const commits = Array.isArray(meta.commits) ? meta.commits : [];
    const headCommit = commits.find(c => c && String(c.oid || '').trim().toLowerCase() === head);
    const committedAt = headCommit ? parseTs(headCommit.committedDate) : null;
    if (!(startedAt > 0) || committedAt === null) {
      return { status: PR_ATTRIBUTION_UNKNOWN, fixTarget: true,
        reason: `this fix-pr task's target PR; its head moved to ${head.slice(0, 12)}, but could not tell whether that commit was made during this task` };
    }
    if (committedAt < startedAt - PR_ATTRIBUTION_CLOCK_SKEW_MS) {
      return { status: PR_ATTRIBUTION_REFUTED, fixTarget: true,
        reason: `this fix-pr task's target PR, but its head ${head.slice(0, 12)} was committed ${headCommit.committedDate}, before this task started; no fix was pushed by this task` };
    }
    return { status: PR_ATTRIBUTION_CONFIRMED, fixTarget: true,
      reason: `this fix-pr task's target PR; its head moved from ${queued.slice(0, 12)} to ${head.slice(0, 12)} during this task` };
  }

  if (startedAt > 0) {
    const mergedAt = parseTs(meta.mergedAt);
    if (mergedAt !== null && mergedAt < startedAt - PR_ATTRIBUTION_CLOCK_SKEW_MS) {
      return {
        status: PR_ATTRIBUTION_REFUTED,
        reason: `merged ${meta.mergedAt} — before this task started`,
      };
    }
    const createdAt = parseTs(meta.createdAt);
    if (createdAt !== null && createdAt < startedAt - PR_ATTRIBUTION_CLOCK_SKEW_MS) {
      return {
        status: PR_ATTRIBUTION_REFUTED,
        reason: `created ${meta.createdAt} — before this task started`,
      };
    }
  }

  const author = meta.author && typeof meta.author === 'object' ? (meta.author.login || '') : '';
  if (knownLogin && author && author.toLowerCase() !== knownLogin.toLowerCase()) {
    return {
      status: PR_ATTRIBUTION_REFUTED,
      reason: `authored by ${author}, not ${knownLogin}`,
    };
  }

  return { status: PR_ATTRIBUTION_CONFIRMED, reason: 'authored by this contributor during this task' };
}

// fixPRTargetFor returns the fix_prs entry (repo, number, head_sha, and
// rerouted_from when rerouted) of a fix-pr task that url names, or null when
// the task is not a fix-pr task or url is not one of its target PRs. A task
// without fix_prs names its single PR as repo#number, as fixPRKeys() reads it.
function fixPRTargetFor(task, url) {
  if (!task || task.kind !== FIX_PR_KIND) return null;
  const m = /^https:\/\/github\.com\/([^/]+\/[^/]+)\/pull\/(\d+)(?:[/?#]|$)/i.exec(String(url || ''));
  if (!m) return null;
  const key = `${m[1].toLowerCase()}#${m[2]}`;
  const prs = Array.isArray(task.fix_prs) && task.fix_prs.length
    ? task.fix_prs
    : [{ repo: task.repo, number: task.number, head_sha: task.head_sha }];
  return prs.find(p => p && p.repo && p.number && `${String(p.repo).toLowerCase()}#${p.number}` === key) || null;
}

// ── "No such pull request" is an answer, not a failed lookup ─────────────────
//
// verifyTaskPR() used to run gh with `2>/dev/null` and call every failure
// UNKNOWN, on the rule that a lookup which could not be made must never
// discard a real PR. That rule is right, but one failure is not of that kind:
// GitHub answering that the pull request does not exist. It was read as "could
// not look" all the same, an UNKNOWN candidate is reported, and so the relay
// reported pull requests that were never there.
//
// It took #7862's synthesis to make that routine. "PR #N" on a verdict line
// becomes `https://github.com/<task repo>/pull/N`, and an agent that cites a
// pull request in ANOTHER repository by its number gets a URL that names
// nothing. Observed live on four tasks across two backends: a task in
// org/repo-a reported org/repo-a/pull/1739 where 1739 was a pull request in
// org/common; the next task, in org/repo-b, reported org/repo-b/pull/1739 off
// the same number; a third reported a number its previous task had cited from
// a sibling repository. The hub answered 404 for each and booked the
// completion idle as "relay reported a pull request the hub could not verify".
// A completion that reports a PR carries no idle reason (idleReasonWireFields),
// so that sentence was all the record said, and what the agent had printed (in
// those tasks, that its push had been rejected) was nowhere on the hub.
//
// What gh prints, checked against gh 2.106.0: `gh pr view <url> --json ...`
// resolves the URL's number through GraphQL, exits 1 with nothing on stdout,
// and writes one line to stderr:
//
//   GraphQL: Could not resolve to a PullRequest with the number of 1739. (repository.pullRequest)
//
// The matcher is deliberately narrow, because a false "not found" costs a real
// PR its credit while a false "could not look" only leaves today's behaviour:
//
// only the GraphQL sentence above, the one answer that was observed. It names
// the PullRequest, so the repository resolved and the number did not. (A
// token that can see a private repository but not read its pull requests
// should get "Resource not accessible", which stays UNKNOWN; that was not
// checked against such a token.)
//
// Deliberately NOT matched, and so still UNKNOWN: "Could not resolve to a
// Repository" and any `HTTP 404`, the pull request's own REST path
// (`.../pulls/N`) included. GitHub gives the same 404 for a repository the
// token cannot see as for a missing pull request, so it says nothing about
// the pull request. gh's "no pull requests found" is its by-branch wording,
// which a lookup by URL never prints and which can be wrong about a fresh
// pull request. Every auth, rate-limit, network and timeout failure is
// UNKNOWN as before, and so is a gh that is not installed ("command not
// found" is not this "not found").
const PR_LOOKUP_NOT_FOUND_RES = [
  /Could not resolve to a PullRequest with the number of \d+/i,
];

// prLookupSaysNotFound says whether gh's stderr is GitHub answering that the
// pull request does not exist. PURE, so the wordings are testable without a gh
// binary. Anything that is not a string is "did not say so".
function prLookupSaysNotFound(stderr) {
  if (typeof stderr !== 'string' || !stderr) return false;
  return PR_LOOKUP_NOT_FOUND_RES.some(re => re.test(stderr));
}

// PR_LOOKUP_ERROR_MAX_CHARS bounds how much of a failed lookup is repeated in
// the evidence reason, which resolveTaskPR() logs. With stderr captured, Node
// appends all of it to the error's message, and gh can print a page of it.
const PR_LOOKUP_ERROR_MAX_CHARS = 200;

// prLookupErrorDetail is what a failed lookup said, fit to log: gh's stderr
// when it wrote any (else the error's own message), on one line, scrubbed by
// redactTokens() and cut at PR_LOOKUP_ERROR_MAX_CHARS. The text is only ever
// logged; it is never passed to a shell.
function prLookupErrorDetail(e) {
  const stderr = e && e.stderr ? String(e.stderr) : '';
  const raw = stderr.trim() ? stderr : String((e && e.message) || '');
  const flat = redactTokens(raw.replace(/\s+/g, ' ').trim()) || 'unknown error';
  return flat.length > PR_LOOKUP_ERROR_MAX_CHARS ? `${flat.slice(0, PR_LOOKUP_ERROR_MAX_CHARS)}...` : flat;
}

// verifyTaskPR is the effectful half: ask gh about the candidate, then apply the
// pure rules above. Bounded and non-fatal — a gh that is missing, rate-limited
// or offline yields UNKNOWN, never a refutation. The one failure that IS a
// refutation is GitHub saying the pull request does not exist
// (prLookupSaysNotFound): that is a fact about the candidate, not about the
// lookup. `notFound` marks it so the log can say the number names nothing
// rather than that the agent researched it.
function verifyTaskPR(url, opts) {
  if (!url) return { status: PR_ATTRIBUTION_UNKNOWN, reason: 'no candidate URL' };
  if (opts && opts.task && opts.task.forge === 'forgejo') {
    try {
      const task = opts.task;
      const base = forgejoBase(task);
      const prefix = `${base}/${task.repo}/pulls/`;
      if (!base || !url.startsWith(prefix) || !/^\d+$/.test(url.slice(prefix.length))) throw new Error('invalid PR');
      const pr = forgejoAPI(task, 'GET', `/repos/${task.repo}/pulls/${url.slice(prefix.length)}`);
      // The hub names the Forgejo user the credential acts as; GET /user is
      // only the fallback, since a repository-limited credential may not read it.
      let login = typeof task.forge_login === 'string' ? task.forge_login.trim() : '';
      if (!login) {
        const user = forgejoAPI(task, 'GET', '/user');
        login = user && typeof user.login === 'string' ? user.login.trim() : '';
      }
      if (!login || !pr || !pr.user || !pr.user.login) throw new Error('missing author');
      const branch = forgejoTaskBranch(task);
      const head = pr.head && typeof pr.head.ref === 'string' ? pr.head.ref : '';
      if (!branch || head !== branch) {
        return { status: PR_ATTRIBUTION_REFUTED, reason: `opened from ${head || 'an unknown branch'}, not this task's branch ${branch}` };
      }
      const evidence = prAttributionEvidence({ author: pr.user, createdAt: pr.created_at, mergedAt: pr.merged_at }, { ...opts, contributorLogin: login });
      // The integration user is shared across tasks, and so is push access to
      // the task branch; author, timestamp and branch can refute a PR but
      // cannot prove which task opened it.
      return evidence.status === PR_ATTRIBUTION_REFUTED ? evidence :
        { status: PR_ATTRIBUTION_UNKNOWN, reason: 'shared Forgejo integration user cannot identify this task' };
    } catch (_) {
      return { status: PR_ATTRIBUTION_UNKNOWN, reason: 'could not query Forgejo' };
    }
  }
  let meta = null;
  try {
    // stderr is piped, not inherited and not sent to /dev/null: it is how the
    // two kinds of failure are told apart, and the only place it goes is the
    // catch below.
    const raw = execSync(
      `gh pr view ${shellQuote(url)} --json url,author,createdAt,mergedAt,state,headRefOid,commits`,
      { encoding: 'utf8', timeout: 20000, stdio: ['ignore', 'pipe', 'pipe'] }
    );
    meta = JSON.parse(raw);
  } catch (e) {
    if (prLookupSaysNotFound(e && e.stderr ? String(e.stderr) : '')) {
      const named = /^https:\/\/github\.com\/([^/]+\/[^/]+)\/pull\/\d+/.exec(url);
      return {
        status: PR_ATTRIBUTION_REFUTED,
        reason: `no such pull request in ${named ? named[1] : 'that repository'}`,
        notFound: true,
      };
    }
    return {
      status: PR_ATTRIBUTION_UNKNOWN,
      reason: `could not query GitHub for ${url}: ${prLookupErrorDetail(e)}`,
    };
  }
  const evidence = prAttributionEvidence(meta, opts);
  if (evidence.status === PR_ATTRIBUTION_CONFIRMED && meta && meta.headRefOid) {
    evidence.headSha = String(meta.headRefOid).trim().toLowerCase();
  }
  return evidence;
}

// resolveTaskPR turns a pane scrape into the two decisions the completion site
// needs: what to REPORT as this task's PR, and whether that PR is strong enough
// to outrank an explicit HIVE_VERDICT.
//
// The split is the point (#6662 suggestion 3). A regex hit on scrollback prose
// is much weaker evidence than a sentinel the agent deliberately printed, so
// only a CONFIRMED PR suppresses the verdict. An UNKNOWN one is still reported
// as a best-effort audit trail — dropping it on a transient gh failure would
// start losing real PRs — but it no longer gets to silently overrule the agent.
//
// A refutation is a verdict on ONE candidate, not on the pane (#7789). The
// agent is told to look for prior PRs before it works, so a researched PR
// above its own is the normal shape of a pane that shipped something — and
// stopping at the first refutation credited exactly those tasks with nothing.
// Candidates come from detectPRURLs() already ranked (the verdict line's URL
// first, then newest-printed first), each refuted one is logged as before,
// and the walk continues until a candidate survives.
//
// A candidate GitHub says does not exist is refuted like any other (see
// prLookupSaysNotFound): the walk moves on to the next one, and when nothing
// survives no PR is reported and the agent's verdict and reason go to the hub
// as it printed them. For a `complete` that leaves the #7862 follow-up to ask
// for the PR the verdict claimed, which is the right question to put to it.
//
// PR_ATTRIBUTION_MAX_LOOKUPS bounds the gh calls. Each is a blocking, up to
// 20-second execSync in the tick loop, and a pane that rendered `gh pr view`
// for a dozen prior PRs must not spend minutes refuting them one by one. The
// ranking puts the agent's own PR at the front, so the cap is a backstop, not
// something a normal pane reaches.
const PR_ATTRIBUTION_MAX_LOOKUPS = 8;

function resolveTaskPR(lines, opts) {
  const o = opts || {};
  const candidates = detectPRURLs(lines, o.repo, o.task);
  if (candidates.length === 0) return { url: '', evidence: null, suppressesVerdict: false };
  let evidence = null;
  const budget = Math.min(candidates.length, PR_ATTRIBUTION_MAX_LOOKUPS);
  for (let i = 0; i < budget; i++) {
    const candidate = candidates[i];
    evidence = verifyTaskPR(candidate, o);
    if (evidence.status === PR_ATTRIBUTION_REFUTED) {
      if (evidence.notFound) {
        console.log(`Ignoring PR ${candidate} for ${o.taskId || 'task'}: ${evidence.reason}; ` +
          `the pane cited it, most likely a pull request or issue number from another repository`);
        continue;
      }
      if (evidence.fixTarget) {
        console.log(`Not crediting PR ${candidate} to ${o.taskId || 'task'}: ${evidence.reason} (hivecommons/hive#22731)`);
        continue;
      }
      console.log(`Ignoring PR ${candidate} for ${o.taskId || 'task'} — not this task's work (${evidence.reason}); ` +
        `it was visible in the pane because the agent researched it (kubestellar/hive#6662)`);
      continue;
    }
    if (evidence.status === PR_ATTRIBUTION_UNKNOWN) {
      console.log(`Detected PR for ${o.taskId || 'task'}: ${candidate} (UNVERIFIED — ${evidence.reason}; ` +
        `reporting it, but not letting it override the agent's verdict)`);
      return { url: candidate, evidence, suppressesVerdict: false };
    }
    console.log(`Detected PR for ${o.taskId || 'task'}: ${candidate}`);
    return { url: candidate, evidence, suppressesVerdict: true };
  }
  if (candidates.length > budget) {
    console.warn(`Stopped verifying PR candidates for ${o.taskId || 'task'} after ${budget} refutations; ` +
      `${candidates.length - budget} more PR URL(s) on the pane were not checked (#7789)`);
  }
  // Every candidate examined was refuted: the last refutation stands in for the
  // pane, exactly as the single refutation did before.
  return { url: '', evidence, suppressesVerdict: false };
}

// ── The HIVE_VERDICT: sentinel family (kubestellar/hive#3987, #5376) ─────────
//
// The hub's task prompt asks the agent to end a task by printing ONE line of
// the exact form
//
//   HIVE_VERDICT: <verdict> — <short reason>
//
// Four verdicts are defined:
//
//   no_work_needed  (#3987) — the agent affirmatively determined there is
//     NOTHING shippable (the remainder is gated on an unanswered maintainer
//     decision, or merged PRs already cover it). Reported on task_complete as
//     verdict/verdict_reason so the hub parks the issue for the long
//     offer-suppression window instead of re-offering it every short-cooldown
//     period forever (the #2547 shape that escalation only bounded).
//
//   blocked         (hivecommons/hive#7924) — no_work_needed's sibling for
//     the case where nothing in THIS repo can change until something outside
//     it lands: another repo's release or build, a dependency that has not
//     published, an external service. utah#100 reached exactly that verdict
//     (the packages had recipes but no factory image carried them yet) and,
//     booked as a plain no_work_needed, the hub re-ran the same ten minutes
//     of research on the 4h backoff and threw the finding away. Reported as
//     verdict 'blocked'; the hub holds the issue for the full with-PR
//     cooldown, and when the task credential can write issues the relay
//     applies the repo's `blocked` label (markIssueBlocked below) so the
//     hub's existing admission gate withholds it until a human clears the
//     label. `no_work_needed — blocked: <reason>` is accepted as the same
//     verdict, for an agent that reaches for the older sentinel first.
//
//   wrong_base     (hivecommons/hive#13146) — the issue is actionable, but
//     the referenced code is absent from the dispatched base and exists on a
//     different release branch. The target branch travels on the wire for the
//     hub to validate and retain as the next dispatch's base. It is never an
//     already-done verdict.
//
//   complete        (#5376) — the agent is DONE with the task, whatever it
//     shipped. This is the completion signal the interactive relay lacked:
//     before it, "is this task done" was inferred from the vendor's terminal
//     rendering (see classifyTmuxPane), which produced thirteen separate
//     issues (#1566, #4026, #4064, #4067, #4078, #4080, #4128, #4182, #4265,
//     #5094, #5121, #5156, #5162) as one CLI after another restyled its
//     chrome. Chrome is a vendor's cosmetic output; this line is the agent's
//     own statement. Only the second is a contract.
//
// All three are parsed by ONE anchored, echo-guarded scanner below,
// deliberately: the anti-false-positive handling is the hard-won part and
// there must not be a second copy of it to drift.
//
// The marker spelling must stay in sync with buildTaskPrompt in
// src/pkg/dashboard/contribute_task_prompt.go.
const HIVE_VERDICT_NO_WORK = 'no_work_needed';
const HIVE_VERDICT_COMPLETE = 'complete';
const HIVE_VERDICT_BLOCKED = 'blocked';
const HIVE_VERDICT_WRONG_BASE = 'wrong_base';
// Every sentinel the scanner recognises, for the callers that want "any
// verdict at all" (completion, the #5650 delivery baseline, PR-URL ranking).
const HIVE_VERDICT_TOKENS = [
  HIVE_VERDICT_COMPLETE, HIVE_VERDICT_NO_WORK, HIVE_VERDICT_BLOCKED, HIVE_VERDICT_WRONG_BASE,
];
// The `no_work_needed — blocked: <reason>` spelling (#7924): the older
// sentinel with the blocked marker as the reason's first word. Read as the
// blocked verdict, with the marker stripped from the reason.
const NO_WORK_BLOCKED_REASON_RE = /^blocked\s*(?:(?:[:—–-])|(?:(?:on|by)\b))\s*/i;
// BLOCKED_TOOLING_FAILURE_RE (hivecommons/hive#11775, #11776): a blocked
// verdict whose reason describes the CONTRIBUTOR'S OWN tooling failing — the
// push to the fork rejected, a token without the `workflow` scope, permission
// denied, the gh/git wrappers, a stale fork — is not blocked on anything
// outside the repository. Bob's agent printed exactly that for two issues it
// could not push, the relay labelled both `blocked`, and the fleet-wide
// workflow gate parked them with no PR and nothing coming to release them.
// Such a verdict is demoted on the relay: no label, no blocked marker on the
// wire, so the hub books an ordinary idle completion and re-offers the issue
// to a contributor whose tooling works. Keep in sync with
// blockedVerdictToolingFailurePattern in
// src/pkg/dashboard/contribute_blocked_tooling.go, which is the hub's own
// defence for relays older than this one.
// CONTRIBUTOR_CREDENTIAL_NOUN names the contributor's own GitHub credential:
// GH_TOKEN, a personal access token, "my token". A bare "token" or
// GITHUB_TOKEN is left out: those are as often a repository secret or the
// Actions token, whose fix is an owner's. Same as contributorCredentialNoun in
// src/pkg/dashboard/contribute_blocked_tooling.go.
const CONTRIBUTOR_CREDENTIAL_NOUN = String.raw`(?:\bGH_TOKEN\b|\bPATs?\b|\bpersonal access tokens?\b|\bfine[\s-]grained (?:personal access )?tokens?\b|\b(?:my|the contributor'?s?|the task) (?:GitHub |gh |own )?(?:token|credentials?)\b)`;
const BLOCKED_TOOLING_FAILURE_RE = new RegExp([
  String.raw`\bpush(?:ed|ing)?\b.{0,80}\b(?:rejected|denied|refused|failed|forbidden|not permitted)\b`,
  String.raw`\b(?:rejected|denied|refused|failed|cannot|can't|could not|unable to)\b.{0,40}\bpush\b`,
  String.raw`\b(?:token|credential|PAT)s?\b.{0,60}\b(?:lacks?|lacking|missing|without|does not (?:have|carry|include|grant)|doesn't (?:have|carry|include|grant)|no|insufficient)\b.{0,40}\b(?:scope|permission)s?\b`,
  String.raw`\b(?:workflow|repo|write)\s+scope\b`,
  String.raw`\bHTTP\s*40[13]\b`, String.raw`\b40[13]\s+forbidden\b`, String.raw`\b401\s+unauthorized\b`,
  String.raw`\bpermission denied\b`,
  String.raw`\bauthentication failed\b`,
  String.raw`\b(?:gh|go|git)[\s-]wrapper\b`,
  String.raw`\bfork(?:'s)?\b.{0,80}\b(?:behind|out[\s-]of[\s-]date|stale|sync(?:ed|ing)?|diverged)\b`,
  String.raw`\bsync(?:ing)?\b.{0,40}\bfork\b`,
  // hivecommons/hive#24385: the contributor's own GitHub credential refused by
  // policy ("GH_TOKEN fine-grained token lifetime exceeds 366 days", "org
  // rejects PAT"). Each names the contributor's credential, never a repository
  // secret or setting, which stays an owner-action block.
  String.raw`${CONTRIBUTOR_CREDENTIAL_NOUN}.{0,120}\b(?:lifetime|expir(?:ed|es|y|ation)|revoked|rejected|refused|not (?:allowed|accepted|permitted)|forbidden|denied|invalid|disallow(?:s|ed)?|policy|exceeds?)\b`,
  String.raw`\b(?:org|organi[sz]ation)s?\b.{0,40}\b(?:rejects?|rejected|refuses?|refused|forbids?|forbidden|blocks?|blocked|disallows?|disallowed|does not (?:allow|accept)|doesn't (?:allow|accept))\b.{0,40}${CONTRIBUTOR_CREDENTIAL_NOUN}`,
  String.raw`(?:\b(?:cannot|can't|could not|couldn't|unable to|failed to)\s+(?:create|open)\b.{0,60}\b(?:PR|pull request)s?\b|\b(?:PR|pull request)s?\b.{0,60}\b(?:could not|couldn't|cannot|can't) be (?:created|opened)\b).{0,120}(?:${CONTRIBUTOR_CREDENTIAL_NOUN}|\bHTTP\s*40[13]\b|\b40[13]\b)`,
].join('|'), 'i');

// isToolingFailureBlockedReason says whether a blocked verdict's reason is the
// contributor's own environment failing rather than an external dependency.
function isToolingFailureBlockedReason(reason) {
  reason = String(reason || '').trim();
  return !!reason && BLOCKED_TOOLING_FAILURE_RE.test(reason);
}
// BLOCKED_ON_PERSON_RE (hivecommons/hive#12376): a blocked verdict whose
// reason says a PERSON must act — an org admin must restore an app install, a
// maintainer has to apply a change, only an owner can grant access — is not
// waiting on another item. Labelled `blocked` it read the same as an external
// dependency: no owner, no "What to reply", nothing in the inbox. Such a
// verdict is routed to the parking path a person answers (NEEDS_HUMAN_LABEL).
// BLOCKED_ON_ITEM_RE wins over it: a reason that names another issue/PR, an
// upstream or a release is waiting on that item, so it keeps `blocked`.
const BLOCKED_PERSON_ROLE = String.raw`(?:human|person|(?:org(?:anization)?\s+|repo(?:sitory)?\s+)?(?:admin(?:istrator)?|owner|maintainer|operator)s?)`;
const BLOCKED_ON_PERSON_RE = new RegExp([
  String.raw`\b${BLOCKED_PERSON_ROLE}\b.{0,40}\b(?:must|needs? to|has to|have to|is required to)\b`,
  String.raw`\b(?:requires?|needs?|waiting (?:on|for))\s+(?:an?\s+|the\s+)?${BLOCKED_PERSON_ROLE}\b`,
  String.raw`\bonly\s+(?:an?\s+|the\s+)?${BLOCKED_PERSON_ROLE}\b.{0,30}\bcan\b`,
  String.raw`\bmanual(?:ly)?\s+(?:action|step|intervention|approval)\b`,
].join('|'), 'i');
const BLOCKED_ON_ITEM_RE = /\b[\w.-]+\/[\w.-]+#\d+\b|(?:^|[\s(])#\d+\b|\bupstream\b|\brelease[sd]?\b|\bpublish(?:es|ed|ing)?\b/i;

// isPersonBlockedReason says whether a blocked verdict's reason waits on a
// person rather than on another item. Tooling failures are classified first
// (isToolingFailureBlockedReason) and never reach this.
function isPersonBlockedReason(reason) {
  reason = String(reason || '').trim();
  return !!reason && BLOCKED_ON_PERSON_RE.test(reason) && !BLOCKED_ON_ITEM_RE.test(reason);
}

// ENVIRONMENT_FAILURE_REASON_PATTERNS (hivecommons/hive#14832): a verdict whose
// reason says the agent's OWN runtime cannot run commands at all. On Ubuntu's
// AppArmor user-namespace restriction, Claude's native sandbox started, then
// every Bash call failed (`apply-seccomp: write /proc/self/setgroups ...`), and
// the agent printed `HIVE_VERDICT: complete — environment failure: Bash tool
// broken ...`. Booked as complete, the hub counted it as a finished task and
// the relay took the next issue to drop it the same way. Such a verdict — under
// any token except wrong_base — is read as blocked on this contributor's own
// environment and handed back as an `environment` task failure (see
// finishCurrentTask), never labelled and never booked as completed.
//
// Kept deliberately narrow: each entry names the runtime itself being broken,
// not a repository problem the agent could legitimately report. A verdict
// backed by a PR this task opened is unaffected — a confirmed PR suppresses the
// verdict before it is acted on.
const ENVIRONMENT_FAILURE_REASON_PATTERNS = [
  String.raw`\benvironment(?:al)?\s+(?:failure|failed|is broken|broken)\b`,
  String.raw`\bbroken\s+(?:environment|sandbox)\b`,
  String.raw`\b(?:bash|shell)\s+tool\b.{0,40}\b(?:broken|unusable|unavailable)\b`,
  String.raw`\bsandbox\b.{0,40}\b(?:is |was )?(?:broken|unusable)\b`,
  String.raw`\bevery\s+(?:shell\s+|bash\s+)?command\b.{0,60}\bfail(?:s|ed|ing)?\b`,
  String.raw`\bapply-seccomp\b`,
  String.raw`/proc/self/setgroups\b`,
];
const ENVIRONMENT_FAILURE_REASON_RE = new RegExp(ENVIRONMENT_FAILURE_REASON_PATTERNS.join('|'), 'i');

// isEnvironmentFailureReason says whether a verdict's reason reports the
// agent's own runtime as unable to run commands.
function isEnvironmentFailureReason(reason) {
  reason = String(reason || '').trim();
  return !!reason && ENVIRONMENT_FAILURE_REASON_RE.test(reason);
}
const NO_WORK_NEEDS_DECISION_REASON_RE = /^(?:decision|needs[_ -]?decision|maintainer[_ -]?decision)\s*[:—–-]\s*/i;
const NATURAL_NEEDS_DECISION_REASON_RE = /(?:maintainer|design|policy|approval|\/approve).{0,80}(?:decision|approval|\/approve)|(?:decision|approval).{0,80}maintainer/i;
const ALREADY_DONE_REASON_KIND = 'already_done';
const ALREADY_DONE_MERGED_PR_RE = /\bmerged\s+(?:pull\s+request|PR)\s*#(\d+)\b/i;
const ALREADY_DONE_TEXT_RE = /\b(?:already\s+(?:resolved|fixed|implemented|merged|done)|no[-\s]?op)\b/i;
// ALREADY_DONE_AWAITS_NEXT_RUN_RE matches a no_work_needed reason saying the
// issue closes itself or waits on a future green/passing build or workflow run
// (hivecommons/hive#23245). The relay must not stamp hive/already-done until
// that run is actually observed green.
const ALREADY_DONE_AWAITS_NEXT_RUN_RE = /\b(?:(?:will\s+)?(?:self[- ]?close[sd]?|close[sd]?\s+(?:itself|on\s+its\s+own|automatically)|auto[- ]?close[sd]?)|(?:will\s+)?close[sd]?\s+(?:on|after|once|with|when)\b[^.\n]{0,60}\b(?:next|first|new|scheduled|green|passing)\s+(?:workflow\s+|package\s+|scheduled\s+|green\s+|passing\s+)?(?:run|build|publish|check)|(?:pending|awaiting|awaits|waiting\s+(?:on|for)|until|after|once)\s+(?:the\s+|a\s+)?(?:next|first|new|upcoming|scheduled)\s+(?:green\s+|passing\s+|scheduled\s+|workflow\s+|package\s+)?(?:run|build|publish|check))\b/i;
const COMMIT_SHA_RE = /\b[0-9a-f]{7,40}\b/i;
const ALREADY_DONE_WORKFLOW_LABEL = process.env.HIVE_ALREADY_DONE_LABEL || 'hive/already-done';

// isNoWorkVerdict says whether a verdict object is one of the "nothing this
// dispatch can ship" family. A confirmed PR overrides all three in the same
// way, while the hub gives each outcome different routing/cooldown semantics.
function isNoWorkVerdict(v) {
  return !!v && (v.verdict === HIVE_VERDICT_NO_WORK ||
    v.verdict === HIVE_VERDICT_BLOCKED ||
    v.verdict === HIVE_VERDICT_WRONG_BASE);
}

// verdictWireFields renders a terminal no-PR verdict (or null) as the
// task_complete fields the hub reads. A blocked verdict goes on the wire as
// `verdict: no_work_needed` plus `verdict_blocked: true` — the marker, not a
// new token — so a hub that predates #7924 sees exactly the no_work_needed it
// already books. `wrong_base` is deliberately a new token plus a separately
// parsed target branch: an older hub safely treats it as idle and re-offers
// instead of suppressing the issue as already done. A current hub validates
// and persists that branch (normalizeCompletionVerdict in
// src/pkg/dashboard/contribute_ledgers.go).
function verdictWireFields(noWork) {
  if (!isNoWorkVerdict(noWork)) return {};
  if (noWork.verdict === HIVE_VERDICT_WRONG_BASE) {
    return {
      verdict: HIVE_VERDICT_WRONG_BASE,
      verdict_reason: noWork.reason,
      verdict_target_branch: noWork.targetBranch,
    };
  }
  // A tooling-failure blocked verdict goes out with its reason but NO verdict
  // (hivecommons/hive#11775): the hub books it idle on the short cooldown, and
  // the reason still reaches its log and run record.
  if (noWork.toolingFailure) return { verdict_reason: noWork.reason };
  const alreadyDone = alreadyDoneVerdictFields(noWork.reason);
  return {
    verdict: HIVE_VERDICT_NO_WORK,
    verdict_reason: noWork.reason,
    ...alreadyDone,
    verdict_blocked: noWork.verdict === HIVE_VERDICT_BLOCKED ? true : undefined,
    verdict_needs_decision: noWork.needsDecision ? true : undefined,
  };
}

// A completion with no PR and no no-work-family verdict used to reach the hub
// with no reason at all: it logged `verdict=idle verdict_reason=""`, booked the
// no-PR cooldown, re-offered the issue, and nobody could say why the relay
// dropped it without reading the relay's own pane. The agent's sentence after
// `HIVE_VERDICT: complete —` was parsed and then thrown away.
//
// idleReasonWireFields is that reason, as `verdict_reason` and deliberately
// WITHOUT a `verdict` token: the hub keeps booking the completion as idle, and
// a hub that predates this reads exactly the shape a tooling-failure blocked
// verdict already sends (verdictWireFields above), which it logs and records
// and does nothing else with.
//
//   - not an issue task (a fix-pr or review task ends with no new PR by
//     design): nothing, as before;
//   - a PR is attributed to the task: nothing (the PR is the result);
//   - a no-work-family verdict (no_work_needed, blocked, wrong_base): nothing,
//     verdictWireFields owns those and they are unchanged;
//   - `complete` with no PR: the agent's own sentence, marked as the agent's;
//   - no verdict at all: the relay says so.
//
// The reason is read off a pane capture redactTokens() already scrubbed, and
// `verdict_reason` is one of FRAME_TRUNCATABLE_FIELDS, so it is bounded and
// scrubbed exactly as the existing verdict reasons are.
const IDLE_REASON_NO_CONCLUSION = 'agent exited without a conclusion';
const IDLE_REASON_COMPLETE_NO_PR = 'agent reported complete without a pull request';

function idleReasonWireFields({ kind, prURL, noWork, verdict } = {}) {
  if (kind !== 'issue' || prURL || isNoWorkVerdict(noWork)) return {};
  if (!verdict) return { verdict_reason: IDLE_REASON_NO_CONCLUSION };
  const said = String(verdict.reason || '').trim();
  return {
    verdict_reason: said
      ? `${IDLE_REASON_COMPLETE_NO_PR}: ${said}`
      : `${IDLE_REASON_COMPLETE_NO_PR} and gave no reason`,
  };
}

function alreadyDoneVerdictFields(reason) {
  reason = String(reason || '');
  if (!ALREADY_DONE_MERGED_PR_RE.test(reason) && !ALREADY_DONE_TEXT_RE.test(reason)) return {};
  const evidence = {};
  const pr = ALREADY_DONE_MERGED_PR_RE.exec(reason);
  if (pr) evidence.pr = Number(pr[1]);
  const sha = COMMIT_SHA_RE.exec(reason);
  if (sha && /[a-f]/i.test(sha[0])) evidence.commit = sha[0];
  return {
    verdict_reason_kind: ALREADY_DONE_REASON_KIND,
    evidence: Object.keys(evidence).length ? evidence : undefined,
  };
}

// alreadyDoneCitesRef says whether an already-done reason names something the
// hub can verify: the structured evidence (a merged PR or a commit SHA), a
// bare `#N`, or a pull-request URL. "Already resolved" alone cites nothing,
// and the hub then refuses the label ("cited no PR or commit the hive could
// verify"), so the relay must not have applied it (utah-packages#1175).
function alreadyDoneCitesRef(reason) {
  const evidence = alreadyDoneVerdictFields(reason).evidence;
  if (evidence && (evidence.pr > 0 || evidence.commit)) return true;
  return /(?:^|[^\w&])#\d+\b|\/pull\/\d+\b/.test(String(reason || ''));
}

function alreadyDoneAwaitsNextRun(reason) {
  return ALREADY_DONE_AWAITS_NEXT_RUN_RE.test(String(reason || ''));
}

function isAlreadyDoneNoWork(noWork) {
  if (!noWork || noWork.verdict !== HIVE_VERDICT_NO_WORK) return false;
  return alreadyDoneVerdictFields(noWork.reason).verdict_reason_kind === ALREADY_DONE_REASON_KIND;
}

// PANE_BORDER_CHROME_RE matches the frame and scrollbar glyphs a TUI draws at
// the edge of its pane (box drawing U+2500-U+257F, the left one-eighth block
// some backends use as a gutter, and an ASCII pipe), together with the padding
// around them. hivecommons/hive#22046: the Copilot CLI pads a short verdict
// line to the pane width and closes it with a heavy vertical (U+2503), so the
// captured reason was `v6`, 178 spaces, then `┃`.
const PANE_BORDER_CHROME_TRAILING_RE = /[\s\u2500-\u257F\u258E|]+$/;
const PANE_BORDER_CHROME_LEADING_RE = /^[\s\u2500-\u257F\u258E|]+/;

// stripPaneBorderChrome removes TUI border chrome and padding from both ends
// of a captured pane value. Chrome in the middle of the text is left alone.
function stripPaneBorderChrome(text) {
  return String(text || '').replace(PANE_BORDER_CHROME_TRAILING_RE, '').replace(PANE_BORDER_CHROME_LEADING_RE, '');
}

// wrongBaseTarget accepts exactly `vN` (optionally `target:vN`). Border chrome
// is stripped first (#22046); anything else after the branch still fails.
function wrongBaseTarget(reason) {
  const match = /^(?:target(?: branch)?\s*[:=]\s*)?(v[0-9]+)$/i.exec(stripPaneBorderChrome(reason));
  return match ? match[1].toLowerCase() : undefined;
}

// hiveVerdictLineRe builds the one regex that recognises a sentinel line, for
// any subset of the verdict tokens. Groups: 1 = optional Markdown emphasis
// opener, 2 = the verdict token, 3 = the rest of the line (the reason).
//
// Anchored at line start: the task PROMPT quotes the marker mid-sentence
// ("...the exact form 'HIVE_VERDICT: ...'"), and an anchored match keeps
// that instruction echo from reading as the agent's own verdict. Codex
// renders its completed assistant messages with a leading bullet (•,
// U+2022) and Claude Code with a filled circle (●, U+25CF) — presentation
// chrome rather than part of the verdict. Some backends also wrap the whole
// line in Markdown emphasis (for example **HIVE_VERDICT: complete — done**),
// which is likewise presentation rather than sentinel content. The claude
// glyph was missing
// until bin/test_backend_smoke.sh drove a REAL claude pane through the
// relay: the agent printed the sentinel, this regex missed it, and every
// interactive claude completion silently degraded to the chrome_idle
// fallback the sentinel exists to replace.
//
// The verdict token is an alternation of exactly the wanted tokens with a \b
// after it, so "no_work_neededX" and "completely rewrote the parser" are both
// non-matches — a prose line that merely STARTS with a verdict word must not
// become a verdict.
function hiveVerdictLineRe(wanted) {
  const alt = wanted.map(w => w.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')).join('|');
  return new RegExp(`^\\s*(?:[•●]\\s*)?([*_]{1,3})?\\s*HIVE_VERDICT:\\s*(${alt})\\b[\\s:—–-]*(.*)$`, 'i');
}

// isHiveVerdictLine says whether one pane line is a sentinel the agent
// printed (any verdict), with the same anchoring and the same echo
// exclusion detectHiveVerdict() applies. detectPRURLs() uses it to rank a PR
// URL the agent named IN its verdict above one it merely printed (#7789).
function isHiveVerdictLine(line) {
  if (typeof line !== 'string') return false;
  const m = hiveVerdictLineRe(HIVE_VERDICT_TOKENS).exec(line);
  if (!m) return false;
  // The prompt's own "<short reason>" placeholder, wrapped to a line start.
  return !(m[3] || '').trim().startsWith('<');
}

// detectHiveVerdict scans `lines` newest-first for any of `wanted` (an array of
// verdict tokens) and returns { verdict, reason } for the first — i.e. the
// LAST-printed — match, or null.
//
// Returns null rather than throwing on junk input: every caller is on a
// best-effort path reading a terminal capture that may be empty.
function detectHiveVerdict(lines, wanted) {
  const all = detectHiveVerdicts(lines, wanted);
  return all.length > 0 ? withoutPaneIndex(all[0]) : null;
}

// withoutPaneIndex drops the pane index detectHiveVerdicts() carries; the
// single-verdict shape callers compare and log is { verdict, reason, line }.
function withoutPaneIndex(v) {
  const out = { verdict: v.verdict, reason: v.reason, line: v.line };
  if (v.needsDecision) out.needsDecision = true;
  if (v.toolingFailure) out.toolingFailure = true;
  if (v.environmentFailure) out.environmentFailure = true;
  if (v.targetBranch) out.targetBranch = v.targetBranch;
  return out;
}

// detectHiveVerdicts is detectHiveVerdict for EVERY sentinel on the pane,
// newest-first, each carrying its pane index — so a caller can reason about
// the pair an agent prints when it narrates a closing "complete" after its
// real verdict (#7861).
function detectHiveVerdicts(lines, wanted) {
  if (!Array.isArray(lines) || lines.length === 0) return [];
  if (!Array.isArray(wanted) || wanted.length === 0) return [];
  const found = [];
  // The anchoring, chrome tolerance and token boundary are all in
  // hiveVerdictLineRe() above, shared with isHiveVerdictLine().
  const VERDICT_RE = hiveVerdictLineRe(wanted);
  // Scan newest-first so the agent's final conclusion wins over anything it
  // merely quoted or considered earlier in the transcript.
  for (let i = lines.length - 1; i >= 0; i--) {
    const m = VERDICT_RE.exec(lines[i]);
    if (!m) continue;
    const emphasis = m[1] || '';
    // #22046: a TUI may pad the line to the pane width and close it with a
    // border glyph; that chrome is not part of the reason.
    let reason = (m[3] || '').replace(PANE_BORDER_CHROME_TRAILING_RE, '').trim();
    // A matching Markdown delimiter at the far end closes the optional
    // leading emphasis; it is not part of the human-readable reason. Only
    // remove it when an opener was present, so an ordinary reason ending in
    // `*` or `_` is preserved verbatim.
    if (emphasis && reason.endsWith(emphasis)) {
      reason = reason.slice(0, -emphasis.length).trimEnd();
    }
    // tmux may wrap the prompt's instruction so its quoted marker lands at a
    // visual line start; its giveaway is the literal "<short reason>"
    // placeholder. Never treat that echo as a real verdict.
    if (reason.startsWith('<')) continue;
    let verdict = m[2].toLowerCase();
    // #7924: `no_work_needed — blocked: <reason>` is the blocked verdict in
    // the older sentinel's clothing. Promote it whenever the caller would
    // have accepted a no_work_needed at all: the two are booked as one
    // family (isNoWorkVerdict), so no caller that wants one rejects the other.
    let needsDecision = false;
    if (verdict === HIVE_VERDICT_NO_WORK && (NO_WORK_NEEDS_DECISION_REASON_RE.test(reason) || NATURAL_NEEDS_DECISION_REASON_RE.test(reason))) {
      needsDecision = true;
      reason = reason.replace(NO_WORK_NEEDS_DECISION_REASON_RE, '').trim();
    } else if (verdict === HIVE_VERDICT_NO_WORK && NO_WORK_BLOCKED_REASON_RE.test(reason)) {
      verdict = HIVE_VERDICT_BLOCKED;
      reason = reason.replace(NO_WORK_BLOCKED_REASON_RE, '').trim();
    }
    // `line` is the RAW pane line this verdict was read from. progressTick()
    // compares it against the line that was already on the pane when the task's
    // prompt was delivered, which is how a verdict gets attributed to a task at
    // all (#5650).
    // hivecommons/hive#11775: a blocked verdict about the contributor's own
    // push/token/credential failure is demoted — the issue is not blocked on
    // anything outside the repo and must not be labelled as such.
    // hivecommons/hive#14832: a verdict saying the agent's own runtime is
    // broken is blocked on this contributor's environment, whatever token
    // the agent chose — most often `complete`, which the hub would otherwise
    // count as a finished task.
    let environmentFailure = false;
    if (verdict !== HIVE_VERDICT_WRONG_BASE && isEnvironmentFailureReason(reason)) {
      verdict = HIVE_VERDICT_BLOCKED;
      needsDecision = false;
      environmentFailure = true;
    }
    const toolingFailure = verdict === HIVE_VERDICT_BLOCKED && (environmentFailure || isToolingFailureBlockedReason(reason));
    const targetBranch = verdict === HIVE_VERDICT_WRONG_BASE ? wrongBaseTarget(reason) : undefined;
    found.push({ verdict, reason, line: lines[i], index: i, needsDecision, toolingFailure, environmentFailure, targetBranch });
  }
  return found;
}

// Best-effort scan for sentinels that finish without shipping a PR:
// no_work_needed, blocked, and wrong_base. Returns null when no marker is
// found — the hub then treats the completion exactly as an idle one.
function detectNoWorkVerdict(lines) {
  // Classify every token before filtering: a `complete` about a broken
  // environment is rewritten to `blocked` by detectHiveVerdicts (#14940).
  const verdict = detectHiveVerdicts(lines, HIVE_VERDICT_TOKENS).find(isNoWorkVerdict);
  return verdict ? withoutPaneIndex(verdict) : null;
}

// verdictBlockKey joins the newest occurrence of a verdict line with the
// terminal-wrapped lines under it, stopping at a blank line, a new bullet or
// prompt glyph, an input-box border (agy's ──── divider, Claude's ╭─/│ box:
// any box-drawing glyph), another verdict, or a small cap. The input box is
// chrome that moves once the prompt is typed, so it must never join the key.
// A verdict whose first wrapped line matches the previous task's still differs
// here once it wraps onward.
function verdictBlockKey(lines, line) {
  if (!Array.isArray(lines) || typeof line !== 'string') return null;
  const at = lines.lastIndexOf(line);
  if (at < 0) return null;
  const block = [line.trim()];
  for (let i = at + 1; i < lines.length && block.length < 8; i++) {
    const t = typeof lines[i] === 'string' ? lines[i].trim() : '';
    if (!t || /^[•●>❯›$\u2500-\u257F]/.test(t) || isHiveVerdictLine(lines[i])) break;
    block.push(t);
  }
  return block.join('\n');
}

// isStaleVerdict says whether `verdict` is the one already on the pane when the
// current task's prompt was delivered (#5650): same first line AND, when the
// baseline block is known, the same wrapped block (#23646).
function isStaleVerdict(verdict, lines) {
  if (!verdict || verdict.line !== deliveredVerdictBaseline) return false;
  if (typeof deliveredVerdictBaselineBlock !== 'string') return true;
  return verdictBlockKey(lines, verdict.line) === deliveredVerdictBaselineBlock;
}

// detectCompletionVerdict reports whether the agent SAID it finished (#5376).
//
// Every accepted verdict counts as "the agent declared this task over":
// no_work_needed, blocked, and wrong_base are completions too, and requiring
// a second `complete` line after one would make a compliant agent look
// non-compliant.
//
// #7861: when the agent prints BOTH sentinels for the same task — a
// no_work_needed with its real reason, then a narrated "complete" (the prompt
// forbids it; Flash does it anyway) — the last-printed rule reported `complete`,
// which with no PR behind it degrades to a bare `idle` in the hub's ledger,
// while the informative verdict sat one line above. Prefer the no_work_needed
// in that case: the prompt already defines it as the completion when nothing
// shipped, and a PR-less `complete` carries strictly less. A `complete` WITH a
// PR still wins — not here, but where the verdicts are acted on: a confirmed
// PR suppresses no_work_needed (resolveTaskPR's suppressesVerdict), so this
// preference can never demote a real shipment.
//
// `baselineLine` is the sentinel that was already on the pane when this task's
// prompt was delivered (#5650). Only a no_work_needed printed AFTER it belongs
// to this task; one at or above it is a previous task's and must not be
// preferred — and when the newest line IS the baseline the caller discards it,
// so the answer must stay the newest line, exactly as before.
function detectCompletionVerdict(lines, baselineLine = deliveredVerdictBaseline) {
  const all = detectHiveVerdicts(lines, HIVE_VERDICT_TOKENS);
  if (all.length === 0) return null;
  const newest = withoutPaneIndex(all[0]);
  if (newest.verdict !== HIVE_VERDICT_COMPLETE || newest.line === baselineLine) return newest;
  const baselineAt = typeof baselineLine === 'string' ? lines.lastIndexOf(baselineLine) : -1;
  for (let i = 1; i < all.length; i++) {
    if (all[i].index <= baselineAt) break;
    if (isNoWorkVerdict(all[i])) {
      console.log(`Both HIVE_VERDICT lines are on the pane for this task — keeping ${all[i].verdict} over the complete printed after it; a PR this task opened still overrides it (#7861)`);
      return withoutPaneIndex(all[i]);
    }
  }
  return newest;
}

// ── Review output that lands after the verdict (hivecommons/hive#7759) ──────
//
// Backends whose CLI posts REVIEW output after the agent's final line, keyed by
// backend name. Only omp today: its `--advisor` runtime reviews each turn and
// injects "Advisor N note" blocks under it, each note tagged ⟦blocker⟧,
// ⟦concern⟧ or ⟦nit⟧. The shape — a reviewer feature that writes below the agent's
// statement — is likely to recur with other CLIs, so the hook is per-backend
// data rather than an omp special case in the tick loop.
//
//   note     — the header line of one review block. Live captures render the
//              leading glyph differently ("ⓘ Advisor 1 note" in #7759,
//              "@ Advisor 1 note" in #7662), so only the words are matched.
//   concern  — the marker that earns the agent one more turn. ⟦blocker⟧ is
//              included because it is strictly stronger than a concern. ⟦nit⟧ is
//              deliberately NOT included: the advisor emits nits freely and
//              they are cheap to ignore; concerns are the ones worth a turn
//              (#7759 discussion). Both bracket spellings seen live are
//              accepted.
const POST_VERDICT_REVIEW_MARKERS = Object.freeze({
  omp: Object.freeze({
    note: /\bAdvisor \d+ notes?\b/,
    concern: /⟦blocker⟧|\[blocker\]|⟦concern⟧|\[concern\]/,
    // #7879: the strictly-stronger subset that alone can earn the SECOND
    // follow-up.
    blocker: /⟦blocker⟧|\[blocker\]/,
  }),
});

// postVerdictConcerns returns the concern lines that sit BELOW the agent's
// verdict line on the pane — the review of its final turn — in pane order.
//
// "Below" is what makes a note post-verdict: the advisor writes in transcript
// order, so anything above the verdict was posted about an earlier turn and is
// not this task's closing review. A concern only counts when a note header
// precedes it after the verdict, so a bare bracketed word in the agent's own
// prose (or in a quoted diff) cannot pass as a review note. Returns [] when the
// verdict line is not on the pane at all, since then there is no "below".
function postVerdictConcerns(lines, verdictLine, markers) {
  if (!markers || !Array.isArray(lines) || typeof verdictLine !== 'string') return [];
  const at = lines.lastIndexOf(verdictLine);
  if (at < 0) return [];
  const concerns = [];
  let inNote = false;
  for (let i = at + 1; i < lines.length; i++) {
    const line = lines[i];
    if (markers.note.test(line)) { inNote = true; continue; }
    if (inNote && markers.concern.test(line)) concerns.push(line);
  }
  return concerns;
}

// postVerdictNoteBlocks returns, for each review note BELOW the verdict line
// that carries a ⟦blocker⟧/⟦concern⟧ marker, its text — the marker line plus
// the indented continuation lines omp renders under it, with the gutter glyph
// stripped and whitespace collapsed (hivecommons/hive#7879). Same "below the
// verdict" rule as postVerdictConcerns; nits are skipped for the same reason
// they never earn a turn. This is what gets RECORDED when a task finalizes
// with notes still unaddressed: the information already exists on the pane
// and used to die with the relaunch.
function postVerdictNoteBlocks(lines, verdictLine, markers) {
  return postVerdictNoteBlockEntries(lines, verdictLine, markers).map(e => e.text);
}

// postVerdictNoteBlockEntries is postVerdictNoteBlocks with the raw marker
// lines each block was flagged by kept alongside its text:
// `{ text, markerLines }`, in pane order.
//
// #7935: the follow-up quotes the notes that earned it, and the notes that
// earned it are chosen by postVerdictConcerns() — which yields raw marker
// LINES, filtered against the previous tick's snapshot and (on the second
// round) down to ⟦blocker⟧s. Keeping the marker lines is what lets the caller
// intersect the two views and quote exactly the notes it is asking about,
// rather than every flagged block below the verdict.
function postVerdictNoteBlockEntries(lines, verdictLine, markers) {
  if (!markers || !Array.isArray(lines) || typeof verdictLine !== 'string') return [];
  const at = lines.lastIndexOf(verdictLine);
  if (at < 0) return [];
  const blocks = [];
  let current = null;
  const flush = () => {
    if (current && current.flagged && current.text.length) {
      blocks.push({
        text: current.text.join(' ').replace(/\s+/g, ' ').trim(),
        markerLines: current.markerLines,
      });
    }
    current = null;
  };
  for (let i = at + 1; i < lines.length; i++) {
    const line = lines[i];
    if (markers.note.test(line)) { flush(); current = { flagged: false, text: [], markerLines: [] }; continue; }
    if (!current) continue;
    // A note's body is indented; the first flush-left line ends it.
    if (!/^\s/.test(line) || line.trim() === '') { flush(); continue; }
    if (markers.concern.test(line)) { current.flagged = true; current.markerLines.push(line); }
    current.text.push(line.replace(/^[\s▎│|]+/, '').trim());
  }
  flush();
  return blocks;
}

// postVerdictQuotableNotes picks the note text the follow-up should quote for
// a given set of triggering concern lines (#7935).
//
// A concern line and a note block are two readings of the same pane region and
// they can disagree: postVerdictConcerns() accepts a marker line anywhere
// under a note header, while a block needs indented body lines. When the
// intersection is empty — an advisor rendering the relay has not seen — fall
// back to the concern lines themselves, which are always at least the marker
// and its first sentence. Quoting something beats quoting nothing; that is the
// whole point of #7935.
function postVerdictQuotableNotes(lines, verdictLine, markers, concernLines) {
  const wanted = new Set(Array.isArray(concernLines) ? concernLines : []);
  if (wanted.size === 0) return [];
  const matched = postVerdictNoteBlockEntries(lines, verdictLine, markers)
    .filter(e => e.markerLines.some(l => wanted.has(l)))
    .map(e => e.text)
    .filter(Boolean);
  if (matched.length) return matched;
  return Array.from(wanted).map(l => l.replace(/^[\s▎│|]+/, '').trim()).filter(Boolean);
}

// postVerdictReviewAnswered reports whether a verdict on the pane is the
// SECOND one — printed after the relay's follow-up — rather than the first
// verdict still sitting there while the agent works on the notes.
//
// The two verdict lines may be byte-identical (an agent that re-prints its
// conclusion verbatim), so line equality cannot tell them apart. The CLI's
// echo of the follow-up message can: a verdict below that echo was printed
// after it. When the echo has scrolled out of the scan window the agent has
// produced more than PR_SCAN_LINES rows of work since, and any verdict still
// in the window is by construction below it.
function postVerdictReviewAnswered(lines) {
  return followUpAnswered(lines, POST_VERDICT_REVIEW_ANCHOR);
}

// prClaimFollowUpAnswered is the #7862 twin: true once a HIVE_VERDICT line sits
// below the pane's echo of PR_CLAIM_FOLLOWUP_MESSAGE.
function prClaimFollowUpAnswered(lines) {
  return followUpAnswered(lines, PR_CLAIM_FOLLOWUP_ANCHOR);
}

function forkPRFollowUpAnswered(lines) {
  return followUpAnswered(lines, FORK_PR_FOLLOWUP_ANCHOR);
}

function followUpAnswered(lines, anchor) {
  if (!Array.isArray(lines)) return true;
  let echoAt = -1;
  for (let i = lines.length - 1; i >= 0; i--) {
    if (lines[i].includes(anchor)) { echoAt = i; break; }
  }
  if (echoAt < 0) return true;
  return detectCompletionVerdict(lines.slice(echoAt + 1)) !== null;
}

// True while a bob CLI process is alive. bob exits at the end of every turn,
// so "process gone" means the turn finished — see the bob branch of
// checkTmuxIdle(). Matches the launch command rather than the bare name so a
// stray "bob" substring elsewhere in the process table cannot mask an exit.
const BOB_PROCESS_PATTERN = 'bob --accept-license';

function bobIsRunning() {
  try {
    let procs;
    if (fs.existsSync('/proc')) {
      procs = execSync(
        `for p in /proc/[0-9]*/cmdline; do tr "\\0" " " < "$p" 2>/dev/null; echo; done`,
        { encoding: 'utf8', timeout: 15000 }
      );
    } else {
      procs = execSync('ps -eo command 2>/dev/null', { encoding: 'utf8', timeout: 15000 });
    }
    return procs.includes(BOB_PROCESS_PATTERN);
  } catch (_) {
    // Unknown -> assume still running, so a probe failure cannot fabricate a
    // completion for a task that is actually still in flight.
    return true;
  }
}


// How long an attached tmux client must have been silent before the relay
// stops treating it as a person who owns the pane (kubestellar/hive#5277).
//
// The guard this feeds exists so a watchdog never types over someone
// mid-keystroke, and that is worth keeping. But "a client is connected" is not
// "a human is here": a dashboard terminal tab left open an hour ago
// (bin/ttyd-tmux.sh attaches one, and the dashboard's browser terminal proxies
// to it) was indistinguishable from someone actively typing, and it disabled
// API-error auto-retry for the whole 30-minute task ceiling.
//
// Five minutes, and the two bounds are asymmetric. Below ~2 minutes the
// threshold is not observable at all: the only caller runs on the
// PROGRESS_REPORT_INTERVAL_MS tick, 120s apart. Above it, every extra minute is
// a minute of a stranded task, and the cost of being wrong in that direction is
// mild — "try again" typed at a prompt nobody is typing at is visible and
// harmless, while the cost of being wrong in the other direction is the bug
// this fixes. Long enough to cover reading a diff; far short of the 30-minute
// strand it replaces.
const HUMAN_PRESENCE_IDLE_MS = Number(process.env.HIVE_HUMAN_PRESENCE_IDLE_MS) || 5 * 60 * 1000;
const HUMAN_PRESENCE_MAX_DEFERRALS = Number(process.env.HIVE_HUMAN_PRESENCE_MAX_DEFERRALS) || 3;

// tmuxSessionHumanPresence reports whether a human is at the agent's tmux
// session, and how confident that answer is.
//
//   attached — some client is connected at all.
//   active   — some client has typed within HUMAN_PRESENCE_IDLE_MS. This, not
//               `attached`, is the question a watchdog must ask before typing.
//   idleMs   — how long the most recently active client has been quiet, or
//               null when tmux did not say.
//
// `client_activity` is tmux's per-client timestamp of last input, in epoch
// seconds — the signal that distinguishes an abandoned tab from a person.
//
// EVERY uncertain answer resolves to active:true, because the failure this
// guard prevents (typing over someone mid-keystroke) is worse than the failure
// it causes (a retry deferred one tick). tmux erroring, tmux returning
// unparseable activity values, and a clock skewed into the future all take that
// branch. Only a client that positively reports itself quiet for long enough
// releases the pane.
function tmuxSessionHumanPresence() {
  try {
    const out = execSync(
      `tmux list-clients -t ${TMUX_SESSION} -F '#{client_activity}' 2>/dev/null || true`,
      { encoding: 'utf8', timeout: 15000 });
    const text = String(out).trim();
    if (!text) return { attached: false, active: false, idleMs: null };

    let newestSec = null;
    for (const line of text.split('\n')) {
      const seconds = Number(String(line).trim());
      if (!Number.isFinite(seconds) || seconds <= 0) continue;
      if (newestSec === null || seconds > newestSec) newestSec = seconds;
    }
    if (newestSec === null) {
      // Attached, but tmux told us nothing usable about when — an old tmux
      // whose client_activity is not an epoch integer, say. Presence unknown,
      // so presence assumed.
      return { attached: true, active: true, idleMs: null };
    }

    // A negative age means the client's clock is ahead of ours; clamping to
    // zero makes that read as "just now", which is the cautious direction.
    const idleMs = Math.max(0, Date.now() - newestSec * 1000);
    return { attached: true, active: idleMs < HUMAN_PRESENCE_IDLE_MS, idleMs };
  } catch (_) {
    return { attached: true, active: true, idleMs: null };
  }
}

let lastPresencePaneFingerprint = null;
let presenceDeferralCount = 0;

function resetHumanPresenceEvidence() {
  lastPresencePaneFingerprint = null;
  presenceDeferralCount = 0;
}

function paneEditedSincePresenceCheck(tmuxLines) {
  const fingerprint = Array.isArray(tmuxLines) ? tmuxLines.join('\n') : String(tmuxLines || '');
  if (!fingerprint) return true;
  const previous = lastPresencePaneFingerprint;
  lastPresencePaneFingerprint = fingerprint;
  if (previous === null) return true;
  return fingerprint !== previous;
}

// tmuxSessionHasAttachedClient reports only whether a client is CONNECTED. It
// deliberately says nothing about whether a person is there — see
// tmuxSessionHumanPresence for the question callers actually want. Kept because
// "is anything attached at all" is still a real question, and because failing
// closed on a tmux error is the same rule at both layers.
function tmuxSessionHasAttachedClient() {
  return tmuxSessionHumanPresence().attached;
}

// tmuxSendNudge types a short literal message and submits it.
//
// Deliberately NOT tmuxSendKeys(): that function is the TASK-PROMPT path and
// carries machinery a nudge must not trigger — a /clear once the context
// crosses CLEAR_CONTEXT_THRESHOLD_PCT, the periodic every-N-tasks CLI restart,
// and the /tmp sweep. A nudge exists precisely to preserve the session context
// that makes recovery cheap; clearing or restarting would throw away the very
// thing being rescued.
function tmuxSendNudge(message) {
  if (PANE_HOST === 'herdr') {
    paneSendText(message);
    sleepMs(ENTER_DELAY_MS);
    tmuxSendEnters();
    return;
  }
  execFileSync('tmux', ['send-keys', '-t', TMUX_SESSION, '-l', message], { timeout: 15000 });
  sleepMs(ENTER_DELAY_MS);
  tmuxSendEnters();
}

// classifyTmuxPane hands the captured text to the pure state machine
// (classifyPane in bin/lib/pane-classifier.js), injecting the one effectful
// reading it needs: whether a bob process is still alive (bobIsRunning),
// which only this relay — with process-table access — can answer.
function classifyTmuxPane(text) {
  return classifyPane(text, BACKEND, { bobIsRunning });
}

function checkTmuxPaneState() {
  try {
    const text = capturePaneText();
    const hasNetworkError = BACKEND === 'goose' && /Network error:|Please resend your message|Could not connect/i.test(text);
    if (hasNetworkError && /> Enter to send/.test(text)) {
      console.log('Goose network error detected — pressing Enter to retry');
      try {
        paneSendKeys('Enter');
      } catch (_) {}
      return PANE_STATE_WORKING;
    }
    return classifyTmuxPane(text);
  } catch (_) {
    return PANE_STATE_WORKING;
  }
}

// Relaunch the backend CLI in the tmux session using the flags from
// backends.conf, the same way contributor-agent.sh first launched it.
// launchCommandWithCwd prefixes the launch with a cd into the relay's own
// working directory (the repo root, where `just contribute-hive` starts node).
//
// A relaunch lands in whatever directory the pane's shell is sitting in, and a
// long-lived tmux server can hand out a cwd that no longer exists — every pane
// it forks inherits the dead directory, the shell prints "shell-init: error
// retrieving current directory", and a backend that needs a resolvable cwd dies
// shortly after its first task (agy exits 2; claude/codex/goose tolerate it).
// The Justfile pins the cwd for the FIRST launch; without this, the first
// relaunch would silently undo that.
//
// Prefer HIVE_AGENT_CWD, which both entrypoints export for exactly this: it is
// the neutral directory they launch the CLI from ($HOME). process.cwd() is the
// RELAY's directory, which in local mode is the hive checkout `just
// contribute-hive` was run from — also a clone of the repo the agent is
// assigned to work on. Relaunching there puts the agent back in the tree it
// must not treat as its checkout, silently undoing the launch-side fix on the
// first stall recovery. Fall back to process.cwd() so an older entrypoint that
// does not export the variable keeps its previous behaviour.
function launchCommandWithCwd(launchCmd) {
  const clean = RELAY_ONLY_ENV.map(name => `-u ${name}`).join(' ');
  // `exec env` makes the CLI replace bash, so pane_current_command names the
  // CLI on every bash version (bash before 5.1 forks the last command of a
  // `&&` list). env accepts the leading VAR=value words a launch line may
  // carry, which `exec` alone does not. A compound launch cannot be exec'd.
  const launch = withAuditShimPath(launchCmd);
  const run = /[;&|()`<>\n]/.test(launchCmd) ? launch : `exec env ${launch}`;
  const cmd = `cd -- "$1" && ${run}`;
  const cwd = AGENT_CWD || process.cwd();
  return `env ${clean} bash -c ${shellQuote(cmd)} bash ${shellQuote(cwd)}`;
}

function relaunchCLI() {
  // The pane may be wedged in bash PS2 continuation; clear it or the relaunch
  // command is swallowed as more continuation text and never runs.
  recoverWedgedShell();
  // The CLI is NOT up yet. cliReady must stay false until the readiness
  // classifier positively confirms it, or a task prompt sent in the meantime
  // is typed as literal keystrokes into a bare shell (issue #2203, bug 2).
  cliReady = false;
  let launchCmd;
  try {
    launchCmd = typeLaunchCommand();
  } catch (e) {
    // #24847: a throw here (tmux server gone) must still arm the readiness
    // poll, which holds the #7863 session recovery. Check the session first:
    // the poll's first, synchronous check recreates it and relaunches.
    const probe = probeTmuxSession();
    const sessionGone = probe === 'gone';
    if (sessionGone) {
      console.error(`tmux session '${TMUX_SESSION}' is gone at relaunch: handing the relaunch to the readiness poll, which recreates it (#7863, #24847).`);
    } else if (probe === 'unresponsive') {
      // Not reported as gone: a hung server is a failure the operator must see.
      console.error(`tmux server is unresponsive at relaunch (has-session timed out); the readiness poll keeps retrying (#24847).`);
    }
    armCLIReadyWait();
    if (sessionGone) {
      return `(tmux session '${TMUX_SESSION}' was gone; the readiness poll recreates it and launches ${BACKEND})`;
    }
    throw e;
  }
  // Same recovery contract as the startup path: a relaunch that never reaches
  // a prompt must hand its task back rather than sit on it silently.
  armCLIReadyWait();
  return launchCmd;
}

// dropTaskCredential removes the repo-scoped GitHub token this relay was given
// for the task that is ending.
//
// The token lives in exactly one place — the 0600 GH_TOKEN_CACHE written by
// injectGhToken — and it stays valid for the remainder of wsTokenTTL (~55min)
// no matter what the relay reports. Leaving it on disk after the hub has
// released the work means a turn that is still running can keep pushing and
// opening PRs against an issue the hub has already offered to someone else.
//
// Kept separate from the stop so the ordering in stopAgentForTaskExit() is
// visible at its single call site rather than buried in a compound helper.
function dropTaskCredential() {
  try { fs.unlinkSync(GH_TOKEN_CACHE); } catch (_) {}
  try { fs.unlinkSync(FORGEJO_TOKEN_CACHE); } catch (_) {}
  tokenExpiresAt = null;
  // The credential this failure was ABOUT is gone, so the condition dies with
  // it — otherwise a stale "refresh failed" would colour the next task's
  // warnings (#5447).
  tokenRefreshFailedAt = null;
  lastTokenExpiryWarnAt = 0;
}

// The shape a hub-assigned repo has ('owner/name'), and the only shape
// taskCheckoutDir will turn into a path. Anything else — an empty repo, a
// bare name, a segment that could climb out of the workspace — resolves to no
// checkout at all rather than to a guess.
const TASK_REPO_SHAPE = /^[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+$/;

// taskCheckoutDir is where the task prompt tells the agent to put (or reuse)
// the checkout for `repo`: $HIVE_WORKSPACE_DIR/<owner>/<name>, as
// buildTaskPromptBodyForAccess in src/pkg/dashboard/contribute_task_prompt.go
// spells it. Returns '' when the relay cannot name that directory precisely.
//
// Deliberately keyed on TASK_CHECKOUT_ROOT (the explicit HIVE_WORKSPACE_DIR)
// and not on TASK_WORKSPACE_DIR's process.cwd() fallback: in local mode the
// relay's cwd is the hive checkout `just contribute-hive` was run from — the
// operator's own tree — and the one thing the hygiene below must never do is
// touch a checkout that is not the task's. The '.git' probe is the second half
// of that guarantee: `git -C <dir>` on a directory that exists but is not
// itself a repository would operate on whatever repository ENCLOSES it.
// workspace is the task's workspace (activeWorkspaceDir, or a parked record's), #24846 H14.
function taskCheckoutDir(repo, workspace = activeWorkspaceDir) {
  if (!TASK_CHECKOUT_ROOT || typeof repo !== 'string' || !TASK_REPO_SHAPE.test(repo)) return '';
  if (repo.split('/').some(seg => seg === '.' || seg === '..')) return '';
  // A parked task's successor works in a slot under the workspace (#24846 H14);
  // the unslotted workspace is TASK_CHECKOUT_ROOT itself.
  const root = !workspace || workspace === TASK_WORKSPACE_DIR ? TASK_CHECKOUT_ROOT : workspace;
  const dir = path.join(root, repo);
  try {
    if (!fs.existsSync(path.join(dir, '.git'))) return '';
  } catch (_) {
    return '';
  }
  return dir;
}

// preserveTaskLeftovers sets aside whatever an exiting task left uncommitted in
// the shared checkout, so the next task on that repo starts from a clean tree
// (hivecommons/hive#7790).
//
// A relay works every task on a repo out of ONE persistent checkout under
// $HIVE_WORKSPACE_DIR, and the prompt tells each task to reuse it. A task that
// is revoked or aborted mid-edit is stopped by stopAgentForTaskExit() — two
// Ctrl-Cs and a relaunch — and nothing touches the tree: its half-done edits
// stay on its branch. Observed on projectbluefin/utah: utah#175 was revoked
// mid-edit in the #7732 hub-restart cascade and left three modified files on
// fix/kernel-module-fallback; the next four tasks on that repo (#14, #131,
// #128 …) all started from them, and each agent's advisor flagged it. None of
// the resulting PRs leaked the files only because that agent chose
// `git worktree add` on its own each time — an agent that follows the prompt
// literally (`cd` in, `git checkout -b … upstream/<base>`) carries them onto
// its branch, and one `git add -A` ships someone else's half-finished change
// under this contributor's name.
//
// STASH, never reset or clean: the leftovers are somebody's work, and an
// operator must be able to get them back (`git stash list` shows the task they
// came from). `--include-untracked` so a new file the task created is set
// aside too — that is exactly what a literal `git add -A` would pick up.
// Ignored files are left alone; they are build state, not work.
//
// Called on EVERY task-exit path, not just failure and revoke. The checkout
// stops being this task's whatever the verdict, and a completed task's stray
// uncommitted file is just as much the next task's problem. Sequenced AFTER
// the agent is stopped, so the stash is not racing an editor; a `git` the
// agent left mid-flight can still hold the index lock for a moment, in which
// case the stash fails and is logged — best-effort by design, like everything
// else on an exit path, and the prompt's own hygiene step (#7790, the same
// fix from the agent's side) is the backstop.
//
// task is the exiting task ({ repo, number, task_id }); callers that have
// already cleared currentTask pass it explicitly.
function preserveTaskLeftovers(task, reason, workspace = activeWorkspaceDir) {
  if (!task || !task.repo) return;
  const dir = taskCheckoutDir(task.repo, workspace);
  if (!dir) return;
  const label = `${task.repo}#${task.number}`;
  let status = '';
  try {
    // #25110: core.fsmonitor and filters in the agent's checkout run here, so
    // git gets the agent's environment, without the relay-only secrets.
    status = execFileSync('git', ['-C', dir, 'status', '--porcelain', '--untracked-files=all'], {
      encoding: 'utf8', timeout: 15000, stdio: ['ignore', 'pipe', 'pipe'], env: agentChildEnv(),
    });
  } catch (e) {
    console.error(`Could not inspect the ${label} checkout at ${dir} after ${reason}: ${e.message} — a later task on ${task.repo} may start from a dirty tree`);
    return;
  }
  const paths = String(status || '').split('\n').filter(Boolean);
  if (paths.length === 0) return;
  const message = `hive leftover ${task.task_id || 'unknown-task'} (${label}, ${reason})`;
  try {
    execFileSync('git', ['-C', dir, 'stash', 'push', '--include-untracked', '-m', message], {
      encoding: 'utf8', timeout: 60000, stdio: ['ignore', 'pipe', 'pipe'], env: agentChildEnv(),
    });
    console.log(`Set aside ${paths.length} uncommitted path(s) ${label} left in ${dir} after ${reason} as git stash "${message}" — recover with 'git -C ${dir} stash list'`);
    recordLifecycleEvent(auditFactsForTask(task), 'stash_leftover', { stash: auditText(message, 512), paths: paths.length });
  } catch (e) {
    console.error(`Could not stash the ${paths.length} uncommitted path(s) ${label} left in ${dir} after ${reason}: ${e.message} — a later task on ${task.repo} will start from a dirty tree`);
  }
}

// stopAgentForTaskExit ends the AGENT, not just the bookkeeping, when a task
// stops being ours (kubestellar/hive#5353 cause B).
//
// Reporting task_complete or task_failed tells the hub to revoke the lease,
// book a cooldown and offer the issue to someone else. Before this existed,
// only five of the relay's task-exit paths touched the pane, so the other
// paths left the original agent running in the same pane, on the same context,
// holding a live scoped token — and it would eventually open a PR against an
// issue the hub had already reassigned. That is the duplicate-PR shape #2356
// exists to prevent, produced from inside the contributor rather than outside
// it, which is why the hub's cooldown accounting cannot see it.
//
// The sequence is the one the task_revoke handler already got right, and the
// ORDER is load-bearing:
//
//  1. Unlink the credential FIRST, so a turn that survives the interrupt (or
//     races it) cannot keep using it. Interrupting first leaves a window in
//     which the agent is being killed but is still authorized.
//  2. Two Ctrl-Cs via quitLiveCLI() — one only cancels a claude/codex/agy
//     turn and leaves the CLI running, so the relaunch command that follows
//     would be typed into the CLI as a chat message (#2203).
//  3. Relaunch, which sets cliReady=false and re-arms armCLIReadyWait(), so
//     the next task's prompt is queued until a clean prompt is confirmed.
//
// Between 2 and 3 — once the agent is stopped and before anything new can
// touch the tree — the task's shared checkout is swept for uncommitted
// leftovers (preserveTaskLeftovers, #7790). That happens on every branch of
// this function, including skipCLI and headless: the checkout stops being
// this task's however the agent went away.
//
// Re-entrancy: callers that have ALREADY stopped or relaunched the pane pass
// { skipCLI: true } and get only step 1 (plus the sweep) — nesting a second
// quit/relaunch into a relaunch already in flight is how double-launches
// happen. Headless mode has no pane at all; there the in-flight one-shot child
// is killed instead, matching what the revoke handler does.
//
// opts.reason names the exit in the relaunch log line.
//
// opts.task is the exiting task, for a caller that has already cleared
// currentTask (the revoke handler); everyone else leaves it unset and the
// sweep reads currentTask, which is still set at that point on those paths.
//
// opts.noRelaunch runs steps 1 and 2 but not step 3 — for the signal-shutdown
// path (kubestellar/hive#5655), where the PROCESS is exiting: relaunching
// would type a fresh CLI launch into a pane that may outlive the relay (a
// detached or container-owned tmux session), leaving an orphaned agent nobody
// drives, and would re-arm armCLIReadyWait() timers that can never fire.
//
// Best-effort by design, like quitLiveCLI(): every caller is already on an
// exit path, and a relaunch that lands badly is recovered by the
// armCLIReadyWait() contract.
function stopAgentForTaskExit(opts) {
  taskExitDepth++;
  try {
    stopAgentForTaskExitInner(opts);
  } finally {
    taskExitDepth--;
  }
}

function stopAgentForTaskExitInner(opts) {
  const skipCLI = !!(opts && opts.skipCLI);
  const noRelaunch = !!(opts && opts.noRelaunch);
  const reason = (opts && opts.reason) || 'a task exit';
  const task = (opts && opts.task) || currentTask;
  // A frozen agent can neither take an interrupt nor exit: thaw it first
  // (hivecommons/hive#24535).
  thawAgent();
  // Step 1, always — even when the pane is deliberately left alone. A task
  // that is no longer ours must not keep its credential under any branch.
  dropTaskCredential();
  clearTaskFooter();
  displacedPrimaryPrompt = null;
  if (preemptingFix) {
    const fix = preemptingFix;
    preemptingFix = null;
    sendTo(fix._hub || currentTaskHub() || hubs[activeHubIndex], {
      type: 'task_failed', seq: nextSeq(), task_id: fix.task_id, task_gen: fix.task_gen,
      reason: `Primary session ended during preempting fix: ${reason}`,
    });
  }
  if (skipCLI) {
    // The caller already stopped the agent, so the tree is quiescent.
    preserveTaskLeftovers(task, reason);
    return;
  }
  if (CONTRIBUTOR_MODE === MODE_HEADLESS) {
    if (headlessChild) {
      try { headlessChild.kill(BACKEND === 'cline' ? 'SIGTERM' : 'SIGKILL'); } catch (_) {}
      headlessChild = null;
      writeHeadlessStatus(HEADLESS_STATE_WAITING);
    }
    preserveTaskLeftovers(task, reason);
    return;
  }
  cliReady = false;
  quitLiveCLI();
  preserveTaskLeftovers(task, reason);
  if (noRelaunch) return;
  try {
    console.log(`Relaunching ${BACKEND} after ${reason}: ${relaunchCLI()}`);
  } catch (e) {
    // Not permanent: relaunchCLI() arms the readiness poll even when it
    // throws (#24847), and that poll clears cliReadyFailed once the CLI is up.
    cliReadyFailed = true;
    console.error(`Failed to stop and relaunch ${BACKEND} after ${reason}: ${e.message}`);
  }
}

// --- Pane stall backstop ------------------------------------------------
//
// A relay that BELIEVES it is working renews the hub's task lease on every
// progress report, so the hub's wedged-worker reclaim (wsTaskTimeout +
// cleanupLoop in src/pkg/dashboard/contribute_ws.go) can never fire against it.
// That guard only catches a relay that goes SILENT — a crash or a hang. A relay
// stuck in a false "working" belief keeps the lease alive forever, the task
// stays in-progress, no further work is offered, and the only way out is a
// human pressing Ctrl-C. That is not a state a contributor should have to
// notice, let alone fix by hand.
//
// So: if the pane content has not CHANGED at all for this long while we are
// reporting "working", stop asserting progress we cannot substantiate and hand
// the task back as an `environment` failure — the honest verdict, since a
// frozen pane tells us nothing about whether the work itself was done. The hub
// then requeues it through its normal release path.
//
// Deliberately generous: a real agent can sit on one silent command (a long
// test suite, a slow clone) for many minutes without drawing anything new.
const PANE_STALL_TIMEOUT_MS = Number(process.env.HIVE_PANE_STALL_TIMEOUT_MS) || 20 * 60 * 1000;

// Observed live (hivecommons/hive): a task crossed PANE_STALL_TIMEOUT_MS while
// agy sat blocked on a slow `gh pr create` network round trip. The relay
// declared it a failure and moved on to the next task, and the pane then, only
// seconds to minutes later, printed the CLI's real completion summary — with a
// genuine PR link. The pane fingerprint at the instant of the stall check
// cannot contain output that has not streamed in yet, so checking it harder at
// that single instant cannot fix this; giving the CLI a FEW more ticks to
// reach a real PANE_STATE_IDLE_COMPLETE (which already runs full PR/no-work
// detection, see detectPRURL/detectNoWorkVerdict below) can. So the stall
// verdict must be CONFIRMED on this many consecutive ticks — each
// PROGRESS_REPORT_INTERVAL_MS apart, and each one re-running
// checkTmuxPaneState() first — before the relay gives up. A tick where the
// pane has since gone idle-complete, or produced any new output, exits this
// path before the confirm count is ever consulted.
const PANE_STALL_CONFIRM_TICKS = Math.max(1, Number(process.env.HIVE_PANE_STALL_CONFIRM_TICKS) || 2);

// ── Chrome-idle grace before an unverdicted completion (#5376) ───────────────
//
// THE DEMOTION. classifyTmuxPane() used to be the whole completion contract:
// PANE_STATE_IDLE_COMPLETE meant "task done", full stop. It is no longer
// allowed to say that on its own. It says "this pane looks idle" — a liveness
// judgement its per-backend chrome CAN support — and the agent's own
// HIVE_VERDICT: line says whether the task is done.
//
// THE FALLBACK, and why this shape. Not every backend will emit the sentinel
// reliably; some builds ignore instructions in a long prompt, and the marker
// can scroll out of the fifteen-line tail on a chatty summary. Two honest
// options were on the table:
//
//   (a) idle-without-verdict is "still running" until the progress lease
//       expires. Rejected. A non-compliant agent that genuinely finished draws
//       nothing more, so paneChangedSince() stops re-arming the lease and the
//       task dies at PANE_STALL_TIMEOUT_MS as an `environment` FAILURE — with
//       its PR already open. That converts every success by a non-compliant
//       backend into a false failure and a wasted re-offer. It is the #4182 /
//       #4127 shape (a finished task killed by the stall backstop) reintroduced
//       deliberately, and it is worse than the bug this issue exists to end.
//
//   (b) a BOUNDED grace period after idle, then complete anyway. Chosen.
//
// What (b) buys, precisely: the sentinel becomes the fast path — an agent that
// says it is done is believed on the spot, verdict recorded — while chrome
// alone must hold idle for CHROME_IDLE_GRACE_TICKS consecutive ticks before it
// is allowed to conclude anything. That directly targets the failure mode the
// thirteen issues share: every one of them was a MOMENTARY misread — a
// duration summary printed mid-turn, a status row between tool calls, an
// errored turn parked at the prompt. A pane that has rendered idle chrome and
// nothing else across several minutes is a far weaker claim than a single
// frame, and any new output at all resets the count (see recordChromeIdleTick).
//
// What (b) does NOT buy: it is still chrome, so it is still fallible, just
// slower and much harder to trip. The verdict path is the one that is
// trustworthy. The grace exists so that adopting it costs nothing when an
// agent does not comply, which is what makes the demotion shippable at all.
//
// The completion is marked `chrome_idle` when it comes from this path, so the
// hub and the operator can see which signal ended a task and per-backend
// non-compliance is measurable rather than guessed at.
const CHROME_IDLE_GRACE_TICKS = Math.max(1, Number(process.env.HIVE_CHROME_IDLE_GRACE_TICKS) || 3);

// How many CONSECUTIVE ticks the pane has classified IDLE_COMPLETE with no
// completion verdict in sight. Reset on task start and on any tick that does
// not see an unverdicted idle pane.
let chromeIdleTicks = 0;
// Pane fingerprint captured at the last IDLE_COMPLETE tick that credited the
// grace counter (#6775). The chrome-idle path infers "the agent finished" from
// a pane classified IDLE_COMPLETE — but classification is a per-frame read.
// A backend that renders a busy frame classifiers do not recognise as activity
// (pi's progress percentages are the observed case) satisfies IDLE_COMPLETE
// while the transcript is still growing: three consecutive misreads then end
// a task that was actively producing output. Requiring the pane to be
// byte-identical between consecutive credited ticks is what separates "still
// producing output the classifier does not see" from "actually finished with
// no verdict emitted": a pane whose fingerprint changed between ticks CANNOT
// be idle, whatever classifyPane() said about either frame in isolation.
let chromeIdleFingerprint = null;
let taskAgentActivityObserved = false;
let deliveredAgentActivityBaseline = new Map();

function agentActivityLineKey(line) {
  const s = String(line || '').trim();
  if (!s) return null;
  if (detectCompletionVerdict([s])) return s;
  if (/https:\/\/github\.com\/[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+\/pull\/\d+/.test(s)) return s;
  if (/^[●⏺]\s+\S/.test(s)) return s;
  if (/^[•·▸]\s+(?!(?:Working|Running|Executing|Thinking)\b)\S/i.test(s)) return s;
  return null;
}

function agentActivityCounts(lines) {
  const counts = new Map();
  for (const line of Array.isArray(lines) ? lines : String(lines || '').split('\n')) {
    const key = agentActivityLineKey(line);
    if (!key) continue;
    counts.set(key, (counts.get(key) || 0) + 1);
  }
  return counts;
}

function recordTaskAgentActivity(lines) {
  const counts = agentActivityCounts(lines);
  for (const [key, count] of counts) {
    if (count > (deliveredAgentActivityBaseline.get(key) || 0)) {
      taskAgentActivityObserved = true;
      return true;
    }
  }
  return taskAgentActivityObserved;
}

function resetTaskAgentActivity(baselineLines) {
  taskAgentActivityObserved = false;
  deliveredAgentActivityBaseline = agentActivityCounts(baselineLines || []);
}

// recordChromeIdleTick advances (or resets) the grace counter and reports
// whether chrome alone has now earned the right to end the task.
//
// PURE with respect to the pane fingerprint: it takes the already-captured
// lines and never reads the pane itself. paneStalled() is destructive — the
// first call seeing new output consumes it (#5333) — so nothing on the tick
// path may take a second reading.
//
// #6775: `currentFingerprint`, when provided, gates the increment on the pane
// being byte-identical to the last credited tick. classifyPane() is a
// per-frame reading, and pi's busy pane can render frames that read as
// IDLE_COMPLETE (a `\d+\.\d+%` progress line satisfies both hasIdlePrompt and
// hasCompletionMarker with no working-verb match). Three such frames in a row
// used to end a task in flight. Requiring the FINGERPRINT to be unchanged
// between credited ticks means a pane still producing output — however the
// classifier reads any single frame — can never fire chrome_idle: the bytes
// moved. A frame with a fresh fingerprint restarts the count at 1 and adopts
// that fingerprint as the new baseline; a matching frame advances toward the
// full window. Callers that cannot supply a fingerprint (the existing #5376
// regression test drives this directly, without a pane) omit the argument
// and get the pre-#6775 behaviour, which is safe: production always supplies
// one.
function recordChromeIdleTick(idleWithoutVerdict, currentFingerprint) {
  if (!idleWithoutVerdict) {
    chromeIdleTicks = 0;
    chromeIdleFingerprint = null;
    return false;
  }
  if (typeof currentFingerprint === 'string' && currentFingerprint !== '') {
    if (chromeIdleFingerprint !== null && currentFingerprint !== chromeIdleFingerprint) {
      // Pane content moved between two IDLE_COMPLETE readings — output was
      // produced, so this pane is not idle regardless of what classifyPane()
      // said about either frame. Restart the count with this frame as the new
      // baseline: the pane may still settle, but nothing so far has held long
      // enough to be trusted.
      //
      // #7662: say WHAT moved. A backend whose idle chrome repaints every
      // tick — a clock, a token meter, a toast — restarts this count forever,
      // and the log then shows `1/3` on every tick with no way to tell a
      // clock from work. The differing rows are what makes that one look to
      // diagnose and one small change to mask for that backend.
      logChromeIdleRestart(chromeIdleFingerprint, currentFingerprint);
      chromeIdleTicks = 1;
      chromeIdleFingerprint = currentFingerprint;
      return chromeIdleTicks >= CHROME_IDLE_GRACE_TICKS;
    }
    chromeIdleFingerprint = currentFingerprint;
  }
  chromeIdleTicks++;
  return chromeIdleTicks >= CHROME_IDLE_GRACE_TICKS;
}

function resetChromeIdleGrace() {
  chromeIdleTicks = 0;
  chromeIdleFingerprint = null;
}

// How many differing rows per side logChromeIdleRestart quotes. Enough to see
// a clock or a meter; a whole-frame repaint is summarised by count instead.
const CHROME_IDLE_DIFF_MAX_LINES = 3;

// paneFrameDiff returns the rows present in one fingerprint but not the other,
// each side capped at CHROME_IDLE_DIFF_MAX_LINES, plus the uncapped counts.
// Set difference rather than a positional diff on purpose: a single new row
// shifts every row below it, and a positional diff would then report the whole
// frame as changed — which is exactly the case this exists to see through.
function paneFrameDiff(previousFingerprint, currentFingerprint) {
  const prev = String(previousFingerprint || '').split('\n');
  const cur = String(currentFingerprint || '').split('\n');
  const prevSet = new Set(prev);
  const curSet = new Set(cur);
  const removed = prev.filter(l => !curSet.has(l));
  const added = cur.filter(l => !prevSet.has(l));
  return {
    removed: removed.slice(0, CHROME_IDLE_DIFF_MAX_LINES),
    added: added.slice(0, CHROME_IDLE_DIFF_MAX_LINES),
    removedCount: removed.length,
    addedCount: added.length,
  };
}

// logChromeIdleRestart (#7662) names the rows that differed between two
// consecutive idle-looking frames, so an operator reading `1/3` tick after
// tick can tell a repainting status line from real output without attaching
// to the pane. Rows are JSON-quoted so a change in trailing chrome or
// whitespace is visible rather than invisible.
function logChromeIdleRestart(previousFingerprint, currentFingerprint) {
  const diff = paneFrameDiff(previousFingerprint, currentFingerprint);
  const quote = (rows) => rows.map(r => JSON.stringify(r)).join(' ');
  const taskLabel = currentTask ? `Task ${currentTask.task_id}: ` : '';
  const parts = [];
  if (diff.addedCount) parts.push(`+${diff.addedCount} row(s): ${quote(diff.added)}${diff.addedCount > diff.added.length ? ' …' : ''}`);
  if (diff.removedCount) parts.push(`-${diff.removedCount} row(s): ${quote(diff.removed)}${diff.removedCount > diff.removed.length ? ' …' : ''}`);
  console.log(`${taskLabel}idle-grace counter restarted at 1/${CHROME_IDLE_GRACE_TICKS} — the pane changed between two idle-looking checks (${parts.join('; ') || 'rows reordered'}). A row that changes every check with no work behind it is chrome to mask for ${BACKEND}, not progress (#7662).`);
}

let lastPaneFingerprint = null;
let lastPaneChangeAt = 0;
// How many CONSECUTIVE ticks paneStalled() has now returned true. Distinct
// from the fingerprint clock above: that clock says "how long has it been
// unchanged", this says "how many chances has the CLI had to prove otherwise
// since we first noticed". Reset by resetPaneStallClock() and by any tick
// where paneStalled() is false (new output resets the whole stall story).
let stallConfirmCount = 0;

// Transient-API-error nudge state (kubestellar/hive#5094), scoped to the
// CURRENT task: how many retries we have typed and when the last one went out.
// Both are reset at task start — a previous task's exhausted budget must not
// deny this one its retries.
let transientNudgeCount = 0;
let lastTransientNudgeAt = 0;

function resetTransientNudgeState() {
  transientNudgeCount = 0;
  lastTransientNudgeAt = 0;
  resetHumanPresenceEvidence();
}

// Autonomy-nudge state (kubestellar/hive#5281), scoped to the CURRENT task.
// Budget of exactly one: a question the agent re-asks AFTER being told to
// proceed autonomously is a question it genuinely cannot answer itself, and
// re-nudging it would loop until the max-duration ceiling. Once spent, the pane
// reports blocked_on_human exactly as it does today.
let autonomyNudgeSent = false;

function resetAutonomyNudgeState() {
  autonomyNudgeSent = false;
}

// Container memory state (hivecommons/hive#23658), scoped to the CURRENT task.
// The relay shares a cgroup with the agent CLI and everything it runs, and a
// contributor container's memory.max is deliberately small with no swap
// (Justfile contributor_memory_limit_gib, #22206). A command that does not fit
// thrashes at the limit until the kernel OOM-kills it, which ends each freeze
// in minutes, long before PANE_STALL_TIMEOUT_MS. Without this the relay saw
// none of it: nothing in its log, nothing at the hub, and an agent that only
// saw a failed command and ran it again. Each progress tick now reads the
// cgroup's memory.events oom_kill counter and memory.pressure `full` line.
const CGROUP_DIR = process.env.HIVE_CGROUP_DIR || '/sys/fs/cgroup';
// memory.pressure `full avg60` (percent of wall time every task was stalled on
// memory) at or above which a tick counts toward a sustained stall, and how
// many consecutive such ticks make it sustained.
const MEMORY_PRESSURE_FULL_PCT = Number(process.env.HIVE_MEMORY_PRESSURE_FULL_PCT) || 40;
const MEMORY_PRESSURE_CONFIRM_TICKS = 2;
// OOM kills within one task at which the task is ended as an environment
// failure with failure_reason 'memory_limit' rather than left to thrash.
const OOM_KILL_FAIL_THRESHOLD = Number(process.env.HIVE_OOM_KILL_FAIL_THRESHOLD) || 3;

// readCgroupKeyedValue reads one `key value` line from a cgroup v2 flat-keyed
// file such as memory.events. null when the file or the key is missing (cgroup
// v1, no cgroup namespace, or a kernel without the counter).
function readCgroupKeyedValue(file, key) {
  let text;
  try { text = fs.readFileSync(path.join(CGROUP_DIR, file), 'utf8'); } catch (_) { return null; }
  for (const line of text.split('\n')) {
    const [k, v] = line.trim().split(/\s+/);
    if (k === key && /^\d+$/.test(v || '')) return Number(v);
  }
  return null;
}

function readCgroupOomKillCount() {
  return readCgroupKeyedValue('memory.events', 'oom_kill');
}

// readCgroupMemoryFullAvg60 returns the `full avg60=` share from
// memory.pressure, or null when PSI is unavailable.
function readCgroupMemoryFullAvg60() {
  let text;
  try { text = fs.readFileSync(path.join(CGROUP_DIR, 'memory.pressure'), 'utf8'); } catch (_) { return null; }
  const m = /^full\b.*\bavg60=([\d.]+)/m.exec(text);
  return m ? Number(m[1]) : null;
}

// cgroupMemoryLimitText describes memory.max for a human, e.g. "4 GiB".
function cgroupMemoryLimitText() {
  let raw;
  try { raw = fs.readFileSync(path.join(CGROUP_DIR, 'memory.max'), 'utf8').trim(); } catch (_) { raw = ''; }
  if (!/^\d+$/.test(raw)) return 'container';
  const gib = Number(raw) / (1024 * 1024 * 1024);
  return `${Number.isInteger(gib) ? gib : gib.toFixed(1)} GiB`;
}

function oomKillNudgeMessage() {
  return `hive relay: the kernel OOM-killed a process in this container because it ` +
    `exceeded the ${cgroupMemoryLimitText()} memory limit; the command did not fail on its own. ` +
    `Do not rerun that command (or a larger one) locally: push your change and let CI run ` +
    `the build and tests.`;
}

let oomKillBaseline = null;
let taskOomKills = 0;
let oomKillNudgeSent = false;
let memoryPressureTicks = 0;
let memoryPressureReported = false;

function resetContainerMemoryState() {
  oomKillBaseline = readCgroupOomKillCount();
  taskOomKills = 0;
  oomKillNudgeSent = false;
  memoryPressureTicks = 0;
  memoryPressureReported = false;
}

// containerMemoryFields rides on every task_progress report (via
// progressModelFields) once this task has seen an OOM kill or a sustained
// memory stall, so the hub can show the contributor as memory-bound. Omitted
// otherwise; an older hub ignores the fields.
function containerMemoryFields() {
  const out = {};
  if (taskOomKills > 0) out.oom_kills = taskOomKills;
  if (taskOomKills > 0 || memoryPressureReported) out.memory_bound = true;
  return out;
}

// checkContainerMemory is called once per progress tick for the current task.
// A rise in oom_kill is logged, reported to the hub, and (once per task) told
// to the agent in the pane; a sustained `full` pressure stall is logged and
// reported once per episode.
function checkContainerMemory() {
  if (!currentTask) return;
  const count = readCgroupOomKillCount();
  if (count !== null) {
    if (oomKillBaseline === null || count < oomKillBaseline) oomKillBaseline = count;
    const delta = count - oomKillBaseline - taskOomKills;
    if (delta > 0) {
      taskOomKills += delta;
      const limit = cgroupMemoryLimitText();
      console.warn(`Task ${currentTask.task_id}: the kernel OOM-killed ${delta} process(es) ` +
        `in this container at the ${limit} memory limit (${taskOomKills} this task, ` +
        `memory.events oom_kill=${count})`);
      if (!oomKillNudgeSent && CONTRIBUTOR_MODE !== MODE_HEADLESS && !tmuxSessionHasAttachedClient()) {
        oomKillNudgeSent = true;
        try {
          tmuxSendNudge(oomKillNudgeMessage());
        } catch (e) {
          console.error('Failed to tell the agent about the OOM kill:', e.message);
        }
      }
      send({
        type: 'task_progress', seq: nextSeq(), task_id: currentTask.task_id, task_gen: currentTask.task_gen,
        status: 'working',
        summary: `Container memory limit (${limit}) OOM-killed the agent's command ` +
          `(${taskOomKills} this task)`,
        ...progressModelFields(),
      });
      if (taskOomKills >= OOM_KILL_FAIL_THRESHOLD) {
        // An agent that has already finished (fresh verdict, possibly still in
        // the #7759 post-verdict review, or a CONFIRMED PR) is not failed for
        // kills that land after the work is done: the tick's completion path
        // ends it, exactly as the lease-expiry guard (#7662) does.
        const { completionVerdict, prConfirmed } = paneTaskFinishedEvidence(captureTmuxLines(PR_SCAN_LINES));
        if (completionVerdict || prConfirmed) {
          console.warn(`Task ${currentTask.task_id}: ${taskOomKills} OOM kills reached the ` +
            `${OOM_KILL_FAIL_THRESHOLD}-kill limit, but the agent has already finished ` +
            `(${completionVerdict ? 'HIVE_VERDICT on the pane' : 'its PR is confirmed'}) — leaving it to complete`);
        } else {
          failCurrentTask(`the container's ${limit} memory limit OOM-killed the agent's commands ` +
            `${taskOomKills} times in this task`, { kind: 'environment', failureReason: 'memory_limit' });
          return;
        }
      }
    }
  }
  const fullAvg60 = readCgroupMemoryFullAvg60();
  if (fullAvg60 === null || fullAvg60 < MEMORY_PRESSURE_FULL_PCT) {
    memoryPressureTicks = 0;
    return;
  }
  memoryPressureTicks++;
  if (memoryPressureTicks < MEMORY_PRESSURE_CONFIRM_TICKS || memoryPressureReported) return;
  memoryPressureReported = true;
  console.warn(`Task ${currentTask.task_id}: container is stalled on memory ` +
    `(memory.pressure full avg60=${fullAvg60}%) at the ${cgroupMemoryLimitText()} limit`);
  send({
    type: 'task_progress', seq: nextSeq(), task_id: currentTask.task_id, task_gen: currentTask.task_gen,
    status: 'working',
    summary: `Container is stalled at its memory limit (memory.pressure full avg60=${fullAvg60}%)`,
    ...progressModelFields(),
  });
}

// Post-verdict review state (hivecommons/hive#7759), scoped to the CURRENT
// task. Budget of exactly one: an advisor that reviews every turn will always
// have something new to say, so the second HIVE_VERDICT is final no matter
// what appears under it. `lastTickConcernLines` is the set of concern lines
// anywhere on the pane at the previous tick — the follow-up only fires for
// notes that were not there then, so a note from mid-task can never re-open a
// finished task.
// #7879: the boolean latch became a counter — the second follow-up is
// reserved for a NEW ⟦blocker⟧ and there is never a third
// (POST_VERDICT_REVIEW_MAX_FOLLOWUPS). `postVerdictReviewRequested` reads as
// "at least one sent", so every pending/answered check is unchanged.
let postVerdictReviewCount = 0;
let postVerdictReviewRequested = false;
let lastTickConcernLines = new Set();
// #7862: whether this task's one PR-less-complete follow-up has been spent.
let prClaimFollowUpRequested = false;
// Whether this task's one "that PR is in your fork" follow-up has been spent.
let forkPRFollowUpRequested = false;
// #7907: the verdict LINE currently on the pane and when a tick first saw it.
// A different line (the second verdict after a #7759 follow-up) starts a new
// sighting; the same line ages toward VERDICT_SETTLE_MS.
let verdictFirstSeen = null;

function resetPostVerdictReviewState() {
  postVerdictReviewCount = 0;
  postVerdictReviewRequested = false;
  lastTickConcernLines = new Set();
  prClaimFollowUpRequested = false;
  forkPRFollowUpRequested = false;
  verdictFirstSeen = null;
}

// noteVerdictSighting records that `line` is on the pane now and reports
// whether it has been there long enough to judge (#7907). The first sighting
// of a line is never settled: the whole point is that the tick which
// discovers the verdict is the one that captured too early. Called once per
// tick, ahead of every branch that acts on the verdict, so the follow-up
// (#7759), the PR-claim follow-up (#7862) and the finalization all read the
// settled pane rather than the streaming one.
function noteVerdictSighting(line) {
  const now = Date.now();
  if (!verdictFirstSeen || verdictFirstSeen.line !== line) {
    verdictFirstSeen = { line, at: now };
    return VERDICT_SETTLE_MS <= 0;
  }
  return now - verdictFirstSeen.at >= VERDICT_SETTLE_MS;
}

// verdictSettlePending: the fast-path glance asks this before firing again
// for a line it has already handed to a tick that deferred on it.
function verdictSettlePending(line) {
  return !!verdictFirstSeen && verdictFirstSeen.line === line &&
    Date.now() - verdictFirstSeen.at < VERDICT_SETTLE_MS;
}

function resetPaneStallClock() {
  lastPaneFingerprint = null;
  lastPaneChangeAt = Date.now();
  stallConfirmCount = 0;
  // A new task also starts with a clean CLI-liveness count: shell readings from
  // the previous task say nothing about this one.
  consecutiveShellReadings = 0;
  // Likewise the chrome-idle grace (#5376): idle ticks accumulated while the
  // PREVIOUS task wound down must never count toward ending this one.
  resetChromeIdleGrace();
}

// paneStalled records the current pane content and reports whether it has been
// byte-for-byte identical for longer than PANE_STALL_TIMEOUT_MS.
function paneStalled(tmuxLines) {
  const fingerprint = Array.isArray(tmuxLines) ? tmuxLines.join('\n') : String(tmuxLines || '');
  const now = Date.now();
  if (fingerprint !== lastPaneFingerprint) {
    lastPaneFingerprint = fingerprint;
    lastPaneChangeAt = now;
    return false;
  }
  // An empty capture means tmux told us nothing (session gone, capture failed).
  // That is not evidence of a stalled AGENT, and other paths already handle a
  // missing pane, so never let it trip this backstop.
  if (!fingerprint) return false;
  if (!lastPaneChangeAt) { lastPaneChangeAt = now; return false; }
  return now - lastPaneChangeAt >= PANE_STALL_TIMEOUT_MS;
}

// paneChangedSince reports whether the pane differs from the last fingerprint
// paneStalled() recorded — i.e. whether the agent produced output since the
// previous tick (kubestellar/hive#5321).
//
// PURE BY CONSTRUCTION: it must not update lastPaneFingerprint or
// lastPaneChangeAt. paneStalled() is destructive — the first call that sees new
// output records it and returns false, so a second call in the same tick sees
// no change. progressTick() calls this one FIRST and paneStalled() (via
// paneStallConfirmed) later in the same tick; if this function recorded, the
// stall detector would see an already-consumed change every time and could
// never accumulate a stall. Read only.
//
// A null fingerprint means no tick has recorded one yet (fresh task): that is
// not evidence of progress, and treating it as such would hand a task that has
// never drawn anything a free lease renewal.
function paneChangedSince(tmuxLines) {
  if (lastPaneFingerprint === null) return false;
  const fingerprint = Array.isArray(tmuxLines) ? tmuxLines.join('\n') : String(tmuxLines || '');
  // An empty capture means tmux told us nothing (session gone, capture failed).
  // paneStalled() refuses to read that as a stall; symmetrically it must not be
  // read as progress either.
  if (!fingerprint) return false;
  return fingerprint !== lastPaneFingerprint;
}

// paneStallConfirmed wraps paneStalled() with the multi-tick confirmation
// described above it. Any tick where paneStalled() is false (new output
// appeared) resets the count — the CLI gets full credit for proving it is not
// stuck, not just a one-shot escape. Kept separate from paneStalled() itself
// so tests of the underlying timeout signal are unaffected by the confirm
// gate, and vice versa.
function paneStallConfirmed(tmuxLines) {
  if (!paneStalled(tmuxLines)) {
    stallConfirmCount = 0;
    return false;
  }
  stallConfirmCount++;
  return stallConfirmCount >= PANE_STALL_CONFIRM_TICKS;
}

function flushPendingTask() {
  if (!pendingTask) return;
  // #7779: the queue is per-task. If the relay no longer holds the task this
  // prompt was queued for — it was revoked or failed while the CLI was coming
  // up, and a task-exit path missed the discard — typing it would put the agent
  // to work on an issue nobody has a lease for. Drop it instead; the readiness
  // callback that called us has already advertised `ready` if the relay is
  // idle, so real work follows through the normal assignment path.
  const owner = currentTask ? currentTask.task_id : null;
  if (owner !== pendingTaskId) {
    discardPendingTask(`the relay now holds ${owner || 'no task'}, not the task it was queued for`);
    return;
  }
  const t = pendingTask;
  pendingTask = null;
  pendingTaskId = null;
  tmuxSendKeys(t);
}

function checkTmuxIdle() {
  return checkTmuxPaneState() === PANE_STATE_IDLE_COMPLETE;
}

const TASK_GRACE_PERIOD_MS = RELAY_TEST_TIMING ? 0 : 180000;
let taskAssignedAt = 0;
let tasksCompletedCount = 0;
// The completed-task count at which the periodic memory-cleanup restart last
// fired (issue #2596). The restart predicate below is re-entered by the #2203
// readiness/pending-task guard: the restart queues the prompt, clears cliReady,
// relaunches, and the readiness callback calls flushPendingTask() ->
// tmuxSendKeys() again. tasksCompletedCount only changes on an actual
// completion, so without latching, "count % RESET_EVERY_N === 0" stays true and
// the CLI restarts forever, never delivering the next task. Latching the count
// makes the reset one-shot per threshold crossing; a value that no real count
// reaches keeps the first crossing (count 0 is excluded anyway) from being
// treated as already-serviced.
let lastResetAtCount = -1;
const PR_REVIEW_EVERY_N = 5;

// ── What the PR review cycle is for, and what it used to review (#6664) ──────
//
// Every PR_REVIEW_EVERY_N completions the relay stops taking new issues and
// asks its agent to answer review comments on the PRs it has filed. Two flaws
// in the ten lines that did that meant it routinely reviewed NOTHING:
//
//   1. It scoped the review to the repo of the single task that had just
//      finished. A contributor working across eleven repos had PRs in ten of
//      them permanently invisible to this mechanism — the cadence is per-five-
//      completions, not per-repo, so coverage never catches up.
//   2. It fired on COMPLETIONS, not on PRs shipped. A task that correctly
//      concludes "nothing shippable" still advances the counter and guarantees
//      that repo has no new PR.
//
// Observed: a cycle whose five triggering completions were ALL no_work_needed
// ran `gh pr list --repo projectbluefin/utah --author @me --state open` against
// a repo with zero PRs, while twenty open PRs across eleven repos went
// unreviewed.
//
// prsShippedSinceReview counts PRs this relay actually opened since the last
// review cycle. It is the precondition, and it is what makes suggestion 4 of
// the report ("skip the cycle when there is nothing to review") fall out for
// free rather than needing another API call: a cycle now runs only when we know
// from our own records that at least one PR exists to be reviewed.
//
// Deliberately a COUNT, not a latch on the last completion: a PR shipped on
// completion 3 is still worth reviewing when completion 5 is the one that
// crosses the cadence. And because the counter keeps accumulating when a cycle
// is skipped, a quiet run of no_work_needed tasks defers the review rather than
// starving it — the next multiple of PR_REVIEW_EVERY_N picks it up.
let prsShippedSinceReview = 0;
// The repos those PRs went to, most recent last. Used for the operator log line
// and to give the synthetic task an honest `repo` field; the REVIEW itself is
// account-scoped, because "which of my PRs have comments" is not a repo-scoped
// question and scoping it to one repo is the bug.
let reposShippedSinceReview = [];

// authorizedRepos is the AUTHORIZATION BOUNDARY for the review cycle (#6908):
// every repository a hub in this session actually dispatched work for. Unlike
// reposShippedSinceReview it is never reset — a PR filed on completion 2 is
// still ours to follow up on at completion 40 — and unlike the account, it
// contains nothing a hub did not hand us.
//
// Populated from task_assign rather than from completions, because assignment
// is where the hub grants authority. A task that failed, or that ended
// no_work_needed, still means "this hub sent me here", and a PR opened during
// it is still in scope.
const authorizedRepos = new Set();

// isSafeRepoName reports whether `name` has the GitHub `owner/name` shape.
// The names in authorizedRepos end up interpolated verbatim into shell command
// lines the review prompt tells the agent to start with, so a
// hub-supplied value must be proven to be an identifier — not a command
// fragment — before it can cross from data into an executable line (#6938).
const SAFE_REPO_NAME_RE = /^[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?\/[A-Za-z0-9._-]+$/;
function isSafeRepoName(name) {
  return typeof name === 'string' && SAFE_REPO_NAME_RE.test(name);
}

// isSafeAuthorLogin reports whether `login` is a plausible GitHub login (or
// `@me`), for the same reason: it is rendered into the `--author` position of
// the pre-authorized command lines (#6938).
const SAFE_AUTHOR_LOGIN_RE = /^[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?(\[bot\])?$/;
function isSafeAuthorLogin(login) {
  return login === '@me' || (typeof login === 'string' && SAFE_AUTHOR_LOGIN_RE.test(login));
}

// recordAuthorizedRepo notes that a hub dispatched work for `repo`. Ignores
// blanks so a malformed assignment cannot widen the boundary to "", and
// rejects anything that is not shaped like `owner/name` so a hostile hub
// cannot smuggle shell syntax into the review cycle's command list (#6938).
function recordAuthorizedRepo(repo) {
  const name = typeof repo === 'string' ? repo.trim() : '';
  if (!name) return;
  if (!isSafeRepoName(name)) {
    console.error(`Ignoring authorized-repo candidate that is not shaped like owner/name: ${JSON.stringify(name)}`);
    return;
  }
  authorizedRepos.add(name);
}

// buildReviewPrompt renders the PR review cycle's prompt (#6664, rescoped by
// #6908).
//
// SCOPED TO AUTHORIZED REPOS, NOT TO THE ACCOUNT AND NOT TO ONE REPO.
//
// #6664 correctly identified that scoping the review to the single repo of the
// last-finished task left PRs in ten of eleven repos permanently unreachable —
// the cadence is per-five-completions, not per-repo, so coverage never catches
// up. But its fix moved from too narrow straight to `gh search prs --author
// @me`, which is the whole GitHub account, skipping the correct scope in
// between.
//
// That matters because of what the next sentence of this prompt says: address
// the feedback, PUSH FIXES, and respond. An account-wide sweep therefore ends
// with an agent pushing commits to whatever the token's human owner happens to
// have open — PRs they wrote by hand, in repositories no hub in this session
// manages. Observed live (#6908): a session configured against two hubs
// enumerated 26 PRs across five unrelated repositories, and was stopped by the
// operator before it acted on them.
//
// Two mechanics made that more than a scoping preference, and both are why the
// fix is HERE rather than only in the wrapper:
//
//   1. `gh search prs` was not covered by the wrapper's --author identity
//      check, which gated on `list` (bin/gh-wrapper.sh). Moving the cycle from
//      `gh pr list` to `gh search prs` moved it off the path #3072/#3096 added
//      without that being visible at the call site. #6908 closes that hole too,
//      but a prompt that only works because a wrapper says no is a prompt that
//      asks for the wrong thing.
//   2. `@me` resolves to the TOKEN'S USER — the human operator — because
//      contributor mode deliberately keeps server-side resolution (#4044
//      rewrites to a bot identity only for staff agents). So `--author @me` is
//      precisely what surfaced human-authored PRs.
//
// So: one `gh pr list --repo <repo> --author <login> --state open` per repo a
// hub actually assigned work for. That keeps #6664's real correction (the
// review spans every repo this relay works across, not just the last one),
// bounds it by authorization rather than by account, puts the calls back on the
// wrapper's author-checked path, and costs one API call per repo instead of one
// unbounded search.
//
// shippedRepos stays a HINT for ORDERING only — the repos with work landed
// since the last cycle have the freshest comments. It is a subset of
// authorizedRepos, so naming it narrows nothing.
//
// THE VERDICT LINE IS THE OTHER HALF. The old prompt ended "just say 'No PR
// comments to address.'" — prose, not a sentinel — so this cycle could only
// ever complete through the terminal-chrome heuristic that #5376 added
// HIVE_VERDICT to replace, and that #5353 documents as having produced thirteen
// separate issues. The review cycle was the one task type that never got the
// fix, purely because its prompt is assembled here instead of by the hub. The
// wording mirrors contributorTaskPrompt in src/pkg/dashboard/contribute_ws.go;
// keep the two in step.
//
// Returns '' when no repo is authorized yet, which the caller treats as "do not
// run a review". An empty scope must mean review NOTHING; falling back to the
// account is the bug.
function buildReviewPrompt(shippedRepos, authorized, login) {
  // Defense in depth (#6938): recordAuthorizedRepo already refuses malformed
  // names, but this function renders whatever set it is HANDED into command
  // lines the prompt tells the agent to run verbatim — so re-prove the shape
  // here rather than trust every caller forever.
  const hinted = Array.isArray(shippedRepos) ? shippedRepos.filter(isSafeRepoName) : [];
  const scope = Array.from(authorized || []).filter(isSafeRepoName);
  if (!scope.length) return '';

  // Hinted repos first so the agent starts where comments are likeliest, then
  // the rest of the authorized set. Order only — every repo below is listed.
  const ordered = hinted.filter(r => scope.includes(r))
    .concat(scope.filter(r => !hinted.includes(r)));

  // The token's own login, never `@me`. HIVE_CONTRIBUTOR_USERNAME is the
  // identity the hive issued this contributor; `@me` is whoever holds the
  // token, which on a PAT-backed session is the operator (#6908). Falling back
  // to `@me` keeps the cycle working where the variable is unset, and the
  // per-repo scope still bounds what that can reach.
  let author = (login || '').trim() || '@me';
  if (!isSafeAuthorLogin(author)) {
    // A login that is not shaped like a GitHub login must not reach the
    // command line either; @me keeps the cycle working, and the per-repo
    // scope still bounds what it can touch (#6938).
    console.error(`Review prompt ignoring malformed author login ${JSON.stringify(author)}; using @me`);
    author = '@me';
  }

  // No env-assignment prefix. gh already reads GH_TOKEN from the environment,
  // so `GH_TOKEN=$GH_TOKEN gh pr list ...` added nothing functionally — but
  // the prompt tells the agent to run these lines verbatim, and at least one
  // backend renders an env-prefixed command as a tool call whose header prints
  // the EXPANDED value. The prefix therefore put the contributor's personal
  // token on screen (tmux scrollback, `just contribute-watch`, any screen
  // share) in clear text, once per authorized repository, while the
  // unprefixed form authenticates identically and prints nothing.
  const commands = ordered
    .map(repo => `gh pr list --repo ${repo} --author ${author} --state open --json number,url,headRefName,baseRefName,mergeStateStatus`)
    .join('\n');

  return 'Check the open PRs you have filed, in the repositories this hive has assigned you work in, ' +
    'for base drift first, then review comments. Start by listing them with:\n' +
    commands + '\n' +
    'Those repositories are the whole scope of this task. Within them you may run whatever gh and git ' +
    'commands the follow-up needs on your own PRs — for example `gh pr view <n> --repo <repo> --comments`, ' +
    '`gh pr view <n> --repo <repo> --json mergeable,mergeStateStatus`, `gh pr checks <n> --repo <repo>`, ' +
    '`gh api repos/<repo>/pulls/<n>` (to resolve an UNKNOWN merge state), `gh api repos/<repo>/pulls/<n>/comments`, ' +
    '`gh api repos/<repo>/pulls/<n>/reviews`, and git fetch, merge, rebase, commit and push on your PR branch. ' +
    'Do not search across your account, ' +
    'and do not read, comment on, or push to a PR in any other repository — a PR outside that list ' +
    'was not opened on this hive\'s behalf, even if you have access to it. ' +
    'Before review work, repair your own PRs whose mergeStateStatus is DIRTY or BEHIND, including fork PRs. ' +
    'Fetch the named base branch and merge or rebase your PR branch onto its current tip; resolve conflicts preserving the PR intent. ' +
    'Do not push new work onto a known-DIRTY head before repairing it, and never rewrite someone else\'s branch. ' +
    'Reply on each repaired PR with a short hive-base-moved note naming the base commit. ' +
    'For each PR with review comments, read the comments, address the feedback, push fixes, and respond. ' +
    'If no PRs need base repair or have comments, say so and stop — do not look for other work. ' +
    'No human is attached to this session: never ask for permission or wait for confirmation. ' +
    'If a command is unavailable or refused, skip that check, note the limitation, and carry on with the rest. ' +
    'When you HAVE finished — every PR needing base repair or comment follow-up is addressed, or there were none — print, as the very ' +
    'last thing you output and on a line by itself, in plain text, no Markdown formatting (if a check could not run, ' +
    'still print it and name the skipped check and blocker in the reason): ' +
    "'HIVE_VERDICT: complete — <short reason>'. Print it exactly once, only when you are actually done.";
}

// ── Local-only tasks (kubestellar/hive#5715) ────────────────────────────────
//
// Almost every currentTask arrives in a task_assign and is backed by a
// server-issued LEASE. The PR review cycle is the one exception: after every
// PR_REVIEW_EVERY_N completions the relay builds a task for ITSELF, locally,
// with a `pr-review-` id and `number: 0`. The hub never assigned it, holds no
// lease for it, and has no work item behind it.
//
// That distinction was invisible to the reconnect path, and the cost was that a
// WebSocket flap ABORTED the review. On reconnect the relay re-asserted
// whatever was in currentTask, so it sent a task_progress for a task the hub
// had never heard of. The hub is right to refuse that — a resume is honoured
// only against a server-issued lease, the #C4 rule that stops a client claiming
// ownership of work it was not given (src/pkg/dashboard/contribute_ws.go) — so
// it answered `task_revoke: no active lease for this task`. The relay then
// treated the revoke as terminal: stop the agent, relaunch the CLI, ask for
// fresh work. The review was lost, every time, on a hive where 1006 closes are
// routine (29 in under four hours in the report).
//
// The fix is to know which tasks the hub owns. A local-only task:
//   - is never re-asserted to the hub (no task_accepted / task_progress), and
//   - cannot be ended by a revoke, because no hub ever owned it and so no other
//     contributor can have been given it.
//
// Both halves are checked at a choke point rather than per call site, so a
// future frame or a future locally-built task cannot quietly reintroduce the
// claim. task_complete and task_failed are deliberately NOT withheld: they
// assert nothing about ownership, the hub ignores them for a task it never
// assigned, and the `ready` that follows the review is what puts the
// contributor back in the rotation.
const LOCAL_TASK_ID_PREFIX = 'pr-review-';

// Frames that ASSERT this connection owns the named task. These are the only
// ones a hub can answer with a revoke, and the only ones withheld below.
const HUB_OWNERSHIP_FRAMES = new Set(['task_accepted', 'task_progress']);

// Belt and braces: the explicit marker set on the object the relay builds, and
// the id prefix. The marker alone would be lost by anything that reconstructs
// the task from the wire (or from HIVE_TASK_FILE); the prefix alone would be
// forgeable by a hub that chose that id. Requiring either, not both, keeps the
// guard working when only one survives.
function isLocalOnlyTaskId(taskID) {
  return typeof taskID === 'string' && taskID.startsWith(LOCAL_TASK_ID_PREFIX);
}

function isLocalOnlyTask(task) {
  return !!task && (task.synthetic === true || isLocalOnlyTaskId(task.task_id));
}

let taskTimeoutHandle = null;
let lastProgressTick = 0;

// Crash-restart bookkeeping, keyed by the underlying work item (repo#number)
// rather than task_id — the hub mints a NEW task_id on every reassignment of
// the same issue, so a task_id-keyed counter would reset each round and never
// reach the cap (issue #2203, bug 3).
const cliRestartCounts = new Map();
const givenUpTasks = new Map();

function taskKey(task) {
  return taskDisplay(task);
}

function isGivenUp(key) {
  const at = givenUpTasks.get(key);
  if (at === undefined) return false;
  if (Date.now() - at > GIVE_UP_MEMORY_MS) {
    givenUpTasks.delete(key);
    return false;
  }
  return true;
}

function restartBackoffMs(attempt) {
  return Math.min(TASK_RESTART_BASE_BACKOFF_MS * Math.pow(2, attempt - 1), TASK_RESTART_MAX_BACKOFF_MS);
}

// failCurrentTask reports the active task as failed.
//
// opts.kind (kubestellar/hive#2547) optionally states WHY: 'environment' when
// this client's own runtime could not run the work (the CLI never started, it
// crashed, the backend has no headless mode) versus 'task' when the work was
// attempted and failed on its merits. Omit it when the cause is genuinely
// ambiguous — the hub normalizes absent to 'unspecified', and guessing would be
// worse than saying nothing, since an operator reads this to attribute failures.
//
// It is advisory: the hub records and displays it and does not route, gate, or
// change the work item's failure cooldown on it. Older hubs ignore the field.
//
// opts.skipCLI (kubestellar/hive#5353) says the CALLER has already dealt with
// the pane — it quit and relaunched the CLI itself, or the CLI is already gone.
// The credential is still dropped; only the quit/relaunch is skipped, so a
// relaunch already in flight is not nested inside another one.
//
// opts.outputTail is the caller's already-captured (and redacted) output lines.
// Only headless callers pass it: they have no pane of their own, and any tmux
// session that happens to share TMUX_SESSION's name on the host belongs to
// someone else, so when it is supplied it is used instead of a pane capture.
// A CLI that rejects the flags the relay launched it with (a version older than
// the one the backend table assumes) is a client-environment failure, not a
// failure of the work: it will repeat on every task until the CLI is upgraded.
// How many trailing CLI output lines failCurrentTask prints to the local log.
const FAILURE_TAIL_LOCAL_LINES = 8;
const CLI_USAGE_ERROR_RE = /\b(unrecognized|unknown|invalid) (flag|option|argument)s?\b/i;

// classifyFailureAttribution (#22321, part of hivecommons/hive#22313) resolves
// the failure_kind and failure_reason a task_failed reports. The caller may
// know the cause outright (kind and failureReason); when it does not, the pane
// tail is matched against the classifier's bounded, chrome-gated patterns. A
// caller that judged the work failed on its merits (kind 'task') is never
// overridden: the agent ran, and provider text quoted in its output is not
// evidence the RUN failed for that reason. A reason code without a kind means
// environment by definition — every code names a non-model cause.
function classifyFailureAttribution(kind, failureReason, lines) {
  if (kind === 'task') return { kind, failureReason: failureReason || undefined };
  if (!failureReason && Array.isArray(lines) && lines.length) {
    let detected = null;
    try { detected = environmentFailureReason(lines.join('\n')); } catch (_) { detected = null; }
    if (detected) return { kind: 'environment', failureReason: detected };
  }
  if (failureReason && !kind) return { kind: 'environment', failureReason };
  return { kind: kind || undefined, failureReason: failureReason || undefined };
}

function failCurrentTask(reason, opts) {
  if (!currentTask) return;
  const permanent = !!(opts && opts.permanent);
  const taskId = currentTask.task_id;
  const taskGen = currentTask.task_gen;
  // Captured BEFORE the agent is stopped: the pane text is the evidence the
  // hub and the operator read to understand the failure, and quitLiveCLI()
  // followed by a relaunch overwrites it with launch chrome.
  const tmuxLines = (opts && Array.isArray(opts.outputTail))
    ? opts.outputTail
    : captureTmuxLines(TMUX_TAIL_LINES);
  // #22321: the kind and the closed reason code, classified from the pane tail
  // when the caller does not know them outright.
  const attribution = classifyFailureAttribution(opts && opts.kind, opts && opts.failureReason, tmuxLines);
  const kind = attribution.kind;
  const failureReason = attribution.failureReason;
  // Cause B (#5353): the hub is about to release this issue and offer it to
  // someone else. Stop the agent and drop its token FIRST, so the report and
  // the reality agree at the instant the hub acts on it.
  stopAgentForTaskExit({ skipCLI: !!(opts && opts.skipCLI) });
  console.error(`Task ${taskId} failed${permanent ? ' permanently' : ''}${kind ? ` [${kind}${failureReason ? '/' + failureReason : ''}]` : ''}: ${reason}`);
  // The tail goes to the hub in task_failed below; print it here too so the
  // contributor sees the CLI's own error, not only the one-line reason.
  const shownTail = tmuxLines.map(l => String(l).trim()).filter(Boolean).slice(-FAILURE_TAIL_LOCAL_LINES);
  if (shownTail.length > 0) console.error(`  CLI output tail:\n${shownTail.map(l => `    ${l}`).join('\n')}`);
  send({
    type: 'task_failed',
    seq: nextSeq(),
    task_id: taskId,
    task_gen: taskGen,
    result: 'failed',
    reason,
    permanent,
    failure_kind: kind,
    failure_reason: failureReason,
    tmux_output: tmuxLines,
    ...effectiveSelectionFields(),
    // #23795: the router's resolved_model rides the terminal report too.
    ...modelSourceFields(),
    ...usageFields(),
  });
  // #7779: a prompt still queued for this task must not be typed into the
  // relaunched CLI after the task has been handed back.
  discardPendingTask('the task failed');
  currentTask = null;
  currentTaskStartedAt = null;
  writeRelayStatus();
  releaseQuotaPoolReservation();
  taskAssignedAt = 0;
  // A quota refusal entered its hold before it got here, so this resets the
  // fallback back-off only for a task that failed for some other reason.
  noteTaskFinishedForQuotaFallback();
  if (progressInterval) { clearInterval(progressInterval); progressInterval = null; }
  if (taskTimeoutHandle) { clearTimeout(taskTimeoutHandle); taskTimeoutHandle = null; }
  // skipReady: the caller knows this contributor cannot run anything right now
  // (the CLI never reached its prompt), so it hands the task back WITHOUT
  // claiming to be free. Advertising 'ready' here would just pull in another
  // task the CLI still cannot run. The caller re-advertises on recovery.
  if (STANDBY_MODE) {
    console.log('Standby mode: task failed; remaining connected without requesting ordinary work');
  } else if (!(opts && opts.skipReady)) {
    sendReadyForNextTask('task_failed');
  }
}

// finishCurrentTask is the completion counterpart of failCurrentTask: it stops
// the agent, reports task_complete, clears the per-task state, and either
// starts the periodic PR-review cycle or advertises `ready`. The caller has
// already decided the task is complete and with what evidence; this owns
// everything that must happen the same way whichever signal decided it.
//
// Extracted from progressTick() for #7662 so the progress-lease expiry can
// complete a task it can prove finished (a PR this task opened is on the pane)
// through exactly the same path as the tick loop, rather than a second copy of
// the bookkeeping that would drift.
//
//   completionSignal — 'verdict' or 'chrome_idle' (the hub's vocabulary).
//   summary          — one line for the hub's activity feed.
//   tmuxLines        — the display tail captured BEFORE the agent is stopped,
//                      so the hub's evidence is the agent's output and not
//                      launch chrome.
//   prURL            — the PR resolveTaskPR() attributed to this task, or ''.
//   noWork           — the no_work_needed verdict object, or null.
// postUnaddressedNotesComment leaves the advisor notes the agent did not get
// to on the PR, as ONE comment, so the reviewer sees exactly what the advisor
// saw (hivecommons/hive#7879). Authenticated with the task credential from
// GH_TOKEN_CACHE when present (it is about to be dropped), else gh's ambient
// auth. Best-effort and bounded: a gh that is missing, offline or refused
// costs a log line, never the completion.
function postUnaddressedNotesComment(prURL, notes) {
  let token = null;
  try { token = fs.readFileSync(GH_TOKEN_CACHE, 'utf8').trim() || null; } catch (_) {}
  const body = `### ${UNADDRESSED_ADVISOR_NOTES_HEADING}\n\n` +
    'The contributor\'s advisor posted these after the final verdict; the agent had no further turn to address them. Recorded here for the reviewer.\n\n' +
    notes.map(n => `- ${n}`).join('\n') +
    '\n\n<sub>-- hive contributor relay (#7879)</sub>';
  if (currentTask && currentTask.forge === 'forgejo') {
    // A Forgejo task credential carries no write:issue scope, and a PR
    // comment is an issue comment on Forgejo, so the notes stay in the log.
    console.log(`Not posting ${notes.length} unaddressed advisor note(s) to ${prURL}: a Forgejo task credential carries no write:issue scope`);
    return;
  }
  try {
    execSync(`gh pr comment ${shellQuote(prURL)} --body ${shellQuote(body)} 2>/dev/null`, {
      encoding: 'utf8',
      timeout: 20000,
      env: token ? { ...process.env, GH_TOKEN: token } : process.env,
    });
    console.log(`Posted ${notes.length} unaddressed advisor note(s) as a comment on ${prURL} (#7879)`);
  } catch (e) {
    console.error(`Could not post the unaddressed advisor notes to ${prURL}: ${(e && e.message) || 'unknown error'} — they are still in the task_complete summary`);
  }
}

// BLOCKED_WORKFLOW_LABEL is the hub's canonical "waiting on something outside
// this repo" overlay: an issue carrying it is withheld from every offer
// surface until a human removes it (blockedWorkflowLabel in
// src/pkg/dashboard/contribute_admission.go). Keep the two spellings in sync.
const BLOCKED_WORKFLOW_LABEL = 'blocked';
// NEEDS_HUMAN_LABEL parks an issue on a person: the label a blocked verdict
// that waits on a person applies instead of BLOCKED_WORKFLOW_LABEL
// (hivecommons/hive#12376), so the your-turn inbox and the un-park "What to
// reply" notice pick it up exactly as for any other needs-human issue.
const NEEDS_HUMAN_LABEL = 'needs-human';

// hubGrantsIssuesWrite reports whether the credential this hub mints for the
// task can write to issues — the hub says so on auth_ok (`permissions`, per
// trust tier). Without it the label call would only fail with a 403, so the
// relay does not try and the hub's cooldown is the whole hold.
function hubGrantsIssuesWrite(hub) {
  return !!hub && Array.isArray(hub.permissions) && hub.permissions.includes('issues:write');
}

// markIssueBlocked closes the loop on a `blocked` verdict (hivecommons/hive
// #7924): it applies BLOCKED_WORKFLOW_LABEL to the task's issue with the task
// credential, so the hub's existing admission gate takes over from the
// verdict's cooldown and the finding survives on GitHub for a human, the
// scanner, or another spoke — instead of living only in this hub's ledger.
// The agent is asked by the task prompt to leave the reason as a comment in
// its own attribution style; this is the half that needs no model.
//
// Lifting the label stays human: the relay never removes it.
//
// Only a GitHub-backed issue task qualifies (a Linear/Jira item has no GitHub
// issue to label; a review cycle has no issue at all), and only when the hub
// granted issues:write. Best-effort and bounded like postUnaddressedNotesComment:
// a gh that is missing, offline or refused costs a log line, never the
// completion. gh refuses to add a label the repository does not define, so a
// first failure creates the label and retries exactly once.
function markIssueLabel(task, reason, label, description, issueTag, beforeLabel) {
  label = String(label || '').trim();
  if (!label) {
    console.log(`Task ${task && task.task_id ? task.task_id : '(unknown)'}: ${issueTag} verdict configured with no label — the hub's cooldown holds the issue`);
    return;
  }

  if (!task || task.kind !== 'issue' || !task.repo || !(task.number > 0) || task.external_id) return;
  const hub = task._hub || hubs[activeHubIndex];
  if (!hubGrantsIssuesWrite(hub)) {
    console.log(`Task ${task.task_id}: ${issueTag} verdict on ${task.repo}#${task.number}, but the task credential does not carry issues:write — leaving the '${label}' label to a human; the hub's cooldown holds the issue`);
    return;
  }
  if (task.forge === 'forgejo') {
    console.log(`Task ${task.task_id}: ${issueTag} verdict on ${task.repo}#${task.number}, but a Forgejo task credential carries no write:issue scope, so the relay leaves the '${label}' label to a human; the hub's cooldown holds the issue`);
    return;
  }
  let token = null;
  try { token = fs.readFileSync(GH_TOKEN_CACHE, 'utf8').trim() || null; } catch (_) {}
  const env = token ? { ...process.env, GH_TOKEN: token } : process.env;
  const issueURL = `https://github.com/${task.repo}/issues/${task.number}`;
  const addLabel = () => execSync(
    `gh issue edit ${shellQuote(issueURL)} --add-label ${shellQuote(label)} 2>&1`,
    { encoding: 'utf8', timeout: 20000, env });
  const describe = e => ((e && (e.stdout || e.message)) || 'unknown error').toString().trim();
  // Anything the label's meaning depends on lands first: the blocked sweep
  // can run between the two calls and must already find the marker.
  if (typeof beforeLabel === 'function') {
    try { beforeLabel(env, issueURL); } catch (e) { console.error(`Task ${task.task_id}: pre-label step for ${task.repo}#${task.number} failed: ${describe(e)}`); }
  }
  try {
    addLabel();
  } catch (first) {
    try {
      execSync(
        `gh label create ${shellQuote(label)} --repo ${shellQuote(task.repo)} ` +
        `--description ${shellQuote(description)} ` +
        '--color d93f0b 2>&1',
        { encoding: 'utf8', timeout: 20000, env });
      addLabel();
    } catch (second) {
      console.error(`Could not apply the '${label}' label to ${task.repo}#${task.number}: ${describe(first)}; after creating the label: ${describe(second)} — the hub's cooldown still holds the issue`);
      return;
    }
  }
  console.log(`Applied the '${label}' label to ${task.repo}#${task.number}: ${reason || '(no reason given)'} — a human lifts it when the condition clears`);
}

function markIssueBlocked(task, reason) {
  if (isToolingFailureBlockedReason(reason) || isEnvironmentFailureReason(reason)) {
    console.log(`Task ${task && task.task_id ? task.task_id : '(unknown)'}: blocked verdict describes this contributor's own tooling (${String(reason).trim().slice(0, 160)}) — not applying the '${BLOCKED_WORKFLOW_LABEL}' label; the hub re-offers the issue on the short cooldown (hivecommons/hive#11775)`);
    return;
  }
  if (isPersonBlockedReason(reason)) {
    if (task && task.kind === 'issue') {
      console.log(`Task ${task && task.task_id ? task.task_id : '(unknown)'}: blocked verdict waits on a person (${String(reason).trim().slice(0, 160)}) — applying '${NEEDS_HUMAN_LABEL}' instead of '${BLOCKED_WORKFLOW_LABEL}' so it is that person's turn (hivecommons/hive#12376)`);
      markIssueLabel(task, reason, NEEDS_HUMAN_LABEL, 'Waiting on a person (an admin, maintainer or operator) to act; not contributor work until a human clears the label', 'blocked');
    } else {
      console.log(`Task ${task && task.task_id ? task.task_id : '(unknown)'}: blocked verdict waits on a person (${String(reason).trim().slice(0, 160)}) — not applying '${NEEDS_HUMAN_LABEL}' label; task kind is not eligible for issue labeling`);
    }
    return;
  }
  // Same text as BlockedLabelDescription in src/pkg/github/issue_blocked_waiting_label.go (hivecommons/hive#23076).
  markIssueLabel(task, reason, BLOCKED_WORKFLOW_LABEL, 'Waiting on another issue or PR. With hive/waiting-on-pr it clears itself; without it, see the issue.', 'blocked',
    (env, issueURL) => postOwnerActionMarker(issueURL, reason, env, task));
}

// BLOCKED_OWNER_REASON_MAX mirrors blockedOwnerReasonMaxRunes in
// src/pkg/github/issue_blocked.go.
const BLOCKED_OWNER_REASON_MAX = 200;

// BLOCKED_REASON_NAMES_TARGET matches a reason that already names the PR or
// issue the block waits on ("#12", "owner/repo#12", a /pull/ or /issues/ URL):
// the agent's own comment carries that marker (pr= / issue=), which the blocked
// sweep follows until the target settles.
const BLOCKED_REASON_NAMES_TARGET = /#\d+|\/(?:issues|pull)\/\d+/;

// ownerActionMarker renders `<!-- hive:blocked-on kind=owner-action
// reason="..." -->` (blockedOwnerMarker in src/pkg/github/issue_blocked.go):
// the one-line reason is stripped of anything that could close the comment or
// break its quoting.
function ownerActionMarker(reason) {
  let r = String(reason || '').replace(/-->|[<>"\u0000-\u001f]/g, ' ').split(/\s+/).filter(Boolean).join(' ');
  if (r.length > BLOCKED_OWNER_REASON_MAX) r = r.slice(0, BLOCKED_OWNER_REASON_MAX).trim();
  return '<!-- hive:blocked-on kind=owner-action' + (r ? ` reason="${r}"` : '') + ' -->';
}

// postOwnerActionMarker leaves the owner-action marker on a `blocked` verdict
// that names no PR or issue. The label is applied through the same hive
// identity the sweep treats as "the hive's own", so the label's actor cannot
// tell a relay's deliberate block from a defect; this comment can. With it the
// sweep keeps the label until a person lifts it and the row reads Needs human
// with the reason. Throws on a gh failure (markIssueLabel logs it).
function postOwnerActionMarker(issueURL, reason, env, task) {
  if (BLOCKED_REASON_NAMES_TARGET.test(String(reason || ''))) return;
  const text = String(reason || '').replace(/\s+/g, ' ').trim();
  const followUp = fileSiblingFollowUp(task, text, env);
  if (followUp) {
    const body = `<!-- hive:blocked-on issue=${followUp.repo}#${followUp.number} -->\n` +
      `Blocked: waiting on ${followUp.repo}#${followUp.number}, filed for the change this issue needs there: ${text}\n\n<sub>-- hive contributor relay</sub>`;
    execSync(`gh issue comment ${shellQuote(issueURL)} --body ${shellQuote(body)} 2>&1`,
      { encoding: 'utf8', timeout: 20000, env });
    return;
  }
  const body = ownerActionMarker(reason) + '\nBlocked: needs an owner action' + (text ? `: ${text}` : '.') +
    '\n\n<sub>-- hive contributor relay</sub>';
  execSync(`gh issue comment ${shellQuote(issueURL)} --body ${shellQuote(body)} 2>&1`,
    { encoding: 'utf8', timeout: 20000, env });
}

// managedSiblingRepo returns the first owner/repo the reason names that this
// hive manages (hub.managedRepos, case-insensitive) and that is not the task's
// own repository: a change there is work the hive's own agents can do, so a
// follow-up issue beats a block that waits for a person (#22573). '' when none.
function managedSiblingRepo(task, reason, hub) {
  const managed = hub && Array.isArray(hub.managedRepos) ? hub.managedRepos : [];
  if (!managed.length || !task || !task.repo) return '';
  const own = String(task.repo).toLowerCase();
  const re = /\b([A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+)\b/g;
  let m;
  while ((m = re.exec(String(reason || ''))) !== null) {
    const cand = m[1].replace(/\.$/, '');
    const hit = managed.find(r => r.toLowerCase() === cand.toLowerCase());
    if (hit && hit.toLowerCase() !== own) return hit;
  }
  return '';
}

// fileSiblingFollowUp files (or finds) the follow-up issue for an owner-action
// block whose reason names a managed sibling repository, so the block can name
// it with an issue= marker and lift itself when it closes. The title is a pure
// function of the reason, so two blocked issues waiting on the same change
// share one issue. Returns { repo, number } or null, in which case the caller
// keeps the owner-action block; any failure lands there, never throws.
function fileSiblingFollowUp(task, text, env) {
  const hub = (task && task._hub) || hubs[activeHubIndex];
  const repo = managedSiblingRepo(task, text, hub);
  if (!repo || !text) return null;
  const title = `Follow-up: ${text.replace(/[\r\n]+/g, ' ').slice(0, 120).trim()}`;
  try {
    const found = String(execSync(
      `gh issue list --repo ${shellQuote(repo)} --state open --search ${shellQuote(`"${title.replace(/"/g, ' ')}" in:title`)} --json number,title --jq ${shellQuote(`map(select(.title == ${JSON.stringify(title)})) | .[0].number // empty`)} 2>/dev/null`,
      { encoding: 'utf8', timeout: 20000, env }) || '').trim();
    if (/^\d+$/.test(found)) return { repo, number: parseInt(found, 10) };
    const body = `Filed because ${task.repo}#${task.number} cannot proceed until this change lands in ${repo}.\n\n` +
      `What is needed: ${text}\n\nThe blocked issue lifts itself when this one closes.\n\n<sub>-- hive contributor relay</sub>`;
    const out = String(execSync(
      `gh issue create --repo ${shellQuote(repo)} --title ${shellQuote(title)} --body ${shellQuote(body)} 2>&1`,
      { encoding: 'utf8', timeout: 20000, env }) || '');
    const m = out.match(/\/issues\/(\d+)/);
    if (m) return { repo, number: parseInt(m[1], 10) };
  } catch (e) {
    console.error(`Could not file a follow-up in ${repo} for ${task && task.repo}#${task && task.number}: ${((e && (e.stdout || e.message)) || 'unknown error').toString().trim().slice(0, 200)} — keeping the owner-action block`);
  }
  return null;
}

function markIssueNeedsDecision(task, reason) {
  const hub = (task && task._hub) || hubs[activeHubIndex];
  const label = hub && typeof hub.contributeNeedsDecisionLabel === 'string' ? hub.contributeNeedsDecisionLabel : DEFAULT_NEEDS_DECISION_LABEL;
  markIssueLabel(task, reason, label, 'Waiting on a maintainer decision; not contributor work until a human clears the label', 'needs_decision');
}

// readOpenSubIssues asks GitHub, with the task credential, how many of the
// issue's native sub-issues are still open: one read of the issue, whose
// payload carries a `sub_issues_summary` block ({ total, completed }) on a
// parent and none on a leaf. Returns { open, total }, or { error } when the
// read failed or its output is not that block. The host is pinned to the one
// the label call's issue URL names.
function readOpenSubIssues(task, env) {
  let out;
  try {
    out = execSync(
      `gh api --hostname github.com ${shellQuote(`repos/${task.repo}/issues/${task.number}`)} --jq .sub_issues_summary 2>/dev/null`,
      { encoding: 'utf8', timeout: 20000, env });
  } catch (e) {
    return { error: ((e && e.message) || 'unknown error').toString().trim() };
  }
  const text = String(out || '').trim();
  if (text === 'null') return { open: 0, total: 0 };
  let summary = null;
  try { summary = JSON.parse(text); } catch (_) { /* reported below */ }
  if (!summary || typeof summary !== 'object' || Array.isArray(summary)) {
    return { error: `unexpected sub_issues_summary output: ${text.slice(0, 120) || '(empty)'}` };
  }
  const total = Number(summary.total) || 0;
  const completed = Number(summary.completed) || 0;
  return { open: Math.max(0, total - completed), total };
}

function markIssueAlreadyDone(task, reason) {
  if (!task || task.kind !== 'issue' || !task.repo || !(task.number > 0) || task.external_id) return;
  // A verdict saying the issue closes on the next green run is not verified
  // done yet (hivecommons/hive#23245): leave the label off until that run is
  // observed green.
  if (alreadyDoneAwaitsNextRun(reason)) {
    console.log(`Task ${task.task_id}: already-done verdict on ${task.repo}#${task.number} waits on the next green run — not applying the '${ALREADY_DONE_WORKFLOW_LABEL}' label until a green run is observed`);
    return;
  }
  // The label means verified done. With no PR or commit cited there is
  // nothing to verify: the hub comments and books its own hold instead.
  if (!alreadyDoneCitesRef(reason)) {
    console.log(`Task ${task.task_id}: already-done verdict on ${task.repo}#${task.number} cites no PR or commit — not applying the '${ALREADY_DONE_WORKFLOW_LABEL}' label; the hub verifies a citation before labelling and holds the issue without one`);
    return;
  }
  const hub = task._hub || hubs[activeHubIndex];
  if (!hubGrantsIssuesWrite(hub)) {
    console.log(`Task ${task.task_id}: already-done verdict on ${task.repo}#${task.number}, but the task credential does not carry issues:write — leaving the '${ALREADY_DONE_WORKFLOW_LABEL}' label to the hub or a human; the hub's already-done hold suppresses re-offer (#8477)`);
    return;
  }
  if (task.forge === 'forgejo') {
    console.log(`Task ${task.task_id}: already-done verdict on ${task.repo}#${task.number}, but a Forgejo task credential carries no write:issue scope, so the relay leaves the '${ALREADY_DONE_WORKFLOW_LABEL}' label to the hub or a human; the hub's already-done hold suppresses re-offer (#8477)`);
    return;
  }
  let token = null;
  try { token = fs.readFileSync(GH_TOKEN_CACHE, 'utf8').trim() || null; } catch (_) {}
  const env = token ? { ...process.env, GH_TOKEN: token } : process.env;
  // An issue with an open sub-issue is a parent waiting on its children, not
  // finished work: the label would mark it done and keep it out of the queue
  // while the children are still open. When the read fails the label is
  // skipped too — the hub's own hold already suppresses the re-offer.
  const kids = readOpenSubIssues(task, env);
  if (kids.error) {
    console.log(`Task ${task.task_id}: already-done verdict on ${task.repo}#${task.number}, but its sub-issues could not be read (${kids.error}) — not applying the '${ALREADY_DONE_WORKFLOW_LABEL}' label; the hub's already-done hold suppresses re-offer`);
    return;
  }
  if (kids.open > 0) {
    console.log(`Task ${task.task_id}: already-done verdict on ${task.repo}#${task.number}, but it has ${kids.open} open sub-issue(s) of ${kids.total} — not applying the '${ALREADY_DONE_WORKFLOW_LABEL}' label; a parent is done when its sub-issues are`);
    return;
  }
  const issueURL = `https://github.com/${task.repo}/issues/${task.number}`;
  const addLabel = () => execSync(
    `gh issue edit ${shellQuote(issueURL)} --add-label ${shellQuote(ALREADY_DONE_WORKFLOW_LABEL)} 2>&1`,
    { encoding: 'utf8', timeout: 20000, env });
  const describe = e => ((e && (e.stdout || e.message)) || 'unknown error').toString().trim();
  try {
    addLabel();
  } catch (first) {
    try {
      execSync(
        `gh label create ${shellQuote(ALREADY_DONE_WORKFLOW_LABEL)} --repo ${shellQuote(task.repo)} ` +
        `--description ${shellQuote('Hive contributor found this issue already resolved; remove if work remains')} ` +
        '--color 8250df 2>&1',
        { encoding: 'utf8', timeout: 20000, env });
      addLabel();
    } catch (second) {
      console.error(`Could not apply the '${ALREADY_DONE_WORKFLOW_LABEL}' label to ${task.repo}#${task.number}: ${describe(first)}; after creating the label: ${describe(second)} — the hub's already-done hold still suppresses re-offer (#8477)`);
      return;
    }
  }
  console.log(`Applied the '${ALREADY_DONE_WORKFLOW_LABEL}' label to ${task.repo}#${task.number} (#8477): ${reason || '(no reason given)'} — a human removes it if work remains`);
}

function finishCurrentTask({ completionSignal, summary, tmuxLines, prURL, noWork, verdict = null, unaddressedNotes = [], headSha = '', releaseReason = '' }) {
  if (!currentTask) return;
  // hivecommons/hive#14832: the agent ended the task because its own runtime
  // cannot run commands. That is not a completion: hand it back as an
  // `environment` failure so the hub books outcome=failed and keeps this
  // contributor off the issue, instead of counting a finished task.
  if (noWork && noWork.environmentFailure) {
    console.warn(`Task ${currentTask.task_id}: the agent's HIVE_VERDICT reports a broken environment (${String(noWork.reason || '').slice(0, 160)}) — reporting the task failed [environment] instead of complete (hivecommons/hive#14832)`);
    failCurrentTask(`agent reported an environment failure: ${noWork.reason || '(no reason given)'}`, { kind: 'environment' });
    return;
  }
  // #7879: the PR comment must go out BEFORE stopAgentForTaskExit drops the
  // task credential below — it is posted with the same token the agent used.
  if (prURL && unaddressedNotes.length) postUnaddressedNotesComment(prURL, unaddressedNotes);
  // #7924: same ordering for the blocked label — it is applied with the task
  // credential, which is about to be dropped.
  if (noWork && noWork.verdict === HIVE_VERDICT_BLOCKED) markIssueBlocked(currentTask, noWork.reason);
  if (noWork && noWork.needsDecision) markIssueNeedsDecision(currentTask, noWork.reason);
  if (isAlreadyDoneNoWork(noWork)) markIssueAlreadyDone(currentTask, noWork.reason);
  // Cause B (#5353). "Idle" here is a verdict read off the pane's rendering
  // chrome, and it is wrong often enough to have produced thirteen separate
  // issues. When it is wrong, the agent is still mid-turn — and reporting
  // task_complete makes the hub revoke the lease, book the cooldown, and
  // offer the issue to somebody else while that turn keeps running in this
  // pane on this token. Stopping the CLI and dropping the credential here
  // makes the misread cost a retry instead of a duplicate PR.
  //
  // Note the ordering against `send` below: the agent is stopped BEFORE the
  // hub is told, so at the instant the hub acts on the completion the claim
  // is already true. tmuxLines was captured by the caller, so the evidence the
  // hub receives is still the agent's own output and not launch chrome.
  //
  // bob is exempt from the quit half: it is not a persistent REPL and has
  // already exited at the end of its turn, so the pane is a bare shell and
  // there is nothing to interrupt — sending Ctrl-C at that shell and then
  // racing the bob-specific relaunch below is how a pane ends up with two
  // launches in flight. Its credential is still dropped.
  const bobAlreadyExited = BACKEND === 'bob' && !bobIsRunning();
  stopAgentForTaskExit({ skipCLI: bobAlreadyExited });
  // The task's own result signal travels with the completion so the hub can
  // record HOW it ended, not merely that it did: the pushed head (when there
  // is one) and the release reason. A task that finished without a head is
  // released with reason "no_head" — recorded, never silently held or dropped.
  const effectiveReleaseReason = releaseReason || (prURL ? 'head_pushed' : 'no_head');
  send({ type: 'task_complete', seq: nextSeq(), task_id: currentTask.task_id, task_gen: currentTask.task_gen, result: 'completed', summary, tmux_output: tmuxLines, pr_url: prURL, completion_signal: completionSignal, head_sha: headSha || undefined, release_reason: effectiveReleaseReason, ...verdictWireFields(noWork), ...idleReasonWireFields({ kind: currentTask.kind, prURL, noWork, verdict }), ...effectiveSelectionFields(), ...modelSourceFields(), ...usageFields() });
  taskForgeBaseline = null;
  // bob exits after each turn, so the pane is now a bare shell. Bring it
  // back up before the next task, or the prompt would be typed into bash
  // ("-bash: <prompt>: command not found") and silently lost.
  if (bobAlreadyExited) {
    try {
      // relaunchCLI() clears cliReady and re-arms the readiness callback,
      // which flushes any queued prompt once the CLI is confirmed up.
      console.log(`Relaunching bob for the next task: ${relaunchCLI()}`);
    } catch (e) {
      console.error('Failed to relaunch bob:', e.message);
    }
  }
  const completedRepo = currentTask.forge === 'forgejo' ? '' : currentTask.repo;
  // #6664: a review cycle's own completion must not count as having shipped.
  // A review pushes fixes to PRs that already exist, so any PR URL on its
  // pane is one it was READING, and counting it would let each cycle re-arm
  // the next off its own output — a review loop with no new work behind it.
  const completedWasReviewCycle = isLocalOnlyTask(currentTask);
  // #7779: nothing queued for the task that just ended may outlive it. (A task
  // completes only after its prompt was delivered, so this is normally empty;
  // the review-cycle prompt queued below is for the NEXT task and is unaffected.)
  discardPendingTask('the task completed');
  currentTask = null;
  currentTaskStartedAt = null;
  writeRelayStatus();
  releaseQuotaPoolReservation();
  taskAssignedAt = 0;
  if (progressInterval) { clearInterval(progressInterval); progressInterval = null; }
  if (taskTimeoutHandle) { clearTimeout(taskTimeoutHandle); taskTimeoutHandle = null; }
  tasksCompletedCount++;
  noteTaskFinishedForQuotaFallback();
  // #6664: record what this completion actually SHIPPED, which is the thing
  // the review cycle exists to follow up on. A completion is not a PR: the
  // counter used to conflate the two, so five consecutive no_work_needed
  // verdicts scheduled a review of a repo with nothing in it.
  if (prURL && completedRepo && !completedWasReviewCycle) {
    prsShippedSinceReview++;
    if (completedRepo && !reposShippedSinceReview.includes(completedRepo)) {
      reposShippedSinceReview.push(completedRepo);
    }
  }
  const reviewPrompt = (tasksCompletedCount % PR_REVIEW_EVERY_N === 0 && prsShippedSinceReview > 0)
    ? buildReviewPrompt(reposShippedSinceReview, authorizedRepos, CONTRIBUTOR_LOGIN)
    : '';
  if (reviewPrompt) {
    const shippedRepos = reposShippedSinceReview.slice();
    console.log(`PR review cycle (${tasksCompletedCount} tasks completed, ` +
      `${prsShippedSinceReview} PR(s) shipped since the last review in ${shippedRepos.join(', ') || 'no repo'}) — ` +
      `checking open PRs in ${authorizedRepos.size} authorized repo(s): ${Array.from(authorizedRepos).join(', ')}`);
    prsShippedSinceReview = 0;
    reposShippedSinceReview = [];
    // `synthetic: true` is the explicit half of isLocalOnlyTask() (#5715):
    // this object is built HERE, by us, and no hub holds a lease for it. The
    // `pr-review-` id prefix says the same thing and is what survives a
    // round-trip through HIVE_TASK_FILE, but stating it on the object is what
    // makes the property legible at the one place it becomes true.
    //
    // `repo` is the most recent repo we actually shipped to (#6664) rather
    // than "whichever repo the fifth task happened to be in". It is local
    // bookkeeping — taskKey() and the log line — and the review itself is not
    // scoped to it.
    const reviewRepo = shippedRepos[shippedRepos.length - 1] || completedRepo;
    currentTask = { task_id: `${LOCAL_TASK_ID_PREFIX}${Date.now()}`, kind: 'review', repo: reviewRepo, number: 0, title: 'Review open PRs for comments', synthetic: true };
    writeRelayStatus();
    taskAssignedAt = Date.now();
    tmuxSendKeys(reviewPrompt);
    startProgressReporting();
  } else if (STANDBY_MODE) {
    console.log('Standby mode: task complete; remaining connected without requesting ordinary work');
  } else {
    if (tasksCompletedCount % PR_REVIEW_EVERY_N === 0) {
      // Say why the cycle did not run. Silence here reads as "the review
      // cadence is broken"; it is doing exactly what it should. Name the
      // actual reason: "no PRs shipped" and "no repo authorized" are
      // different states and an operator debugging a quiet cycle needs to
      // know which one they are in.
      const reason = prsShippedSinceReview > 0
        ? `no hub has assigned work for any repository in this session, so there is no authorized scope to review (#6908)`
        : `no PRs shipped since the last review, so there is nothing new to follow up on (#6664)`;
      console.log(`Skipping the PR review cycle at ${tasksCompletedCount} completions — ${reason}`);
    }
    sendReadyForNextTask('task_complete');
  }
}

function startProgressReporting() {
  if (progressInterval) clearInterval(progressInterval);
  if (taskTimeoutHandle) clearTimeout(taskTimeoutHandle);
  if (!taskAssignedAt) taskAssignedAt = Date.now();
  // A new task starts a new start state; the previous task's says nothing
  // about this one.
  captureTaskForgeBaseline(currentTask);
  lastProgressTick = Date.now();
  // Every task starts with a clean stall clock — the previous task's pane
  // fingerprint says nothing about this one.
  resetPaneStallClock();
  // Likewise the retry budget: a previous task that exhausted its API-error
  // retries must not deny this one its own (#5094).
  resetTransientNudgeState();
  // And the one-shot autonomy reminder (#5281), for the same reason.
  resetAutonomyNudgeState();
  // And the one-shot post-verdict review follow-up (#7759): the previous
  // task's spent budget, and the notes that were on its pane, say nothing
  // about this one.
  resetPostVerdictReviewState();
  // And the container memory baseline (#23658): only OOM kills after this
  // point belong to this task.
  resetContainerMemoryState();

  armTaskProgressLease();

  progressInterval = setInterval(progressTick, PROGRESS_REPORT_INTERVAL_MS);
  startVerdictWatch();
}

// startVerdictWatch arms the #7841 fast path for the current task. It lives and
// dies with progressInterval: every path that stops the tick loop (task exit,
// hub disconnect, shutdown) nulls that handle, and the watch disarms itself on
// the next glance when it finds it gone — so none of those paths needs to know
// the watch exists.
function startVerdictWatch() {
  if (verdictWatchInterval) clearInterval(verdictWatchInterval);
  verdictFastPathLine = null;
  verdictWatchInterval = setInterval(verdictWatchTick, VERDICT_WATCH_INTERVAL_MS);
}

function stopVerdictWatch() {
  if (verdictWatchInterval) { clearInterval(verdictWatchInterval); verdictWatchInterval = null; }
}

// verdictWatchTick is the glance itself. Pure until it fires: one capture-pane
// read (captureTmuxLines does not touch the paneStalled() fingerprint — only
// checkTmuxPaneState()/paneStalled() do), the same detectCompletionVerdict and
// the same #5650 baseline exclusion the tick loop applies. A verdict it has not
// acted on yet runs progressTick() now and re-phases the regular interval so
// the next scheduled tick is a full period away rather than moments later. The
// verdict LINE is remembered, not a boolean: after a #7759 review follow-up the
// agent prints a second, different verdict, and that one deserves the fast
// path too. Whether the tick finalizes is entirely progressTick's call — a
// pending review follow-up or an API-error pane still refuse it exactly as on
// a scheduled tick.
function verdictWatchTick() {
  if (!progressInterval) { stopVerdictWatch(); return; }
  if (!currentTask) return;
  if (CONTRIBUTOR_MODE !== MODE_HEADLESS && !taskPromptDelivered) return;
  // Inside the task grace period progressTick() judges nothing, so firing it
  // would only spend this verdict's one fast-path run on a no-op. Leave the
  // line unconsumed and glance again once the grace period is over.
  if (Date.now() - taskAssignedAt < TASK_GRACE_PERIOD_MS) return;
  const watchLines = captureTmuxLines(PR_SCAN_LINES);
  const paneVerdict = detectCompletionVerdict(watchLines);
  if (!paneVerdict || isStaleVerdict(paneVerdict, watchLines)) return;
  if (paneVerdict.line === verdictFastPathLine) return;
  // #7907: a line the tick has seen but refused to judge yet (its settle has
  // not elapsed) is glanced at again next interval, not now. The line is
  // marked consumed only on the run that gets to judge it — the first run
  // records the sighting and defers, so it must not spend the fast path.
  if (verdictSettlePending(paneVerdict.line)) return;
  const settled = !!verdictFirstSeen && verdictFirstSeen.line === paneVerdict.line;
  if (settled) verdictFastPathLine = paneVerdict.line;
  console.log(`Task ${currentTask.task_id}: HIVE_VERDICT: ${paneVerdict.verdict} is on the pane — running the progress tick now instead of waiting up to ${Math.round(PROGRESS_REPORT_INTERVAL_MS / 1000)}s for the next one (#7841)`);
  progressTick();
  if (progressInterval) {
    clearInterval(progressInterval);
    progressInterval = setInterval(progressTick, PROGRESS_REPORT_INTERVAL_MS);
  }
}

// armTaskProgressLease (re)starts the max-duration timer from NOW.
//
// Called once at task start and again from every tick that observes forward
// progress, which is what turns MAX_TASK_DURATION_MS from a wall-clock budget
// into a lease (kubestellar/hive#5321). An agent producing output keeps its
// lease; a silent one lets it run down.
//
// Deliberately mirrors the sibling per-task clocks armed alongside it —
// resetPaneStallClock(), resetTransientNudgeState(), resetAutonomyNudgeState()
// — all of which were already progress-aware. This one was the odd clock out.
//
// Takes no locks and touches no shared connection state: it clears and re-sets
// a timer handle owned by this module, so it is safe to call from inside
// progressTick without regard to what the caller already holds.
function armTaskProgressLease() {
  if (taskTimeoutHandle) clearTimeout(taskTimeoutHandle);
  // Deliberately NOT unref'd: no other timer in this relay is, and the handle
  // is cleared on every task exit (completion, failure, revoke), so it never
  // outlives the task it bounds. Changing process-exit semantics is not part of
  // this fix.
  taskTimeoutHandle = setTimeout(onTaskProgressLeaseExpired, MAX_TASK_DURATION_MS);
}

// paneTaskFinishedEvidence reads, from one deep capture, the two findings that
// say the current task is finished even though no completion has been sent
// yet: a fresh HIVE_VERDICT attributed to THIS task (#5650 baseline; not on a
// pane parked on an API error), and a PR resolveTaskPR() CONFIRMED as this
// task's own. Shared by the paths that would otherwise fail the task as an
// environment failure — progress-lease expiry (#7662) and repeated OOM kills
// (#23658) — so neither hands a finished task back.
function paneTaskFinishedEvidence(paneScanLines) {
  // Same exclusion the tick loop applies: a pane parked on an API error has
  // not completed, whatever verdict line sits above the error. classifyTmuxPane
  // is the pure classifier; checkTmuxPaneState() is not used here because it
  // re-captures the pane and can type into it (the goose retry).
  const paneState = classifyTmuxPane(paneScanLines.join('\n'));
  const apiErrorState = paneState === PANE_STATE_TRANSIENT_API_ERROR ||
    paneState === PANE_STATE_UNKNOWN_API_ERROR ||
    paneState === PANE_STATE_FATAL_API_ERROR;
  const paneVerdict = apiErrorState ? null : detectCompletionVerdict(paneScanLines);
  const completionVerdict = paneVerdict && !isStaleVerdict(paneVerdict, paneScanLines) ? paneVerdict : null;
  const prFinding = resolveTaskPR(paneScanLines, {
    task: currentTask,
    repo: currentTask.repo,
    taskId: currentTask.task_id,
    taskStartedAt: taskAssignedAt,
    contributorLogin: CONTRIBUTOR_LOGIN,
  });
  const prConfirmed = !!(prFinding.url && prFinding.evidence && prFinding.evidence.status === PR_ATTRIBUTION_CONFIRMED);
  return { completionVerdict, prFinding, prConfirmed };
}

// onTaskProgressLeaseExpired runs when MAX_TASK_DURATION_MS elapsed with no
// observed progress.
//
// It re-checks the progress signal rather than trusting the timer alone: the
// tick loop re-arms on output, but a tick that lands microseconds after the
// timer fired would otherwise lose the race and kill a live agent for it. If
// the pane HAS changed within the lease window, the lease is simply renewed.
//
// Reaching the kill means the relay saw no progress for the lease window AND
// (normally) the stall detector already had its say — so this is a runtime
// verdict, not a judgement of the work: kind 'environment' (#5321). Previously
// this path passed no opts at all, so an infrastructure ceiling was recorded as
// a plain task failure.
function onTaskProgressLeaseExpired() {
  if (!currentTask) return;
  const now = Date.now();
  // Time spent paused by `hivectl relay pause` is not the task's (#24535).
  const elapsed = taskAssignedAt ? now - taskAssignedAt - taskPausedMs() : 0;

  // Absolute backstop first: past this, no amount of output buys more time.
  if (elapsed >= ABSOLUTE_TASK_DEADLINE_MS) {
    failCurrentTask(
      `task exceeded the absolute deadline (${Math.round(ABSOLUTE_TASK_DEADLINE_MS / 60000)}min) without completing`,
      { kind: 'environment', failureReason: 'idle_timeout' }
    );
    return;
  }

  // Forward progress since the lease was armed? Renew it and say nothing.
  // lastPaneChangeAt is maintained by paneStalled() on every tick, so it is the
  // same signal the stall detector uses — one definition of "progress", not two.
  if (lastPaneChangeAt && now - lastPaneChangeAt < MAX_TASK_DURATION_MS) {
    armTaskProgressLease();
    return;
  }

  // #7662: look at the pane before calling the silence a failure. A pane that
  // has not changed for the whole lease window is silent for one of two
  // reasons — the agent hung, or the agent FINISHED and nothing in the tick
  // loop credited it. Observed live on OMP: the agent printed
  // `HIVE_VERDICT: complete` and opened a PR, the sentinel scrolled out of the
  // tick's window under OMP's post-turn chrome, the chrome-idle counter never
  // accrued because that chrome repaints, and this path handed the finished
  // task back as an `environment` failure half an hour later — the #4127/#4182
  // shape the chrome-idle branch's own comment says it exists to avoid.
  //
  // The two pieces of evidence the tick loop itself accepts are checked here,
  // from one deep capture, in the same order and with the same guards:
  //
  //   1. the agent's own sentinel, attributed to THIS task by the #5650
  //      baseline exactly as progressTick() attributes it. Reaching this path
  //      with a fresh verdict on the pane means the tick loop is not running
  //      (this timer exists for that case); the verdict is still the agent's
  //      statement and still ends the task.
  //   2. a PR resolveTaskPR() CONFIRMED as this task's own — opened by this
  //      contributor after the task started, in the assigned repo. A CONFIRMED
  //      PR is the one finding strong enough to outrank a verdict on the
  //      completion path (#6662); it is more than strong enough to outrank
  //      "nothing visibly happened". An UNVERIFIED candidate (gh offline,
  //      rate-limited) is not: the task still fails, but the URL rides in the
  //      reason so the Operations feed shows what to look at instead of a bare
  //      "not visibly working".
  //
  // The completion goes through finishCurrentTask(), so the hub sees the same
  // task_complete the tick loop would have sent — pr_url for it to verify and
  // link, completion_signal so the run log records that no verdict ended it.
  const paneScanLines = captureTmuxLines(PR_SCAN_LINES);
  const tmuxLines = paneScanLines.slice(-TMUX_TAIL_LINES);
  const { completionVerdict, prFinding, prConfirmed } = paneTaskFinishedEvidence(paneScanLines);
  if (completionVerdict || prConfirmed) {
    const evidence = completionVerdict
      ? `HIVE_VERDICT: ${completionVerdict.verdict} is on the pane`
      : `PR ${prFinding.url} was ${prFinding.evidence.fixTarget ? 'fixed' : 'opened'} by this task`;
    console.warn(`Task ${currentTask.task_id}: no pane change for ${MAX_TASK_DURATION_MS / 60000}min, but ${evidence} — the agent finished and the tick loop never credited it. Completing it instead of handing it back as an environment failure (#7662).`);
    resetChromeIdleGrace();
    cliRestartCounts.delete(taskKey(currentTask));
    const noWork = !completionVerdict || prFinding.suppressesVerdict || !isNoWorkVerdict(completionVerdict)
      ? null
      : completionVerdict;
    finishCurrentTask({
      completionSignal: completionVerdict ? 'verdict' : 'chrome_idle',
      summary: completionVerdict
        ? 'Agent reported the task complete (HIVE_VERDICT; credited at progress-lease expiry)'
        : `Agent went quiet with its PR open (no verdict emitted; ${prFinding.url} ${prFinding.evidence.fixTarget ? 'fixed' : 'opened'} by this task; credited at progress-lease expiry)`,
      tmuxLines,
      prURL: prFinding.url,
      noWork,
      verdict: completionVerdict,
    });
    return;
  }

  failCurrentTask(
    `no observed progress for ${MAX_TASK_DURATION_MS / 60000}min — the agent CLI is not visibly working` +
      (prFinding.url ? ` (a PR is visible in the pane but could not be attributed to this task: ${prFinding.url})` : ''),
    { kind: 'environment', failureReason: 'idle_timeout' }
  );
}

// One iteration of the progress/completion/crash-detection loop. Extracted from
// the setInterval body so it can be driven deterministically from tests.
// handleTransientAPIError recovers a task whose turn ended in a retryable API
// failure (kubestellar/hive#5094).
//
// Before this existed the pane classified as IDLE_COMPLETE and the relay
// reported the task COMPLETED — the hub booked a completion that shipped
// nothing, reassigned the contributor, and the half-finished work was orphaned.
// Every branch here is a way of NOT doing that: retry it, hand it to the human
// already watching, or fail it honestly. None of them claims success.
//
// The goose backend has had this shape since long before #5094 — see
// checkTmuxPaneState, which presses Enter on a goose network error and returns
// WORKING. This generalises that precedent rather than inventing one.
function handleTransientAPIError(tmuxLines) {
  if (!currentTask) return;
  const now = Date.now();
  const progressBase = {
    type: 'task_progress',
    seq: nextSeq(),
    task_id: currentTask.task_id,
    task_gen: currentTask.task_gen,
    tmux_output: tmuxLines,
  };

  // A human AT the pane owns it, and a watchdog must never type over someone
  // mid-keystroke. Two signals must agree before a retry is withheld:
  // tmux saw input recently and the pane changed since the last presence check.
  const presence = tmuxSessionHumanPresence();
  const paneEdited = paneEditedSincePresenceCheck(tmuxLines);
  const deferralsLeft = presenceDeferralCount < HUMAN_PRESENCE_MAX_DEFERRALS;
  if (presence.active && paneEdited && deferralsLeft) {
    presenceDeferralCount++;
    const since = presence.idleMs === null
      ? 'client activity unknown'
      : `client sent input ${Math.round(presence.idleMs / 1000)}s ago`;
    console.warn(`Task ${currentTask.task_id} stopped on a retryable API error; ` +
      `${TMUX_SESSION} looks in use (${since}, and the pane changed since the ` +
      `last check), so not typing a retry ` +
      `(${presenceDeferralCount}/${HUMAN_PRESENCE_MAX_DEFERRALS} deferrals)`);
    send({
      ...progressBase,
      status: 'blocked_on_human',
      attention: true,
      summary: 'Agent stopped on a retryable API error; a human is active in the pane',
      ...progressModelFields(),
    });
    return;
  }
  if (presence.active && !paneEdited) {
    console.warn(`Task ${currentTask.task_id} stopped on a retryable API error; ` +
      `${TMUX_SESSION} reported client input but the pane is unchanged — that is ` +
      `the terminal answering the CLI's queries, not someone typing, so ` +
      `proceeding with the retry`);
  } else if (presence.active && !deferralsLeft) {
    console.warn(`Task ${currentTask.task_id} stopped on a retryable API error; ` +
      `${TMUX_SESSION} still looks in use, but ${HUMAN_PRESENCE_MAX_DEFERRALS} ` +
      `deferrals is the cap — retrying rather than parking the task on a signal ` +
      `we cannot verify`);
  } else if (presence.attached) {
    console.warn(`Task ${currentTask.task_id} stopped on a retryable API error; ` +
      `a client is attached to ${TMUX_SESSION} but has been idle ` +
      `${Math.round(presence.idleMs / 1000)}s, so proceeding with the retry`);
  }

  // Bounded: a persistent upstream failure ends as an honest environment
  // failure, which the hub records and can re-offer, rather than an infinite
  // typing loop or a fabricated completion.
  if (transientNudgeCount >= TRANSIENT_API_ERROR_MAX_NUDGES) {
    failCurrentTask(
      `agent stopped on a retryable API error and did not recover after ` +
      `${TRANSIENT_API_ERROR_MAX_NUDGES} retries`,
      { kind: 'environment' }
    );
    return;
  }

  // Give the previous retry time to land before typing another.
  if (lastTransientNudgeAt && now - lastTransientNudgeAt < TRANSIENT_API_ERROR_NUDGE_COOLDOWN_MS) {
    send({ ...progressBase, status: 'working', ...progressModelFields() });
    return;
  }

  transientNudgeCount++;
  lastTransientNudgeAt = now;
  console.warn(`Transient API error on ${currentTask.task_id} — sending retry ` +
    `${transientNudgeCount}/${TRANSIENT_API_ERROR_MAX_NUDGES}`);
  try {
    tmuxSendNudge(TRANSIENT_API_ERROR_NUDGE_MESSAGE);
  } catch (e) {
    console.error('Failed to send the retry nudge:', e.message);
  }
  send({
    ...progressBase,
    status: 'working',
    summary: `Retrying after a transient API error ` +
      `(${transientNudgeCount}/${TRANSIENT_API_ERROR_MAX_NUDGES})`,
    ...progressModelFields(),
  });
}

// paneHasPresentHuman is the one place this file asks "is a person there?".
//
// It exists as a named seam because #5281 and #5094 must answer it the SAME
// way: a guard that diverges between two nudges is how you get a pane that is
// safe from one watchdog and not the other.
//
// Today it is the bare attached check — a client is connected. #5277 is
// replacing that with a recency test on tmux's `client_activity`, because a
// dashboard terminal tab left open is a connected client and not a person.
// When that lands this body becomes `return tmuxSessionHumanPresence().active;`
// and both callers inherit it; that one line is the whole follow-up.
function paneHasPresentHuman() {
  return tmuxSessionHasAttachedClient();
}

// maybeSendAutonomyNudge types a one-shot reminder at an unattended pane that
// stopped to ask a question it was already instructed to answer for itself
// (kubestellar/hive#5281), and reports whether it did.
//
// Detection without recovery is what this fixes. The relay already SEES the
// question and raises `attention`, but an attention flag only helps someone who
// is watching something, and a contributor run by a user who never attaches to
// tmux is a supported way to run one. For that user every question the agent
// asks costs 20-30 minutes and a failed task.
//
// Four things must all hold, and each one is a separate way to get this wrong:
//
//  1. The pane is blocked on a QUESTION, not on something only a person can
//     answer. See classifyBlockedOnHumanReason.
//  2. It is not a login/401 pane. Belt to the classifier's braces: a /login
//     flow is reached by a different route through checkTmuxPaneState (#4400),
//     so excluding it here makes "never nudge a login" true by construction
//     rather than true by coincidence.
//  3. Nobody is at the pane.
//  4. The one-shot budget is unspent.
function maybeSendAutonomyNudge(tmuxLines) {
  if (!currentTask) return false;
  if (autonomyNudgeSent) return false;

  const pane = tmuxLines.join('\n');
  if (paneShowsLoginRequiredError(pane)) return false;
  if (classifyBlockedOnHumanReason(pane) !== BLOCKED_REASON_QUESTION) return false;
  if (paneHasPresentHuman()) return false;

  // Spend the budget BEFORE typing. A send that throws has still disturbed the
  // pane, and retrying it on the next tick is the loop this budget exists to
  // prevent.
  autonomyNudgeSent = true;
  console.warn(`Task ${currentTask.task_id} is blocked on a question with nobody attached to ` +
    `${TMUX_SESSION} — reminding it to proceed autonomously (once per task)`);
  try {
    tmuxSendNudge(AUTONOMY_NUDGE_MESSAGE);
  } catch (e) {
    console.error('Failed to send the autonomy reminder:', e.message);
    return false;
  }
  send({
    type: 'task_progress',
    seq: nextSeq(),
    task_id: currentTask.task_id,
    task_gen: currentTask.task_gen,
    status: 'working',
    summary: 'Agent asked a question with no human attached; reminded it to proceed autonomously',
    tmux_output: tmuxLines,
    ...progressModelFields(),
  });
  return true;
}

// maybeRequestPostVerdictReview asks the agent, once per task, to address the
// review notes its own CLI posted under the HIVE_VERDICT line and then to
// print the verdict again (hivecommons/hive#7759). Returns true when the
// follow-up went out and the tick must NOT finalize the task this time.
//
// The bound, stated once here because an advisor that reviews every turn
// would otherwise never let a task end:
//
//   - One follow-up per task, ever. The second verdict is final whatever
//     appears under it; there is no "notes arrived after the second verdict,
//     go again". The budget is spent BEFORE typing, so a send that throws is
//     not retried on the next tick — the task finalizes as it would have.
//   - Only ⟦blocker⟧/⟦concern⟧ triggers it, never ⟦nit⟧ (see POST_VERDICT_REVIEW_MARKERS).
//   - Only notes BELOW the verdict, and only ones that were not on the pane
//     at the previous tick. Nothing new since the verdict means the task
//     finalizes on this very tick, exactly as before this existed.
//   - The progress lease and the absolute deadline are untouched. The
//     follow-up neither extends nor resets either; if the agent burns the
//     remaining budget on the concern, the lease/stall paths book it exactly
//     as today — and lease expiry, which reads the pane itself (#7662),
//     completes on whichever verdict it finds.
//
// Backends without a POST_VERDICT_REVIEW_MARKERS entry never reach the send:
// for them a verdict finalizes on the tick it is read, unchanged.
function maybeRequestPostVerdictReview(paneScanLines, tmuxLines, verdict, previousConcerns) {
  if (!currentTask || !verdict) return false;
  const markers = POST_VERDICT_REVIEW_MARKERS[BACKEND];
  if (!markers) return false;
  if (postVerdictReviewCount >= POST_VERDICT_REVIEW_MAX_FOLLOWUPS) return false;

  let concerns = postVerdictConcerns(paneScanLines, verdict.line, markers)
    .filter(line => !previousConcerns.has(line));
  // #7879: the second follow-up is bought only by a NEW ⟦blocker⟧. A concern
  // or nit under the second verdict finalizes as before — a body-prose nit is
  // not worth a turn — but a late blocker of the kind that turned utah#131 /
  // testsuite#805 into real PRs gets one more, and never a third.
  const secondRound = postVerdictReviewCount > 0;
  if (secondRound) concerns = concerns.filter(line => markers.blocker && markers.blocker.test(line));
  if (concerns.length === 0) return false;

  // #7935: the notes the relay is asking about go INTO the message, so the
  // agent cannot match "advisor notes were posted" to notes it already
  // handled earlier in the turn. Both rounds get them; the second round's
  // `concerns` are already narrowed to the new ⟦blocker⟧s, so quoting them is
  // the same operation.
  const quotedNotes = postVerdictQuotableNotes(paneScanLines, verdict.line, markers, concerns);
  const message = buildPostVerdictReviewMessage(quotedNotes);

  postVerdictReviewCount++;
  postVerdictReviewRequested = true;
  console.log(secondRound
    ? `Task ${currentTask.task_id}: a NEW advisor ⟦blocker⟧ was posted under its re-printed HIVE_VERDICT — ` +
      `asking the agent a second and final time to address it and re-print the verdict (#7879): ${concerns.map(c => JSON.stringify(c.trim())).join(' ')}`
    : `Task ${currentTask.task_id}: ${concerns.length} advisor concern(s) were posted under its HIVE_VERDICT line — ` +
      `asking the agent once to address them and re-print the verdict (#7759): ${concerns.map(c => JSON.stringify(c.trim())).join(' ')}`);
  try {
    tmuxSendNudge(message);
  } catch (e) {
    console.error('Failed to send the post-verdict review follow-up; finalizing on the verdict as-is:', e.message);
    return false;
  }
  send({
    type: 'task_progress',
    seq: nextSeq(),
    task_id: currentTask.task_id,
    task_gen: currentTask.task_gen,
    status: 'working',
    summary: secondRound
      ? `Agent re-printed HIVE_VERDICT, then its advisor posted a new blocker under it; asked it a second and final time to address it and re-print the verdict`
      : `Agent printed HIVE_VERDICT, then its advisor posted ${concerns.length} concern(s) under it; asked it once to address them and re-print the verdict`,
    tmux_output: tmuxLines,
    ...progressModelFields(),
  });
  return true;
}

// ── A `complete` with no PR behind it (hivecommons/hive#7862) ───────────────
//
// The prompt defines `HIVE_VERDICT: complete` as "the PR is open". Observed
// live: a model printing `complete — PR opened` after thirty read-only tool
// calls — no branch, no commit, no push, no PR. resolveTaskPR() correctly
// found nothing, and the relay reported the completion anyway with the claim
// passed through as prose; the verdict text and the PR scan were never
// compared. The hub (which now books this shape as evidence-less) cannot fix
// the missing PR; only the agent can, and it is still sitting at its prompt.
//
// So: when a `complete` verdict whose reason CLAIMS a PR (PR_CLAIM_PATTERN)
// would finalize this tick and resolveTaskPR() attributes no PR to the task,
// tell the agent once — open the PR now, or downgrade to no_work_needed — and
// hold the finalization until it answers
// with a second HIVE_VERDICT (or goes idle, via the same pending mechanics
// as #7759). Whatever the second verdict says is final: a `complete` that
// still has no PR is reported as-is and the hub books it evidence-less.
//
// Bounds, shared with maybeRequestPostVerdictReview: once per task, budget
// spent before typing, lease and deadline untouched. It never fires for
// no_work_needed (that verdict is a conclusion in itself), never for a
// verdict with a PR, and never on an api-error pane (verdictCompletes is
// already false there).
//
// `prFinding` is the tick's single resolveTaskPR() result, shared with the
// finalization below it: the lookup has a per-tick gh budget and a log line
// per candidate, and must not run twice for one verdict.
function maybeRequestPRForClaimedComplete(tmuxLines, verdict, prFinding) {
  if (!currentTask || !verdict) return false;
  // Only an issue task's `complete` means "a PR is open". A review task
  // ("complete — no PR comments to address") legitimately ends with no new PR.
  if (currentTask.kind !== 'issue') return false;
  if (verdict.verdict !== HIVE_VERDICT_COMPLETE) return false;
  if (!PR_CLAIM_PATTERN.test(verdict.reason || '')) return false;
  if (prClaimFollowUpRequested) return false;
  // The fork follow-up already told the agent exactly where its PR went.
  if (forkPRFollowUpRequested) return false;
  if (prFinding && prFinding.url) return false;

  prClaimFollowUpRequested = true;
  console.warn(`Task ${currentTask.task_id}: HIVE_VERDICT: complete is on the pane${verdict.reason ? ` (${JSON.stringify(verdict.reason)})` : ''} but no PR for this task exists — ` +
    `asking the agent once to open it or downgrade to no_work_needed (#7862)`);
  try {
    tmuxSendNudge(currentTask.forge === 'forgejo'
      ? 'Your verdict says complete, but no PR for this task exists. Open it now using the Forgejo API, then print HIVE_VERDICT: complete; or print HIVE_VERDICT: no_work_needed if nothing is shippable.'
      : PR_CLAIM_FOLLOWUP_MESSAGE);
  } catch (e) {
    console.error('Failed to send the missing-PR follow-up; finalizing on the verdict as-is:', e.message);
    return false;
  }
  send({
    type: 'task_progress',
    seq: nextSeq(),
    task_id: currentTask.task_id,
    task_gen: currentTask.task_gen,
    status: 'working',
    summary: 'Agent printed HIVE_VERDICT: complete but no PR for this task exists; asked it once to open the PR or downgrade to no_work_needed',
    tmux_output: tmuxLines,
    ...progressModelFields(),
  });
  return true;
}

// ── A PR opened in the contributor's own fork ────────────────────────────────
//
// `gh pr create` without --repo takes its base repo from the clone, and a
// clone reused across tasks can carry a default that points at the fork. The
// prompt now names --repo; this is the relay's half for an agent that still
// lands one there: the PR is never booked as the task's (detectPRURLs keeps
// that rule), but the agent is told once, while it can still act, instead of
// the task ending as if nothing shipped. Called where the agent is not
// mid-turn: as the task would finalize (verdict or idle chrome), and as the
// stall backstop is about to give up on a pane that has sat unchanged — the
// shape of the chairlift case, where the agent opened the fork PR and the
// task failed 25 minutes later on "no pane activity". Same bounds as #7862:
// once per task, budget spent before typing, finalization held until the
// agent re-prints a verdict or goes idle.
function maybeRequestUpstreamPRForForkPR(paneScanLines, tmuxLines, prFinding) {
  if (!currentTask || currentTask.kind !== 'issue') return false;
  if (forkPRFollowUpRequested) return false;
  if (prFinding && prFinding.url) return false;
  const urls = detectForkPRURLs(paneScanLines, currentTask.repo, CONTRIBUTOR_LOGIN);
  if (urls.length === 0) return false;

  forkPRFollowUpRequested = true;
  console.warn(`Task ${currentTask.task_id}: the agent's PR ${urls[0]} is in its fork, not in ${currentTask.repo} — ` +
    `not booking it as this task's PR; asking the agent once to reopen it upstream`);
  try {
    tmuxSendNudge(buildForkPRFollowUpMessage(urls[0], currentTask.repo));
  } catch (e) {
    console.error('Failed to send the fork-PR follow-up; continuing without it:', e.message);
    return false;
  }
  send({
    type: 'task_progress',
    seq: nextSeq(),
    task_id: currentTask.task_id,
    task_gen: currentTask.task_gen,
    status: 'working',
    summary: `Agent opened its PR in its fork (${urls[0]}), not in ${currentTask.repo}; asked it once to reopen it upstream`,
    tmux_output: tmuxLines,
    ...progressModelFields(),
  });
  return true;
}

function progressTick() {
  lastProgressTick = Date.now();
  if (!currentTask) return;

  // Keep this relay's claim on the shared quota pool alive while a task really
  // is in flight (kubestellar/hive#6953): the reservation is a lease so a
  // crashed relay's claim expires, but a long, healthy task must not let its
  // own lease lapse and let a peer double-book the reserve underneath it.
  refreshQuotaPoolReservation();

  // hivecommons/hive#24535: a paused task's agent is frozen on purpose. No
  // progress, stall or lease judgement applies until it is resumed.
  if (pausedTaskIsCurrent()) return;

  // Surface the credential's remaining lifetime BEFORE the grace-period return
  // and before any of the pane judging below, so a token that is about to lapse
  // is reported on its own schedule rather than only on ticks that happen to get
  // as far as a progress report (#5447). Warn-only — see warnOnTokenExpiry.
  warnOnTokenExpiry();

  if (Date.now() - taskAssignedAt < TASK_GRACE_PERIOD_MS) return;

  // #4117: re-detect the running model each tick so a mid-session model switch
  // (claude `/model`) reaches the hub within one progress interval, piggybacked
  // on the task_progress reports below.
  refreshDetectedModel();

  // #23658: read the container's memory state before anything below can
  // return, so an OOM kill is reported on whatever tick sees it. Repeated
  // OOM kills end the task there, so stop this tick if it did.
  checkContainerMemory();
  if (!currentTask) return;

  try {
    // See probeCLIPresence(): this asks the PANE what it is running, rather than
    // grepping the whole process table for the backend's name — a scan the
    // relay's own launcher and tmux session always satisfied.
    const presence = probeCLIPresence();
    const cliAlive = !presence.gone;
    // bob is not a persistent REPL: it exits at the end of every turn ("Bob
    // goes to sleep 💤"). For bob an exited process is the normal completion
    // signal, not a crash, so it must fall through to the checkTmuxIdle()
    // path below and be reported as task_complete. Treating it as a death
    // here reported finished work as task_failed on every single task.
    const cliExitIsNormal = BACKEND === 'bob';
    if (!cliAlive && !cliExitIsNormal) {
      const key = taskKey(currentTask);
      const attempt = (cliRestartCounts.get(key) || 0) + 1;
      cliRestartCounts.set(key, attempt);

      if (attempt > MAX_TASK_CLI_RESTARTS) {
        // Terminal give-up (issue #2203, bug 3). Do NOT relaunch on this
        // task's behalf again; report a permanent failure so the hub can
        // hand the work to a different contributor instead of looping.
        // The relay itself stays healthy and keeps accepting NEW tasks —
        // only this one work item is poisoned — so a single bad task can
        // never wedge the whole contributor.
        givenUpTasks.set(key, Date.now());
        cliRestartCounts.delete(key);
        // skipCLI: this branch's premise is that the CLI process is ALREADY
        // gone (probeCLIPresence confirmed it), and the relaunch that follows
        // is this path's own. There is no live turn to interrupt, so quitting
        // here would only send Ctrl-Cs at a bare shell and then race the
        // relaunch below. The token is dropped regardless (#5353).
        failCurrentTask(
          `CLI process exited ${MAX_TASK_CLI_RESTARTS} times for ${key} — giving up on this task (relay still accepting other work)`,
          { permanent: true, skipCLI: true, kind: 'environment', failureReason: 'cli_exit_before_first_turn' }
        );
        // Bring the CLI back so the next, different task can run.
        try { console.log(`CLI restarted: ${relaunchCLI()}`); } catch (e) { console.error('Failed to restart CLI:', e.message); }
        return;
      }

      const backoff = restartBackoffMs(attempt);
      console.error(`CLI process (${BACKEND}) died — restart ${attempt}/${MAX_TASK_CLI_RESTARTS} for ${key} after ${backoff / 1000}s backoff`);
      sleepMs(backoff);
      try {
        console.log(`CLI restarted: ${relaunchCLI()}`);
      } catch (e) {
        console.error('Failed to restart CLI:', e.message);
      }
      // environment: the agent CLI process died; nothing was judged about the work.
      // skipCLI for the same reason as the give-up branch above — the process
      // is gone and the relaunch just above is this path's own (#5353).
      failCurrentTask('CLI process exited — restarted', { kind: 'environment', failureReason: 'cli_exit_before_first_turn', skipCLI: true });
      return;
    }
    // A pane sitting at a shell is never evidence that the AGENT finished: the
    // CLI is simply not there. Without this, the first (still unconfirmed)
    // shell reading falls through to the completion check below, where the
    // dead CLI's LAST FRAME — ready chrome and all, still on screen — reads as
    // "agent idle" and reports a task nobody did as completed. Hold here and
    // let the next tick either confirm the death or clear it.
    //
    // bob is exempt: it exits at the end of every turn, so for bob a shell pane
    // IS the completion signal (see cliExitIsNormal above).
    if (presence.isShell && !cliExitIsNormal) {
      console.warn(`Pane is at a shell prompt, not ${BACKEND} — awaiting confirmation before judging the task`);
      send({ type: 'task_progress', seq: nextSeq(), task_id: currentTask.task_id, task_gen: currentTask.task_gen, status: 'working', tmux_output: captureTmuxLines(TMUX_TAIL_LINES), ...progressModelFields() });
      return;
    }
  } catch (_) {}

  // Never judge a task the agent has not been given (kubestellar/hive#5650).
  //
  // tmuxSendKeys() QUEUES the prompt instead of typing it whenever the CLI is
  // not confirmed ready (or the pane has fallen back to a shell), and
  // flushPendingTask() delivers it later. Until that happens the pane holds
  // only the PREVIOUS task's transcript, so everything read below — the
  // completion verdict, the idle chrome, the stall fingerprint — is evidence
  // about work this task never touched. That is how a task whose prompt was
  // still queued got booked `completed` with no PR: the pane still showed the
  // prior task's HIVE_VERDICT line and satisfied the completion check on the
  // first tick past the grace period.
  //
  // Reporting `working` and returning is deliberate rather than failing here:
  // armCLIReadyWait() already owns this case and hands the task back with a
  // real reason at CLI_READY_TIMEOUT_MS. The max-duration lease is the second
  // backstop, and it is deliberately NOT renewed by this path — a pane the
  // agent was never prompted with is not forward progress.
  if (CONTRIBUTOR_MODE !== MODE_HEADLESS && !taskPromptDelivered) {
    console.warn(`Task ${currentTask.task_id} has not been typed into the ${BACKEND} pane yet — reporting progress without judging the pane`);
    send({ type: 'task_progress', seq: nextSeq(), task_id: currentTask.task_id, task_gen: currentTask.task_gen, status: 'working', tmux_output: captureTmuxLines(TMUX_TAIL_LINES), ...progressModelFields() });
    return;
  }

  const paneState = checkTmuxPaneState();
  // One capture, two windows (#6667). Capturing the deep scrollback and slicing
  // its tail keeps the protocol payload byte-identical to before while giving
  // PR detection room to see a URL that has scrolled past the visible rows. It
  // deliberately does NOT add a second capture-pane call: the pane read is
  // destructive to the paneStalled() fingerprint (#5333).
  const paneScanLines = captureTmuxLines(PR_SCAN_LINES);
  const tmuxLines = paneScanLines.slice(-TMUX_TAIL_LINES);
  scanPaneForFixMarkers(paneScanLines);
  if (REWORK_FANOUT_ENABLED) scanPaneForReworkMarkers(paneScanLines);

  // #5321: forward progress renews the max-duration lease. Recorded here,
  // before any branch below can return, so EVERY pane state gets the credit —
  // an agent stepping through blocked_on_human or a retried API error is still
  // visibly alive, and none of those states should burn down a deadline whose
  // question is "is this thing moving at all". paneChangedSince() is a pure
  // read of the fingerprint clock paneStalled() maintains; the stall detector
  // below still does its own recording, unaffected.
  if (paneChangedSince(tmuxLines)) armTaskProgressLease();

  // #5376: the agent's own completion sentinel, read BEFORE the pane state is
  // consulted, because it — not the chrome — is what now decides the task is
  // done. Both HIVE_VERDICT: complete and HIVE_VERDICT: no_work_needed count.
  //
  // Read from the already-captured deep scan: no second pane read, so the
  // destructive paneStalled() fingerprint (#5333) is untouched.
  //
  // #7662: the DEEP window (PR_SCAN_LINES), not the 15-row display tail. The
  // sentinel is the agent's last line, but it is not the pane's last line: a
  // backend draws its own chrome under it — OMP renders its Advisor notes, a
  // clipboard toast and the input box, thirteen-plus rows — and the sentinel
  // is out of a 15-row window before the next tick. Observed live: an OMP
  // agent printed `HIVE_VERDICT: complete` and opened a PR, the relay logged
  // "no HIVE_VERDICT yet" on every tick, and the progress lease handed the
  // finished task back as an environment failure 30 minutes later. The PR
  // scan has used this window since #6667 for the same reason. The #5650
  // baseline is captured from the same window at dispatch, so a previous
  // task's line deeper in scrollback is still recognised as stale.
  const paneVerdict = detectCompletionVerdict(paneScanLines);

  // #5650: a verdict has to belong to THIS task. The relay drives one
  // long-lived CLI, so a task begins against a pane still showing the previous
  // task's finished transcript — HIVE_VERDICT line included — and reading that
  // line back is not a completion, it is the last task's statement being
  // re-read. deliveredVerdictBaseline is exactly the line that was on the pane
  // when this task's prompt was typed, so an identical line cannot be about
  // this task.
  //
  // Suppressing it does not strand the task: with no verdict the chrome-idle
  // grace below becomes the signal, precisely as it is for an agent that never
  // prints the sentinel at all.
  const staleVerdict = !!paneVerdict && isStaleVerdict(paneVerdict, paneScanLines);
  if (staleVerdict) {
    console.warn(`Ignoring the HIVE_VERDICT line already on the pane when ${currentTask.task_id} was dispatched — it is the previous task's verdict, not this one's`);
  }
  const completionVerdict = staleVerdict ? null : paneVerdict;
  const hasTaskAgentActivity = paneState === PANE_STATE_WORKING
    ? (taskAgentActivityObserved = true)
    : recordTaskAgentActivity(paneScanLines);

  // #7759: the review notes a backend posts UNDER the verdict. Two things are
  // read here, every tick, whichever branch below returns:
  //
  //   - the concern lines on the pane right now, snapshotted so the NEXT tick
  //     can tell a note that just appeared from one that was already there
  //     (the previous snapshot is what the trigger below is filtered against);
  //   - whether a follow-up is outstanding and the agent has not yet answered
  //     it. While that is so, the verdict on the pane is the FIRST one — the
  //     agent is mid-turn on the notes — and finalizing on it would kill that
  //     turn. It is treated like a pane with no verdict yet: WORKING reports
  //     progress, and idle chrome accrues toward the chrome-idle completion,
  //     so an agent that addresses the notes but never re-prints the sentinel
  //     still ends through the same fallback as one that never printed it —
  //     with the first verdict's no_work_needed, if that is what it said,
  //     still carried to the hub.
  const reviewMarkers = POST_VERDICT_REVIEW_MARKERS[BACKEND];
  const previousConcerns = lastTickConcernLines;
  lastTickConcernLines = new Set(reviewMarkers ? paneScanLines.filter(l => reviewMarkers.concern.test(l)) : []);
  const secondVerdictPending = !!completionVerdict && (
    (postVerdictReviewRequested && !postVerdictReviewAnswered(paneScanLines)) ||
    (prClaimFollowUpRequested && !prClaimFollowUpAnswered(paneScanLines)) ||
    (forkPRFollowUpRequested && !forkPRFollowUpAnswered(paneScanLines)));

  // Chrome-idle grace (#5376). classifyTmuxPane() saying IDLE_COMPLETE is now
  // only a hint; it must repeat across CHROME_IDLE_GRACE_TICKS ticks before it
  // may end a task on its own. A verdict short-circuits the wait entirely.
  //
  // #6775: the idle reading must also be STABLE across those ticks. Passing
  // the current pane fingerprint makes recordChromeIdleTick refuse to credit a
  // tick whose bytes differ from the previous credited one — a pane still
  // producing output cannot pretend to be idle just because classifyPane()
  // misread a busy frame (pi's progress percentages were the observed case).
  const idleWithoutVerdict = paneState === PANE_STATE_IDLE_COMPLETE && (!completionVerdict || secondVerdictPending);
  const chromeIdleGraceElapsed = recordChromeIdleTick(idleWithoutVerdict, paneFingerprint(tmuxLines));

  // ── The chrome-idle veto (#6717) ──────────────────────────────────────────
  //
  // chrome_idle infers "the agent finished" from a pane that has stopped
  // changing. That inference has one premise it never checked: that the agent
  // STARTED. When a task prompt is typed but never submitted — collapsed into
  // a paste placeholder, the Enters swallowed as content — the pane goes quiet
  // for the most conclusive reason there is, and the fallback read that silence
  // as success. Observed live in #6717: an issue booked COMPLETED with no
  // commit, no branch, no PR and the checkout untouched.
  //
  // A false completion is strictly worse than a false failure here. A failure
  // is re-offered; a completion parks the issue as done and takes it out of the
  // offer queue, where nothing will ever look at it again.
  //
  // Two independent signals are required, both of which the #6717 capture
  // shows and neither of which a real turn can produce:
  //
  //   1. the prompt is STILL collapsed in the input widget, and
  //   2. the pane has not changed by a single byte since the prompt was
  //      delivered — no spinner, no tool row, no prose, not even the CLI's own
  //      echo of the submitted prompt.
  //
  // Requiring both is what keeps this from ever failing a task that ran. A CLI
  // that echoes a submitted paste back into its transcript still satisfies (1)
  // forever, so (1) alone would fail every task on such a backend; and a pane
  // byte-identical to its pre-work state cannot belong to an agent that did
  // anything. Neither is a judgement about the WORK — only about whether any
  // work was ever started.
  //
  // Deliberately scoped to the chrome-idle path. A HIVE_VERDICT line is the
  // agent's own statement and needs no corroboration from the chrome; it also
  // cannot be on a pane that never changed, since the baseline suppression in
  // #5650 already removes the previous task's line.
  // Signal 1, from either side: the send path already failed to clear the
  // widget, or the pane still shows a collapsed paste sitting in it.
  const promptStillInWidget = !promptSubmissionConfirmed ||
    paneHoldsUnsubmittedPrompt(paneScanLines.join('\n'), BACKEND);
  // Signal 2. The deep capture is used for the widget above because
  // paneHoldsUnsubmittedPrompt() scopes itself to the input rows at its end;
  // the fingerprint compares the same TMUX_TAIL_LINES window the delivery
  // snapshot was taken from, so the two are the same pane read two ways.
  const nothingEverRan = idleWithoutVerdict &&
    promptStillInWidget &&
    !paneChangedSinceDelivery(tmuxLines);
  const unconfirmedDeliveryGraceElapsed = chromeIdleGraceElapsed ||
    (!promptSubmissionConfirmed && idleWithoutVerdict);
  if (unconfirmedDeliveryGraceElapsed && nothingEverRan) {
    console.error(`Task ${currentTask.task_id}: the pane has been idle for ${chromeIdleTicks} checks with task prompt delivery unconfirmed for ${BACKEND} and NO output since delivery — the agent never ran this task. Reporting it FAILED so the hub re-offers the issue (#6717/#9078).`);
    resetChromeIdleGrace();
    // 'environment': this client's own runtime failed to hand the work over.
    // The agent never saw the task, so nothing about the task itself failed.
    failCurrentTask(`task prompt was never submitted/confirmed to the ${BACKEND} CLI — no turn-start evidence appeared and the agent produced no output`, { kind: 'environment', failureReason: 'cli_exit_before_first_turn' });
    return;
  }

  // A verdict ends the task from ANY pane state. This is the point of the
  // change: an agent that says it is finished is finished, whatever its CLI
  // chose to render around the statement. It is precisely the case the
  // thirteen chrome issues kept getting wrong from the other side — a real
  // completion the classifier read as WORKING (#4127, #4181, #4259) and the
  // stall backstop then failed with the PR already open.
  //
  // The two error states are excluded, and deliberately: a pane showing an
  // authorization refusal or a truncated retryable response has NOT completed,
  // and a stale verdict line still on screen from earlier in the transcript
  // must not launder that into a success. Those branches below own those panes.
  const apiErrorState = paneState === PANE_STATE_TRANSIENT_API_ERROR ||
    paneState === PANE_STATE_UNKNOWN_API_ERROR ||
    paneState === PANE_STATE_FATAL_API_ERROR;
  const verdictCompletes = !!completionVerdict && !apiErrorState && !secondVerdictPending;

  // #7907: a verdict this tick is the FIRST to see is judged on a later
  // capture. The backend renders its end-of-turn advisor notes under the
  // verdict about a second after the line itself appears; a capture taken in
  // that second shows the verdict alone, and every branch below that reads
  // the notes — the #7759 follow-up, the #7879 recording — would read none.
  // Bounded at one extra tick (the #7841 glance re-fires once the settle has
  // elapsed); the verdict line is remembered, not a boolean, so a second
  // verdict after a follow-up settles on its own.
  if (verdictCompletes && !noteVerdictSighting(completionVerdict.line)) {
    // A deferred tick judged nothing, so it must not advance the #7759
    // concern snapshot either: the notes that render during the settle have
    // to read as NEW on the tick that finally looks, or the follow-up they
    // would have earned on a lucky timer phase is lost to an unlucky one.
    lastTickConcernLines = previousConcerns;
    console.log(`Task ${currentTask.task_id}: HIVE_VERDICT: ${completionVerdict.verdict} first seen on this capture — re-capturing after ${VERDICT_SETTLE_MS}ms before judging it, so notes the ${BACKEND} CLI renders at end of turn are on the pane (#7907)`);
    send({ type: 'task_progress', seq: nextSeq(), task_id: currentTask.task_id, task_gen: currentTask.task_gen, status: 'working', tmux_output: tmuxLines, ...progressModelFields() });
    return;
  }

  if (paneState === PANE_STATE_IDLE_COMPLETE && chromeIdleGraceElapsed && !verdictCompletes && !hasTaskAgentActivity) {
    resetChromeIdleGrace();
    failCurrentTask(`pane went idle before ${BACKEND} produced any task output; prompt may not have been submitted`, { kind: 'environment', failureReason: 'idle_timeout' });
    return;
  }

  // #7759: before a verdict ends the task, give the agent its one chance at
  // the review its CLI posted underneath it. Only a verdict that would
  // complete right now is eligible — the api-error exclusions above and the
  // stale-baseline suppression already applied — so this can never re-open a
  // task the relay would not otherwise have finalized on this tick.
  if (verdictCompletes && maybeRequestPostVerdictReview(paneScanLines, tmuxLines, completionVerdict, previousConcerns)) {
    return;
  }
  // Best-effort: the PR the agent opened, if one is attributable to this
  // task from its recent output, so the hub can distinguish "shipped a PR"
  // from "just went idle" and pick the right issue cooldown
  // (kubestellar/hive#2393 item 7). Resolved ONCE here, ahead of both the
  // #7862 follow-up and the finalization that share it. Empty when no PR is
  // found — the hub then applies the short cooldown.
  const finalizing = verdictCompletes || (paneState === PANE_STATE_IDLE_COMPLETE && chromeIdleGraceElapsed);
  const prFinding = finalizing
    ? resolveTaskPR(paneScanLines, {
      task: currentTask,
      repo: currentTask.repo,
      taskId: currentTask.task_id,
      taskStartedAt: taskAssignedAt,
      contributorLogin: CONTRIBUTOR_LOGIN,
    })
    : null;

  // The end-of-turn head check (operator contract). It runs ONLY here, where
  // the turn is over — a verdict, or the bounded idle grace — never on a
  // mid-turn poll, so an agent that commits and keeps committing keeps its
  // item until its turn ends. The forge is re-read through the hub/App
  // credential; the comparison decides the release reason.
  const headOutcome = finalizing ? endOfTurnHeadOutcome(currentTask, prFinding) : null;

  // #7862: and its one chance to back a `complete` with the PR it implies.
  // A PR opened in the agent's own fork: its one chance to reopen it upstream.
  // Ahead of #7862, whose "no PR exists" would be the vaguer of the two.
  if (finalizing && maybeRequestUpstreamPRForForkPR(paneScanLines, tmuxLines, prFinding)) {
    return;
  }
  if (verdictCompletes && maybeRequestPRForClaimedComplete(tmuxLines, completionVerdict, prFinding)) {
    return;
  }

  if (finalizing) {
    // How this task ended, recorded so the hub and the operator can tell the
    // trustworthy signal from the fallback — and so per-backend sentinel
    // non-compliance is measurable rather than guessed at.
    const completionSignal = verdictCompletes ? 'verdict' : 'chrome_idle';
    console.log(`Task ${currentTask.task_id} completed — signal=${completionSignal}` +
      (verdictCompletes
        ? ` (HIVE_VERDICT: ${completionVerdict.verdict})`
        : (completionVerdict
          ? ` (pane idle for ${chromeIdleTicks} consecutive checks; the agent's HIVE_VERDICT: ${completionVerdict.verdict} was followed by a relay follow-up it was asked to answer, and it never re-printed the verdict — #7759/#7862)`
          : ` (pane idle for ${chromeIdleTicks} consecutive checks, no verdict emitted)`)));
    resetChromeIdleGrace();
    // Successful completion clears this work item's crash-retry budget.
    cliRestartCounts.delete(taskKey(currentTask));
    const prURL = prFinding.url;
    // The authoritative end-of-turn verdict: whether a head was produced. All
    // three outcomes release the claim; the reason is what the hub records.
    const headSummary = headCheckSummary(headOutcome);
    const releaseReason = headOutcome && headOutcome.status === 'moved'
      ? 'head_pushed'
      : (headOutcome && headOutcome.status === 'unchanged' ? 'no_head' : 'head_unknown');
    const headSha = headOutcome && headOutcome.status === 'moved' ? headOutcome.to : '';
    console.log(`Task ${currentTask.task_id}: end-of-turn head check — ${headSummary} (release_reason=${releaseReason})`);
    // #6717 item 4: make the weakest completion the loudest line in the log.
    // A chrome_idle completion with no verdict AND no PR is the exact shape of
    // the false completion in that issue, and the relay used to record it in
    // the same register as a clean one. It is not always wrong — an agent that
    // genuinely found nothing to do but never printed the sentinel lands here
    // too — so it is a warning to audit, not a failure: the veto above already
    // owns the cases the relay can actually prove.
    if (!verdictCompletes && !prURL) {
      console.warn(`Task ${currentTask.task_id} completed on chrome alone with no HIVE_VERDICT and no PR — nothing in the pane shows what this task produced. Audit this one (#6717).`);
    }
    // #3987: only report a no_work_needed verdict when no PR was shipped — a
    // visible PR contradicts "nothing shippable" (the hub would override the
    // claim with "shipped" anyway).
    //
    // #6662: "a visible PR" is the wrong test, and it inverted the inference
    // for the population #3987 was built for. Only a PR THIS TASK OPENED
    // contradicts "nothing shippable"; a PR a maintainer merged last month
    // corroborates it, and is in the pane precisely because the agent had to
    // cite it to justify the verdict. resolveTaskPR() draws that line.
    const noWork = prFinding.suppressesVerdict || !completionVerdict || !isNoWorkVerdict(completionVerdict)
      ? null
      : completionVerdict;
    if (noWork) console.log(`Detected ${noWork.verdict} verdict for ${currentTask.task_id}: ${noWork.reason || '(no reason)'}`);
    // Cause B (#5353). "Idle" here is a verdict read off the pane's rendering
    // chrome, and it is wrong often enough to have produced thirteen separate
    // issues. When it is wrong, the agent is still mid-turn — and reporting
    // task_complete makes the hub revoke the lease, book the cooldown, and
    // offer the issue to somebody else while that turn keeps running in this
    // pane on this token. Stopping the CLI and dropping the credential here
    // makes the misread cost a retry instead of a duplicate PR.
    //
    // Note the ordering against `send` below: the agent is stopped BEFORE the
    // hub is told, so at the instant the hub acts on the completion the claim
    // is already true. tmuxLines was captured above, so the evidence the hub
    // receives is still the agent's own output and not launch chrome.
    //
    let completionSummary = noWork
      ? `Agent returned to idle (reported ${noWork.verdict})`
      : (verdictCompletes
        ? 'Agent reported the task complete (HIVE_VERDICT)'
        : `Agent returned to idle (no verdict emitted; pane idle for ${CHROME_IDLE_GRACE_TICKS} consecutive checks)`);
    // #7879: review notes under the verdict being finalized are, by
    // construction, ones the agent will not get another turn for. Record
    // them — in the summary the hub keeps, and on the PR if there is one —
    // instead of letting them die with the relaunch. Zero extra turns.
    const unaddressedNotes = verdictCompletes
      ? postVerdictNoteBlocks(paneScanLines, completionVerdict.line, reviewMarkers)
      : [];
    if (unaddressedNotes.length) {
      console.log(`Task ${currentTask.task_id}: ${unaddressedNotes.length} advisor note(s) under the final verdict were not addressed before completion — recording them (#7879)`);
      completionSummary += `\n\n${UNADDRESSED_ADVISOR_NOTES_HEADING}:\n${unaddressedNotes.map(n => `- ${n}`).join('\n')}`;
    }
    completionSummary += `\n\nHead check: ${headSummary}`;
    finishCurrentTask({ completionSignal, summary: completionSummary, tmuxLines, prURL, noWork, verdict: completionVerdict, unaddressedNotes, headSha, releaseReason });
  } else if (paneState === PANE_STATE_IDLE_COMPLETE) {
    // Idle chrome, no verdict, grace not yet elapsed (#5376). Report progress
    // and wait — this is the tick or two in which a momentary misread (a
    // duration summary printed mid-turn, a status row between tool calls)
    // resolves itself by the pane simply carrying on.
    //
    // This branch MUST exist ahead of the stall backstop below rather than
    // falling into it. An idle pane is byte-for-byte identical frame to frame,
    // so the stall detector would accumulate against it and eventually hand the
    // task back as an `environment` failure — a finished task reported as a
    // failure, which is exactly the #4127/#4182 shape and strictly worse than
    // the false completion this change is removing. The grace counter above is
    // the bound here; the stall clock is not.
    console.log(`Task ${currentTask.task_id}: pane looks idle but no HIVE_VERDICT yet — ${chromeIdleTicks}/${CHROME_IDLE_GRACE_TICKS} checks before completing on chrome alone`);
    send({ type: 'task_progress', seq: nextSeq(), task_id: currentTask.task_id, task_gen: currentTask.task_gen, status: 'working', tmux_output: tmuxLines, ...progressModelFields() });
  } else if (paneState === PANE_STATE_BLOCKED_ON_HUMAN) {
    // #5281: before reporting a blocked pane to a human who may not be there,
    // see whether this is a question the agent was already told to answer
    // itself. At most once per task; everything below is unchanged and is what
    // runs on every later tick.
    if (maybeSendAutonomyNudge(tmuxLines)) return;
    // #7996: a login wall is blocked-on-human only while a human might turn
    // up. Unattended past the grace, it is an environment the CLI cannot work
    // in: hand the task back now (not at the 30-minute watchdog), keep the
    // pane as it is for whoever attaches, and stop advertising until they do.
    const paneText = tmuxLines.join('\n');
    if (paneShowsLoginRequiredError(paneText)) {
      loginWallTicks++;
      const wording = loginExpiredWording();
      if (!paneHasPresentHuman() && loginWallTicks >= LOGIN_WALL_GRACE_TICKS) {
        const line = loginWallLine(paneText);
        enterLoginHold(line);
        failCurrentTask(
          `${wording.cause}: ${wording.remedy} (${line}); ` +
            'not a fault of the task; this contributor is standing down until the pane shows a signed-in CLI',
          { skipReady: true, skipCLI: true, kind: 'environment', failureReason: 'auth_required' });
        return;
      }
      if (stagedClaudeAccessTokenOnly()) {
        console.warn(`Task ${currentTask.task_id} is blocked: ${wording.cause}; ${wording.remedy} (${loginWallTicks}/${LOGIN_WALL_GRACE_TICKS} ticks before standing down${paneHasPresentHuman() ? '; a human is attached' : ''})`);
      } else {
        console.warn(`Task ${currentTask.task_id} is blocked on an expired ${BACKEND} login (${loginWallTicks}/${LOGIN_WALL_GRACE_TICKS} ticks before standing down${paneHasPresentHuman() ? '; a human is attached' : ''})`);
      }
    } else {
      loginWallTicks = 0;
      console.warn(`Task ${currentTask.task_id} is blocked waiting for human input`);
    }
    send({
      type: 'task_progress',
      seq: nextSeq(),
      task_id: currentTask.task_id,
      task_gen: currentTask.task_gen,
      status: 'blocked_on_human',
      attention: true,
      summary: paneShowsLoginRequiredError(paneText)
        ? loginExpiredWording().summary
        : 'Agent is waiting for human input in the tmux pane',
      tmux_output: tmuxLines,
      ...progressModelFields(),
    });
  } else if (paneState === PANE_STATE_TRANSIENT_API_ERROR) {
    handleTransientAPIError(tmuxLines);
  } else if (paneState === PANE_STATE_UNKNOWN_API_ERROR) {
    // Instrumentation first (#5121): log the exact line the curated lists
    // could not name, so the lists can be grown from real occurrences. Then
    // the bounded transient path — retry up to the budget, honest environment
    // failure after it, blocked_on_human if someone is attached. Shared budget
    // and cooldown with the transient state: it is the same task either way.
    console.warn(`Unrecognised API error (hivecommons/hive#5121) — treating as transient: ` +
      `${paneUnknownAPIErrorLine(tmuxLines.join('\n')) || '(line scrolled away)'}`);
    handleTransientAPIError(tmuxLines);
  } else if (paneState === PANE_STATE_FATAL_API_ERROR) {
    // No retry: an authorization refusal or an exhausted quota cannot be cleared
    // by repeating the request (#4400, #4583). Hand the task back honestly so the
    // hub records it and can re-offer it once an operator fixes the cause —
    // rather than claiming a completion that shipped nothing.
    //
    // QUOTA IS THE SEPARABLE CASE (#6541). Both halves of this bucket refuse the
    // task, but only quota refuses every OTHER task too, and only quota comes
    // with an expiry. Handing the task back and immediately advertising `ready`
    // — which is what this branch did for both — walked straight into the next
    // refusal, once per assignment, for the whole reset window. So for quota:
    // skipReady, park the loop, and say so in the reason the hub records, since
    // "an API failure a retry cannot clear" gives an operator nothing to act on.
    const quota = paneQuotaExhaustion(tmuxLines.join('\n'));
    if (quota) {
      enterQuotaHold(quota);
      failCurrentTask(
        `provider quota exhausted for ${BACKEND} — not a fault of this host; ` +
          `the relay is standing down for ${formatQuotaHoldRemaining(quotaHoldUntil - Date.now())} ` +
          `${quota.requiresRecovery ? 'and will resume only after recovery' : 'and will ask for work again after that'} (${quota.line})`,
        { kind: 'environment', failureReason: 'quota_or_rate_limit', skipReady: true }
      );
    } else {
      failCurrentTask(
        'agent stopped on an API failure a retry cannot clear (authorization or quota)',
        { kind: 'environment' }
      );
    }
  } else {
    // Stall backstop: a pane frozen this long is not evidence of work, and
    // continuing to report "working" would renew the hub's lease forever.
    // Confirmed over PANE_STALL_CONFIRM_TICKS ticks rather than acted on
    // immediately — see the comment above PANE_STALL_CONFIRM_TICKS for why a
    // single instant cannot distinguish "stuck" from "about to finish".
    if (paneStallConfirmed(tmuxLines)) {
      // A pane frozen after the agent opened its PR in its fork is an agent
      // waiting at its prompt, not a dead one: tell it before giving up. The
      // typed follow-up changes the pane, which restarts the stall clock.
      if (maybeRequestUpstreamPRForForkPR(paneScanLines, tmuxLines, null)) return;
      // The CLI may still be mid-turn on the task we are about to give up on
      // (observed live: a slow `gh pr create` returned, with a real PR link,
      // seconds after the stall verdict). Relaunch it so the NEXT task starts
      // on a demonstrably fresh CLI, rather than risking its prompt landing on
      // top of whatever the abandoned turn still produces.
      //
      // quitLiveCLI() FIRST, and that ordering is load-bearing. Reaching this
      // line proves the CLI is alive: the `presence.isShell` guard earlier in
      // this function returns before the completion check whenever the pane has
      // fallen back to a shell, so a confirmed stall is by construction a pane
      // whose foreground program is still the agent CLI. relaunchCLI() on its
      // own only clears a wedged SHELL (recoverWedgedShell's single C-c); against
      // a live CLI that cancels the turn without exiting, and the launch command
      // is then typed into the CLI as a chat prompt — #2203 again, and worse here
      // because the "prompt" is a shell command an agent may simply run.
      //
      // Now done by failCurrentTask via stopAgentForTaskExit (#5353), which
      // adds the credential unlink ahead of the interrupt and captures the
      // stalled pane as evidence BEFORE the relaunch overwrites it — this path
      // previously reported the launch chrome as the failure's tmux_output.
      failCurrentTask(
        `no pane activity for ${Math.round(PANE_STALL_TIMEOUT_MS / 60000)}+ minutes, confirmed over ${PANE_STALL_CONFIRM_TICKS} checks — the agent CLI is not visibly working`,
        { kind: 'environment', failureReason: 'idle_timeout' }
      );
      return;
    }
    if (stallConfirmCount > 0) {
      console.warn(`Pane unchanged for ${Math.round(PANE_STALL_TIMEOUT_MS / 60000)}+ minutes — confirming before giving up on ${currentTask.task_id} (${stallConfirmCount}/${PANE_STALL_CONFIRM_TICKS})`);
    }
    send({ type: 'task_progress', seq: nextSeq(), task_id: currentTask.task_id, task_gen: currentTask.task_gen, status: 'working', tmux_output: tmuxLines, ...progressModelFields() });
  }
}

function declareStandby(hub) {
  if (!STANDBY_MODE) return;
  if (!hub || !hub.authenticated) return;
  if (!Array.isArray(hub.serverCapabilities) || !hub.serverCapabilities.includes('standby_v1')) {
    console.log(`Hub ${hub.url} does not advertise standby_v1 — standby disabled on this connection`);
    return;
  }
  sendTo(hub, {
    type: 'standby_declare',
    seq: nextSeq(),
    cli_backend: BACKEND,
    model: refreshDetectedModel(),
    reasoning_effort: effectiveReasoningEffort() || undefined,
    ...advisorFields(),
    standby: {
      lanes: STANDBY_LANES.length ? STANDBY_LANES : undefined,
      max_concurrent: STANDBY_MAX_CONCURRENT || undefined,
      daily_cap: STANDBY_DAILY_CAP || undefined,
    },
  });
}

function sendAuthResponse(hub) {
  // Always replies on the SAME hub that challenged us, regardless of
  // currentTask/activeHubIndex — send() would route elsewhere.
  sendTo(hub, {
    type: 'auth_response',
    seq: nextSeq(),
    registration_token: hub.regToken,
    cli_backend: BACKEND,
    // Pi/Cline derive this evidence from the canonical provider/model input. It
    // remains advisory and is never used by the hub to route work.
    provider: effectiveProvider() || undefined,
    // #4117: AGENT_MODEL if set, else the model detected from the CLI's
    // own session transcript, else '' (today's degrade for backends with
    // no known transcript format).
    model: refreshDetectedModel(),
    // #21723: `default` when no effort is set or recorded by the CLI.
    reasoning_effort: reportedReasoningEffort(),
    ...fusionTierFields(),
    // #22390: where that effort came from. Additive and optional; an
    // older hub ignores it, an older relay omits it (read as unknown).
    reasoning_effort_source: reportedEffortSource(),
    // Additive provenance for the selected model and any resolved upstream.
    ...modelSourceFields(),
    // #7760: the second model that reviews this contributor's work, when
    // its CLI runs one. Optional and additive; an older hub ignores it.
    ...advisorFields(),
    // #21253: omp prewalk's planner and executor, when prewalk is on.
    ...prewalkFields(),
    // #21934: explicit on/off for prewalk and the advisor, when known.
    ...roleStateFields(),
    role: AGENT_ROLE,
    // Multi-session-per-account: additive, optional. An older hub ignores
    // this unknown field and treats the relay as a single session.
    session: AGENT_SESSION || undefined,
    ...currentKnowledgeState(),
    // #2547 declare half + #2567: additive, optional self-report of runtime
    // posture and protocol version. An older hub ignores these unknown fields.
    protocol_version: RELAY_PROTOCOL_VERSION,
    capabilities: detectCapabilities(),
    team: optInTeamMetadata(),
  });
}

function handleMessage(data, hub) {
  // hub defaults to hubs[0] so existing single-hub callers (and the test
  // harness, which calls handleMessage(json) directly with no hub arg) keep
  // working unchanged — there is always at least one entry in hubs[].
  hub = hub || hubs[0];
  let msg;
  try { msg = JSON.parse(data); } catch (_) { return; }

  switch (msg.type) {
    case 'auth_challenge': {
      const modelInfo = refreshLiteLLMModelInfo();
      if (!modelInfo) {
        sendAuthResponse(hub);
        break;
      }
      const socket = hub.ws;
      const generation = hub.connectGeneration;
      return modelInfo.then(() => {
        if (hub.ws === socket && hub.connectGeneration === generation && !shuttingDown) {
          inConsoleHub(hub, () => sendAuthResponse(hub));
        }
      });
    }

    case 'task_parked': completePark(hub, msg.task_id); break;
    case 'task_park_refused': refusePark(msg.task_id, msg.reason); break;
    case 'task_unparked': completeUnpark(hub, msg.task_id); break;
    case 'task_unpark_refused': refuseUnpark(msg.task_id, msg.reason); break;
    case 'auth_ok':
      // The hive forgets parked slots when a connection ends, so a parked task
      // from an earlier connection cannot be resumed.
      dropParkedForHub(hub, 'the hive connection was renewed');
      // The hive names itself: its hostname is minted once at claim time and
      // never follows a rename, so the name the hub states wins over anything
      // parsed from the URL. A hub that sends none leaves it null.
      hub.hiveName = hiveNameSlug(msg.hive_name);
      console.log(`Authenticated with ${hub.url} as ${sanitizeHubText(msg.contributor_id)} (tier: ${sanitizeHubText(msg.trust_tier)})${hub.hiveName ? ` [hive: ${hub.hiveName}]` : ''}`);
      recordHubSeen(hub);
      // #2567: the hub advertises its protocol version + capability set here. We
      // log them (forward-compatible: unknown/absent fields are simply skipped)
      // so a newer relay can adapt to what the deployed server supports instead
      // of probing. No behaviour is gated on them today.
      if (msg.protocol_version || (msg.server_capabilities && msg.server_capabilities.length)) {
        console.log(`Hub protocol ${sanitizeHubText(msg.protocol_version) || 'unversioned'}; capabilities: ${sanitizeHubText((msg.server_capabilities || []).join(', ')) || 'none'}`);
      }
      // #7932: the one server bound the relay cannot discover by behaving well
      // — exceeding it is answered with a connection close, not a reply. Take
      // the hub at its word when it states the limit, so a hub that raises its
      // ceiling raises the relay's with it and the two halves cannot drift.
      // A hub that says nothing keeps the 64 KiB default that has always held.
      hub.maxFrameBytes = Number.isFinite(msg.max_message_bytes) && msg.max_message_bytes > 0
        ? Math.max(msg.max_message_bytes - WS_FRAME_HEADROOM_BYTES, MIN_WS_FRAME_BYTES)
        : WS_FRAME_BYTES;
      // #2547 (peer-compatibility): both sides have STATED a version since #2567,
      // but neither COMPARED them, so "an old relay against a new hub" was still
      // only detectable by watching it misbehave. Say it once, plainly, on the
      // contributor's own terminal — this is the half of the detection the hub
      // log cannot deliver, because the person running the relay is usually not
      // the person reading the hub.
      //
      // Advisory in BOTH directions: we never refuse to connect, never stop
      // asking for work, and never change what we send. A relay that downgraded
      // itself on a version mismatch would strand its own contributor for a
      // difference that is, by the additive-versioning rule, usually harmless.
      warnOnProtocolDrift(hub, msg.protocol_version);
      // Relay version floor warning (clanker relay version reporting):
      // If the hub has a minimum relay version floor and this relay is below it,
      // the hub sends a plain-language warning naming the floor and the relay's
      // version. We surface it to the contributor so they know to update.
      if (msg.relay_version_floor_warning) {
        console.warn(`RELAY VERSION FLOOR: ${msg.relay_version_floor_warning}`);
      }
      printHubAnnouncementOnce(hub, msg.announcement);
      printHelpLinksOnce(hub, msg.help_links);
      printOperatorMessageOnce(hub, msg.operator_message);
      hub.authenticated = true;
      hub.authFailed = false;
      hub.refusedRetryMs = 0;
      hub.refusedReason = '';
      hub.connectionId = msg.connection_id || '';
      hub.serverCapabilities = Array.isArray(msg.server_capabilities) ? msg.server_capabilities.slice() : [];
      // hivecommons/hive#24535: the hive's maximum hold for a paused task.
      hub.taskPauseMaxHoldS = Number.isSafeInteger(msg.task_pause_max_hold_s) ? msg.task_pause_max_hold_s : 0;
      // #22607: report this hive's console diagnostics sharing state and
      // replay what was buffered while disconnected, if the hub takes it.
      consoleOnAuthenticated(hub);
      // A fresh connection starts out not held on the hub; restate a live hold
      // before anything else so contributor-first cover is right from the start.
      hub.quotaHoldSent = false;
      reportQuotaHold(hub);
      hub.loginHoldSent = false;
      reportLoginHold(hub);
      // Same for busy_elsewhere: a new connection starts out not busy on the
      // hub, so restate another hive's running task to it.
      hub.busyElsewhereSent = false;
      reportBusyElsewhere(hub);
      declareStandby(hub);
      hub.scopeSent = false;
      negotiateRepoScope(hub);
      if (!currentTask && !hubHasSelectedWork(hubs[activeHubIndex])) chooseHubForNextTask('auth_scope');
      refreshHubStatus(hub);
      // #7924: the permission set the hub mints task credentials with, per
      // trust tier. Read by markIssueBlocked to decide whether a label call
      // can succeed at all. An older hub sends none → no label attempts.
      hub.permissions = Array.isArray(msg.permissions) ? msg.permissions.slice() : [];
      hub.contributeNeedsDecisionLabel = typeof msg.contribute_needs_decision_label === 'string' ? msg.contribute_needs_decision_label.trim() : DEFAULT_NEEDS_DECISION_LABEL;
      hub.managedRepos = Array.isArray(msg.managed_repos) ? msg.managed_repos.filter(r => typeof r === 'string' && /^[\w.-]+\/[\w.-]+$/.test(r)) : [];
      hub.reconnectDelay = BASE_RECONNECT_DELAY_MS;
      // #7732: a fresh session. Whatever this hub was asked before it
      // re-authenticated is not a question it is still going to answer.
      hub.readyOutstanding = false;
      // Scoped to the hub this task would have been re-asserted TO, so a
      // second, non-active hub authenticating mid-review stays as silent as it
      // was before — it was never going to resume anything either way.
      if (currentTask && currentTask.kind === 'clanker-review' && hub === currentTaskHub()) {
        // Review offers are tracked by login and task ID, without task leases.
        // The running review sends its own result instead of resuming a lease.
        console.log('Reconnected during a ClankeR review; waiting for its result');
      } else if (currentTask && isLocalOnlyTask(currentTask) && hub === currentTaskHub()) {
        // #5715: nothing to resume. The hub never leased this task, so a resume
        // can only be answered with a revoke — and the old message named
        // `${repo}#0`, an issue number that does not exist, which is the tell
        // that the frame was about a task the hub had no record of.
        //
        // Deliberately NOT calling startProgressReporting(): the local tick loop
        // is not torn down by a socket close (the close handler clears the
        // heartbeat, not progressInterval), so the review has been running
        // throughout the flap. Re-arming here would reset the stall clock and
        // the max-duration lease, silently extending a review that may be
        // wedged — a flap must not buy the agent more time.
        console.log(`Reconnected during the local ${currentTask.kind} cycle (${currentTask.task_id}) — not resuming: the hub never leased it, so it continues locally`);
      } else if (currentTask && hub === currentTaskHub()) {
        console.log(`Reconnected while working on ${currentTask.repo}#${currentTask.number} — resuming`);
        sendTo(hub, { type: 'task_accepted', seq: nextSeq(), task_id: currentTask.task_id });
        sendTo(hub, { type: 'task_progress', seq: nextSeq(), task_id: currentTask.task_id, task_gen: currentTask.task_gen, kind: currentTask.kind, repo: currentTask.repo, number: currentTask.number, title: currentTask.title, status: 'working' });
        if (pausedTaskIsCurrent()) {
          // hivecommons/hive#24535: still frozen. Re-state the pause so the
          // hub keeps the first pause's hold, and leave the clocks stopped.
          sendTaskPaused(hub);
          writeRelayStatus();
        } else {
          startProgressReporting();
        }
      } else if (STANDBY_MODE) {
        console.log('Authenticated in standby mode — staying connected without requesting ordinary work');
      } else if (!currentTask && hub === hubs[activeHubIndex]) {
        // Only the hub currently in the poll rotation asks for work. A hub
        // that authenticates while it's not its turn just sits connected
        // (heartbeating) until task_unavailable rotates the active slot to it.
        if (quotaHoldActive()) {
          // sendTo() would swallow the ready anyway; say why, or a reconnect
          // during a hold looks like the relay silently losing interest (#6541).
          console.log(`Authenticated, but the provider quota is exhausted — withholding ready for ` +
            `${formatQuotaHoldRemaining(quotaHoldUntil - Date.now())} (${quotaHoldReason})`);
        } else if (loginHoldActive()) {
          console.log(aiLoginHoldActive()
            ? `Authenticated, but the ${BACKEND} CLI login has expired; withholding ready until someone runs /login in the pane (${loginHoldReason})`
            : `Authenticated, but the GitHub login has expired; withholding ready until it is renewed (${githubLoginExpiredReason})`);
        } else if (CONTRIBUTOR_MODE === MODE_HEADLESS || cliReady) {
          requestWork(hub, 'auth_ok');
        } else if (cliReadyFailed) {
          console.log(`Authenticated, but CLI readiness previously failed — withholding ready until the CLI recovers${cliNotReadySuffix()}`);
        } else {
          console.log(`Authenticated, but CLI is not ready yet — withholding ready until the CLI reaches its prompt${cliNotReadySuffix()}`);
        }
      }
      if (!currentTask && !hubHasSelectedWork(hub)) maybeAskActiveHubForWork();
      break;

    case 'repo_scope_ack':
      if (!hub.authenticated || !hub.scopePending || msg.scope_version !== hub.scopeVersion) break;
      if (msg.accepted !== true) {
        console.log(`Hive ${hub.sourceURL} rejected repository selection — withholding work`);
        hub.scopeUnsupported = true;
        writeRelayStatus();
        recordHubSeen(hub);
        if (!currentTask && hub === hubs[activeHubIndex]) chooseHubForNextTask('scope_rejected');
        maybeAskActiveHubForWork();
        break;
      }
      hub.scopeUnsupported = false;
      hub.scopeAckVersion = msg.scope_version;
      hub.scopePending = false;
      writeRelayStatus();
      recordHubSeen(hub);
      if (!currentTask && !hubHasSelectedWork(hubs[activeHubIndex])) chooseHubForNextTask('scope_ack');
      maybeAskActiveHubForWork();
      break;

    case 'console_diag_ack':
      // #22607: the hub stored (or deduplicated) a console diagnostics batch.
      if (consoleTransport) consoleTransport.onAck(hubs.indexOf(hub), msg);
      break;

    case 'auth_failed':
      if (currentTask && currentTask.kind === 'clanker-review' && currentTaskHub() === hub && evalChild && !evalChild.killed) {
        evalChild.kill('SIGKILL');
      }
      console.error(`Authentication with ${hub.url} failed: ${sanitizeHubText(msg.reason)}`);
      for (const line of modelRejectionLines(msg)) console.error(line);
      // A bad token for ONE hub must not take down a working connection to
      // another — only abort the whole process when every configured hub has
      // failed auth (or there is only one, matching the prior behaviour).
      hub.authFailed = true;
      // #24183, #24233: a model, effort, token or revoked-account refusal
      // lasts until the hive's list, this relay's settings or the account
      // changes, so an immediate retry (or an exit a supervisor turns into
      // one) only repeats it. Keep running and retry this hub on a growing
      // delay instead.
      const refusalKind = permanentRefusalKind(msg);
      if (refusalKind) {
        hub.refusedRetryMs = hub.refusedRetryMs
          ? Math.min(hub.refusedRetryMs * 2, REFUSED_RETRY_MAX_MS)
          : REFUSED_RETRY_BASE_MS;
        hub.refusedReason = sanitizeHubText(msg.reason);
        console.error(`Not exiting: ${hub.url} refused this relay's ${REFUSAL_SUBJECT[refusalKind]}, ` +
          `and retrying straight away would be refused again. Retrying in ${formatQuotaHoldRemaining(hub.refusedRetryMs)}; ` +
          refusalRemediation(refusalKind));
      }
      writeRelayStatus();
      if (hubs.every(h => h.authFailed)) {
        if (!hubs.some(h => h.refusedRetryMs > 0)) exitProcess(1);
      } else {
        console.error(`Continuing with the remaining ${hubs.filter(h => !h.authFailed).length} hub(s).`);
        if (!currentTask && hub === hubs[activeHubIndex]) {
          const next = advanceActiveHub(hub);
          if (next && next.authenticated) {
            requestWork(next, 'auth_failed_advance');
          }
        }
      }
      break;

    case 'standby_ack': {
      const accepted = (msg.standby && Array.isArray(msg.standby.accepted)) ? msg.standby.accepted.length : 0;
      const rejected = (msg.standby && Array.isArray(msg.standby.rejected)) ? msg.standby.rejected.length : 0;
      console.log(`Standby acknowledged by ${hub.url}: ${accepted} accepted, ${rejected} rejected`);
      hub.standbyAcked = accepted > 0;
      break;
    }

    case 'standby_state':
      if (msg.standby && Array.isArray(msg.standby.lanes)) {
        const summary = msg.standby.lanes.map(l => `${l.lane || 'lane'}:${l.paused ? 'paused' : 'running'}:${l.qualified ? 'qualified' : 'not-qualified'}`).join(', ');
        console.log(`Standby state from ${hub.url}: ${summary}`);
      }
      break;

    case 'clanker_review_assign': {
      hub.noWorkStreak = 0;
      hub.noWorkReason = null;
      hub.noWorkState = null;
      allEmptyAnnounced = null;
      hub.noWorkCountsSaid = false;
      setQueueState(null);
      hub.readyOutstanding = false;
      if (refuseOutOfScopeAssignment(hub, msg)) break;
      let reason;
      let quotaDecision = null;
      // The same per-hub controls task_assign honours: a hive the contributor
      // disabled, one whose intake the operator stopped (hivectl relay
      // intake), or one that is not the active polling slot gets no review,
      // so it cannot make this relay clone a repository and spend the model
      // credential on it (hivecommons/hive#25133).
      if (hub.disabled) reason = 'review_hub_disabled';
      else if (hubIntakeStopped(hub)) reason = 'review_intake_stopped';
      else if (shuttingDown) reason = 'review_relay_shutting_down';
      else if (hub !== hubs[activeHubIndex]) reason = 'review_hub_not_active';
      else if (batch.enabled()) reason = 'review_batch_bounded';
      else if (currentTask || activeFixWorkerFor(msg)) reason = 'review_while_task_active';
      else if (quotaHoldActive() || loginHoldActive()) reason = 'review_local_hold';
      else {
        quotaDecision = evaluateContributorQuota(msg, undefined, { hub });
        if (!quotaDecision.admit) reason = 'review_local_hold';
      }
      if (reason) {
        console.log(`Declining ClankeR review ${msg.task_id} for ${msg.repo}#${msg.number}: ${reason}`);
        sendTo(hub, { type: 'task_declined', seq: nextSeq(), task_id: msg.task_id, task_gen: msg.task_gen, reason });
        break;
      }
      invalidateAllReadyRetries('task assigned');
      // The same admission bookkeeping task_assign does: a continue-once
      // override authorized this one admission, and the pool reservation keeps
      // a peer relay from double-booking the shared reserve.
      if (quotaDecision.override === 'continue_once') consumeQuotaOverrideOnce();
      reserveQuotaPool();
      currentTask = msg;
      Object.defineProperty(currentTask, '_hub', { value: hub, enumerable: false, writable: true, configurable: true });
      currentTaskStartedAt = new Date().toISOString();
      taskAssignedAt = Date.now();
      writeRelayStatus();
      activeHubIndex = hubs.indexOf(hub);
      sendTo(hub, { type: 'task_accepted', seq: nextSeq(), task_id: msg.task_id, task_gen: msg.task_gen });
      runClankerReviewTask(msg, hub);
      break;
    }

    case 'eval_assign': {
      // #22316/#22339: eval work arrives as its own eval_assign frame, never
      // a task_assign: no credential, lease or claim travels with it, and the
      // relay never opens a PR for it. Opt-in, daily capped, and never
      // started while a real task is queued or running. Declined (not
      // failed): an eval the relay will not run is capacity, not a fault of
      // the work item, and it keeps the quota and login holds the production
      // path applies - eval spends the contributor's tokens too.
      hub.noWorkStreak = 0;
      hub.noWorkReason = null;
      hub.noWorkState = null;
      allEmptyAnnounced = null;
      hub.noWorkCountsSaid = false;
      setQueueState(null);
      // An eval_assign answers the `ready` it was sent for, whatever this
      // relay does with it below.
      hub.readyOutstanding = false;
      if (refuseOutOfScopeAssignment(hub, msg)) break;
      // hivecommons/hive#22785: a bounded batch (HIVE_MAX_NEW_TASKS or
      // HIVE_FIX_ONLY) bounds the quota a run spends, so it runs no evals at
      // all, before or after the cap.
      if (batch.enabled()) {
        console.log(`Declining eval task ${taskKey(msg)} - bounded batch run (${BATCH_CONFIG.fixOnlyAtStart ? 'HIVE_FIX_ONLY' : 'HIVE_MAX_NEW_TASKS'}) takes no eval work`);
        sendTo(hub, { type: 'task_declined', seq: nextSeq(), task_id: msg.task_id, task_gen: msg.task_gen, reason: 'eval_batch_bounded' });
        break;
      }
      if (!EVAL_OPT_IN) {
        console.log(`Declining eval task ${taskKey(msg)} - HIVE_EVAL_OPT_IN is not set`);
        sendTo(hub, { type: 'task_declined', seq: nextSeq(), task_id: msg.task_id, task_gen: msg.task_gen, reason: 'eval_not_opted_in' });
        break;
      }
      if (currentTask || activeFixWorkerFor(msg)) {
        console.log(`Declining eval task ${taskKey(msg)} - a real task is active; eval never preempts work`);
        sendTo(hub, { type: 'task_declined', seq: nextSeq(), task_id: msg.task_id, task_gen: msg.task_gen, reason: 'eval_while_task_active' });
        break;
      }
      if (evalBudgetLeft() <= 0) {
        console.log(`Declining eval task ${taskKey(msg)} - daily eval cap of ${EVAL_MAX_PER_DAY} reached`);
        sendTo(hub, { type: 'task_declined', seq: nextSeq(), task_id: msg.task_id, task_gen: msg.task_gen, reason: 'eval_daily_cap' });
        break;
      }
      if (quotaHoldActive() || loginHoldActive() || !evaluateContributorQuota(msg, undefined, { hub }).admit) {
        console.log(`Declining eval task ${taskKey(msg)} - local capacity guard (quota or login hold)`);
        sendTo(hub, { type: 'task_declined', seq: nextSeq(), task_id: msg.task_id, task_gen: msg.task_gen, reason: 'eval_local_hold' });
        break;
      }
      evalNoteRun();
      invalidateAllReadyRetries('task assigned');
      currentTask = msg;
      Object.defineProperty(currentTask, '_hub', { value: hub, enumerable: false, writable: true, configurable: true });
      currentTaskStartedAt = new Date().toISOString();
      taskAssignedAt = Date.now();
      writeRelayStatus();
      activeHubIndex = hubs.indexOf(hub);
      sendTo(hub, { type: 'task_accepted', seq: nextSeq(), task_id: msg.task_id, task_gen: msg.task_gen });
      // Sandbox layers + the one-shot agent run + the eval_result report
      // all live in runEvalTask. No token is injected for an eval task and
      // no PR can be reported for it.
      runEvalTask(msg, hub);
      break;
    }

    case 'task_assign':
      hub.noWorkStreak = 0;
      hub.noWorkReason = null;
      if (hub.noWorkState) {
        console.log(`Work available on ${hiveShortName(hub)}, claiming ${msg.repo || 'a task'}${msg.number ? `#${msg.number}` : ''}.`);
      }
      hub.noWorkState = null;
      allEmptyAnnounced = null;
      hub.noWorkCountsSaid = false;
      setQueueState(null);
      // #7732: an assignment answers the `ready` it was sent for, whatever
      // this relay does with it below.
      hub.readyOutstanding = false;
      // Runs before interrupts, credentials, authorized-repo recording and
      // quota/continue-once accounting, using THIS hub's latest saved scope.
      if (refuseOutOfScopeAssignment(hub, msg)) break;
      if ((msg.forge && msg.forge !== 'github' && msg.forge !== 'forgejo') ||
          (msg.forge === 'forgejo' && (!forgejoBase(msg) || !/^[1-9]\d*$/.test(String(msg.number || '')))) ||
          (currentTask && msg.kind === FIX_PR_KIND && (msg.forge === 'forgejo' || currentTask.forge === 'forgejo'))) {
        sendTo(hub, { type: 'task_failed', seq: nextSeq(), task_id: msg.task_id, task_gen: msg.task_gen, reason: 'Invalid or unsupported Forgejo assignment', failure_kind: 'environment' });
        break;
      }
      if (hub.disabled) {
        sendTo(hub, { type: 'task_failed', seq: nextSeq(), task_id: msg.task_id, task_gen: msg.task_gen, reason: 'Hive disabled by contributor', failure_kind: 'environment' });
        break;
      }
      // #24846 H9: a hive the operator stopped intake from gets nothing, not even
      // rework, whatever it pushes.
      if (hubIntakeStopped(hub)) {
        console.log(`Declining ${taskKey(msg)} from ${hiveShortName(hub)} - no new tasks (hivectl relay intake)`);
        sendTo(hub, { type: 'task_failed', seq: nextSeq(), task_id: msg.task_id, task_gen: msg.task_gen, reason: 'contributor relay is taking no new tasks from this hive', failure_kind: 'environment' });
        break;
      }
      // hivecommons/hive#22785: rework on a PR is a PR the batch waits on,
      // whether it runs as the primary task, beside it, or deferred.
      if (msg.kind === FIX_PR_KIND) trackBatchFixPRs(msg);
      // An assignment that answers the `ready` a just-finished task sent, and
      // lands while the relay waits for that task's frame to leave: hand it
      // straight back rather than start work the exit would abandon.
      if (shuttingDown) {
        console.log(`Declining ${taskKey(msg)} from ${hub.url} — the relay is shutting down`);
        sendTo(hub, { type: 'task_failed', seq: nextSeq(), task_id: msg.task_id, reason: 'contributor relay is shutting down', failure_kind: 'environment' });
        break;
      }
      // A standby assignment is pushed by the hub that acknowledged this relay's
      // standby; the relay is not polling, so that hub is never the active slot.
      const standbyPush = !!msg.standby_lane && hub.standbyAcked === true;
      // A fix-pr task is rework on this contributor's own PR, and it is
      // pushed by the hive that owns the PR whichever hive the relay was
      // polling. Refusing it from a non-active hub threw away a fix the relay
      // had already accepted and deferred (projectbluefin/utah-packages#972,
      // 2026-11-09: "Hub is not the active polling slot" the moment the
      // headless primary ended). It is taken from any subscribed hub; the
      // ordinary path below makes that hub the active slot and tells every
      // other hive the relay is busy elsewhere.
      const fixPush = msg.kind === FIX_PR_KIND;
      if (!currentTask && !standbyPush && !fixPush && hub !== hubs[activeHubIndex]) {
        console.log(`Rejecting task ${taskDisplay(msg)} from ${hub.url} — hub is not the active polling slot`);
        sendTo(hub, { type: 'task_failed', seq: nextSeq(), task_id: msg.task_id, task_gen: msg.task_gen, reason: 'Hub is not the active polling slot' });
        break;
      }
      // hivecommons/hive#12436: a fix-pr interrupt arriving mid-task runs
      // BESIDE the primary (spawn) or preempts it; it is never "Already has
      // active task". With no task running it takes the ordinary path below,
      // unless a fix for the same PR is still running (hivecommons/hive#22146)
      // or a surviving fix already holds its task ID (a replay, or an ID a
      // restarted hub reused for another PR: hivecommons/hive#22175).
      if (msg.kind === FIX_PR_KIND && (currentTask || activeFixWorkerFor(msg) || fixPRHeldTask(msg.task_id))) {
        handleFixPRInterrupt(msg, hub);
        break;
      }
      if (msg.kind === FIX_PR_KIND && fixPRRunningWhere(msg.task_id)) {
        console.log(`Ignoring duplicate fix-pr ${sanitizeHubText(msg.task_id)} — already running it ${fixPRRunningWhere(msg.task_id)}`);
        break;
      }
      if (currentTask) {
        console.log(`Rejecting task ${taskDisplay(msg)} from ${hub.url} — already working on ${taskDisplay(currentTask)}`);
        sendTo(hub, { type: 'task_failed', seq: nextSeq(), task_id: msg.task_id, task_gen: msg.task_gen, reason: 'Already has active task' });
        break;
      }
      // A task we already gave up on permanently must not restart the loop if
      // the hub reassigns it anyway (issue #2203, bug 3). Reject it up front
      // and stay available for other work.
      if (isGivenUp(taskKey(msg))) {
        console.log(`Rejecting ${taskKey(msg)} — previously given up on after ${MAX_TASK_CLI_RESTARTS} CLI crashes`);
        sendTo(hub, { type: 'task_failed', seq: nextSeq(), task_id: msg.task_id, task_gen: msg.task_gen, reason: `previously given up on after ${MAX_TASK_CLI_RESTARTS} CLI crashes`, permanent: true, failure_kind: 'environment', failure_reason: 'cli_exit_before_first_turn' });
        requestWork(hub, 'given_up_reject');
        break;
      }
      // hivecommons/hive#22785: fix-only declines new work the hub pushes anyway
      // (a `ready` already in flight when the cap was reached, a standby push);
      // fix-pr rework on this contributor's PRs is still taken.
      if (batch.fixOnly() && msg.kind !== FIX_PR_KIND) {
        console.log(`Declining ${taskKey(msg)} — fix-only mode: ${batchFixOnlyReason()}`);
        sendTo(hub, {
          type: 'task_failed',
          seq: nextSeq(),
          task_id: msg.task_id,
          task_gen: msg.task_gen,
          reason: `contributor relay is in fix-only mode (${batchFixOnlyReason()}) and accepts fix-pr rework only`,
          failure_kind: 'environment',
        });
        break;
      }
      // #6541: quota-blocked. Withholding `ready` stops us ASKING, but a hub can
      // still push an assignment — a queued offer, a hub that never saw the last
      // `ready` consumed, an operator forcing one. Accepting it would spend a
      // provider round-trip to be refused again and mark a hive issue failed for
      // a reason that has nothing to do with it. Decline immediately so the hub
      // can offer it to a contributor who can actually run it, and stay silent
      // afterwards rather than re-advertising.
      if (quotaHoldActive()) {
        const remaining = formatQuotaHoldRemaining(quotaHoldUntil - Date.now());
        console.log(`Declining ${taskKey(msg)} — provider quota exhausted, standing down for ${remaining}`);
        sendTo(hub, {
          type: 'task_failed',
          seq: nextSeq(),
          task_id: msg.task_id,
          task_gen: msg.task_gen,
          reason: `provider quota exhausted for ${BACKEND} — not a fault of this host; declining work for ${remaining} (${quotaHoldReason})`,
          failure_kind: 'environment',
          failure_reason: 'quota_or_rate_limit',
        });
        break;
      }
      // #7996: an expired CLI login refuses every prompt. Decline so the hub
      // offers the issue to a contributor who can run it, instead of holding
      // the lease for a 30-minute watchdog to release.
      if (loginHoldActive()) {
        const aiExpired = aiLoginHoldActive();
        console.log(aiExpired
          ? `Declining ${taskKey(msg)}: the ${BACKEND} CLI login has expired; waiting for /login in the pane`
          : `Declining ${taskKey(msg)}: the GitHub login has expired; waiting for it to be renewed`);
        sendTo(hub, {
          type: 'task_failed',
          seq: nextSeq(),
          task_id: msg.task_id,
          task_gen: msg.task_gen,
          reason: aiExpired
            ? `${BACKEND} CLI login expired on this contributor; declining work until someone runs /login in the pane (${loginHoldReason})`
            : `GitHub login expired on this contributor; declining work until it is renewed (${githubLoginExpiredReason})`,
          failure_kind: 'environment',
          failure_reason: 'auth_required',
        });
        break;
      }
      loginWallTicks = 0;
      const quotaDecision = evaluateContributorQuota(msg, undefined, { hub });
      if (!quotaDecision.admit) {
        logContributorQuotaDecision(msg, quotaDecision);
        if (hubSupportsQuotaPreflight(hub)) {
          sendTo(hub, {
            type: 'task_declined',
            seq: nextSeq(),
            task_id: msg.task_id,
            task_gen: msg.task_gen,
            reason: 'local_capacity_guard',
            message: `contributor quota guard held ${BACKEND}: ${quotaDecision.reason}`,
          });
        } else {
          console.warn(`Hub ${hub.url} does not advertise quota_preflight_v1; closing instead of reporting a quota hold as task_failed.`);
          try { if (hub.ws && typeof hub.ws.close === 'function') hub.ws.close(); } catch (_) {}
        }
        break;
      }
      invalidateAllReadyRetries('task assigned');
      // Every assignment drops the previous task's Forgejo credential, so a
      // later GitHub task's agent cannot read a still-valid Forgejo token,
      // and a Forgejo assignment drops the previous GitHub token for the
      // same reason (a GitHub assignment rewrites it on accept).
      try { fs.unlinkSync(FORGEJO_TOKEN_CACHE); } catch (_) {}
      if (msg.forge === 'forgejo') {
        try { fs.unlinkSync(GH_TOKEN_CACHE); } catch (_) {}
      }
      currentTask = msg;
      if (CONTRIBUTOR_MODE !== MODE_HEADLESS && !writeTaskFooter(msg)) {
        failCurrentTask('Cannot update contributor footer setting', { kind: 'environment', failureReason: 'container_or_toolchain' });
        break;
      }
      currentTaskStartedAt = new Date().toISOString();
      // #6908: assignment is where a hub grants authority over a repo, so this
      // is where the review cycle's scope is earned. Recorded before anything
      // below can fail, and never cleared, so a PR opened during this task
      // stays reviewable for the rest of the session.
      if (msg.forge !== 'forgejo') recordAuthorizedRepo(msg.repo);
      // A continue-once override authorized exactly this one admission; consume
      // it now so it can never become a standing authorization to keep spending
      // (kubestellar/hive#6953). And claim this relay's share of the shared pool
      // so a peer relay on the same account holds instead of double-booking the
      // same reserve.
      if (quotaDecision.override === 'continue_once') consumeQuotaOverrideOnce();
      reserveQuotaPool();
      // Non-enumerable: currentTask IS msg, and msg gets JSON.stringify'd
      // wholesale to TASK_FILE a few lines down. hub carries live
      // setInterval/setTimeout handles (heartbeatInterval, reconnectTimer),
      // which are circular — a plain assignment here crashed every task
      // (TypeError: Converting circular structure to JSON), which crashed the
      // process, on the very first task after adding multi-hub support.
      Object.defineProperty(currentTask, '_hub', { value: hub, enumerable: false, writable: true, configurable: true });
      noteTaskAttemptStart(hub, msg);
      writeRelayStatus();
      activeHubIndex = hubs.indexOf(hub);
      console.log(`Task assigned: ${sanitizeHubText(msg.kind)} ${sanitizeHubText(taskDisplay(msg))} — ${sanitizeHubText(msg.title)} (from ${hub.url})`);
      if (msg.kind === FIX_PR_KIND) console.log(`fix-pr ${fixPRLabel(msg)}: running as the primary task (no task was running)`);
      noteBatchAssignment(msg);
      if (msg.github_token) {
        if (msg.forge === 'forgejo') {
          if (!injectForgejoToken(msg.github_token)) {
            failCurrentTask('Cannot store Forgejo task credential', { kind: 'environment', failureReason: 'missing_credentials' });
            break;
          }
        } else {
          injectGhToken(msg.github_token);
        }
        tokenExpiresAt = msg.token_expires_at ? new Date(msg.token_expires_at).getTime() : null;
        // Fresh task, fresh credential: no inherited refresh failure (#5447).
        tokenRefreshFailedAt = null;
        lastTokenExpiryWarnAt = 0;
      }
      installTaskMCPConfig(msg.mcp);
      // TASK_FILE is observability/debug state with no reader that needs the
      // credential; the live token's one legitimate on-disk home is the 0600
      // GH_TOKEN_CACHE written by injectGhToken above. Strip it and keep the
      // file owner-only (chmod covers overwriting a pre-existing 0644 file)
      // so a task-scoped GitHub token never sits world-readable under /tmp
      // (kubestellar/hive#5065).
      const { github_token: _omittedToken, mcp: _omittedMCP, ...taskFileRecord } = msg;
      // A failed write must never throw out of handleMessage
      // (hivecommons/hive#7777): this runs before task_accepted is sent, so an
      // unwritable path — a full /tmp, a stale file owned by another uid on a
      // shared host, a bad HIVE_TASK_FILE — crashed the relay on every
      // assignment: a crash loop, not a degraded mode, with currentTask already
      // set and the token already written but no task_accepted ever sent. The
      // file is observability state no task depends on, so log loudly and carry
      // on, exactly as injectGhToken above does for the token cache.
      try {
        fs.writeFileSync(TASK_FILE, JSON.stringify(taskFileRecord, null, 2), { mode: 0o600 });
        try { fs.chmodSync(TASK_FILE, 0o600); } catch (_) { /* content is already token-free */ }
      } catch (e) {
        console.error(`Failed to write task file ${TASK_FILE}: ${e.message} — continuing without it`);
      }
      send({ type: 'task_accepted', seq: nextSeq(), task_id: msg.task_id, task_gen: msg.task_gen });
      // #23930: the fork's base branch is synced with upstream first; a sync
      // GitHub refuses for the workflow scope ends the task here.
      // #7925: the repository's declared tools go in before the prompt does.
      // The task stays current while this runs; a revoke that lands meanwhile
      // clears currentTask and the dispatch below is dropped.
      prepareForkForTask(msg, () => installRepoToolchain(msg, () => {
        if (!currentTask || currentTask.task_id !== msg.task_id || currentTask.task_gen !== msg.task_gen) {
          console.log(`Task ${msg.task_id} is no longer current after the toolchain step; not dispatching it`);
          return;
        }
        if (CONTRIBUTOR_MODE === MODE_HEADLESS) {
          // Non-interactive path (kubestellar/hive#2538): drive a one-shot CLI
          // invocation and report completion/failure from its exit status — no
          // tmux, no pane scraping, no watchdog waiting on an invisible prompt.
          runHeadlessTask(msg);
        } else {
          let taskPrompt = resolveTaskPrompt(msg);
          if (msg.kind === FIX_PR_KIND) taskPrompt = `${taskPrompt}\n\n${FIX_PR_PRIMARY_VERDICT_REQUIREMENT}`;
          // tmuxSendKeys() itself queues when the CLI is not confirmed ready, so
          // there is a single gate rather than two that can disagree.
          tmuxSendKeys(taskPrompt);
          startProgressReporting();
        }
      }));
      break;

    case 'fix_push_credential':
      receiveFixPushCredential(hub, msg);
      break;

    case 'token_refresh':
      if (!currentTask || currentTaskHub() !== hub) {
        console.log(`Ignoring token_refresh from ${hub.url} — it does not own the active task`);
        break;
      }
      if (msg.github_token) {
        if (currentTask.forge === 'forgejo') {
          if (!injectForgejoToken(msg.github_token)) {
            failCurrentTask('Cannot store Forgejo task credential', { kind: 'environment', failureReason: 'missing_credentials' });
            break;
          }
        } else {
          injectGhToken(msg.github_token);
        }
        tokenExpiresAt = msg.token_expires_at ? new Date(msg.token_expires_at).getTime() : null;
        // A delivered credential resolves any earlier renewal failure, and
        // re-arms the expiry warning for the new token's own window (#5447).
        tokenRefreshFailedAt = null;
        lastTokenExpiryWarnAt = 0;
        console.log('Task credential refreshed');
        noteAuditTokenEvent(auditFactsForTask(currentTask), 'token_renewed');
      }
      break;

    // token_refresh_failed (kubestellar/hive#5447): the hub could not re-mint
    // this task's credential. The token we hold is still the OLD one and stays
    // installed — the hub retries on its next heartbeat — so there is nothing to
    // drop and nothing to fail here. Recording it is the entire point: without
    // it, the first evidence of a stale credential is a push failing about an
    // hour into a long task, surfaced to the agent as a generic auth error
    // (#5343's misleading-symptom class).
    case 'token_refresh_failed': {
      if (!currentTask || currentTaskHub() !== hub) {
        console.log(`Ignoring token_refresh_failed from ${hub.url} — it does not own the active task`);
        break;
      }
      tokenRefreshFailedAt = Date.now();
      const status = tokenLifetimeStatus();
      const remaining = status.known
        ? (status.expired
          ? `the current token expired ${formatDuration(status.remainingMs)} ago`
          : `the current token expires in ${formatDuration(status.remainingMs)}`)
        : 'the current token has no known expiry';
      console.error(`GitHub token refresh FAILED for ${taskKey(currentTask)}: ${msg.reason || 'no reason given'} — ${remaining}. Pushes may fail with a generic auth error until the hub renews it.`);
      break;
    }

    case 'task_revoke': {
      const assignment = fixPushAssignment(msg.task_id);
      if (lentFixPR(assignment?.task)) {
        if (assignment.hub !== hub || (msg.task_gen && msg.task_gen !== assignment.task.task_gen)) break;
        dropFixPush(msg.task_id);
        if (assignment.task === preemptingFix) {
          tmuxSendKeys('The hive revoked the lent rework task. Stop working on it; do not push.');
          settlePreemptingFix(false, 'revoked', true);
          break;
        }
        const parallel = parallelFixes.get(msg.task_id);
        if (parallel) {
          thawParallelFix(parallel);
          parallel.released = true;
          parallel.timer?.clear();
          parallelFixes.delete(msg.task_id);
          parallel.child?.kill(BACKEND === 'cline' ? 'SIGTERM' : 'SIGKILL');
          if (releaseHeldFixes(hub)) requestWork(hub, 'held_fix_released');
          break;
        }
        const queue = deferredFixes.includes(assignment) ? deferredFixes : heldFixes;
        const i = queue.indexOf(assignment);
        if (i !== -1) {
          queue.splice(i, 1);
          break;
        }
      }
      if (parkedTasks.has(msg.task_id) && parkedTasks.get(msg.task_id).hub === hub) {
        dropParkedTask(msg.task_id, `the hive revoked it (${sanitizeHubText(msg.reason)})`);
        break;
      }
      if (!currentTask) {
        console.log(`Ignoring task_revoked from ${hub.url} for ${msg.task_id} — no active task`);
        break;
      }
      if (currentTaskHub() !== hub || currentTask.task_id !== msg.task_id) {
        console.log(`Ignoring task_revoked from ${hub.url} for ${msg.task_id} — active task belongs to another hub`);
        break;
      }
      // #5715: a revoke is terminal because the work now belongs to someone
      // else — the hub has taken the lease back and may hand it to another
      // contributor, so continuing would be two agents on one issue. None of
      // that reasoning survives for a task the hub never owned. There is no
      // lease to take back and nobody else to give it to, so stopping the
      // agent and relaunching the CLI would destroy a valid turn for nothing.
      //
      // Withholding the ownership frames in sendTo() means the relay no longer
      // PROVOKES this, but a revoke can still arrive — one already in flight
      // when the socket dropped, or a hub that revokes for its own reasons.
      // Surviving it is the second, independent half of the fix: the review
      // cycle now runs to completion regardless of why a revoke shows up.
      if (isLocalOnlyTask(currentTask)) {
        console.log(`Ignoring task_revoke for ${sanitizeHubText(msg.task_id)} (${sanitizeHubText(msg.reason)}) — locally-created ${currentTask.kind} cycle, never leased by the hub; continuing`);
        break;
      }
      console.log(`Task revoked: ${sanitizeHubText(msg.task_id)} — ${sanitizeHubText(msg.reason)}`);
      // #7779: if this task's prompt was still queued (assigned while the CLI
      // was relaunching), drop it now. stopAgentForTaskExit() below relaunches
      // the CLI, and its readiness callback would otherwise flush the revoked
      // task's prompt into the fresh CLI — an agent working an issue the hub
      // has taken back, with the relay believing it holds nothing.
      discardPendingTask('the task was revoked');
      // Held past the clear below so stopAgentForTaskExit() can still name
      // the checkout it has to sweep (#7790): this is the exit path that
      // produced the utah leftovers, and it is the one path that clears
      // currentTask before stopping the agent.
      const revokedTask = currentTask;
      recordLifecycleEvent(auditFactsForTask(revokedTask), 'revoked', { reason: auditText(msg.reason || 'unspecified', 256) });
      recordCancelledActivity(revokedTask);
      currentTask = null;
      currentTaskStartedAt = null;
      writeRelayStatus();
      releaseQuotaPoolReservation();
      taskAssignedAt = 0;
      if (progressInterval) { clearInterval(progressInterval); progressInterval = null; }
      // The max-duration lease dies with the task it bounds. Previously leaked
      // here — harmless only because the callback guards on currentTask, so a
      // revoke followed by a NEW task within the window would have had the old
      // timer fire against the new task's assignment. startProgressReporting()
      // re-arms it, which masked this; clearing it makes the lifecycle explicit
      // and matches every other task-exit path (#5321).
      if (taskTimeoutHandle) { clearTimeout(taskTimeoutHandle); taskTimeoutHandle = null; }
      // Stop the agent and drop its credential. This is the sequence
      // stopAgentForTaskExit() was factored out of (#5353): the token is
      // unlinked BEFORE the interrupt so a surviving turn cannot keep using
      // it; two Ctrl-C events are required because one cancels a Claude/Codex/
      // Pi turn but leaves the CLI alive; relaunchCLI gates ready on a clean
      // prompt; and in headless mode the in-flight one-shot child is killed
      // instead, so the revoked task's process does not keep running.
      //
      // Interactive mode sends no `ready` here (#5042): the relaunch's
      // readiness callback advertises once — and only once (#7732) — when the
      // fresh CLI is confirmed at its prompt with the relay still idle.
      stopAgentForTaskExit({ reason: 'task revoke', task: revokedTask });
      // Stay with the hub that just revoked — it's clearly alive and reachable.
      activeHubIndex = hubs.indexOf(hub);
      if (hub.disabled) chooseHubForNextTask('task_revoke');
      if (CONTRIBUTOR_MODE === MODE_HEADLESS) requestWork(hubs[activeHubIndex], 'task_revoke_headless');
      break;
    }

    case 'task_unavailable':
      // #7732: the hub's explicit "nothing for you" answers the outstanding
      // `ready`; the retry below asks again.
      hub.readyOutstanding = false;
      if (hub !== hubs[activeHubIndex]) {
        console.log(`Ignoring task_unavailable from inactive hub ${hub.url}`);
        break;
      }
      // hivecommons/hive#24191: the hub refused the model this ready named.
      // With AGENT_MODEL_ROTATION, drop that entry for this hub and ask again
      // at once on the next one; selectRotationModelForReady stops asking
      // when none is left. Without rotation the generic path below prints the
      // hub's message (the accepted models) and keeps asking.
      if (msg.reason === MODEL_NOT_ACCEPTED_REASON && MODEL_ROTATION && MODEL_ROTATION.size && MODEL) {
        if (!hub.refusedModels) hub.refusedModels = new Set();
        hub.refusedModels.add(MODEL);
        hub.acceptedModels = Array.isArray(msg.accepted_models) ? msg.accepted_models.map(m => sanitizeHubText(String(m))).filter(Boolean) : [];
        const listed = !msg.model_guidance && hub.acceptedModels.length ? ` (accepted: ${hub.acceptedModels.join(', ')})` : '';
        console.log(`${hiveShortName(hub)} does not accept model ${MODEL}${listed}`);
        if (msg.model_guidance) {
          for (const line of modelRejectionLines(msg)) console.log(line);
        }
        requestWork(hub, 'model_not_accepted');
        break;
      }
      // hivecommons/hive#22785: a fix-only ask with no rework waiting. Ask
      // again at the batch poll interval, and say so once, not every retry.
      if (msg.reason === FIX_ONLY_NO_FIX_REASON) {
        if (hub.noWorkReason !== msg.reason) {
          console.log(`No fix-pr rework waiting on ${hiveShortName(hub)} (fix-only mode); asking again every ${Math.round(BATCH_CONFIG.pollMs / 1000)}s`);
        }
        hub.noWorkReason = msg.reason;
        scheduleReadyRetry(hub, 'fix_only', BATCH_CONFIG.pollMs);
        break;
      }
      // #2436 finding 1/2/3 (and #2546): the hub explicitly declined to assign
      // work and told us why (reason: no_work / token_mint_failed /
      // tier_disabled / concurrency_limit) — this ack is NEVER silent. Surface
      // the reason instead of hanging, then re-ask after a delay so a
      // transient condition (a freed slot, a fixed installation permission)
      // recovers on its own.
      //
      // Multi-hub round-robin: this is the ONLY place the active poll slot
      // rotates. task_unavailable is a reliable negative-ack (unlike silence,
      // which could just mean network lag), so rotating on it — rather than
      // on a guessed timeout — means we never sit idle on a hub with no work
      // while a different configured hub has some.
      {
        const sameAnswer = hub.noWorkReason === msg.reason;
        hub.noWorkStreak = sameAnswer ? (hub.noWorkStreak || 0) + 1 : 1;
        hub.noWorkReason = msg.reason;
        const backoff = msg.reason === NO_MATCHING_WORK_REASON && hubs.length === 1;
        const delayMs = backoff ? noWorkRetryDelayMs(hub.noWorkStreak) : TASK_UNAVAILABLE_RETRY_MS;
        const said = noWorkLogLine(hub, msg.reason, delayMs);
        if (said) {
          // hivecommons/hive#23616: the hive counts the listed items each
          // filter dropped; say so instead of only guessing at the causes.
          hub.noWorkFiltered = normalizeFilteredCounts(msg.filtered);
          if (said.line) {
            console.log(said.line);
            const why = describeFilteredCounts(hub.noWorkFiltered);
            if (why) console.log(why);
            if (msg.message) console.log(sanitizeHubText(msg.message));
          }
          setQueueState(said.state);
          maybeAnnounceAllEmpty();
          scheduleReadyRetry(hub, 'task_unavailable', delayMs);
          break;
        }
      }
      hub.noWorkStreak = 0;
      hub.noWorkReason = null;
      hub.noWorkState = null;
      console.log(`No task assigned on ${hub.url} — reason: ${sanitizeHubText(msg.reason) || 'unspecified'}; retrying in ${TASK_UNAVAILABLE_RETRY_MS / 1000}s`);
      // #14002: some refusals carry a plain-language explanation (for example
      // app_not_installed names the org and the install link the operator must
      // use). Print it so the contributor knows whether the fix is theirs.
      if (msg.message) console.log(sanitizeHubText(msg.message));
      scheduleReadyRetry(hub, 'task_unavailable');
      break;

    case 'notice':
      if (msg.announcement && printHubAnnouncementOnce(hub, msg.announcement)) break;
      if (msg.operator_message && printOperatorMessageOnce(hub, msg.operator_message)) break;
      console.log(sanitizeHubText(msg.message) || sanitizeHubText(msg.reason) || 'Notice from hub');
      break;

    case 'task_released':
      // hivecommons/hive#24535: the hub's answer to a hand-back.
      noteTaskReleased(msg.task_id);
      break;

    case 'ping':
      sendTo(hub, { type: 'pong', seq: msg.seq });
      break;

    case 'pong':
      hub.lastPong = Date.now();
      break;

    default:
      console.log('Unknown message type:', sanitizeHubText(msg.type));
  }
}

// WebSocket close codes the relay can meaningfully name. Anything else is
// reported by number rather than guessed at.
const WS_CLOSE_CODE_NAMES = {
  1000: 'normal closure',
  1001: 'going away',
  1002: 'protocol error',
  1003: 'unsupported data',
  1005: 'no status received',
  1006: 'abnormal closure',
  1008: 'policy violation',
  1009: 'message too big',
  1011: 'internal server error',
  1012: 'service restart',
  1013: 'try again later',
  1015: 'TLS handshake failure',
};

// describeWsClose renders the close code and reason for the log line.
//
// THE GAP THIS FILLS (kubestellar/hive#5090): this handler used to ignore both
// arguments and log only "closed. Reconnecting in 1000ms...", so a contributor
// whose socket flapped every 30-90 seconds had no way to tell a deliberate
// server hangup from a network drop — the two produce identical output, and the
// backoff never grows past 1s because each reconnect succeeds, so even the delay
// carries no signal.
//
// 1006 is called out explicitly because it is the one code that is never sent
// on the wire: the `ws` library synthesises it when the connection died WITHOUT
// a close frame. Seeing it means the socket was cut — by the network, a proxy,
// or a peer calling close() without the courtesy frame — rather than closed
// with a stated reason. That distinction is the whole diagnostic.
function describeWsClose(code, reason) {
  const text = reason === undefined || reason === null ? '' : String(reason).trim();
  const name = WS_CLOSE_CODE_NAMES[code];
  const label = name ? `code=${code} ${name}` : `code=${code}`;
  if (code === 1006) {
    return `${label} — no close frame; the socket was cut (network, proxy, or an abrupt peer close)`;
  }
  return text ? `${label}: ${text}` : label;
}

function wsCloseCorrelation(hub, now = Date.now()) {
  const lastPongAge = hub.lastPong ? Math.max(0, now - hub.lastPong) : -1;
  const lastPingAge = hub.lastPingSentAt ? Math.max(0, now - hub.lastPingSentAt) : -1;
  return `conn=${hub.connectionId || 'unknown'} ` +
    `last_pong_age_ms=${lastPongAge} last_ping_age_ms=${lastPingAge} ` +
    `reconnect_delay_ms=${hub.reconnectDelay} ` +
    `heartbeat_interval_ms=${HEARTBEAT_INTERVAL_MS} heartbeat_timeout_ms=${HEARTBEAT_TIMEOUT_MS}`;
}

// permanentRefusalKind names what an auth_failed refused when retrying cannot
// help until something is fixed: 'model' or 'effort' for a refused model or
// reasoning effort (#24183), 'token' for an invalid, missing, expired or
// revoked registration token, 'revoked' for a revoked account (#24233), or
// null for any other failure (a role claim, a transient auth error), which
// keeps the old exit behaviour.
function permanentRefusalKind(msg) {
  if (!msg) return null;
  if (msg.model_guidance || (Array.isArray(msg.accepted_models) && msg.accepted_models.length > 0)) return 'model';
  if (msg.min_reasoning_effort) return 'effort';
  const reason = String(msg.reason || '');
  if (/not accepted by this hive|^No model reported/i.test(reason)) return 'model';
  if (/reasoning effort/i.test(reason)) return 'effort';
  // Before 'revoked': a revoked TOKEN is reissued, a revoked account is not.
  if (/registration token|token expired/i.test(reason)) return 'token';
  if (/\brevoked\b/i.test(reason)) return 'revoked';
  return null;
}

const REFUSAL_SUBJECT = {
  model: 'model',
  effort: 'reasoning effort',
  token: 'registration token',
  revoked: 'account',
};

// refusalRemediation says how a contributor ends a lasting refusal.
function refusalRemediation(kind) {
  if (kind === 'revoked') {
    return 'an operator has to restore this account\'s access before this relay can connect.';
  }
  if (kind === 'token') {
    return 'reissue the registration token with `hivectl contribute login` (POST /api/contribute/reissue-token), ' +
      'or register again with `just contribute-setup <backend>`, and restart the relay if it does not pick the new token up.';
  }
  return 'change the model (or effort) and restart the relay to try again sooner.';
}

function connectHub(hub) {
  if (hub.reconnectTimer) { clearTimeout(hub.reconnectTimer); hub.reconnectTimer = null; }
  if (hub.heartbeatInterval) { clearInterval(hub.heartbeatInterval); hub.heartbeatInterval = null; }
  invalidateReadyRetry(hub, 'connecting');
  if (hub.ws) { try { hub.ws.removeAllListeners(); hub.ws.terminate(); } catch (_) {} }
  const gen = ++hub.connectGeneration;
  inConsoleHub(hub, () => console.log(`Connecting to ${hub.url}...`));
  hub.ws = new WebSocket(hub.url);

  hub.ws.on('open', () => {
    if (gen !== hub.connectGeneration) return;
    inConsoleHub(hub, () => console.log(`Connected to ${hub.url}`));
    hub.reconnectDelay = BASE_RECONNECT_DELAY_MS;
    hub.lastPong = Date.now();
    hub.lastPingSentAt = 0;
    hub.connectionId = '';

    hub.heartbeatInterval = setInterval(() => {
      try {
        if (gen !== hub.connectGeneration) { clearInterval(hub.heartbeatInterval); return; }
        if (Date.now() - hub.lastPong > HEARTBEAT_TIMEOUT_MS) {
          console.error(`Heartbeat timeout on ${hub.url} (${wsCloseCorrelation(hub)}) — reconnecting`);
          hub.ws.terminate();
          return;
        }
        hub.lastPingSentAt = Date.now();
        sendTo(hub, { type: 'ping', seq: nextSeq() });
        // Also emit a PROTOCOL-level Ping control frame (kubestellar/hive#5090).
        // The JSON ping above is an ordinary text frame; an L7 proxy that scores
        // tunnel idleness on control-frame traffic does not count it, so a
        // connection heartbeating every 30s was still reaped as idle — the
        // frameless-1006 flap this issue measured. `ws` answers an inbound Ping
        // with a Pong automatically, so the hub needs nothing extra to see this.
        // Wrapped because ping() throws if the socket left OPEN between the
        // readyState check and the call; the heartbeat-timeout check above stays
        // the authority on when to give up.
        try { hub.ws.ping(); } catch { /* socket already closing; close handler reconnects */ }
      } catch (err) {
        console.error('Error in heartbeat interval:', err);
      }
    }, HEARTBEAT_INTERVAL_MS);
  });

  hub.ws.on('message', (data) => {
    if (gen !== hub.connectGeneration) return;
    try {
      const pending = inConsoleHub(hub, () => handleMessage(data.toString(), hub));
      if (pending) pending.catch(err => console.error('Error handling hub message:', err));
    } catch (err) {
      console.error('Error handling hub message:', err);
    }
  });

  // A PROTOCOL-level Pong counts as liveness exactly as the JSON 'pong' does
  // (kubestellar/hive#5090), so a hub answering only control frames cannot trip
  // this relay's HEARTBEAT_TIMEOUT_MS sweep. An inbound Ping is likewise
  // evidence the hub is alive; `ws` auto-replies with a Pong for us.
  hub.ws.on('pong', () => {
    if (gen !== hub.connectGeneration) return;
    hub.lastPong = Date.now();
    recordHubSeen(hub, hub.lastPong);
  });
  hub.ws.on('ping', () => {
    if (gen !== hub.connectGeneration) return;
    hub.lastPong = Date.now();
    recordHubSeen(hub, hub.lastPong);
  });

  hub.ws.on('close', (code, reason) => inConsoleHub(hub, () => {
    if (gen !== hub.connectGeneration) return;
    if (hub.heartbeatInterval) { clearInterval(hub.heartbeatInterval); hub.heartbeatInterval = null; }
    consoleOnDisconnected(hub);
    if (hub.tlsHostMismatch) {
      // The error handler already printed the remediation and either redialed
      // the hub-resolved URL (bumping connectGeneration, so we never get here)
      // or had nothing better to try. Redialing the same host would fail the
      // same handshake; leave the hub parked until contributor.env changes.
      console.log(`Connection to ${hub.url} closed (${describeWsClose(code, reason)}). ` +
        'Not reconnecting: the certificate does not cover this host (see the line above).');
      hub.readyOutstanding = false;
      hub.authenticated = false;
      writeRelayStatus();
      invalidateReadyRetry(hub, 'tls hostname mismatch');
      return;
    }
    // #24183, #24233: a hub that gave this relay a lasting refusal is retried
    // on the slower refusal delay, with the reason kept on screen.
    const refused = hub.authFailed && hub.refusedRetryMs > 0;
    const delay = refused ? hub.refusedRetryMs : hub.reconnectDelay;
    if (refused) {
      console.log(`Connection to ${hub.url} closed (${describeWsClose(code, reason)}). ` +
        `Refused: ${hub.refusedReason}. Retrying in ${formatQuotaHoldRemaining(delay)}...`);
    } else {
      console.log(`Connection to ${hub.url} closed (${describeWsClose(code, reason)}). ` +
        `${wsCloseCorrelation(hub)}. Reconnecting in ${hub.reconnectDelay}ms...`);
    }
    // #7732: a `ready` in flight on this socket died with it; the auth_ok of
    // the reconnect asks afresh.
    hub.readyOutstanding = false;
    hub.authenticated = false;
    hub.scopeAckVersion = null;
    hub.standbyAcked = false;
    hub.scopePending = hub.repoScope !== null || !!hub.scopeSent;
    writeRelayStatus();
    invalidateReadyRetry(hub, 'socket closed');
    hub.reconnectTimer = setTimeout(() => connectHub(hub), delay);
    if (!refused) hub.reconnectDelay = Math.min(hub.reconnectDelay * 2, MAX_RECONNECT_DELAY_MS);
  }));

  hub.ws.on('error', (err) => inConsoleHub(hub, () => {
    if (gen !== hub.connectGeneration) return;
    console.error(`WebSocket error on ${hub.url}:`, err.message);
    if (isTLSHostMismatchError(err)) handleTLSHostMismatch(hub, err);
  }));
}

function connect() {
  // Kept as the entry point (bottom of file, SIGTERM/SIGINT) so those call
  // sites don't need to know about hubs[] — connects every configured hub.
  hubs.forEach(connectHub);
}

function cleanup() {
  for (const taskID of fixPushOwners.keys()) dropFixPush(taskID);
  if (quotaHoldTimer) { clearTimeout(quotaHoldTimer); quotaHoldTimer = null; }
  if (githubLoginCheckTimer) { clearInterval(githubLoginCheckTimer); githubLoginCheckTimer = null; }
  if (batchCheckTimer) { clearInterval(batchCheckTimer); batchCheckTimer = null; }
  if (hubsSeenWriteTimer) { clearTimeout(hubsSeenWriteTimer); hubsSeenWriteTimer = null; }
  writeHubsSeenNow();
  removeRelayPidFile();
  try { fs.unlinkSync(RELAY_STATUS_FILE); } catch (_) {}
  hubs.forEach(hub => {
    if (hub.heartbeatInterval) { clearInterval(hub.heartbeatInterval); hub.heartbeatInterval = null; }
  });
  if (progressInterval) { clearInterval(progressInterval); progressInterval = null; }
  if (knowledgeStateTimer) { clearInterval(knowledgeStateTimer); knowledgeStateTimer = null; }
  if (relayControlTimer) { clearInterval(relayControlTimer); relayControlTimer = null; }
  if (commonsStatusTimer) { clearInterval(commonsStatusTimer); commonsStatusTimer = null; }
  stopVerdictWatch();
  disarmAutoUpdatePeriodicCheck();
  // A shutdown with a task in flight must run the same task-exit contract as
  // every other way a task stops being ours (kubestellar/hive#5655, #5353).
  // Ctrl-C is the NORMAL way a contributor stops a relay, and this path used
  // to clear timers only: the per-task scoped token stayed on disk at
  // GH_TOKEN_CACHE, valid for the rest of its ~55-minute lifetime, after the
  // hub had already released the issue and could offer it to someone else —
  // the #2356 shape, reached from the shutdown direction.
  //
  // stopAgentForTaskExit() unlinks the credential FIRST (its step 1, always),
  // then interrupts the live agent — which matters when the tmux session is
  // detached or container-owned and does not die with the relay. noRelaunch:
  // this process is exiting, so starting a fresh CLI would only orphan one.
  // The hub is deliberately NOT messaged here: the socket drop already books
  // the release through the disconnect handler's cooldown path (#5097).
  dropAllParkedTasks('the relay is shutting down');
  if (currentTask && currentTask.kind === 'clanker-review') {
    // A review holds no lease the socket drop would release, so hand the
    // offer back now; otherwise the hub fences the PR and this login until
    // its disconnect grace runs out (hivecommons/hive#25133). Best effort:
    // the socket may already be gone.
    const reviewHub = currentTaskHub();
    try {
      if (reviewHub) sendTo(reviewHub, { type: 'task_declined', seq: nextSeq(), task_id: currentTask.task_id, task_gen: currentTask.task_gen, reason: 'review_relay_shutting_down' });
    } catch (_) { /* socket already closed */ }
    currentTask = null;
    if (evalChild && !evalChild.killed) evalChild.kill('SIGKILL');
    releaseQuotaPoolReservation();
  } else if (currentTask) {
    stopAgentForTaskExit({ reason: 'relay shutdown', noRelaunch: true });
    // A local shutdown is a terminal attempt, recorded like a revocation.
    recordCancelledActivity(currentTask);
    currentTask = null;
    releaseQuotaPoolReservation();
  }
}

// Overridable in tests only, so the handler can be driven in-process.
let exitProcess = (code) => process.exit(code);

// SIGTERM/SIGINT. With no finished task's frame still on the wire this is the
// old immediate cleanup-and-exit. With one (see SHUTDOWN_HELD_FRAMES), wait
// for its write callback, bounded by SHUTDOWN_FLUSH_DEADLINE_MS, then exit.
// shuttingDown is set first, so nothing asks for or accepts work meanwhile. A
// second signal during the wait exits at once.
function handleShutdownSignal(signal) {
  if (shuttingDown) {
    console.warn(`${signal} again while waiting to report a finished task — exiting now`);
    cleanup();
    exitProcess(0);
    return;
  }
  shuttingDown = true;
  if (unflushedHeldFrames.size === 0) {
    cleanup();
    exitProcess(0);
    return;
  }
  const what = Array.from(unflushedHeldFrames, e => `${e.type} for ${e.taskID || '(no task)'} to ${e.hubURL || 'the hub'}`).join(', ');
  console.log(`${signal}: waiting up to ${Math.round(SHUTDOWN_FLUSH_DEADLINE_MS / 1000)}s for ${what} to be written before exiting`);
  waitForHeldFrames(Date.now() + SHUTDOWN_FLUSH_DEADLINE_MS).then(drained => {
    if (!drained) console.warn(`${signal}: exiting with a finished task's frame still unwritten after ${SHUTDOWN_FLUSH_DEADLINE_MS}ms — the hub will book the task from the dropped connection`);
    try { cleanup(); } finally { exitProcess(0); }
  });
}

if (!CHECK_ADMISSION) {
  process.on('SIGTERM', () => handleShutdownSignal('SIGTERM'));
  process.on('SIGINT', () => handleShutdownSignal('SIGINT'));
  process.on('SIGUSR1', handleProfileSwitchSignal);
  // Guard against unhandled promise rejections (Node 17+ exits on them by default).
  // Log the rejection and continue; a fatal error should use a synchronous throw
  // or call exitProcess with a non-zero code.
  process.on('unhandledRejection', (reason, promise) => {
    console.error('Unhandled promise rejection:', reason);
    // The stack is the clue the original exit log lacked: without it the
    // rejection is a message and a dead process, nothing more.
    if (reason && reason.stack) console.error(reason.stack);
    console.error('Promise:', promise);
  });

// Last-resort backstop (kubestellar/hive#5655): the scoped token must never
// outlive the process, however it exits. 'exit' fires on a normal return, on
// the process.exit(0) in the signal handlers above, and on the default
// crash path of an uncaught exception — everything short of SIGKILL. Exit
// handlers must be synchronous; a bare unlink is, and it is a no-op when
// cleanup() already dropped the credential (or none was ever written).
  process.on('exit', () => {
    for (const taskID of fixPushOwners.keys()) dropFixPush(taskID);
    try { fs.unlinkSync(GH_TOKEN_CACHE); } catch (_) {}
    try { fs.unlinkSync(FORGEJO_TOKEN_CACHE); } catch (_) {}
    clearTaskFooter();
  });
}

// Test hook: when HIVE_RELAY_TEST_MODE=1 the relay exposes its internals and
// does NOT open a hub connection, so contributor-relay.test.js can drive the
// restart/queueing/give-up logic directly. Production runs never set this.
if (CHECK_ADMISSION) {
  checkAdmission().then(allowed => { process.exitCode = allowed ? 0 : 1; });
} else if (process.env.HIVE_RELAY_TEST_MODE === '1') {
  module.exports = {
    __batch: () => batch,
    __batchConfig: () => BATCH_CONFIG,
    __batchCheck: batchCheck,
    __setBatchPRReader: fn => { batchPRReader = fn; },
    __batchExited: () => batchExited,
    buildLaunchCommand,
    detectCapabilities,
    optInTeamMetadata,
    detectAgentCLIVersion,
    sanitizeDeclaredValue,
    modelRejectionLines,
    handleMessage,
    injectGhToken,
    installTaskMCPConfig,
    MCP_CONFIG_FILE,
    GH_TOKEN_CACHE,
    TASK_FILE,
    forgejoBase,
    forgejoAPI,
    forgejoTaskBranch,
    FORGEJO_TOKEN_CACHE,
    tokenLifetimeStatus,
    warnOnTokenExpiry,
    parseOAuthScopes,
    broadTokenScopeWarning,
    warnOnBroadPersonalToken,
    checkPersonalTokenAtStart,
    workflowScopeWarning,
    tokenCanUpdateWorkflows,
    forkSyncPlan,
    syncContributorFork,
    forkSyncRefusalReason,
    prepareForkForTask,
    WORKFLOW_SCOPE_FIX,
    TOKEN_EXPIRY_WARN_MS,
    tmuxSendKeys,
    flushPendingTask,
    relaunchCLI,
    armCLIReadyWait,
    tmuxSessionMissing,
    recreateTmuxSession,
    failCurrentTask,
    classifyFailureAttribution,
    finishCurrentTask,
    sendReadyForNextTask,
    requestWork,
    scheduleReadyRetry,
    startProgressReporting,
    progressTick,
    markModelRotationDispatched,
    selectRotationModelForReady,
    // Local-only (synthetic pr-review) task surface — kubestellar/hive#5715.
    // PR_REVIEW_EVERY_N is exported so a test can enter the REAL cycle rather
    // than hand-build the task it is meant to be asserting about.
    PR_REVIEW_EVERY_N,
    // PR review cycle scope and trigger (kubestellar/hive#6664).
    buildReviewPrompt,
    getPRsShippedSinceReview: () => prsShippedSinceReview,
    setPRsShippedSinceReview: (v) => { prsShippedSinceReview = v; },
    getAuthorizedRepos: () => Array.from(authorizedRepos),
    recordAuthorizedRepo,
    isSafeRepoName,
    isSafeAuthorLogin,
    clearAuthorizedRepos: () => authorizedRepos.clear(),
    getReposShippedSinceReview: () => reposShippedSinceReview.slice(),
    setReposShippedSinceReview: (v) => { reposShippedSinceReview = Array.isArray(v) ? v.slice() : []; },
    LOCAL_TASK_ID_PREFIX,
    isLocalOnlyTask,
    isLocalOnlyTaskId,
    classifyTmuxPane,
    paneTail,
    paneLooksBlockedOnHuman,
    blockingPromptKey,
    claudeBypassConsent,
    answerClaudeBypassConsent,
    handleClaudeExitedAtConsent,
    getCLINotReadyReason: () => cliNotReadyReason,
    noWorkRetryDelayMs,
    describeNoWork,
    hiveShortName,
    queueStatusRow,
    maybeAnnounceAllEmpty,
    describeHubCounts,
    describeFilteredCounts,
    announceHubCounts,
    noWorkLogLine,
    relayQueueState,
    formatRetryInterval,
    NO_WORK_STILL_LOG_INTERVAL_MS,
    resetClaudeConsentState: () => { claudeConsentGaveUp = false; claudeConsentShellReadings = 0; claudeConsentRelaunches = 0; cliNotReadyReason = null; },
    CLAUDE_CONSENT_EXIT_RELAUNCH_MAX,
    PANE_STATE_WORKING,
    PANE_STATE_BLOCKED_ON_HUMAN,
    PANE_STATE_IDLE_COMPLETE,
    PANE_STATE_TRANSIENT_API_ERROR,
    PANE_STATE_FATAL_API_ERROR,
    PANE_STATE_UNKNOWN_API_ERROR,
    paneUnknownAPIErrorLine,
    paneShowsTransientAPIError,
    paneShowsUnretryableAPIError,
    // Provider quota hold (kubestellar/hive#6541).
    paneQuotaExhaustion,
    quotaHoldActive,
    enterQuotaHold,
    releaseQuotaHold,
    probeQuotaRecovery,
    getQuotaHoldUntil: () => quotaHoldUntil,
    getQuotaHoldReason: () => quotaHoldReason,
    // CLI login hold (hivecommons/hive#7996).
    loginHoldActive,
    noteGitHubAPIResult,
    checkGitHubLogin,
    getGitHubLoginExpired: () => githubLoginExpired,
    GITHUB_LOGIN_CHECK_MS,
    enterLoginHold,
    loginExpiredWording,
    releaseLoginHold,
    probeLoginHold,
    getLoginHoldReason: () => loginHoldReason,
    LOGIN_WALL_GRACE_TICKS,
    QUOTA_HOLD_FALLBACK_MS,
    QUOTA_HOLD_MAX_MS,
    QUOTA_HOLD_CALENDAR_MAX_MS,
    QUOTA_HOLD_RECHECK_MS,
    QUOTA_HOLD_GRACE_MS,
    formatQuotaHoldRemaining,
    getQuotaHoldTimer: () => quotaHoldTimer,
    getQuotaFallbackStreak: () => quotaFallbackStreak,
    evaluateContributorQuota,
    normalizeTaskComplexity,
    quotaRequiredReserve,
    quotaWindowReserve,
    contributorReadingCapturedAtMs,
    contributorQuotaReadingWithFreshness,
    QUOTA_READING_PUBLISH_INTERVAL_MS,
    QUOTA_READING_STALE_AFTER_MS,
    readContributorQuotaReading,
    // Default-on publishing derivation (kubestellar/hive#6987).
    defaultContributorPoolDir,
    QUOTA_DEFAULT_POOL_DIR,
    quotaDefaultPublishedReadingFile,
    // Publisher presence marker — condition (b) (kubestellar/hive#6987).
    quotaDefaultPublisherMarkerFile,
    quotaPublisherMarkerFresh,
    // Guard resume + provisioning (kubestellar/hive#6951).
    retryContributorQuota,
    armContributorQuotaRetry,
    QUOTA_GUARD_RETRY_MS,
    // Cross-process pool store + scoped overrides (kubestellar/hive#6953).
    quotaPoolActive,
    reserveQuotaPool,
    releaseQuotaPoolReservation,
    refreshQuotaPoolReservation,
    quotaPoolHasPeerReservation,
    readQuotaOverride,
    consumeQuotaOverrideOnce,
    quotaOverrideApplies,
    quotaPauseOverrideActive,
    quotaResetEpochsMatch,
    QUOTA_RESET_EPOCH_TOLERANCE_MS,
    quotaGuardReleaseMessage,
    QUOTA_SESSION_ID,
    QUOTA_RELAY_ID,
    QUOTA_POOL_KEY: quotaPool ? quotaPool.poolKey : null,
    quotaPoolStore,
    setContributorQuotaPaused: (v) => { contributorQuotaPaused = !!v; },
    // Operator drain (hivecommons/hive#24535).
    RELAY_CONTROL_FILE,
    RELAY_CONTROL_SCHEMA,
    relayStartedAt,
    checkRelayControl,
    getRelayDrained: () => relayDrained,
    checkRelayIntake,
    hubIntakeStopped,
    RELAY_INTAKE_FILE,
    getRelayStartedAt: () => relayStartedAt,
    getPausedTask: () => heldPause(),
    parallelFixes,
    RELAY_TASK_CONTROL_FILE,
    RELAY_TASK_CONTROL_SCHEMA,
    relayTaskTable,
    getRelayHandBack: () => relayHandBack,
    setAgentProcessSeams: (root, signal) => { agentRootPid = root; signalAgentProcess = signal; },
    setContributorQuotaStayPaused: (v) => { contributorQuotaStayPaused = !!v; },
    getContributorQuotaPaused: () => contributorQuotaPaused,
    paneShowsLoginRequiredError,
    handleTransientAPIError,
    resetTransientNudgeState,
    classifyBlockedOnHumanReason,
    BLOCKED_REASON_QUESTION,
    BLOCKED_REASON_MENU,
    BLOCKED_REASON_HUMAN_REQUIRED,
    maybeSendAutonomyNudge,
    resetAutonomyNudgeState,
    AUTONOMY_NUDGE_MESSAGE,
    // Post-verdict review follow-up (hivecommons/hive#7759).
    POST_VERDICT_REVIEW_MESSAGE,
    POST_VERDICT_REVIEW_ANCHOR,
    POST_VERDICT_REVIEW_INSTRUCTION,
    POST_VERDICT_REVIEW_MARKERS,
    // The notes the follow-up quotes (hivecommons/hive#7935).
    buildPostVerdictReviewMessage,
    sanitizePostVerdictNote,
    postVerdictNoteBlockEntries,
    postVerdictQuotableNotes,
    POST_VERDICT_NOTE_MAX_CHARS,
    POST_VERDICT_NOTES_MAX_QUOTED,
    postVerdictConcerns,
    postVerdictReviewAnswered,
    maybeRequestPostVerdictReview,
    resetPostVerdictReviewState,
    getPostVerdictReviewRequested: () => postVerdictReviewRequested,
    getPostVerdictReviewCount: () => postVerdictReviewCount,
    postVerdictNoteBlocks,
    POST_VERDICT_REVIEW_MAX_FOLLOWUPS,
    UNADDRESSED_ADVISOR_NOTES_HEADING,
    getPRClaimFollowUpRequested: () => prClaimFollowUpRequested,
    PR_CLAIM_FOLLOWUP_MESSAGE,
    PR_CLAIM_FOLLOWUP_ANCHOR,
    detectForkPRURLs,
    buildForkPRFollowUpMessage,
    getForkPRFollowUpRequested: () => forkPRFollowUpRequested,
    FORK_PR_FOLLOWUP_ANCHOR,
    PR_CLAIM_PATTERN,
    tmuxSessionHasAttachedClient,
    tmuxSessionHumanPresence,
    HUMAN_PRESENCE_IDLE_MS,
    HUMAN_PRESENCE_MAX_DEFERRALS,
    paneEditedSincePresenceCheck,
    resetHumanPresenceEvidence,
    getPresenceDeferralCount: () => presenceDeferralCount,
    TRANSIENT_API_ERROR_MAX_NUDGES,
    TRANSIENT_API_ERROR_NUDGE_MESSAGE,
    getTransientNudgeCount: () => transientNudgeCount,
    __clearTransientNudgeCooldown: () => { lastTransientNudgeAt = 0; },
    // Run one progress tick with the grace period already elapsed.
    __crashTick: () => { taskAssignedAt = Date.now() - TASK_GRACE_PERIOD_MS - 1; progressTick(); },
    __setVerdictSettleMs: (ms) => { VERDICT_SETTLE_MS = ms; },
    taskDisplay,
    resolveTaskPrompt,
    TASK_WORKSPACE_DIR,
    paneStalled,
    paneStallConfirmed,
    readCgroupOomKillCount,
    readCgroupMemoryFullAvg60,
    containerMemoryFields,
    OOM_KILL_FAIL_THRESHOLD,
    MEMORY_PRESSURE_CONFIRM_TICKS,
    paneChangedSince,
    resetPaneStallClock,
    PANE_STALL_CONFIRM_TICKS,
    // Completion-signal surface (kubestellar/hive#5376).
    CHROME_IDLE_GRACE_TICKS,
    HIVE_VERDICT_COMPLETE,
    HIVE_VERDICT_NO_WORK,
    HIVE_VERDICT_BLOCKED,
    HIVE_VERDICT_WRONG_BASE,
    HIVE_VERDICT_TOKENS,
    BLOCKED_WORKFLOW_LABEL,
    DEFAULT_NEEDS_DECISION_LABEL,
    ALREADY_DONE_WORKFLOW_LABEL,
    isNoWorkVerdict,
    isAlreadyDoneNoWork,
    isToolingFailureBlockedReason,
    isPersonBlockedReason,
    NEEDS_HUMAN_LABEL,
    isEnvironmentFailureReason,
    ENVIRONMENT_FAILURE_REASON_PATTERNS,
    verdictWireFields,
    idleReasonWireFields,
    IDLE_REASON_NO_CONCLUSION,
    IDLE_REASON_COMPLETE_NO_PR,
    alreadyDoneVerdictFields,
    alreadyDoneAwaitsNextRun,
    markIssueBlocked,
    ownerActionMarker,
    managedSiblingRepo,
    markIssueNeedsDecision,
    markIssueAlreadyDone,
    readOpenSubIssues,
    detectHiveVerdict,
    detectHiveVerdicts,
    detectCompletionVerdict,
    recordChromeIdleTick,
    resetChromeIdleGrace,
    getChromeIdleTicks: () => chromeIdleTicks,
    getTaskAgentActivityObserved: () => taskAgentActivityObserved,
    setTaskAgentActivityObserved: (v) => { taskAgentActivityObserved = !!v; },
    resetTaskAgentActivity,
    // Max-duration lease surface (kubestellar/hive#5321).
    MAX_TASK_DURATION_MS,
    ABSOLUTE_TASK_DEADLINE_MS,
    HEADLESS_TASK_TIMEOUT_MS,
    HEADLESS_STARTUP_DEADLINE_MS,
    DEFAULT_HEADLESS_MAX_OUTPUT_BYTES,
    HEADLESS_MAX_OUTPUT_BYTES,
    HEADLESS_MAX_OUTPUT_ENV,
    // Frame-size clamping (hivecommons/hive#7932).
    DEFAULT_HUB_MAX_FRAME_BYTES,
    WS_FRAME_HEADROOM_BYTES,
    WS_FRAME_BYTES,
    MIN_WS_FRAME_BYTES,
    OUTPUT_TAIL_MAX_BYTES,
    OUTPUT_TAIL_TRUNCATED_MARKER,
    TEXT_TRUNCATED_SUFFIX,
    FRAME_TRUNCATABLE_FIELDS,
    clampFrame,
    truncateTailLines,
    truncateTextHead,
    truncateTextTail,
    hubFrameBytes,
    frameByteLength,
    armTaskProgressLease,
    onTaskProgressLeaseExpired,
    getTaskTimeoutHandle: () => taskTimeoutHandle,
    // Backdate the task-assignment clock so the absolute backstop can be
    // crossed without waiting hours.
    __ageTaskAssignedAt: (ms) => { if (taskAssignedAt) taskAssignedAt -= ms; },
    setTaskAssignedAt: (v) => { taskAssignedAt = v; },
    getTaskAssignedAt: () => taskAssignedAt,
    getStallConfirmCount: () => stallConfirmCount,
    launchCommandWithCwd,
    cliProcessLooksGone,
    paneForegroundCommand,
    paneHostKind,
    capturePaneText,
    paneSendText,
    quitLiveCLI,
    stopAgentForTaskExit,
    dropTaskCredential,
    // Task-exit checkout sweep (hivecommons/hive#7790).
    taskCheckoutDir,
    preserveTaskLeftovers,
    CLI_GONE_CONFIRMATIONS,
    PANE_STALL_TIMEOUT_MS,
    // Backdate the stall clock so a test can cross the timeout without
    // sleeping — the two ticks it needs otherwise land in the same millisecond.
    __agePaneStallClock: (ms) => { lastPaneChangeAt -= ms; },
    // Run a progress tick past the startup grace period, as __crashTick does,
    // so the stall backstop can be exercised without waiting it out.
    __stallTick: () => { taskAssignedAt = Date.now() - TASK_GRACE_PERIOD_MS - 1; progressTick(); },
    cleanup,
    restartBackoffMs,
    NO_MODEL_FLAG_BACKENDS,
    headlessChildEnv,
    effectiveReasoningEffort,
    // Reported effort with the `default` fallback (hivecommons/hive#21723).
    reportedReasoningEffort,
    fusionTierFields,
    // #22390 observed-effort surface: the per-backend readers, the
    // provenance reporter and the refresh, exported so the precedence and
    // the transcript shapes are tested behaviourally.
    reportedEffortSource,
    // #23358 model identity provenance.
    reportedModelSource,
    modelSourceFields,
    modelIsRouterAlias,
    explicitReasoningEffort,
    refreshObservedEffort,
    observedClaudeEffort,
    detectClaudeModel,
    claudeUsageSince,
    auditTranscriptFile,
    claudeProjectDirName,
    observedCopilotEffort,
    detectCopilotModel,
    copilotTranscriptFiles,
    copilotSessionCwd,
    observedCodexEffort,
    observedOmpEffort,
    parseAgyFooter,
    AGY_FOOTER_MISS_HOLD_MS,
    detectAgySelection,
    observedAgyEffort,
    getObservedEffort: () => observedEffort,
    detectCodexEffort,
    REASONING_EFFORT_DEFAULT,
    // Model auto-detection from the CLI session transcript (#4117).
    detectRunningModel,
    refreshDetectedModel,
    effectiveModel,
    progressModelFields,
    // omp primary + advisor selection (hivecommons/hive#7760).
    detectOmpSelection,
    splitOmpSelection,
    parseOmpConfig,
    // omp's `Default model <x> not found. Using <y>` startup fallback.
    parseOmpDefaultFallback,
    getOmpDefaultFallback: () => ompDefaultFallback,
    // #7922: the omp credential-store gate behind getCLIState().
    ompProviderCredentialState,
    ompProviderDefsFromYaml,
    ompConfiguredProviderBlocked,
    advisorFields,
    // omp prewalk planner + executor (hivecommons/hive#21253).
    parseOmpPrewalkConfig,
    prewalkFields,
    roleStateFields,
    SELECTION_DETECTORS,
    OMP_EFFORT_LEVELS,
    getDetectedEffort: () => detectedEffort,
    getDetectedAdvisor: () => ({ model: detectedAdvisorModel, effort: detectedAdvisorEffort }),
    effectiveProvider,
    effectiveSelectionFields,
    modelVersionOf,
    // Per-role token usage on terminal frames (#22331, #22349).
    usageFields,
    recordUsageBlock,
    usageNumber,
    PI_SELECTION,
    __setDetectedModel: (v) => { detectedModel = v; },
    MAX_TASK_CLI_RESTARTS,
    setCliReady: (v) => { cliReady = v; },
    getCliReady: () => cliReady,
    setCliReadyFailed: (v) => { cliReadyFailed = v; },
    getCliReadyFailed: () => cliReadyFailed,
    getPendingTask: () => pendingTask,
    // Stamps the owner from currentTask exactly as queuePendingTask does
    // (#7779), so a test that re-queues a prompt sees it flush for the task it
    // was set up under.
    setPendingTask: (v) => { pendingTask = v; pendingTaskId = (v !== null && currentTask) ? currentTask.task_id : null; },
    getPendingTaskId: () => pendingTaskId,
    getDisplacedPrimaryPrompt: () => displacedPrimaryPrompt,
    // Per-task prompt-delivery surface (kubestellar/hive#5650).
    getTaskPromptDelivered: () => taskPromptDelivered,
    setTaskPromptDelivered: (v) => { taskPromptDelivered = v; },
    // Prompt-SUBMISSION surface (#6717): typed is not submitted.
    PROMPT_PASTE_SETTLE_MS,
    PROMPT_SUBMIT_RETRIES,
    confirmPromptSubmitted,
    paneHoldsUnsubmittedPrompt,
    paneChangedSinceDelivery,
    paneFingerprint,
    getPromptSubmissionConfirmed: () => promptSubmissionConfirmed,
    setPromptSubmissionConfirmed: (v) => { promptSubmissionConfirmed = v; },
    getPromptDeliveryFingerprint: () => promptDeliveryFingerprint,
    setPromptDeliveryFingerprint: (v) => { promptDeliveryFingerprint = v; },
    getDeliveredVerdictBaseline: () => deliveredVerdictBaseline,
    setDeliveredVerdictBaseline: (v) => { deliveredVerdictBaseline = v; deliveredVerdictBaselineBlock = null; },
    setDeliveredVerdictBaselineBlock: (v) => { deliveredVerdictBaselineBlock = v; },
    setTasksCompletedCount: (v) => { tasksCompletedCount = v; },
    getTasksCompletedCount: () => tasksCompletedCount,
    setLastResetAtCount: (v) => { lastResetAtCount = v; },
    getLastResetAtCount: () => lastResetAtCount,
    getCurrentTask: () => currentTask,
    setCurrentTask: (v) => { currentTask = v; },
    // Operator contract (#25060 follow-up): a pushed head ends the task.
    captureTaskForgeBaseline,
    endOfTurnHeadOutcome,
    headCheckSummary,
    readForgePRHead,
    getTaskForgeBaseline: () => taskForgeBaseline,
    // #22607: console diagnostics emit-time context, for routing tests.
    __consoleContext: () => consoleContext(),
    __inConsoleHub: (hub, fn) => inConsoleHub(hub, fn),
    __setConsoleStartupPhase: (v) => { consoleStartupPhase = !!v; },
    // Task-start stamp the usage sum scopes its transcript reads to (#22331).
    setCurrentTaskStartedAt: (v) => { currentTaskStartedAt = v; },
    // #23795: the opt-in router request-log adapter.
    ROUTER_USAGE_ADAPTERS,
    routerUsageEntries,
    routerUsageServedModel,
    refreshRouterServedModel,
    __resetRouterUsage: () => { routerUsageLastAt = 0; routerUsageLastTask = ''; routerUsageInFlight = null; },
    // Stage-072 fix-pr interrupt surface (hivecommons/hive#12436).
    FIX_PR_KIND,
    FIX_PR_DONE_MARKER,
    FIX_PR_FAILED_MARKER,
    fixPRState,
    fixPRRunningWhere,
    scanPaneForFixMarkers,
    // Rework fan-out (hivecommons/hive#XXXX).
    REWORK_FANOUT_ENABLED,
    REWORK_MAX_SUBAGENTS,
    REWORK_MAX_PER_TASK,
    REWORK_DONE_MARKER,
    REWORK_FAILED_MARKER,
    activeReworkSubagents,
    deferredFixes,
    startReworkFanout,
    FIX_PUSH_DIR,
    scanPaneForReworkMarkers,
    relaySupportsParallelFixes,
    fixPRIdentity,
    blockingPromptKey,
    getCLIState,
    setWs: (w) => { hubs[0].ws = w; },
    handleShutdownSignal,
    isShuttingDown: () => shuttingDown,
    unflushedHeldFrameCount: () => unflushedHeldFrames.size,
    SHUTDOWN_FLUSH_DEADLINE_MS,
    __setExitProcess: (fn) => { exitProcess = fn; },
    getHubs: () => hubs,
    getReadyRetryArmed: (hub = hubs[0]) => !!(hub && hub.readyRetryTimer),
    // Peer-protocol compatibility (kubestellar/hive#2547). Exported so the
    // relay-side half of "both sides can detect an incompatible peer" is tested
    // behaviourally here, not just asserted to exist from the Go side.
    RELAY_PROTOCOL_VERSION,
    // Hive release version this relay runs (#24713). Exported so the
    // relay-side declaration (ready frames, auth_response capabilities) is
    // tested behaviourally here, not just asserted to exist from the Go side.
    RELAY_VERSION,
    // Outbound negotiated capability set (kubestellar/hive#6954). Exported so a
    // test can assert the relay advertises quota_preflight_v1 rather than the hub
    // inferring it from the protocol version.
    RELAY_CAPABILITIES,
    parseProtocolVersion,
    classifyPeerProtocol,
    warnOnProtocolDrift,
    formatHubAnnouncementLine,
    printHubAnnouncementOnce,
    sanitizeHubText,
    formatHelpLinkLine,
    printHelpLinksOnce,
    sanitizeRelayTerminalText,
    formatOperatorMessageLine,
    printOperatorMessageOnce,
    describeWsClose,
    wsCloseCorrelation,
    // Headless (non-interactive) mode surface (kubestellar/hive#2538).
    CONTRIBUTOR_MODE,
    MODE_INTERACTIVE,
    MODE_HEADLESS,
    HEADLESS_BACKENDS,
    HEADLESS_STATE_WAITING,
    HEADLESS_STATE_WORKING,
    HEADLESS_STATE_DONE,
    HEADLESS_STATE_FAILED,
    headlessSupportsBackend,
    buildHeadlessArgv,
    runHeadlessTask,
    getHeadlessChild: () => headlessChild,
    setHeadlessChild: (v) => { headlessChild = v; },
    getParkedTasks: () => parkedTasks,
    getActiveWorkspaceDir: () => activeWorkspaceDir,
    // Eval task surface (hivecommons/hive#22316, relay children #22338/#22350).
    // Exported so the safety-critical sandbox behaviour is tested
    // behaviourally: the opt-in gate, the persisted daily cap, the gh shim,
    // the scrubbed child environment, and the eval_result frame shape.
    EVAL_KIND,
    EVAL_OPT_IN: () => EVAL_OPT_IN,
    EVAL_MAX_PER_DAY,
    evalCapabilities,
    evalBudgetLeft,
    evalUsedToday,
    evalNoteRun,
    evalStateRead,
    writeEvalGhShim,
    evalGhShimScript,
    evalChildEnv,
    evalBoundDiff,
    prepareEvalWorktree,
    evalDiffOf,
    evalUsage,
    detectEvalTestCommand,
    runEvalTask,
    failEvalTask,
    EVAL_PR_URL_RE,
    // #7778: the headless lease-renewal tick and whether its timer is armed.
    headlessProgressTick,
    getProgressIntervalArmed: () => progressInterval !== null,
    // #7841: the verdict fast path and whether its watch is armed.
    verdictWatchTick,
    VERDICT_WATCH_INTERVAL_MS,
    getVerdictWatchArmed: () => verdictWatchInterval !== null,
    TASK_GRACE_PERIOD_MS,
    // Attach-hint surface (kubestellar/hive#5145): the exact command the
    // needs-authentication banner tells a human to paste.
    ATTACH_COMMAND,
    loginBannerLines,
    needsLoginTimeoutApplies,
    needsLoginTimeoutMessage,
    CLI_READY_TIMEOUT_MS,
    renderBoxedBanner,
    NEEDS_LOGIN_CONFIRM_TICKS,
    CONTAINER_NAME,
    CONTAINER_RUNTIME,
    // Coverage for previously untested pure/isolated functions (#4267).
    redactTokens,
    captureTmuxLines,
    detectNoWorkVerdict,
    stripPaneBorderChrome,
    wrongBaseTarget,
    detectPRURL,
    // Every PR URL on the pane, ranked for verification (hivecommons/hive#7789).
    detectPRURLs,
    isHiveVerdictLine,
    verdictBlockKey,
    // PR attribution (kubestellar/hive#6662). prAttributionEvidence is the pure
    // rule set and is where the interesting cases live; resolveTaskPR is the
    // wiring, exercised through a stubbed gh.
    prAttributionEvidence,
    CLI_USAGE_ERROR_RE,
    verifyTaskPR,
    // Telling "no such pull request" from "could not look" (see verifyTaskPR).
    prLookupSaysNotFound,
    PR_LOOKUP_ERROR_MAX_CHARS,
    resolveTaskPR,
    PR_ATTRIBUTION_CONFIRMED,
    PR_ATTRIBUTION_REFUTED,
    PR_ATTRIBUTION_UNKNOWN,
    PR_ATTRIBUTION_CLOCK_SKEW_MS,
    PR_ATTRIBUTION_MAX_LOOKUPS,
    CONTRIBUTOR_LOGIN,
    TMUX_TAIL_LINES,
    PR_SCAN_LINES,
    resolveBackend,
    shellQuote,
    looksLikeModelName,
    taskKey,
    tailLinesReversed,
    readFileTail,
    newestByMtime,
    newestOmpSession,
    nextSeq,
    modelFlagFor,
    sleepMs,
    isGivenUp,
    recentPaneLines,
    sendTo,
    tmuxSendEnters,
    tmuxSendNudge,
    GIVE_UP_MEMORY_MS,
    parseContributorEnvFile,
    hubListFromEnv,
    canonicalRepositoryID,
    assignmentInScope,
    reloadHubsFromProjection,
    relocateRetiredHiveURL,
    normalizeRetiredHiveURL,
    hubWsURL,
    contributeStatusURL,
    hiveNameSlug,
    hiveDisplayName,
    hubPublicURL,
    isTLSHostMismatchError,
    tlsHostMismatchRemediation,
    hubRegistryURLFor,
    currentHiveURLFromRegistry,
    handleTLSHostMismatch,
    connectHub,
    permanentRefusalKind,
    REFUSED_RETRY_BASE_MS,
    REFUSED_RETRY_MAX_MS,
    __setRegistryFetch: fn => { fetchHubRegistry = fn; },
    recordHubSeen,
    writeHubsSeenNow,
    appendTaskActivity,
    RELAY_ACTIVITY_FILE,
    // Leveled local audit (#13456).
    drainCommandSpool,
    auditFactsForTask,
    RELAY_AUDIT_STATE_FILE,
    RELAY_AUDIT_SPOOL_FILE,
    RELAY_AUDIT_SHIM_DIR,
    handleProfileSwitchSignal,
    hubs,
    HUBS_SEEN_FILE,
    RELAY_PID_FILE,
    writeRelayPidFile,
    claimRelayPidRecord,
    replaceStaleRelayPidRecord,
    relayPidRecordLive,
    releaseRelayPidRecordLock,
    // Test hook: shrink the replace-lock wait/stale/poll timings so a
    // contended lock is given up on in milliseconds, not seconds.
    __setPidLockTimings: (t) => Object.assign(relayPidLockTimings, t),
    INSTANCE_KEY,
    relayInstanceKey,
    RELAY_STATUS_FILE,
    writeRelayStatus,
    // Test hook: mark a task key given-up at a chosen timestamp so isGivenUp's
    // expiry pruning can be exercised without waiting an hour.
    __setGivenUp: (key, at) => { givenUpTasks.set(key, at); },
    // Auto-update surface.
    AUTO_UPDATE_ENABLED,
    AUTO_UPDATE_BRANCH,
    AUTO_UPDATE_INTERVAL_MS,
    AUTO_UPDATE_FETCH_TIMEOUT_MS,
    getRepoRoot,
    hasLocalModifications,
    getCurrentSha,
    fetchRemoteSha,
    isBehind,
    performUpdate,
    checkAndApplyUpdate,
    armAutoUpdatePeriodicCheck,
    disarmAutoUpdatePeriodicCheck,
    reexecRelay,
    __setAutoUpdateLastAppliedSha: (sha) => { autoUpdateLastAppliedSha = sha; },
    __getAutoUpdateLastAppliedSha: () => autoUpdateLastAppliedSha,
    __setAutoUpdateReexecing: (v) => { autoUpdateReexecing = v; },
  };
} else {
  if (process.env.HIVE_RELAY_LOG_FILE && !process.env.HIVE_CONTAINER_NAME) {
    relayLogMirror = require('./lib/contributor-relay-log.js').mirrorRelayOutput(process.env.HIVE_RELAY_LOG_FILE);
  }
  // #22606: opt-in, sanitized console diagnostics spool, local and container
  // modes alike. A no-op unless HIVE_CONSOLE_DIAGNOSTICS opts a hive in.
  // #22607: the transport is created whatever the consent, so a hub that
  // supports console diagnostics learns this relay's sharing state (disabled
  // included) rather than reading it as an unsupported client.
  {
    const consoleLib = require('./lib/contributor-console.js');
    const { hives } = consoleLib.consentFromEnv(process.env[consoleLib.CONSENT_ENV], hubs.length);
    const transport = startConsoleTransport(hives);
    consoleLib.startRelayConsoleCapture({
      configDir: CONTRIBUTOR_CONFIG_DIR, session: relaySession, patterns: RELAY_SECRET_PATTERNS,
      context: consoleContext, onRecord: (rec) => transport.route(rec),
    });
  }
  if (BACKEND === 'pi' && !PI_SELECTION.valid) {
    console.error(`FATAL: ${PI_SELECTION.error}`);
    if (CONTRIBUTOR_MODE === MODE_HEADLESS) {
      writeHeadlessStatus(HEADLESS_STATE_FAILED, { result: 'failed', reason: PI_SELECTION.error });
    }
    process.exit(1);
  }
  if (BACKEND === 'pi') {
    try { checkMlxRuntime(MODEL, PI_ENV); } catch (error) {
      console.error(`FATAL: ${error.message}`);
      if (CONTRIBUTOR_MODE === MODE_HEADLESS) {
        writeHeadlessStatus(HEADLESS_STATE_FAILED, { result: 'failed', reason: error.message });
      }
      process.exit(1);
    }
  }
  // Warm the capability cache BEFORE the first hub connection. detectCapabilities()
  // is called from the auth_challenge handler, and the hub bounds a handshake at
  // 30s (wsAuthTimeout); doing the probes here keeps every one of them — backend
  // resolution and the `--version` call added for the CLI version — off the auth
  // path entirely, where a slow host could otherwise eat that budget. Failures are
  // already absorbed field-by-field, so this cannot stop the relay starting.
  // The token probe runs first: detectCapabilities reports what it found as
  // can_update_workflows (#23930).
  checkPersonalTokenAtStart();
  armGitHubLoginCheck();
  detectCapabilities();
  logBatchConfig();
  // Claim this instance's pid record before anything else writes it (or starts
  // an agent): a second process on the same record is refused here, and only
  // here, so two relays can never fight over one record (#14833). When this
  // relay was spawned by an auto-update re-exec, the forwarding parent it
  // replaces still holds the record for the instant its teardown takes; the
  // bounded wait just above covers that handoff so the claim never refuses
  // against our own predecessor.
  waitForReexecHandoff();
  if (!claimRelayPidRecord()) process.exit(1);
  sweepFixPushCredentials();
  writeRelayPidFile();
  writeRelayStatus();
  // Launch-time auto-update check. On a re-exec this process becomes the
  // forwarding parent for the new build; connecting and arming the periodic
  // check belong to that build alone.
  if (checkAndApplyUpdate({ isLaunch: true })) return;
  connect();
  // Arm periodic auto-update check at task boundaries
  armAutoUpdatePeriodicCheck();
}
