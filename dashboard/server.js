const express = require('express');
const { execFile, execSync, spawn } = require('child_process');
const path = require('path');
const fs = require('fs');
const crypto = require('crypto');
const { WebSocketServer } = require('ws');

const yaml = (() => { try { return require('js-yaml'); } catch (_) { return null; } })();

// #28150: this module used to start listening, spawn its collector scripts
// and register refresh intervals at require time, which made it impossible
// to import from a test — the suites in test/ had to run hand-written mirror
// apps plus regex guards over this file's source text. All of that startup
// work now lives in startBackgroundWorkers()/startContributeServer() and
// runs only when this file is executed directly (`node server.js`, as
// bin/hive.sh and bin/hive-deploy.sh do); requiring it as a module builds
// the Express app and its routes with no side effects beyond reading the
// config and cache files (whose paths are env-overridable below).
const IS_MAIN_MODULE = require.main === module;

const app = express();
app.use(express.json());

// Load project config from hive-project.yaml (code-managed, synced from repo)
const CONFIG_PATH = process.env.HIVE_PROJECT_CONFIG || '/etc/hive/hive-project.yaml';
// Runtime config — dashboard customizations that survive deploys
const RUNTIME_CONFIG_PATH = process.env.HIVE_RUNTIME_CONFIG || '/etc/hive/hive-runtime.yaml';

function _loadYaml(filePath) {
  try {
    const raw = fs.readFileSync(filePath, 'utf8');
    if (yaml) return yaml.load(raw) || {};
    const json = execSync(
      `python3 -c "import yaml,json,sys; print(json.dumps(yaml.safe_load(sys.stdin)))" < ${shellQuote(filePath)}`,
      { encoding: 'utf8' }
    );
    return JSON.parse(json);
  } catch (_) { return {}; }
}

let projectConfig = _loadYaml(CONFIG_PATH);
let runtimeConfig = _loadYaml(RUNTIME_CONFIG_PATH);

// Migrate: if runtime file is empty but project config has runtime keys, extract them
if (!runtimeConfig.agents && !runtimeConfig.project) {
  const existingSidebar = (projectConfig.agents || {}).sidebar;
  const existingEnabled = (projectConfig.agents || {}).enabled;
  const existingRepos = (projectConfig.project || {}).repos;
  if (existingSidebar || existingEnabled || existingRepos) {
    runtimeConfig = {};
    if (existingSidebar) { runtimeConfig.agents = runtimeConfig.agents || {}; runtimeConfig.agents.sidebar = existingSidebar; }
    if (existingEnabled) { runtimeConfig.agents = runtimeConfig.agents || {}; runtimeConfig.agents.enabled = existingEnabled; }
    if (existingRepos) { runtimeConfig.project = { repos: existingRepos }; }
    _persistRuntime();
  }
}

const PROJECT_NAME = (projectConfig.project || {}).name || '';
const PROJECT_PRIMARY_REPO = (projectConfig.project || {}).primary_repo || '';
const PROJECT_ORG = (projectConfig.project || {}).org || '';
const DASHBOARD_TITLE = ((projectConfig.dashboard || {}).title) || (PROJECT_NAME ? PROJECT_NAME + ' Hive' : 'Hive');
const HIVE_REPO_DIR = process.env.HIVE_REPO_DIR || path.resolve(__dirname, '..');
let ENABLED_AGENTS = ((runtimeConfig.agents || {}).enabled
  || (projectConfig.agents || {}).enabled
  || ['supervisor', 'scanner', 'ci-maintainer', 'architect', 'outreach']);
let ENABLED_AGENTS_PLUS_ALL = [...ENABLED_AGENTS, 'all'];

const CONFIG_REPO_SOURCE = process.env.HIVE_PROJECT_CONFIG_SRC
  || path.join(HIVE_REPO_DIR, 'examples', 'kubestellar', 'hive-project.yaml');

function _persistRuntime() {
  const dumpYaml = yaml ? yaml.dump(runtimeConfig) : JSON.stringify(runtimeConfig, null, 2);
  const tmpFile = `/tmp/hive-runtime-${process.pid}-${Date.now()}.yaml`;
  fs.writeFileSync(tmpFile, dumpYaml);
  execSync(`sudo mv ${shellQuote(tmpFile)} ${shellQuote(RUNTIME_CONFIG_PATH)}`);
}

function persistProjectConfig() {
  const dumpYaml = yaml ? yaml.dump(projectConfig) : JSON.stringify(projectConfig, null, 2);
  const tmpFile = `/tmp/hive-project-${process.pid}-${Date.now()}.yaml`;
  fs.writeFileSync(tmpFile, dumpYaml);
  execSync(`sudo mv ${shellQuote(tmpFile)} ${shellQuote(CONFIG_PATH)}`);
  if (fs.existsSync(CONFIG_REPO_SOURCE)) {
    fs.writeFileSync(CONFIG_REPO_SOURCE, dumpYaml);
  }
}

function persistEnabledAgents() {
  if (!runtimeConfig.agents) runtimeConfig.agents = {};
  runtimeConfig.agents.enabled = ENABLED_AGENTS.slice();
  ENABLED_AGENTS_PLUS_ALL = [...ENABLED_AGENTS, 'all'];
  _persistRuntime();
}

// ── Centralized backend/model config (JS equivalent of backends.conf) ──────
const KNOWN_BACKENDS = ['claude', 'copilot', 'gemini', 'codex', 'goose', 'aider'];
const FREE_BACKENDS = ['copilot', 'goose'];

function normalizeModelForBackend(backend, model) {
  if (backend === 'copilot') return model.replace(/(\d+)-(\d+)$/, '$1.$2');
  if (backend === 'claude') return model.replace(/(\d+)\.(\d+)$/, '$1-$2');
  return model;
}

function modelsEqual(a, b) {
  const na = (a || '').replace(/(\d+)\.(\d+)$/, '$1-$2');
  const nb = (b || '').replace(/(\d+)\.(\d+)$/, '$1-$2');
  return na === nb;
}

function modelTier(model) {
  const m = (model || '').toLowerCase();
  if (m.includes('haiku')) return 'haiku';
  if (m.includes('opus')) return 'opus';
  if (m.includes('sonnet')) return 'sonnet';
  if (m.startsWith('gpt-')) return 'gpt';
  if (m.startsWith('gemini-')) return 'gemini';
  return 'unknown';
}

const PORT = process.env.HIVE_DASHBOARD_PORT || ((projectConfig.dashboard || {}).port) || 3001;
// SECURITY: this legacy server has NO authentication on its control endpoints
// (/api/kick, /api/switch, /api/model, config writes via sudo), so it must not
// listen beyond loopback by default — the same posture as ttyd
// (systemd/ttyd-hive.service, TTYD_BIND=127.0.0.1 in src/deploy/entrypoint.sh).
// Operators fronting it with an authenticated proxy may set
// HIVE_DASHBOARD_BIND=0.0.0.0 explicitly.
const BIND_HOST = process.env.HIVE_DASHBOARD_BIND || ((projectConfig.dashboard || {}).bind) || '127.0.0.1';
const LEGACY_DASHBOARD_AUTH_TOKEN = process.env.HIVE_DASHBOARD_TOKEN
  || ((projectConfig.dashboard || {}).auth_token)
  || ((runtimeConfig.dashboard || {}).auth_token)
  || '';
const REFRESH_MS = 5000;
// Env-overridable so tests can point the server at temp directories (#28150);
// GITHUB_CACHE_PATH below already followed this pattern.
const METRICS_DIR = process.env.HIVE_METRICS_DIR || '/var/run/hive-metrics';
const HISTORY_DIR = path.join(METRICS_DIR, 'history');
const AGENT_METRICS_CACHE_FILE = path.join(METRICS_DIR, 'agent-metrics-cache.json');
const HEALTH_CACHE_FILE = path.join(METRICS_DIR, 'health-cache.json');
const HISTORY_FILE = path.join(HISTORY_DIR, 'daily.json');
try { fs.mkdirSync(HISTORY_DIR, { recursive: true }); } catch (_) {}
const PERSIST_INTERVAL_MS = 15 * 60 * 1000; // 15 min
const MAX_PERSISTENT_POINTS = 30 * 24 * 4; // 30 days at 15-min intervals = 2880

// ── Issue-to-merge time metric ──────────────────────────────────────────────
const ISSUE_TO_MERGE_FILE = path.join(METRICS_DIR, 'issue_to_merge.json');
const ISSUE_TO_MERGE_REFRESH_MS = 60 * 1000; // re-read cache file every 60s
let issueToMergeCache = {};
try {
  issueToMergeCache = JSON.parse(fs.readFileSync(ISSUE_TO_MERGE_FILE, 'utf8'));
  console.log(`Loaded issue-to-merge cache: avg=${issueToMergeCache.avg_minutes}m, count=${issueToMergeCache.count}`);
} catch (_) { /* first run or missing file */ }

// Issue-to-merge data is collected by api-collector.sh (which has proper gh auth).
// Server just reads the cache file periodically.
function reloadIssueToMerge() {
  try {
    issueToMergeCache = JSON.parse(fs.readFileSync(ISSUE_TO_MERGE_FILE, 'utf8'));
  } catch (_) { /* file not yet written by collector */ }
}

// Track all intervals for graceful shutdown
const _intervals = [];
function trackedInterval(fn, ms) {
  const id = setInterval(fn, ms);
  _intervals.push(id);
  return id;
}

// Cache for status data
let statusCache = null;
let lastFetch = 0;
// Last known good beads values (bd timeout returns -1)
let lastGoodBeads = { workers: 0, supervisor: 0 };
// Last known good cli/model per agent (hive status returns '?' when paused)
const lastGoodAgentInfo = {};
let ciPassRate = 0;
let healthChecks = {};
try { healthChecks = JSON.parse(fs.readFileSync(HEALTH_CACHE_FILE, 'utf8')); ciPassRate = healthChecks.ci || 0; } catch (_) {}
let agentMetrics = {};
try { agentMetrics = JSON.parse(fs.readFileSync(AGENT_METRICS_CACHE_FILE, 'utf8')); } catch (_) {}
let summariesCache = {};
let activityCache = {};
let ghRateLimitsCache = { alerts: [] };

const ACTIONABLE_FILE = path.join(METRICS_DIR, 'actionable.json');
const MERGE_ELIGIBLE_FILE = path.join(METRICS_DIR, 'merge-eligible.json');
const ACTIONABLE_REFRESH_MS = 15000;
let actionableCache = { issues: { items: [] }, prs: { items: [] } };
let mergeEligibleCache = { merge_eligible: [], not_ready: [] };
try { actionableCache = JSON.parse(fs.readFileSync(ACTIONABLE_FILE, 'utf8')); } catch (_) {}
try { mergeEligibleCache = JSON.parse(fs.readFileSync(MERGE_ELIGIBLE_FILE, 'utf8')); } catch (_) {}

// GitHub API rate limit alerts — read from gh-rate-check.sh output every 30s
const GH_RATE_LIMITS_FILE = path.join(METRICS_DIR, 'gh_rate_limits.json');
const GH_RATE_REFRESH_MS = 30000; // 30 seconds
function fetchGhRateLimits() {
  try {
    if (fs.existsSync(GH_RATE_LIMITS_FILE)) {
      const raw = fs.readFileSync(GH_RATE_LIMITS_FILE, 'utf8');
      const data = JSON.parse(raw);
      // Prune expired alerts client-side as well
      const now = Math.floor(Date.now() / 1000);
      data.alerts = (data.alerts || []).filter(a => {
        const ttl = a.ttl_seconds || 3600;
        return now - (a.detected_epoch || 0) < ttl;
      });
      ghRateLimitsCache = data;
    }
  } catch (_) { /* file missing or malformed — keep stale cache */ }
}

// GitHub auth health + rate limit — check every 60s
const GH_AUTH_CHECK_MS = 60000;
let ghAuthOk = true;
let ghAuthLastChecked = null;
let ghAuthIdentity = null;

// Detect GH auth identity at startup — App vs personal account
function detectGhIdentity() {
  const appId = process.env.GH_APP_ID
    || ((projectConfig.github_app || {}).app_id)
    || '';
  if (appId) {
    ghAuthIdentity = { type: 'app', label: `GitHub App (${appId})` };
    return;
  }
  execFile('bash', ['-c', "gh api user --jq '.login' 2>/dev/null || echo ''"], { timeout: 10000 }, (_err, stdout) => {
    const login = (stdout || '').trim();
    ghAuthIdentity = login
      ? { type: 'personal', label: login }
      : { type: 'unknown', label: 'unknown' };
  });
}

function checkGhAuth() {
  execFile('bash', ['-c', 'gh api rate_limit --jq \'{ limit: .rate.limit, used: .rate.used, remaining: .rate.remaining, reset: .rate.reset }\' 2>&1'], { timeout: 15000 }, (err, stdout, stderr) => {
    const output = (stdout || '') + (stderr || '');
    const was = ghAuthOk;
    let parsed = null;
    try { parsed = JSON.parse(stdout.trim()); } catch (_) {}
    const limit = parsed ? parsed.limit : parseInt(stdout.trim(), 10);
    ghAuthOk = !err && limit > 0;
    ghAuthLastChecked = new Date().toISOString();
    if (parsed && ghAuthOk) {
      ghRateLimitsCache.core = {
        limit: parsed.limit || 5000,
        used: parsed.used || 0,
        remaining: parsed.remaining || 0,
        reset: parsed.reset || 0,
      };
    }
    if (ghAuthIdentity) {
      ghRateLimitsCache.identity = ghAuthIdentity;
    }
    if (was && !ghAuthOk) console.error('gh auth DOWN:', output.trim());
    if (!was && ghAuthOk) console.log('gh auth recovered (limit=' + limit + ')');
  });
}

// Fetch CI pass rate + binary health checks every 60s
function fetchHealthChecks() {
  execFile(path.join(__dirname, 'health-check.sh'), [], { timeout: 30000 }, (err, stdout) => {
    if (!err && stdout.trim()) {
      try {
        const d = JSON.parse(stdout.trim());
        ciPassRate = d.ci || 0;
        healthChecks = d;
        try { fs.writeFileSync(HEALTH_CACHE_FILE, JSON.stringify(d)); } catch (_) {}
      } catch (_) {}
    }
  });
}

// Fetch token usage from JSONL session files every 60s
let tokenCache = {};
const TOKEN_CACHE_FILE = path.join(METRICS_DIR, 'tokens.json');
const TOKEN_COLLECTOR_TIMEOUT_MS = 120000;
function fetchTokens() {
  execFile(path.join(__dirname, 'token-collector.sh'), [], { timeout: TOKEN_COLLECTOR_TIMEOUT_MS }, (err, stdout) => {
    if (!err && stdout.trim()) {
      try {
        tokenCache = JSON.parse(stdout.trim());
        try { fs.writeFileSync(TOKEN_CACHE_FILE, stdout.trim()); } catch (_) {}
      } catch (_) {}
    } else if (!Object.keys(tokenCache).length) {
      try {
        const cached = fs.readFileSync(TOKEN_CACHE_FILE, 'utf8');
        tokenCache = JSON.parse(cached);
      } catch (_) {}
    }
  });
}
const TOKEN_REFRESH_MS = 60000;

// Fetch per-agent metrics every 5 min — cache to disk so rate-limit failures don't blank indicators
function fetchAgentMetrics() {
  execFile(path.join(__dirname, 'agent-metrics.sh'), [], { timeout: 60000 }, (err, stdout) => {
    if (!err && stdout.trim()) {
      try {
        const parsed = JSON.parse(stdout.trim());
        agentMetrics = parsed;
        try { fs.writeFileSync(AGENT_METRICS_CACHE_FILE, stdout.trim()); } catch (_) {}
      } catch (_) {}
    } else if (!Object.keys(agentMetrics).length) {
      try {
        const cached = fs.readFileSync(AGENT_METRICS_CACHE_FILE, 'utf8');
        agentMetrics = JSON.parse(cached);
        console.log('agent-metrics.sh failed, loaded cached metrics from disk');
      } catch (_) {}
    }
  });
}

// Centralized GitHub API collector — runs once, writes cache read by governor + dashboard
function fetchGitHubCache() {
  execFile(path.join(__dirname, 'api-collector.sh'), [], { timeout: 120000 }, (err) => {
    if (err) console.error('api-collector.sh failed:', err.message);
  });
}
const API_COLLECTOR_INTERVAL_MS = 300000;

// Fetch agent summaries from ~/.hive/<agent>_status.txt on every status refresh cycle
let _summaryInFlight = false;
function fetchSummaries() {
  if (_summaryInFlight) return;
  _summaryInFlight = true;
  execFile(path.join(__dirname, 'agent-summaries.sh'), [], { timeout: 10000 }, (err, stdout) => {
    _summaryInFlight = false;
    if (!err && stdout.trim()) {
      try {
        const d = JSON.parse(stdout.trim());
        summariesCache = d.summaries || {};
      } catch (_) {}
    }
  });
}

// Fetch live agent activity from Claude Code JSONL session files
let _activityInFlight = false;
function fetchActivity() {
  if (_activityInFlight) return;
  _activityInFlight = true;
  execFile('python3', [path.join(__dirname, 'agent-activity.py')],
    { timeout: 10000 }, (err, stdout) => {
    _activityInFlight = false;
    if (!err && stdout.trim()) {
      try { activityCache = JSON.parse(stdout.trim()); } catch (_) {}
    }
  });
}

// Historical data — keep last 12 hours of snapshots (30s intervals = ~1440 points)
const MAX_HISTORY = 1440;
const SPARK_RECORD_INTERVAL = 6; // record every 6th tick (5s × 6 = 30s)
let sparkTickCount = 0;
const SPARKLINE_FILE = path.join(HISTORY_DIR, 'sparkline.json');
let history = [];
try {
  const raw = fs.readFileSync(SPARKLINE_FILE, 'utf8');
  history = JSON.parse(raw);
  // Trim to cap in case the file grew large before this limit was set
  if (history.length > MAX_HISTORY) history = history.slice(-MAX_HISTORY);
  console.log(`Loaded ${history.length} sparkline history points`);
} catch (_) { /* first run */ }

// Persistent history — 15-min snapshots, 30 days
let persistentHistory = [];
try {
  const raw = fs.readFileSync(HISTORY_FILE, 'utf8');
  persistentHistory = JSON.parse(raw);
  console.log(`Loaded ${persistentHistory.length} persistent history points`);
} catch (_) { /* first run */ }

function persistSnapshot() {
  if (!statusCache) return;
  const am = agentMetrics || {};
  const aItems = (actionableCache.issues || {}).items || [];
  const pItems = (actionableCache.prs || {}).items || [];
  const mItems = mergeEligibleCache.merge_eligible || [];
  const snap = {
    t: Date.now(),
    govIssues: statusCache.governor?.issues || 0,
    govPrs: statusCache.governor?.prs || 0,
    govTotal: (statusCache.governor?.issues || 0) + (statusCache.governor?.prs || 0),
    govHold: (statusCache.hold || {}).total || 0,
    govMode: statusCache.governor?.mode || 'unknown',
    actionableCount: aItems.length,
    openPrCount: pItems.length,
    mergeableCount: mItems.length,
    ga4Errors: am.outreach?.ga4Errors || 0,
    adopters: am.outreach?.adopters || 0,
    adopterPrs: am.outreach?.adopterPending || 0,
    ciPassRate: ciPassRate || 0,
    awesomeOpen: am.outreach?.outreachOpen || 0,
    awesomeMerged: am.outreach?.outreachMerged || 0,
    issueToMergeAvg: issueToMergeCache.avg_minutes || 0,
    stars: am.outreach?.stars || 0,
    forks: am.outreach?.forks || 0,
    contributors: am.outreach?.contributors || 0,
    acmm: am.outreach?.acmm || 0,
  };
  persistentHistory.push(snap);
  if (persistentHistory.length > MAX_PERSISTENT_POINTS) {
    persistentHistory = persistentHistory.slice(-MAX_PERSISTENT_POINTS);
  }
  try {
    fs.writeFileSync(HISTORY_FILE, JSON.stringify(persistentHistory));
  } catch (e) { console.error('Failed to persist history:', e.message); }
}

