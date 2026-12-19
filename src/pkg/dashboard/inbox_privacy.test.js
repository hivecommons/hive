// Inbox privacy selector: one checkbox per person who can access the hive,
// inside a labelled fieldset, with the current access list checked. Functions
// are extracted from the generated page and run in a sandbox.
// Run: node --test src/pkg/dashboard/*.test.js
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');
const fnSrc = name => {
  let start = html.indexOf('function ' + name + '(');
  assert.ok(start >= 0, name + ' not found');
  let depth = 0;
  for (let i = html.indexOf('{', start); i < html.length; i++) {
    if (html[i] === '{') depth++;
    else if (html[i] === '}' && --depth === 0) return html.slice(start, i + 1);
  }
  throw new Error('unbalanced ' + name);
};
const escapeHtml = s => String(s == null ? '' : s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;').replace(/'/g, '&#39;');

const harness = (people, selected) => {
  const src = [
    'let _inboxCache = { access_people: ' + JSON.stringify(people) + ' };',
    fnSrc('inboxPrivacyPeople'),
    fnSrc('inboxPersonLabel'),
    fnSrc('inboxPrivacyPeopleHtml'),
    'return inboxPrivacyPeopleHtml(' + JSON.stringify(selected) + ", 'inbox-privacy-person');",
  ].join('\n');
  // eslint-disable-next-line no-new-func
  return new Function('escapeHtml', src)(escapeHtml);
};

test('one checkbox per person with hive access', () => {
  const out = harness([
    { identity: 'ana', name: 'Ana', role: 'owner' },
    { identity: 'bole', name: 'Bole', role: 'read-write' },
  ], []);
  assert.equal((out.match(/type="checkbox"/g) || []).length, 2, out);
  assert.match(out, /<fieldset[^>]*class="inbox-privacy-people"/);
  assert.match(out, /<legend[^>]*>People who can see this when private<\/legend>/);
  assert.match(out, /value="ana"/);
  assert.match(out, /value="bole"/);
  assert.match(out, /Ana/);
});

test('the current selection is checked', () => {
  const out = harness([
    { identity: 'ana', name: 'Ana', role: 'owner' },
    { identity: 'bole', name: 'Bole', role: 'read-write' },
  ], ['bole']);
  const bole = out.slice(out.indexOf('value="bole"'));
  assert.match(bole.slice(0, bole.indexOf('>')), /checked/, 'bole is selected but not checked');
  const ana = out.slice(out.indexOf('value="ana"'));
  assert.doesNotMatch(ana.slice(0, ana.indexOf('>')), /checked/, 'ana is not selected but is checked');
});

test('an empty access list renders the explicit nobody message', () => {
  const out = harness([], []);
  assert.match(out, /no owner or read-write people/i);
  assert.doesNotMatch(out, /type="checkbox"/);
});

test('the privacy lock is owner-only, matching the server gate', () => {
  const src = [fnSrc('inboxPrivacyCanEdit'), 'return inboxPrivacyCanEdit();'].join('\n');
  // eslint-disable-next-line no-new-func
  const canEdit = (canFile, owner) => new Function('inboxFoldersCanFile', 'viewerIsOwner', src)(canFile, owner);
  assert.equal(canEdit(() => true, () => true), true, 'owner should see the lock');
  assert.equal(canEdit(() => true, () => false), false, 'read-writer must not see a lock that 403s');
  assert.equal(canEdit(() => false, () => true), false, 'a viewer who cannot file must not see the lock');
});

test('mail actions only offer mailboxes the viewer can open', () => {
  const src = [
    "const INBOX_MAIL_VIEW_ARCHIVE = 'archive', INBOX_MAIL_VIEW_TRASH = 'trash';",
    'const _inboxCache = { system_folders };',
    fnSrc('inboxMailCanMoveTo'),
    fnSrc('inboxMailRowButtonsHtml'),
    fnSrc('inboxMailBulkGroups'),
    "return [inboxMailRowButtonsHtml({ source: 'plaud', id: 'one' }), inboxMailBulkGroups()[0].items];",
  ].join('\n');
  const render = new Function('system_folders', 'escapeHtml', 'inboxMailCanWrite', 'inboxMailViewSel', src);
  const [row, bulk] = render([{ kind: 'archive' }], escapeHtml, () => true, () => '');
  assert.match(row, /data-action="inboxMailFlag"/);
  assert.match(row, /data-action="inboxMailArchive"/);
  assert.doesNotMatch(row, /data-action="inboxMailTrash"/);
  assert.ok(bulk.some(action => action.id === 'mail-archive'));
  assert.ok(!bulk.some(action => action.id === 'mail-trash'));
});

