// The history icon beside a row's age (tracker-row-history.js): what people
// did to the item from the dashboard, oldest first, each with when and who.
// A row nobody acted on has no icon, and its age cell is unchanged. Runs the
// shipped module, and the shipped Simple row around it.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const src = name => fs.readFileSync(path.join(__dirname, 'static-src/js', name + '.js'), 'utf8');
const esc = v => String(v == null ? '' : v).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
const NOW = Date.parse('2026-12-28T12:00:00Z');
const ago = minutes => new Date(NOW - minutes * 60e3).toISOString();

const ctx = vm.createContext({
  esc, console, Date,
  localStorage: { getItem: () => 'simple', setItem() {} },
  document: { querySelectorAll: () => [], getElementById: () => null },
  _stageTracker: null, _stageTrackerFilter: {}, _stageTrackerPreparationInline: [],
  STAGE_TRACKER_TERMINAL: 110, STAGE_TRACKER_PR_COLUMN: 30, STAGE_TRACKER_NEEDS_HUMAN_WORD: 'Needs human', STAGE_TRACKER_DRAFT_TIP: 'draft', STAGE_TRACKER_PRE_MERGE_SOAK: 95, STAGE_TRACKER_READY_FOR_HUMAN_MERGE: 90,
  STAGE_TRACKER_ADOPT_LABEL: '',
  stageTrackerActorKind: () => '',
  stageTrackerActorTip: () => '',
  stageTrackerMotion: () => '',
  STAGE_TRACKER_MOTION_STATIC: '', STAGE_TRACKER_MOTION_ACTIVE: 'active',
  stageTrackerItemKey: it => it.repo + '/' + it.kind + '#' + it.number, stageTrackerRefOf: it => '#' + it.number,
  stageTrackerSoakLeft: () => '', stageTrackerIcon: () => '<svg class="stub-icon"></svg>', stageTrackerRowTrain: () => null, stageTrackerPreparationRowInfo: () => null,
  stageTrackerPRIssueSlot: () => ({ number: 0, text: '' }), stageTrackerPRRef: () => '', stageTrackerTitleHtml: () => '', stageTrackerBasePillHtml: () => '', stageTrackerIssueLeadIcon: () => '',
  stageTrackerHeadColsHtml: () => '', stageTrackerNotesButtonHtml: () => '', stageTrackerNotesPanelHtml: () => '', hamNotesCtx: () => null, stageTrackerRowPRKeys: () => '', stageTrackerRowToolsHtml: () => '',
  stageTrackerSinceHtml: () => '<span class="ham-since ham-stalled">4h</span>',
  agentNowClockTime: ms => 'CLOCK ' + new Date(ms).toISOString().slice(11, 16),
});
const shortAgo = /function stageTrackerShortAgo\([^]*?\n    \}/.exec(src('tracker-row'))[0];
vm.runInContext([shortAgo, src('tracker-row-simple'), src('tracker-row-strip'), src('tracker-work-mark'), src('tracker-row-history')].join('\n'), ctx);
vm.runInContext("function formatDashboardDate(value, options) { return new Intl.DateTimeFormat('en-US', Object.assign({ timeZone: 'UTC' }, options)).format(new Date(value)); }", ctx);
const constant = name => vm.runInContext(name, ctx);

const HISTORY = [
  { at: ago(180), by: 'ada', action: 'Put on hold' },
  { at: ago(90), by: '@grace', action: 'Gave direction', note: 'keep the old flag' },
  { at: ago(5), by: 'ada', action: 'Approved', on: 12 },
];
const row = extra => Object.assign({ repo: 'acme/api', kind: 'pr', number: 7, title: 't', stage: 70, modifiers: [], created_at: ago(240), stage_since: ago(240), simple: { stage: 'Review', fact: '' } }, extra);
const simple = item => ctx.stageTrackerSimpleRowHtml(item, [], { nowMs: NOW, items: [] });
const ageCell = html => /<span class="ham-simple-age"[^>]*>([^]*?)<\/span><\/div>/.exec(html)[1];
const lines = html => html.match(/<span class="ham-row-history-line"[^]*?<\/span><\/span>/g) || [];

test('a row nobody acted on has no history icon', () => {
  assert.equal(ctx.stageTrackerRowHistoryHtml(row(), NOW), '');
  assert.equal(ctx.stageTrackerRowHistoryHtml(row({ action_history: [] }), NOW), '');
  assert.equal(ctx.stageTrackerRowHistoryHtml(row({ action_history: null, action_history_earlier: 0 }), NOW), '');
  const html = simple(row());
  assert.doesNotMatch(html, /ham-row-history/);
  assert.equal(ageCell(html), '4h', 'the age cell holds the time and nothing else');
});