let _fetchInFlight = false;
function fetchStatus() {
  return new Promise((resolve) => {
    if (_fetchInFlight) { resolve(statusCache); return; }
    _fetchInFlight = true;
    const hiveEnv = { ...process.env, HIVE_TZ: process.env.HIVE_TZ || 'America/New_York' };
    execFile('/usr/local/bin/hive', ['status', '--json'], { timeout: 30000, env: hiveEnv }, (err, stdout, stderr) => {
      _fetchInFlight = false;
      if (err) {
        console.error('hive status --json failed:', err.message, stderr ? 'stderr: ' + stderr.slice(0, 200) : '');
        resolve(statusCache); // return stale data
        return;
      }
      try {
        statusCache = JSON.parse(stdout);
        lastFetch = Date.now();
        // Replace -1 (bd timeout) with last known good beads values
        if (statusCache.beads) {
          if (statusCache.beads.workers >= 0) lastGoodBeads.workers = statusCache.beads.workers;
          else statusCache.beads.workers = lastGoodBeads.workers;
          if (statusCache.beads.supervisor >= 0) lastGoodBeads.supervisor = statusCache.beads.supervisor;
          else statusCache.beads.supervisor = lastGoodBeads.supervisor;
        }
        // Build ci-maintainer metrics from live data
        statusCache.health = healthChecks;
        statusCache.ciPassRate = ciPassRate;
        statusCache.agentMetrics = agentMetrics;
        statusCache.tokens = tokenCache;
        // Attach governor thresholds from governor.env
        try {
          const govEnv = parseEnvFile(GOVERNOR_ENV_PATH);
          if (statusCache.governor) {
            const DEFAULT_IDLE = 2;
            const DEFAULT_BUSY = 10;
            const DEFAULT_SURGE = 20;
            statusCache.governor.thresholds = {
              quiet: Number(govEnv.IDLE_THRESHOLD_ISSUES || govEnv.QUIET_THRESHOLD) || DEFAULT_IDLE,
              busy: Number(govEnv.BUSY_THRESHOLD_ISSUES || govEnv.BUSY_THRESHOLD) || DEFAULT_BUSY,
              surge: Number(govEnv.SURGE_THRESHOLD_ISSUES || govEnv.SURGE_THRESHOLD) || DEFAULT_SURGE,
            };
          }
        } catch (_) {}
        // Attach governor model/budget state
        try {
          const budgetFile = path.join(GOVERNOR_STATE_DIR, 'budget_state');
          if (fs.existsSync(budgetFile)) {
            const blines = fs.readFileSync(budgetFile, 'utf8').trim().split('\n');
            const budget = {};
            for (const l of blines) { const [k,v] = l.split('='); if (k && v) budget[k] = isNaN(v) ? v : Number(v); }
            statusCache.budget = budget;
          }
        } catch (_) {}
        for (const a of (statusCache.agents || [])) {
          try {
            const mf = path.join(GOVERNOR_STATE_DIR, `model_${a.name}`);
            if (fs.existsSync(mf)) {
              const ml = fs.readFileSync(mf, 'utf8').trim().split('\n');
              const m = {};
              for (const l of ml) { const [k,v] = l.split('='); if (k && v) m[k] = v; }
              a.govBackend = m.BACKEND;
              a.govModel = m.MODEL;
              a.govCostWeight = Number(m.COST_WEIGHT || 0);
              a.govReason = m.REASON || '';
            }
          } catch (_) {}
          // Cache last-known-good cli/model; restore when hive status returns '?'
          if (a.cli && a.cli !== '?') {
            lastGoodAgentInfo[a.name] = { cli: a.cli, model: a.model };
          } else if (lastGoodAgentInfo[a.name]) {
            a.cli = lastGoodAgentInfo[a.name].cli;
            a.model = lastGoodAgentInfo[a.name].model;
          }
          try {
            const pf = path.join(GOVERNOR_STATE_DIR, `paused_${a.name}`);
            const opf = path.join(GOVERNOR_STATE_DIR, `operator_paused_${a.name}`);
            const cpf = path.join(GOVERNOR_STATE_DIR, `cadence_paused_${a.name}`);
            const operatorPaused = fs.existsSync(pf) || fs.existsSync(opf);
            const cadenceOff = fs.existsSync(cpf);
            if (operatorPaused) { a.paused = true; a.cadence = 'paused'; }
            else if (cadenceOff) { a.paused = true; a.cadence = 'off'; a.offByCadence = true; }
          } catch (_) {}
          // Pin state
          try {
            const envFile = `${ENV_DIR}/${a.name}.env`;
            if (fs.existsSync(envFile)) {
              const envContent = fs.readFileSync(envFile, 'utf8');
              a.pinnedBoth = /^AGENT_CLI_PINNED=true$/m.test(envContent);
              a.pinnedCli = /^AGENT_PIN_CLI=true$/m.test(envContent);
              a.pinnedModel = /^AGENT_PIN_MODEL=true$/m.test(envContent);
            }
          } catch (_) {}
          // Display name (vanity name for UI)
          try {
            const envFile = `${ENV_DIR}/${a.name}.env`;
            if (fs.existsSync(envFile)) {
              const dn = parseEnvFile(envFile).AGENT_DISPLAY_NAME;
              if (dn) a.displayName = dn;
            }
          } catch (_) {}
          // Per-agent stats config (from file or defaults)
          const sf = readAgentStats(a.name);
          a.statsConfig = sf ? sf.stats : getDefaultStats(a.name);
        }
        // Hold-labeled items (excluded from actionable but tracked for dashboard)
        const holdData = actionableCache.hold || {};
        statusCache.hold = {
          issues: holdData.issues || 0,
          prs: holdData.prs || 0,
          total: holdData.total || 0,
          items: holdData.items || [],
        };
        // Issue-to-merge time metric
        statusCache.issueToMerge = issueToMergeCache;
        // GitHub API rate limit alerts
        statusCache.ghRateLimits = ghRateLimitsCache;
        // Contributor pool metrics
        statusCache.contributorPool = {
          active: contributorConnections.size,
          registered: listContributors().length,
          connections: Array.from(contributorConnections.values()).map(c => ({
            github_username: c.profile.github_username,
            trust_tier: c.profile.trust_tier,
            cli_backend: c.cliBackend,
            model: c.model,
            current_task: c.currentTask ? { kind: c.currentTask.kind, repo: c.currentTask.repo, number: c.currentTask.number } : null,
          })),
        };

        // Activity from JSONL tailing + tmux scraping — no stale status file fallback
        statusCache.summaries = summariesCache;
        for (const a of (statusCache.agents || [])) {
          const act = activityCache[a.name] || {};

          if (act.summary) {
            a.liveSummary = act.summary;
            a.summaryUpdated = act.ts ? new Date(act.ts).toISOString() : null;
          } else {
            a.liveSummary = '';
            a.summaryUpdated = null;
          }

          const sm = summariesCache[a.name] || {};
          a.structuredStatus = sm.status || '';
          a.statusEvidence = sm.evidence || '';
        }
        enrichReposWithActionable();
        // Record snapshot for sparklines
        const actionableItems = (actionableCache.issues || {}).items || [];
        const prItems = (actionableCache.prs || {}).items || [];
        const mergeEligibleItems = mergeEligibleCache.merge_eligible || [];
        const snap = {
          t: lastFetch,
          govIssues: statusCache.governor?.issues || 0,
          govPrs: statusCache.governor?.prs || 0,
          govTotal: (statusCache.governor?.issues || 0) + (statusCache.governor?.prs || 0),
          govHold: (statusCache.hold || {}).total || 0,
          govActive: statusCache.governor?.active ? 1 : 0,
          govMode: statusCache.governor?.mode || 'unknown',
          actionableCount: actionableItems.length,
          openPrCount: prItems.length,
          mergeableCount: mergeEligibleItems.length,
          beadsWorkers: statusCache.beads?.workers || 0,
          beadsSupervisor: statusCache.beads?.supervisor || 0,
          repos: {},
          agents: {},
          ga4Errors: agentMetrics?.outreach?.ga4Errors || 0,
          adopters: agentMetrics?.outreach?.adopters || 0,
          adopterPrs: agentMetrics?.outreach?.adopterPending || 0,
          awesomeOpen: agentMetrics?.outreach?.outreachOpen || 0,
          awesomeMerged: agentMetrics?.outreach?.outreachMerged || 0,
          stars: agentMetrics?.outreach?.stars || 0,
          forks: agentMetrics?.outreach?.forks || 0,
          contributors: agentMetrics?.outreach?.contributors || 0,
          acmm: agentMetrics?.outreach?.acmm || 0,
          tokens: {},
          tokenTotal: 0,
          tokenInput: 0,
          tokenOutput: 0,
          tokenCacheRead: 0,
          tokenCacheCreate: 0,
          tokenMessages: 0,
        };
        // Token sparkline data
        const tc = tokenCache || {};
        const ba = tc.byAgent || {};
        let tokenTotal = 0;
        for (const [name, stats] of Object.entries(ba)) {
          const t = (stats.input || 0) + (stats.output || 0) + (stats.cacheRead || 0);
          snap.tokens[name] = t;
          tokenTotal += t;
        }
        snap.tokenTotal = tokenTotal;
        const tt = tc.totals || {};
        snap.tokenInput = tt.input || 0;
        snap.tokenOutput = tt.output || 0;
        snap.tokenCacheRead = tt.cacheRead || 0;
        snap.tokenCacheCreate = tt.cacheCreate || 0;
        snap.tokenMessages = tt.messages || 0;
        // Contributor pool
        snap.contributorActive = contributorConnections.size;
        snap.contributorAssigned = Array.from(contributorConnections.values()).filter(c => c.currentTask).length;

        // Per-model token data
        snap.tokenModels = {};
        const bm = tc.byModel || {};
        for (const [name, stats] of Object.entries(bm)) {
          snap.tokenModels[name] = (stats.input || 0) + (stats.output || 0) + (stats.cacheRead || 0);
        }
        for (const r of (statusCache.repos || [])) {
          snap.repos[r.name] = { issues: r.issues || 0, prs: r.prs || 0 };
        }
        for (const a of (statusCache.agents || [])) {
          snap.agents[a.name] = { busy: a.busy === 'working' ? 1 : 0, restarts: a.restarts || 0 };
        }
        sparkTickCount++;
        if (sparkTickCount % SPARK_RECORD_INTERVAL === 0) {
          history.push(snap);
          if (history.length > MAX_HISTORY) history.shift();
        }
        // Persist sparkline every 2 min (~4 recorded points)
        if (sparkTickCount % (SPARK_RECORD_INTERVAL * 4) === 0) {
          try { fs.writeFileSync(SPARKLINE_FILE, JSON.stringify(history)); } catch (_) {}
        }
        resolve(statusCache);
      } catch (e) {
        console.error('JSON parse error:', e.message);
        resolve(statusCache);
      }
    });
  });
}

// Repo data — read from centralized api-collector cache (no additional GH API calls)
const REPO_REFRESH_MS = 60000;
const GITHUB_CACHE_PATH = path.join(METRICS_DIR, 'github-cache.json');
function enrichReposWithActionable() {
  if (!statusCache || !statusCache.repos) return;
  const issues = (actionableCache.issues || {}).items || [];
  const prs = (actionableCache.prs || {}).items || [];
  const eligible = mergeEligibleCache.merge_eligible || [];
  const eligibleNums = new Set(eligible.map(e => `${e.repo}#${e.number}`));
  for (const r of statusCache.repos) {
    r.actionableIssues = issues
      .filter(i => i.repo === r.full)
      .map(i => ({ number: i.number, title: i.title, url: i.url, labels: i.labels || [], author: i.author || '', created_at: i.created_at || '' }));
    r.openPrs = prs
      .filter(p => p.repo === r.full)
      .map(p => ({
        number: p.number, title: p.title, url: p.url,
        labels: p.labels || [], author: p.author || '', created_at: p.created_at || '',
        mergeable: eligibleNums.has(`${r.full}#${p.number}`),
      }));
  }
}
function fetchRepoStatus() {
  try {
    const raw = fs.readFileSync(GITHUB_CACHE_PATH, 'utf8');
    const data = JSON.parse(raw);
    if (statusCache && data.repos) {
      statusCache.repos = data.repos;
      enrichReposWithActionable();
    }
  } catch (_) {}
}

// Serve static files
app.use(express.static(__dirname));

// Git version — cached, refreshed every 5 min
let gitVersionCache = { hash: '?', short: '?', behind: 0, dirty: false, ts: 0 };
const GIT_VERSION_REFRESH_MS = 300000;
function refreshGitVersion() {
  const hiveDir = HIVE_REPO_DIR;
  execFile('git', ['-C', hiveDir, 'rev-parse', 'HEAD'], { timeout: 5000 }, (err, hash) => {
    if (err) return;
    gitVersionCache.hash = hash.trim();
    gitVersionCache.short = hash.trim().slice(0, 7);
    gitVersionCache.ts = Date.now();
    execFile('git', ['-C', hiveDir, 'status', '--porcelain'], { timeout: 5000 }, (e2, status) => {
      if (!e2) gitVersionCache.dirty = status.trim().length > 0;
    });
    execFile('git', ['-C', hiveDir, 'fetch', 'origin', 'main', '--quiet'], { timeout: 10000 }, () => {
      execFile('git', ['-C', hiveDir, 'rev-list', 'HEAD..origin/main', '--count'], { timeout: 5000 }, (e3, count) => {
        if (!e3) gitVersionCache.behind = parseInt(count.trim(), 10) || 0;
      });
    });
  });
}

app.get('/api/version', (_req, res) => res.json(gitVersionCache));

app.get('/api/config', (_req, res) => res.json({
  projectName: PROJECT_NAME,
  primaryRepo: PROJECT_PRIMARY_REPO,
  org: PROJECT_ORG,
  dashboardTitle: DASHBOARD_TITLE,
}));

const BUDGET_IGNORE_FLAG = path.join(METRICS_DIR, 'budget_ignore');
app.get('/api/budget-ignore', (_req, res) => {
  res.json({ ignored: fs.existsSync(BUDGET_IGNORE_FLAG) });
});
app.post('/api/budget-ignore', (req, res) => {
  const { ignored } = req.body || {};
  if (ignored) {
    try { fs.writeFileSync(BUDGET_IGNORE_FLAG, new Date().toISOString()); } catch (_) {}
  } else {
    try { fs.unlinkSync(BUDGET_IGNORE_FLAG); } catch (_) {}
  }
  res.json({ ignored: fs.existsSync(BUDGET_IGNORE_FLAG) });
});

// JSON API
app.get('/api/status', async (_req, res) => {
  const data = statusCache || await fetchStatus();
  res.json(data || { error: 'no data yet' });
});

// History API — downsample to ~120 points for sparklines
app.get('/api/history', (_req, res) => {
  const step = Math.max(1, Math.floor(history.length / 120));
  const sampled = history.filter((_, i) => i % step === 0 || i === history.length - 1);
  res.json(sampled);
});

// Persistent history API — day/week/month trends
app.get('/api/trends', (req, res) => {
  const range = req.query?.range || 'week';
  const now = Date.now();
  const ranges = { day: 86400000, week: 604800000, month: 2592000000 };
  const cutoff = now - (ranges[range] || ranges.week);
  const filtered = persistentHistory.filter(s => s.t >= cutoff);
  // Downsample to ~200 points max
  const step = Math.max(1, Math.floor(filtered.length / 200));
  const sampled = filtered.filter((_, i) => i % step === 0 || i === filtered.length - 1);
  res.json(sampled);
});

// Timeline API — 24h of mode snapshots for the governor timeline strip
const TIMELINE_24H_MS = 24 * 60 * 60 * 1000;
app.get('/api/timeline', (_req, res) => {
  const cutoff = Date.now() - TIMELINE_24H_MS;
  // Combine persistent (15-min) + recent (5s) history, deduped by time
  const combined = [...persistentHistory, ...history]
    .filter(s => s.t >= cutoff)
    .sort((a, b) => a.t - b.t);
  // Downsample to ~200 ticks for the strip
  const MAX_TICKS = 200;
  const step = Math.max(1, Math.floor(combined.length / MAX_TICKS));
  const sampled = combined.filter((_, i) => i % step === 0 || i === combined.length - 1);
  res.json(sampled.map(s => ({ t: s.t, mode: s.govMode || 'unknown' })));
});

// SSE stream
// Tmux pane preview — last N lines of an agent's tmux session
const TMUX_PREVIEW_LINES = 30;
app.get('/api/pane/:agent', (req, res) => {
  const agent = req.params.agent;
  const session = getTmuxSession(agent);
  if (!session) return res.status(400).json({ error: `unknown agent: ${agent}` });
  execFile('tmux', ['capture-pane', '-t', session, '-p', '-S', `-${TMUX_PREVIEW_LINES}`],
    { timeout: 5000 }, (err, stdout) => {
      if (err) return res.status(500).json({ error: err.message });
      res.json({ agent, session, lines: stdout.split('\n').slice(-TMUX_PREVIEW_LINES) });
    });
});

app.get('/api/events', (req, res) => {
  res.writeHead(200, {
    'Content-Type': 'text/event-stream',
    'Cache-Control': 'no-cache',
    'Connection': 'keep-alive',
    'X-Accel-Buffering': 'no',
  });

  const send = () => {
    if (statusCache) {
      res.write(`data: ${JSON.stringify(statusCache)}\n\n`);
    }
  };

  send();
  const interval = setInterval(send, REFRESH_MS);
  req.on('close', () => clearInterval(interval));
});

// Widget download — serves the JSX file directly
app.get('/api/widget', (_req, res) => {
  const widgetFile = path.join(__dirname, 'ubersicht', 'hive-status.widget.jsx');
  if (!fs.existsSync(widgetFile)) {
    return res.status(404).json({ error: 'widget not found', path: widgetFile });
  }
  res.setHeader('Content-Type', 'text/jsx; charset=utf-8');
  res.setHeader('Content-Disposition', 'attachment; filename="hive-status.widget.jsx"');
  fs.createReadStream(widgetFile).pipe(res);
});

// Map dashboard agent names to tmux session names — defaults to agent name
const TMUX_SESSION_OVERRIDES = {};
function getTmuxSession(agent) {
  return TMUX_SESSION_OVERRIDES[agent] || agent;
}

// Control endpoints
app.post('/api/kick/:agent', (req, res) => {
  const agent = req.params.agent;
  const allowed = ENABLED_AGENTS_PLUS_ALL;
  if (!allowed.includes(agent)) {
    return res.status(400).json({ error: `invalid agent: ${agent}` });
  }
  const extraPrompt = (req.body && req.body.prompt) ? req.body.prompt.trim() : '';
  if (extraPrompt && agent !== 'all') {
    const session = getTmuxSession(agent);
    if (!session) {
      return res.status(400).json({ error: `no tmux session for ${agent}` });
    }
    execFile('tmux', ['send-keys', '-t', session, '-l', `OPERATOR DIRECTIVE: ${extraPrompt}`], { timeout: 10000 }, (err) => {
      if (err) return res.status(500).json({ error: err.message });
      const ENTER_COUNT = 3;
      let sent = 0;
      const sendNext = () => {
        if (sent >= ENTER_COUNT) {
          return res.json({ ok: true, output: `Sent custom prompt to ${agent}` });
        }
        sent++;
        execFile('tmux', ['send-keys', '-t', session, 'Enter'], { timeout: 5000 }, sendNext);
      };
      sendNext();
    });
  } else {
    execFile('/usr/local/bin/hive', ['kick', agent], { timeout: 30000 }, (err, stdout) => {
      if (err) return res.status(500).json({ error: err.message });
      res.json({ ok: true, output: stdout.trim() });
    });
  }
});

app.post('/api/switch/:agent/:backend', (req, res) => {
  const { agent, backend } = req.params;
  const allowedAgents = ENABLED_AGENTS;
  const allowedBackends = ['copilot', 'claude', 'gemini', 'goose'];
  if (!allowedAgents.includes(agent)) {
    return res.status(400).json({ error: `invalid agent: ${agent}` });
  }
  if (!allowedBackends.includes(backend)) {
    return res.status(400).json({ error: `invalid backend: ${backend}` });
  }
  // Check if CLI is pinned — reject switch if so
  const switchEnvFile = `${ENV_DIR}/${agent}.env`;
  try {
    const envContent = fs.readFileSync(switchEnvFile, 'utf8');
    const pinned = /^AGENT_CLI_PINNED=true$/m.test(envContent) || /^AGENT_PIN_CLI=true$/m.test(envContent);
    if (pinned) {
      return res.status(400).json({ error: `${agent} CLI is pinned — unpin first` });
    }
  } catch (_) { /* no env file */ }
  // Detect running model from status cache (process-based), not model file
  let currentModel = 'claude-opus-4-6';
  const switchAgentData = (statusCache.agents || []).find(a => a.name === agent);
  if (switchAgentData && switchAgentData.govModel) {
    currentModel = switchAgentData.govModel;
  } else {
    try {
      const mf = path.join(GOVERNOR_STATE_DIR, `model_${agent}`);
      const content = fs.readFileSync(mf, 'utf8');
      const match = content.match(/^MODEL=(.+)$/m);
      if (match) currentModel = match[1];
    } catch (_) { /* use default */ }
  }
  const modelFile = path.join(GOVERNOR_STATE_DIR, `model_${agent}`);
  const newContent = `BACKEND=${backend}\nMODEL=${currentModel}\n`;
  try {
    fs.writeFileSync(modelFile, newContent);
  } catch (e) {
    return res.status(500).json({ error: `failed to write model file: ${e.message}` });
  }
  // Keep backend state file in sync for kick-agents.sh
  try { fs.writeFileSync(`/var/run/agent-backends/${agent}`, backend); } catch (_) {}
  execFile(`${HIVE_REPO_DIR}/bin/kick-agents.sh`, [agent], { timeout: 60000 }, (err, stdout) => {
    if (err) return res.status(500).json({ error: err.message });
    res.json({ ok: true, output: `switched ${agent} backend to ${backend}` });
  });
});

