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

function load(reporterTrust = {}, repos = {}, role = 'owner', extra = {}) {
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
    'clankerBacklogOffered', 'clankerBacklogButtonHtml', 'openClankerBacklogDialog',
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
    hiveConfirm: async () => false, _inceptionAuthHeaders: () => ({}),
  };
  Object.assign(ctx, extra);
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

// Close the parked backlog on demand (hivecommons/hive#24140).
function backlogHarness(responses, answers = []) {
  const calls = [];
  const dialogs = [];
  const fetch = async (url, init) => {
    calls.push({ url, body: JSON.parse(init.body) });
    const next = responses.shift();
    return { ok: next.status >= 200 && next.status < 300, status: next.status, json: async () => next.body };
  };
  const hiveConfirm = async cfg => { dialogs.push(cfg); return answers.length ? answers.shift() : true; };
  return { calls, dialogs, extra: { fetch, hiveConfirm } };
}
const pr = (number, login) => ({ number, title: 'PR ' + number, authorLogin: login, authorId: number });

test('the backlog action is offered on park and close repositories only', () => {
  const api = load();
  assert.ok(api.clankerBacklogOffered('park'));
  assert.ok(api.clankerBacklogOffered('close'));
  assert.ok(!api.clankerBacklogOffered('report'));
  assert.ok(!api.clankerBacklogOffered('off'));
  assert.ok(!api.clankerBacklogOffered(''));
  assert.match(api.clankerBacklogButtonHtml('org/a', 'park'), /data-action="openClankerBacklogDialog"/);
  assert.match(api.clankerBacklogButtonHtml('org/a', 'close'), /data-arg0="org\/a"/);
  assert.strictEqual(api.clankerBacklogButtonHtml('org/a', 'report'), '');
  assert.strictEqual(api.clankerBacklogButtonHtml('org/a', 'off'), '');
});

test('the backlog action is hidden from and refused to a non-owner', async () => {
  const h = backlogHarness([]);
  const api = load({}, {}, 'read-write', h.extra);
  assert.strictEqual(api.clankerBacklogButtonHtml('org/a', 'park'), '');
  const res = await api.openClankerBacklogDialog('org/a');
  assert.strictEqual(res.closed, false);
  assert.strictEqual(h.calls.length, 0, 'no request is sent');
});

test('the operator sees the list first and the confirm carries its fingerprint', async () => {
  const h = backlogHarness([
    { status: 200, body: { prs: [pr(7, 'bot')], fingerprint: 'fp1' } },
    { status: 200, body: { queued: 1, fingerprint: 'fp1' } },
  ]);
  const api = load({}, {}, 'owner', h.extra);
  const res = await api.openClankerBacklogDialog('org/a');
  assert.deepStrictEqual(res, { closed: true, queued: 1 });
  assert.strictEqual(h.calls[0].url, '/api/clanker-requested/backlog/preview');
  assert.deepStrictEqual(h.calls[0].body, { repo: 'org/a' });
  assert.strictEqual(h.dialogs.length, 1);
  assert.match(h.dialogs[0].message, /#7 PR 7 \(@bot\)/);
  assert.strictEqual(h.calls[1].url, '/api/clanker-requested/backlog/confirm');
  assert.deepStrictEqual(h.calls[1].body, { repo: 'org/a', fingerprint: 'fp1' });
});

test('cancelling the dialog closes nothing', async () => {
  const h = backlogHarness([{ status: 200, body: { prs: [pr(7, 'bot')], fingerprint: 'fp1' } }], [false]);
  const api = load({}, {}, 'owner', h.extra);
  const res = await api.openClankerBacklogDialog('org/a');
  assert.strictEqual(res.closed, false);
  assert.strictEqual(h.calls.length, 1, 'only the preview was sent');
});

test('a changed list is refused, shown again, and confirmed with the new fingerprint', async () => {
  const h = backlogHarness([
    { status: 200, body: { prs: [pr(7, 'bot')], fingerprint: 'fp1' } },
    { status: 409, body: { error: 'changed', prs: [pr(7, 'bot'), pr(9, 'bot2')], fingerprint: 'fp2' } },
    { status: 200, body: { queued: 2, fingerprint: 'fp2' } },
  ]);
  const api = load({}, {}, 'owner', h.extra);
  const res = await api.openClankerBacklogDialog('org/a');
  assert.deepStrictEqual(res, { closed: true, queued: 2 });
  assert.strictEqual(h.dialogs.length, 2, 'the new list is shown before anything closes');
  assert.match(h.dialogs[1].message, /list changed/);
  assert.match(h.dialogs[1].message, /#9 PR 9/);
  assert.deepStrictEqual(h.calls[2].body, { repo: 'org/a', fingerprint: 'fp2' });
});

test('declining the changed list leaves the backlog untouched', async () => {
  const h = backlogHarness([
    { status: 200, body: { prs: [pr(7, 'bot')], fingerprint: 'fp1' } },
    { status: 409, body: { prs: [pr(9, 'bot2')], fingerprint: 'fp2' } },
  ], [true, false]);
  const api = load({}, {}, 'owner', h.extra);
  const res = await api.openClankerBacklogDialog('org/a');
  assert.strictEqual(res.closed, false);
  assert.strictEqual(h.calls.filter(c => c.url.endsWith('/confirm')).length, 1, 'no second confirm');
});

test('an empty backlog opens no dialog', async () => {
  const h = backlogHarness([{ status: 200, body: { prs: [], fingerprint: 'e' } }]);
  const api = load({}, {}, 'owner', h.extra);
  const res = await api.openClankerBacklogDialog('org/a');
  assert.strictEqual(res.reason, 'empty');
  assert.strictEqual(h.dialogs.length, 0);
});

test('a refused preview (report or off repository) opens no dialog', async () => {
  const h = backlogHarness([{ status: 400, body: { error: 'not offered' } }]);
  const api = load({}, {}, 'owner', h.extra);
  const res = await api.openClankerBacklogDialog('org/a');
  assert.strictEqual(res.reason, 'preview');
  assert.strictEqual(h.dialogs.length, 0);
  assert.ok(api.toasts.some(t => t[0] === 'not offered'));
});
