'use strict';

// Inbox deletion must always pass through the hive's own dialog, never a
// native browser confirm. These tests exercise the shipped sources: the
// single-item and bulk delete paths, the two held-mail Decline paths that
// also delete, and the shared dialog's keyboard contract (focus, Enter,
// Escape and the reading pane behind it).
const { test } = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const ROOT = path.join(__dirname, '..', '..');
const JS_DIR = path.join(ROOT, 'src', 'pkg', 'dashboard', 'static-src', 'js');
const indexHtml = fs.readFileSync(path.join(ROOT, 'src', 'pkg', 'dashboard', 'static', 'index.html'), 'utf8');

function extractFunction(name) {
  const start = indexHtml.indexOf('function ' + name + '(');
  assert.notEqual(start, -1, `${name} function exists`);
  const brace = indexHtml.indexOf('{', start);
  let depth = 0;
  for (let i = brace; i < indexHtml.length; i++) {
    const ch = indexHtml[i];
    if (ch === '{') depth++;
    if (ch === '}') depth--;
    if (depth === 0) return (indexHtml.slice(start - 6, start) === 'async ' ? 'async ' : '') + indexHtml.slice(start, i + 1);
  }
  throw new Error(`unterminated ${name}`);
}

// ── No native browser dialog on any inbox delete path ────────────────────
// The in-page helpers are named hiveConfirm / hivePrompt / hiveAlert; the
// regex below matches only the native globals (a word boundary before the
// name means hiveConfirm and hiveConfirmIsDanger do not match).
const NATIVE_DIALOG = /\b(?:window\.)?(?:confirm|alert|prompt)[ \t]*\(/;

test('no native confirm/alert/prompt is called on the inbox delete path', () => {
  const files = ['inbox-delete.js', 'inbox.js', 'inbox-mail.js', 'inbox-mail-log.js', 'tooltips-dialogs.js'];
  for (const file of files) {
    const src = fs.readFileSync(path.join(JS_DIR, file), 'utf8');
    const hit = src.match(NATIVE_DIALOG);
    assert.equal(hit, null, `${file} must use hiveConfirm, not ${hit && hit[0]}`);
  }
  // The generated artifact serves the same path; it must stay clean too.
  assert.equal(indexHtml.match(NATIVE_DIALOG), null, 'index.html must not call a native dialog');
});

// ── Delete path: dialog first, then exactly one request ──────────────────
function makeDeleteSandbox(opts = {}) {
  const confirms = [];
  const fetches = [];
  const toasts = [];
  const items = opts.items || [];
  const byId = {
    inboxFind: (src, id) => items.find(it => it.source === src && it.id === id),
    inboxShownItems: () => items.slice(),
  };
  const sb = {
    window: { _hiveRole: opts.role || 'owner', _hiveUser: 'andy' },
    _inboxSelected: new Set(opts.selected || []),
    _inboxContent: {},
    INBOX_DELETE_KNOWLEDGE_LABEL: 'Also remove the Knowledge copy',
    // The dialog is the unit under test elsewhere; here we record its config
    // and answer it so the delete path can be observed.
    hiveConfirm: async (cfg) => { confirms.push(cfg); return opts.confirm === true; },
    inboxFind: byId.inboxFind,
    inboxShownItems: byId.inboxShownItems,
    fetchInbox: async () => { fetches.push({ url: 'fetchInbox' }); },
    showToast: (msg, type) => toasts.push({ msg, type }),
    fetch: async (url, init) => {
      const body = init && init.body ? JSON.parse(init.body) : {};
      fetches.push({ url, init, body });
      return {
        ok: true,
        json: async () => ({
          deleted: (body.items || []).length,
          items: (body.items || []).map(it => ({ source: it.source, item_id: it.item_id })),
          failed: [],
        }),
      };
    },
    confirms, fetches, toasts, items,
    console, Math, Number, String, Array, Object, JSON, Promise, Error, Set, Map,
  };
  vm.createContext(sb);
  const names = [
    'inboxItemKey', 'inboxDeleteKind', 'inboxDeleteKnowledgeRemovable', 'inboxCanDelete',
    'inboxDeleteBusy', 'inboxDeleteRemovesText', 'inboxDeleteKnowledgeText',
    'inboxDeleteSharesText', 'inboxDeleteDialog', 'inboxDeleteEligible',
    'inboxDeleteRun', 'inboxDeleteItem', 'inboxDeleteSelected',
  ];
  vm.runInContext(names.map(extractFunction).join('\n'), sb);
  return sb;
}

const single = { source: 'plaud', id: 'f_1', title: 'Quarterly planning', fact_slug: 'plaud-f1', layer: 'personal' };
const bulkItems = [
  { source: 'plaud', id: 'a', title: 'Alpha' },
  { source: 'upload', id: 'b', title: 'Beta' },
  { source: 'meeting', id: 'c', title: 'Gamma' },
];

test('single delete asks first, naming the item title and source', async () => {
  const sb = makeDeleteSandbox({ items: [single], confirm: false });
  await sb.inboxDeleteRun([single]);
  assert.equal(sb.confirms.length, 1, 'one confirmation, before any request');
  assert.equal(sb.confirms[0].title, 'Delete this item?');
  assert.match(sb.confirms[0].message, /Quarterly planning \(plaud\)/, 'the item is named');
  assert.equal(sb.confirms[0].confirmLabel, 'Delete');
  assert.equal(sb.confirms[0].danger, true, 'destructive styling');
  assert.equal(sb.fetches.length, 0, 'cancelling sends nothing');
});

test('bulk delete asks once with the count and the items, and cancel keeps the selection', async () => {
  const sb = makeDeleteSandbox({ items: bulkItems, selected: ['plaud/a', 'upload/b', 'meeting/c'], confirm: false });
  await sb.inboxDeleteSelected();
  assert.equal(sb.confirms.length, 1);
  assert.equal(sb.confirms[0].title, 'Delete 3 items?');
  assert.match(sb.confirms[0].message, /This deletes 3 Inbox items/);
  assert.match(sb.confirms[0].message, /Alpha \(plaud\)/, 'the first item rides as a sample');
  assert.equal(sb.fetches.length, 0);
  assert.deepEqual([...sb._inboxSelected].sort(), ['meeting/c', 'plaud/a', 'upload/b'], 'selection unchanged on cancel');
});

test('confirming a single delete issues exactly one delete request', async () => {
  const sb = makeDeleteSandbox({ items: [single], confirm: true });
  await sb.inboxDeleteRun([single]);
  const posts = sb.fetches.filter(f => f.url === '/api/inbox/delete');
  assert.equal(posts.length, 1);
  assert.deepEqual(posts[0].body.items, [{ source: 'plaud', item_id: 'f_1' }]);
  assert.equal(posts[0].body.remove_knowledge, false);
});

test('confirming a bulk delete issues exactly one request for every selected item', async () => {
  const sb = makeDeleteSandbox({ items: bulkItems, selected: ['plaud/a', 'upload/b'], confirm: true });
  await sb.inboxDeleteSelected();
  const posts = sb.fetches.filter(f => f.url === '/api/inbox/delete');
  assert.equal(posts.length, 1);
  assert.deepEqual(posts[0].body.items, [
    { source: 'plaud', item_id: 'a' },
    { source: 'upload', item_id: 'b' },
  ]);
  assert.deepEqual([...sb._inboxSelected], [], 'only the deleted items leave the selection');
});

// ── Held-mail Decline also deletes: it needs the same confirmation ───────
function makeDeclineSandbox(fnName, opts = {}) {
  const confirms = [];
  const acts = [];
  const items = opts.items || [{ source: 'email', id: 'm1', title: 'invoice.pdf' }];
  const sb = {
    hiveConfirm: async (cfg) => { confirms.push(cfg); return opts.confirm === true; },
    inboxFind: (src, id) => items.find(it => it.source === src && it.id === id),
    inboxEmailAct: async (id, action) => { acts.push({ id, action }); },
    inboxMailLogAct: async (ids, action) => { acts.push({ ids, action }); },
    confirms, acts, String, Promise,
  };
  vm.createContext(sb);
  vm.runInContext(extractFunction(fnName), sb);
  return sb;
}

test('declining one mailed-in item asks first and names the file', async () => {
  const sb = makeDeclineSandbox('inboxEmailDecline', { confirm: false });
  await sb.inboxEmailDecline('m1');
  assert.equal(sb.confirms.length, 1);
  assert.match(sb.confirms[0].title, /Decline this mailed-in item\?/);
  assert.match(sb.confirms[0].message, /invoice\.pdf/);
  assert.equal(sb.confirms[0].danger, true);
  assert.equal(sb.acts.length, 0, 'cancelling never calls the delete endpoint');
});

test('declining one mailed-in item deletes only after the confirm', async () => {
  const sb = makeDeclineSandbox('inboxEmailDecline', { confirm: true });
  await sb.inboxEmailDecline('m1');
  assert.deepEqual(sb.acts, [{ id: 'm1', action: 'decline' }]);
});

test('declining a held mail batch asks once with the count', async () => {
  const sb = makeDeclineSandbox('inboxMailLogDecline', {
    confirm: false,
    items: [
      { source: 'email', id: 'm1', title: 'invoice.pdf' },
      { source: 'email', id: 'm2', title: 'contract.pdf' },
    ],
  });
  await sb.inboxMailLogDecline('m1,m2');
  assert.equal(sb.confirms.length, 1);
  assert.match(sb.confirms[0].title, /Decline 2 mailed-in items\?/);
  assert.match(sb.confirms[0].message, /invoice\.pdf/, 'a sample of what goes');
  assert.equal(sb.acts.length, 0);
});

// ── The shared dialog's keyboard contract ────────────────────────────────
function makeDialogSandbox() {
  const harness = `
function DialogElement(tag) {
  this.tagName = String(tag).toUpperCase();
  this.children = [];
  this.parentNode = null;
  this.attributes = {};
  this.dataset = {};
  this.eventListeners = {};
  this.disabled = false;
  this.offsetParent = {};
  this.value = '';
  this.textContent = '';
  this.className = '';
  this.id = '';
}
DialogElement.prototype.setAttribute = function (k, v) {
  this.attributes[k] = String(v);
  if (k === 'id') this.id = String(v);
  if (k === 'class') this.className = String(v);
  if (k.indexOf('data-') === 0) this.dataset[k.slice(5).replace(/-([a-z])/g, function (_, c) { return c.toUpperCase(); })] = String(v);
};
DialogElement.prototype.appendChild = function (c) { c.parentNode = this; this.children.push(c); return c; };
DialogElement.prototype.remove = function () { if (this.parentNode) this.parentNode.children = this.parentNode.children.filter(function (x) { return x !== this; }, this); };
DialogElement.prototype.addEventListener = function (t, fn) { (this.eventListeners[t] || (this.eventListeners[t] = [])).push(fn); };
DialogElement.prototype.removeEventListener = function (t, fn) { this.eventListeners[t] = (this.eventListeners[t] || []).filter(function (x) { return x !== fn; }); };
DialogElement.prototype.click = function () { (this.eventListeners.click || []).forEach(function (fn) { fn({ target: this }); }, this); };
DialogElement.prototype.focus = function () { document.activeElement = this; };
DialogElement.prototype.select = function () { this.selected = true; };
DialogElement.prototype.querySelector = function (sel) { return dialogQuery(this, sel, true); };
DialogElement.prototype.querySelectorAll = function (sel) { return dialogQuery(this, sel, false); };
Object.defineProperty(DialogElement.prototype, 'innerHTML', {
  set: function (html) { this.children = []; dialogParse(html, this); },
});
function dialogParse(html, root) {
  var re = /<(div|button|input|label|select|option)[^>]*>/g;
  var m;
  while ((m = re.exec(html))) {
    var el = new DialogElement(m[1]);
    m[0].replace(/([a-zA-Z0-9_-]+)="([^"]*)"/g, function (_, k, v) { el.setAttribute(k, v); return ''; });
    root.appendChild(el);
  }
}
function dialogMatch(el, sel) {
  if (!sel) return false;
  if (sel.charAt(0) === '#') return el.id === sel.slice(1);
  if (sel.charAt(0) === '.') return String(el.className || '').split(/\\s+/).indexOf(sel.slice(1)) >= 0;
  if (sel === 'button') return el.tagName === 'BUTTON';
  if (sel === 'input') return el.tagName === 'INPUT';
  var attr = sel.match(/^\\[data-([a-z-]+)\\]$/);
  if (attr) return el.dataset[attr[1].replace(/-([a-z])/g, function (_, c) { return c.toUpperCase(); })] !== undefined;
  return false;
}
function dialogQuery(root, sel, one) {
  var out = [];
  (function walk(n) { for (var i = 0; i < n.children.length; i++) { var c = n.children[i]; if (dialogMatch(c, sel)) out.push(c); walk(c); } })(root);
  return one ? (out[0] || null) : out;
}
var document = {
  body: new DialogElement('body'),
  activeElement: null,
  listeners: {},
  createElement: function (t) { return new DialogElement(t); },
  addEventListener: function (t, fn, capture) { (this.listeners[t] || (this.listeners[t] = [])).push({ fn: fn, capture: !!capture }); },
  removeEventListener: function (t, fn) { this.listeners[t] = (this.listeners[t] || []).filter(function (l) { return l.fn !== fn; }); },
  querySelector: function (sel) { return dialogQuery(this.body, sel, true); },
  querySelectorAll: function (sel) { return dialogQuery(this.body, sel, false); },
  contains: function (el) { var n = el; while (n) { if (n === this.body) return true; n = n.parentNode; } return false; },
  getElementById: function (id) { return dialogQuery(this.body, '#' + id, true); },
};
var _hiveModalSequence = 0;
function hiveRememberModalOpen(el) { _hiveModalSequence++; el.dataset.hiveModalSequence = String(_hiveModalSequence); return el; }
function dialogKey(key, target) {
  var ev = {
    key: key,
    target: target || document.activeElement,
    defaultPrevented: false,
    propagationStopped: false,
    preventDefault: function () { this.defaultPrevented = true; },
    stopPropagation: function () { this.propagationStopped = true; },
    stopImmediatePropagation: function () { this.propagationStopped = true; },
  };
  var all = (document.listeners.keydown || []).slice();
  for (var i = 0; i < all.length && !ev.propagationStopped; i++) if (all[i].capture) all[i].fn(ev);
  for (var j = 0; j < all.length && !ev.propagationStopped; j++) if (!all[j].capture) all[j].fn(ev);
  return ev;
}
function dialogTick() { return new Promise(function (resolve) { setTimeout(resolve, 1); }); }
function dialogMakeTrigger() {
  var b = new DialogElement('button');
  b.className = 'inbox-delete';
  document.body.appendChild(b);
  b.focus();
  return b;
}
function dialogOverlayEl() {
  var out = null;
  document.body.children.forEach(function (c) { if (String(c.className || '').split(/\\s+/).indexOf('hive-dialog-overlay') >= 0) out = c; });
  return out;
}
function dialogFocusInside() {
  var overlay = dialogOverlayEl();
  return !!(overlay && document.activeElement && overlay.children.indexOf(document.activeElement) >= 0);
}
`;
  const sb = { setTimeout, Promise, String, Array, Object, Math, Number, console };
  vm.createContext(sb);
  const funcs = ['hiveDialogEscape', 'hiveNormalizeDialogOptions', 'hiveConfirmIsDanger', 'hiveWireDialog', 'hiveConfirm']
    .map(extractFunction).join('\n');
  vm.runInContext(harness + '\n' + funcs, sb);
  return sb;
}

const DANGER_CFG = '({ title: "Delete this item?", message: "\\u2022 Quarterly planning (plaud)\\n\\nThis cannot be undone.", confirmLabel: "Delete", danger: true })';

test('the delete confirmation is the hive dialog with destructive styling and focus inside it', async () => {
  const sb = makeDialogSandbox();
  vm.runInContext('dialogMakeTrigger()', sb);
  const p = vm.runInContext('hiveConfirm(' + DANGER_CFG + ')', sb);
  await vm.runInContext('dialogTick()', sb);
  const state = vm.runInContext(`({
    open: !!dialogOverlayEl(),
    role: dialogOverlayEl() && dialogOverlayEl().querySelector('.hive-dialog').attributes.role,
    modal: dialogOverlayEl() && dialogOverlayEl().querySelector('.hive-dialog').attributes['aria-modal'],
    danger: dialogOverlayEl() && dialogOverlayEl().querySelector('.primary').className.indexOf('btn-danger') >= 0,
    focusInDialog: dialogFocusInside(),
    onCancel: document.activeElement === dialogOverlayEl().querySelector('.cancel')
  })`, sb);
  assert.equal(state.open, true);
  assert.equal(state.role, 'dialog');
  assert.equal(state.modal, 'true');
  assert.equal(state.danger, true, 'the confirm button uses the destructive class');
  assert.equal(state.focusInDialog, true, 'focus lands in the dialog');
  assert.equal(state.onCancel, true, 'a destructive dialog starts on Cancel, not on Delete');
  vm.runInContext('dialogOverlayEl().querySelector(".cancel").click()', sb);
  assert.equal(await p, false);
});

test('Escape cancels, stops propagation to the reading pane, and returns focus to the trigger', async () => {
  const sb = makeDialogSandbox();
  vm.runInContext('globalThis.__trigger = dialogMakeTrigger();', sb);
  const p = vm.runInContext('hiveConfirm(' + DANGER_CFG + ')', sb);
  await vm.runInContext('dialogTick()', sb);
  // The reading pane listens on the document in the bubble phase; it must not
  // see an Escape that the dialog already handled.
  vm.runInContext('globalThis.__readingPaneEscaped = false; document.addEventListener("keydown", function () { globalThis.__readingPaneEscaped = true; });', sb);
  const ev = vm.runInContext('dialogKey("Escape")', sb);
  assert.equal(ev.defaultPrevented, true);
  assert.equal(ev.propagationStopped, true, 'the reading pane behind the dialog is guarded');
  assert.equal(await p, false, 'Escape resolves as cancel');
  assert.equal(vm.runInContext('__readingPaneEscaped', sb), false);
  assert.equal(vm.runInContext('document.activeElement === __trigger', sb), true, 'focus returns to the trash button');
});

test('Enter on Cancel cancels and never confirms; Enter on Delete confirms', async () => {
  const sb = makeDialogSandbox();
  vm.runInContext('globalThis.__trigger = dialogMakeTrigger();', sb);
  const p = vm.runInContext('hiveConfirm(' + DANGER_CFG + ')', sb);
  await vm.runInContext('dialogTick()', sb);
  // Initial focus is Cancel: Enter must not delete.
  vm.runInContext('dialogKey("Enter")', sb);
  let settled = false;
  p.then(() => { settled = true; });
  await vm.runInContext('dialogTick()', sb);
  assert.equal(settled, false, 'Enter on Cancel leaves the dialog open');
  assert.equal(vm.runInContext('!!dialogOverlayEl()', sb), true);
  // Focus the destructive button explicitly; now Enter confirms.
  vm.runInContext('dialogOverlayEl().querySelector(".primary").focus(); dialogKey("Enter");', sb);
  assert.equal(await p, true);
});
