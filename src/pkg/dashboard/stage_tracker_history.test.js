// The row history button (hivecommons/hive#27659): once anybody has acted on
// an item from the dashboard, the row's time cell carries a small
// clock-and-arrow beside the elapsed time; hovering, focusing or tapping it
// lists what people did — oldest first, who, when, in plain words — read from
// the operator action ledger (GET /api/repos/{owner}/{repo}/items/{number}).
// The functions are lifted straight out of index.html so this runs against
// the shipped source.
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');

function pick(re, what) {
  const m = html.match(re);
  assert.ok(m, what + ' not found in index.html');
  return m[0];
}

const src = [
  'function esc(s) { return String(s).replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;"); }',
  'function agentNowClockTime(ms) { return new Date(ms).toISOString().slice(11, 16); }',
  pick(/const STAGE_TRACKER_HISTORY_ICON = [^\n]*\n/, 'STAGE_TRACKER_HISTORY_ICON'),
  pick(/const STAGE_TRACKER_HISTORY_MAX = [^\n]*\n/, 'STAGE_TRACKER_HISTORY_MAX'),
  pick(/const STAGE_TRACKER_HISTORY_NOTE_MAX = [^\n]*\n/, 'STAGE_TRACKER_HISTORY_NOTE_MAX'),
  pick(/const STAGE_TRACKER_HISTORY_LOADING = [^\n]*\n/, 'STAGE_TRACKER_HISTORY_LOADING'),
  pick(/const STAGE_TRACKER_HISTORY_ERROR = [^\n]*\n/, 'STAGE_TRACKER_HISTORY_ERROR'),
  pick(/const STAGE_TRACKER_HISTORY_WORDS = \{[\s\S]*?\n    \};\n/, 'STAGE_TRACKER_HISTORY_WORDS'),
  pick(/function stageTrackerHistoryWords\(rec\) \{[\s\S]*?\n    \}\n/, 'stageTrackerHistoryWords'),
  pick(/function stageTrackerHistoryBtnHtml\(item\) \{[\s\S]*?\n    \}\n/, 'stageTrackerHistoryBtnHtml'),
  pick(/function stageTrackerHistoryListHtml\(entry, nowMs\) \{[\s\S]*?\n    \}\n/, 'stageTrackerHistoryListHtml'),
  pick(/function stageTrackerActedSource\(item\) \{[\s\S]*?\n    \}\n/, 'stageTrackerActedSource'),
  pick(/function stageTrackerActedAgo\(ms\) \{[\s\S]*?\n    \}\n/, 'stageTrackerActedAgo'),
  pick(/function stageTrackerItemKey\(it\) \{[^\n]*\n/, 'stageTrackerItemKey'),
  pick(/const STAGE_TRACKER_SIMPLE_WHY_MAX = [^\n]*\n/, 'STAGE_TRACKER_SIMPLE_WHY_MAX'),
  pick(/function stageTrackerSimpleClip\(text, max\) \{[\s\S]*?\n    \}\n/, 'stageTrackerSimpleClip'),
  pick(/function stageTrackerSinceHtml\(item, nowMs\) \{[\s\S]*?\n    \}\n/, 'stageTrackerSinceHtml'),
  pick(/function stageTrackerOpenSince\(item\) \{[\s\S]*?\n    \}\n/, 'stageTrackerOpenSince'),
  pick(/function stageTrackerShortAgo\(ms\) \{[\s\S]*?\n    \}\n/, 'stageTrackerShortAgo'),
].join('\n');
const api = new Function(src + '; return { words: stageTrackerHistoryWords, btn: stageTrackerHistoryBtnHtml, list: stageTrackerHistoryListHtml, since: stageTrackerSinceHtml };')();

const NOW = Date.parse('2026-12-28T16:00:00Z');
function act(over) {
  return Object.assign({ action: 'approve', actor: 'clubanderson', at: new Date(NOW - 5 * 60000).toISOString(), outcome: 'applied' }, over || {});
}
function row(over) {
  return Object.assign({ repo: 'hivecommons/hive', number: 42, kind: 'pr', stage: 85, modifiers: [], stage_since: new Date(NOW - 2 * 3600000).toISOString(), last_operator_action: act(), operator_action_count: 1 }, over || {});
}

test('no recorded action: no history button, the time cell keeps its shape', () => {
  const bare = { repo: 'r', number: 1, kind: 'pr', stage: 85, modifiers: [], stage_since: new Date(NOW - 3600000).toISOString() };
  assert.strictEqual(api.btn(bare), '');
  const cell = api.since(bare, NOW);
  assert.match(cell, /^<span class="ham-since" data-ham-age="1h">1h<\/span>$/);
  assert.ok(!cell.includes('ham-history-btn'), 'no button without a recorded action');
});

test('a recorded action: the button sits beside the elapsed time, before it', () => {
  const cell = api.since(row({ operator_action_count: 3 }), NOW);
  // The age rides data-ham-age for the phone row and the pill; the button
  // is inside the cell, ahead of the time, in the reserved gutter.
  assert.match(cell, /^<span class="ham-since" data-ham-age="2h"><button type="button" class="ham-history-btn config-info"/);
  assert.match(cell, /<\/button>2h<\/span>$/, 'the elapsed time still ends the cell, after the button');
  assert.match(cell, /aria-label="History: 3 actions"/);
  assert.match(cell, /data-ham-history="hivecommons\/hive\/pr#42"/);
  assert.match(cell, /data-ham-history-repo="hivecommons\/hive"/);
  assert.match(cell, /data-ham-history-number="42"/);
  assert.match(cell, /data-ham-history-count="3"/);
  assert.match(cell, /aria-describedby="ham-history-tip-hivecommons-hive-pr-42"/);
  assert.match(cell, /<span id="ham-history-tip-hivecommons-hive-pr-42" class="config-tooltip ham-history-tip" role="tooltip">Loading the action history…<\/span>/);
  // The clock-and-arrow glyph, the same path the acted badge wears.
  assert.match(cell, /<svg class="ham-ico ham-history-ico"[^>]*aria-hidden="true"><path d="M2 8a6 6 0 1 0 6-6/);
  // One action reads in the singular.
  assert.match(api.since(row(), NOW), /aria-label="History: 1 action"/);
});

test('an issue with one covering PR reads the PR\'s ledger', () => {
  const issue = { repo: 'hivecommons/hive', number: 7, kind: 'issue', stage: 40, modifiers: [], linked_prs: [{ number: 42, last_operator_action: act(), operator_action_count: 2 }] };
  const cell = api.since(issue, NOW);
  assert.match(cell, /data-ham-history="hivecommons\/hive\/pr#42"/, 'the button names the PR whose ledger it reads');
  assert.match(cell, /data-ham-history-number="42"/);
  assert.match(cell, /aria-label="History: 2 actions"/);
});

test('plain words: past tense, the typed text cut, the superseding PR named', () => {
  assert.strictEqual(api.words({ action: 'approve' }), 'Approved');
  assert.strictEqual(api.words({ action: 'give-direction', note: 'keep the tests hermetic' }), 'Gave direction: keep the tests hermetic');
  assert.strictEqual(api.words({ action: 'let-hive-decide', detail: 'adopt-supersede' }), 'Let hive decide: adopt-supersede');
  assert.strictEqual(api.words({ action: 'close-superseded', target: '15574' }), 'Closed as superseded by #15574');
  assert.strictEqual(api.words({ action: 'hold' }), 'Put on hold');
  assert.strictEqual(api.words({ action: 'release' }), 'Released the hold');
  assert.strictEqual(api.words({ action: 'adopt' }), 'Adopted');
  assert.strictEqual(api.words({ action: 'unknown-thing' }), 'unknown thing', 'an unknown action is de-slugged, never a code');
  const cut = api.words({ action: 'give-direction', note: 'please rework the fetch path so the cache is keyed by the item and not by the row, and keep the note short' });
  assert.ok(cut.length <= 'Gave direction: '.length + 90 + 1, 'the typed text is cut');
  assert.ok(cut.endsWith('…'), 'a cut ends in an ellipsis');
});

test('the list: oldest first, the 10 newest shown, the earlier ones counted', () => {
  const recs = [];
  for (let i = 0; i < 12; i++) recs.push({ action: i === 0 ? 'give-direction' : 'approve', actor: 'person-' + i, at: new Date(NOW - (12 - i) * 3600000).toISOString() });
  const h = api.list({ list: recs }, NOW);
  const items = h.match(/<li class="ham-history-item">[\s\S]*?<\/li>/g);
  assert.strictEqual(items.length, 10, 'the 10 newest actions are shown');
  assert.match(items[0], /@person-2/, 'oldest first: the list opens with the oldest of the shown');
  assert.match(items[9], /@person-11/, 'newest last');
  assert.match(h, /<p class="ham-history-earlier">…and 2 earlier actions<\/p>$/);
  // Each line: the time as a <time datetime>, how long ago, who, what.
  assert.match(items[0], /<time datetime="2026-12-28T06:00:00.000Z">06:00<\/time> <span class="ham-history-ago">\(10 h ago\)<\/span> <span class="ham-history-who">@person-2<\/span> <span class="ham-history-what">Approved<\/span>/);
  assert.ok(!h.includes('<a '), 'logins are plain text, never links');
  // Order preserved for the middle too.
  assert.match(items[5], /@person-7/);
});

test('pending and failed entries say so in one line', () => {
  assert.match(api.list(null, NOW), /^<p class="ham-history-line">Loading the action history…<\/p>$/);
  assert.match(api.list({ pending: true, list: null, error: '' }, NOW), /^<p class="ham-history-line">Loading the action history…<\/p>$/);
  assert.match(api.list({ pending: false, list: null, error: 'Could not read the history — hover again to retry.' }, NOW), /^<p class="ham-history-line ham-history-error">Could not read the history/);
  assert.match(api.list({ list: [] }, NOW), /No actions recorded\./);
});

test('the Simple row\'s show-details control is a chevron, not the clock-and-arrow', () => {
  const stripSrc = [
    'function esc(s) { return String(s).replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;"); }',
    'function stageTrackerIcon(key, cls) { return "<svg data-icon=\\"" + key + "\\"></svg>"; }',
    'function stageTrackerHoverAttr(t) { return "tip"; }',
    'function stageTrackerChevronHover(words) { return words; }',
    pick(/const STAGE_TRACKER_SIMPLE_COLUMNS = \[[\s\S]*?\n    \];\n/, 'STAGE_TRACKER_SIMPLE_COLUMNS'),
    pick(/const STAGE_TRACKER_SIMPLE_MERGE = [^\n]*\n/, 'STAGE_TRACKER_SIMPLE_MERGE'),
    pick(/function stageTrackerSimpleStripHtml\(state, words, key, open, work\) \{[\s\S]*?\n    \}\n/, 'stageTrackerSimpleStripHtml'),
  ].join('\n');
  const strip = new Function(stripSrc + '; return stageTrackerSimpleStripHtml;')();
  const out = strip({ stage: 'Open' }, 'Open', 'k', false, { lines: [] });
  assert.match(out, /class="ham-simple-more"[^>]*><svg data-icon="more"><\/svg>/, 'the details control wears the chevron');
  assert.ok(!out.includes('data-icon="history"'), 'the clock-and-arrow is not on the details control');
  assert.match(out, /aria-label="Show details"/);
});

test('the age cells of both views and the phone row carry the button beside the time', () => {
  const simple = fs.readFileSync(path.join(__dirname, 'static-src/js/tracker-row-simple.js'), 'utf8');
  assert.match(simple, /<span class="ham-simple-age" title="\$\{esc\(age\.tip\)\}">\$\{typeof stageTrackerHistoryBtnHtml === 'function' \? stageTrackerHistoryBtnHtml\(item\) : ''\}\$\{esc\(age\.ms/, 'the Simple age cell draws the button ahead of the time');
  const phone = fs.readFileSync(path.join(__dirname, 'static-src/js/tracker-row-phone.js'), 'utf8');
  assert.match(phone, /<span class="ham-phone-age">\$\{historyBtn\}\$\{esc\(ageText\)\}<\/span>/, 'the phone row draws the button ahead of its age');
  assert.match(phone, /data-ham-age="([^"]*)"/, 'the phone row reads the age from data-ham-age');
  const css = fs.readFileSync(path.join(__dirname, 'static-src/css/tracker.css'), 'utf8');
  assert.match(css, /\.ham-since, \.ham-simple-age \{[^}]*padding-right: 14px;[^}]*\}/, 'the time cell reserves the button gutter on every row');
  assert.match(css, /\.config-info\.ham-history-btn \{[^}]*position: absolute;[^}]*\}/, 'the button is out of the flow, in the gutter');
});
