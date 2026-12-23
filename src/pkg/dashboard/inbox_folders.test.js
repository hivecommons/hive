// Inbox folders, Apple Mail style: the mailboxes rail (groups, counts,
// selected state), drag-and-drop attributes plus the keyboard Move to
// folder action, the sort control (default Newest, per-identity choice),
// optimistic moves with rollback, and the older-hive payload with no folder
// fields rendering none of it. Functions are extracted from the generated
// page and run in a sandbox with the browser pieces they touch injected.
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
const lineSrc = prefix => {
  const at = html.indexOf(prefix);
  assert.ok(at >= 0, prefix + ' not found');
  return html.slice(at, html.indexOf('\n', at));
};
const escapeHtml = s => String(s == null ? '' : s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');

// The constants inbox-folders.js declares, verbatim from the page.
const CONST_LINES = [
  'const INBOX_SORT_NEWEST =', 'const INBOX_SORT_OLDEST =', 'const INBOX_SORT_TITLE =', 'const INBOX_SORT_SOURCE =',
  'const INBOX_SORTS =', 'const INBOX_SORT_LABELS =', 'const INBOX_SORT_DEFAULT =', 'const INBOX_SORT_KEY_PREFIX =',
  'const INBOX_FOLDER_UI_KEY_PREFIX =', 'const INBOX_DRAG_LONGPRESS_MS =', 'const INBOX_DRAG_SLOP_PX =', 'const INBOX_DAY_MS =',
  'const INBOX_INGEST_DATE_TITLE =',
].map(lineSrc).join('\n');

const FOLDER_FNS = ['inboxFoldersEnabled', 'inboxFoldersCanFile', 'inboxIdentity', 'inboxSortRead', 'inboxSortEffective', 'inboxSortPersist',
  'inboxSortServerValue', 'inboxListUrl', 'inboxSortChange', 'inboxSortedItems', 'inboxSortControlHtml', 'inboxFolderUIRead', 'inboxFolderUIWrite',
  'inboxFolderGroupOpen', 'inboxFolderToggleGroup', 'inboxFolderSelect', 'inboxFolderDrawerToggle', 'inboxFolderCounts', 'inboxFolderCountHtml',
  'inboxFoldersRailHtml', 'inboxMailShellHtml', 'inboxReadingPaneHtml', 'inboxReadingActionsHtml', 'inboxOpenReading', 'inboxCloseReading', 'inboxThreadWrap',
  'inboxDateGroupLabel', 'inboxGroupedItemsHtmlParts', 'inboxGroupedItemsHtml', 'inboxListHtml', 'inboxEmptyMessage',
  'inboxItemDate', 'inboxDateIsIngest', 'inboxDateHtml',
  'inboxMoveButtonHtml', 'inboxMoveItems', 'inboxKeyRef', 'inboxWireItems', 'inboxItemKey'];

const mkStorage = () => {
  const m = new Map();
  return { getItem: k => (m.has(k) ? m.get(k) : null), setItem: (k, v) => { m.set(k, String(v)); }, removeItem: k => { m.delete(k); } };
};

// Sandbox for the folder functions. cache is the GET /api/inbox payload;
// role and user shape the viewer; failMove makes the move API fail; content
// is the per-item content cache the reading pane reads.
const folderHarness = ({ cache = {}, role = 'owner', user = 'ana@example.com', storage = mkStorage(), failMove = false, content = {}, searching = false } = {}) => {
  const calls = { renders: 0, toasts: [], fetches: [], loads: [] };
  const document = { getElementById: () => null };
  const fetch = async (url, opts) => {
    calls.fetches.push({ url, opts });
    if (failMove) return { ok: false, status: 500, json: async () => ({ error: 'the folder store is on fire' }) };
    return { ok: true, status: 200, json: async () => ({ moved: 1 }) };
  };
  const api = new Function('_inboxCache', '_inboxContent', 'window', 'localStorage', 'document', 'fetch', 'escapeHtml', 'renderInbox', 'fetchInbox', 'showToast',
    'inboxCanShare', 'inboxFind', 'inboxItemHtml', 'formatDashboardDate', 'formatDashboardDateTime', 'inboxTitleParts', 'inboxViewerCanPlay',
    'inboxItemHasAudio', 'inboxEmailFileUrl', 'inboxLoadContent', 'hiveConfirm', 'kbShowModal', 'kbCloseModal', 'inboxPopMenu', 'calls',
    'inboxMailSearchActive', 'inboxMailSearchHeadHtml',
    CONST_LINES + '\n' +
    'let _inboxFolderSel = "", _inboxFolderDrawerOpen = false, _inboxReadingKey = "";\n' +
    FOLDER_FNS.map(fnSrc).join('\n') +
    '\nreturn { ' + FOLDER_FNS.join(', ') + ', sel: () => _inboxFolderSel, drawer: () => _inboxFolderDrawerOpen, reading: () => _inboxReadingKey };')(
    cache, content, { _hiveRole: role, _hiveUser: user }, storage, document, fetch, escapeHtml,
    () => { calls.renders++; }, () => { calls.renders++; }, msg => { calls.toasts.push(msg); },
    // The page's admission (owner, merger, read-write - the same ranking the
    // server's requireInboxAccess uses), faked for the sandbox.
    r => r === 'owner' || r === 'merger' || r === 'read-write', (s, i) => (cache.items || []).find(it => it.source === s && it.id === i),
    it => '<div class="kb-fact-item inbox-item" data-inbox-key="' + escapeHtml(it.source + '/' + it.id) + '"></div>',
    () => 'Jan 1, 2026', () => 'Jan 1, 2026 09:00', t => ({ title: String(t || ''), id: '' }),
    () => role === 'owner' || role === 'merger' || role === 'read-write', () => true, it => '/api/inbox/email/' + (it || {}).id + '/file',
    (s, i) => { calls.loads.push(s + '/' + i); },
    async () => true, () => {}, () => {}, () => {}, calls,
    () => searching, () => '<div class="inbox-list-head inbox-search-head"><span class="muted-xs">Results</span></div>');
  return { api, calls, storage };
};

const FOLDERS = [
  { id: 'fld-1', name: 'Specs', created_at: '2026-12-01T09:00:00Z' },
  { id: 'fld-2', name: 'Later', created_at: '2026-12-02T09:00:00Z' },
];
const cacheWithFolders = () => ({
  folders: FOLDERS.map(f => ({ ...f })),
  items: [
    { source: 'plaud', id: 'a', title: 'Undated', processed: false },
    { source: 'plaud', id: 'b', title: 'Filed, unread', folder_id: 'fld-1', processed: false },
    { source: 'zoom', id: 'c', title: 'Filed, done', folder_id: 'fld-1', processed: true },
    { source: 'upload', id: 'd', title: 'Later, done', folder_id: 'fld-2', processed: true },
  ],
});

// ── The rail: collapsible group, rows with unread/total counts, selected
// state, drop targets ──
test('the rail renders a collapsible Folders group with per-folder unread/total counts and drop targets', () => {
  const { api } = folderHarness({ cache: cacheWithFolders() });
  const rail = api.inboxFoldersRailHtml();
  assert.match(rail, /class="inbox-folders-rail"/);
  assert.match(rail, /aria-label="Mailboxes"/);
  // The group head is a chevron disclosure that starts expanded (and every
  // new control carries an experience tag for the untagged-control ratchet).
  assert.match(rail, /data-action="inboxFolderToggleGroup" data-ux-tier="beginner" aria-expanded="true"/);
  assert.match(rail, /<span class="inbox-folder-chevron" aria-hidden="true">▾<\/span> Folders/);
  // The implicit Inbox row plus one row per folder, each a drop target.
  assert.match(rail, /data-inbox-drop=""/);
  assert.match(rail, /data-inbox-drop="fld-1"/);
  assert.match(rail, /data-inbox-drop="fld-2"/);
  assert.match(rail, /📥<\/span><span class="inbox-folder-name">Inbox/);
  assert.match(rail, /📁<\/span><span class="inbox-folder-name">Specs</);
  // Counts are right-aligned unread/total: fld-1 holds 2 items, 1 unread;
  // fld-2 holds 1 processed item, so it shows the plain total.
  assert.match(rail, /<span class="inbox-folder-count"><strong>1<\/strong>\/2</);
  assert.match(rail, /<span class="inbox-folder-count">1</);
  // Writers get the new-folder control and per-folder actions.
  assert.match(rail, /data-action="inboxFolderNew"/);
  assert.match(rail, /data-action="inboxFolderMenu"/);
});

test('the selected folder is marked on exactly its row', () => {
  const { api, calls } = folderHarness({ cache: cacheWithFolders() });
  api.inboxFolderSelect('fld-1');
  assert.strictEqual(api.sel(), 'fld-1');
  assert.ok(calls.renders > 0, 'selecting re-renders');
  const rail = api.inboxFoldersRailHtml();
  assert.strictEqual((rail.match(/is-selected/g) || []).length, 1, 'exactly one selected row');
  const selAt = rail.indexOf('inbox-folder-row is-selected');
  assert.ok(rail.slice(selAt, rail.indexOf('>', selAt)).includes('data-inbox-drop="fld-1"'), 'the Specs row is the selected one');
  assert.ok(api.drawer() === false, 'selecting closes the phone drawer');
  // Back to the Inbox.
  api.inboxFolderSelect('');
  assert.strictEqual(api.sel(), '');
  assert.strictEqual((api.inboxFoldersRailHtml().match(/is-selected/g) || []).length, 1);
});

test('the group collapses and the state persists per identity', () => {
  const storage = mkStorage();
  const a = folderHarness({ cache: cacheWithFolders(), user: 'ana@example.com', storage });
  a.api.inboxFolderToggleGroup();
  assert.match(a.api.inboxFoldersRailHtml(), /aria-expanded="false"/);
  assert.match(a.api.inboxFoldersRailHtml(), /<span class="inbox-folder-chevron" aria-hidden="true">▸<\/span>/);
  assert.ok(a.api.inboxFoldersRailHtml().includes(' hidden'), 'the collapsed list is hidden');
  // Another identity on the same browser starts expanded and cannot see
  // Ana's collapse.
  const bole = folderHarness({ cache: cacheWithFolders(), user: 'bole@example.com', storage });
  assert.match(bole.api.inboxFoldersRailHtml(), /aria-expanded="true"/);
  // Ana's choice survives a fresh harness (localStorage).
  const ana2 = folderHarness({ cache: cacheWithFolders(), user: 'ana@example.com', storage });
  assert.match(ana2.api.inboxFoldersRailHtml(), /aria-expanded="false"/);
});

test('a read-write viewer gets the folder write affordances; a read-only viewer never reaches the rail at all', () => {
  const { api } = folderHarness({ cache: cacheWithFolders(), role: 'read-write' });
  const rail = api.inboxFoldersRailHtml();
  assert.match(rail, /data-action="inboxFolderNew"/);
  assert.match(rail, /data-action="inboxFolderMenu"/);
  assert.match(api.inboxMoveButtonHtml({ source: 'plaud', id: 'a' }), /data-action="inboxMoveMenu"/);
  // Read-only no longer sees a reduced inbox: the section itself is role
  // hidden and the listing is refused server-side (asserted in
  // inbox_mail.test.js and api_inbox_access_test.go).
  assert.strictEqual(folderHarness({ cache: cacheWithFolders(), role: 'read' }).api.inboxFoldersCanFile(), false);
  const render = fnSrc('renderInbox');
  assert.ok(render.includes('inboxRoleAllowed()'), 'renderInbox refuses roles below read-write');
});

// A merger is admitted by the same routes server-side (requireInboxAccess
// ranks merger above read-write), so the page's own gates must not hide the
// write controls from one: the page functions defer to the role ranking.
test('a merger gets the folder write affordances, like the server admits', () => {
  const { api } = folderHarness({ cache: cacheWithFolders(), role: 'merger' });
  assert.strictEqual(api.inboxFoldersCanFile(), true);
  const rail = api.inboxFoldersRailHtml();
  assert.match(rail, /data-action="inboxFolderNew"/);
  assert.match(rail, /data-action="inboxFolderMenu"/);
  assert.match(api.inboxMoveButtonHtml({ source: 'plaud', id: 'a' }), /data-action="inboxMoveMenu"/);
  // The page's own gates defer to the role ranking rather than listing
  // roles by hand (which is how merger was left out).
  assert.match(fnSrc('inboxCanShare'), /dashboardRoleAtLeast/, 'inboxCanShare uses the role ranking');
  assert.match(fnSrc('inboxViewerCanPlay'), /dashboardRoleAtLeast/, 'inboxViewerCanPlay uses the role ranking');
});

// The reported bug: an identity with zero folders received no folders field
// (the store returned nil, omitempty dropped it), so the client rendered no
// rail at all - and with it no New folder control, so there was no way to
// create the first folder. A "folders": [] payload must render the rail.
test('a payload with zero folders still renders the rail with its New folder control', () => {
  const { api } = folderHarness({ cache: { folders: [], items: [{ source: 'plaud', id: 'a', title: 'Only item', processed: false }] }, role: 'owner' });
  assert.strictEqual(api.inboxFoldersEnabled(), true);
  const rail = api.inboxFoldersRailHtml();
  assert.match(rail, /class="inbox-folders-rail"/);
  // The implicit Inbox row is there, as a drop target, with its count.
  assert.match(rail, /data-inbox-drop=""/);
  assert.match(rail, /📥<\/span><span class="inbox-folder-name">Inbox/);
  assert.match(rail, /<span class="inbox-folder-count"><strong>1<\/strong>\/1/, 'the Inbox shows 1/1');
  // And the create control: visible, named, keyboard reachable (a button),
  // with the 44px minimum target in the shipped CSS.
  assert.match(rail, /<button type="button" class="hv-btn btn-secondary btn-sm inbox-folder-new" data-action="inboxFolderNew" data-ux-tier="beginner" title="New folder" aria-label="New folder">＋<\/button>/);
  assert.match(html, /\.inbox-folder-new \{[^}]*min-width: var\(--tap-target-touch\)[^}]*min-height: var\(--tap-target-touch\)/, 'the New folder button keeps the 44px minimum target');
  const shell = api.inboxMailShellHtml('<div>list</div>');
  assert.ok(!shell.includes('no-rail'), 'the rail column renders with zero folders');
  assert.ok(shell.includes('inbox-folders-rail'));
  // The empty-folder message points at the ways to file, and the empty
  // Inbox still explains how items arrive.
  assert.ok(!api.inboxEmptyMessage(0).includes('This folder is empty'), 'the Inbox empty state, not a folder one');
});