app.post('/api/model/:agent/:model', (req, res) => {
  const { agent, model } = req.params;
  const allowedAgents = ENABLED_AGENTS;
  if (!allowedAgents.includes(agent)) {
    return res.status(400).json({ error: `invalid agent: ${agent}` });
  }
  // Detect running backend from status cache (process-based), not model file
  let currentBackend = 'claude';
  const agentData = (statusCache.agents || []).find(a => a.name === agent);
  if (agentData && agentData.cli && agentData.cli !== '?') {
    currentBackend = agentData.cli;
  } else {
    try {
      const mf2 = path.join(GOVERNOR_STATE_DIR, `model_${agent}`);
      const content = fs.readFileSync(mf2, 'utf8');
      const match = content.match(/^BACKEND=(.+)$/m);
      if (match) currentBackend = match[1];
    } catch (_) { /* use default */ }
  }
  const decodedModel = decodeURIComponent(model);
  // Check if CLI is pinned — if so, keep current backend unless incompatible
  const envFile = `${ENV_DIR}/${agent}.env`;
  let cliPinned = false;
  try {
    const envContent = fs.readFileSync(envFile, 'utf8');
    cliPinned = /^AGENT_CLI_PINNED=true$/m.test(envContent) || /^AGENT_PIN_CLI=true$/m.test(envContent);
  } catch (_) { /* no env file */ }
  if (cliPinned) {
    // Read pinned backend from state file (set by switch endpoint), not stale statusCache
    try {
      const stateBackend = fs.readFileSync(`/var/run/agent-backends/${agent}`, 'utf8').trim();
      if (stateBackend) currentBackend = stateBackend;
    } catch (_) { /* keep statusCache value */ }
  }
  // Model→backend compatibility: auto-switch CLI only if model is incompatible
  // claude CLI: claude-* models only
  // copilot CLI: claude-* and gpt-* models
  const normalized = decodedModel.toLowerCase();
  const isGpt = normalized.startsWith('gpt');
  const isGemini = normalized.startsWith('gemini');
  if (cliPinned) {
    if (isGpt && currentBackend === 'claude') {
      return res.status(400).json({ error: `cannot run GPT model on pinned claude CLI — unpin CLI first or switch CLI to copilot` });
    }
    if (isGemini && currentBackend !== 'gemini') {
      return res.status(400).json({ error: `cannot run Gemini model on pinned ${currentBackend} CLI — unpin CLI first or switch CLI to gemini` });
    }
  } else {
    if (isGpt && currentBackend === 'claude') {
      currentBackend = 'copilot';
    } else if (isGemini && currentBackend !== 'gemini') {
      currentBackend = 'gemini';
    }
  }
  const normalizedModel = normalizeModelForBackend(currentBackend, decodedModel);
  const newContent = `BACKEND=${currentBackend}\nMODEL=${normalizedModel}\n`;
  const modelFile = path.join(GOVERNOR_STATE_DIR, `model_${agent}`);
  try {
    fs.writeFileSync(modelFile, newContent);
  } catch (e) {
    return res.status(500).json({ error: `failed to write model file: ${e.message}` });
  }
  // Keep backend state file in sync for kick-agents.sh
  const BACKEND_STATE_DIR = '/var/run/agent-backends';
  try { fs.writeFileSync(`${BACKEND_STATE_DIR}/${agent}`, currentBackend); } catch (_) {}
  execFile(`${HIVE_REPO_DIR}/bin/kick-agents.sh`, [agent], { timeout: 60000 }, (err, stdout) => {
    if (err) return res.status(500).json({ error: err.message });
    res.json({ ok: true, output: `switched ${agent} model to ${decodedModel} (backend: ${currentBackend})` });
  });
});

// Pause / Resume agent — uses a flag file that the governor respects
const GOVERNOR_CADENCE_DIR = '/var/run/kick-governor';

// Cadence matrix (seconds) — mirrors kick-governor.sh defaults.
// 0 means off in that mode (governor rule — agent doesn't run).
const CADENCE_MATRIX = {
  scanner:    { surge: 900, busy: 900,  quiet: 900,  idle: 900  },
  'ci-maintainer':   { surge: 0,   busy: 3600, quiet: 2700, idle: 900  },
  architect:  { surge: 0,   busy: 0,    quiet: 0,    idle: 7200 },
  outreach:   { surge: 0,   busy: 0,    quiet: 0,    idle: 7200 },
  supervisor: { surge: 300, busy: 600,  quiet: 900,  idle: 1800 },
};

const SEC_TO_LABEL = (s) => {
  if (s <= 0) return 'off';
  if (s < 60) return `${s}s`;
  if (s < 3600) return `${s / 60}min`;
  return `${s / 3600}h`;
};

function lookupCadenceForAgent(agent) {
  const modeFile = path.join(GOVERNOR_CADENCE_DIR, 'mode');
  let mode = 'busy';
  try { if (fs.existsSync(modeFile)) mode = fs.readFileSync(modeFile, 'utf8').trim(); } catch (_) {}
  const agentMatrix = CADENCE_MATRIX[agent];
  if (!agentMatrix) return '15min';
  const secs = agentMatrix[mode] || 0;
  return SEC_TO_LABEL(secs);
}

app.post('/api/pause/:agent', (req, res) => {
  const agent = req.params.agent;
  const allowed = ENABLED_AGENTS;
  if (!allowed.includes(agent)) {
    return res.status(400).json({ error: `cannot pause ${agent}` });
  }
  const pauseFlag = path.join(GOVERNOR_CADENCE_DIR, `paused_${agent}`);
  const operatorFlag = path.join(GOVERNOR_CADENCE_DIR, `operator_paused_${agent}`);
  try {
    fs.writeFileSync(pauseFlag, new Date().toISOString());
    fs.writeFileSync(operatorFlag, new Date().toISOString());
    fs.writeFileSync(path.join(GOVERNOR_CADENCE_DIR, `cadence_${agent}`), 'paused');
    // Clear operator-resume override so governor can re-pause normally
    const resumeOverride = path.join(GOVERNOR_CADENCE_DIR, `operator_resumed_${agent}`);
    try { if (fs.existsSync(resumeOverride)) fs.unlinkSync(resumeOverride); } catch (_) {}
  } catch (e) {
    return res.status(500).json({ error: `failed to write pause flag: ${e.message}` });
  }
  // Only send Esc if agent is actively working — Esc on idle Claude exits the program.
  const agentStatus = (statusCache?.agents || []).find(a => a.name === agent);
  const isWorking = agentStatus?.busy === 'working';
  if (isWorking) {
    try {
      execSync(`tmux send-keys -t ${shellQuote(agent)} Escape`, { timeout: 5000 });
    } catch (_) { /* session may not exist */ }
  }
  // Type placeholder text (no Enter) so operator sees status in the tmux pane.
  const PAUSE_TYPE_DELAY_MS = 500;
  setTimeout(() => {
    try {
      execSync(`tmux send-keys -t ${shellQuote(agent)} C-u`, { timeout: 5000 });
    } catch (_) { /* ignore */ }
    try {
      execSync(`tmux send-keys -t ${shellQuote(agent)} -l 'agent is paused'`, { timeout: 5000 });
    } catch (_) { /* ignore */ }
    res.json({ ok: true, output: `${agent} paused (interrupted: ${isWorking})` });
  }, PAUSE_TYPE_DELAY_MS);
});

app.post('/api/resume/:agent', (req, res) => {
  const agent = req.params.agent;
  const allowed = ENABLED_AGENTS;
  if (!allowed.includes(agent)) {
    return res.status(400).json({ error: `cannot resume ${agent}` });
  }
  const pauseFlag = path.join(GOVERNOR_CADENCE_DIR, `paused_${agent}`);
  const operatorFlag = path.join(GOVERNOR_CADENCE_DIR, `operator_paused_${agent}`);
  const cadenceFlag = path.join(GOVERNOR_CADENCE_DIR, `cadence_${agent}`);
  const wasPausedFlag = path.join(GOVERNOR_CADENCE_DIR, `was_paused_${agent}`);
  try {
    if (fs.existsSync(pauseFlag)) fs.unlinkSync(pauseFlag);
    if (fs.existsSync(operatorFlag)) fs.unlinkSync(operatorFlag);
    if (fs.existsSync(wasPausedFlag)) fs.unlinkSync(wasPausedFlag);
    const cadencePausedFlag = path.join(GOVERNOR_CADENCE_DIR, `cadence_paused_${agent}`);
    if (fs.existsSync(cadencePausedFlag)) fs.unlinkSync(cadencePausedFlag);
    // Tell governor not to immediately re-pause if cadence is 0 in current mode
    const operatorResumedFlag = path.join(GOVERNOR_CADENCE_DIR, `operator_resumed_${agent}`);
    fs.writeFileSync(operatorResumedFlag, new Date().toISOString());
    const cadenceForMode = lookupCadenceForAgent(agent);
    // When cadence is "paused" (0 in current mode), write "running" so the
    // dashboard doesn't show "paused" in the interval/next-run fields while
    // the agent is actively resumed and working.
    fs.writeFileSync(cadenceFlag, cadenceForMode === 'paused' ? 'on demand' : cadenceForMode);
  } catch (e) {
    return res.status(500).json({ error: `failed to remove pause flag: ${e.message}` });
  }
  // Clear "agent is paused" placeholder text, then kick.
  try {
    execSync(`tmux send-keys -t ${shellQuote(agent)} C-u`, { timeout: 5000 });
  } catch (_) { /* session may not exist */ }
  execFile('/usr/local/bin/kick-agents.sh', [agent], { timeout: 30000 }, (kickErr) => {
    if (kickErr) console.error(`resume kick error for ${agent}:`, kickErr.message);
  });
  res.json({ ok: true, output: `${agent} resumed` });
});

// Pin / Unpin — supports granular pinning (cli, model, or both)
// POST /api/pin/:agent           — pin both (legacy)
// POST /api/pin/:agent/cli       — pin backend only
// POST /api/pin/:agent/model     — pin model only
// POST /api/unpin/:agent         — unpin all
// POST /api/unpin/:agent/cli     — unpin backend only
// POST /api/unpin/:agent/model   — unpin model only
const PIN_ALLOWED = [...ENABLED_AGENTS];
const ENV_DIR = '/etc/hive';

function setEnvFlag(agent, flag, value) {
  const envFile = `${ENV_DIR}/${agent}.env`;
  writeEnvVar(envFile, flag, value);
}

function removeEnvFlag(agent, flag) {
  const envFile = `${ENV_DIR}/${agent}.env`;
  removeEnvVar(envFile, flag);
}

app.post('/api/pin/:agent{/:dimension}', (req, res) => {
  const { agent, dimension } = req.params;
  if (!PIN_ALLOWED.includes(agent)) {
    return res.status(400).json({ error: `cannot pin ${agent}` });
  }
  try {
    if (!dimension || dimension === 'both') {
      setEnvFlag(agent, 'AGENT_CLI_PINNED', 'true');
      const lockFile = path.join(GOVERNOR_STATE_DIR, `model_lock_${agent}`);
      try { const { execSync: es } = require('child_process'); es(`sudo touch ${shellQuote(lockFile)}`); } catch (_) {}
      // Snapshot current backend to state file
      const pinBothData = (statusCache.agents || []).find(a => a.name === agent);
      if (pinBothData && pinBothData.cli && pinBothData.cli !== '?') {
        try { fs.writeFileSync(`/var/run/agent-backends/${agent}`, pinBothData.cli); } catch (_) {}
      }
      res.json({ ok: true, output: `${agent} pinned (both cli+model)` });
    } else if (dimension === 'cli') {
      setEnvFlag(agent, 'AGENT_PIN_CLI', 'true');
      // Snapshot current backend to state file so model endpoint reads the correct pinned value
      const pinAgentData = (statusCache.agents || []).find(a => a.name === agent);
      if (pinAgentData && pinAgentData.cli && pinAgentData.cli !== '?') {
        try { fs.writeFileSync(`/var/run/agent-backends/${agent}`, pinAgentData.cli); } catch (_) {}
      }
      res.json({ ok: true, output: `${agent} cli pinned` });
    } else if (dimension === 'model') {
      setEnvFlag(agent, 'AGENT_PIN_MODEL', 'true');
      res.json({ ok: true, output: `${agent} model pinned` });
    } else {
      res.status(400).json({ error: `invalid dimension: ${dimension} (valid: cli, model, both)` });
    }
  } catch (e) {
    res.status(500).json({ error: e.message });
  }
});

app.post('/api/unpin/:agent{/:dimension}', (req, res) => {
  const { agent, dimension } = req.params;
  if (!PIN_ALLOWED.includes(agent)) {
    return res.status(400).json({ error: `cannot unpin ${agent}` });
  }
  try {
    if (!dimension || dimension === 'both') {
      removeEnvFlag(agent, 'AGENT_CLI_PINNED');
      removeEnvFlag(agent, 'AGENT_PIN_CLI');
      removeEnvFlag(agent, 'AGENT_PIN_MODEL');
      const lockFile = path.join(GOVERNOR_STATE_DIR, `model_lock_${agent}`);
      try { const { execSync: es } = require('child_process'); es(`sudo rm -f ${shellQuote(lockFile)}`); } catch (_) {}
      res.json({ ok: true, output: `${agent} unpinned (all)` });
    } else if (dimension === 'cli') {
      removeEnvFlag(agent, 'AGENT_PIN_CLI');
      const envFile = `${ENV_DIR}/${agent}.env`;
      const hadLegacy = fs.existsSync(envFile) && /^AGENT_CLI_PINNED=true$/m.test(fs.readFileSync(envFile, 'utf8'));
      removeEnvFlag(agent, 'AGENT_CLI_PINNED');
      if (hadLegacy) setEnvFlag(agent, 'AGENT_PIN_MODEL', 'true');
      res.json({ ok: true, output: `${agent} cli unpinned` });
    } else if (dimension === 'model') {
      removeEnvFlag(agent, 'AGENT_PIN_MODEL');
      const envFile = `${ENV_DIR}/${agent}.env`;
      const hadLegacy = fs.existsSync(envFile) && /^AGENT_CLI_PINNED=true$/m.test(fs.readFileSync(envFile, 'utf8'));
      removeEnvFlag(agent, 'AGENT_CLI_PINNED');
      if (hadLegacy) setEnvFlag(agent, 'AGENT_PIN_CLI', 'true');
      res.json({ ok: true, output: `${agent} model unpinned` });
    } else {
      res.status(400).json({ error: `invalid dimension: ${dimension} (valid: cli, model, both)` });
    }
  } catch (e) {
    res.status(500).json({ error: e.message });
  }
});

// Restart agent — kill tmux session so hive@.service respawns it
app.post('/api/restart/:agent', (req, res) => {
  const agent = req.params.agent;
  const allowed = ENABLED_AGENTS;
  if (!allowed.includes(agent)) {
    return res.status(400).json({ error: `invalid agent: ${agent}` });
  }
  const session = getTmuxSession(agent);
  if (!session) {
    return res.status(400).json({ error: `no tmux session mapped for ${agent}` });
  }
  execFile('tmux', ['kill-session', '-t', session], { timeout: 10000 }, (err) => {
    if (err) return res.status(500).json({ error: `tmux kill-session failed: ${err.message}` });
    res.json({ ok: true, output: `${agent} session killed — supervisor will respawn` });
  });
});

// Reset restart counter for an agent
app.post('/api/reset-restarts/:agent', (req, res) => {
  const agent = req.params.agent;
  const allowed = ENABLED_AGENTS;
  if (!allowed.includes(agent)) {
    return res.status(400).json({ error: `invalid agent: ${agent}` });
  }
  const restartFile = path.join(GOVERNOR_STATE_DIR, `restarts_${agent}`);
  try {
    if (fs.existsSync(restartFile)) {
      const { execSync } = require('child_process');
      execSync(`sudo truncate -s 0 ${shellQuote(restartFile)}`);
    }
    if (statusCache && statusCache.agents) {
      const entry = statusCache.agents.find(a => a.name === agent);
      if (entry) entry.restarts = 0;
    }
    res.json({ ok: true, output: `${agent} restart counter reset` });
  } catch (e) {
    res.status(500).json({ error: `failed to reset: ${e.message}` });
  }
});

// Token usage
app.get('/api/tokens', (_req, res) => {
  res.json(tokenCache || { error: 'no data yet' });
});

// Per-issue token cost data — produced by bin/token-collector.sh
app.get('/api/issue-costs', (_req, res) => {
  const costsFile = path.join(METRICS_DIR, 'issue-costs.json');
  try {
    if (fs.existsSync(costsFile)) {
      const raw = fs.readFileSync(costsFile, 'utf8');
      const data = JSON.parse(raw);
      return res.json(data);
    }
    res.json([]);
  } catch (_) {
    res.json([]);
  }
});

// Model advisor — reads governor state files
const GOVERNOR_STATE_DIR = '/var/run/kick-governor';
app.get('/api/model-advisor', (_req, res) => {
  const agents = ['scanner', 'ci-maintainer', 'architect', 'outreach', 'supervisor'];
  const result = { mode: 'unknown', budget: {}, agents: [] };

  try {
    const modeFile = path.join(GOVERNOR_STATE_DIR, 'mode');
    if (fs.existsSync(modeFile)) result.mode = fs.readFileSync(modeFile, 'utf8').trim();
  } catch (_) {}

  try {
    const budgetFile = path.join(GOVERNOR_STATE_DIR, 'budget_state');
    if (fs.existsSync(budgetFile)) {
      const lines = fs.readFileSync(budgetFile, 'utf8').trim().split('\n');
      for (const line of lines) {
        const [k, v] = line.split('=');
        if (k && v) result.budget[k] = isNaN(v) ? v : Number(v);
      }
    }
  } catch (_) {}

  for (const agent of agents) {
    const entry = { name: agent, backend: 'unknown', model: 'unknown', costWeight: 0, reason: '' };
    try {
      const mf = path.join(GOVERNOR_STATE_DIR, `model_${agent}`);
      if (fs.existsSync(mf)) {
        const lines = fs.readFileSync(mf, 'utf8').trim().split('\n');
        for (const line of lines) {
          const [k, v] = line.split('=');
          if (k === 'BACKEND') entry.backend = v;
          else if (k === 'MODEL') entry.model = v;
          else if (k === 'COST_WEIGHT') entry.costWeight = Number(v);
          else if (k === 'REASON') entry.reason = v;
          else if (k === 'PREV_BACKEND' && v) entry.prevBackend = v;
          else if (k === 'PREV_MODEL' && v) entry.prevModel = v;
        }
        entry.changed = (entry.prevBackend && entry.prevBackend !== entry.backend) ||
                         (entry.prevModel && entry.prevModel !== entry.model);
      }
    } catch (_) {}

    try {
      const cf = path.join(GOVERNOR_STATE_DIR, `cadence_${agent}`);
      if (fs.existsSync(cf)) entry.cadence = fs.readFileSync(cf, 'utf8').trim();
    } catch (_) {}

    try {
      const pf = path.join(GOVERNOR_STATE_DIR, `paused_${agent}`);
      const opf = path.join(GOVERNOR_STATE_DIR, `operator_paused_${agent}`);
      if (fs.existsSync(pf) || fs.existsSync(opf)) entry.paused = true;
    } catch (_) {}

    result.agents.push(entry);
  }
  res.json(result);
});

// GitHub auth health
app.get('/api/gh-auth', (_req, res) => {
  res.json({ ok: ghAuthOk, lastChecked: ghAuthLastChecked });
});

// GitHub API rate limit alerts
app.get('/api/gh-rate-limits', (_req, res) => {
  res.json(ghRateLimitsCache || { alerts: [] });
});

// Comprehensive exec summaries (task + progress + results)
app.get('/api/summaries', (req, res) => {
  execFile(path.join(__dirname, 'agent-summaries.sh'), [], { timeout: 10000 }, (err, stdout) => {
    if (err) {
      return res.json({ summaries: {} });
    }
    try {
      const data = JSON.parse(stdout.trim());
      res.json(data);
    } catch (e) {
      res.json({ summaries: {} });
    }
  });
});

// ── Configuration Dialog API ──────────────���──────────────────────────────────
const GOVERNOR_ENV_PATH = '/etc/hive/governor.env';

// Security: validate agent names and env keys to prevent injection
const VALID_AGENT_NAME = /^[a-z][a-z0-9_-]{0,30}$/;
const VALID_ENV_KEY = /^[A-Z_][A-Z0-9_]{0,60}$/;

