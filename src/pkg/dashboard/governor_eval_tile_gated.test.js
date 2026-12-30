const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

// #28741: the governor panel's Head-to-head (eval) tile renders — and its
// endpoint is requested — only while status.features.contribute_eval says the
// operator switched evaluation mode on. With the feature off (the default),
// the panel shows no empty eval box and never fetches its results.
const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');
function grab(name) {
  const m = html.match(new RegExp('function ' + name + '\\([\\s\\S]*?\\n    }\\n'));
  assert.ok(m, name + ' not found');
  return m[0];
}
const src = ['governorEvalHeadToHeadEnabled', 'renderGovernor'].map(grab).join('\n');
const id = s => String(s ?? '');

let evalLoads = 0;
let evalTileRenders = 0;
const stubs = {
  window: {},
  sparkline: () => '',
  setSidebarPairBadge: () => {},
  overviewKPIGovernorFallbackEquations: () => ({}),
  renderActionableEquationSubline: () => '',
  governorPressureBarBoundaries: () => ({ max: 30, pressurePct: 0, quietPct: 10, busyPct: 40, surgePct: 70 }),
  GOVERNOR_MODES: ['idle', 'quiet', 'busy', 'surge'],
  GOVERNOR_MODE_COLORS: {},
  formatDashboardDateTime: () => '',
  sparkSvg: () => '',
  formatFixTime: () => '—',
  escapeHtml: id,
  esc: id,
  loadGovernorPRModels: () => {},
  loadGovernorPRModelsSummary: () => {},
  govPRModelsWindow: '7d',
  loadReviewerAccuracy: () => {},
  governorBoostNeedsRefresh: () => false,
  loadGovernorBoost: () => {},
  renderGovernorBoost: () => '',
  govBoost: null,
  fleetRunStatHtml: () => '',
  webhookGovStatHtml: () => '',
  formatGovernorNextRun: () => '',
  governorModeGradient: () => '',
  renderBudgetBar: () => '',
  renderGovernorPRModelsTile: () => '',
  loadGovernorEvalHeadToHead: () => { evalLoads++; },
  renderGovernorEvalHeadToHeadTile: () => { evalTileRenders++; return '<div id="gov-eval-h2h-stub"></div>'; },
  renderReviewerAccuracyTile: () => '',
  renderCadenceMatrix: () => '',
  sectionCardShell: (opts, body) => body,
  DASHBOARD_SECTION_CARD_CONFIG: { governor: { settingsHtml: '' } },
  applySectionCollapse: () => {},
  contributorFirstFactsHtml: () => '',
  standbyPauseFactsHtml: () => '',
};

function renderGovernorSection(data) {
  const el = { className: '', innerHTML: '' };
  const doc = { getElementById: x => (x === 'governor' ? el : null) };
  const names = Object.keys(stubs);
  const fn = new Function('document', ...names, src + '; return renderGovernor;')(doc, ...names.map(n => stubs[n]));
  fn(data.governor || { active: true, mode: 'idle' }, [], data);
  return el;
}

test('evaluation mode off: no tile, no results request', () => {
  evalLoads = 0;
  evalTileRenders = 0;
  // Off is both an explicit false and an older spoke that ships no features
  // block at all: neither may render the box.
  for (const features of [undefined, {}, { contribute_eval: false }]) {
    const el = renderGovernorSection({ governor: { active: true, mode: 'idle' }, features });
    assert.doesNotMatch(el.innerHTML, /gov-eval-h2h-stub/, 'the eval tile rendered while evaluation mode is off (' + JSON.stringify(features) + ')');
  }
  assert.strictEqual(evalLoads, 0, 'the eval results endpoint was requested while evaluation mode is off');
  assert.strictEqual(evalTileRenders, 0, 'the eval tile body was rendered while evaluation mode is off');
});

test('evaluation mode on: tile renders and results are requested', () => {
  evalLoads = 0;
  evalTileRenders = 0;
  const el = renderGovernorSection({ governor: { active: true, mode: 'idle' }, features: { contribute_eval: true } });
  assert.match(el.innerHTML, /gov-eval-h2h-stub/, 'the eval tile did not render while evaluation mode is on');
  assert.strictEqual(evalLoads, 1, 'the eval results were not requested while evaluation mode is on');
  assert.strictEqual(evalTileRenders, 1, 'the eval tile body was not rendered while evaluation mode is on');
});