// ── Drag attributes and the Move to folder action ──
test('every item carries drag attributes and a Move to folder action for writers', () => {
  const { api } = folderHarness({ cache: cacheWithFolders(), role: 'read-write' });
  const btn = api.inboxMoveButtonHtml({ source: 'plaud', id: 'b', title: 'Filed, unread' });
  assert.match(btn, /data-action="inboxMoveMenu"/);
  assert.match(btn, /aria-label="Move to folder"/);
  assert.match(btn, /aria-haspopup="menu"/);
  assert.match(btn, /data-arg0="plaud" data-arg1="b" data-arg-types="s,s,t"/);
  // The item's left-edge grab bar is the drag source, not the whole card:
  // inboxItemHtml renders it, and inboxItemGrabBarHtml wires data-inbox-drag
  // and draggable through inboxFoldersCanFile.
  const itemSrc = fnSrc('inboxItemHtml');
  assert.ok(itemSrc.includes('inboxItemGrabBarHtml(it)'), 'inboxItemHtml renders the grab bar');
  assert.ok(!itemSrc.includes('data-inbox-drag'), 'the card itself carries no drag key');
  const barSrc = fnSrc('inboxItemGrabBarHtml');
  assert.ok(barSrc.includes('data-inbox-drag'), 'the grab bar emits the drag key');
  assert.ok(barSrc.includes('draggable="true"'), 'the grab bar is what drags');
  assert.ok(barSrc.includes('inboxFoldersCanFile'), 'dragging is gated on the viewer being able to file');
  assert.ok(itemSrc.includes('inboxMoveButtonHtml'), 'the move action renders with the other item actions');
  // The drop side: rail rows carry data-inbox-drop (asserted above), and
  // the drag handlers are wired at the document level.
  for (const ev of ['dragstart', 'dragover', 'drop', 'dragend', 'pointerdown', 'pointermove', 'pointerup', 'pointercancel']) {
    assert.ok(html.includes("document.addEventListener('" + ev + "'"), 'the ' + ev + ' handler is registered');
  }
  assert.ok(html.includes('touchmove'), 'touch scrolling yields to an active long-press drag');
});

