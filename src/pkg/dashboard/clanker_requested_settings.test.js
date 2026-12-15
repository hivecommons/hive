// Settings → Labels/Repos clanker-requested controls (#23935): state defaults,
// staging of the hive-wide fields and the per-repository overrides, tier and
// account edits, and the settings-parity keys the controls expose.
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const src = fs.readFileSync(path.join(__dirname, 'static-src', 'js', 'config-governor.js'), 'utf8');
const esc = s => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
const rank = { read: 1, 'read-write': 2, merger: 3, owner: 4 };

function load(reporterTrust = {}, repos = {}, role = 'owner') {
  const markCalls = [];
  const toasts = [];
  const state = {
    data: { reporterTrust, repoClankerRequested: repos },
    dirty: {},
  };
  const names = [
    'reporterTrustState', 'stageReporterTrust', 'setClankerRequestedActionField', 'toggleClankerApprovedTier',
    'removeClankerAccount', 'repoClankerRequestedPayload', 'stageRepoClanker', 'setRepoClankerAction',
    'setRepoClankerTiers', 'setRepoClankerMessage', 'clearRepoClankerOverrides',
  ];
  const win = { _hiveRole: role };
  const ctx = {
    esc, window: win, document: { getElementById: () => null, addEventListener: () => {}, querySelector: () => null },
    dashboardRoleAtLeast: (have, want) => (rank[have] || (have === 'write' ? 2 : 0)) >= (rank[want] || (want === 'write' ? 2 : 0)),
    _configState: state,
    showToast: (m, k) => toasts.push([m, k]),
    markDirty: (section, key, value) => markCalls.push({ section, key, value }),
    renderConfigTab: () => {},
    hiveSplitLabelList: v => String(v || '').split(',').map(s => s.trim()).filter(Boolean),
    settingHelpMark: () => '', yamlHint: () => '', nonNilStrings: v => v || [],
    // The file schedules a stat-sources load at load time; the test does not.
    dashboardScheduleWork: () => Promise.resolve(), fetch: () => Promise.resolve({ ok: false, json: async () => ({}) }),
  };
  const body = src + '\nreturn {' + names.join(',') + ', _configState: undefined};';
  const api = new Function(...Object.keys(ctx), body)(...Object.values(ctx));
  api.state = state;
  api.markCalls = markCalls;
  api.toasts = toasts;
  return api;
}

test('state defaults to park and the default approved tiers', () => {
  const api = load();
  const st = api.reporterTrustState();
  assert.strictEqual(st.clankerRequestedAction, 'park');
  assert.deepStrictEqual(st.clankerRequestedApprovedTiers, ['trusted', 'merger', 'advisor']);
  assert.deepStrictEqual(st.clankerRequestedApprovedUsers, []);
});

test('staging the action sends every clanker field', () => {
  const api = load();
  api.setClankerRequestedActionField('close');
  const call = api.markCalls[api.markCalls.length - 1];
  assert.strictEqual(call.section, 'labels');
  assert.strictEqual(call.key, 'reporter_trust');
  assert.strictEqual(call.value.clanker_requested_action, 'close');
  assert.ok(Array.isArray(call.value.clanker_requested_approved_tiers));
  assert.ok('clanker_requested_approved_users' in call.value);
});

test('tier toggles keep GitHub tier order and drop unchecked tiers', () => {
  const api = load({ clankerRequestedApprovedTiers: ['trusted', 'merger'] });
  api.toggleClankerApprovedTier('advisor', true);
  let call = api.markCalls[api.markCalls.length - 1];
  assert.deepStrictEqual(call.value.clanker_requested_approved_tiers, ['trusted', 'merger', 'advisor']);
  api.toggleClankerApprovedTier('trusted', false);
  call = api.markCalls[api.markCalls.length - 1];
  assert.deepStrictEqual(call.value.clanker_requested_approved_tiers, ['merger', 'advisor']);
});

test('removing an approved account drops it by id', () => {
  const api = load({ clankerRequestedApprovedUsers: [{ id: 1, login: 'a' }, { id: 2, login: 'b' }] });
  api.removeClankerAccount('1');
  const call = api.markCalls[api.markCalls.length - 1];
  assert.deepStrictEqual(call.value.clanker_requested_approved_users, [{ id: 2, login: 'b' }]);
});

test('per-repo overrides send only the repositories the operator edited', () => {
  const api = load({}, {
    'org/a': { effective: { action: 'park' }, value: { action: 'close' } },
    'org/b': { effective: { action: 'park' } },
  });
  api.setRepoClankerAction('org/b', 'report');
  const call = api.markCalls[api.markCalls.length - 1];
  assert.strictEqual(call.section, 'repos');
  assert.strictEqual(call.key, 'repoClankerRequested');
  assert.deepStrictEqual(call.value, { 'org/b': { action: 'report' } });
  assert.ok(!('org/a' in call.value), 'an untouched repo is never cleared');
});

test('inherit clears a field, none is an explicit empty tier set', () => {
  const api = load({}, { 'org/a': { effective: { action: 'close' }, value: { action: 'close' } } });
  api.setRepoClankerTiers('org/a', 'none');
  assert.deepStrictEqual(api.repoClankerRequestedPayload()['org/a'].approvedTiers, []);
  api.setRepoClankerTiers('org/a', 'trusted, merger');
  assert.deepStrictEqual(api.repoClankerRequestedPayload()['org/a'].approvedTiers, ['trusted', 'merger']);
  api.setRepoClankerTiers('org/a', '');
  assert.ok(!('approvedTiers' in api.repoClankerRequestedPayload()['org/a']), 'blank inherits');
  api.setRepoClankerAction('org/a', 'inherit');
  assert.ok(!('action' in api.repoClankerRequestedPayload()['org/a']), 'inherit drops the action override');
});

test('clearing all overrides sends null for that repository', () => {
  const api = load({}, { 'org/a': { effective: { action: 'close' }, value: { action: 'close', closeMessage: 'x' } } });
  api.clearRepoClankerOverrides('org/a');
  assert.strictEqual(api.repoClankerRequestedPayload()['org/a'], null);
});

test('read-only role cannot stage a per-repo override', () => {
  const api = load({}, { 'org/a': { effective: { action: 'park' } } }, 'read');
  api.setRepoClankerAction('org/a', 'close');
  assert.strictEqual(api.markCalls.length, 0);
  assert.ok(api.toasts.length > 0);
});

test('the controls expose every new settings-parity key', () => {
  for (const key of [
    'project.issue_filter.reporter_trust.clanker_requested_action',
    'project.issue_filter.reporter_trust.clanker_requested_approved_tiers[]',
    'project.issue_filter.reporter_trust.clanker_requested_approved_users[].id',
    'project.issue_filter.reporter_trust.clanker_requested_approved_users[].login',
    'project.issue_filter.reporter_trust.clanker_requested_close_message',
    'project.issue_filter.reporter_trust.clanker_requested_park_message',
    'project.repo_policies[].clanker_requested_action',
    'project.repo_policies[].clanker_requested_approved_tiers[]',
    'project.repo_policies[].clanker_requested_approved_users[].id',
    'project.repo_policies[].clanker_requested_approved_users[].login',
    'project.repo_policies[].clanker_requested_close_message',
    'project.repo_policies[].clanker_requested_park_message',
  ]) {
    assert.ok(src.includes(key), 'control markup references ' + key);
  }
});
