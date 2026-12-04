// #21296: the scanner autoscale Settings control renders editable for an
// owner, read-only for everyone else, and reflects /api/status.scannerAutoscale.
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const js = n => fs.readFileSync(path.join(__dirname, 'static-src', 'js', n), 'utf8');
const helpers = js('config-helpers.js');
const gov = js('governor-view.js');
const features = js('config-features.js');
const save = js('linear-repos-save.js');

function fn(src, name) {
  const start = src.indexOf('function ' + name + '(');
  assert.ok(start >= 0, name + ' not found');
  let i = src.indexOf('{', src.indexOf(')', start));
  let depth = 0;
  for (; i < src.length; i++) {
    if (src[i] === '{') depth++;
    else if (src[i] === '}' && --depth === 0) return src.slice(start, i + 1);
  }
  throw new Error('unbalanced ' + name);
}
function consts(src, names) {
  return names.map(n => src.match(new RegExp('const ' + n + ' = [^;]+;'))[0]).join('\n');
}

const win = {};
const state = { data: {}, dirty: {} };
const esc = s => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/"/g, '&quot;');
const body = [
  consts(helpers, ['SCANNER_AUTOSCALE_DEFAULTS']),
  fn(gov, 'dashboardRoleAtLeast'),
  fn(helpers, 'reviewerAutoscaleDecisionText'),
  fn(helpers, 'scannerAutoscaleState'),
  fn(helpers, 'markDirtyScannerAutoscale'),
  fn(helpers, 'renderScannerAutoscale'),
  'function markDirty(section, key, value) { if (!_configState.dirty[section]) _configState.dirty[section] = {}; _configState.dirty[section][key] = value; }',
  'return { renderScannerAutoscale, markDirtyScannerAutoscale };',
].join('\n');
const api = new Function('window', '_configState', 'esc', 'yamlHint', 'settingHelpMark', 'formatDashboardTime', body)(
  win, state, esc, p => `<code class="yaml-hint">${p}</code>`, () => '', () => '12:00');

const enabled = { autoscale: { enabled: true, min: 1, max: 3 }, agent: 'scanner', replica_cap: 5 };

test('owner: switch and fields are editable and every leaf is wired', () => {
  win._hiveRole = 'owner';
  const h = api.renderScannerAutoscale(enabled);
  assert.ok(h.includes('id="scanner-autoscale"'));
  assert.ok(h.includes('data-action="toggleScannerAutoscaleEnabled"'));
  assert.ok(!/config-toggle-switch[^"]*disabled/.test(h));
  assert.ok(!/<input[^>]* disabled/.test(h));
  assert.ok(!h.includes('read-only for your role'));
  for (const leaf of ['enabled', 'min', 'max', 'target_backlog_per_scanner', 'scale_up_cycles', 'scale_down_cycles', 'cooldown', 'cpu_per_scanner', 'mem_per_scanner_mb']) {
    assert.ok(h.includes('scanner.autoscale.' + leaf), 'missing ' + leaf);
  }
});

test('non-owner: switch and every input are disabled', () => {
  for (const role of ['read', 'read-write', 'merger', undefined]) {
    win._hiveRole = role;
    const h = api.renderScannerAutoscale(enabled);
    assert.ok(/config-toggle-switch[^"]* disabled/.test(h), 'switch enabled for ' + role);
    const inputs = h.match(/<input[^>]*>/g) || [];
    assert.ok(inputs.length > 0);
    for (const input of inputs) assert.ok(input.includes(' disabled'), 'input editable for ' + role + ': ' + input);
    assert.ok(h.includes('read-only for your role'));
  }
});

test('off by default: no band fields until the switch is on', () => {
  win._hiveRole = 'owner';
  const h = api.renderScannerAutoscale({ autoscale: {} });
  assert.ok(h.includes('aria-checked="false"'));
  assert.ok(!h.includes('scanner.autoscale.min'));
});

test('reflects /api/status.scannerAutoscale', () => {
  win._hiveRole = 'owner';
  win._lastStatus = { scannerAutoscale: { enabled: true, current: 2, target: 3, min: 1, max: 4, draining: ['scanner-3'], backlog: 7, lastDecision: { from: 2, to: 3, action: 'scale-up', reason: 'backlog=7' } } };
  const h = api.renderScannerAutoscale(enabled);
  assert.ok(h.includes('<strong>2</strong> scanners'));
  assert.ok(h.includes('target 3'));
  assert.ok(h.includes('draining scanner-3'));
  assert.ok(h.includes('backlog 7'));
  assert.ok(h.includes('2→3 scale-up (backlog=7)'));
  delete win._lastStatus;
});

test('edits stage only the changed keys on the scanner section', () => {
  state.dirty = {};
  api.markDirtyScannerAutoscale('max', 4);
  api.markDirtyScannerAutoscale('cooldown', '10m');
  assert.deepStrictEqual(state.dirty, { scanner: { autoscale: { max: 4, cooldown: '10m' } } });
});

test('wired into the Review Gate and saved through /api/config/scanner', () => {
  assert.ok(features.includes('renderScannerAutoscale((_configState.data || {}).scanner)'));
  assert.ok(save.includes("section === 'scanner'"));
  assert.ok(save.includes("fetch('/api/config/scanner'"));
});