test('a move is optimistic, rolled back and reported loudly when the API fails', async () => {
  const cache = cacheWithFolders();
  const { api, calls } = folderHarness({ cache, role: 'owner', failMove: true });
  await api.inboxMoveItems(['plaud/a'], 'fld-1');
  // The API was called with the folder id...
  assert.strictEqual(calls.fetches.length, 1);
  const body = JSON.parse(calls.fetches[0].opts.body);
  assert.deepStrictEqual(body.items, [{ source: 'plaud', item_id: 'a' }]);
  assert.strictEqual(body.folder_id, 'fld-1');
  // ...the optimistic update was rendered and then rolled back...
  assert.ok(calls.renders >= 2, 'optimistic render plus rollback render, got ' + calls.renders);
  assert.strictEqual(cache.items[0].folder_id || '', '', 'the item is back in the Inbox');
  // ...and the failure is visible, not silent.
  assert.strictEqual(calls.toasts.length, 1);
  assert.match(calls.toasts[0], /Could not move the item: the folder store is on fire/);
});

test('a successful move keeps the optimistic state and refreshes', async () => {
  const cache = cacheWithFolders();
  const { api, calls } = folderHarness({ cache, role: 'owner' });
  await api.inboxMoveItems(['plaud/a', 'zoom/c'], 'fld-2');
  assert.strictEqual(cache.items[0].folder_id, 'fld-2');
  assert.strictEqual(cache.items[2].folder_id, 'fld-2');
  assert.match(calls.toasts[0], /Moved 2 items to Later/);
  assert.ok(calls.renders >= 1);
});

