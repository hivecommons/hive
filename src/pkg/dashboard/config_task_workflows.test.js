// Settings → Workflows → Task workflows (#20646): role gating, escaping,
// DAG staging, kick matching and the settings rows' search keys.
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const src = fs.readFileSync(path.join(__dirname, 'static-src', 'js', 'config-task-workflows.js'), 'utf8');
const esc = s => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
const rank = { read: 1, 'read-write': 2, merger: 3, owner: 4 };
const win = { _hiveRole: 'read' };

function load() {
  const names = ['_twf', 'twfLevels', 'twfKickFor', 'twfRenderRun', 'twfResultJson', 'twfFailureText', 'twfGraphHtml', 'twfRenderRuns', 'twfRenderSettings', 'twfCanRun', 'twfOwner'];
  return new Function('esc', 'window', 'dashboardRoleAtLeast', 'formatDashboardDateTime', 'formatDashboardDate', 'kickHistoryUrl',
    src + '\nreturn {' + names.join(',') + '};')(esc, win, (role, tier) => (rank[role] || 0) >= (rank[tier] || 0),
    v => String(v), v => String(v), a => '/agents/' + encodeURIComponent(a) + '/kicks');
}

const HOSTILE = '<img src=x onerror=alert(1)>';
const run = {
  id: 'r-1', workflow: 'regression', status: 'running', revision: 2, params: { build: HOSTILE },
  trigger: { kind: 'token', by: HOSTILE }, created_at: '2026-11-30T02:00:00Z',
  spec: { spec: { steps: [{ id: 'deploy' }, { id: 'test-a', depends_on: ['deploy'] }, { id: 'test-b', depends_on: ['deploy'] }, { id: 'report', depends_on: ['test-a', 'test-b'] }] } },
  steps: [
    { id: 'deploy', status: 'succeeded', result: HOSTILE, attempts: [{ n: 1, agent: HOSTILE, status: 'succeeded', reason: HOSTILE, kicked_at: '2026-11-30T02:00:01Z', finished_at: '2026-11-30T02:03:00Z' }] },
    { id: 'test-a', status: 'awaiting-approval' }, { id: 'test-b', status: 'pending' }, { id: 'report', status: 'pending' },
  ],
};

test('steps are staged by dependency depth', () => {
  const api = load();
  assert.deepStrictEqual(api.twfLevels(run.spec.spec.steps).map(c => c.map(s => s.id)), [['deploy'], ['test-a', 'test-b'], ['report']]);
});

test('kick matching picks the kick that delivered the attempt', () => {
  const api = load();
  const kicks = [{ started_at: '2026-11-30T01:00:00Z', summary: 'old' }, { started_at: '2026-11-30T02:00:03Z', summary: 'this' }];
  assert.strictEqual(api.twfKickFor(kicks, '2026-11-30T02:00:01Z').summary, 'this');
  assert.strictEqual(api.twfKickFor([{ started_at: '2026-11-30T09:00:00Z' }], '2026-11-30T02:00:01Z'), null);
});

test('run page escapes agent text and offers a kick log per kicked attempt', () => {
  const api = load();
  win._hiveRole = 'owner';
  api._twf.run = run; api._twf.name = 'regression';
  const html = api.twfRenderRun(true);
  assert.ok(!html.includes('<img'), 'no raw agent markup');
  assert.ok(html.includes('&lt;img'), 'escaped');
  assert.ok(html.includes('data-action="twfLoadKickLog" data-arg0="r-1/deploy/1"'));
});

test('cancel and re-run follow the merger role; approve stays owner-only', () => {
  const api = load();
  api._twf.run = run; api._twf.name = 'regression';
  win._hiveRole = 'merger';
  let html = api.twfRenderRun(false);
  assert.ok(html.includes('data-action="twfCancel"'), 'merger may cancel');
  assert.ok(!html.includes('data-action="twfApprove"'), 'merger may not approve');
  win._hiveRole = 'read';
  html = api.twfRenderRun(false);
  assert.ok(!html.includes('twfCancel') && !html.includes('twfRerun'), 'read gets no actions');
  win._hiveRole = 'merger';
  api._twf.run = Object.assign({}, run, { status: 'failed' });
  assert.ok(api.twfRenderRun(false).includes('data-action="twfRerun"'));
  win._hiveRole = 'owner';
  api._twf.run = run;
  assert.ok(api.twfRenderRun(true).includes('data-action="twfApprove" data-arg0="test-a"'));
});

