// The "PR in progress" chevron says whether somebody is on the item
// (tracker-work-mark.js, from the server's `work` field): a filled dot while
// somebody is, a struck hollow ring when nobody is, and the reason in the
// hover. Runs the shipped Simple row and the shipped Detailed strip.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const src = name => fs.readFileSync(path.join(__dirname, 'static-src/js', name + '.js'), 'utf8');
const esc = v => String(v == null ? '' : v).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
const NOW = Date.parse('2026-12-23T12:00:00Z');
const ago = hours => new Date(NOW - hours * 3600e3).toISOString();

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
  stageTrackerSoakLeft: () => '', stageTrackerIcon: () => '<svg></svg>', stageTrackerRowTrain: () => null, stageTrackerPreparationRowInfo: () => null,
  stageTrackerPRIssueSlot: () => ({ number: 0, text: '' }), stageTrackerPRRef: () => '', stageTrackerTitleHtml: () => '', stageTrackerBasePillHtml: () => '', stageTrackerIssueLeadIcon: () => '',
  stageTrackerHeadColsHtml: () => '', stageTrackerNotesButtonHtml: () => '', stageTrackerNotesPanelHtml: () => '', hamNotesCtx: () => null, stageTrackerRowPRKeys: () => '', stageTrackerRowToolsHtml: () => '',
});
// The one age formatter the line needs from tracker-row.js.
const shortAgo = /function stageTrackerShortAgo\([^]*?\n    \}/.exec(src('tracker-row'))[0];
vm.runInContext([shortAgo, src('tracker-row-simple'), src('tracker-row-strip'), src('tracker-work-mark'),
  'var stageTrackerSegments = item => [0, 10, 20, 30, 80].map(number => ({ number, short: number === 30 ? "Remediating" : "x", label: "PR in progress", state: number === item.lit ? "active" : "done" }));'].join('\n'), ctx);

const PR = { repo: 'acme/api', kind: 'pr', number: 7, title: 't', stage: 70, lit: 30, modifiers: [], simple: { stage: 'PR in progress', fact: 'fix owed' } };
const views = {
  Simple: item => ctx.stageTrackerSimpleRowHtml(item, [], { nowMs: NOW, items: [] }),
  Detailed: item => ctx.stageTrackerStripItems(item, [], null, NOW, {}),
};
const lit = html => /<li class="ham-seg active[^>]*>.*?<\/li>/s.exec(html)[0];
const cases = [
  ['a clanker at work', { active: true, kind: 'clanker', login: 'sam', since: ago(1), last_push_at: ago(27) }, [], 'Working on it now: sam (clanker), for 1h. Last push 27h ago.'],
  ['the hive at work', { active: true, kind: 'hive', login: 'scanner', since: ago(0) }, [], 'Working on it now: scanner (hive).'],
  ['a person who just pushed', { active: true, kind: 'person', login: 'ann', since: ago(1), last_push_at: ago(1) }, [], 'Working on it now: ann (person), for 1h. Last push 1h ago.'],
  ['nobody', { active: false, idle: 'nobody', last_push_at: ago(27) }, [], 'No one is working on this. Last push 27h ago.'],
  ['nobody, no push on record', { active: false, idle: 'nobody', last_progress_at: ago(5) }, [], 'No one is working on this. Last activity 5h ago.'],
  ['a draft nobody is on', { active: false, idle: 'nobody', last_push_at: ago(27) }, ['draft'], 'Draft. No one is working on this. Last push 27h ago.'],
  ['held without a push', { active: false, idle: 'no-push', kind: 'clanker', login: 'sam', since: ago(35), last_push_at: ago(40) }, [], 'Held by sam (clanker) for 35h with no push.'],
  ['held, gone quiet after a push', { active: false, idle: 'no-push', kind: 'clanker', login: 'sam', since: ago(35), last_push_at: ago(9) }, [], 'Held by sam (clanker) for 35h. Last push 9h ago.'],
];

for (const [view, render] of Object.entries(views)) {
  test(view + ': the lit PR in progress chevron names who is on it, or that nobody is', () => {
    for (const [name, work, modifiers, line] of cases) {
      const chevron = lit(render(Object.assign({}, PR, { work, modifiers })));
      const marks = chevron.match(/class="ham-work-mark [^"]*"/g) || [];
      assert.deepEqual(marks, ['class="ham-work-mark ' + (work.active ? 'ham-work-active' : 'ham-work-idle') + '"'], name);
      assert.ok(chevron.includes('aria-label="' + line + '"'), name + ': ' + chevron);
      assert.ok(chevron.startsWith('<li') && /^<li[^>]* title="([^"]*)"/.exec(chevron)[1].startsWith(line), name + ': the chevron hover leads with it');
      assert.ok(!/<(circle|path|svg)[^>]*(animate|spin)/.test(chevron), 'still');
    }
  });
  test(view + ': no mark on another chevron, or from a server without the field', () => {
    const work = { active: false, idle: 'nobody' };
    assert.ok(!render(Object.assign({}, PR, { work, lit: 80, simple: { stage: 'Merge queue' } })).includes('ham-work-mark'));
    assert.ok(!render(PR).includes('ham-work-mark'));
  });
}

test('a nested pull request keeps its own answer', () => {
  assert.match(src('tracker-row-layout'), /work: lp\.work \|\| null/);
});