// ── Sorting ──
test('the sort default is Newest, the choice persists per identity, and only date orders reach the server', () => {
  const storage = mkStorage();
  const a = folderHarness({ cache: cacheWithFolders(), user: 'ana@example.com', storage });
  assert.strictEqual(a.api.inboxSortEffective(), 'newest');
  // The control offers exactly the four Apple Mail orders, Newest selected.
  const control = a.api.inboxSortControlHtml();
  assert.match(control, /aria-label="Sort messages"/);
  for (const [v, l] of [['newest', 'Newest'], ['oldest', 'Oldest'], ['title', 'Title'], ['source', 'Source']]) {
    assert.match(control, new RegExp('value="' + v + '"[^>]*>' + l + '</option>'));
  }
  assert.match(control, /value="newest" selected/);
  // Ana picks Title: presentational, so it is applied client-side without
  // a refetch.
  a.api.inboxSortPersist('title');
  assert.strictEqual(a.api.inboxSortEffective(), 'title');
  const fetchesBefore = a.calls.fetches.length;
  const rendersBefore = a.calls.renders;
  a.api.inboxSortChange({ value: 'title' });
  assert.strictEqual(a.calls.fetches.length, fetchesBefore, 'title sort does not refetch');
  assert.ok(a.calls.renders > rendersBefore, 'title sort re-renders');
  // Oldest goes to the server; presentational sorts map to its default.
  assert.strictEqual(a.api.inboxSortServerValue('oldest'), 'oldest');
  assert.strictEqual(a.api.inboxSortServerValue('title'), 'newest');
  assert.strictEqual(a.api.inboxSortServerValue('source'), 'newest');
  assert.strictEqual(a.api.inboxListUrl(), '/api/inbox?sort=newest', 'the listing URL carries the server-side sort');
  a.api.inboxSortPersist('oldest');
  assert.strictEqual(a.api.inboxListUrl(), '/api/inbox?sort=oldest');
  a.api.inboxSortPersist('title');
  assert.strictEqual(a.api.inboxListUrl(), '/api/inbox?sort=newest', 'a presentational sort still lists newest-first from the server');
  // Bole, another login on the same browser, still defaults to Newest.
  const bole = folderHarness({ cache: cacheWithFolders(), user: 'bole@example.com', storage });
  assert.strictEqual(bole.api.inboxSortEffective(), 'newest');
});