test('runs page: merger runs on defaults, owner may set params', () => {
  const api = load();
  api._twf.name = 'regression'; api._twf.runs = [];
  api._twf.def = { enabled: true, workflow: { spec: { params: [{ name: 'build', required: true }] } } };
  win._hiveRole = 'merger';
  let html = api.twfRenderRuns(false);
  assert.ok(html.includes('data-action="twfStartRun"') && !html.includes('data-param="build"'));
  win._hiveRole = 'owner';
  api._twf.settings = { effective: { trigger_tokens_enabled: false } };
  html = api.twfRenderRuns(true);
  assert.ok(html.includes('data-param="build"'));
  win._hiveRole = 'read';
  assert.ok(!api.twfRenderRuns(false).includes('twfStartRun'));
});

test('runs page: display_name labels text and select inputs, escaped, with name as fallback', () => {
  const api = load();
  win._hiveRole = 'owner';
  api._twf.name = 'regression'; api._twf.runs = [];
  api._twf.settings = { effective: { trigger_tokens_enabled: false } };
  api._twf.def = { enabled: true, workflow: { spec: { params: [
    { name: 'image_name', display_name: 'Image Name', required: true },
    { name: 'skip_install', display_name: HOSTILE, enum: ['true', 'false'] },
    { name: 'cluster_url' },
  ] } } };
  const html = api.twfRenderRuns(true);
  assert.ok(html.includes('<label class="config-field">Image Name *<input type="text" class="twf-param" data-param="image_name"'), 'text input label');
  assert.ok(html.includes(`<label class="config-field">${esc(HOSTILE)}<select class="twf-param" data-param="skip_install"`), 'select label, escaped');
  assert.ok(!html.includes('<img'), 'no raw markup');
  assert.ok(html.includes('<label class="config-field">cluster_url<input'), 'falls back to name');
});

test('runs page: params with a group render under named sections, once each, ungrouped stay flat', () => {
  const api = load();
  win._hiveRole = 'owner';
  api._twf.name = 'connector-migration-validation'; api._twf.runs = [];
  api._twf.settings = { effective: { trigger_tokens_enabled: false } };
  api._twf.def = { enabled: true, workflow: { spec: { params: [
    { name: 'old_image_name', group: 'Install old image', required: true },
    { name: 'old_namespace', group: 'Install old image', required: true },
    { name: 'new_image_name', group: 'Install new image', required: true },
    { name: 'new_namespace', group: 'Install new image', required: true },
    { name: 'exported_flow_path', group: HOSTILE, required: true },
    { name: 'test_manifest', group: 'Validate migration', required: true },
    { name: 'dry_run' },
  ] } } };
  const html = api.twfRenderRuns(true);
  const count = (needle) => html.split(needle).length - 1;
  // Sections appear in first-appearance order with escaped headings.
  const stages = [html.indexOf('<h4 class="twf-col-head">Install old image</h4>'), html.indexOf('<h4 class="twf-col-head">Install new image</h4>'), html.indexOf(`<h4 class="twf-col-head">${esc(HOSTILE)}</h4>`), html.indexOf('<h4 class="twf-col-head">Validate migration</h4>')];
  assert.ok(stages.every(i => i >= 0), 'every section heading renders, escaped');
  assert.ok(stages.every((v, i) => i === 0 || v > stages[i - 1]), 'sections in declaration order');
  // A shared param is one input, filed under its own section only.
  assert.strictEqual(count('data-param="new_namespace"'), 1, 'param entered once');
  assert.ok(count('data-param="old_namespace"') === 1 && count('data-param="dry_run"') === 1);
  // Grouped fields sit inside their section block; ungrouped stay flat.
  assert.ok(html.includes('<div class="twf-run-group"><h4 class="twf-col-head">Install old image</h4><label class="config-field">old_image_name *<input'), 'group wraps its fields');
  assert.ok(html.includes('<label class="config-field">dry_run<input'), 'ungrouped param stays unsectioned');
  assert.ok(!html.includes('<img'), 'no raw markup');
});

test('every knob row carries its workflow.tasks search key', () => {
  const api = load();
  api._twf.settings = { saved: {}, effective: {}, env_overrides: {} };
  const html = api.twfRenderSettings(true);
  for (const k of ['enabled', 'max_concurrent_steps', 'max_active_runs', 'default_step_timeout', 'report_grace', 'schedules_enabled', 'trigger_tokens_enabled', 'retention_runs', 'retention_days']) {
    assert.ok(html.includes(`data-setting-key="workflow.tasks.${k}"`), k);
  }
});

