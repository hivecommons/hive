// Inbox ✏ Rename on every item kind: who sees it, the inline field, what
// Enter and Escape do, the validation done before the request, and the
// request it sends. The source's own title is never replaced.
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
const escapeHtml = s => String(s == null ? '' : s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
// The bound is a top-level const next to the state the harness resets per
// run; read it from the page so a changed bound is tested, not assumed.
const boundMatch = /const INBOX_RENAME_MAX = (\d+);/.exec(html);
assert.ok(boundMatch, 'INBOX_RENAME_MAX not found');
const INBOX_RENAME_BOUND = Number(boundMatch[1]);
const NAMES = [
  'inboxRenameMax', 'inboxCanRename', 'inboxRenameName', 'inboxRenamed', 'inboxRenameOriginal',
  'inboxRenameEditing', 'inboxRenameButtonHtml', 'inboxRenameEditorHtml', 'inboxRenamePrune',
  'inboxRenameFocusRow', 'inboxRenameStart', 'inboxRenameCancel', 'inboxRenameField', 'inboxRenameSave',
];

// Exercise the rename functions with the rest of the page and the server faked.
const harness = ({ role = 'owner', items = [], status = 200, body } = {}) => {
  const calls = { fetches: [], toasts: [], focused: 0, selected: 0 };
  const ctx = { window: { _hiveRole: role }, items };
  const input = { focus() { calls.focused++; }, select() { calls.selected++; } };
  const document = { querySelector(sel) { return sel === '.inbox-rename-input' ? input : null; } };
  const fetch = async (url, opts) => {
    const payload = JSON.parse(opts.body);
    calls.fetches.push({ url, opts, body: payload });
    return { ok: status >= 200 && status < 300, status, json: async () => body || { rename: { source: payload.source, item_id: payload.item_id, display_name: payload.name, title: 'source title' } } };
  };
  const api = new Function('ctx', 'panel', 'escapeHtml', 'showToast', 'fetch', 'document', `
    const window = ctx.window;
    const _inboxCache = { items: ctx.items };
    const inboxFind = (src, id) => _inboxCache.items.find(it => it.source === src && it.id === id);
    const inboxCanShare = role => role === 'owner' || role === 'read-write';
    const inboxIconSvg = name => '<svg class="inbox-ic" data-icon="' + name + '"></svg>';
    let renders = 0;
    function renderInbox() { renders++; }
    function fetchInbox() { return Promise.resolve(); }
    // The page's own constant (read from the generated script) and the two
    // pieces of module state the extracted functions share.
    const INBOX_RENAME_MAX = ${INBOX_RENAME_BOUND};
    let _inboxRenameKey = '';
    let _inboxRenameDraft = '';
    ${NAMES.map(fnSrc).join('\n')}
    return { ${NAMES.join(', ')}, get renders() { return renders; } };
  `)(ctx, {}, escapeHtml, (m, k) => calls.toasts.push([m, k]), fetch, document);
  return { api, calls, ctx };
};

const plaud = { source: 'plaud', id: 'f_1', title: '2026-12-15 09:41:13' };
const upload = { source: 'upload', id: 'u1', title: 'rfc-v7-teams' };
const mail = { source: 'email', id: 'e1', title: 'notes.md' };
const meeting = { source: 'meeting', id: 'm1', title: 'Standup' };
const audio = { source: 'hive-recording', id: 'r1', title: 'Recording 2026-12-15 09:41 UTC' };

test('every kind of item is renameable by owner and read-write, never by read', () => {
  const { api } = harness();
  for (const it of [plaud, upload, mail, meeting, audio]) {
    assert.strictEqual(api.inboxCanRename(it, 'owner'), true, it.source);
    assert.strictEqual(api.inboxCanRename(it, 'read-write'), true, it.source);
    assert.strictEqual(api.inboxCanRename(it, 'read'), false, it.source);
    assert.strictEqual(api.inboxCanRename(it, undefined), false, it.source);
  }
  assert.strictEqual(api.inboxCanRename(null, 'owner'), false);
});

test('the ✏ control appears on every kind for a writable viewer and never for read', () => {
  const { api } = harness();
  for (const it of [plaud, upload, mail, meeting, audio]) {
    const out = api.inboxRenameButtonHtml(it);
    assert.ok(out.includes('data-action="inboxRenameStart" data-ux-tier="beginner" data-arg0="' + it.source + '" data-arg1="' + it.id + '"'), it.source);
    assert.match(out, /aria-label="Rename"/);
    assert.match(out, /title="[^"]*Enter[^"]*Esc/);
    assert.match(out, /<svg class="inbox-ic" data-icon="rename">/);
  }
  const read = harness({ role: 'read' });
  assert.strictEqual(read.api.inboxRenameButtonHtml(plaud), '', 'read viewers get no rename control');
});

test('the name shown is the custom one, falling back to the source title, which is kept', () => {
  const { api } = harness();
  assert.strictEqual(api.inboxRenamed(plaud), false);
  assert.strictEqual(api.inboxRenameName(plaud), '2026-12-15 09:41:13');
  const renamed = Object.assign({}, plaud, { display_name: '  Board review  ' });
  assert.strictEqual(api.inboxRenamed(renamed), true);
  assert.strictEqual(api.inboxRenameName(renamed), 'Board review');
  assert.strictEqual(api.inboxRenameOriginal(renamed), '2026-12-15 09:41:13', 'the source title is never replaced');
  // A blank stored name is not a name: the source title shows.
  assert.strictEqual(api.inboxRenameName(Object.assign({}, plaud, { display_name: '   ' })), '2026-12-15 09:41:13');
  // An item with no title at all falls back to its id, and is still renameable.
  assert.strictEqual(api.inboxRenameName({ source: 'x', id: 'abc' }), 'abc');
});

test('the inline field: max length, Enter/Escape wiring, escaped value, original beside it', () => {
  const { api } = harness({ items: [plaud] });
  assert.strictEqual(api.inboxRenameMax(), INBOX_RENAME_BOUND);
  api.inboxRenameStart('plaud', 'f_1');
  // The draft is the current name.
  const out = api.inboxRenameEditorHtml(plaud);
  assert.match(out, /class="kb-search-box inbox-rename-input"/);
  assert.ok(out.includes('maxlength="' + INBOX_RENAME_BOUND + '"'));
  assert.match(out, /data-input-action="inboxRenameField"[^>]*data-keydown-action="inboxRenameField"/);
  assert.match(out, /data-keys="Enter,Escape"/);
  assert.match(out, /data-arg-types="s,s,v,e"/);
  assert.match(out, /data-action="inboxRenameSave"/);
  assert.match(out, /data-action="inboxRenameCancel"/);
  assert.match(out, /Enter saves/);
  assert.match(out, /Original: 2026-12-15 09:41:13/);
  // A name with markup is escaped in both the field and the original line.
  const evil = Object.assign({}, plaud, { title: '<img onerror="x">', display_name: '<script>x</script>' });
  const evilHarness = harness({ items: [evil] });
  evilHarness.api.inboxRenameStart('plaud', 'f_1');
  const escaped = evilHarness.api.inboxRenameEditorHtml(evil);
  assert.ok(!escaped.includes('<script>'));
  assert.ok(escaped.includes('&lt;script&gt;'));
  assert.ok(escaped.includes('&lt;img onerror='));
});

test('start opens the field on the item, pre-filled and focused; cancel closes without a request', () => {
  const { api, calls } = harness({ items: [plaud] });
  api.inboxRenameStart('plaud', 'f_1');
  assert.strictEqual(api.inboxRenameEditing('plaud/f_1'), true);
  assert.strictEqual(api.inboxRenameEditing('plaud/other'), false);
  assert.strictEqual(calls.focused, 1, 'the field is focused');
  assert.strictEqual(calls.selected, 1, 'and its text selected');
  api.inboxRenameCancel();
  assert.strictEqual(api.inboxRenameEditing('plaud/f_1'), false);
  assert.strictEqual(calls.fetches.length, 0);
});

test('read viewers cannot start a rename', () => {
  const { api } = harness({ role: 'read', items: [plaud] });
  api.inboxRenameStart('plaud', 'f_1');
  assert.strictEqual(api.inboxRenameEditing('plaud/f_1'), false);
});

test('typing updates the draft; Enter saves through POST /api/inbox/rename', async () => {
  const { api, calls } = harness({ items: [plaud] });
  api.inboxRenameStart('plaud', 'f_1');
  api.inboxRenameField('plaud', 'f_1', 'Board review', { type: 'input' });
  await api.inboxRenameSave('plaud', 'f_1');
  assert.strictEqual(calls.fetches.length, 1);
  assert.strictEqual(calls.fetches[0].url, '/api/inbox/rename');
  assert.strictEqual(calls.fetches[0].opts.method, 'POST');
  assert.deepStrictEqual(calls.fetches[0].body, { source: 'plaud', item_id: 'f_1', name: 'Board review' });
  assert.strictEqual(api.inboxRenameEditing('plaud/f_1'), false, 'the field closes on success');
  assert.strictEqual(calls.toasts.at(-1)[0], 'Item renamed');
  assert.strictEqual(plaud.display_name, 'Board review', 'the row reflects the name before the refetch');
});

test('Enter in the field saves and Escape cancels, through the keyboard handler', async () => {
  const { api, calls } = harness({ items: [upload] });
  api.inboxRenameStart('upload', 'u1');
  api.inboxRenameField('upload', 'u1', 'New name', { type: 'input' });
  let prevented = 0, stopped = 0;
  api.inboxRenameField('upload', 'u1', 'New name', { type: 'keydown', key: 'Escape', preventDefault() { prevented++; }, stopPropagation() { stopped++; } });
  assert.strictEqual(prevented, 1);
  assert.strictEqual(stopped, 1, 'Esc does not also close the reading pane');
  assert.strictEqual(api.inboxRenameEditing('upload/u1'), false);
  assert.strictEqual(calls.fetches.length, 0);

  api.inboxRenameStart('upload', 'u1');
  api.inboxRenameField('upload', 'u1', 'New name', { type: 'input' });
  api.inboxRenameField('upload', 'u1', 'New name', { type: 'keydown', key: 'Enter', preventDefault() {}, stopPropagation() {} });
  await new Promise(r => setImmediate(r));
  assert.strictEqual(calls.fetches.length, 1);
  assert.strictEqual(calls.fetches[0].body.name, 'New name');
});

test('the draft is trimmed before it is sent', async () => {
  const { api, calls } = harness({ items: [plaud] });
  api.inboxRenameStart('plaud', 'f_1');
  api.inboxRenameField('plaud', 'f_1', '   Board review   ', { type: 'input' });
  await api.inboxRenameSave('plaud', 'f_1');
  assert.strictEqual(calls.fetches[0].body.name, 'Board review');
});

test('an empty or whitespace-only name is refused before any request', async () => {
  const { api, calls } = harness({ items: [plaud] });
  for (const blank of ['', '   ', '\t\n']) {
    api.inboxRenameStart('plaud', 'f_1');
    api.inboxRenameField('plaud', 'f_1', blank, { type: 'input' });
    await api.inboxRenameSave('plaud', 'f_1');
    assert.strictEqual(calls.fetches.length, 0, JSON.stringify(blank));
    assert.strictEqual(api.inboxRenameEditing('plaud/f_1'), true, 'the field stays open');
  }
  assert.ok(calls.toasts.some(t => t[0] === 'A name is required'));
});

test('a name over the bound is refused before any request, and the field stays open', async () => {
  const { api, calls } = harness({ items: [plaud] });
  api.inboxRenameStart('plaud', 'f_1');
  api.inboxRenameField('plaud', 'f_1', 'x'.repeat(INBOX_RENAME_BOUND + 1), { type: 'input' });
  await api.inboxRenameSave('plaud', 'f_1');
  assert.strictEqual(calls.fetches.length, 0);
  assert.strictEqual(api.inboxRenameEditing('plaud/f_1'), true);
  assert.ok(calls.toasts.some(t => t[0].includes('at most ' + INBOX_RENAME_BOUND + ' characters')));
  // Exactly the bound is accepted.
  api.inboxRenameField('plaud', 'f_1', 'x'.repeat(INBOX_RENAME_BOUND), { type: 'input' });
  await api.inboxRenameSave('plaud', 'f_1');
  assert.strictEqual(calls.fetches.length, 1);
});

test('a server refusal keeps the field open, keeps the draft, and reports the reason', async () => {
  const { api, calls } = harness({ items: [plaud], status: 400, body: { error: 'a name is required' } });
  api.inboxRenameStart('plaud', 'f_1');
  api.inboxRenameField('plaud', 'f_1', 'Board review', { type: 'input' });
  await api.inboxRenameSave('plaud', 'f_1');
  assert.strictEqual(calls.fetches.length, 1);
  assert.strictEqual(api.inboxRenameEditing('plaud/f_1'), true);
  assert.ok(calls.toasts.some(t => t[0] === 'Could not rename: a name is required'));
  // The draft survives, so nothing typed is lost.
  assert.ok(api.inboxRenameEditorHtml(plaud).includes('value="Board review"'));
});

test('the field closes when its item leaves the list', () => {
  const { api, ctx } = harness({ items: [plaud] });
  api.inboxRenameStart('plaud', 'f_1');
  api.inboxRenamePrune(ctx.items);
  assert.strictEqual(api.inboxRenameEditing('plaud/f_1'), true, 'still listed: keep it open');
  api.inboxRenamePrune([]);
  assert.strictEqual(api.inboxRenameEditing('plaud/f_1'), false);
});

test('a renamed item is still the same key: source and id never change', async () => {
  const { api, calls } = harness({ items: [plaud] });
  api.inboxRenameStart('plaud', 'f_1');
  api.inboxRenameField('plaud', 'f_1', 'Board review', { type: 'input' });
  await api.inboxRenameSave('plaud', 'f_1');
  assert.deepStrictEqual(calls.fetches[0].body, { source: 'plaud', item_id: 'f_1', name: 'Board review' });
  assert.strictEqual(plaud.title, '2026-12-15 09:41:13', 'the source title is untouched');
});

// The ✏ sits on the title line, next to the text it edits, not in the row's
// action cluster at the right. It stays the same button: same action, args,
// aria-label and title, so the r shortcut and the inline field are unchanged.
test('the pencil renders on the title line beside the title, not in the action cluster', () => {
  const itemSrc = fnSrc('inboxItemHtml');
  // It is no longer appended to the action cluster.
  assert.ok(!/actions\s*\+=\s*inboxRenameButtonHtml/.test(itemSrc), 'the pencil left the action cluster');
  // The title line wraps the title and the pencil together, before the meta line.
  assert.match(itemSrc, /<div class="inbox-title-line">' \+ titleLine \+ '<\/div>'/);
  // The pencil is built in that titleLine expression, right after the title
  // element (the wrapper that renders titleLine comes before the meta line).
  const titleAt = itemSrc.indexOf('kb-fact-title inbox-title');
  const pencilAt = itemSrc.indexOf('inboxRenameButtonHtml');
  const metaAt = itemSrc.indexOf('muted-xs inbox-meta');
  assert.ok(titleAt >= 0 && pencilAt > titleAt, 'the pencil is built beside the title');
  assert.ok(pencilAt < metaAt, 'the pencil comes before the meta line, on the title line');
  // The same control: its markup is untouched.
  const { api } = harness();
  const out = api.inboxRenameButtonHtml(plaud);
  assert.match(out, /data-action="inboxRenameStart"/);
  assert.match(out, /aria-label="Rename"/);
  assert.match(out, /class="[^"]*\binbox-rename\b/);
  // The inline edit still replaces the title content, inside the same line.
  assert.match(itemSrc, /inboxRenameEditing\(key\)[\s\S]*?inboxRenameEditorHtml\(it\)/);
});