test('a hostile folder name renders inert text in the dialog title', () => {
  const src = [fnSrc('inboxFolderPrivacyTitle'), "return inboxFolderPrivacyTitle('<img src=x onerror=alert(1)>');"].join('\n');
  // eslint-disable-next-line no-new-func
  const title = new Function('escapeHtml', src)(escapeHtml);
  assert.doesNotMatch(title, /<img/i, title);
  assert.match(title, /&lt;img src=x onerror=alert\(1\)&gt;/, title);
});

const hiddenHarness = entries => {
  const src = [fnSrc('inboxHiddenFromYouHtml'), 'return inboxHiddenFromYouHtml(' + JSON.stringify(entries) + ');'].join('\n');
  // eslint-disable-next-line no-new-func
  return new Function('escapeHtml', src)(escapeHtml);
};

test('hidden-from-you list: empty state', () => {
  assert.match(hiddenHarness([]), /Nothing is hidden from you/);
});

test('hidden-from-you list: one Change privacy button per entry, wired to the existing dialogs', () => {
  const out = hiddenHarness([
    { kind: 'item', source: 'plaud', item_id: 'rec-1', name: 'Standup' },
    { kind: 'folder', folder_id: 'fld-1', name: 'Specs' },
  ]);
  assert.equal((out.match(/Change privacy/g) || []).length, 2, out);
  assert.match(out, /data-action="inboxItemPrivacyOpen" data-ux-tier="beginner" data-arg0="plaud" data-arg1="rec-1"/);
  assert.match(out, /data-action="inboxFolderPrivacyOpen" data-ux-tier="beginner" data-arg0="fld-1" data-arg1="Specs"/);
});

test('hidden-from-you list: names are escaped', () => {
  assert.doesNotMatch(hiddenHarness([{ kind: 'item', source: 's', item_id: 'i', name: '<b>x</b>' }]), /<b>x<\/b>/);
});

test('a hidden private entry opens as private with its current people checked', () => {
  const entries = [
    { kind: 'item', source: 'plaud', item_id: 'rec-1', name: 'Standup', access: ['bole'] },
    { kind: 'folder', folder_id: 'archive', name: 'archive', access: ['bole'] },
    { kind: 'folder', folder_id: 'fld-1', name: 'Specs', access: ['bole'] },
  ];
  const src = [
    "let _inboxPrivacyPending = null, _inboxCache = { items: [], folders: [], system_folders: [], access_people: [{ identity: 'ana', role: 'owner' }, { identity: 'bole', role: 'read-write' }] };",
    'let _inboxHiddenEntries = ' + JSON.stringify(entries) + ';',
    'const shown = [], inboxPrivacyCanEdit = () => true, inboxFind = () => undefined;',
    'const kbShowModal = (title, body) => shown.push(body), document = { getElementById: () => null };',
    ...['inboxPrivacyPeople', 'inboxPersonLabel', 'inboxPrivacyPeopleHtml', 'inboxPrivacyDialogHtml', 'inboxFolderPrivacyTitle',
      'inboxHiddenEntryState', 'inboxFolderPrivacyOpen', 'inboxItemPrivacyOpen'].map(fnSrc),
    "inboxItemPrivacyOpen('plaud', 'rec-1'); inboxFolderPrivacyOpen('archive', 'archive'); inboxFolderPrivacyOpen('fld-1', 'Specs');",
    'return shown;',
  ].join('\n');
  // eslint-disable-next-line no-new-func
  const shown = new Function('escapeHtml', src)(escapeHtml);
  assert.equal(shown.length, 3);
  for (const body of shown) {
    assert.match(body, /id="inbox-privacy-private" checked/);
    assert.match(body, /value="bole" checked/);
    assert.doesNotMatch(body, /value="ana" checked/);
  }
});