test('the shown-once token can be dismissed', () => {
  const api = load();
  win._hiveRole = 'owner';
  api._twf.name = 'regression'; api._twf.runs = []; api._twf.def = { enabled: true, workflow: { spec: {} } };
  api._twf.settings = { effective: { trigger_tokens_enabled: true } };
  api._twf.newToken = 'htw_secret';
  const html = api.twfRenderRuns(true);
  assert.ok(html.includes('htw_secret') && html.includes('data-action="twfForgetToken"'));
});

test('run page: graph, failure details, structured result, and Resume on a failed run', () => {
  const api = load();
  win._hiveRole = 'merger';
  const failedRun = Object.assign({}, run, {
    status: 'failed', resumed_from: 'r-0',
    spec: { spec: { steps: [{ id: 'deploy', prompt: 'Deploy {{params.build}}' }, { id: 'test-a', depends_on: ['deploy'], run: 'always' }] } },
    steps: [
      { id: 'deploy', status: 'succeeded', reused: true, result: '{"url":"http://x"}' },
      { id: 'test-a', status: 'failed', reason: 'reported-failed', attempts: [{ n: 1, agent: 'a', status: 'failed', reason: 'no-report' }] },
    ],
  });
  api._twf.run = failedRun; api._twf.name = 'regression';
  const html = api.twfRenderRun(false);
  assert.ok(html.includes('twf-graph') && html.includes('twf-gnode-failed') && html.includes('after deploy'), 'graph with status and edges');
  assert.ok(html.includes('data-action="twfResume" data-arg0="r-1"'), 'resume offered');
  assert.ok(!html.includes('data-ux-tier="intermediate"'), 'resume is visible at the default beginner view level alongside Re-run');
  assert.ok(html.includes('reported-failed; attempt #1: no-report'), 'failure details');
  assert.ok(html.includes('&quot;url&quot;: &quot;http://x&quot;'), 'pretty structured result');
  assert.ok(html.includes('Deploy {{params.build}}') && html.includes('reused') && html.includes('data-arg0="r-0"'));
  win._hiveRole = 'read';
  assert.ok(!api.twfRenderRun(false).includes('twfResume'), 'read cannot resume');
  api._twf.run = Object.assign({}, failedRun, { status: 'succeeded' });
  win._hiveRole = 'merger';
  assert.ok(!api.twfRenderRun(false).includes('twfResume'), 'succeeded run is not resumable');
});

test('run page: owner may retry a failed run with modified inputs, prefilled from the attempt', () => {
  const api = load();
  win._hiveRole = 'owner';
  const failedRun = Object.assign({}, run, {
    status: 'failed',
    params: { build: HOSTILE },
    spec: { spec: { params: [{ name: 'build', required: true }, { name: 'channel', enum: ['stable', 'beta'] }], steps: [{ id: 'deploy', prompt: 'Deploy {{params.build}}' }] } },
    steps: [{ id: 'deploy', status: 'failed', reason: 'reported-failed', attempts: [{ n: 1, agent: 'a', status: 'failed', reason: 'no-report' }] }],
  });
  api._twf.run = failedRun; api._twf.name = 'regression';
  const html = api.twfRenderRun(true);
  assert.ok(html.includes('data-action="twfResumeWithParams" data-arg0="r-1"'), 'retry action offered');
  assert.ok(!html.includes('data-ux-tier="intermediate"'), 'retry action is visible at the default beginner view level');
  assert.ok(html.includes(`class="twf-retry-param" data-param="build" value="${esc(HOSTILE)}"`), 'text input prefilled with the previous value, escaped');
  assert.ok(html.includes('<select class="twf-retry-param" data-param="channel"') && html.includes('<option value="stable"'), 'enum renders a select');
  assert.ok(!html.includes('<img'), 'no raw markup');
  win._hiveRole = 'merger';
  assert.ok(!api.twfRenderRun(false).includes('twfResumeWithParams'), 'merger gets no retry form');
  win._hiveRole = 'owner';
  api._twf.run = Object.assign({}, failedRun, { status: 'succeeded' });
  assert.ok(!api.twfRenderRun(true).includes('twfResumeWithParams'), 'succeeded run has no retry form');
  api._twf.run = Object.assign({}, failedRun, { params: {} });
  assert.ok(api.twfRenderRun(true).includes('twfResumeWithParams'), 'retry form still renders while params are unset');
});