test('the browser never re-sorts the server date orders', () => {
  const { api } = folderHarness({ cache: cacheWithFolders() });
  const server = [{ source: 'zoom', id: 'z1', recorded_at: '2026-12-16T10:00:00Z' }, { source: 'plaud', id: 'p1', recorded_at: '2026-12-15T10:00:00Z' }];
  api.inboxSortPersist('newest');
  assert.deepStrictEqual(api.inboxSortedItems(server), server, 'newest keeps the server order');
  api.inboxSortPersist('oldest');
  assert.deepStrictEqual(api.inboxSortedItems(server), server, 'oldest keeps the server order');
  // Presentational orders are client-side and deterministic.
  api.inboxSortPersist('title');
  assert.deepStrictEqual(api.inboxSortedItems([
    { source: 'plaud', id: 'b', title: 'Zebra' }, { source: 'plaud', id: 'a', title: 'Aardvark' },
  ]).map(it => it.id), ['a', 'b']);
  api.inboxSortPersist('source');
  assert.deepStrictEqual(api.inboxSortedItems([
    { source: 'zoom', id: 'z', title: 'A' }, { source: 'plaud', id: 'p', title: 'B' },
  ]).map(it => it.source), ['plaud', 'zoom']);
});

test('date groups merge items into Today, Yesterday, then the date; an ingest date groups by its resolved date', () => {
  const { api } = folderHarness({ cache: cacheWithFolders() });
  const iso = d => d.toISOString();
  const yesterday = new Date(Date.now() - 24 * 60 * 60 * 1000);
  const items = [
    { source: 'plaud', id: 't', recorded_at: iso(new Date()), title: 'today' },
    // A renamed Plaud item whose source no longer has a time: the server
    // resolved the hive's ingest time and marked it, and it groups by that
    // same date, never under a separate undated heading.
    { source: 'plaud', id: 'i', recorded_at: iso(new Date()), date_source: 'ingest', title: 'renamed' },
    { source: 'plaud', id: 'y', recorded_at: iso(yesterday), title: 'yesterday' },
    { source: 'plaud', id: 'o', recorded_at: '2026-11-01T09:00:00Z', title: 'older' },
    { source: 'plaud', id: 'n', title: 'legacy payload with no date' },
  ];
  api.inboxSortPersist('newest');
  const grouped = api.inboxGroupedItemsHtml(items);
  const labels = grouped.match(/<div class="inbox-date-group"[^>]*>([^<]+)<\/div>/g).map(s => s.replace(/<[^>]+>/g, ''));
  assert.deepStrictEqual(labels, ['Today', 'Yesterday', 'Jan 1, 2026', 'Earlier']);
  assert.ok(grouped.indexOf('Today') < grouped.indexOf('Yesterday'), 'newest order groups today first');
  // The ingest-dated item sits in the Today group, not in a group of its own.
  const todayBlock = grouped.slice(grouped.indexOf('Today'), grouped.indexOf('Yesterday'));
  assert.ok(todayBlock.includes('plaud/t') && todayBlock.includes('plaud/i'), 'the ingest date groups with the same day');
  // No group is ever labelled "no date".
  assert.ok(!/no date/i.test(grouped), 'an undated heading never renders');
  // A presentational order does not interleave date groups.
  api.inboxSortPersist('title');
  assert.ok(!api.inboxGroupedItemsHtml(items).includes('inbox-date-group'));
});

