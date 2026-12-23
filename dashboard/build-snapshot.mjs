#!/usr/bin/env node
// Build a static HTML snapshot of the hive dashboard.
// Reads index.html, fetches live data from the dashboard API,
// and produces a self-contained static HTML file.
//
// Usage: node build-snapshot.mjs [--mode light|classic] [DASHBOARD_URL] [OUTPUT_FILE]

import { readFileSync, writeFileSync } from 'fs';
import { join, dirname } from 'path';
import { fileURLToPath } from 'url';

const __dirname = dirname(fileURLToPath(import.meta.url));
// HIVE_SNAPSHOT_FETCH_TIMEOUT_MS is a test seam (#26014): the suite in
// test/build-snapshot.test.js shrinks it so the abort-and-fallback path is
// exercisable without waiting out the production 10s per fetch. Unset (or
// non-numeric) leaves the production timeout untouched.
const FETCH_TIMEOUT_MS = Number(process.env.HIVE_SNAPSHOT_FETCH_TIMEOUT_MS) || 10_000;

const args = process.argv.slice(2);
const modeIdx = args.indexOf('--mode');
const snapshotMode = modeIdx >= 0 ? args[modeIdx + 1] : 'classic';
const basePathIdx = args.indexOf('--base-path');
const basePath = basePathIdx >= 0 ? args[basePathIdx + 1] : '/live/hive';
const htmlIdx = args.indexOf('--html');
const htmlSource = htmlIdx >= 0 ? args[htmlIdx + 1] : join(__dirname, 'index.html');
const skipIdxSet = new Set();
if (modeIdx >= 0) { skipIdxSet.add(modeIdx); skipIdxSet.add(modeIdx + 1); }
if (basePathIdx >= 0) { skipIdxSet.add(basePathIdx); skipIdxSet.add(basePathIdx + 1); }
if (htmlIdx >= 0) { skipIdxSet.add(htmlIdx); skipIdxSet.add(htmlIdx + 1); }
const positional = args.filter((_, i) => !skipIdxSet.has(i));
const dashboardUrl = positional[0] || process.env.HIVE_DASHBOARD_URL || 'http://localhost:3001';
const outputFile = positional[1] || 'snapshot.html';
const authToken = process.env.DASHBOARD_AUTH_TOKEN || '';

async function fetchJson(endpoint, fallback = '{}') {
  try {
    const controller = new AbortController();
    const timer = setTimeout(() => controller.abort(), FETCH_TIMEOUT_MS);
    const headers = {};
    if (authToken) {
      // The snapshot builder is trusted server-to-server automation running
      // inside the hive pod. Authenticate with X-Hive-Internal, NOT
      // `Authorization: Bearer`: on a direct-route spoke (one with a per-hive
      // authorized_users allowlist) the Bearer/shared-token path is disabled by
      // the dashboard auth middleware, so a Bearer request to /api/status is
      // rejected 401 and the snapshot bakes `render({"error":"unauthorized"})`
      // → every stat renders as "--". X-Hive-Internal is honored regardless of
      // direct-route mode. Bearer is kept as a fallback for older servers.
      headers['X-Hive-Internal'] = authToken;
      headers['Authorization'] = `Bearer ${authToken}`;
    }
    const res = await fetch(`${dashboardUrl}${endpoint}`, { signal: controller.signal, headers });
    clearTimeout(timer);
    const body = await res.text();
    // Every payload here is interpolated RAW into the snapshot's inline script
    // (var _snapAudit = BODY;). A non-JSON body therefore becomes invalid
    // JavaScript that throws a PARSE-time SyntaxError — which aborts the ENTIRE
    // <script>, leaving render() and all render functions undefined and every
    // panel (Governor/Repos/Beads/Agents/Tokens/Cost/ACMM) blank. This is not
    // hypothetical: a privilege-gated endpoint such as /api/audit answers a 401/
    // 403 with a plaintext body like "insufficient access", not JSON, so
    // `var _snapAudit = insufficient access;` broke the whole page. The
    // try/catch around each baked block cannot save it — a SyntaxError is raised
    // at parse time, before any try runs. Validate here: only return a body we
    // have confirmed parses as JSON; on anything else fall back to the safe JSON
    // literal so the script stays well-formed and the rest of the page renders.
    try {
      JSON.parse(body);
      return body;
    } catch {
      if (res.status >= 400 || body.trim() === '') {
        console.warn(`WARNING: ${endpoint} returned non-JSON (status ${res.status}); using fallback so the snapshot script stays valid.`);
      } else {
        console.warn(`WARNING: ${endpoint} returned a non-JSON 2xx body; using fallback so the snapshot script stays valid.`);
      }
      return fallback;
    }
  } catch {
    return fallback;
  }
}

