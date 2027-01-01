// #21296: the scanner autoscale Settings control is the scanner-lane twin of
// the reviewer control. It must render owner-editable, read-only for everyone
// else, and surface the live /api/status.scannerAutoscale lane state.
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const src = fs.readFileSync(path.join(__dirname, 'static-src', 'js', 'config-helpers.js'), 'utf8');
// #29398: the autoscale Max hints read the fleet replica cap through
// maxAgentReplicas(), which the page bundle defines in config-state.js before
// config-helpers.js. The eval below has to provide the same function or the
// hints throw ReferenceError — the harness mirrors the bundle, not just one
// file.
const stateSrc = fs.readFileSync(path.join(__dirname, 'static-src', 'js', 'config-state.js'), 'utf8');

// Pull a top-level `function name(...) {...}` out of a source by brace matching.
function fn(s, name) {
  const start = s.indexOf('function ' + name + '(');
  assert.ok(start >= 0, name + ' not found');
  let i = s.indexOf('{', s.indexOf(')', start));
  let depth = 0;
  for (; i < s.length; i++) {
    if (s[i] === '{') depth++;
    else if (s[i] === '}' && --depth === 0) return s.slice(start, i + 1);
  }
  throw new Error('unbalanced ' + name);
}
const consts = (s, names) => names.map(n => s.match(new RegExp('const ' + n + ' = [^;]+;'))[0]).join('\n');

const win = {};
const esc = s => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/"/g, '&quot;');
const yamlHint = p => `[${p}]`;
// The real mark carries the help text; the harness only renders the ?, so the
// strings are collected for the hint assertions below.
const helpTexts = [];
const settingHelpMark = (topic, key, label, help) => { helpTexts.push(String(help)); return `?${topic}`; };
const formatDashboardTime = () => '12:00 UTC';
const dashboardRoleAtLeast = (role, need) => role === need || role === 'owner';

const body = [
  consts(stateSrc, ['MAX_AGENT_REPLICAS_DEFAULT']),
  fn(stateSrc, 'maxAgentReplicas'),
  consts(src, ['SCANNER_AUTOSCALE_DEFAULTS']),
  fn(src, 'renderScannerAutoscale'),
  fn(src, 'scannerAutoscaleDecisionText'),
  'return { renderScannerAutoscale };',
].join('\n');
const api = new Function('window', 'esc', 'yamlHint', 'settingHelpMark', 'formatDashboardTime', 'dashboardRoleAtLeast', body)(
  win, esc, yamlHint, settingHelpMark, formatDashboardTime, dashboardRoleAtLeast
);

const scannerCfg = {
  autoscale: { enabled: true, min: 1, max: 3, target_backlog_per_scanner: 2, cooldown: '5m' },
};

test('owner sees an editable control that names every scanner.autoscale knob', () => {
  win._hiveRole = 'owner';
  win._lastStatus = {};
  const h = api.renderScannerAutoscale(scannerCfg);
  assert.match(h, /id="scanner-autoscale"/);
  assert.match(h, /data-action="toggleScannerAutoscaleEnabled"/);
  assert.doesNotMatch(h, /config-toggle-switch on disabled/);
  assert.doesNotMatch(h, /<input[^>]* disabled/);
  for (const leaf of ['enabled', 'min', 'max', 'target_backlog_per_scanner', 'scale_up_cycles', 'scale_down_cycles', 'cooldown', 'cpu_per_scanner', 'mem_per_scanner_mb']) {
    assert.ok(h.includes('scanner.autoscale.' + leaf), 'missing scanner.autoscale.' + leaf);
  }
  assert.match(h, /data-change-action="markDirtyScannerAutoscale"/);
});

test('non-owner gets the same control, read-only', () => {
  win._hiveRole = 'read';
  win._lastStatus = {};
  const h = api.renderScannerAutoscale(scannerCfg);
  assert.match(h, /config-toggle-switch on disabled/);
  assert.match(h, /<input[^>]* disabled/);
});

test('disabled lane shows the toggle but no band fields', () => {
  win._hiveRole = 'owner';
  win._lastStatus = {};
  const h = api.renderScannerAutoscale({ autoscale: { enabled: false } });
  assert.match(h, /aria-checked="false"/);
  assert.doesNotMatch(h, /scanner\.autoscale\.min/);
});

test('live line reflects current, target, draining and last decision', () => {
  win._hiveRole = 'owner';
  win._lastStatus = {
    scannerAutoscale: {
      enabled: true, current: 2, target: 3, min: 1, max: 4,
      draining: ['scanner-3'], backlog: 7,
      lastDecision: { action: 'scale-up', from: 2, to: 3, agent: 'scanner-3', reason: 'backlog=7' },
    },
  };
  const h = api.renderScannerAutoscale(scannerCfg);
  assert.match(h, /Now: <strong>2<\/strong> scanners/);
  assert.match(h, /target 3, band 1–4/);
  assert.match(h, /draining scanner-3/);
  assert.match(h, /2→3 scale-up scanner-3/);
  assert.match(h, /backlog 7/);
});

test('Max hint names the live fleet replica cap, and falls back to 5 before the boot fetch answers', () => {
  win._hiveRole = 'owner';
  win._lastStatus = {};
  win._maxAgentReplicas = 7;
  api.renderScannerAutoscale(scannerCfg);
  assert.ok(helpTexts.some(t => t.includes('capped at the fleet replica limit (7, max_agent_replicas)')),
    'the Max scanners help text should name the live cap');
  delete win._maxAgentReplicas;
  api.renderScannerAutoscale(scannerCfg);
  assert.ok(helpTexts.some(t => t.includes('capped at the fleet replica limit (5, max_agent_replicas)')),
    'the Max scanners help text should fall back to the default cap');
});
