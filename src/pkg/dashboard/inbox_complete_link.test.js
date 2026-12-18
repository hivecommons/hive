// Inbox "Mark complete and link issue" (#22555): the Share menu entry, the
// dialog that pastes an issue URL created outside the hive, the POST it
// sends, and the row pills that show the linked issue afterwards.
// Run: node --test src/pkg/dashboard/*.test.js
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');
const ASYNC_PREFIX = 'async ';
const fnSrc = name => {
  let start = html.indexOf('function ' + name + '(');
  assert.ok(start >= 0, name + ' not found');
  if (html.slice(start - ASYNC_PREFIX.length, start) === ASYNC_PREFIX) start -= ASYNC_PREFIX.length;
  let depth = 0;
  for (let i = html.indexOf('{', start); i < html.length; i++) {
    if (html[i] === '{') depth++;
    else if (html[i] === '}' && --depth === 0) return html.slice(start, i + 1);
  }
  throw new Error('unbalanced ' + name);
};
// constSrc extracts a top-level `const NAME = [...]` declaration.
const constSrc = name => {
  const start = html.indexOf('const ' + name + ' = [');
  assert.ok(start >= 0, name + ' not found');
  let depth = 0;
  for (let i = html.indexOf('[', start); i < html.length; i++) {
    if (html[i] === '[') depth++;
    else if (html[i] === ']' && --depth === 0) return html.slice(start, i + 1) + ';';
  }
  throw new Error('unbalanced ' + name);
};
const escapeHtml = s => String(s == null ? '' : s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
const INBOX_DEST_LABELS = { spek_rfc: 'RFC', dibs: 'dibs' };
const INBOX_SHARE_LABELS = { rfc: 'RFC', dibs: 'DIBS', knowledge: 'Knowledge', spek: 'spek' };

// menuHarness runs inboxShareMenuGroups with the helpers its entries'
// enabled() callbacks touch.
const menuHarness = ({ role = 'owner', item = {} } = {}) => {
  const window = { _hiveRole: role };
  const _inboxCache = { repos: ['myorg/repo1'], settings: { dibs_url: 'https://dibs.example', dibs_token_set: true } };
  const api = new Function('window', '_inboxCache', 'escapeHtml', 'dashboardRoleAtLeast',
    constSrc('inboxShareLinkActions') + '\n' + fnSrc('inboxCanShare') + '\n' + fnSrc('inboxTxBlocked') + '\n' + fnSrc('inboxTxUnavailableText') + '\n' + fnSrc('inboxShareGate') + '\n' + fnSrc('inboxDibsReady') + '\n' + fnSrc('inboxIntentLabel') + '\n' + fnSrc('inboxShareMenuGroups') + '\n' + constSrc('inboxShareHiveActions') + '\n' +
    'return { inboxShareMenuGroups, inboxShareHiveActions };');
  return { api: api(window, _inboxCache, escapeHtml,
    (r, tier) => (({ read: 1, 'read-write': 2, merger: 3, owner: 4 })[r] || 0) >= (({ read: 1, 'read-write': 2, merger: 3, owner: 4 })[tier] || 0)
  )};
};

test('Share menu offers Mark complete and link issue to owner, merger and read-write; read is denied', () => {
  const item = { source: 'upload', id: 'u1', dismissed: false };
  for (const role of ['owner', 'merger', 'read-write']) {
    const { api } = menuHarness({ role, item });
    const groups = api.inboxShareMenuGroups(item);
    const hive = groups.find(g => g.id === 'hive');
    const entry = hive.items.find(a => a.id === 'complete-link');
    assert.ok(entry, role + ' sees the entry');
    assert.match(entry.label, /Mark complete and link issue…/);
    assert.strictEqual(entry.disabled, false);
  }
  const { api } = menuHarness({ role: 'read-only', item });
  const hive = api.inboxShareMenuGroups(item).find(g => g.id === 'hive');
  assert.ok(!hive || !hive.items.some(a => a.id === 'complete-link'), 'read-only is denied');
});

// dialogHarness fakes the modal and the two inputs the confirm reads.
const dialogHarness = ({ role = 'owner', url = 'https://github.com/myorg/repo1/issues/50', children = '', status = 200, body } = {}) => {
  const calls = { modals: [], closed: 0, fetches: [], toasts: [], refreshes: 0 };
  const fields = {
    'inbox-complete-url': { value: url },
    'inbox-complete-children': { value: children },
    'inbox-complete-error': { textContent: '' },
  };
  const document = { getElementById: id => fields[id] || null };
  const fetch = async (u, opts) => {
    calls.fetches.push({ url: u, opts, body: JSON.parse(opts.body) });
    return { ok: status >= 200 && status < 300, status, json: async () => body || { linked: true, state: { status: 'filed' } } };
  };
  const window = { _hiveRole: role };
  const _inboxCache = { items: [{ source: 'upload', id: 'u1', title: 'Outrigger feedback' }] };
  const api = new Function('window', '_inboxCache', 'document', 'fetch', 'escapeHtml', 'kbShowModal', 'kbCloseModal', 'showToast', 'fetchInbox',
    fnSrc('inboxFind') + '\n' + fnSrc('inboxOpenCompleteLink') + '\n' + fnSrc('inboxConfirmCompleteLink') + '\n' +
    'return { inboxOpenCompleteLink, inboxConfirmCompleteLink };');
  const out = api(window, _inboxCache, document, fetch, escapeHtml,
    (title, bodyHtml) => calls.modals.push({ title, bodyHtml }),
    () => { calls.closed++; },
    (msg, kind) => calls.toasts.push([msg, kind]),
    async () => { calls.refreshes++; });
  return { api: out, calls, fields };
};

test('the dialog pastes the issue URL and optional children', () => {
  const { api, calls } = dialogHarness();
  api.inboxOpenCompleteLink('upload', 'u1');
  assert.strictEqual(calls.modals.length, 1);
  assert.match(calls.modals[0].title, /Mark complete and link issue/);
  assert.match(calls.modals[0].bodyHtml, /id="inbox-complete-url"/);
  assert.match(calls.modals[0].bodyHtml, /id="inbox-complete-children"/);
  assert.match(calls.modals[0].bodyHtml, /data-action="inboxConfirmCompleteLink" data-arg0="upload" data-arg1="u1"/);
  assert.match(calls.modals[0].bodyHtml, /No agent is kicked and no issue is created/);
});

test('confirm posts the item, url and children, closes, toasts and refreshes', async () => {
  const { api, calls } = dialogHarness({ children: 'https://github.com/myorg/repo1/issues/51\n\n  https://github.com/myorg/repo1/issues/52  ' });
  await api.inboxConfirmCompleteLink('upload', 'u1');
  assert.strictEqual(calls.fetches.length, 1);
  assert.strictEqual(calls.fetches[0].url, '/api/inbox/complete');
  assert.strictEqual(calls.fetches[0].opts.method, 'POST');
  assert.deepStrictEqual(calls.fetches[0].body, {
    source: 'upload', item_id: 'u1', url: 'https://github.com/myorg/repo1/issues/50',
    children: ['https://github.com/myorg/repo1/issues/51', 'https://github.com/myorg/repo1/issues/52'],
  });
  assert.strictEqual(calls.closed, 1, 'modal closed');
  assert.strictEqual(calls.toasts[0][1], 'success');
  assert.strictEqual(calls.refreshes, 1);
});

test('an empty URL never posts; an error stays in the dialog; already linked says so', async () => {
  const empty = dialogHarness({ url: '  ' });
  await empty.api.inboxConfirmCompleteLink('upload', 'u1');
  assert.strictEqual(empty.calls.fetches.length, 0, 'no POST without a URL');
  assert.match(empty.fields['inbox-complete-error'].textContent, /Paste the issue URL/);

  const failed = dialogHarness({ status: 422, body: { error: 'myorg/repo1#50 does not exist' } });
  await failed.api.inboxConfirmCompleteLink('upload', 'u1');
  assert.strictEqual(failed.calls.closed, 0, 'modal kept open on error');
  assert.strictEqual(failed.fields['inbox-complete-error'].textContent, 'myorg/repo1#50 does not exist');

  const again = dialogHarness({ body: { linked: false } });
  await again.api.inboxConfirmCompleteLink('upload', 'u1');
  assert.match(again.calls.toasts[0][0], /already linked/);
});

// rowHarness renders the pills of an item the complete API marked filed.
const rowHarness = ({ role = 'owner' } = {}) => {
  const window = { _hiveRole: role };
  const _inboxHistoryOpen = new Set();
  const api = new Function('window', '_inboxHistoryOpen', 'escapeHtml', 'INBOX_DEST_LABELS', 'INBOX_SHARE_LABELS', 'relativeTimeShort', 'formatDashboardDateTime',
    fnSrc('inboxViewerCanPlay') + '\n' + fnSrc('inboxStatePill') + '\n' + fnSrc('inboxSharePillText') + '\n' + fnSrc('inboxShareTargetHref') + '\n' + fnSrc('inboxSharePillHtml') + '\n' + fnSrc('inboxSharePillsHtml') + '\n' +
    'return { inboxStatePill, inboxSharePillsHtml };');
  return { api: api(window, _inboxHistoryOpen, escapeHtml, INBOX_DEST_LABELS, INBOX_SHARE_LABELS, () => '2m ago', () => 'at 2026-12-09') };
};

test('a completed row shows the filed route and the linked issue as links', () => {
  const { api } = rowHarness();
  const route = { status: 'filed', url: 'https://github.com/myorg/repo1/issues/50', children: ['https://github.com/myorg/repo1/issues/51'] };
  const pill = api.inboxStatePill('spek_rfc', route);
  assert.match(pill, /RFC filed/);
  assert.match(pill, /href="https:\/\/github.com\/myorg\/repo1\/issues\/50"/);
  assert.match(pill, /1 child issue/);
  const it = {
    source: 'upload', id: 'u1', fact_slug: '',
    share_history: [{ id: 'sh-1', destination: 'rfc', actor: 'andy', status: 'done', started_at: '2026-12-09T12:00:00Z', finished_at: '2026-12-09T12:00:00Z', ref: { url: 'https://github.com/myorg/repo1/issues/50', number: 50 } }],
  };
  const shares = api.inboxSharePillsHtml(it, 'upload/u1');
  assert.match(shares, /→ RFC #50/);
  assert.match(shares, /href="https:\/\/github.com\/myorg\/repo1\/issues\/50"/);
  const ro = rowHarness({ role: 'read-only' }).api;
  assert.doesNotMatch(ro.inboxSharePillsHtml(it, 'upload/u1'), /href=/, 'read-only viewers get no link');
});