// The snapshot page needs no sign-in, but /api/status is the signed-in
// payload: its deepHealth file_locks check carries the raw error text of a
// failed lock replacement, which names absolute paths (#26437). Bake that
// check with the wording of the public /api/health/deep instead, or with no
// detail when the public check is absent. A status without the check is baked
// byte for byte as fetched.
function publicStatusLiteral(statusRaw, parsedStatus, publicHealthRaw) {
  const checks = parsedStatus && parsedStatus.deepHealth && parsedStatus.deepHealth.checks;
  if (!Array.isArray(checks) || !checks.some((check) => check && check.name === 'file_locks')) {
    return statusRaw;
  }
  let publicCheck;
  try {
    const publicHealth = JSON.parse(publicHealthRaw || '{}');
    publicCheck = publicHealth && publicHealth.checks && publicHealth.checks.file_locks;
  } catch {
    publicCheck = undefined;
  }
  for (const check of checks) {
    if (!check || check.name !== 'file_locks') continue;
    if (publicCheck && typeof publicCheck.detail === 'string') {
      check.detail = publicCheck.detail;
    } else {
      delete check.detail;
    }
  }
  // Escaped as Go's encoder does, so no string can close the inline script.
  return JSON.stringify(parsedStatus)
    .replace(/</g, '\\u003c')
    .replace(/>/g, '\\u003e')
    .replace(/&/g, '\\u0026')
    .replace(/\u2028/g, '\\u2028')
    .replace(/\u2029/g, '\\u2029');
}

