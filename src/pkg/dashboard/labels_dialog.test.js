// The Activity monitor's "All labels" dialog (hivecommons/hive#27917): labels
// grouped by prefix, the Stages/Labels section heading words, and the shared
// dialog body that must not stretch its rows. The rendered heights are
// measured in a browser by
// src/scripts/fixtures/dashboard-labels-dialog.mjs (dashboard-mobile-shots).
// Run: node --test src/pkg/dashboard/labels_dialog.test.js
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const read = file => fs.readFileSync(path.join(__dirname, 'static-src', file), 'utf8');
// The dialog's list reuses the board's chip generator
// (stageTrackerLabelChipHtml, tracker-filter-state.js), so both files load
// together the way the page concatenates them.
const js = read('js/tracker-filter-state.js') + read('js/tracker-label-dialog.js');
const esc = s => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/"/g, '&quot;');
const h = new Function('esc', js + '; return { stageTrackerLabelPrefix, stageTrackerLabelGroups, stageTrackerLabelDialogListHtml };')(esc);
const chips = (...labels) => labels.map(label => ({ label, count: 1, on: false }));
const shape = groups => groups.map(g => [g.name, g.rows.map(c => c.label)]);

test('a prefix is what comes before the first / or :', () => {
  assert.deepStrictEqual(['kind/bug', 'hive: triaged', 'do/not/merge', 'bug', '/odd', ''].map(h.stageTrackerLabelPrefix),
    ['kind', 'hive', 'do', '', '', '']);
});

test('prefixes with several labels are groups, everything else is Other, last', () => {
  const all = chips('author/hive', 'bug', 'hive/open', 'hive:stale', 'kind/bug', 'kind/feature', 'v6');
  assert.deepStrictEqual(shape(h.stageTrackerLabelGroups(all, all)),
    [['hive', ['hive/open', 'hive:stale']], ['kind', ['kind/bug', 'kind/feature']], ['Other', ['author/hive', 'bug', 'v6']]]);
});

test('typing in the filter box does not move a label to another group', () => {
  const all = chips('bug', 'kind/bug', 'kind/feature');
  assert.deepStrictEqual(shape(h.stageTrackerLabelGroups(chips('kind/feature'), all)), [['kind', ['kind/feature']]]);
});

test('a chip keeps its filter action and its full, escaped name in the title', () => {
  const all = chips('a"<b');
  const out = h.stageTrackerLabelDialogListHtml({ rows: all, all, query: '' });
  assert.ok(out.includes('data-action="hamFilter" data-arg0="label" data-arg1="a&quot;&lt;b"'));
  assert.ok(out.includes('title="Filter by label a&quot;&lt;b"'));
  // The dialog chip is the board's generator with the shortening span: no
  // experience tier, so every tier sees the same labels the row shows.
  assert.ok(out.includes('<span class="ham-label-dialog-name">a&quot;&lt;b</span>'));
  assert.ok(!out.includes('data-ux-tier'));
  assert.ok(h.stageTrackerLabelDialogListHtml({ rows: [], all, query: 'zz' }).includes('No label matches “zz”'));
});

test('the dialog names its two sections Stages and Labels', () => {
  assert.ok(js.includes('id="activity-monitor-labels-stages-title">Stages</h3>'));
  assert.ok(js.includes('id="activity-monitor-labels-list-title">Labels</h3>'));
});

test('the dialogs on the shared settings body are content-sized and do not stretch their rows', () => {
  const css = read('css/overview.css');
  assert.match(css, /\.overview-settings-body \{[^}]*align-content: start;/);
  assert.match(css, /\.config-modal\.overview-settings-modal \{ height: auto; \}/);
});
