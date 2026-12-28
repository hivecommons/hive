// While the hive restarts or warms up, /api/status polls and SSE status
// frames move past "initializing" but still carry empty section data; left
// unguarded they collapse every section at once and throw the reader to the
// top of the page (hivecommons/hive#27640, measured 6,875 px to 0 in one
// frame). Each held section keeps its last good render until the hive is
// ready; a genuinely empty list from a ready hive still renders as empty
// (hivecommons/hive#27643). The helpers are lifted out of index.html.
// Run: node --test src/pkg/dashboard/warmup_content_hold.test.js
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');
const fnSrc = name => {
  const start = html.indexOf('function ' + name + '(');
  assert.ok(start >= 0, name + ' not found');
  let depth = 0;
  for (let i = html.indexOf('{', start); i < html.length; i++) {
    if (html[i] === '{') depth++;
    else if (html[i] === '}' && --depth === 0) return html.slice(start, i + 1);
  }
  throw new Error('unbalanced ' + name);
};
const tableSrc = html.match(/const DASHBOARD_STATUS_SECTION_EMPTY = \{[\s\S]*?\n    \};/);
assert.ok(tableSrc, 'DASHBOARD_STATUS_SECTION_EMPTY not found');

// One sandbox per scenario so the per-section content memory starts empty,
// exactly like a freshly loaded page.
function makeHold() {
  return new Function('window', `const _warmupSectionHadContent = {};\n${tableSrc[0]}\n${fnSrc('dashboardFrameStillStarting')}\n${fnSrc('dashboardWarmupHoldSection')}
    return { starting: dashboardFrameStillStarting, hold: dashboardWarmupHoldSection, empty: DASHBOARD_STATUS_SECTION_EMPTY };`)({});
}

// A frame from a hive that has finished its first fresh enumeration: no
// restartRefresh, no initializing status.
const readyFrame = over => Object.assign({ statusSeq: 9, statusInstance: 'a', agents: [{ name: 'scanner' }], repos: [{ full: 'org/repo' }], runs: [{ key: 'r1' }], tokens: { totals: { sessions: 3 } }, advisoryDigest: { total_count: 2 }, hiveAdvice: { recommendations: [{}] }, fleetReport: { reports: [{}] } }, over);
// The same hive mid-warm-up: the process restored its snapshot from disk and
// no fresh enumeration has replaced it yet (status_builder.go
// restartRefreshInfo), and the collectors have not produced their data.
const warmingFrame = over => Object.assign({ statusSeq: 2, statusInstance: 'b', restartRefresh: { restoredAt: '2026-12-28T00:00:00Z', reposScanned: 0, reposTotal: 12 }, agents: [], repos: [], runs: [], tokens: { totals: { sessions: 0 } }, advisoryDigest: null, hiveAdvice: null, fleetReport: null }, over);

test('a frame says the hive is still starting only while it is', () => {
  const api = makeHold();
  assert.equal(api.starting({ status: 'initializing' }), true, 'pre-first-eval body');
  assert.equal(api.starting(warmingFrame()), true, 'post-restart restored-snapshot window');
  assert.equal(api.starting(readyFrame()), false, 'ready hive');
  assert.equal(api.starting(readyFrame({ restartRefresh: null })), false, 'explicitly clear window');
  assert.equal(api.starting(null), false, 'no frame at all');
});

test('a section keeps its last good content through an empty warm-up frame', () => {
  const api = makeHold();
  assert.equal(api.hold('repos', readyFrame()), false, 'non-empty frame renders');
  assert.equal(api.hold('repos', warmingFrame()), true, 'empty frame from a starting hive holds the last good render');
});

test('a genuinely empty list from a ready hive still renders as empty', () => {
  const api = makeHold();
  assert.equal(api.hold('agents', readyFrame()), false);
  assert.equal(api.hold('agents', readyFrame({ agents: [] })), false, 'ready hive: empty renders empty');
  // The ready-empty frame cleared the content memory, so a later warm-up
  // frame cannot resurrect content the page no longer has.
  assert.equal(api.hold('agents', warmingFrame()), false, 'no last good content to keep');
});

test('a warm-up frame with no last good content renders as empty', () => {
  const api = makeHold();
  assert.equal(api.hold('advisory', warmingFrame()), false, 'fresh page during warm-up: nothing to keep');
});

test('the hold ends when the hive is ready again', () => {
  const api = makeHold();
  assert.equal(api.hold('runs', readyFrame()), false);
  assert.equal(api.hold('runs', warmingFrame()), true, 'held while warming');
  assert.equal(api.hold('runs', warmingFrame({ restartRefresh: null })), false, 'first fresh enumeration published: empty renders');
});

test('each section is empty exactly when its renderer would collapse it', () => {
  const api = makeHold();
  // tokens: renderTokens collapses on totals.sessions === 0 (backends-tokens.js)
  assert.equal(api.empty.tokens({ tokens: { totals: { sessions: 0 } } }), true);
  assert.equal(api.empty.tokens({ tokens: { totals: { sessions: 2 } } }), false);
  assert.equal(api.empty.tokens({}), true);
  // advisory: renderAdvisoryDigest collapses on a missing or zero-count digest
  assert.equal(api.empty.advisory({ advisoryDigest: { total_count: 0 } }), true);
  assert.equal(api.empty.advisory({ advisoryDigest: { total_count: 1 } }), false);
  assert.equal(api.empty.advisory({}), true);
  // runs: renderRuns still draws run history when the live list is empty
  assert.equal(api.empty.runs({ runs: [], runHistory: { recent: [{ key: 'h1' }] } }), false);
  assert.equal(api.empty.runs({ runs: [], runHistory: { recent: [] } }), true);
  // hive-advice / fleet-report: the renderers hide the section on empty lists
  assert.equal(api.empty['hive-advice']({ hiveAdvice: { recommendations: [] } }), true);
  assert.equal(api.empty['hive-advice']({ hiveAdvice: { recommendations: [{}] } }), false);
  assert.equal(api.empty['fleet-report']({ fleetReport: { reports: [], recoveries: [] } }), true);
  assert.equal(api.empty['fleet-report']({ fleetReport: { reports: [], recoveries: [{}] } }), false);
  // an unknown key never holds
  assert.equal(api.hold('unknown-key', warmingFrame()), false);
});

test('render() and the agent-status fast frame consult the hold', () => {
  // The status render path (refresh.js render()) gates every collapsible
  // section on the hold, and the fast agent-status frame (sse-bootstrap.js)
  // cannot bypass it for the agents section.
  for (const key of ['agents', 'tokens', 'advisory', 'repos', 'runs', 'hive-advice', 'fleet-report']) {
    assert.ok(html.includes(`dashboardWarmupHoldSection('${key}'`), `render() must consult the hold for ${key}`);
  }
  const begin = html.indexOf("source.addEventListener('agent-status',");
  const fastFrame = html.slice(begin, html.indexOf('source.addEventListener', begin + 1));
  assert.ok(fastFrame.includes("dashboardWarmupHoldSection('agents'"), 'the agent-status fast frame must consult the hold');
});
