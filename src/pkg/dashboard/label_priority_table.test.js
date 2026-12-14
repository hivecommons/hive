// Label priorities table (governor.labels.priority, hivecommons/hive#22215):
// state staging, default fallback and pre-save validation.
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const src = fs.readFileSync(path.join(__dirname, 'static-src', 'js', 'config-governor.js'), 'utf8');

function load({ labelPriority = null, labelPriorityDefaults = [{ label: 'priority/critical-urgent', priority: 'urgent' }, { label: 'kind/bug', priority: 'none' }] } = {}) {
  const state = { data: { labelPriority, labelPriorityDefaults }, dirty: {} };
  const staged = [];
  // config-governor.js runs an IIFE at load (the threshold drag wiring)
  // that only needs document.addEventListener to exist.
  const document = { addEventListener: () => {}, getElementById: () => null, querySelector: () => null, querySelectorAll: () => [] };
  const ctx = {
    _configState: state,
    document,
    markDirty: (section, key, value) => {
      staged.push([section, key, value]);
      if (!state.dirty[section]) state.dirty[section] = {};
      state.dirty[section][key] = value;
    },
    renderConfigTab: () => {},
    esc: s => String(s),
    showToast: () => {},
    // config-governor.js schedules background work at load; the test only
    // needs the call to resolve.
    dashboardScheduleWork: () => Promise.resolve(),
    console: { error: () => {} },
  };
  const body = src + '\nreturn {' + ['labelPriorityState', 'labelPriorityDefaults', 'labelPriorityConfigured', 'stageLabelPriority', 'labelPriorityEdit', 'labelPriorityAdd', 'labelPriorityRemove', 'labelPriorityRestoreDefaults', 'govLabelPriorityErrors', 'LABEL_PRIORITY_SCALE'].join(',') + '};';
  const api = new Function(...Object.keys(ctx), body)(...Object.values(ctx));
  return { api, state, staged };
}

test('absent mapping shows the seeded defaults without staging anything', () => {
  const { api, staged } = load({ labelPriority: null });
  assert.equal(api.labelPriorityConfigured(), false);
  assert.equal(api.labelPriorityState().length, 2);
  assert.equal(api.labelPriorityState()[0].label, 'priority/critical-urgent');
  assert.deepEqual(staged, []);
});

test('an edit re-stages the whole array under dirty.labels.label_priority', () => {
  const { api, state, staged } = load({ labelPriority: [{ label: 'sev1', priority: 'high' }] });
  api.labelPriorityEdit(0, 'priority', 'urgent');
  assert.deepEqual(staged[0], ['labels', 'label_priority', [{ label: 'sev1', priority: 'urgent' }]]);
  assert.deepEqual(state.dirty.labels.label_priority, [{ label: 'sev1', priority: 'urgent' }]);
  // A second edit builds on the staged array, not the saved one.
  api.labelPriorityEdit(0, 'label', ' sev2 ');
  assert.deepEqual(state.dirty.labels.label_priority, [{ label: 'sev2', priority: 'urgent' }]);
});

test('add, remove and restore defaults stage the full list', () => {
  const { api, state } = load({ labelPriority: [{ label: 'sev1', priority: 'urgent' }] });
  api.labelPriorityAdd();
  assert.equal(state.dirty.labels.label_priority.length, 2);
  assert.equal(state.dirty.labels.label_priority[1].label, '');
  api.labelPriorityRemove(0);
  assert.deepEqual(state.dirty.labels.label_priority, [{ label: '', priority: 'none' }]);
  api.labelPriorityRestoreDefaults();
  assert.deepEqual(state.dirty.labels.label_priority, [
    { label: 'priority/critical-urgent', priority: 'urgent' },
    { label: 'kind/bug', priority: 'none' },
  ]);
});

test('validation rejects blank, duplicate, hold and off-scale rows', () => {
  const { api } = load({ labelPriority: [{ label: 'sev1', priority: 'urgent' }, { label: 'SEV1', priority: 'low' }] });
  assert.match(api.govLabelPriorityErrors(), /more than once/);
  const blank = load({ labelPriority: [{ label: '  ', priority: 'urgent' }] });
  assert.match(blank.api.govLabelPriorityErrors(), /needs a label name/);
  const hold = load({ labelPriority: [{ label: 'hold', priority: 'urgent' }] });
  assert.match(hold.api.govLabelPriorityErrors(), /hands-off/);
  const bad = load({ labelPriority: [{ label: 'sev1', priority: 'extreme' }] });
  assert.match(bad.api.govLabelPriorityErrors(), /urgent, high, medium, low, none/);
  const good = load({ labelPriority: [{ label: 'sev1', priority: 'urgent' }, { label: 'cleanup', priority: 'none' }] });
  assert.equal(good.api.govLabelPriorityErrors(), null);
});