// The oldest order comes from the server with the ingest-dated items in
// their resolved position, so the client's groups derived from the same
// timestamps can never contradict the order. A payload with no usable
// timestamp at all (an older hive) closes both directions with "Earlier",
// never an undated heading.
test('the oldest order groups oldest-first, and a legacy dateless payload closes with Earlier', () => {
  const { api } = folderHarness({ cache: cacheWithFolders() });
  const items = [
    { source: 'upload', id: 'old', recorded_at: '2026-11-01T09:00:00Z', title: 'oldest' },
    { source: 'plaud', id: 'mid', recorded_at: '2026-11-14T09:00:00Z', title: 'middle' },
    { source: 'email', id: 'new', recorded_at: '2026-11-17T09:00:00Z', title: 'newest' },
    { source: 'plaud', id: 'n', title: 'legacy payload with no date' },
  ];
  api.inboxSortPersist('oldest');
  const grouped = api.inboxGroupedItemsHtml(items);
  const labels = grouped.match(/<div class="inbox-date-group"[^>]*>([^<]+)<\/div>/g).map(s => s.replace(/<[^>]+>/g, ''));
  // The stubbed formatDashboardDate renders every past date the same, so
  // the three dated items share one header; what matters is that the
  // header sequence follows the server order.
  assert.deepStrictEqual(labels, ['Jan 1, 2026', 'Earlier']);
  const keys = grouped.match(/data-inbox-key="[^"]+"/g).map(s => s.slice(s.indexOf('"') + 1, -1));
  assert.deepStrictEqual(keys, ['upload/old', 'plaud/mid', 'email/new', 'plaud/n'], 'the server order is rendered as-is');
  assert.ok(!/no date/i.test(grouped), 'an undated heading never renders');
});

// ── The list header owns the controls and the first date heading, so the
// item list starts at the first card and the reading pane (CSS) can start
// from the same grid row without an offset constant ──
test('the list header carries the controls and the first date heading, and the item list starts with the first item', () => {
  const { api } = folderHarness({ cache: cacheWithFolders() });
  const items = [
    { source: 'plaud', id: 't', title: 'today', recorded_at: new Date().toISOString() },
    { source: 'plaud', id: 'o', title: 'older', recorded_at: '2026-11-01T09:00:00Z' },
  ];
  api.inboxSortPersist('newest');
  const list = api.inboxListHtml(items);
  // One header block opens the list: the controls row, then the first date
  // heading, and nothing else before the item list.
  assert.match(list, /^<div class="inbox-list-header has-lead"><div class="inbox-list-head">.*<div class="inbox-date-group" role="heading" aria-level="3">Today<\/div><\/div><div class="kb-fact-list inbox-list">/);
  // The item list opens with the first item, not a second copy of the lead
  // heading, so its top edge is the first card's top edge.
  const listBody = list.slice(list.indexOf('<div class="kb-fact-list'));
  assert.ok(listBody.startsWith('<div class="kb-fact-list inbox-list"><div class="kb-fact-item'), 'the item list starts at the first card');
  assert.ok(!listBody.slice(0, listBody.indexOf('data-inbox-key="plaud/t"')).includes('inbox-date-group'), 'no date heading precedes the first item inside the list');
  // Every later group heading stays between items.
  assert.ok(listBody.indexOf('Jan 1, 2026') > listBody.indexOf('plaud/t'), 'the next group heading stays inside the list');
  // The whole-list renderer still emits every heading for its other callers.
  const grouped = api.inboxGroupedItemsHtml(items);
  assert.strictEqual((grouped.match(/inbox-date-group/g) || []).length, 2);
  assert.ok(grouped.indexOf('Today') < grouped.indexOf('data-inbox-key="plaud/t"'));
});

test('a presentational order has a header of controls only, with no heading height to assume', () => {
  const { api } = folderHarness({ cache: cacheWithFolders() });
  api.inboxSortPersist('title');
  const list = api.inboxListHtml([{ source: 'plaud', id: 'a', title: 'Aardvark', recorded_at: '2026-11-01T09:00:00Z' }]);
  assert.match(list, /^<div class="inbox-list-header"><div class="inbox-list-head">/);
  const header = list.slice(0, list.indexOf('<div class="kb-fact-list'));
  assert.ok(!header.includes('inbox-date-group'), 'no date heading without a date order');
  assert.ok(!header.includes('has-lead'));
});