async function main() {
  console.log(`Fetching data from ${dashboardUrl} (mode: ${snapshotMode})...`);

  const [statusRaw, historyRaw, trendsRaw, timelineRaw, configRaw, versionRaw, nousStatusRaw, nousLedgerRaw, nousPrinciplesRaw, kbStatsRaw, kbFactsRaw, contributorsRaw, leaderboardRaw, auditRaw, publicHealthRaw] = await Promise.all([
    fetchJson('/api/status'),
    fetchJson('/api/history', '[]'),
    fetchJson('/api/trends?range=week', '[]'),
    fetchJson('/api/timeline', '[]'),
    fetchJson('/api/config'),
    fetchJson('/api/version'),
    fetchJson('/api/nous/status'),
    fetchJson('/api/nous/ledger', '[]'),
    fetchJson('/api/nous/principles', '[]'),
    fetchJson('/api/knowledge/stats'),
    fetchJson('/api/knowledge', '{"facts":[]}'),
    fetchJson('/api/contributors', '[]'),
    fetchJson('/api/leaderboard', '{"leaderboard":[]}'),
    // The Audit Log loads from its own endpoint on the live dashboard (via
    // _deferredInit, which the snapshot strips), so bake it here or it sits
    // at "Loading…" forever in the read-only preview. (/api/inception/state
    // was retired with the inception API and now answers 410.)
    fetchJson('/api/audit', '{"entries":[]}'),
    // The public form of the deep health checks, for the file_locks wording
    // the page may show (see publicStatusLiteral).
    fetchJson('/api/health/deep'),
  ]);

  // Validate status
  let parsedStatus;
  try {
    parsedStatus = JSON.parse(statusRaw);
  } catch {
    console.error(`ERROR: Invalid JSON from ${dashboardUrl}/api/status`);
    process.exit(1);
  }
  // The fetch above hit /api/status directly (not a fallback), so an
  // "error" key means the request itself failed authentication/routing
  // rather than the hive being unhealthy — e.g. an unauthorized 401 body.
  // render() would still hide the App-install/repo-target banners for that
  // shape (their driving fields are simply absent), but warn loudly so a
  // future auth regression on the snapshot's status fetch is caught in CI
  // logs rather than silently shipping a snapshot with no live data baked
  // in at all.
  if (parsedStatus && parsedStatus.error) {
    console.warn(`WARNING: /api/status returned an error payload (${parsedStatus.error}); snapshot will render with no live GitHub App / repo-target state baked in.`);
  }

  const statusLiteral = publicStatusLiteral(statusRaw, parsedStatus, publicHealthRaw);

  const config = JSON.parse(configRaw || '{}');
  const projectName = config.projectName || 'Hive';
  const snapshotTs = new Date().toISOString();

  console.log(`Building ${snapshotMode} snapshot for ${projectName} (${snapshotTs})...`);

  const sourceHtml = readFileSync(htmlSource, 'utf-8');

  // Split at key boundaries — the live HTML has two <script> blocks:
  //   1. Small layout pre-apply script right after <body>
  //   2. Main script with all render functions and connect()
  // We need the LAST <script> for render functions, and everything
  // between <body> and that last <script> as body content (includes
  // the small script and all HTML structure).
  const styleEnd = sourceHtml.indexOf('</style>');
  // Search for the real <body> AFTER the stylesheet ends. A plain indexOf
  // matches the first occurrence anywhere in the file, so a CSS comment that
  // merely mentions the tag (e.g. "the guard has to live on <html>, not just
  // <body>") made the split land mid-stylesheet and dump the whole CSS block
  // into the page as visible text.
  const bodyStart = sourceHtml.indexOf('<body>', styleEnd > 0 ? styleEnd : 0);
  const mainScriptStart = sourceHtml.lastIndexOf('<script>');
  const mainScriptEnd = sourceHtml.lastIndexOf('</script>');

  const headAndStyles = sourceHtml.slice(0, styleEnd);
  const bodyContent = sourceHtml.slice(bodyStart + 6, mainScriptStart);
  const originalScript = sourceHtml.slice(mainScriptStart + 8, mainScriptEnd);

  // Include the entire script but neutralize live-connection code.
  // Replace connect() body with no-op, and strip the trailing init calls
  // (connect(), checkGHAuth(), fetchAgentLogs) that auto-fire on load.
  const CONNECT_MARKER = 'function connect()';
  const connectIdx = originalScript.indexOf(CONNECT_MARKER);

  // Find the end of connect() by matching its closing brace
  let braceDepth = 0;
  let connectEnd = connectIdx;
  let foundOpen = false;
  for (let i = connectIdx; i < originalScript.length; i++) {
    if (originalScript[i] === '{') { braceDepth++; foundOpen = true; }
    if (originalScript[i] === '}') { braceDepth--; }
    if (foundOpen && braceDepth === 0) { connectEnd = i + 1; break; }
  }

  // Strip trailing init calls: everything after the last function definition
  // (the last '}' before 'connect();' or 'checkGHAuth();' at script end)
  const INIT_MARKER = 'connect();';
  const initCallIdx = originalScript.lastIndexOf(INIT_MARKER);
  // Walk backward to find start of init block (after last function/event listener closing brace)
  let initBlockStart = initCallIdx;
  while (initBlockStart > 0 && originalScript[initBlockStart - 1] !== '\n') initBlockStart--;
  // Go back further past checkGHAuth and setInterval lines
  const checkGHIdx = originalScript.lastIndexOf('checkGHAuth();');
  if (checkGHIdx >= 0 && checkGHIdx < initCallIdx) {
    initBlockStart = checkGHIdx;
    while (initBlockStart > 0 && originalScript[initBlockStart - 1] !== '\n') initBlockStart--;
  }

  // Build the render functions: everything before connect() + everything after connect()
  // up to the init block, with connect() replaced by a no-op
  const renderFunctions = originalScript.slice(0, connectIdx)
    + 'function connect() {} // neutralized for snapshot\n'
    + originalScript.slice(connectEnd, initBlockStart);

  const AUTO_REFRESH_SECONDS = 300;

  const metaRefresh = `<meta http-equiv="refresh" content="${AUTO_REFRESH_SECONDS}">`;

  const isLight = snapshotMode === 'light';

  const bannerBg = isLight
    ? 'background: linear-gradient(135deg, #f0f4ff 0%, #ffffff 100%); border: 1px solid #e5e7eb; color: #6b7280;'
    : 'background: linear-gradient(135deg, #1a1f2e 0%, #161b22 100%); border: 1px solid #30363d; color: #8b949e;';
  const bannerLabelColor = isLight ? 'color: #2563eb;' : 'color: #58a6ff;';
  const bannerTimeColor = isLight ? 'color: #1a1a2e;' : 'color: #e6edf3;';
  const bannerRefreshColor = isLight ? 'color: #6b7280;' : 'color: #8b949e;';

  const staticCss = `
    /* Static snapshot overrides — hide all interactive elements */
    .connection { display: none !important; }
    .agent-actions { display: none !important; }
    .kick-row { display: none !important; }
    .widget-dl { display: none !important; }
    .btn-toggle { display: none !important; }
    .restart-btn { display: none !important; }
    .restart-reset { display: none !important; }
    .config-gear { display: none !important; }
    .pin-toggle { display: none !important; }
    .terminal-link { display: none !important; }
    .config-overlay { display: none !important; }
    .layout-toggle { display: none !important; }
    .oc-chat-prompt { display: none !important; }
    .oc-detail-actions { display: none !important; }
    a[href="/contribute"] { display: none !important; }
    button[onclick] { pointer-events: none !important; opacity: 0.5 !important; }
    /* Hide interactive KB action buttons in snapshot */
    button[onclick*="kbOpenImport"],
    button[onclick*="kbOpenSubscriptions"],
    button[onclick*="kbOpenVaults"],
    button[onclick*="kbOpenObsidianSetup"],
    button[onclick*="kbOpenCreate"],
    button[onclick*="toggleKnowledge"],
    button[onclick*="kbOpenEdit"],
    button[onclick*="kbDelete"],
    button[onclick*="kbPromote"] { display: none !important; }
    /* Re-enable read-only KB buttons (How it works, layer nav, fact select, modal close) */
    button[onclick*="kbOpenHowItWorks"],
    #knowledge-panel .kb-layer-btn,
    .kb-fact-item,
    .nous-config-overlay button[onclick*="kbCloseModal"] { pointer-events: auto !important; opacity: 1 !important; }
    .snapshot-banner {
      ${bannerBg}
      border-radius: 8px;
      padding: 12px 20px; margin-bottom: 16px;
      display: flex; align-items: center; gap: 12px;
      font-size: 0.8rem;
      /* Four inflexible children (one nowrap + min-width:10ch) could not fit a
         phone width, so the countdown was pushed past the right edge and the
         document scrolled sideways — the blank strip down the right of the
         page. Let the row wrap instead. */
      flex-wrap: wrap;
      max-width: 100%;
    }
    .snapshot-banner .snap-icon { font-size: 1.2rem; }
    .snapshot-banner .snap-label { ${bannerLabelColor} font-weight: 600; }
    .snapshot-banner .snap-time { ${bannerTimeColor} }
    .snapshot-banner .snap-refresh { ${bannerRefreshColor} margin-left: auto; font-size: 0.75rem; font-variant-numeric: tabular-nums; min-width: 10ch; text-align: right; white-space: nowrap; }
    @media (max-width: 640px) {
      /* margin-left:auto would strand the countdown on its own line hard-right;
         once wrapped, let it sit inline with the links. */
      .snapshot-banner { padding: 10px 12px; gap: 8px; }
      .snapshot-banner .snap-refresh { margin-left: 0; text-align: left; }
      .snapshot-banner .snap-links { margin-left: 0; }
    }
    .snapshot-banner .snap-links { margin-left: 12px; font-size: 0.75rem; }
    .snapshot-banner .snap-links a { ${bannerLabelColor} text-decoration: none; margin: 0 6px; }
    .snapshot-banner .snap-links a:hover { text-decoration: underline; }
  `;

  const altMode = isLight ? 'classic' : 'light';
  const altLabel = isLight ? 'Classic' : 'Light';
  const banner = `
  <div class="snapshot-banner">
    <span class="snap-icon">${isLight ? '📊' : '📸'}</span>
    <span><span class="snap-label">Read-only snapshot</span> &mdash; captured <span class="snap-time" id="snap-time"></span></span>
    <span class="snap-links"><a href="${basePath}/${altMode}">${altLabel} mode</a></span>
    <span class="snap-refresh" id="snap-refresh"></span>
  </div>`;

  const layoutInit = isLight
    ? `applyLayout('light');`
    : `applyLayout('classic');`;

  const initScript = `
    // ── Static snapshot initialization ──
    historyData = ${historyRaw};
    // Trends API returns {evals: [...]}, but _trendData must be the array
    var _rawTrends = ${trendsRaw};
    window._trendData = _rawTrends && _rawTrends.evals ? _rawTrends.evals : (Array.isArray(_rawTrends) ? _rawTrends : []);
    window._timelineData = ${timelineRaw};

    // Set project name — match the live dashboard's pattern
    const _cfg = ${configRaw};
    const _projEl = document.getElementById('project-name');
    if (_projEl && _cfg.primaryRepo) {
      _projEl.textContent = 'for ' + _cfg.primaryRepo;
      document.title = '\\u{1F41D} Hive Dashboard for ' + _cfg.primaryRepo + ' (Snapshot)';
    }
    const _ocProjEl = document.getElementById('oc-project-name');
    if (_ocProjEl && _cfg.primaryRepo) _ocProjEl.textContent = _cfg.primaryRepo;
    if (_cfg.primaryRepo) window._primaryRepo = _cfg.primaryRepo;
    if (_cfg.repo) window._hiveRepo = _cfg.repo;

    // Apply layout mode
    ${layoutInit}

    // Render baked status. This carries the hive's REAL, server-computed
    // GitHub App / repo-target verdicts (githubAppRequired,
    // githubAppInstallMissing, githubAppState, repoTargetMisconfigured,
    // repoTargetIssue, githubBaseURL — see dashboard.StatusPayload /
    // Server.UpdateStatus), captured live at snapshot-build time by the
    // trusted X-Hive-Internal fetch above. A healthy, fully-configured hive
    // legitimately omits these fields (Go's \`omitempty\` on their
    // zero/false/"" values), and render()'s own truthy checks already treat
    // that omission as "no problem" — so no extra normalization is needed
    // here for the App-install / repo-target banners to read true state.
    var _snapStatus = ${statusLiteral};
    render(_snapStatus);

    // Render Experiment Lab (Nous)
    _nousCache = {
      status: ${nousStatusRaw},
      ledger: ${nousLedgerRaw},
      principles: ${nousPrinciplesRaw},
    };
    renderNous();

    // Knowledge Base — assign facts and override kbSearch BEFORE
    // renderKnowledge(), which internally calls kbSearch() → renderKnowledgeFacts().
    var _snapKbData = ${kbFactsRaw};
    _kbFacts = Array.isArray(_snapKbData) ? _snapKbData : (_snapKbData.facts || []);
    var _snapshotAllFacts = _kbFacts.slice();
    function kbSearch() {
      var query = _kbSearchQuery;
      var layer = _kbSelectedLayer;
      var typeFilter = _kbSelectedType;
      var filtered = _snapshotAllFacts;
      if (layer && layer !== 'all') filtered = filtered.filter(function(f) { return f.layer === layer || (f.type || '').startsWith(layer); });
      if (typeFilter) filtered = filtered.filter(function(f) { return f.type === typeFilter; });
      if (query) { var q = query.toLowerCase(); filtered = filtered.filter(function(f) { return ((f.title || '') + ' ' + (f.body || '') + ' ' + (f.slug || '')).toLowerCase().indexOf(q) >= 0; }); }
      _kbFacts = filtered;
      _kbSelectedFact = null;
      renderKnowledgeFacts();
    }
    _kbCache = ${kbStatsRaw};
    if (_kbCache && _kbCache.enabled) _kbSetupView = 'none';
    _kbInitialLoad = false;
    _kbRendered = true;
    renderKnowledge();

    // Contributors — API returns {contributors: [...]}
    var _snapContributors = ${contributorsRaw};
    _cachedContributors = _snapContributors && _snapContributors.contributors ? _snapContributors.contributors : (Array.isArray(_snapContributors) ? _snapContributors : []);
    renderContributorFilters(_cachedContributors);
    renderContributors(_cachedContributors);

    // Leaderboard
    var _snapLeaderboard = ${leaderboardRaw};
    var _lbEntries = _snapLeaderboard && _snapLeaderboard.leaderboard ? _snapLeaderboard.leaderboard : (Array.isArray(_snapLeaderboard) ? _snapLeaderboard : []);
    renderLeaderboard(_lbEntries);

    // Audit Log — the live dashboard fetches /api/audit in _deferredInit (which
    // the snapshot strips), so bake the entries in and render the table once, or
    // the panel is stuck on "Loading audit log…" in the read-only preview.
    try {
      var _snapAudit = ${auditRaw};
      if (typeof _auditEntries !== 'undefined') {
        _auditEntries = (_snapAudit && _snapAudit.entries) ? _snapAudit.entries : [];
        if (typeof renderAuditTable === 'function') renderAuditTable(_auditEntries);
      }
    } catch (e) {}

    // Fix leaderboard link to use snapshot base path
    document.querySelectorAll('a[href="/leaderboard"]').forEach(function(a) {
      a.href = '${basePath}/leaderboard';
    });

    // Fix API docs link to use snapshot base path
    document.querySelectorAll('a[href="/api-docs"]').forEach(function(a) {
      a.href = '${basePath}/api-docs';
    });

    // Git version
    const _v = ${versionRaw};
    const _gv = document.getElementById('git-version');
    if (_gv && _v.short) {
      let _html = '<span style="color:inherit">' + _v.short + '</span>';
      if (_v.dirty) _html += ' <span class="git-dirty">*</span>';
      if (_v.behind > 0) _html += ' <span class="git-behind">' + _v.behind + ' behind</span>';
      _gv.innerHTML = _html;
    }

    // Format snapshot timestamp
    const _snapTs = '${snapshotTs}';
    const _snapEl = document.getElementById('snap-time');
    if (_snapEl) {
      const d = new Date(_snapTs);
      _snapEl.textContent = d.toLocaleDateString([], {month:'short',day:'numeric',year:'numeric'}) +
        ' ' + d.toLocaleTimeString([], {hour:'numeric',minute:'2-digit',hour12:true});
    }

    // Auto-refresh countdown
    (function() {
      const REFRESH_SEC = ${AUTO_REFRESH_SECONDS};
      const el = document.getElementById('snap-refresh');
      if (!el) return;
      let remaining = REFRESH_SEC;
      function fmt(s) {
        const m = Math.floor(s / 60);
        const sec = s % 60;
        return m > 0 ? m + 'm ' + (sec < 10 ? '0' : '') + sec + 's' : sec + 's';
      }
      function tick() {
        el.textContent = '\\u{1F504} refreshes in ' + fmt(remaining);
        if (remaining <= 0) return;
        remaining--;
        setTimeout(tick, 1000);
      }
      tick();
    })();

    // checkGhAuth() and checkGHAuth() are LIVE auth probes: they fetch
    // /api/gh-auth and /api/role + /api/gh-user-auth/status to answer "is
    // THIS BROWSER SESSION authenticated right now" — a question about the
    // anonymous snapshot VIEWER, not about the hive's own health. Two
    // concrete false-negative banners came from letting them run baked into
    // a static page:
    //   1. /api/gh-auth is not on the dashboard's public-path allowlist, so
    //      an anonymous snapshot visitor's fetch gets a 401 JSON error body
    //      with no "ok" field. checkGhAuth()'s if (data.ok) {...} else
    //      {mark #gh-auth-alert active} then reads that 401 as "GitHub API
    //      authentication failed" even when the hive's real GitHub auth
    //      (already captured correctly in the baked status above) is fine.
    //   2. checkGHAuth() correctly reports the anonymous viewer as not
    //      logged in and shows "GitHub login required for advisory
    //      posting" — technically accurate for the viewer, but meaningless
    //      for a read-only preview that never posts anything, so it reads
    //      as a false alarm about the hive itself.
    // A snapshot cannot authenticate or post on anyone's behalf, so both
    // probes are neutralized rather than left to run against endpoints that
    // were never designed to answer them anonymously.
    function checkGhAuth() {}
    function checkGHAuth() {}

    // Disable all interactive functions in snapshot mode
    function kick() {}
    function ocSendKick() {}
    function switchCli() {}
    function switchModel() {}
    function toggleAgent() {}
    function restartAgent() {}
    function resetRestarts() {}
    function togglePin() {}
    function openConfigDialog() {}
    function closeConfigDialog() {}
    function saveConfig() {}
    function toggleLayout() {}
    function toggleKnowledge() {}
    function fetchKnowledgeStats() {}
    function nousSetMode() {}
    function nousSetScope() {}
    function nousApprove() {}
    function nousReject() {}
    function nousAbort() {}
  `;

  const output = [
    headAndStyles,
    staticCss,
    '\n  </style>\n  ' + metaRefresh + '\n</head>\n<body>',
    banner,
    bodyContent,
    '  <script>',
    renderFunctions,
    initScript,
    '  </script>\n</body>\n</html>',
  ].join('\n');

  writeFileSync(outputFile, output);
  const size = Buffer.byteLength(output);
  console.log(`${snapshotMode} snapshot written to ${outputFile} (${size} bytes)`);
}

main().catch(err => {
  console.error(err);
  process.exit(1);
});
