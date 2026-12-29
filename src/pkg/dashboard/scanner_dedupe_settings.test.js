// #28019: the Settings switch for the dedupe-action sweep.
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const src = fs.readFileSync(path.join(__dirname, 'static-src', 'js', 'config-helpers.js'), 'utf8');
const features = fs.readFileSync(path.join(__dirname, 'static-src', 'js', 'config-features.js'), 'utf8');

function fn(name) {
  const start = src.indexOf('function ' + name + '(');
  assert.ok(start >= 0, name + ' not found');
  let depth = 0;
  for (let i = src.indexOf('{', src.indexOf(')', start)); i < src.length; i++) {
    if (src[i] === '{') depth++;
    else if (src[i] === '}' && --depth === 0) return src.slice(start, i + 1);
  }
  throw new Error('unbalanced ' + name);
}

function load(role, scanner) {
  const state = { data: { scanner }, dirty: {} };
  const markDirty = (section, key, value) => { (state.dirty[section] = state.dirty[section] || {})[key] = value; };
  const api = new Function('window', '_configState', 'document', 'yamlHint', 'settingHelpMark', 'dashboardRoleAtLeast', 'markDirty',
    fn('toggleDedupeFindings') + '\n' + fn('renderDedupeFindings') + '\nreturn { toggleDedupeFindings, renderDedupeFindings };')(
    { _hiveRole: role }, state, { getElementById: () => null }, p => `[${p}]`, () => '?', (have, need) => have === need, markDirty);
  return { state, api };
}

test('the owner can switch dedupe findings on and off', () => {
  const { state, api } = load('owner', { autoscale: { max: 3 } });
  assert.match(api.renderDedupeFindings(state.data.scanner), /aria-checked="false"/);
  assert.match(api.renderDedupeFindings(state.data.scanner), /\[scanner\.act_on_dedupe_findings\]/);
  api.toggleDedupeFindings();
  assert.deepStrictEqual(state.dirty, { scanner: { act_on_dedupe_findings: true } });
  assert.match(api.renderDedupeFindings(state.data.scanner), /aria-checked="true"/);
  api.toggleDedupeFindings();
  assert.deepStrictEqual(state.dirty, { scanner: { act_on_dedupe_findings: false } });
});

test('everyone else sees it read-only', () => {
  const { state, api } = load('read', { act_on_dedupe_findings: true });
  assert.match(api.renderDedupeFindings(state.data.scanner), /config-toggle-switch on disabled/);
  api.toggleDedupeFindings();
  assert.deepStrictEqual(state.dirty, {});
});

test('the switch is shown in the Scanner lane group', () => {
  assert.match(features, /renderScannerAutoscale\(.*\n.*renderDedupeFindings\(\(_configState\.data \|\| \{\}\)\.scanner\)/);
});