test('a filtered empty list keeps the header, so the reading pane aligns with the list body where the first item would be', () => {
  const { api } = folderHarness({ cache: cacheWithFolders(), searching: true });
  const list = api.inboxListHtml([]);
  assert.match(list, /^<div class="inbox-list-header"><div class="inbox-list-head inbox-search-head">/);
  assert.ok(list.endsWith('</div><div class="kb-fact-list inbox-list"><div class="muted-note">No results.</div></div>'));
  assert.ok(!list.includes('inbox-date-group'));
  assert.ok(!list.includes('has-lead'));
});

// ── Older hives: no folder fields in the payload, no folder UI ──
test('nothing folder-related renders when the payload omits folders (or sends null: no folder store)', () => {
  const noFolders = { items: [{ source: 'plaud', id: 'a', title: 'x', processed: false }] };
  const { api } = folderHarness({ cache: noFolders, role: 'owner' });
  assert.strictEqual(api.inboxFoldersEnabled(), false);
  // A hive without the folder store sends "folders": null (the field is no
  // longer omitempty, so the store-enabled case always carries an array);
  // null is still the older-hive contract: no rail.
  const nullFolders = folderHarness({ cache: { folders: null, items: noFolders.items }, role: 'owner' });
  assert.strictEqual(nullFolders.api.inboxFoldersEnabled(), false);
  // The list still renders (with the sort control and date groups) but no
  // rail, no drawer button, no drop targets.
  const list = api.inboxListHtml(noFolders.items);
  assert.ok(list.includes('kb-fact-list inbox-list'));
  assert.ok(!list.includes('inbox-folders-rail'));
  assert.ok(!list.includes('data-inbox-drop'));
  assert.match(list, /aria-label="Sort messages"/);
  assert.ok(!api.inboxEmptyMessage(1).includes('folder'), 'the plain empty state has no folder wording');
  // renderInbox shows the Folders drawer button only with a folder payload,
  // and the shell it wraps drops the rail without one.
  const render = fnSrc('renderInbox');
  assert.ok(render.includes("inboxFoldersEnabled() ? '<button"), 'the Folders drawer button renders only with a folder payload');
  const shell = api.inboxMailShellHtml('<div>list</div>');
  assert.ok(shell.includes('inbox-mail no-rail'), 'the shell drops the rail column without a folder payload');
  assert.ok(!shell.includes('inbox-folders-rail'));
  assert.ok(shell.includes('inbox-reading'), 'the reading pane is part of the shell');
  // And items are not draggable without folders.
  assert.strictEqual(api.inboxFoldersCanFile(), false);
  assert.strictEqual(api.inboxMoveButtonHtml({ source: 'plaud', id: 'a' }), '');
});

// ── The reading pane: the third pane of the mail client ──
test('the reading pane opens an item with its full content, and closes', () => {
  const content = { 'plaud/b': { summary: 'The whole summary', transcript: 'The whole transcript', highlights: '- 05:03' } };
  const { api, calls } = folderHarness({ cache: cacheWithFolders(), content });
  // Empty state before anything is opened.
  assert.match(api.inboxReadingPaneHtml(), /Select an item to read it here\./);
  // Opening fetches the content when it is not cached, and renders the
  // full body when it is.
  api.inboxOpenReading('plaud', 'a');
  assert.strictEqual(api.reading(), 'plaud/a');
  assert.deepStrictEqual(calls.loads, ['plaud/a'], 'uncached content is fetched on open');
  assert.match(api.inboxReadingPaneHtml(), /Loading…/);
  api.inboxOpenReading('plaud', 'b');
  assert.deepStrictEqual(calls.loads, ['plaud/a'], 'cached content is not refetched');
  const pane = api.inboxReadingPaneHtml();
  assert.match(pane, /The whole summary/);
  assert.match(pane, /The whole transcript/);
  assert.match(pane, /- 05:03/);
  assert.ok(!pane.includes('Loading…'));
  // The pane carries its own media slot (the player lands here first) and
  // a labelled close control; Esc is wired at the document level.
  assert.match(pane, /data-inbox-reading-media="plaud\/b"/);
  assert.match(pane, /data-action="inboxCloseReading" data-ux-tier="beginner" aria-label="Close reading pane"/);
  assert.ok(html.includes("e.key !== 'Escape'"), 'Esc closes the reading pane');
  // The list marks the open item and its title opens the pane.
  const itemSrc = fnSrc('inboxItemHtml');
  assert.ok(itemSrc.includes('data-action="inboxOpenReading"'), 'the item title opens the reading pane');
  assert.ok(itemSrc.includes('data-keydown-action="inboxOpenReading"'), 'Enter on the title opens it too');
  assert.ok(itemSrc.includes('is-reading'), 'the open item is marked in the list');
  assert.ok(fnSrc('inboxPlay').includes('data-inbox-reading-media'), 'playback prefers the reading pane slot');
  // Closing returns to the empty state.
  api.inboxCloseReading();
  assert.strictEqual(api.reading(), '');
  assert.match(api.inboxReadingPaneHtml(), /Select an item to read it here\./);
});

