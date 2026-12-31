// Meetings: select several and delete them, and the question before every
// delete and removal (js/meetings-select.js, hivecommons/hive#28176). The
// shipped scripts run on testdata/mini_dom.js; the meetings are made up.
// Run: node --test src/pkg/dashboard/meetings_select.test.js
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const { createDocument } = require('./testdata/mini_dom.js');

const src = name => fs.readFileSync(path.join(__dirname, 'static-src/js', name + '.js'), 'utf8');
const fn = (code, name) => { const i = code.indexOf('function ' + name + '('); assert.ok(i >= 0, name); return code.slice(i, code.indexOf('\n    }\n', i) + 6); };
const escapeHtml = s => String(s).replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
const settle = async () => { for (let i = 0; i < 60; i++) await Promise.resolve(); };

const MEETINGS = () => [
  { id: 'm1', title: 'Example one', state: 'ended', ended_at: '2026-01-01T10:00:00Z' },
  { id: 'live', title: 'Example live', state: 'live', created_at: '2026-01-01T10:00:00Z' },
  { id: 'm2', title: 'Example two', state: 'failed', updated_at: '2026-01-01T10:00:00Z' },
  { id: 'm3', title: 'Example three', state: 'ended', ended_at: '2026-01-01T10:00:00Z' },
  { id: 'req', platform: 'discord', channel_id: '1', state: 'requested', requested_by: { id: '10000', name: 'Example person' } },
];

// fails: id -> [status, reason] the server answers a DELETE with.
async function page(opts = {}) {
  const { document } = createDocument('<div id="meetings-panel"></div>', 'http://hive.test/');
  const log = { asked: [], calls: [], toasts: [] };
  const server = { list: opts.list || MEETINGS(), fails: opts.fails || {}, trusted: [{ platform: 'discord', id: '20000', name: 'Trusted example' }] };
  const ok = body => ({ ok: true, status: 200, json: async () => body });
  const ctx = vm.createContext({
    document, console, escapeHtml, window: { _hiveRole: opts.role || 'owner', _hiveRoleSettled: true, _hiveRoleListeners: [] }, INBOX_SOURCE_ICONS: {},
    dashboardScheduleWork: () => Promise.resolve(), dashboardSetInterval() {}, dashboardRoleAtLeast: () => false, rowChevronHtml: () => '',
    showToast: (text, kind) => log.toasts.push([text, kind]),
    hiveConfirm: async cfg => { log.asked.push(cfg); return opts.answer !== false; },
    fetch: async (url, o) => {
      const method = (o && o.method) || 'GET';
      if (method !== 'GET') log.calls.push(method + ' ' + url);
      if (url === '/api/meetings') return ok({ meetings: server.list, trusted_requesters: server.trusted });
      if (url === '/api/meetings/clear-finished') {
        const gone = server.list.filter(m => /ended|failed/.test(m.state) && !server.fails[m.id]);
        server.list = server.list.filter(m => gone.indexOf(m) < 0);
        return ok({ deleted: gone.map(m => ({ id: m.id })), count: gone.length });
      }
      const id = method === 'DELETE' && /^\/api\/meetings\/([^/]+)$/.exec(url);
      if (id && server.fails[id[1]]) { const [status, error] = server.fails[id[1]]; return { ok: false, status, json: async () => ({ error }) }; }
      if (id) server.list = server.list.filter(m => m.id !== id[1]);
      return ok({});
    },
  });
  vm.runInContext([fn(src('tracker-actions'), 'stageTrackerSelectionNext'), src('meetings'), src('meetings-select')].join('\n'), ctx);
  vm.runInContext('renderMeetingsLive = function() {};', ctx);
  await ctx.fetchMeetings();
  const box = id => Array.from(document.querySelectorAll('[data-meeting-sel]')).find(b => b.getAttribute('data-meeting-sel') === id);
  return {
    ctx, log, server, document, box,
    click: (id, mods) => ctx.meetingsSelectClick(mods || {}, box(id)),
    picked: () => Array.from(document.querySelectorAll('[data-meeting-sel]')).filter(b => b.getAttribute('aria-checked') === 'true').map(b => b.getAttribute('data-meeting-sel')),
    count: () => document.querySelector('.ham-sel-count').textContent,
    all: () => document.querySelector('#meetings-selbar .ham-sel'),
  };
}

test('each meeting that may be deleted has a checkbox; one hive is in cannot be selected', async () => {
  const p = await page();
  assert.deepEqual(Array.from(p.document.querySelectorAll('[data-meeting-sel]')).map(b => b.getAttribute('data-meeting-sel')), ['m1', 'm2', 'm3', 'req']);
  const live = Array.from(p.document.querySelectorAll('.meetings-item')).find(n => n.getAttribute('data-meeting-item') === 'live');
  assert.equal(live.querySelector('.ham-sel').getAttribute('disabled') !== null, true);
  assert.equal(Array.from(live.querySelectorAll('button')).some(b => b.getAttribute('data-action') === 'meetingsDelete'), false, 'and has no Delete');
  p.ctx.meetingsSelectAll();
  assert.equal(p.picked().includes('live'), false, 'nor does select-all take it');
  const viewer = await page({ role: 'read-write' });
  assert.equal(viewer.document.querySelectorAll('.ham-sel').length, 0);
});

test('Delete is on the card itself, without opening it', async () => {
  const p = await page();
  const card = Array.from(p.document.querySelectorAll('.meetings-item')).find(n => n.getAttribute('data-meeting-item') === 'm1');
  assert.equal(card.querySelector('.meetings-details'), null);
  assert.ok(Array.from(card.querySelectorAll('button')).some(b => b.getAttribute('data-action') === 'meetingsDelete' && /Delete/.test(b.textContent)));
});

