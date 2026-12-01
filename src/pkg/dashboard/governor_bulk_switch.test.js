// Governor → Agents bulk backend/model switch.
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const src = fs.readFileSync(path.join(__dirname, 'static-src', 'js', 'config-governor-bulk.js'), 'utf8');
const esc = s => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');

function load({ role = 'owner', policy = {}, agents = [] } = {}) {
  const rows = [];
  const document = {
    querySelectorAll: sel => (sel === '[data-gov-bulk-row]' ? rows : []),
    getElementById: () => null,
    querySelector: () => null,
  };
  const names = ['govBulkRowHtml', 'govBulkToolbarHtml', 'govBulkToggle', 'govBulkToggleAll', 'govBulkFilter',
    'govBulkBackendReason', 'govBulkPreviewHtml', 'govBulkSummaryText', 'govBulkModelOptionsHtml', '_govBulk'];
  const body = src + '\nreturn {' + names.join(',') + '};';
  const ctx = { window: { _hiveRole: role, _lastAgents: agents } };
  const api = new Function('esc', 'window', 'document', 'dashboardRoleAtLeast', '_configState', 'CSS', body)(
    esc, ctx.window, document, (have, want) => have === want, { data: { backends: policy } },
    { escape: s => s });
  return { api, rows };
}

test('row carries a checkbox, current backend · model and honours the filter', () => {
  const { api } = load({ agents: [{ name: 'scanner', cli: 'claude', model: 'sonnet' }] });
  const html = api.govBulkRowHtml('scanner', '');
  assert.ok(html.includes('data-change-action="govBulkToggle"'));
  assert.ok(html.includes('claude · sonnet'));
  api._govBulk.filter = 'zzz';
  assert.ok(api.govBulkRowHtml('scanner', '').includes(' hidden'));
  api._govBulk.filter = '';
});

test('non-owners get no action bar and disabled checkboxes', () => {
  const { api } = load({ role: 'read' });
  assert.strictEqual(api.govBulkToolbarHtml(), '');
  assert.ok(api.govBulkRowHtml('scanner', '').includes(' disabled'));
});

test('owner toolbar offers the three actions and select-all', () => {
  const { api } = load();
  const html = api.govBulkToolbarHtml();
  for (const s of ['Switch backend…', 'Switch model…', 'Undo last switch', 'govBulkToggleAll']) assert.ok(html.includes(s), s);
});

test('select-all only touches rows the filter shows', () => {
  const { api, rows } = load();
  rows.push({ hidden: false, dataset: { govBulkRow: 'a' } }, { hidden: true, dataset: { govBulkRow: 'b' } });
  api.govBulkToggleAll(true);
  assert.deepStrictEqual(Array.from(api._govBulk.selected), ['a']);
  api.govBulkToggle('a', false);
  assert.strictEqual(api._govBulk.selected.size, 0);
});

test('backend picker disables denied, unlisted and unauthenticated backends with a reason', () => {
  const { api } = load({ policy: { deny: ['codex'] } });
  assert.match(api.govBulkBackendReason({ id: 'codex' }), /denied/);
  assert.strictEqual(api.govBulkBackendReason({ id: 'claude' }), '');
  assert.strictEqual(api.govBulkBackendReason({ id: 'copilot', discovery: { ok: false, error: 'Not authenticated' } }), 'not authenticated');
  const allowOnly = load({ policy: { allow: ['claude'] } }).api;
  assert.match(allowOnly.govBulkBackendReason({ id: 'gemini' }), /allow list/);
});

test('preview shows per-row verdicts, never hiding a rejection', () => {
  const { api } = load();
  const results = [
    { name: 'a', ok: true, changed: true, from: { backend: 'claude', model: 'm' }, to: { backend: 'copilot', model: 'm2' } },
    { name: 'b', ok: false, error: 'model "x" is not available', from: { backend: 'claude', model: 'x' }, to: { backend: 'copilot', model: 'x' } },
    { name: 'c', ok: true, changed: false, from: { backend: 'copilot', model: 'm' }, to: { backend: 'copilot', model: 'm' } },
  ];
  const html = api.govBulkPreviewHtml(results, false);
  assert.ok(html.includes('claude / m → copilot / m2'));
  assert.ok(html.includes('✗ model &quot;x&quot; is not available'));
  assert.ok(html.includes('no change'));
  assert.strictEqual(api.govBulkSummaryText(results), '1 will change · 1 unchanged · 1 rejected');
});

test('keep-current-model option only appears when allowed', () => {
  const { api } = load();
  assert.ok(api.govBulkModelOptionsHtml(['m1'], true).includes('Keep current model'));
  assert.ok(!api.govBulkModelOptionsHtml(['m1'], false).includes('Keep current model'));
});

test('the dialog source uses no native browser dialogs', () => {
  assert.ok(!/\b(?:window\.)?(?:prompt|alert|confirm)\s*\(/.test(src));
});