// The empty state and the opened item share one pane slot: the shell carries
// has-reading-pane whenever the pane is rendered, so the CSS places the empty
// state where the item content will be instead of auto-placing it under the
// list. has-reading stays the opened-item state (it hides the list on phones).
test('the reading pane reserves its slot before anything is selected', () => {
  const { api } = folderHarness({ cache: cacheWithFolders() });
  const empty = api.inboxMailShellHtml('<div>list</div>');
  assert.match(empty, /class="inbox-mail[^"]*has-reading-pane/, 'the pane slot is reserved in the empty state');
  assert.ok(!/(^|\s)has-reading(\s|$)/.test(empty.match(/class="(inbox-mail[^"]*)"/)[1]), 'no item is open yet');
  assert.match(empty, /<aside class="inbox-reading" id="inbox-reading"[^>]*>.*Select an item to read it here\./);
  // Opening an item adds has-reading without changing the pane's slot.
  api.inboxOpenReading('plaud', 'b');
  const open = api.inboxMailShellHtml('<div>list</div>');
  assert.match(open, /class="inbox-mail[^"]*has-reading/);
  assert.match(open, /class="inbox-mail[^"]*has-reading-pane/);
  // The layout rules that make the slot real are part of the page.
  assert.ok(html.includes('.inbox-mail:is(.has-reading, .has-reading-pane) .inbox-reading { grid-column: 3; grid-row: 2; }'), 'the empty state is placed in the reading column');
  assert.ok(html.includes('.inbox-mail.no-rail:is(.has-reading, .has-reading-pane) .inbox-reading { grid-column: 2; }'), 'and in the right column without a rail');
  assert.ok(html.includes('.inbox-mail:is(.has-reading, .has-reading-pane) { grid-template-columns: 200px'), 'the pane column is reserved');
  // On a phone the empty pane has no slot: the list keeps the single pane
  // until an item opens.
  const phone = html.slice(html.indexOf('@media (max-width: 720px)'));
  assert.ok(phone.includes('#inbox-section .inbox-mail.has-reading-pane:not(.has-reading) .inbox-reading { display: none; }'), 'the empty pane is hidden on phones');
  assert.ok(phone.includes('#inbox-section .inbox-mail.has-reading-pane:not(.has-reading) { grid-template-columns: 200px minmax(0, 1fr); }'), 'and its column is not reserved on phones');
});

// A renamed Plaud item with no source time is dated by the hive's ingest
// time: the pane shows that date and labels it, never "no date".
test('the reading pane dates an ingest-dated item and labels the fallback', () => {
  const item = { source: 'plaud', id: 'r', title: 'Renamed note', recorded_at: '2026-11-10T08:58:00Z', date_source: 'ingest' };
  const { api } = folderHarness({ cache: { folders: FOLDERS.map(f => ({ ...f })), items: [item] } });
  assert.strictEqual(api.inboxItemDate(item), '2026-11-10T08:58:00Z');
  assert.strictEqual(api.inboxDateIsIngest(item), true);
  api.inboxOpenReading('plaud', 'r');
  const pane = api.inboxReadingPaneHtml();
  assert.match(pane, /Jan 1, 2026 09:00/, 'the resolved date renders');
  assert.match(pane, /class="inbox-date-ingest" title="The source gave no time for this item; this is when the hive ingested it"/, 'the ingest fallback is labelled');
  assert.ok(!/no date/i.test(pane), 'the pane never says no date');
  // A source-dated item carries no ingest label.
  const dated = { source: 'plaud', id: 'd', title: 'Dated', recorded_at: '2026-11-10T08:58:00Z' };
  const other = folderHarness({ cache: { folders: FOLDERS.map(f => ({ ...f })), items: [dated] } });
  other.api.inboxOpenReading('plaud', 'd');
  assert.ok(!/inbox-date-ingest/.test(other.api.inboxReadingPaneHtml()), 'a source date is not labelled as ingest');
});

// The generated page has no undated state at all: neither the server nor the
// client may render an item without a date.
test('no code path renders a no date placeholder', () => {
  assert.ok(!/no date/i.test(html), 'the page never says no date');
  assert.ok(!html.includes('inbox-no-date'), 'the old undated marker is gone');
});