test('a click toggles, Shift+click takes the range, and the bar counts', async () => {
  const p = await page();
  assert.equal(p.count(), 'Select meetings to delete');
  p.click('m1');
  assert.deepEqual([p.picked(), p.count(), p.all().getAttribute('aria-checked')], [['m1'], '1 selected', 'mixed']);
  p.click('m3', { shiftKey: true });
  assert.deepEqual([p.picked(), p.count()], [['m1', 'm2', 'm3'], '3 selected'], 'the live meeting between them is not taken');
  p.click('m2');
  assert.deepEqual(p.picked(), ['m1', 'm3']);
  p.ctx.meetingsSelectAll();
  assert.deepEqual([p.count(), p.all().getAttribute('aria-checked')], ['4 selected', 'true']);
  p.ctx.meetingsSelectAll();
  assert.equal(p.picked().length, 0);
});

test('the selection survives a refresh, and drops what is gone', async () => {
  const p = await page();
  p.click('m1'); p.click('m2');
  p.server.list = p.server.list.filter(m => m.id !== 'm2');
  await p.ctx.fetchMeetings();
  assert.deepEqual([p.picked(), p.count()], [['m1'], '1 selected']);
});

test('Delete selected asks once, deletes each, and says so', async () => {
  const p = await page();
  p.click('m1'); p.click('m2'); p.click('req');
  await p.ctx.meetingsDeleteSelected();
  await settle();
  assert.equal(p.log.asked.length, 1);
  const [ask] = p.log.asked;
  assert.equal(ask.title, 'Delete 2 meetings and 1 join request?');
  assert.equal(ask.danger, true, 'a danger dialog starts on Cancel');
  assert.match(ask.message, /Example one, Example two/);
  assert.match(ask.message, /transcripts, notes, budget meters and Inbox items/);
  assert.match(ask.message, /Kept: Knowledge facts, drafts and follow-ups/);
  assert.match(ask.message, /join request is declined/);
  assert.deepEqual(p.log.calls, ['DELETE /api/meetings/m1', 'DELETE /api/meetings/m2', 'DELETE /api/meetings/req']);
  assert.deepEqual(p.log.toasts, [['Deleted 3 items', 'success']]);
  assert.equal(p.picked().length, 0);
});

test('what could not be deleted is named and stays selected', async () => {
  const p = await page({ fails: { m2: [409, 'leave the meeting first'], m3: [404, 'not found'] } });
  p.click('m1'); p.click('m2'); p.click('m3');
  await p.ctx.meetingsDeleteSelected();
  await settle();
  const [text, kind] = p.log.toasts.at(-1);
  assert.equal(kind, 'error');
  assert.match(text, /^Deleted 2 of 3 items\. Not deleted, still selected: Example two \(leave the meeting first\)$/, 'one already gone counts as deleted');
  assert.deepEqual(p.picked(), ['m2']);
  assert.equal(p.log.calls.length, 3, 'a failure does not stop the rest');
});

test('Cancel sends nothing, for every delete and removal', async () => {
  const p = await page({ answer: false });
  p.click('m1');
  await p.ctx.meetingsDeleteSelected();
  await p.ctx.meetingsDelete('m1');
  await p.ctx.meetingsClearFinished();
  await p.ctx.meetingsUntrust('discord', '20000');
  assert.deepEqual(p.log.calls, []);
  assert.deepEqual(p.picked(), ['m1'], 'and the selection stays');
  assert.deepEqual(p.log.asked.map(a => [a.title, a.danger]), [['Delete this meeting?', true], ['Delete this meeting?', true], ['Delete 3 meetings?', true], ['Remove from always approved?', true]]);
  assert.match(p.log.asked[3].message, /Trusted example \(Discord id 20000\)[^]*next request waits for you/);
});

test('each question answered yes does its one thing', async () => {
  const p = await page({ fails: { m2: [500, 'x'] } });
  await p.ctx.meetingsUntrust('discord', '20000');
  await p.ctx.meetingsDelete('m1');
  await p.ctx.meetingsClearFinished();
  await settle();
  assert.deepEqual(p.log.calls, ['DELETE /api/meetings/trusted/discord/20000', 'DELETE /api/meetings/m1', 'POST /api/meetings/clear-finished']);
  assert.match(p.log.toasts.at(-1)[0], /^Deleted 1 meeting\. Not deleted: Example two$/);
});

test('the shared dialog starts a danger question on Cancel and closes on Escape', () => {
  const wire = fn(src('tooltips-dialogs'), 'hiveWireDialog');
  assert.match(wire, /danger \? cancelButton : okButton/);
  assert.match(wire, /e\.key === 'Escape'[^]*?close\(cancelValue\)/);
});

test('the Meetings stylesheet is its own served file, added once when the list is drawn (#29078)', async () => {
  const p = await page();
  const sheets = () => Array.from(p.document.head.querySelectorAll('link')).map(l => l.href);
  assert.deepEqual(sheets(), ['/meetings.css']);
  p.ctx.renderMeetings();
  assert.deepEqual(sheets(), ['/meetings.css'], 'a re-render does not add it again');
  assert.ok(fs.existsSync(path.join(__dirname, 'static', 'meetings.css')), 'served from the embedded static tree');
  assert.doesNotMatch(fs.readFileSync(path.join(__dirname, 'static-src', 'manifest.txt'), 'utf8'), /^css\/meetings\.css$/m, 'not inlined into the shell');
});