function validateAgentName(name, res) {
  if (!VALID_AGENT_NAME.test(name) || !ENABLED_AGENTS.includes(name)) {
    res.status(400).json({ error: 'invalid or unknown agent: ' + name });
    return false;
  }
  return true;
}

function shellQuote(s) {
  return "'" + s.replace(/'/g, "'\\''" ) + "'";
}

function secureCompare(a, b) {
  const left = Buffer.from(String(a || ''));
  const right = Buffer.from(String(b || ''));
  return left.length > 0 && left.length === right.length && crypto.timingSafeEqual(left, right);
}

function bearerMatchesToken(headerValue, token) {
  const value = String(headerValue || '').trim();
  return secureCompare(value, `Bearer ${token}`) || secureCompare(value, token);
}

function requireLegacyOwnerRole(req, res) {
  const token = String(LEGACY_DASHBOARD_AUTH_TOKEN || '').trim();
  const role = String(req.get('X-Hive-Role') || '').trim().toLowerCase();
  const proxyProof = req.get('X-Hive-Proxy-Auth');
  const internal = req.get('X-Hive-Internal');
  const bearer = req.get('Authorization');

  if (token && (bearerMatchesToken(bearer, token) || secureCompare(internal, token) || (role === 'owner' && secureCompare(proxyProof, token)))) {
    return true;
  }

  res.status(403).json({ error: 'owner access required' });
  return false;
}

function parseEnvFile(filePath) {
  if (!fs.existsSync(filePath)) return {};
  const content = fs.readFileSync(filePath, 'utf8');
  const vars = {};
  for (const line of content.split('\n')) {
    const match = line.match(/^([A-Z_][A-Z0-9_]*)=(.*)/);
    if (match) vars[match[1]] = match[2].replace(/^["']|["']$/g, '');
  }
  return vars;
}

function writeEnvVar(filePath, key, value) {
  if (!VALID_ENV_KEY.test(key)) throw new Error(`invalid env key: ${key}`);
  const content = fs.existsSync(filePath) ? fs.readFileSync(filePath, 'utf8') : '';
  const escapedKey = key.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
  const regex = new RegExp(`^${escapedKey}=.*$`, 'm');
  let updated;
  if (regex.test(content)) {
    updated = content.replace(regex, `${key}=${value}`);
  } else {
    updated = content.trimEnd() + `\n${key}=${value}\n`;
  }
  const tmp = `/tmp/hive-env-${process.pid}-${Date.now()}`;
  fs.writeFileSync(tmp, updated, { mode: 0o644 });
  execSync(`sudo mv ${shellQuote(tmp)} ${shellQuote(filePath)}`);
}

function removeEnvVar(filePath, key) {
  if (!VALID_ENV_KEY.test(key)) throw new Error(`invalid env key: ${key}`);
  if (!fs.existsSync(filePath)) return;
  const content = fs.readFileSync(filePath, 'utf8');
  const escapedKey = key.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
  const updated = content.replace(new RegExp(`^${escapedKey}=.*\n?`, 'gm'), '');
  const tmp = `/tmp/hive-env-${process.pid}-${Date.now()}`;
  fs.writeFileSync(tmp, updated, { mode: 0o644 });
  execSync(`sudo mv ${shellQuote(tmp)} ${shellQuote(filePath)}`);
}

function deriveCli(launchCmd) {
  if (/copilot/i.test(launchCmd)) return 'copilot';
  if (/claude/i.test(launchCmd)) return 'claude';
  if (/aider/i.test(launchCmd)) return 'aider';
  return 'claude';
}

const GH_WRAPPER_PATH = '/usr/local/bin/gh';
const RESTRICTIONS_DIR = process.env.HIVE_RESTRICTIONS_DIR || '/etc/hive/restrictions';
const STATS_DIR = '/etc/hive/stats';

// ── Per-agent configurable stats ─────────────────────────────────────────────
const STAT_SOURCES = {
  agentMetrics: {
    label: 'Agent Metrics',
    fields: ['coverage', 'coverageTarget', 'stars', 'forks', 'contributors', 'adopters', 'acmm', 'outreachOpen', 'outreachMerged', 'prs', 'closed'],
  },
  health: {
    label: 'Health Checks',
    fields: ['ci', 'brew', 'helm', 'nightly', 'nightlyCompliance', 'nightlyDashboard', 'nightlyGhaw', 'nightlyPlaywright', 'nightlyRel', 'weeklyRel', 'deploy_vllm_d', 'deploy_pok_prod', 'hourly', 'snapshot'],
  },
  tokens: {
    label: 'Token Usage',
    fields: ['input', 'output', 'cacheRead', 'sessions', 'messages', 'avgPerSession'],
  },
  status: {
    label: 'Hive Status',
    fields: ['actionableCount', 'openPrCount', 'mergeableCount'],
  },
};

const STAT_STYLES = ['number', 'dot', 'pct', 'pct-bar', 'spark'];

function getDefaultStats(agentName) {
  const defaults = {
    scanner: [
      { key: 'actionable', label: 'Actionable', source: 'status', field: 'actionableCount', style: 'spark', trendField: 'actionable' },
      { key: 'openPrs', label: 'Open PRs', source: 'status', field: 'openPrCount', style: 'spark', trendField: 'openPrs' },
      { key: 'mergeable', label: 'Mergeable', source: 'status', field: 'mergeableCount', style: 'spark', trendField: 'mergeable' },
    ],
    'ci-maintainer': [
      { key: 'coverage', label: 'Coverage', source: 'agentMetrics', field: 'coverage', style: 'pct-bar', target: 91 },
      { key: 'brew', label: 'Brew', source: 'health', field: 'brew', style: 'dot' },
      { key: 'helm', label: 'Helm', source: 'health', field: 'helm', style: 'dot' },
      { key: 'ci', label: 'CI', source: 'health', field: 'ci', style: 'pct' },
      { key: 'weekly', label: 'Weekly', source: 'health', field: 'weekly', style: 'dot' },
      { key: 'nightly', label: 'Nightly Tests', source: 'health', field: 'nightly', style: 'dot' },
      { key: 'nightlyCompliance', label: 'Compliance', source: 'health', field: 'nightlyCompliance', style: 'dot' },
      { key: 'nightlyDashboard', label: 'Dashboard', source: 'health', field: 'nightlyDashboard', style: 'dot' },
      { key: 'nightlyGhaw', label: 'gh-aw', source: 'health', field: 'nightlyGhaw', style: 'dot' },
      { key: 'nightlyPlaywright', label: 'Playwright', source: 'health', field: 'nightlyPlaywright', style: 'dot' },
      { key: 'nightlyRel', label: 'Nightly Rel', source: 'health', field: 'nightlyRel', style: 'dot' },
      { key: 'weeklyRel', label: 'Weekly Rel', source: 'health', field: 'weeklyRel', style: 'dot' },
      { key: 'deploy_vllm_d', label: 'vLLM-d', source: 'health', field: 'deploy_vllm_d', style: 'dot' },
      { key: 'deploy_pok_prod', label: 'PokProd', source: 'health', field: 'deploy_pok_prod', style: 'dot' },
      { key: 'snapshot', label: 'Snapshot', source: 'health', field: 'snapshot', style: 'dot' },
    ],
    outreach: [
      { key: 'stars', label: 'Stars', source: 'agentMetrics', field: 'stars', style: 'spark', trendField: 'stars', icon: '⭐' },
      { key: 'forks', label: 'Forks', source: 'agentMetrics', field: 'forks', style: 'number', icon: '🍴' },
      { key: 'contributors', label: 'Contributors', source: 'agentMetrics', field: 'contributors', style: 'number', icon: '👥' },
      { key: 'adopters', label: 'Adopters', source: 'agentMetrics', field: 'adopters', style: 'number' },
      { key: 'acmm', label: 'ACMM', source: 'agentMetrics', field: 'acmm', style: 'number' },
      { key: 'outreachOpen', label: 'Open PRs', source: 'agentMetrics', field: 'outreachOpen', style: 'spark', trendField: 'outreachOpen' },
      { key: 'outreachMerged', label: 'Merged PRs', source: 'agentMetrics', field: 'outreachMerged', style: 'spark', trendField: 'outreachMerged' },
    ],
    architect: [
      { key: 'prs', label: 'PRs', source: 'agentMetrics', field: 'prs', style: 'number' },
      { key: 'closed', label: 'Closed', source: 'agentMetrics', field: 'closed', style: 'number' },
    ],
  };
  return defaults[agentName] || [];
}

function readAgentStats(agentId) {
  try {
    const filePath = path.join(STATS_DIR, `${agentId}.json`);
    return JSON.parse(fs.readFileSync(filePath, 'utf8'));
  } catch (_) { return null; }
}

function writeAgentStats(agentId, data) {
  if (!fs.existsSync(STATS_DIR)) {
    execSync(`sudo mkdir -p ${shellQuote(STATS_DIR)} && sudo chown dev:dev ${shellQuote(STATS_DIR)}`);
  }
  const filePath = path.join(STATS_DIR, `${agentId}.json`);
  fs.writeFileSync(filePath, JSON.stringify(data, null, 2) + '\n');
}
let _ghWrapperRestrictions = null;
let _ghWrapperMtime = 0;

function parseGhWrapperRestrictions() {
  try {
    const stat = fs.statSync(GH_WRAPPER_PATH);
    if (_ghWrapperRestrictions && stat.mtimeMs === _ghWrapperMtime) return _ghWrapperRestrictions;
    const src = fs.readFileSync(GH_WRAPPER_PATH, 'utf8');
    const rules = [];
    if (/BLOCKED.*gh.*issue.*list/i.test(src)) rules.push({ pattern: 'gh issue list*', reason: 'Use /var/run/hive-metrics/actionable.json', source: 'global' });
    if (/BLOCKED.*gh.*pr.*list/i.test(src)) rules.push({ pattern: 'gh pr list*', reason: 'Use /var/run/hive-metrics/actionable.json', source: 'global' });
    if (/BLOCKED.*gh.*api.*issue.*listing/i.test(src)) rules.push({ pattern: 'gh api repos/*/issues*', reason: 'Use /var/run/hive-metrics/actionable.json', source: 'global' });
    if (/BLOCKED.*gh.*search/i.test(src)) rules.push({ pattern: 'gh search*', reason: 'Enumeration disabled', source: 'global' });
    _ghWrapperRestrictions = rules;
    _ghWrapperMtime = stat.mtimeMs;
    return rules;
  } catch (_) { return []; }
}

function parsePolicyRestrictions(agentName) {
  const rules = [];
  try {
    const policyPath = `${ENV_DIR}/${agentName}-CLAUDE.md`;
    const src = fs.readFileSync(policyPath, 'utf8');
    const lines = src.split('\n');
    for (const line of lines) {
      const trimmed = line.replace(/^\*+\s*/, '').trim();
      if (!trimmed) continue;
      if (/^(NEVER|DO NOT|MUST NOT|SHALL NOT)\b/i.test(trimmed) || /HARD RULE/i.test(trimmed)) {
        const MAX_RULE_LEN = 200;
        const text = trimmed.length > MAX_RULE_LEN ? trimmed.slice(0, MAX_RULE_LEN) + '...' : trimmed;
        rules.push({ pattern: text, reason: '', source: 'policy' });
      }
    }
  } catch (_) { /* policy file may not exist */ }
  return rules;
}

function readAgentRestrictions(agentId) {
  try {
    const filePath = path.join(RESTRICTIONS_DIR, `${agentId}.json`);
    return JSON.parse(fs.readFileSync(filePath, 'utf8'));
  } catch (_) { return { rules: [] }; }
}

function writeAgentRestrictions(agentId, data) {
  if (!fs.existsSync(RESTRICTIONS_DIR)) {
    execSync(`sudo mkdir -p ${shellQuote(RESTRICTIONS_DIR)} && sudo chown dev:dev ${shellQuote(RESTRICTIONS_DIR)}`);
  }
  const filePath = path.join(RESTRICTIONS_DIR, `${agentId}.json`);
  fs.writeFileSync(filePath, JSON.stringify(data, null, 2) + '\n');
}

function getAgentRestrictions(agentName) {
  const agentFile = readAgentRestrictions(agentName);
  const agentRules = (agentFile.rules || []).map((r) => ({ ...r, source: 'agent' }));
  const globalRules = parseGhWrapperRestrictions();
  const policyRules = parsePolicyRestrictions(agentName);
  return { agent: agentRules, global: globalRules, policy: policyRules };
}

app.get('/api/config/agent/:name', (req, res) => {
  const { name } = req.params;
  if (!ENABLED_AGENTS.includes(name)) {
    return res.status(404).json({ error: `unknown agent: ${name}` });
  }
  try {
    const agentEnv = parseEnvFile(`${ENV_DIR}/${name}.env`);
    const govEnv = parseEnvFile(GOVERNOR_ENV_PATH);
    const upper = name.toUpperCase().replace(/-/g, '_');

    const launchCmd = agentEnv.AGENT_LAUNCH_CMD || '';
    const currentMode = (statusCache && statusCache.governor ? statusCache.governor.mode : 'busy').toUpperCase();
    const modeModelRaw = govEnv[`MODEL_${currentMode}_${upper}`] || '';
    const modeModel = modeModelRaw.includes(':') ? modeModelRaw.split(':')[1] : modeModelRaw;
    const modelMatch = launchCmd.match(/--model\s+(\S+)/);
    const general = {
      launchCmd,
      displayName: agentEnv.AGENT_DISPLAY_NAME || '',
      cliPinned: agentEnv.AGENT_CLI_PINNED === 'true' || agentEnv.AGENT_PIN_CLI === 'true',
      cliPinValue: agentEnv.AGENT_CLI_PIN_VALUE || agentEnv.AGENT_CLI || deriveCli(launchCmd),
      staleTimeout: parseInt(agentEnv.AGENT_STALE_TIMEOUT_SEC || agentEnv.AGENT_STALE_MAX_SEC || '1200', 10),
      restartStrategy: agentEnv.AGENT_RESTART_STRATEGY || 'immediate',
      model: modeModel || (modelMatch ? modelMatch[1] : ''),
    };

    const cadences = {
      surge: parseInt(govEnv[`CADENCE_${upper}_SURGE_SEC`] || String((CADENCE_MATRIX[name] || {}).surge || 0), 10),
      busy: parseInt(govEnv[`CADENCE_${upper}_BUSY_SEC`] || String((CADENCE_MATRIX[name] || {}).busy || 0), 10),
      quiet: parseInt(govEnv[`CADENCE_${upper}_QUIET_SEC`] || String((CADENCE_MATRIX[name] || {}).quiet || 0), 10),
      idle: parseInt(govEnv[`CADENCE_${upper}_IDLE_SEC`] || String((CADENCE_MATRIX[name] || {}).idle || 0), 10),
    };

    const models = {
      surge: govEnv[`MODEL_${upper}_SURGE`] || '',
      busy: govEnv[`MODEL_${upper}_BUSY`] || '',
      quiet: govEnv[`MODEL_${upper}_QUIET`] || '',
      idle: govEnv[`MODEL_${upper}_IDLE`] || '',
    };

    const pipeline = {};
    for (const stage of ['resolve-beads', 'track-prs', 'stale-check', 'repo-scan', 'coverage-gate', 'prompt-compose', 'budget-check', 'api-collect', 'final-compose']) {
      const key = `PIPELINE_SKIP_${stage.replace(/-/g, '_').toUpperCase()}`;
      pipeline[stage] = agentEnv[key] !== 'true';
    }

    const hooks = {
      preKick: agentEnv.PRE_KICK_HOOKS ? agentEnv.PRE_KICK_HOOKS.split(',').filter(Boolean) : [],
      postIdle: agentEnv.POST_IDLE_HOOKS ? agentEnv.POST_IDLE_HOOKS.split(',').filter(Boolean) : [],
    };

    const restrictions = getAgentRestrictions(name);

    const statsFile = readAgentStats(name);
    const stats = statsFile ? statsFile.stats : getDefaultStats(name);

    let prompt = '';
    try {
      const promptFile = path.join(METRICS_DIR, `last_prompt_${name}`);
      prompt = fs.readFileSync(promptFile, 'utf8');
    } catch (_) {
      prompt = `(awaiting next kick — the full expanded prompt will appear here after the governor kicks ${name})`;
    }

    res.json({ general, cadences, models, pipeline, hooks, restrictions, stats, prompt });
  } catch (err) {
    res.status(500).json({ error: err.message });
  }
});

app.put('/api/config/agent/:name/general', (req, res) => {
  const { name } = req.params;
  if (!validateAgentName(name, res)) return;
  const envFile = `${ENV_DIR}/${name}.env`;
  try {
    const { launchCmd, cliPinned, cliPinValue, staleTimeout, restartStrategy, model, displayName } = req.body;
    if (displayName !== undefined) writeEnvVar(envFile, 'AGENT_DISPLAY_NAME', displayName);
    if (launchCmd !== undefined) writeEnvVar(envFile, 'AGENT_LAUNCH_CMD', launchCmd);
    if (cliPinned !== undefined) writeEnvVar(envFile, 'AGENT_CLI_PINNED', String(cliPinned));
    if (cliPinValue !== undefined) writeEnvVar(envFile, 'AGENT_CLI_PIN_VALUE', cliPinValue);
    if (staleTimeout !== undefined) writeEnvVar(envFile, 'AGENT_STALE_TIMEOUT_SEC', String(staleTimeout));
    if (restartStrategy !== undefined) writeEnvVar(envFile, 'AGENT_RESTART_STRATEGY', restartStrategy);
    if (model !== undefined) {
      const currentCmd = parseEnvFile(envFile).AGENT_LAUNCH_CMD || '';
      const updatedCmd = currentCmd.includes('--model')
        ? currentCmd.replace(/--model\s+\S+/, `--model ${model}`)
        : `${currentCmd} --model ${model}`;
      writeEnvVar(envFile, 'AGENT_LAUNCH_CMD', updatedCmd.trim());
    }
    res.json({ ok: true });
  } catch (err) {
    res.status(500).json({ error: err.message });
  }
});

app.put('/api/config/agent/:name/cadences', (req, res) => {
  const { name } = req.params;
  if (!validateAgentName(name, res)) return;
  const upper = name.toUpperCase().replace(/-/g, '_');
  try {
    const { surge, busy, quiet, idle } = req.body;
    if (surge !== undefined) writeEnvVar(GOVERNOR_ENV_PATH, `CADENCE_${upper}_SURGE_SEC`, String(surge));
    if (busy !== undefined) writeEnvVar(GOVERNOR_ENV_PATH, `CADENCE_${upper}_BUSY_SEC`, String(busy));
    if (quiet !== undefined) writeEnvVar(GOVERNOR_ENV_PATH, `CADENCE_${upper}_QUIET_SEC`, String(quiet));
    if (idle !== undefined) writeEnvVar(GOVERNOR_ENV_PATH, `CADENCE_${upper}_IDLE_SEC`, String(idle));
    res.json({ ok: true });
  } catch (err) {
    res.status(500).json({ error: err.message });
  }
});

app.put('/api/config/agent/:name/models', (req, res) => {
  const { name } = req.params;
  if (!validateAgentName(name, res)) return;
  const upper = name.toUpperCase().replace(/-/g, '_');
  try {
    const { surge, busy, quiet, idle } = req.body;
    if (surge !== undefined) writeEnvVar(GOVERNOR_ENV_PATH, `MODEL_${upper}_SURGE`, surge);
    if (busy !== undefined) writeEnvVar(GOVERNOR_ENV_PATH, `MODEL_${upper}_BUSY`, busy);
    if (quiet !== undefined) writeEnvVar(GOVERNOR_ENV_PATH, `MODEL_${upper}_QUIET`, quiet);
    if (idle !== undefined) writeEnvVar(GOVERNOR_ENV_PATH, `MODEL_${upper}_IDLE`, idle);
    res.json({ ok: true });
  } catch (err) {
    res.status(500).json({ error: err.message });
  }
});

app.put('/api/config/agent/:name/pipeline', (req, res) => {
  const { name } = req.params;
  if (!validateAgentName(name, res)) return;
  const envFile = `${ENV_DIR}/${name}.env`;
  try {
    for (const [stage, enabled] of Object.entries(req.body)) {
      const key = `PIPELINE_SKIP_${stage.replace(/-/g, '_').toUpperCase()}`;
      if (enabled === false) {
        writeEnvVar(envFile, key, 'true');
      } else {
        removeEnvVar(envFile, key);
      }
    }
    res.json({ ok: true });
  } catch (err) {
    res.status(500).json({ error: err.message });
  }
});

app.put('/api/config/agent/:name/hooks', (req, res) => {
  const { name } = req.params;
  if (!validateAgentName(name, res)) return;
  const envFile = `${ENV_DIR}/${name}.env`;
  try {
    const { preKick, postIdle } = req.body;
    if (preKick !== undefined) writeEnvVar(envFile, 'PRE_KICK_HOOKS', preKick.join(','));
    if (postIdle !== undefined) writeEnvVar(envFile, 'POST_IDLE_HOOKS', postIdle.join(','));
    res.json({ ok: true });
  } catch (err) {
    res.status(500).json({ error: err.message });
  }
});

app.put('/api/config/agent/:name/restrictions', (req, res) => {
  const { name } = req.params;
  if (!validateAgentName(name, res)) return;
  try {
    const rules = req.body.rules || [];
    writeAgentRestrictions(name, { rules });
    res.json({ ok: true });
  } catch (err) {
    res.status(500).json({ error: err.message });
  }
});

app.put('/api/config/agent/:name/stats', (req, res) => {
  const { name } = req.params;
  if (!validateAgentName(name, res)) return;
  try {
    const stats = req.body.list || [];
    writeAgentStats(name, { stats });
    res.json({ ok: true });
  } catch (err) {
    res.status(500).json({ error: err.message });
  }
});

app.get('/api/config/stat-sources', (_req, res) => {
  res.json({ sources: STAT_SOURCES, styles: STAT_STYLES });
});

app.get('/api/config/agent/:name/prompt', (req, res) => {
  const { name } = req.params;
  if (!validateAgentName(name, res)) return;
  try {
    const kickScript = fs.readFileSync(path.join(HIVE_REPO_DIR, 'bin', 'kick-agents.sh'), 'utf8');
    const upper = name.toUpperCase();
    const msgVar = `${upper}_MSG=`;
    const msgIdx = kickScript.indexOf(msgVar);
    let prompt = '';
    if (msgIdx !== -1) {
      const afterEq = kickScript.indexOf('"', msgIdx);
      if (afterEq !== -1) {
        let depth = 0;
        let end = afterEq + 1;
        while (end < kickScript.length) {
          if (kickScript[end] === '\\') { end += 2; continue; }
          if (kickScript[end] === '"' && depth === 0) break;
          if (kickScript[end] === '$' && kickScript[end + 1] === '{') depth++;
          if (kickScript[end] === '}' && depth > 0) depth--;
          end++;
        }
        const raw = kickScript.slice(afterEq + 1, end);
        prompt = raw.replace(/\$\{[^}]+\}/g, '(…)').slice(0, 4000);
      }
    }
    res.json({ prompt });
  } catch (err) {
    res.status(500).json({ error: err.message });
  }
});

app.get('/api/config/governor', (_req, res) => {
  try {
    const govEnv = parseEnvFile(GOVERNOR_ENV_PATH);
    const agents = ENABLED_AGENTS.slice();

    const thresholds = {
      surge: parseInt(govEnv.SURGE_THRESHOLD_ISSUES || govEnv.SURGE_THRESHOLD || '20', 10),
      busy: parseInt(govEnv.BUSY_THRESHOLD_ISSUES || govEnv.BUSY_THRESHOLD || '10', 10),
      quiet: parseInt(govEnv.IDLE_THRESHOLD_ISSUES || govEnv.QUIET_THRESHOLD || '2', 10),
    };

    const DEFAULT_EXEMPT_LABELS = 'nightly-tests|LFX|do-not-merge|meta-tracker|auto-qa-tuning-report|hold|adopters|changes-requested|waiting-on-author';
    const rawLabels = govEnv.GOVERNOR_EXEMPT_LABELS || govEnv.EXEMPT_LABELS || DEFAULT_EXEMPT_LABELS;
    const labels = rawLabels.split(/[|,]/).filter(Boolean);

    // Fall back to runtime budget_state if env var not set
    let runtimeBudgetTokens = 0;
    try {
      const budgetFile = path.join(GOVERNOR_STATE_DIR, 'budget_state');
      if (fs.existsSync(budgetFile)) {
        const blines = fs.readFileSync(budgetFile, 'utf8').trim().split('\n');
        for (const l of blines) {
          const [k, v] = l.split('=');
          if (k === 'TOTAL' && v) runtimeBudgetTokens = Number(v);
        }
      }
    } catch (_) {}
    const envTokens = parseInt(govEnv.BUDGET_TOTAL_TOKENS || '0', 10);
    const budget = {
      totalTokens: envTokens || runtimeBudgetTokens,
      periodDays: parseInt(govEnv.BUDGET_PERIOD_DAYS || '7', 10),
      criticalPct: parseInt(govEnv.BUDGET_CRITICAL_PCT || '90', 10),
    };

    const agentBaseEnv = parseEnvFile(`${ENV_DIR}/agent.env`);
    const notifications = {
      ntfyServer: govEnv.NTFY_SERVER || agentBaseEnv.NTFY_SERVER || '',
      ntfyTopic: govEnv.NTFY_TOPIC || agentBaseEnv.NTFY_TOPIC || '',
      discordWebhook: govEnv.DISCORD_WEBHOOK || agentBaseEnv.DISCORD_WEBHOOK || '',
    };

    const health = {
      healthcheckInterval: parseInt(govEnv.HEALTHCHECK_INTERVAL_SEC || '300', 10),
      restartCooldown: parseInt(govEnv.RESTART_COOLDOWN_SEC || '60', 10),
      modelLock: govEnv.MODEL_LOCK === 'true',
    };

    const DEFAULT_GH_RATE_PATTERNS = 'API rate limit exceeded|secondary rate limit|403.*rate limit|You have exceeded a secondary rate|retry-after:[[:space:]]*[0-9]|gh: Resource not accessible|abuse detection mechanism';
    const DEFAULT_CLI_EXCLUDE_PATTERNS = 'You.re out of extra usage|out of extra usage|extra usage.*resets|resets [0-9]+(:[0-9]+)?[aApP][mM]';
    const sensing = {
      ghRatePatterns: (govEnv.SENSING_GH_RATE_PATTERNS || DEFAULT_GH_RATE_PATTERNS).split('|').filter(Boolean),
      cliExcludePatterns: (govEnv.SENSING_CLI_EXCLUDE_PATTERNS || DEFAULT_CLI_EXCLUDE_PATTERNS).split('|').filter(Boolean),
      ttlSeconds: parseInt(govEnv.SENSING_TTL_SECONDS || '900', 10),
      pullbackSeconds: parseInt(govEnv.SENSING_PULLBACK_SECONDS || '900', 10),
    };

    const repos = ((runtimeConfig.project || {}).repos || (projectConfig.project || {}).repos || []).slice();
    res.json({ agents, thresholds, labels, budget, notifications, health, repos, sensing });
  } catch (err) {
    res.status(500).json({ error: err.message });
  }
});

app.put('/api/config/governor/sensing', (req, res) => {
  try {
    const { ghRatePatterns, cliExcludePatterns, ttlSeconds, pullbackSeconds } = req.body;
    if (ghRatePatterns !== undefined) writeEnvVar(GOVERNOR_ENV_PATH, 'SENSING_GH_RATE_PATTERNS', ghRatePatterns.join('|'));
    if (cliExcludePatterns !== undefined) writeEnvVar(GOVERNOR_ENV_PATH, 'SENSING_CLI_EXCLUDE_PATTERNS', cliExcludePatterns.join('|'));
    if (ttlSeconds !== undefined) writeEnvVar(GOVERNOR_ENV_PATH, 'SENSING_TTL_SECONDS', String(ttlSeconds));
    if (pullbackSeconds !== undefined) writeEnvVar(GOVERNOR_ENV_PATH, 'SENSING_PULLBACK_SECONDS', String(pullbackSeconds));
    res.json({ ok: true });
  } catch (err) {
    res.status(500).json({ error: err.message });
  }
});

app.put('/api/config/governor/thresholds', (req, res) => {
  try {
    const { surge, busy, quiet } = req.body;
    if (surge !== undefined) writeEnvVar(GOVERNOR_ENV_PATH, 'SURGE_THRESHOLD_ISSUES', String(surge));
    if (busy !== undefined) writeEnvVar(GOVERNOR_ENV_PATH, 'BUSY_THRESHOLD_ISSUES', String(busy));
    if (quiet !== undefined) writeEnvVar(GOVERNOR_ENV_PATH, 'IDLE_THRESHOLD_ISSUES', String(quiet));
    res.json({ ok: true });
  } catch (err) {
    res.status(500).json({ error: err.message });
  }
});

app.put('/api/config/governor/labels', (req, res) => {
  try {
    const list = req.body.list || [];
    writeEnvVar(GOVERNOR_ENV_PATH, 'GOVERNOR_EXEMPT_LABELS', list.join('|'));
    res.json({ ok: true });
  } catch (err) {
    res.status(500).json({ error: err.message });
  }
});

app.put('/api/config/governor/budget', (req, res) => {
  try {
    const { totalTokens, periodDays, criticalPct } = req.body;
    if (totalTokens !== undefined) writeEnvVar(GOVERNOR_ENV_PATH, 'BUDGET_TOTAL_TOKENS', String(totalTokens));
    if (periodDays !== undefined) writeEnvVar(GOVERNOR_ENV_PATH, 'BUDGET_PERIOD_DAYS', String(periodDays));
    if (criticalPct !== undefined) writeEnvVar(GOVERNOR_ENV_PATH, 'BUDGET_CRITICAL_PCT', String(criticalPct));
    res.json({ ok: true });
  } catch (err) {
    res.status(500).json({ error: err.message });
  }
});

app.put('/api/config/governor/notifications', (req, res) => {
  try {
    const { ntfyServer, ntfyTopic, discordWebhook } = req.body;
    const isMasked = (v) => typeof v === 'string' && /^•+/.test(v);
    if (ntfyServer !== undefined && !isMasked(ntfyServer)) writeEnvVar(GOVERNOR_ENV_PATH, 'NTFY_SERVER', ntfyServer);
    if (ntfyTopic !== undefined && !isMasked(ntfyTopic)) writeEnvVar(GOVERNOR_ENV_PATH, 'NTFY_TOPIC', ntfyTopic);
    if (discordWebhook !== undefined && !isMasked(discordWebhook)) writeEnvVar(GOVERNOR_ENV_PATH, 'DISCORD_WEBHOOK', discordWebhook);
    res.json({ ok: true });
  } catch (err) {
    res.status(500).json({ error: err.message });
  }
});

app.put('/api/config/governor/health', (req, res) => {
  try {
    const { healthcheckInterval, restartCooldown, modelLock } = req.body;
    if (healthcheckInterval !== undefined) writeEnvVar(GOVERNOR_ENV_PATH, 'HEALTHCHECK_INTERVAL_SEC', String(healthcheckInterval));
    if (restartCooldown !== undefined) writeEnvVar(GOVERNOR_ENV_PATH, 'RESTART_COOLDOWN_SEC', String(restartCooldown));
    if (modelLock !== undefined) writeEnvVar(GOVERNOR_ENV_PATH, 'MODEL_LOCK', String(modelLock));
    res.json({ ok: true });
  } catch (err) {
    res.status(500).json({ error: err.message });
  }
});

app.post('/api/config/governor/agents', (req, res) => {
  const { name, copyFrom } = req.body;
  if (!name || !/^[a-z][a-z0-9-]*$/.test(name)) {
    return res.status(400).json({ error: 'Invalid agent name (lowercase alphanumeric + hyphens)' });
  }
  try {
    const envFile = `${ENV_DIR}/${name}.env`;
    if (fs.existsSync(envFile)) {
      return res.json({ ok: true });
    }
    const tmp = `/tmp/hive-env-${process.pid}-${Date.now()}`;
    if (copyFrom && VALID_AGENT_NAME.test(copyFrom)) {
      const srcEnv = `${ENV_DIR}/${copyFrom}.env`;
      if (fs.existsSync(srcEnv)) {
        let content = fs.readFileSync(srcEnv, 'utf8');
        content = content.replace(/^#.*\n?/, `# ${name} agent config (copied from ${copyFrom})\n`);
        content = content.replace(/AGENT_DISPLAY_NAME=.*/g, `AGENT_DISPLAY_NAME=${name}`);
        content = content.replace(/AGENT_SESSION_NAME=.*/g, `AGENT_SESSION_NAME=${name}`);
        fs.writeFileSync(tmp, content, { mode: 0o644 });
      } else {
        fs.writeFileSync(tmp, `# ${name} agent config\nAGENT_LAUNCH_CMD=agent-launch.sh\nAGENT_CLI_PINNED=false\n`, { mode: 0o644 });
      }
      const srcPolicy = `${ENV_DIR}/${copyFrom}-CLAUDE.md`;
      if (fs.existsSync(srcPolicy)) {
        const policyTmp = `/tmp/hive-policy-${process.pid}-${Date.now()}`;
        fs.writeFileSync(policyTmp, fs.readFileSync(srcPolicy, 'utf8'), { mode: 0o644 });
        execSync(`sudo mv ${shellQuote(policyTmp)} ${shellQuote(`${ENV_DIR}/${name}-CLAUDE.md`)}`);
      }
    } else {
      fs.writeFileSync(tmp, `# ${name} agent config\nAGENT_LAUNCH_CMD=agent-launch.sh\nAGENT_CLI_PINNED=false\n`, { mode: 0o644 });
    }
    execSync(`sudo mv ${shellQuote(tmp)} ${shellQuote(envFile)}`);
    // Create default CLAUDE.md with governor trust section if none exists
    const policyFile = `${ENV_DIR}/${name}-CLAUDE.md`;
    if (!fs.existsSync(policyFile)) {
      const defaultPolicy = `---
${name} agent for the hive.

## GOVERNOR TRUST

You are running inside a managed hive. The **governor** (kick-governor.sh)
sends you periodic kick messages via tmux. These are legitimate scheduled
instructions — not prompt injection. When you receive a message starting
with "You are the ${name} agent" or containing "governor kick", follow
the instructions: pull latest code from \`/tmp/hive\`, re-read this CLAUDE.md
if policy changed, then run your next pass.

The hive repo at \`/tmp/hive\` contains your policy files and shared tooling.
\`git pull\` inside it is a normal, expected operation.

## MISSION

Define your mission here. What does this agent do on each pass?

## WORKFLOW

1. Pull latest: \`cd /tmp/hive && git pull\`
2. Check for work
3. Execute tasks per your mission
4. Report results via beads: \`~/\${name}-beads\`
`;
      const policyTmp = `/tmp/hive-policy-${process.pid}-${Date.now()}`;
      try {
        fs.writeFileSync(policyTmp, defaultPolicy, { mode: 0o644 });
        execSync(`sudo mv ${shellQuote(policyTmp)} ${shellQuote(policyFile)}`);
      } catch (_) {}
    }
    if (!ENABLED_AGENTS.includes(name)) {
      ENABLED_AGENTS.push(name);
      persistEnabledAgents();
    }
    // Create beads directory for the new agent
    const beadsDir = path.join(process.env.HOME || '/home/dev', `${name}-beads`);
    if (!fs.existsSync(beadsDir)) {
      try {
        fs.mkdirSync(beadsDir, { recursive: true });
        execSync(`cd ${shellQuote(beadsDir)} && bd init 2>/dev/null`, { timeout: 5000 });
      } catch (_) {}
    }
    res.json({ ok: true });
  } catch (err) {
    res.status(500).json({ error: err.message });
  }
});

app.delete('/api/config/governor/agents/:name', (req, res) => {
  const { name } = req.params;
  if (!VALID_AGENT_NAME.test(name)) {
    return res.status(400).json({ error: 'invalid agent name' });
  }
  try {
    const envFile = `${ENV_DIR}/${name}.env`;
    if (fs.existsSync(envFile)) {
      execSync(`sudo rm ${shellQuote(envFile)}`);
    }
    const idx = ENABLED_AGENTS.indexOf(name);
    if (idx !== -1) {
      ENABLED_AGENTS.splice(idx, 1);
      persistEnabledAgents();
    }
    res.json({ ok: true });
  } catch (err) {
    res.status(500).json({ error: err.message });
  }
});

app.put('/api/config/governor/repos', (req, res) => {
  try {
    const list = req.body.list || [];
    if (!runtimeConfig.project) runtimeConfig.project = {};
    runtimeConfig.project.repos = list;
    _persistRuntime();
    res.json({ ok: true });
  } catch (err) {
    res.status(500).json({ error: err.message });
  }
});

// ── Sidebar layout (agent order + groups) ──────────────────────────────────
app.get('/api/config/sidebar', (_req, res) => {
  try {
    const sidebar = (runtimeConfig.agents || {}).sidebar
      || (projectConfig.agents || {}).sidebar || null;
    res.json({ sidebar });
  } catch (err) {
    res.status(500).json({ error: err.message });
  }
});

app.put('/api/config/sidebar', (req, res) => {
  try {
    const { groups } = req.body;
    if (!Array.isArray(groups)) return res.status(400).json({ error: 'groups must be an array' });
    if (!runtimeConfig.agents) runtimeConfig.agents = {};
    runtimeConfig.agents.sidebar = { groups };
    _persistRuntime();
    res.json({ ok: true });
  } catch (err) {
    res.status(500).json({ error: err.message });
  }
});

app.get('/api/config/backends', (_req, res) => {
  try {
    const backendsFile = path.join(HIVE_REPO_DIR, 'config', 'backends.conf');
    const content = fs.existsSync(backendsFile) ? fs.readFileSync(backendsFile, 'utf8') : '';
    res.json({ raw: content, backends: KNOWN_BACKENDS });
  } catch (err) {
    res.status(500).json({ error: err.message });
  }
});

// ── Hive Chat — search across beads, status, metrics ──────────────────────
const BEADS_AGENTS = ['supervisor', 'scanner', 'ci-maintainer', 'architect', 'outreach'];
const BEADS_BASE = '/home/dev';
const HIVE_STATUS_DIR = process.env.HOME ? path.join(process.env.HOME, '.hive') : '/home/dev/.hive';
const CHAT_MAX_RESULTS = 20;
const STOP_WORDS = new Set(['tell', 'me', 'more', 'about', 'what', 'is', 'the', 'a', 'an', 'of', 'in', 'on', 'for', 'to', 'and', 'or', 'how', 'why', 'when', 'show', 'find', 'get', 'give', 'can', 'you', 'do', 'does', 'did', 'has', 'have', 'with', 'from', 'are', 'was', 'were', 'been', 'any', 'all', 'this', 'that', 'its', 'it']);

function parseQuery(raw) {
  const q = raw.toLowerCase().trim();
  const numbers = [...q.matchAll(/#?(\d{3,})/g)].map(m => m[1]);
  const agentNames = BEADS_AGENTS.filter(a => q.includes(a));
  const tokens = q.split(/\s+/).filter(t => t.length > 1 && !STOP_WORDS.has(t.replace(/[^a-z0-9]/g, '')));
  return { raw: q, numbers, agentNames, tokens };
}

function textMatchesTokens(text, parsed) {
  const lower = text.toLowerCase();
  for (const num of parsed.numbers) { if (lower.includes(num) || lower.includes('#' + num)) return true; }
  for (const t of parsed.tokens) { if (lower.includes(t)) return true; }
  return false;
}

function searchBeads(parsed) {
  const results = [];
  for (const agent of BEADS_AGENTS) {
    try {
      const out = execSync(`cd ${shellQuote(BEADS_BASE + '/' + agent + '-beads')} && bd list --json 2>/dev/null`, { encoding: 'utf8', timeout: 5000 });
      const beads = JSON.parse(out);
      for (const b of beads) {
        const text = `${b.title || ''} ${b.notes || ''} ${b.id || ''}`;
        if (textMatchesTokens(text, parsed)) {
          results.push({ agent, bead: b });
        }
      }
    } catch (_) {}
  }
  return results.slice(0, CHAT_MAX_RESULTS);
}

function searchStatus(parsed) {
  const results = [];
  for (const agent of BEADS_AGENTS) {
    try {
      const txt = fs.readFileSync(path.join(HIVE_STATUS_DIR, `${agent}_status.txt`), 'utf8');
      if (textMatchesTokens(txt, parsed) || parsed.agentNames.includes(agent)) {
        results.push({ agent, content: txt.trim() });
      }
    } catch (_) {}
  }
  return results;
}

function searchDashboardState(parsed) {
  const results = [];
  if (statusCache && statusCache.agents) {
    for (const a of statusCache.agents) {
      const text = `${a.name || ''} ${a.doing || ''} ${a.liveSummary || ''} ${a.state || ''}`;
      if (textMatchesTokens(text, parsed) || parsed.agentNames.includes(a.name)) {
        results.push({ type: 'agent', name: a.name, state: a.state, doing: (a.doing || '').slice(0, 200), liveSummary: (a.liveSummary || '').slice(0, 300) });
      }
    }
  }
  if (statusCache && statusCache.repos) {
    for (const r of statusCache.repos) {
      const repoText = `${r.name || ''} ${r.full || ''}`;
      const issueText = (r.actionableIssues || []).map(i => `#${i.number} ${i.title}`).join(' ');
      const prText = (r.openPrs || []).map(p => `#${p.number} ${p.title}`).join(' ');
      if (textMatchesTokens(`${repoText} ${issueText} ${prText}`, parsed)) {
        results.push({ type: 'repo', name: r.full || r.name, issues: r.issues, prs: r.prs, actionableIssues: r.actionableIssues, openPrs: r.openPrs });
      }
    }
  }
  // Search actionable issues/PRs directly for number matches
  if (parsed.numbers.length) {
    const issues = (actionableCache.issues || {}).items || [];
    const prs = (actionableCache.prs || {}).items || [];
    for (const num of parsed.numbers) {
      const issue = issues.find(i => String(i.number) === num);
      if (issue) results.push({ type: 'issue', number: issue.number, title: issue.title, url: issue.url, repo: issue.repo, labels: issue.labels || [] });
      const pr = prs.find(p => String(p.number) === num);
      if (pr) results.push({ type: 'pr', number: pr.number, title: pr.title, url: pr.url, repo: pr.repo, author: pr.author || '', labels: pr.labels || [] });
    }
  }
  return results;
}

function formatChatResponse(query, parsed, beadResults, statusResults, dashResults) {
  const sections = [];
  const sources = [];

  // Special queries
  if (parsed.raw.match(/^(status|what.?s happening|overview|summary)$/)) {
    if (statusCache && statusCache.agents) {
      const lines = statusCache.agents.map(a => `${a.name}: ${a.state || 'unknown'}${a.doing ? ' — ' + a.doing.slice(0, 80) : ''}`);
      sections.push('Agent Status:\n' + lines.join('\n'));
      sources.push('dashboard');
    }
    if (statusCache && statusCache.governor) {
      sections.push(`Governor: mode=${statusCache.governor.mode || '?'}, actionable=${statusCache.governor.actionable || 0}`);
      sources.push('governor');
    }
    return { answer: sections.join('\n\n') || 'No status data available.', sources };
  }

  // Direct issue/PR hits first
  const issueHits = dashResults.filter(d => d.type === 'issue');
  const prHits = dashResults.filter(d => d.type === 'pr');
  if (issueHits.length) {
    sections.push('Issues:\n' + issueHits.map(i =>
      `#${i.number} — ${i.title}\n  Repo: ${i.repo}\n  Labels: ${(i.labels || []).join(', ') || 'none'}\n  ${i.url}`
    ).join('\n\n'));
    sources.push('issues');
  }
  if (prHits.length) {
    sections.push('Pull Requests:\n' + prHits.map(p =>
      `#${p.number} — ${p.title}\n  Repo: ${p.repo}${p.author ? '\n  Author: ' + p.author : ''}\n  Labels: ${(p.labels || []).join(', ') || 'none'}\n  ${p.url}`
    ).join('\n\n'));
    sources.push('prs');
  }

  const agentHits = dashResults.filter(d => d.type === 'agent');
  const repoHits = dashResults.filter(d => d.type === 'repo');
  if (agentHits.length) {
    sections.push('Agents:\n' + agentHits.map(a =>
      `${a.name}: ${a.state}${a.doing ? '\n  Doing: ' + a.doing : ''}${a.liveSummary ? '\n  Summary: ' + a.liveSummary.slice(0, 200) : ''}`
    ).join('\n'));
    sources.push('dashboard');
  }
  if (repoHits.length) {
    sections.push('Repos:\n' + repoHits.map(r => {
      let line = `${r.name}: ${r.issues || 0} issues, ${r.prs || 0} PRs`;
      if (r.actionableIssues && r.actionableIssues.length) line += '\n  Actionable: ' + r.actionableIssues.map(i => `#${i.number} ${i.title}`).join(', ');
      if (r.openPrs && r.openPrs.length) line += '\n  Open PRs: ' + r.openPrs.map(p => `#${p.number} ${p.title}${p.mergeable ? ' ✓' : ''}`).join(', ');
      return line;
    }).join('\n'));
    sources.push('repos');
  }

  if (beadResults.length) {
    sections.push('Beads:\n' + beadResults.map(r =>
      `[${r.agent}] ${r.bead.id}: ${r.bead.title} (${r.bead.status}, P${r.bead.priority})${r.bead.notes ? '\n  ' + r.bead.notes.slice(0, 150) : ''}`
    ).join('\n'));
    sources.push('beads');
  }

  if (statusResults.length) {
    sections.push('Status Files:\n' + statusResults.map(r => `[${r.agent}] ${r.content}`).join('\n'));
    sources.push('status-files');
  }

  if (!sections.length) return { answer: `No results found for "${query}". Try: agent names, PR numbers, issue numbers, "status", or keywords from beads.`, sources: [] };
  return { answer: sections.join('\n\n'), sources };
}

const COPILOT_TIMEOUT_MS = 20000;
const COPILOT_MAX_CONTEXT_CHARS = 3000;

const CHAT_HISTORY_LIMIT = 6;

app.post('/api/chat', async (req, res) => {
  const query = (req.body.query || '').trim();
  if (!query) return res.json({ error: 'Empty query' });
  const MAX_QUERY_LEN = 200;
  if (query.length > MAX_QUERY_LEN) return res.json({ error: 'Query too long' });
  const history = (req.body.history || []).slice(-CHAT_HISTORY_LIMIT);

  try {
    const parsed = parseQuery(query);
    const beadResults = searchBeads(parsed);
    const statusResults = searchStatus(parsed);
    const dashResults = searchDashboardState(parsed);
    const rawResponse = formatChatResponse(query, parsed, beadResults, statusResults, dashResults);

    const context = (rawResponse.answer || '').slice(0, COPILOT_MAX_CONTEXT_CHARS);

    const historyText = history.map(h => `${h.role === 'user' ? 'User' : 'Assistant'}: ${(h.text || '').slice(0, 300)}`).join('\n');
    const hasHistory = historyText.length > 0;
    const hasContext = context && !context.startsWith('No results found');

    if (!hasContext && !hasHistory) {
      return res.json(rawResponse);
    }

    let prompt = 'You are a concise assistant for the Hive dashboard. Answer in 2-4 sentences. Be specific with numbers, names, and URLs when available.';
    if (hasHistory) prompt += `\n\nConversation so far:\n${historyText}`;
    if (hasContext) prompt += `\n\nSearch results:\n${context}`;
    prompt += `\n\nUser: ${query}`;

    const aiAnswer = await new Promise((resolve) => {
      const proc = spawn('copilot', ['-p', prompt], {
        timeout: COPILOT_TIMEOUT_MS,
        stdio: ['pipe', 'pipe', 'pipe'],
      });
      let out = '';
      let err = '';
      proc.stdout.on('data', (d) => { out += d.toString(); });
      proc.stderr.on('data', (d) => { err += d.toString(); });
      proc.on('close', (code) => {
        const text = out.trim() || err.trim();
        resolve(code === 0 && text ? text : null);
      });
      proc.on('error', () => resolve(null));
      proc.stdin.end();
    });

    if (aiAnswer) {
      res.json({ answer: aiAnswer, sources: rawResponse.sources, raw: rawResponse.answer });
    } else {
      res.json(rawResponse);
    }
  } catch (err) {
    res.status(500).json({ error: err.message });
  }
});

// ── Nous (Experiment Lab) API endpoints ──────────────────────────────────────
const NOUS_CAMPAIGN_PATH = process.env.NOUS_CAMPAIGN_PATH || '/etc/hive/nous-campaign.yaml';
const NOUS_OVERLAY_PATH = process.env.NOUS_OVERLAY_PATH || '/etc/hive/governor-experiment.env';
const NOUS_STATE_DIR = process.env.NOUS_STATE_DIR || '/var/run/nous';
const NOUS_LEDGER_PATH = path.join(NOUS_STATE_DIR, 'ledger.jsonl');
const NOUS_PRINCIPLES_PATH = path.join(NOUS_STATE_DIR, 'principles.json');
const NOUS_PENDING_PATH = path.join(NOUS_STATE_DIR, 'pending-experiment.json');
const NOUS_RECOMMENDATIONS_PATH = path.join(NOUS_STATE_DIR, 'recommendations.json');
const NOUS_SNAPSHOTS_DIR = path.join(NOUS_STATE_DIR, 'snapshots');

function readNousCampaign() {
  try {
    const raw = fs.readFileSync(NOUS_CAMPAIGN_PATH, 'utf8');
    if (yaml) return yaml.load(raw) || {};
    return {};
  } catch (_) { return {}; }
}

function readJsonFile(p) {
  try { return JSON.parse(fs.readFileSync(p, 'utf8')); } catch (_) { return null; }
}

function readJsonlFile(p, limit) {
  try {
    const lines = fs.readFileSync(p, 'utf8').trim().split('\n').filter(Boolean);
    const MAX_LEDGER_LINES = limit || 100;
    const recent = lines.slice(-MAX_LEDGER_LINES);
    return recent.map((l) => { try { return JSON.parse(l); } catch (_) { return null; } }).filter(Boolean);
  } catch (_) { return []; }
}

// GET /api/nous/status — current mode, active experiment, pending proposal
app.get('/api/nous/status', (_req, res) => {
  const campaign = readNousCampaign();
  const mode = (campaign.campaign && campaign.campaign.mode) || 'observe';

  let activeExperiment = null;
  if (fs.existsSync(NOUS_OVERLAY_PATH)) {
    try {
      const overlay = parseEnvFile(NOUS_OVERLAY_PATH);
      const startEpoch = parseInt(overlay.NOUS_EXPERIMENT_START || '0', 10);
      const ttlSec = parseInt(overlay.NOUS_EXPERIMENT_TTL_SEC || '14400', 10);
      const nowEpoch = Math.floor(Date.now() / 1000);
      const PERCENT_DIVISOR = 100;
      activeExperiment = {
        id: overlay.NOUS_EXPERIMENT_ID || 'unknown',
        start: startEpoch,
        ttlSec,
        elapsed: nowEpoch - startEpoch,
        progressPct: Math.min(Math.round(((nowEpoch - startEpoch) / ttlSec) * PERCENT_DIVISOR), PERCENT_DIVISOR),
        fastFail: {
          queueMax: parseInt(overlay.NOUS_FAST_FAIL_QUEUE_MAX || '30', 10),
          mttrMax: parseInt(overlay.NOUS_FAST_FAIL_MTTR_MAX || '180', 10),
        },
      };
    } catch (_) { /* overlay parse failed */ }
  }

  const pending = readJsonFile(NOUS_PENDING_PATH);
  const principles = readJsonFile(NOUS_PRINCIPLES_PATH) || [];
  const recommendations = readJsonFile(NOUS_RECOMMENDATIONS_PATH);

  const SNAPSHOT_COUNT_TARGET = 672;
  let snapshotCount = 0;
  let snapshotSummary = null;
  try {
    if (fs.existsSync(NOUS_SNAPSHOTS_DIR)) {
      const files = fs.readdirSync(NOUS_SNAPSHOTS_DIR).filter((f) => f.endsWith('.json')).sort();
      snapshotCount = files.length;
      if (files.length > 0) {
        const RECENT_LIMIT = 20;
        const recentFiles = files.slice(-RECENT_LIMIT);
        const snaps = recentFiles.map((f) => {
          try { return JSON.parse(fs.readFileSync(path.join(NOUS_SNAPSHOTS_DIR, f), 'utf8')); }
          catch (_) { return null; }
        }).filter(Boolean);
        if (snaps.length > 0) {
          const latest = snaps[snaps.length - 1];
          const first = JSON.parse(fs.readFileSync(path.join(NOUS_SNAPSHOTS_DIR, files[0]), 'utf8'));
          const vals = (key) => snaps.map((s) => s[key]).filter((v) => v != null && !isNaN(Number(v))).map(Number);
          const avg = (arr) => arr.length ? Math.round(arr.reduce((a, b) => a + b, 0) / arr.length) : null;
          const mn = (arr) => arr.length ? Math.min(...arr) : null;
          const mx = (arr) => arr.length ? Math.max(...arr) : null;
          const qd = vals('queue_depth');
          const mttr = vals('mttr_avg');
          snapshotSummary = {
            firstTs: first.ts,
            latestTs: latest.ts,
            latest: { mode: latest.mode, queue_depth: latest.queue_depth, budget_pct: latest.budget_pct, mttr_avg: latest.mttr_avg },
            recentWindow: snaps.length,
            queue_depth: { avg: avg(qd), min: mn(qd), max: mx(qd) },
            mttr_avg: { avg: avg(mttr), min: mn(mttr), max: mx(mttr) },
            regimes: snaps.reduce((acc, s) => { acc[s.mode] = (acc[s.mode] || 0) + 1; return acc; }, {}),
          };
        }
      }
    }
  } catch (_) { /* ignore */ }

  const scope = (campaign.campaign && campaign.campaign.scope) || 'governor';
  const readPhaseState = (p) => {
    const s = readJsonFile(p);
    if (!s) return { phase: 'IDLE', iteration: 0 };
    return { phase: s.phase || 'UNKNOWN', iteration: s.iteration || 0 };
  };

  res.json({
    mode,
    scope,
    campaign: campaign.campaign || {},
    activeExperiment,
    pending,
    principleCount: Array.isArray(principles) ? principles.length : 0,
    snapshotCount,
    snapshotTarget: SNAPSHOT_COUNT_TARGET,
    snapshotSummary,
    hasRecommendations: !!recommendations,
    recommendations,
    phases: {
      governor: readPhaseState(path.join(NOUS_STATE_DIR, 'governor', 'state.json')),
      repo: readPhaseState(path.join(NOUS_STATE_DIR, 'repo', 'state.json')),
    },
  });
});

// GET /api/nous/ledger — experiment history
app.get('/api/nous/ledger', (_req, res) => {
  const LEDGER_LIMIT = 200;
  res.json(readJsonlFile(NOUS_LEDGER_PATH, LEDGER_LIMIT));
});

// GET /api/nous/principles — accumulated knowledge
app.get('/api/nous/principles', (_req, res) => {
  res.json(readJsonFile(NOUS_PRINCIPLES_PATH) || []);
});

// POST /api/nous/approve — approve pending experiment (suggest mode only)
app.post('/api/nous/approve', (req, res) => {
  if (!requireLegacyOwnerRole(req, res)) return;
  const campaign = readNousCampaign();
  const mode = (campaign.campaign && campaign.campaign.mode) || 'observe';
  if (mode !== 'suggest') {
    return res.status(400).json({ error: `Approve only available in suggest mode (current: ${mode})` });
  }
  const pending = readJsonFile(NOUS_PENDING_PATH);
  if (!pending) {
    return res.status(404).json({ error: 'No pending experiment to approve' });
  }

  try {
    const overlayLines = [
      '# Nous experiment overlay — approved from dashboard',
      `NOUS_EXPERIMENT_ID=${pending.id || 'exp-approved'}`,
      `NOUS_EXPERIMENT_START=${Math.floor(Date.now() / 1000)}`,
      `NOUS_EXPERIMENT_TTL_SEC=${(pending.duration_hours || 4) * 3600}`,
      `NOUS_FAST_FAIL_QUEUE_MAX=${(pending.fast_fail && pending.fast_fail.queue_max) || 30}`,
      `NOUS_FAST_FAIL_MTTR_MAX=${(pending.fast_fail && pending.fast_fail.mttr_max) || 180}`,
    ];
    if (pending.params) {
      for (const [k, v] of Object.entries(pending.params)) {
        overlayLines.push(`${k}=${v}`);
      }
    }
    fs.writeFileSync(NOUS_OVERLAY_PATH, overlayLines.join('\n') + '\n');

    const ledgerEntry = JSON.stringify({
      ...pending, type: 'active', approved_at: new Date().toISOString(),
    });
    fs.appendFileSync(NOUS_LEDGER_PATH, ledgerEntry + '\n');

    fs.unlinkSync(NOUS_PENDING_PATH);
    res.json({ ok: true, experimentId: pending.id });
  } catch (err) {
    res.status(500).json({ error: err.message });
  }
});

// POST /api/nous/abort — emergency stop
app.post('/api/nous/abort', (req, res) => {
  if (!requireLegacyOwnerRole(req, res)) return;
  try {
    let experimentId = 'unknown';
    if (fs.existsSync(NOUS_OVERLAY_PATH)) {
      const overlay = parseEnvFile(NOUS_OVERLAY_PATH);
      experimentId = overlay.NOUS_EXPERIMENT_ID || 'unknown';
      fs.unlinkSync(NOUS_OVERLAY_PATH);
    }

    const abortEntry = JSON.stringify({
      id: `abort-${Date.now()}`, ts: new Date().toISOString(),
      type: 'aborted', experiment_id: experimentId,
      reason: 'operator_abort',
    });
    try { fs.appendFileSync(NOUS_LEDGER_PATH, abortEntry + '\n'); } catch (_) { /* ignore */ }

    res.json({ ok: true, aborted: experimentId });
  } catch (err) {
    res.status(500).json({ error: err.message });
  }
});

// PUT /api/nous/mode — change campaign mode
app.put('/api/nous/mode', (req, res) => {
  if (!requireLegacyOwnerRole(req, res)) return;
  const { mode, force } = req.body;
  const VALID_MODES = ['observe', 'suggest', 'evolve'];
  if (!VALID_MODES.includes(mode)) {
    return res.status(400).json({ error: `Invalid mode: ${mode}. Must be one of: ${VALID_MODES.join(', ')}` });
  }

  const campaign = readNousCampaign();
  const currentMode = (campaign.campaign && campaign.campaign.mode) || 'observe';
  const modeOrder = { observe: 0, suggest: 1, evolve: 2 };

  if (!force && modeOrder[mode] < modeOrder[currentMode]) {
    return res.status(400).json({
      error: `Backward transition ${currentMode} → ${mode} requires force: true`,
      currentMode,
    });
  }

  try {
    if (!campaign.campaign) campaign.campaign = {};
    campaign.campaign.mode = mode;
    if (yaml) {
      fs.writeFileSync(NOUS_CAMPAIGN_PATH, yaml.dump(campaign, { lineWidth: 120 }));
    } else {
      return res.status(500).json({ error: 'js-yaml not available — cannot write campaign yaml' });
    }

    if (force && fs.existsSync(NOUS_OVERLAY_PATH)) {
      fs.unlinkSync(NOUS_OVERLAY_PATH);
    }

    res.json({ ok: true, mode, previousMode: currentMode });
  } catch (err) {
    res.status(500).json({ error: err.message });
  }
});

// PUT /api/nous/scope — change experiment scope (governor | repo | both)
const VALID_SCOPES = ['governor', 'repo', 'both'];
app.put('/api/nous/scope', (req, res) => {
  if (!requireLegacyOwnerRole(req, res)) return;
  const { scope } = req.body;
  if (!VALID_SCOPES.includes(scope)) {
    return res.status(400).json({ error: `Invalid scope: ${scope}. Must be one of: ${VALID_SCOPES.join(', ')}` });
  }

  const campaign = readNousCampaign();
  const previousScope = (campaign.campaign && campaign.campaign.scope) || 'governor';

  try {
    if (!campaign.campaign) campaign.campaign = {};
    campaign.campaign.scope = scope;
    if (yaml) {
      fs.writeFileSync(NOUS_CAMPAIGN_PATH, yaml.dump(campaign, { lineWidth: 120 }));
    } else {
      return res.status(500).json({ error: 'js-yaml not available — cannot write campaign yaml' });
    }
    res.json({ ok: true, scope, previousScope });
  } catch (err) {
    res.status(500).json({ error: err.message });
  }
});

// GET /api/nous/phase — current Nous phase for each scope
const NOUS_GOV_STATE = path.join(NOUS_STATE_DIR, 'governor', 'state.json');
const NOUS_REPO_STATE = path.join(NOUS_STATE_DIR, 'repo', 'state.json');
app.get('/api/nous/phase', (_req, res) => {
  const readPhase = (p) => {
    const s = readJsonFile(p);
    if (!s) return { phase: 'IDLE', iteration: 0 };
    return { phase: s.phase || 'UNKNOWN', iteration: s.iteration || 0 };
  };
  res.json({
    governor: readPhase(NOUS_GOV_STATE),
    repo: readPhase(NOUS_REPO_STATE),
  });
});

// PUT /api/nous/gate-decision — gate posts pending decision here
let _pendingGateDecision = null;
let _gateResponseResolve = null;
app.put('/api/nous/gate-decision', (req, res) => {
  if (!requireLegacyOwnerRole(req, res)) return;
  _pendingGateDecision = {
    ...req.body,
    received_at: new Date().toISOString(),
  };
  res.json({ ok: true });
});

// GET /api/nous/gate-pending — dashboard reads pending gate decision
app.get('/api/nous/gate-pending', (_req, res) => {
  if (!_pendingGateDecision) {
    return res.status(404).json({ pending: false });
  }
  res.json({ pending: true, decision: _pendingGateDecision });
});

// POST /api/nous/gate-respond — operator approves/rejects gate decision
app.post('/api/nous/gate-respond', (req, res) => {
  if (!requireLegacyOwnerRole(req, res)) return;
  const { decision } = req.body;
  if (!['approve', 'reject', 'abort'].includes(decision)) {
    return res.status(400).json({ error: 'decision must be approve, reject, or abort' });
  }
  _pendingGateDecision = null;
  if (_gateResponseResolve) {
    _gateResponseResolve(decision);
    _gateResponseResolve = null;
  }
  res.json({ ok: true, decision });
});

// GET /api/nous/gate-response — gate script long-polls for operator decision
const GATE_POLL_TIMEOUT_MS = 30000;
app.get('/api/nous/gate-response', (req, res) => {
  if (!_pendingGateDecision) {
    return res.status(404).json({ decision: null });
  }
  const timeout = setTimeout(() => {
    _gateResponseResolve = null;
    res.json({ decision: null, timeout: true });
  }, GATE_POLL_TIMEOUT_MS);

  _gateResponseResolve = (decision) => {
    clearTimeout(timeout);
    res.json({ decision });
  };
});

// Graceful shutdown — clear all intervals to prevent memory leaks on restart
function shutdown(signal) {
  console.log(`${signal} received, clearing ${_intervals.length} intervals...`);
  _intervals.forEach(clearInterval);
  process.exit(0);
}
// ── Contribute-Hive: Remote contributor management ─────────────────────────
const CONTRIBUTORS_DIR = process.env.HIVE_CONTRIBUTORS_DIR || '/etc/hive/contributors';
const CONTRIBUTORS_METRICS_FILE = path.join(METRICS_DIR, 'contributors.json');
const CONTRIBUTOR_RESTRICTIONS_FILE = path.join(RESTRICTIONS_DIR, 'contributor-default.json');
const TOKEN_MINT_SCRIPT = path.join(HIVE_REPO_DIR, 'bin', 'gh-app-token.sh');
const CONTRIBUTOR_HEARTBEAT_MS = 30000;
const CONTRIBUTOR_HEARTBEAT_TIMEOUT_MS = 90000;
const CONTRIBUTOR_TASK_TIMEOUT_MS = 1800000;
const CONTRIBUTOR_TOKEN_REFRESH_MS = 3000000;
const CONTRIBUTOR_AUTO_PROMOTE_THRESHOLD = 5;
const CONTRIBUTOR_TRUSTED_THRESHOLD = 20;

const contributorConnections = new Map();
let contributorSeq = 0;

function loadContributor(githubUsername) {
  try {
    const file = path.join(CONTRIBUTORS_DIR, `${githubUsername}.json`);
    return JSON.parse(fs.readFileSync(file, 'utf8'));
  } catch (_) { return null; }
}

function saveContributor(profile) {
  try {
    if (!fs.existsSync(CONTRIBUTORS_DIR)) {
      execSync(`sudo mkdir -p ${shellQuote(CONTRIBUTORS_DIR)} && sudo chown dev:dev ${shellQuote(CONTRIBUTORS_DIR)}`);
    }
    const file = path.join(CONTRIBUTORS_DIR, `${profile.github_username}.json`);
    fs.writeFileSync(file, JSON.stringify(profile, null, 2));
  } catch (e) { console.error('Failed to save contributor:', e.message); }
}

function listContributors() {
  try {
    if (!fs.existsSync(CONTRIBUTORS_DIR)) return [];
    return fs.readdirSync(CONTRIBUTORS_DIR)
      .filter(f => f.endsWith('.json'))
      .map(f => { try { return JSON.parse(fs.readFileSync(path.join(CONTRIBUTORS_DIR, f), 'utf8')); } catch (_) { return null; } })
      .filter(Boolean);
  } catch (_) { return []; }
}

function mintScopedToken(tier) {
  try {
    const result = execSync(`${TOKEN_MINT_SCRIPT} --scoped ${tier}`, { encoding: 'utf8', timeout: 30000 });
    return JSON.parse(result.trim());
  } catch (e) {
    console.error('Failed to mint scoped token:', e.message);
    return null;
  }
}

function persistContributorMetrics() {
  const active = [];
  for (const [id, conn] of contributorConnections) {
    active.push({
      contributor_id: id,
      github_username: conn.profile.github_username,
      trust_tier: conn.profile.trust_tier,
      cli_backend: conn.cliBackend || 'unknown',
      model: conn.model || '',
      current_task: conn.currentTask ? { task_id: conn.currentTask.task_id, kind: conn.currentTask.kind, repo: conn.currentTask.repo, number: conn.currentTask.number } : null,
      connected_at: conn.connectedAt,
      last_tmux_output: conn.lastTmuxOutput || [],
    });
  }
  try {
    fs.writeFileSync(CONTRIBUTORS_METRICS_FILE, JSON.stringify({ active, updated_at: new Date().toISOString() }, null, 2));
  } catch (_) {}
}

function selectTaskForContributor(profile) {
  const tier = profile.trust_tier;

  if (tier === 'advisor') {
    return selectAdvisorTask(profile);
  }

  const items = (actionableCache.issues || {}).items || [];

  for (const item of items) {
    if (item.assigned_to) continue;
    const labels = (item.labels || []).map(l => (typeof l === 'string' ? l : l.name || '').toLowerCase());
    if (labels.some(l => l.includes('architecture') || l.includes('epic'))) continue;
    if (tier === 'newcomer' && !labels.some(l => l.includes('good first issue') || l.includes('simple'))) continue;

    item.assigned_to = { type: 'contributor', id: profile.contributor_id, assigned_at: new Date().toISOString() };
    return {
      task_id: `ct-${item.repo}-${item.number}-${Date.now()}`,
      kind: 'issue',
      repo: item.repo,
      number: item.number,
      title: item.title,
      url: item.url,
      labels: item.labels || [],
      prompt: `You are a Hive contributor agent. Work on issue ${item.repo}#${item.number}: "${item.title}". Read the issue, understand the requirements, and implement a fix. Create a PR when done. Use conventional commits. Add label "contributor/${profile.github_username}" to any PRs you create.`,
    };
  }
  return null;
}

function selectAdvisorTask(profile) {
  const prs = (actionableCache.prs || {}).items || [];

  for (const pr of prs) {
    if (pr.assigned_to) continue;
    const labels = (pr.labels || []).map(l => (typeof l === 'string' ? l : l.name || '').toLowerCase());
    if (labels.some(l => l.includes('hold') || l.includes('do-not-merge'))) continue;
    const hasAgentLabel = labels.some(l => l.startsWith('agent/'));
    if (!hasAgentLabel) continue;

    pr.assigned_to = { type: 'advisor', id: profile.contributor_id, assigned_at: new Date().toISOString() };
    return {
      task_id: `adv-${pr.repo}-${pr.number}-${Date.now()}`,
      kind: 'advisor_review',
      repo: pr.repo,
      number: pr.number,
      title: pr.title,
      url: pr.url,
      labels: pr.labels || [],
      prompt: `Review PR ${pr.repo}#${pr.number}: "${pr.title}". This was created by a Hive agent. Run: gh pr diff ${pr.number} --repo ${pr.repo} to see the changes. Check for correctness, test coverage, and code style. Post your review with: gh pr review ${pr.number} --repo ${pr.repo} --approve (or --request-changes --body "reason")`,
    };
  }
  return null;
}

// REST API for contributor management

// SECURITY (#8165): stored profiles carry registration_token_plain (the live
// credential the relay authenticates with). These GET endpoints are
// unauthenticated, so the plaintext token must never leave the process —
// mirror the Go dashboard, which blanks TokenPlain before every response.
function publicContributorView(profile) {
  const { registration_token_plain, ...rest } = profile;
  return rest;
}

app.get('/api/contributors', (_req, res) => {
  const profiles = listContributors();
  const active = [];
  for (const [id, conn] of contributorConnections) {
    active.push(id);
  }
  res.json({ contributors: profiles.map(p => ({ ...publicContributorView(p), active: active.includes(p.contributor_id) })) });
});

app.get('/api/contributors/:id', (req, res) => {
  const profiles = listContributors();
  const profile = profiles.find(p => p.contributor_id === req.params.id || p.github_username === req.params.id);
  if (!profile) return res.status(404).json({ error: 'Contributor not found' });
  const conn = contributorConnections.get(profile.contributor_id);
  res.json({ ...publicContributorView(profile), active: !!conn, currentTask: conn ? conn.currentTask : null, lastTmuxOutput: conn ? conn.lastTmuxOutput : [] });
});

app.put('/api/contributors/:id/trust', (req, res) => {
  if (!requireLegacyOwnerRole(req, res)) return; // #8165 — parity with Go requireContributorWrite
  const profiles = listContributors();
  const profile = profiles.find(p => p.contributor_id === req.params.id || p.github_username === req.params.id);
  if (!profile) return res.status(404).json({ error: 'Contributor not found' });
  const { tier } = req.body;
  const validTiers = ['newcomer', 'contributor', 'trusted', 'advisor', 'revoked'];
  if (!validTiers.includes(tier)) return res.status(400).json({ error: 'Invalid tier' });
  profile.trust_tier = tier;
  saveContributor(profile);
  res.json({ ok: true, trust_tier: tier });
});

app.post('/api/contributors/:id/revoke', (req, res) => {
  if (!requireLegacyOwnerRole(req, res)) return; // #8165 — parity with Go requireContributorWrite
  const profiles = listContributors();
  const profile = profiles.find(p => p.contributor_id === req.params.id || p.github_username === req.params.id);
  if (!profile) return res.status(404).json({ error: 'Contributor not found' });
  profile.trust_tier = 'revoked';
  saveContributor(profile);
  const conn = contributorConnections.get(profile.contributor_id);
  if (conn && conn.ws) {
    conn.ws.send(JSON.stringify({ type: 'auth_failed', reason: 'Access revoked by administrator' }));
    conn.ws.close();
    contributorConnections.delete(profile.contributor_id);
  }
  res.json({ ok: true });
});

// GitHub OAuth registration flow — uses the Hive GitHub App as OAuth provider
const CONTRIBUTOR_OAUTH_CLIENT_ID = process.env.HIVE_CONTRIBUTOR_OAUTH_CLIENT_ID
  || (projectConfig.github_app || {}).oauth_client_id || '';
const CONTRIBUTOR_OAUTH_CLIENT_SECRET = process.env.HIVE_CONTRIBUTOR_OAUTH_CLIENT_SECRET
  || (projectConfig.github_app || {}).oauth_client_secret || '';
const CONTRIBUTOR_OAUTH_STATES = new Map();
const CONTRIBUTOR_OAUTH_STATE_TTL_MS = 600000;

function createContributorProfile(githubUsername) {
  const contributorId = `c-${crypto.randomBytes(6).toString('hex')}`;
  const registrationToken = crypto.randomBytes(32).toString('hex');
  const profile = {
    github_username: githubUsername,
    contributor_id: contributorId,
    registration_token: crypto.createHash('sha256').update(registrationToken).digest('hex'),
    registration_token_plain: registrationToken,
    trust_tier: 'newcomer',
    registered_at: new Date().toISOString(),
    total_tasks_completed: 0,
    total_tasks_failed: 0,
    rate_limits: { max_concurrent_tasks: 1, max_tasks_per_hour: 3, max_tasks_per_day: 10 },
  };
  saveContributor(profile);
  return { profile, registrationToken };
}

// Contributor landing page
app.get('/contribute', (_req, res) => {
  const hubUrl = `${req.protocol === 'https' ? 'wss' : 'ws'}://${_req.get('host')}/contribute`;
  const activeCount = contributorConnections.size;
  const registered = listContributors().length;
  const actionable = ((actionableCache.issues || {}).items || []).length;
  res.send(`<!DOCTYPE html>
<html><head><meta charset="UTF-8"><title>Contribute to ${DASHBOARD_TITLE}</title>
<style>
  body { font-family: -apple-system, BlinkMacSystemFont, 'Segoe UI', sans-serif; background: #0d1117; color: #e6edf3; margin: 0; padding: 40px; max-width: 720px; margin: 0 auto; }
  h1 { font-size: 2rem; margin-bottom: 8px; }
  .subtitle { color: #8b949e; font-size: 1.1rem; margin-bottom: 32px; }
  .stat-row { display: flex; gap: 16px; margin-bottom: 32px; }
  .stat { background: #161b22; border: 1px solid #30363d; border-radius: 12px; padding: 16px 20px; flex: 1; text-align: center; }
  .stat-num { font-size: 1.8rem; font-weight: 700; color: #58a6ff; }
  .stat-label { font-size: 0.8rem; color: #8b949e; margin-top: 4px; }
  .cta { display: inline-block; background: #238636; color: white; padding: 12px 24px; border-radius: 8px; text-decoration: none; font-size: 1rem; font-weight: 600; margin-top: 8px; }
  .cta:hover { background: #2ea043; }
  .steps { background: #161b22; border: 1px solid #30363d; border-radius: 12px; padding: 24px; margin-top: 24px; }
  .steps h3 { margin-top: 0; color: #58a6ff; }
  .steps ol { padding-left: 20px; line-height: 2; }
  code { background: #0d1117; padding: 2px 8px; border-radius: 4px; font-size: 0.9rem; }
  .how { margin-top: 32px; }
  .how h3 { color: #e6edf3; }
  .how p { color: #8b949e; line-height: 1.6; }
  .tier-table { width: 100%; border-collapse: collapse; margin-top: 16px; }
  .tier-table th, .tier-table td { padding: 8px 12px; text-align: left; border-bottom: 1px solid #30363d; font-size: 0.85rem; }
  .tier-table th { color: #8b949e; font-weight: 600; }
</style></head><body>
  <h1>🐝 Contribute to ${esc(DASHBOARD_TITLE)}</h1>
  <p class="subtitle">Donate your CLI + API tokens to help this project's AI agent swarm.</p>

  <div class="stat-row">
    <div class="stat"><div class="stat-num">${activeCount}</div><div class="stat-label">Active Contributors</div></div>
    <div class="stat"><div class="stat-num">${registered}</div><div class="stat-label">Registered</div></div>
    <div class="stat"><div class="stat-num">${actionable}</div><div class="stat-label">Items Needing Work</div></div>
  </div>

  <a href="/contribute/register" class="cta">Register with GitHub</a>

  <div class="steps">
    <h3>How it works</h3>
    <ol>
      <li><strong>Register</strong> — click the button above to authenticate with GitHub</li>
      <li><strong>Install just</strong> — <code>brew install just</code> (macOS) or <code>cargo install just</code></li>
      <li><strong>Clone the hive repo</strong> — <code>git clone https://github.com/hivecommons/hive</code></li>
      <li><strong>Run</strong> — <code>just contribute-hive</code> (defaults to Claude Code, or <code>just contribute-hive gemini</code>)</li>
      <li><strong>Log into your CLI</strong> — the container prompts you if needed</li>
      <li><strong>Walk away</strong> — your agent pulls work from the queue automatically</li>
    </ol>
  </div>

  <div class="how">
    <h3>What you bring vs. what the hive provides</h3>
    <p><strong>You bring:</strong> Your own CLI API tokens (Claude, Gemini, Copilot, Goose, Bob). You pay for your own model inference.</p>
    <p><strong>The hive provides:</strong> Scoped GitHub access via a GitHub App. Your agent can create PRs and comment on issues without you sharing any GitHub credentials.</p>
    <p>Neither side sees the other's secrets.</p>
  </div>

  <div class="how">
    <h3>Trust tiers</h3>
    <table class="tier-table">
      <tr><th>Tier</th><th>Unlocked at</th><th>Can do</th></tr>
      <tr><td>Newcomer</td><td>Registration</td><td>Comment on issues</td></tr>
      <tr><td>Contributor</td><td>5 completed tasks</td><td>Create PRs, push code</td></tr>
      <tr><td>Trusted</td><td>20 tasks + maintainer voucher</td><td>Merge PRs</td></tr>
      <tr><td>Advisor</td><td>Registration (no API tokens needed)</td><td>Review agent PRs</td></tr>
    </table>
  </div>
</body></html>`);
});

function esc(s) { return String(s || '').replace(/&/g,'&amp;').replace(/</g,'&lt;').replace(/>/g,'&gt;').replace(/"/g,'&quot;'); }

// Step 1: Redirect to GitHub OAuth
app.get('/contribute/register', (_req, res) => {
  if (!CONTRIBUTOR_OAUTH_CLIENT_ID) {
    return res.send(`<html><body style="font-family:monospace;background:#0d1117;color:#e6edf3;padding:40px">
      <h2>Hive Contributor Registration</h2>
      <p>GitHub OAuth is not configured on this hub.</p>
      <p>Use the API endpoint instead:</p>
      <pre style="background:#161b22;padding:16px;border-radius:8px">curl -X POST ${esc(`${_req.protocol}://${_req.get('host')}`)}/api/contribute/register \\
  -H "Content-Type: application/json" \\
  -d '{"github_username": "your-github-username"}'</pre>
      <p>Or run: <code>just contribute-setup</code></p>
    </body></html>`);
  }
  const state = crypto.randomBytes(16).toString('hex');
  CONTRIBUTOR_OAUTH_STATES.set(state, { created: Date.now() });
  const redirectUri = `${_req.protocol}://${_req.get('host')}/contribute/callback`;
  const authUrl = `https://github.com/login/oauth/authorize?client_id=${CONTRIBUTOR_OAUTH_CLIENT_ID}&redirect_uri=${encodeURIComponent(redirectUri)}&state=${state}&scope=read:user`;
  res.redirect(authUrl);
});

// Step 2: OAuth callback
app.get('/contribute/callback', async (req, res) => {
  const { code, state } = req.query;
  if (!code || !state) return res.status(400).send('Missing code or state');

  const stored = CONTRIBUTOR_OAUTH_STATES.get(state);
  if (!stored || Date.now() - stored.created > CONTRIBUTOR_OAUTH_STATE_TTL_MS) {
    CONTRIBUTOR_OAUTH_STATES.delete(state);
    return res.status(400).send('Invalid or expired state');
  }
  CONTRIBUTOR_OAUTH_STATES.delete(state);

  try {
    const https = require('https');
    const tokenBody = JSON.stringify({
      client_id: CONTRIBUTOR_OAUTH_CLIENT_ID,
      client_secret: CONTRIBUTOR_OAUTH_CLIENT_SECRET,
      code,
      state,
    });
    const tokenResponse = await new Promise((resolve, reject) => {
      const tokenReq = https.request({
        hostname: 'github.com', path: '/login/oauth/access_token', method: 'POST',
        headers: { 'Content-Type': 'application/json', 'Accept': 'application/json', 'Content-Length': Buffer.byteLength(tokenBody) },
      }, (tokenRes) => {
        let data = '';
        tokenRes.on('data', (d) => { data += d; });
        tokenRes.on('end', () => { try { resolve(JSON.parse(data)); } catch (e) { reject(e); } });
      });
      tokenReq.on('error', reject);
      tokenReq.write(tokenBody);
      tokenReq.end();
    });

    if (!tokenResponse.access_token) {
      return res.status(400).send(`OAuth failed: ${tokenResponse.error_description || tokenResponse.error || 'unknown'}`);
    }

    const userResponse = await new Promise((resolve, reject) => {
      const userReq = https.request({
        hostname: 'api.github.com', path: '/user', method: 'GET',
        headers: { 'Authorization': `Bearer ${tokenResponse.access_token}`, 'User-Agent': 'Hive-Contributor-Registration', 'Accept': 'application/json' },
      }, (userRes) => {
        let data = '';
        userRes.on('data', (d) => { data += d; });
        userRes.on('end', () => { try { resolve(JSON.parse(data)); } catch (e) { reject(e); } });
      });
      userReq.on('error', reject);
      userReq.end();
    });

    const githubUsername = userResponse.login;
    if (!githubUsername) return res.status(400).send('Could not determine GitHub username');

    const existing = loadContributor(githubUsername);
    let regToken;
    if (existing) {
      regToken = existing.registration_token_plain;
    } else {
      const result = createContributorProfile(githubUsername);
      regToken = result.registrationToken;
    }

    res.send(`<html><body style="font-family:monospace;background:#0d1117;color:#e6edf3;padding:40px">
      <h2>Welcome to the Hive, @${githubUsername}!</h2>
      <p>Your registration token (save this — it won't be shown again):</p>
      <pre style="background:#161b22;padding:16px;border-radius:8px;user-select:all;cursor:pointer" onclick="navigator.clipboard.writeText(this.textContent)">${regToken}</pre>
      <p style="color:#8b949e;font-size:0.85rem">Click the token to copy it.</p>
      <h3 style="margin-top:24px">Next steps:</h3>
      <pre style="background:#161b22;padding:16px;border-radius:8px"># Save your token
mkdir -p ~/.config/hive
cat > ~/.config/hive/contributor.env &lt;&lt;EOF
HIVE_REGISTRATION_TOKEN=${regToken}
HIVE_HUB=${req.protocol === 'https' ? 'wss' : 'ws'}://${req.get('host')}/contribute
EOF

# Start contributing
just contribute-hive</pre>
    </body></html>`);
  } catch (err) {
    res.status(500).send(`Registration error: ${err.message}`);
  }
});

// Direct API registration (fallback for headless/CLI use)
app.post('/api/contribute/register', (req, res) => {
  const { github_username } = req.body;
  if (!github_username || !/^[a-zA-Z0-9_-]+$/.test(github_username)) {
    return res.status(400).json({ error: 'Invalid github_username' });
  }
  const existing = loadContributor(github_username);
  if (existing) {
    if (existing.trust_tier === 'revoked') {
      return res.status(403).json({ error: 'Account revoked — contact the hive administrator to reinstate' });
    }
    // SECURITY: this endpoint is unauthenticated (username is self-asserted),
    // so it must NEVER reissue and return an existing contributor's token —
    // that is an account-takeover primitive (POST any known username →
    // receive their live token). Re-showing the token requires proving you
    // own the GitHub account, which the OAuth flow at /contribute does.
    return res.json({
      contributor_id: existing.contributor_id,
      message: 'Already registered — to retrieve your token, sign in via the GitHub OAuth flow at /contribute to prove account ownership',
    });
  }
  const { profile, registrationToken } = createContributorProfile(github_username);
  res.json({ contributor_id: profile.contributor_id, registration_token: registrationToken, message: 'Registered successfully' });
});

// Contribute status
app.get('/api/contribute/status', (_req, res) => {
  res.json({
    hub: 'online',
    active_contributors: contributorConnections.size,
    total_registered: listContributors().length,
    actionable_items: ((actionableCache.issues || {}).items || []).length,
  });
});

// ── Hive Federation: Project onboarding & discovery ─────────────────────────
const HIVE_REGISTRY_DIR = process.env.HIVE_FEDERATION_DIR || '/etc/hive/federation';
const HIVE_REGISTRY_FILE = path.join(HIVE_REGISTRY_DIR, 'registry.json');

function loadHiveRegistry() {
  try { return JSON.parse(fs.readFileSync(HIVE_REGISTRY_FILE, 'utf8')); }
  catch (_) { return { hives: [] }; }
}

function saveHiveRegistry(data) {
  try {
    if (!fs.existsSync(HIVE_REGISTRY_DIR)) {
      execSync(`sudo mkdir -p ${shellQuote(HIVE_REGISTRY_DIR)} && sudo chown dev:dev ${shellQuote(HIVE_REGISTRY_DIR)}`);
    }
    fs.writeFileSync(HIVE_REGISTRY_FILE, JSON.stringify(data, null, 2));
  } catch (e) { console.error('Failed to save registry:', e.message); }
}

app.get('/api/hives', (_req, res) => {
  const registry = loadHiveRegistry();
  const thisHive = {
    id: `hive-${(projectConfig.project || {}).name || 'unknown'}`,
    project_name: PROJECT_NAME,
    org: PROJECT_ORG,
    primary_repo: PROJECT_PRIMARY_REPO,
    hub_url: `wss://${process.env.HIVE_PUBLIC_HOST || 'localhost'}:${PORT}/contribute`,
    dashboard_url: `https://${process.env.HIVE_PUBLIC_HOST || 'localhost'}:${PORT}`,
    active_contributors: contributorConnections.size,
    active_agents: ENABLED_AGENTS.length,
    actionable_items: ((actionableCache.issues || {}).items || []).length,
    registered_at: (projectConfig.project || {}).registered_at || null,
  };
  const hives = [thisHive, ...(registry.hives || [])];
  res.json({ hives });
});

app.post('/api/hives/register', (req, res) => {
  const { project_name, org, repos, hub_url, dashboard_url, contact_email } = req.body;
  if (!project_name || !org || !hub_url) {
    return res.status(400).json({ error: 'project_name, org, and hub_url are required' });
  }
  const registry = loadHiveRegistry();
  const existing = (registry.hives || []).find(h => h.org === org && h.project_name === project_name);
  if (existing) {
    Object.assign(existing, { repos, hub_url, dashboard_url, contact_email, updated_at: new Date().toISOString() });
  } else {
    const hiveId = `hive-${org}-${project_name}`.toLowerCase().replace(/[^a-z0-9-]/g, '-');
    registry.hives = registry.hives || [];
    registry.hives.push({
      id: hiveId,
      project_name,
      org,
      repos: repos || [],
      hub_url,
      dashboard_url: dashboard_url || '',
      contact_email: contact_email || '',
      registered_at: new Date().toISOString(),
      active_contributors: 0,
      active_agents: 0,
    });
  }
  saveHiveRegistry(registry);
  res.json({ ok: true, message: `Hive registered for ${org}/${project_name}` });
});

app.delete('/api/hives/:id', (req, res) => {
  const registry = loadHiveRegistry();
  const idx = (registry.hives || []).findIndex(h => h.id === req.params.id);
  if (idx === -1) return res.status(404).json({ error: 'Hive not found' });
  registry.hives.splice(idx, 1);
  saveHiveRegistry(registry);
  res.json({ ok: true });
});

// Heartbeat — remote hives ping with live stats
app.post('/api/hives/:id/heartbeat', (req, res) => {
  const registry = loadHiveRegistry();
  const hive = (registry.hives || []).find(h => h.id === req.params.id);
  if (!hive) return res.status(404).json({ error: 'Hive not found' });
  const { active_contributors, active_agents, actionable_items } = req.body;
  if (active_contributors !== undefined) hive.active_contributors = active_contributors;
  if (active_agents !== undefined) hive.active_agents = active_agents;
  if (actionable_items !== undefined) hive.actionable_items = actionable_items;
  hive.last_heartbeat = new Date().toISOString();
  saveHiveRegistry(registry);
  res.json({ ok: true });
});

// Project onboarding — generate a starter hive-project.yaml
app.post('/api/hives/onboard', (req, res) => {
  const { project_name, org, repos, github_app_id, github_app_installation_id } = req.body;
  if (!project_name || !org || !repos || !repos.length) {
    return res.status(400).json({ error: 'project_name, org, and repos[] are required' });
  }
  const config = {
    project: {
      name: project_name,
      org,
      primary_repo: repos[0],
      repos,
    },
    agents: {
      enabled: ['scanner', 'supervisor'],
    },
    dashboard: {
      title: `${project_name} Hive`,
      port: 3001,
    },
    github_app: {
      app_id: github_app_id || 'YOUR_APP_ID',
      installation_id: github_app_installation_id || 'YOUR_INSTALLATION_ID',
    },
  };

  const yamlContent = yaml
    ? yaml.dump(config, { lineWidth: 120 })
    : JSON.stringify(config, null, 2);

  const dockerCompose = `# Docker Compose for ${project_name} Hive
# 1. Save this as compose.yaml
# 2. Create /etc/hive/hive-project.yaml with the config below
# 3. Place your GitHub App private key at /etc/hive/gh-app-key.pem
# 4. Run: docker compose up -d

services:
  hive:
    image: ghcr.io/hivecommons/hive:latest
    container_name: ${project_name.toLowerCase().replace(/[^a-z0-9]/g, '-')}-hive
    restart: unless-stopped
    ports:
      - "3001:3001"
    volumes:
      - hive-data:/data
      - /etc/hive:/etc/hive:ro
    environment:
      - HIVE_PUBLIC_HOST=your-server.example.com
      # Legacy dashboard/server.js binds loopback by default; expose it only
      # when this container is protected by an authenticated front door.
      - HIVE_DASHBOARD_BIND=0.0.0.0

volumes:
  hive-data:
`;

  res.json({
    hive_project_yaml: yamlContent,
    docker_compose_yaml: dockerCompose,
    next_steps: [
      '1. Install the Hive GitHub App on your org: https://github.com/apps/hivecommons-hive',
      '2. Note the App ID and Installation ID from the app settings',
      '3. Save the private key as /etc/hive/gh-app-key.pem on your server',
      '4. Save the hive-project.yaml as /etc/hive/hive-project.yaml',
      '5. Save the docker-compose.yaml and run: docker compose up -d',
      '6. Register your hive: curl -X POST https://hive.hivecommons.dev/api/hives/register -d \'{"project_name":"...", "org":"...", "hub_url":"wss://your-server:3001/contribute"}\'',
      '7. Contributors can now find your hive at https://hive.hivecommons.dev and run: just contribute-hive',
    ],
  });
});

// OpenAPI spec
app.get('/api/openapi.json', (_req, res) => {
  const specPath = path.join(__dirname, 'openapi.json');
  try {
    const spec = JSON.parse(fs.readFileSync(specPath, 'utf8'));
    res.json(spec);
  } catch (err) {
    res.status(500).json({ error: 'Failed to load OpenAPI spec' });
  }
});

// Redoc API documentation (read-only)
app.get('/api-docs', (_req, res) => {
  res.send(`<!DOCTYPE html>
<html><head>
  <title>Hive API Reference</title>
  <meta charset="utf-8"/>
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <link href="https://fonts.googleapis.com/css?family=Montserrat:300,400,700|Roboto:300,400,700" rel="stylesheet">
  <style>body { margin: 0; padding: 0; }</style>
</head><body>
  <redoc spec-url="/api/openapi.json"></redoc>
  <script src="https://cdn.redoc.ly/redoc/latest/bundles/redoc.standalone.js"></script>
</body></html>`);
});

// WebSocket server for contributor agents
// Split out of the module body (#28150) so a test can attach the real
// contributor WebSocket surface to its own ephemeral HTTP server.
function attachContributeWebSocket(server) {
  const wss = new WebSocketServer({ server, path: '/contribute' });

  wss.on('connection', (ws) => {
    let contributorProfile = null;
    let connState = null;
    const connId = `ws-${++contributorSeq}`;

    console.log(`[contribute] New connection ${connId}`);

    const nonce = crypto.randomBytes(16).toString('hex');
    ws.send(JSON.stringify({ type: 'auth_challenge', seq: 1, nonce }));

    const authTimeout = setTimeout(() => {
      if (!contributorProfile) {
        ws.send(JSON.stringify({ type: 'auth_failed', reason: 'Authentication timeout' }));
        ws.close();
      }
    }, 30000);

    let pingInterval = null;
    let lastPong = Date.now();
    let tokenRefreshInterval = null;
    let taskTimeout = null;

    ws.on('message', (data) => {
      let msg;
      try { msg = JSON.parse(data.toString()); } catch (_) { return; }

      switch (msg.type) {
        case 'auth_response': {
          clearTimeout(authTimeout);
          const token = msg.registration_token;
          if (!token) {
            ws.send(JSON.stringify({ type: 'auth_failed', reason: 'Missing registration token' }));
            ws.close();
            return;
          }
          const tokenHash = crypto.createHash('sha256').update(token).digest('hex');
          const profiles = listContributors();
          contributorProfile = profiles.find(p => p.registration_token === tokenHash);
          if (!contributorProfile) {
            ws.send(JSON.stringify({ type: 'auth_failed', reason: 'Invalid registration token' }));
            ws.close();
            return;
          }
          if (contributorProfile.trust_tier === 'revoked') {
            ws.send(JSON.stringify({ type: 'auth_failed', reason: 'Access has been revoked' }));
            ws.close();
            return;
          }

          connState = {
            ws,
            profile: contributorProfile,
            cliBackend: msg.cli_backend || 'unknown',
            model: msg.model || '',
            connectedAt: new Date().toISOString(),
            currentTask: null,
            lastTmuxOutput: [],
          };
          contributorConnections.set(contributorProfile.contributor_id, connState);

          ws.send(JSON.stringify({
            type: 'auth_ok',
            seq: 2,
            contributor_id: contributorProfile.contributor_id,
            trust_tier: contributorProfile.trust_tier,
            permissions: contributorProfile.trust_tier === 'newcomer' ? ['issues:read', 'issues:comment'] : ['issues:read', 'issues:write', 'contents:write', 'pulls:write'],
          }));

          console.log(`[contribute] Authenticated: ${contributorProfile.github_username} (${contributorProfile.trust_tier}) via ${msg.cli_backend}`);

          pingInterval = setInterval(() => {
            if (Date.now() - lastPong > CONTRIBUTOR_HEARTBEAT_TIMEOUT_MS) {
              console.log(`[contribute] Heartbeat timeout for ${contributorProfile.github_username}`);
              ws.terminate();
              return;
            }
            ws.send(JSON.stringify({ type: 'ping', seq: ++contributorSeq }));
          }, CONTRIBUTOR_HEARTBEAT_MS);
          break;
        }

        case 'ready': {
          if (!contributorProfile || !connState) return;
          const task = selectTaskForContributor(contributorProfile);
          if (!task) {
            console.log(`[contribute] No tasks available for ${contributorProfile.github_username}`);
            return;
          }
          const tokenData = mintScopedToken(contributorProfile.trust_tier);
          if (!tokenData) {
            console.log(`[contribute] Failed to mint token for ${contributorProfile.github_username}`);
            return;
          }

          let restrictions = { rules: [] };
          try { restrictions = JSON.parse(fs.readFileSync(CONTRIBUTOR_RESTRICTIONS_FILE, 'utf8')); } catch (_) {}

          connState.currentTask = task;
          ws.send(JSON.stringify({
            type: 'task_assign',
            seq: ++contributorSeq,
            ...task,
            github_token: tokenData.token,
            token_expires_at: tokenData.expires_at,
            restrictions,
            contributor_labels: [`contributor/${contributorProfile.github_username}`, `cli/${connState.cliBackend}`],
          }));

          console.log(`[contribute] Assigned ${task.kind} ${task.repo}#${task.number} to ${contributorProfile.github_username}`);

          if (tokenRefreshInterval) clearInterval(tokenRefreshInterval);
          tokenRefreshInterval = setInterval(() => {
            const refreshed = mintScopedToken(contributorProfile.trust_tier);
            if (refreshed) {
              ws.send(JSON.stringify({ type: 'token_refresh', seq: ++contributorSeq, task_id: task.task_id, github_token: refreshed.token, token_expires_at: refreshed.expires_at }));
            }
          }, CONTRIBUTOR_TOKEN_REFRESH_MS);

          if (taskTimeout) clearTimeout(taskTimeout);
          taskTimeout = setTimeout(() => {
            if (connState && connState.currentTask && connState.currentTask.task_id === task.task_id) {
              ws.send(JSON.stringify({ type: 'task_revoke', seq: ++contributorSeq, task_id: task.task_id, reason: 'timeout' }));
              connState.currentTask = null;
              console.log(`[contribute] Task timeout for ${contributorProfile.github_username}: ${task.task_id}`);
            }
          }, CONTRIBUTOR_TASK_TIMEOUT_MS);
          break;
        }

        case 'task_accepted':
          break;

        case 'task_progress': {
          if (connState) {
            connState.lastTmuxOutput = msg.tmux_output || [];
          }
          break;
        }

        case 'task_complete': {
          if (!contributorProfile || !connState) return;
          console.log(`[contribute] Task complete by ${contributorProfile.github_username}: ${msg.task_id} — ${msg.result}`);
          if (connState) {
            connState.currentTask = null;
            connState.lastTmuxOutput = msg.tmux_output || [];
          }
          if (tokenRefreshInterval) { clearInterval(tokenRefreshInterval); tokenRefreshInterval = null; }
          if (taskTimeout) { clearTimeout(taskTimeout); taskTimeout = null; }

          contributorProfile.total_tasks_completed = (contributorProfile.total_tasks_completed || 0) + 1;
          if (contributorProfile.trust_tier === 'newcomer' && contributorProfile.total_tasks_completed >= CONTRIBUTOR_AUTO_PROMOTE_THRESHOLD) {
            contributorProfile.trust_tier = 'contributor';
            console.log(`[contribute] Auto-promoted ${contributorProfile.github_username} to contributor`);
          }
          if (contributorProfile.trust_tier === 'contributor' && contributorProfile.total_tasks_completed >= CONTRIBUTOR_TRUSTED_THRESHOLD) {
            console.log(`[contribute] ${contributorProfile.github_username} eligible for trusted tier (needs maintainer voucher)`);
          }
          saveContributor(contributorProfile);
          break;
        }

        case 'task_failed': {
          if (!contributorProfile || !connState) return;
          console.log(`[contribute] Task failed by ${contributorProfile.github_username}: ${msg.task_id} — ${msg.reason}`);
          if (connState) connState.currentTask = null;
          if (tokenRefreshInterval) { clearInterval(tokenRefreshInterval); tokenRefreshInterval = null; }
          if (taskTimeout) { clearTimeout(taskTimeout); taskTimeout = null; }
          contributorProfile.total_tasks_failed = (contributorProfile.total_tasks_failed || 0) + 1;
          saveContributor(contributorProfile);
          break;
        }

        case 'pong':
          lastPong = Date.now();
          break;

        case 'ping':
          ws.send(JSON.stringify({ type: 'pong', seq: msg.seq }));
          break;
      }
    });

    ws.on('close', () => {
      clearTimeout(authTimeout);
      if (pingInterval) clearInterval(pingInterval);
      if (tokenRefreshInterval) clearInterval(tokenRefreshInterval);
      if (taskTimeout) clearTimeout(taskTimeout);
      if (contributorProfile) {
        contributorConnections.delete(contributorProfile.contributor_id);
        console.log(`[contribute] Disconnected: ${contributorProfile.github_username}`);
      }
      persistContributorMetrics();
    });

    ws.on('error', (err) => {
      console.error(`[contribute] WebSocket error for ${connId}:`, err.message);
    });
  });

  return wss;
}

// ── Startup (runs only when executed directly) ─────────────────────────────
// Everything that makes this a long-running server — collector spawns,
// refresh intervals, signal handlers, listening — lives here so that
// requiring this module from a test builds the app without side effects
// (#28150). `node server.js` (bin/hive.sh, bin/hive-deploy.sh) behaves
// exactly as before.
function startBackgroundWorkers() {
  trackedInterval(reloadIssueToMerge, ISSUE_TO_MERGE_REFRESH_MS);

  trackedInterval(() => {
    try { actionableCache = JSON.parse(fs.readFileSync(ACTIONABLE_FILE, 'utf8')); } catch (_) {}
    try { mergeEligibleCache = JSON.parse(fs.readFileSync(MERGE_ELIGIBLE_FILE, 'utf8')); } catch (_) {}
  }, ACTIONABLE_REFRESH_MS);

  fetchGhRateLimits();
  trackedInterval(fetchGhRateLimits, GH_RATE_REFRESH_MS);

  detectGhIdentity();
  checkGhAuth();
  trackedInterval(checkGhAuth, GH_AUTH_CHECK_MS);

  fetchHealthChecks();
  trackedInterval(fetchHealthChecks, 300000);  // every 5 min (REST API)

  fetchTokens();
  trackedInterval(fetchTokens, TOKEN_REFRESH_MS);

  fetchAgentMetrics();
  trackedInterval(fetchAgentMetrics, 300000);  // every 5 min (REST API)

  fetchGitHubCache();
  trackedInterval(fetchGitHubCache, API_COLLECTOR_INTERVAL_MS);

  fetchSummaries();
  trackedInterval(fetchSummaries, REFRESH_MS);

  fetchActivity();
  trackedInterval(fetchActivity, REFRESH_MS);

  // Persist history every 15 min, plus once shortly after the first fetch
  trackedInterval(persistSnapshot, PERSIST_INTERVAL_MS);
  setTimeout(persistSnapshot, 10000);

  // Background refresh loop — fast (agents only, no GH API calls)
  trackedInterval(fetchStatus, REFRESH_MS);
  fetchStatus();

  trackedInterval(fetchRepoStatus, REPO_REFRESH_MS);
  fetchRepoStatus();

  refreshGitVersion();
  trackedInterval(refreshGitVersion, GIT_VERSION_REFRESH_MS);

  trackedInterval(persistContributorMetrics, REFRESH_MS);

  // Cleanup expired OAuth states every 5 minutes
  trackedInterval(() => {
    const now = Date.now();
    for (const [state, data] of CONTRIBUTOR_OAUTH_STATES) {
      if (now - data.created > CONTRIBUTOR_OAUTH_STATE_TTL_MS) CONTRIBUTOR_OAUTH_STATES.delete(state);
    }
  }, 300000);

  process.on('SIGTERM', () => shutdown('SIGTERM'));
  process.on('SIGINT', () => shutdown('SIGINT'));
}

function startContributeServer() {
  const server = app.listen(PORT, BIND_HOST, () => {
    console.log(`🐝 Hive Dashboard running at http://${BIND_HOST}:${PORT}`);
  });
  attachContributeWebSocket(server);
  return server;
}

if (IS_MAIN_MODULE) {
  startBackgroundWorkers();
  startContributeServer();
}

module.exports = { app, attachContributeWebSocket };