test('a row somebody acted on has the icon before its age, as a labelled button', () => {
  const html = simple(row({ action_history: HISTORY }));
  const cell = ageCell(html);
  assert.match(cell, /^<button type="button" class="ham-row-history config-tip-host"/, 'the icon is the first thing in the age cell');
  assert.match(cell, /<\/button>4h$/, 'the time follows the icon');
  assert.match(cell, /aria-label="History: 3 actions"/);
  assert.equal((html.match(/class="ham-row-history /g) || []).length, 1, 'one icon a row');
  assert.match(ctx.stageTrackerRowHistoryHtml(row({ action_history: HISTORY.slice(0, 1) }), NOW), /aria-label="History: 1 action"/);
});

test('the list is oldest first, whatever order it arrived in', () => {
  const shuffled = [HISTORY[2], HISTORY[0], HISTORY[1]];
  const got = lines(ctx.stageTrackerRowHistoryHtml(row({ action_history: shuffled }), NOW));
  assert.equal(got.length, 3);
  assert.match(got[0], /Put on hold/);
  assert.match(got[1], /Gave direction: keep the old flag/);
  assert.match(got[2], /Approved on #12/);
  assert.deepEqual(Array.from(ctx.stageTrackerRowHistory(row({ action_history: shuffled })).entries, e => e.action), ['Put on hold', 'Gave direction', 'Approved']);
});

test('each line gives the time twice, absolute and relative, and the login as plain text', () => {
  const got = lines(ctx.stageTrackerRowHistoryHtml(row({ action_history: HISTORY }), NOW));
  assert.match(got[0], new RegExp('<time class="ham-row-history-at" datetime="' + ago(180).replace(/\./g, '\\.') + '">CLOCK 09:00</time>'));
  assert.match(got[0], /\(3 h ago\)/);
  assert.match(got[1], /\(1 h ago\)/);
  assert.match(got[2], /\(5 min ago\)/);
  assert.match(got[1], /<span class="ham-row-history-by">grace<\/span>/);
  assert.ok(got.every(line => line.indexOf('@') < 0), 'no line carries a mention');
});

test('older actions past the cap are counted, not listed', () => {
  const max = constant('STAGE_TRACKER_ROW_HISTORY_MAX');
  const many = Array.from({ length: max + 2 }, (_, i) => ({ at: ago(1000 - i), by: 'ada', action: 'Step ' + i }));
  const h = ctx.stageTrackerRowHistory(row({ action_history: many, action_history_earlier: 3 }));
  assert.equal(h.entries.length, max);
  assert.equal(h.earlier, 5, 'the server\'s count plus the ones cut here');
  assert.equal(h.total, max + 5);
  assert.equal(h.entries[0].action, 'Step 2', 'the newest are kept');
  const html = ctx.stageTrackerRowHistoryHtml(row({ action_history: many, action_history_earlier: 3 }), NOW);
  assert.match(html, /5 earlier actions not listed/);
  assert.match(html, new RegExp('aria-label="History: ' + (max + 5) + ' actions"'));
  assert.ok(html.indexOf('earlier actions not listed') < html.indexOf('Step 2'), 'the count stands where the earlier lines would');
});

test('typed text is cut to the cap and escaped', () => {
  const noteMax = constant('STAGE_TRACKER_ROW_HISTORY_NOTE_MAX');
  const html = ctx.stageTrackerRowHistoryHtml(row({ action_history: [{ at: ago(1), by: 'ada', action: 'Gave direction', note: '<b>x</b> ' + 'word '.repeat(60) }] }), NOW);
  assert.doesNotMatch(html, /<b>/);
  const what = /<span class="ham-row-history-what">([^<]*)<\/span>/.exec(html)[1].replace(/&lt;/g, '<').replace(/&gt;/g, '>');
  const note = what.replace(/^Gave direction: /, '');
  assert.ok(Array.from(note).length <= noteMax, 'the note is at most ' + noteMax + ' characters');
  assert.match(note, /…$/);
});

test('the Detailed since cell gets the icon inside it, and stays as it was without history', () => {
  assert.equal(ctx.stageTrackerSinceCellHtml(row(), NOW), '<span class="ham-since ham-stalled">4h</span>');
  const html = ctx.stageTrackerSinceCellHtml(row({ action_history: [{ at: ago(1), by: 'ada', action: 'Paid $1 and $& more' }] }), NOW);
  assert.match(html, /^<span class="ham-since ham-stalled"><button type="button" class="ham-row-history /);
  assert.match(html, /<\/button>4h<\/span>$/);
  assert.match(html, /Paid \$1 and \$&amp; more/);
});

test('the details control no longer wears the history mark', () => {
  const html = simple(row({ action_history: HISTORY }));
  const more = /<button type="button" class="ham-simple-more"[^>]*>([^]*?)<\/button>/.exec(html)[1];
  assert.match(more, /ham-details-ico/);
  assert.doesNotMatch(more, /ham-history-ico/);
  assert.equal((html.match(/ham-history-ico/g) || []).length, 1, 'the clock-and-arrow appears once, beside the age');
});
