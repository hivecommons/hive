// The "PR in progress" and "Review" chevrons say whether somebody is on the item
// (tracker-work-mark.js, from the server's `work` field and its `review`). In
// the Simple row the face and the hover say it, and the chevron looks the same
// either way, with no icon.
// The Detailed strip and the Claimed chevron keep a filled dot or pause bars.
// The reason is the hover. Runs the shipped Simple row and Detailed strip.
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
vm.runInContext("function formatDashboardDate(value, options) { return new Intl.DateTimeFormat('en-US', Object.assign({ timeZone: 'UTC' }, options)).format(new Date(value)); }", ctx);
const views = {
  Simple: item => ctx.stageTrackerSimpleRowHtml(item, [], { nowMs: NOW, items: [] }),
  Detailed: item => ctx.stageTrackerStripItems(item, [], null, NOW, {}),
};
const plain = v => v.replace(/&lt;/g, '<').replace(/&gt;/g, '>').replace(/&quot;/g, '"').replace(/&#10;/g, '\n').replace(/&amp;/g, '&');
// What a chevron says, uncut, and its hover line by line.
const textOf = chevron => plain(/<span class="ham-chevron-copy[^>]*>([\s\S]*?)<\/span>(?=<span class="(?:ham-work-mark|config-tooltip)|<\/li>|<\/span>)/.exec(chevron)[1].replace(/<svg[\s\S]*?<\/svg>/g, '').replace(/<[^>]+>/g, '')).trim();
const hoverOf = chevron => plain(/^<li[^>]* title="([^"]*)"/.exec(chevron)[1]).split('\n');
const lit = html => /<li class="ham-seg active[^>]*>.*?<\/li>/s.exec(html)[0];
const cases = [
  ['a clanker at work', { active: true, kind: 'clanker', login: 'sam', since: ago(1), last_push_at: ago(27) }, [], 'Working on it now: sam (clanker), for 1h. Last push 27h ago.'],
  ['the hive at work', { active: true, kind: 'hive', login: 'scanner', since: ago(0) }, [], 'Working on it now: scanner (hive).'],
  ['a person who just pushed', { active: true, kind: 'person', login: 'ann', since: ago(1), last_push_at: ago(1) }, [], 'Working on it now: ann (person), for 1h. Last push 1h ago.'],
  ['nobody', { active: false, idle: 'nobody', last_push_at: ago(27) }, [], 'Waiting for a worker: no one is working on this. Last push 27h ago.'],
  ['nobody, no push on record', { active: false, idle: 'nobody', last_progress_at: ago(5) }, [], 'Waiting for a worker: no one is working on this. Last activity 5h ago.'],
  ['a draft nobody is on', { active: false, idle: 'nobody', last_push_at: ago(27) }, ['draft'], 'Draft. Waiting for a worker: no one is working on this. Last push 27h ago.'],
  // hivecommons/hive#27304: a waiting chevron names who or what it waits for.
  ['a draft waiting for its author', { active: false, idle: 'nobody', waiting_for: 'the author (kellyaa) to mark this draft ready for review', last_push_at: ago(27) }, ['draft'], 'Draft. Waiting for the author (kellyaa) to mark this draft ready for review. Last push 27h ago.'],
  ['a relay with other work first', { active: false, idle: 'nobody', waiting_for: 'kellyaa\'s relay (online, 2 other pull requests also wait for it)' }, [], 'Waiting for kellyaa\'s relay (online, 2 other pull requests also wait for it).'],
  ['held without a push', { active: false, idle: 'no-push', kind: 'clanker', login: 'sam', since: ago(35), last_push_at: ago(40) }, [], 'Waiting on sam (clanker): held for 35h with no push.'],
  ['held, gone quiet after a push', { active: false, idle: 'no-push', kind: 'clanker', login: 'sam', since: ago(35), last_push_at: ago(9) }, [], 'Waiting on sam (clanker): held for 35h. Last push 9h ago.'],
];

// The Simple row's chevron looks the same whoever is on it: no shade, no dot, no
// bars, no column icon. A
// screen reader hears "Working: ..." or "Waiting: ...", and the face of whoever
// works stands after the words.
// The face's data-claim-kind carries one vocabulary ('clanker', 'hive',
// 'human') whichever side of the row named the person.
const faceKind = k => ({ clanker: 'clanker', hive: 'hive' }[k] || 'human');
function assertFill(chevron, work, line, name) {
  assert.match(chevron, /^<li class="ham-seg active" /, name + ': one look for every row');
  assert.ok(!chevron.includes('ham-work-mark'), name + ': ' + chevron);
  if (work.finished && !work.active) return;
  const lead = work.active ? 'Working' : 'Waiting';
  assert.ok(chevron.includes('<span class="ham-work-say" role="img" aria-label="' + (line.startsWith(lead) ? line : lead + ': ' + line) + '"></span><span class="ham-chevron-copy">'), name + ': ' + chevron);
  assert.equal(chevron.includes('class="ham-claim-who"'), !!work.active, name + ': a face only while somebody works');
  if (work.active) assert.ok(chevron.includes('data-claim-kind="' + faceKind(work.kind) + '"'), name);
}
for (const [view, render] of Object.entries(views)) {
  test(view + ': the lit PR in progress chevron names who is on it, or that nobody is', () => {
    for (const [name, work, modifiers, line] of cases) {
      const chevron = lit(render(Object.assign({}, PR, { work, modifiers })));
      if (view === 'Simple') assertFill(chevron, work, line, name);
      else {
        const marks = chevron.match(/class="ham-work-mark [^"]*"/g) || [];
        assert.deepEqual(marks, ['class="ham-work-mark ' + (work.active ? 'ham-work-active' : 'ham-work-idle') + '"'], name);
        assert.ok(chevron.includes('aria-label="' + line + '"'), name + ': ' + chevron);
      }
      assert.deepEqual(hoverOf(chevron).slice(0, 2), [textOf(chevron), line], name + ': the hover is the full text, then who is on it');
      assert.ok(!/<(circle|path|svg)[^>]*(animate|spin)/.test(chevron), 'still');
    }
  });
  test(view + ': no mark on another chevron, or from a server without the field', () => {
    const work = { active: false, idle: 'nobody' };
    assert.ok(!/ham-work-(mark|say|working|waiting)/.test(render(Object.assign({}, PR, { work, lit: 80, simple: { stage: 'Merge queue' } }))));
    assert.ok(!/ham-work-(mark|say|working|waiting)/.test(render(PR)));
  });
}

// ---- the Review chevron ----
const REVIEW = Object.assign({}, PR, { stage: 50, lit: 50, head: 'abc1234', simple: { stage: 'Review' } });
const reviewCases = [
  ['a clanker reviewing', { active: true, kind: 'clanker', login: 'sam', since: ago(1) }, 'Reviewing it now: sam (clanker), for 1h.'],
  ['a person reviewing', { active: true, kind: 'person', login: 'ann', since: ago(0) }, 'Reviewing it now: ann (person).'],
  ['waiting for a reviewer', { active: false, idle: 'no-reviewer', since: ago(40 / 60) }, 'No reviewer is on this. Waiting for a free reviewer for 40m.'],
  ['asked, not started', { active: false, idle: 'no-reviewer', login: 'reviewer-2', since: ago(2) }, 'No reviewer is on this. reviewer-2 was asked 2h ago and has not started.'],
  ['a red check', { active: false, idle: 'red-check', checks: ['native-queue-policy'] }, 'Reviewers will not take this head: check native-queue-policy is red.'],
  ['two red checks', { active: false, idle: 'red-check', checks: ['build', 'lint'] }, 'Reviewers will not take this head: checks build, lint are red.'],
  ['finished, a decision owed', { active: false, idle: 'decision', finished: true, done: 5, total: 5 }, 'Review is finished (5/5). Waiting on your decision.'],
  ['not reviewed, a decision owed', { active: false, idle: 'decision' }, 'No reviewer is on this. Waiting on your decision.'],
  ['finished, waits on something else', { active: false, idle: 'reviewed', finished: true, done: 5, total: 5, why: 'Waiting for a merge train slot' }, 'Review is finished (5/5). Waiting for a merge train slot.'],
  ['CI first', { active: false, idle: 'ci' }, 'No reviewer is on this. Reviewers start once CI reports.'],
  ['no reviewer here', { active: false, idle: 'person' }, 'No reviewer is on this. A person must review it.'],
];
const reviewViews = {
  Simple: item => lit(ctx.stageTrackerSimpleRowHtml(item, [], { nowMs: NOW, items: [] })),
  Detailed: item => ctx.stageTrackerActivityTrackHtml(Object.assign({}, item, { review_activity: { head: item.head, state: 'reviewing', caption: 'Review 1/5', active: true, observed_at: ago(0) } }), 'review', { number: 50, state: 'active' }, false, NOW, { lead: item.lead || 'review' }),
};
for (const [view, render] of Object.entries(reviewViews)) {
  test(view + ': the lit Review chevron carries one of the same two marks', () => {
    // Nobody works on the PR itself: that answer must not leak into Review.
    for (const [name, review, line] of reviewCases) {
      const chevron = render(Object.assign({}, REVIEW, { work: { active: !review.active, idle: 'nobody', review } }));
      if (view === 'Simple') assertFill(chevron, review, line, name);
      else {
        const marks = chevron.match(/class="ham-work-mark [^"]*"/g) || [];
        assert.deepEqual(marks, ['class="ham-work-mark ' + (review.active ? 'ham-work-active' : 'ham-work-idle') + '"'], name);
        assert.ok(chevron.includes('aria-label="' + line + '"'), name + ': ' + chevron);
      }
      assert.deepEqual(hoverOf(chevron).slice(0, 2), [textOf(chevron), line], name + ': the hover is the full text, then who is on it');
    }
    const older = render(Object.assign({}, REVIEW, { work: { active: false, idle: 'nobody' } }));
    assert.ok(!/ham-work-(mark|say|working|waiting)/.test(older), 'an older server has no answer for Review');
  });
}
// ---- the Simple row's label: the stage, at most one qualifier ----
const simpleWords = item => textOf(lit(views.Simple(item)));
const idle = { active: false, idle: 'nobody' };
const busy = { active: true, kind: 'clanker', login: 'sam', since: ago(1) };
const at = (stage, litAt, simple, extra) => Object.assign({}, PR, { lit: litAt, simple: Object.assign({ stage }, simple) }, extra);
const reviewWork = review => ({ work: { active: false, idle: 'nobody', review } });
// Every label a Simple chevron can read: [label, row, the hover's lines after the label].
const labels = [
  ['Open', at('Open', 0, {}), []],
  ['Open · hold', at('Open', 0, { marker: 'hold', fact: 'hold' }), ['On hold: a person parked this; the hive leaves it alone.']],
  ['Open · blocked', at('Open', 0, { marker: 'blocked', blocked: true, fact: 'blocked', why: 'Waiting for #194 to be done.' }), ['Waiting for #194 to be done.']],
  ['Actionable', at('Actionable', 10, {}), []],
  ['Actionable · hold', at('Actionable', 10, { marker: 'hold', fact: 'hold' }), ['On hold: a person parked this; the hive leaves it alone.']],
  ['Actionable · hold', at('Actionable', 10, { fact: 'decided, still held: failure cooldown', why: 'It failed twice; the hive waits an hour.' }), ['Decided, still held: failure cooldown.', 'It failed twice; the hive waits an hour.']],
  ['Actionable · hold', at('Actionable', 10, { fact: 'decided, still held: umbrella' }), ['Decided, still held: umbrella.']],
  ['Actionable', at('Actionable', 10, { needs_decision: true, fact: 'owner must choose an option', why: 'The rule needs the owner.' }), ['Owner must choose an option.', 'The rule needs the owner.']],
  ['Actionable', at('Actionable', 10, { needs_decision: true, fact: 'owner must decide' }), ['Owner must decide.']],
  ['Actionable', at('Actionable', 10, { fact: 'released to agents' }), ['Released to agents.']],
  ['Claimed', at('Claimed', 20, {}), []],
  ['PR in progress', at('PR in progress', 30, {}), []],
  ['PR in progress', at('PR in progress', 30, { fact: 'red' }, { work: busy }), ['Working on it now: sam (clanker), for 1h.', 'A check is red.']],
  ['PR in progress', at('PR in progress', 30, { fact: 'conflicts' }, { work: busy }), ['Working on it now: sam (clanker), for 1h.', 'The branch has conflicts.']],
  ['PR waiting', at('PR in progress', 30, {}, { work: idle }), ['Waiting for a worker: no one is working on this.']],
  ['PR waiting', at('PR in progress', 30, { fact: 'draft' }, { work: idle, modifiers: ['draft'] }), ['Draft. Waiting for a worker: no one is working on this.']],
  ['PR waiting', at('PR in progress', 30, { fact: 'red' }, { work: idle }), ['Waiting for a worker: no one is working on this.', 'A check is red.']],
  ['PR waiting', at('PR in progress', 30, { fact: 'conflicts' }, { work: idle }), ['Waiting for a worker: no one is working on this.', 'The branch has conflicts.']],
  ['PR waiting', at('PR in progress', 30, { fact: 'fix owed' }, { work: idle }), ['Waiting for a worker: no one is working on this.', 'A fix is owed.']],
  ['PR waiting', at('PR in progress', 30, { fact: 'red, decision deferred', why: 'The question waits for a green head.' }, { work: idle }), ['Waiting for a worker: no one is working on this.', 'A check is red. The decision is deferred.', 'The question waits for a green head.']],
  ['PR · hold', at('PR in progress', 30, { marker: 'hold', fact: 'hold' }, { work: busy }), ['On hold: a person parked this; the hive leaves it alone.']],
  ['PR · blocked', at('PR in progress', 30, { marker: 'blocked', blocked: true, fact: 'blocked', why: 'Waiting for #4.' }, { work: idle }), ['Waiting for #4.']],
  ['CI · 13/30', at('CI', 80, { fact: '13/30' }), []],
  ['CI · checking', at('CI', 80, { checking: true, fact: 'checking', why: 'The hive is reading it again.' }), ['A fact this row relies on is past its limit; the hive is reading it again. Nothing the row shows may be current.', 'The hive is reading it again.']],
  ['CI', at('CI', 80, {}), []],
  ['CI · re-running a check', at('CI', 80, { fact: 're-running a check' }), []],
  ['Review · 2/5', at('Review', 80, { fact: '2/5' }, reviewWork({ active: true, kind: 'clanker', login: 'sam' })), ['Reviewing it now: sam (clanker).']],
  ['Review · 2/5', at('Review', 80, { fact: '2/5' }), []],
  ['Review', at('Review', 80, {}, reviewWork({ active: false, idle: 'no-reviewer' })), ['No reviewer is on this. Waiting for a free reviewer.']],
  ['Review · 2/5', at('Review', 80, { fact: '2/5' }, reviewWork({ active: false, idle: 'ci' })), ['No reviewer is on this. Reviewers start once CI reports.']],
  ['Review', at('Review', 80, { fact: 'hive is deciding' }, reviewWork({ active: false, idle: 'decision' })), ['No reviewer is on this. Waiting on your decision.', 'Hive is deciding.']],
  ['Review · passed', at('Review', 80, { fact: 'passed' }, reviewWork({ active: false, idle: 'reviewed', finished: true, done: 5, total: 5 })), ['Review is finished (5/5).']],
  ['Review · passed', at('Review', 80, { fact: 'passed' }), []],
  ['Review · passed', at('Review', 80, { needs_decision: true, fact: 'passed', why: 'The reviewer wants your sign-off.' }, reviewWork({ active: false, idle: 'decision', finished: true, done: 5, total: 5 })), ['Review is finished (5/5). Waiting on your decision.']],
  ['Review · 5/5', at('Review', 80, { fact: '5/5' }, reviewWork({ active: false, idle: 'reviewed', finished: true, done: 5, total: 5 })), ['Review is finished (5/5).']],
  ['Review · blocked', at('Review', 80, { marker: 'blocked', blocked: true, fact: 'blocked', why: 'Waiting for #4.' }, reviewWork({ active: false, idle: 'no-reviewer' })), ['Waiting for #4.']],
  ['Review · hold', at('Review', 80, { marker: 'hold', fact: 'hold' }), ['On hold: a person parked this; the hive leaves it alone.']],
  ['Merge queue', at('Merge queue', 80, {}), []],
  ['Merge queue · waiting its turn', at('Merge queue', 80, { fact: 'waits for merge train slot' }), ['Waiting for a merge train slot.']],
];
for (const [words, item, rest] of labels) {
  test('Simple: "' + words + '" for ' + JSON.stringify(item.simple) + (item.work ? ', work ' + JSON.stringify(item.work.review || item.work) : ''), () => {
    const chevron = lit(views.Simple(item));
    assert.equal(textOf(chevron), words);
    assert.deepEqual(hoverOf(chevron), [words].concat(rest), 'the hover opens with the chevron\'s words, then the rest');
    assert.ok(words.split(' · ').length <= 2, 'the stage and at most one qualifier');
    assert.ok(!chevron.includes('ham-work-mark'), 'no dot, no pause bars');
  });
}
test('Simple: a row waiting for its merge train slot reads "Merge queue · 2nd" on the Merge queue chevron', () => {
  ctx.stageTrackerRowTrain = () => ({ mt: { size: 3, position: 2, members: [5, 7, 9] } });
  ctx.stageTrackerTrainKey = () => 't';
  try {
    const chevron = lit(views.Simple(at('Merge queue', 80, { fact: 'waits for merge train slot' })));
    assert.equal(textOf(chevron), 'Merge queue · 2nd');
    assert.match(chevron, /^<li class="ham-seg active ham-simple-go"/);
    // The hover says what the place waits behind — the front of its train —
    // never the word "train" (hivecommons/hive#28786).
    assert.deepEqual(hoverOf(chevron), ['Merge queue · 2nd', 'Waiting for a merge train slot.', '2nd, behind #5.']);
    assert.equal(textOf(lit(views.Simple(at('CI', 80, { fact: '13/30' })))), 'CI · 13/30', 'another stage keeps one qualifier: the seat is its hover');
    assert.ok(lit(views.Simple(at('CI', 80, { fact: '13/30' }))).includes('2nd in the merge queue, behind #5.'), 'the seat names the front too');
  } finally { ctx.stageTrackerRowTrain = () => null; }
});
test('Simple: PR in progress has exactly three texts, whatever the fact', () => {
  const seen = new Set();
  for (const fact of ['', 'draft', 'red', 'conflicts', 'fix owed', 'fixing', 'red, decision deferred', 'hive is deciding']) {
    for (const work of [undefined, idle, busy, { active: false, idle: 'no-push', kind: 'clanker', login: 'sam', since: ago(35) }]) {
      for (const marker of ['', 'hold']) {
        const words = simpleWords(at('PR in progress', 30, marker ? { marker, fact: 'hold' } : { fact }, { work }));
        seen.add(words);
        assert.equal(words, marker ? 'PR · hold' : work && !work.active ? 'PR waiting' : 'PR in progress', fact);
      }
    }
  }
  assert.deepEqual([...seen].sort(), ['PR in progress', 'PR waiting', 'PR · hold']);
});
test('Simple: a finished review keeps its words', () => {
  for (const review of [{ active: false, idle: 'reviewed', finished: true, done: 5, total: 5 }, { active: false, idle: 'decision', finished: true }]) {
    const chevron = lit(views.Simple(Object.assign({}, REVIEW, { simple: { stage: 'Review', fact: 'passed' }, work: { active: false, idle: 'nobody', review } })));
    assert.equal(textOf(chevron), 'Review · passed');
    assert.match(chevron, /^<li class="ham-seg active" /);
  }
});
test('Simple: the stage keeps its name in the payload; only the chevron reads "waiting"', () => {
  const item = Object.assign({}, PR, { work: idle, simple: { stage: 'PR in progress', fact: 'draft' } });
  views.Simple(item);
  assert.deepEqual(item.simple, { stage: 'PR in progress', fact: 'draft' });
});
// hivecommons/hive#28323: two drafts with the same words and the same face, one
// with its checks running and one with them done, were bright and dimmed.
test('Simple: the lit chevron has one look, whoever is on the row and whatever it waits for', () => {
  const css = fs.readFileSync(path.join(__dirname, 'static-src/css/tracker.css'), 'utf8');
  assert.ok(!/\.ham-work-(waiting|working|moving)\b/.test(css), 'no style of its own');
  const look = (item, simple, work) => /^<li class="([^"]*)"/.exec(lit(views.Simple(Object.assign({}, item, { modifiers: ['draft'], work, simple }))))[1];
  const draft = { stage: 'PR in progress', fact: 'draft', word: 'draft', checks: '7/7' };
  const idle = { active: false, idle: 'nobody' };
  for (const work of [idle, Object.assign({ moving: 'checks are running on this head' }, idle), { active: true, kind: 'clanker', login: 'sam' }, undefined]) {
    assert.equal(look(PR, draft, work), 'ham-seg active');
    assert.equal(look(REVIEW, { stage: 'Review', fact: '2/5' }, work && Object.assign({ review: work }, work)), 'ham-seg active');
  }
});
test('Detailed: a Review track that is not lit has no mark', () => {
  const review = { active: false, idle: 'no-reviewer' };
  assert.ok(!reviewViews.Detailed(Object.assign({}, REVIEW, { lead: 'ci', work: { active: false, review } })).includes('ham-work-mark'));
});
test('the idle mark is two bars in tokens, not a ring', () => {
  const css = fs.readFileSync(path.join(__dirname, 'static-src/css/tracker.css'), 'utf8');
  const idle = css.match(/\.ham-work-idle::before[^}]*\}/)[0];
  assert.match(idle, /::before, \.ham-work-idle::after/);
  assert.match(idle, /background: var\(--amber\)/);
  assert.ok(!/border:|rotate/.test(idle));
});

test('a nested pull request keeps its own answer', () => {
  assert.match(src('tracker-row-layout'), /work: lp\.work \|\| null/);
});

// ---- the hover opens with the chevron's own text ----
test('the hover starts with the full chevron text, with and without a work line', () => {
  for (const [view, render] of Object.entries(views)) {
    for (const fact of ['fix owed', 'a fact so long that no chevron on any screen would ever show the end of it']) {
      for (const work of [undefined, { active: false, idle: 'nobody' }]) {
        const chevron = lit(render(Object.assign({}, PR, { work, simple: { stage: 'PR in progress', fact } })));
        const words = view === 'Simple' ? (work ? 'PR waiting' : 'PR in progress') : 'Remediating';
        assert.equal(hoverOf(chevron)[0], words, view);
        assert.equal(hoverOf(chevron)[1] === 'Waiting for a worker: no one is working on this.', !!work, view);
        if (view === 'Simple') assert.equal(hoverOf(chevron)[work ? 2 : 1], fact === 'fix owed' ? 'A fix is owed.' : 'A fact so long that no chevron on any screen would ever show the end of it.', 'the fact the chevron no longer shows');
      }
    }
  }
  const simple = views.Simple(PR);
  assert.deepEqual([...simple.matchAll(/<li class="ham-seg (?:done|todo)" title="([^"]*)"/g)].map(m => m[1]), ['Open', 'Actionable', 'Claimed', 'CI', 'Review', 'Merge queue'], 'an unlit chevron names its stage');
});

// ---- on hold, blocked ----
const held = { by: '@ann', since: '2026-12-20T08:00:00Z' };
const parkedCases = [
  ['hold, by whom and when', { marker: 'hold', fact: 'hold' }, held, 'hold', 'On hold since Dec 20, 2026 by ann.'],
  ['hold, nobody recorded', { marker: 'hold', fact: 'hold' }, undefined, 'hold', 'On hold: a person parked this; the hive leaves it alone.'],
  ['blocked', { marker: 'blocked', blocked: true, fact: 'blocked', why: 'Waiting for #194 to be done.' }, undefined, 'blocked', 'Waiting for #194 to be done.'],
  ['blocked, asked', { needs_decision: true, blocked: true, fact: 'blocked', why: 'Waiting until 5 Feb 2027.' }, undefined, 'blocked', 'Waiting until 5 Feb 2027.'],
  ['held and blocked', { marker: 'hold', blocked: true, fact: 'hold', why: 'x' }, held, 'hold', 'On hold since Dec 20, 2026 by ann.'],
];
test('a held row names who held it and the reason from its history', () => {
  const row = Object.assign({}, PR, { lit: 50, simple: { stage: 'Review', marker: 'hold', fact: 'hold' }, action_history: [
    { at: '2026-12-19T08:00:00Z', by: 'bob', action: 'Put on hold' }, { at: '2026-12-19T09:00:00Z', by: 'bob', action: 'Released hold' },
    { at: '2026-12-20T08:00:00Z', by: 'ann', action: 'Put on hold', note: 'the counts are read first.' }] });
  assert.equal(hoverOf(lit(views.Simple(row)))[1], 'On hold since Dec 20, 2026 by ann: the counts are read first.');
});
test('a row on hold or blocked says so in its lit chevron, at any stage, with no work mark', () => {
  const work = { active: true, kind: 'clanker', login: 'sam', review: { active: false, idle: 'no-reviewer' } };
  for (const [name, state, hold, word, line] of parkedCases) {
    const kind = (stage, litAt, extra) => Object.assign({}, PR, { lit: litAt, work, hold, simple: Object.assign({ stage }, state) }, extra);
    const chevrons = {
      'Simple Open': [views.Simple(kind('Open', 0)), 'Open · ' + word],
      'Simple Review': [views.Simple(kind('Review', 50)), 'Review · ' + word],
      'Detailed Open': [views.Detailed(kind('Open', 0, { stage: 0 })), 'x · ' + word],
      'Detailed PR in progress': [views.Detailed(kind('PR in progress', 30)), 'Remediating · ' + word],
    };
    for (const [where, [html, words]] of Object.entries(chevrons)) {
      const chevron = lit(html);
      assert.equal(textOf(chevron), words, name + ' ' + where);
      assert.deepEqual(hoverOf(chevron).slice(0, 2), [words, line], name + ' ' + where);
      assert.ok(!chevron.includes('ham-work-mark'), name + ' ' + where + ': its own state, neither mark');
    }
    const track = reviewViews.Detailed(kind('Review', 50, { stage: 50, head: 'abc1234' }));
    assert.deepEqual(hoverOf(track).slice(0, 2), ['Review · in progress · ' + word, line], name + ' Detailed Review');
    assert.ok(track.replace(/title="[^"]*"/g, '').includes('Review · in progress · ' + word), name);
    assert.ok(!track.includes('ham-work-mark'), name);
  }
});

test('a blocked row says why with the numbers as links: beside a plain marker, on the "Why you" line of a row that asks', () => {
  const item = Object.assign({}, PR, { url: 'https://github.com/acme/api/issues/7' });
  const blocked = state => Object.assign({ stage: 'Open', blocked: true, why: 'Waiting for #194, then acme/web#4.' }, state);
  const html = state => ctx.stageTrackerSimpleMarkerHtml(item, blocked(state));
  const links = /Waiting for <a class="ham-ref" href="https:\/\/github\.com\/acme\/api\/issues\/194"[^>]*>#194<\/a>, then <a class="ham-ref" href="https:\/\/github\.com\/acme\/web\/issues\/4"[^>]*>acme\/web#4<\/a>\./;
  assert.match(html({ marker: 'blocked' }), new RegExp('<span class="ham-simple-answer">' + links.source + '<\\/span>'));
  // hivecommons/hive#27631: an ask never puts its reason between the pill and
  // the buttons; it is the row's "Why you" line, like every other ask.
  assert.ok(!html({ needs_decision: true }).includes('ham-simple-answer'));
  assert.match(ctx.stageTrackerSimpleWhyHtml(item, blocked({ needs_decision: true })), new RegExp('^<p class="ham-simple-why ham-simple-why-you"[^>]*>Why you: ' + links.source + '<\\/p>$'));
  // A step only the owner can take offers no "Let hive decide".
  assert.ok(html({ needs_decision: true }).includes('data-ham-act="decide:delegate"'));
  assert.ok(!html({ needs_decision: true, no_delegate: true }).includes('data-ham-act='));
  const answered = html({ needs_decision: true, answer: 'Waiting for #194, then acme/web#4.', actions: [] });
  assert.equal(answered.split('Waiting for <a').length, 2, 'the hive\'s answer is the same sentence, shown once');
});

// ---- the Claimed chevron ----
Object.assign(ctx, { STAGE_TRACKER_WHY_WRITE: 'Sign in with write access to this repo', STAGE_TRACKER_ACTION_LABELS: { 'claim:release': 'Release claim' }, ghAvatarURL: (login, px) => 'https://avatars.test/' + login + '?s=' + px, CLANKER_FACE_PX: 12 });
ctx.stageTrackerIcon = (kind, cls, label) => '<svg data-icon="' + kind + '"' + (label ? ' aria-label="' + label + '"' : '') + '></svg>';
const lift = (file, name) => vm.runInContext(new RegExp('    function ' + name + '\\([^]*?\\n    \\}').exec(src(file))[0], ctx);
lift('contributors', 'clankerFace');
lift('tracker-words-core', 'stageTrackerOrdinal');
lift('tracker-actions', 'stageTrackerClaimReleaseAction');
const CLAIMED = Object.assign({}, PR, { kind: 'issue', number: 9, stage: 20, lit: 20, simple: { stage: 'Claimed' }, work: { active: true, kind: 'clanker', login: 'sam' } });
const claims = {
  person: [{ kind: 'person', login: 'ann', source: 'claim-ledger', since: ago(3) }, 'Claimed by ann (person) 3h ago. No pull request yet.', /src="https:\/\/avatars\.test\/ann/],
  clanker: [{ kind: 'clanker', login: 'sam', source: 'claim-ledger', since: ago(0.2), expires_at: ago(-1) }, 'Claimed by sam (clanker) 12m ago. No pull request yet.', /src="https:\/\/avatars\.test\/sam[^>]*>[^]*data-icon="clanker"/],
  'hive agent': [{ kind: 'hive-agent', agent: 'scanner', source: 'claim-ledger', since: ago(50) }, 'Claimed by scanner (hive agent) 2d ago. No pull request yet.', /data-icon="hive"/],
};
test('a Claimed chevron shows who holds it, for how long, and whether they are on it', () => {
  for (const [name, [claimant, line, face]] of Object.entries(claims)) {
    const age = / (\w+) ago/.exec(line)[1];
    for (const work of [CLAIMED.work, { active: false, idle: 'no-push', kind: 'clanker', login: 'sam', since: ago(9) }]) {
      const item = Object.assign({}, CLAIMED, { claimant, work });
      const chevrons = { Simple: [lit(views.Simple(item)), 'Claimed · ' + age], Detailed: [lit(views.Detailed(item)), 'x · ' + age] };
      for (const [view, [html, words]] of Object.entries(chevrons)) {
        const chevron = html.replace(/<span id="[^]*/, '');
        assert.ok(hoverOf(html)[0].startsWith(words), name + ' ' + view + ': ' + hoverOf(html)[0]);
        assert.deepEqual(hoverOf(html).slice(1, 3), [line, ctx.stageTrackerWorkLine(item, NOW)], name + ' ' + view);
        const who = /<span class="ham-claim-who"[^]*?<\/span>/.exec(chevron)[0];
        assert.match(who, face, name + ' ' + view);
        assert.ok(!/ title=/.test(who), name + ' ' + view + ': the chevron\'s hover is the one hover');
        // The Simple row is solid with the holder's face and no mark; a
        // screen reader hears whether they are on it.
        if (view === 'Detailed') assert.equal((chevron.match(work.active ? /ham-work-active/g : /ham-work-idle/g) || []).length, 1, name + ' ' + view);
        else {
          assert.ok(!/ham-work-(mark|working|waiting)/.test(chevron), name + ': ' + chevron);
          assert.match(chevron, new RegExp('<span class="ham-work-say" role="img" aria-label="' + (work.active ? 'Working' : 'Waiting') + '[: ]'), name);
        }
      }
    }
  }
});

test('Simple: a worked PR or review shows the worker\'s face as Claimed shows its holder, and none when nobody is named', () => {
  const faces = { clanker: /src="https:\/\/avatars\.test\/sam[^>]*>[^]*data-icon="clanker"/, person: /src="https:\/\/avatars\.test\/sam/, hive: /data-icon="hive"/ };
  for (const [kind, face] of Object.entries(faces)) {
    const who = { active: true, kind, login: 'sam', since: ago(1) };
    const rows = { 'PR in progress': Object.assign({}, PR, { work: who }), Review: Object.assign({}, REVIEW, { work: { active: false, idle: 'nobody', review: who } }) };
    for (const [stage, item] of Object.entries(rows)) {
      const chevron = lit(views.Simple(item));
      const shown = chevron.match(/<span class="ham-claim-who"[^]*?<\/span>/g) || [];
      assert.equal(shown.length, 1, kind + ' ' + stage + ': one face');
      assert.match(shown[0], face, kind + ' ' + stage);
      assert.ok(shown[0].includes('data-claim-kind="' + faceKind(kind) + '"') && shown[0].includes('sam (' + kind + ')'), kind + ' ' + stage);
      assert.ok(!/ title=/.test(shown[0]), 'the chevron\'s hover is the one hover');
      assert.ok(chevron.indexOf('ham-claim-who') > chevron.indexOf('ham-chevron-copy'), 'after the words');
      assert.match(hoverOf(chevron)[1], /^(Working on|Reviewing) it now: sam \(/, 'the hover still names them');
    }
  }
  const unnamed = lit(views.Simple(Object.assign({}, PR, { work: { active: true, kind: 'clanker' } })));
  assert.match(unnamed, /^<li class="ham-seg active"/);
  assert.ok(!unnamed.includes('ham-claim-who'), 'solid, and no invented face');
  const waiting = lit(views.Simple(Object.assign({}, PR, { work: { active: false, idle: 'no-push', kind: 'clanker', login: 'sam', since: ago(35) } })));
  assert.ok(!waiting.includes('ham-claim-who'), 'no face while it waits');
});

test('Release claim is in the menu of a Claimed row, for those the endpoint lets', () => {
  const [ann] = claims.person, [sam] = claims.clanker;
  const action = (claimant, who, over) => ctx.stageTrackerClaimReleaseAction(Object.assign({}, CLAIMED, { claimant }, over), who);
  const owner = { user: true, owner: true, login: 'boss' }, writer = { user: true, login: 'ann' }, nobody = { user: false };
  assert.equal(action(sam, owner).enabled, true);
  assert.equal(action(ann, writer).enabled, true, 'a person\'s own claim');
  assert.deepEqual([action(sam, writer).enabled, action(sam, writer).why], [false, 'Needs the owner role']);
  assert.deepEqual([action(sam, nobody).enabled, action(sam, nobody).why], [false, 'Sign in with write access to this repo']);
  assert.match(action(Object.assign({}, sam, { source: 'assignee' }), owner).why, /did not record this claim: take sam off the issue on GitHub$/);
  assert.match(action(Object.assign({}, sam, { source: 'fix-queue' }), owner).why, /did not record this claim: it ends when sam stops working on the issue$/);
  const elsewhere = { simple: { stage: 'PR in progress' } };
  assert.equal(action(sam, writer, elsewhere), null);
  assert.equal(action(sam, owner, elsewhere).enabled, true, 'an owner keeps it where it was');
});

// Which of the two a browser shows is measured in webstatic/testdata/tracker-text-floor.js.
test('a chevron too narrow for its words has a short form that keeps the qualifier', () => {
  const short = (words, parked, live) => ctx.stageTrackerChevronShort(words, parked, live);
  for (const [words, want] of Object.entries({
    'Open · blocked': 'Blocked', 'Open · hold': 'Hold', 'Actionable · hold': 'Hold', 'PR · hold': 'Hold', 'PR in progress': 'PR', 'PR waiting': 'Waiting', 'Review · 3/5': '3/5', 'Review · passed': 'Passed', 'Review · changes requested': 'Changes', 'CI · re-running a check': 'Re-running', 'Review · blocked': 'Blocked',
    'CI · 85/86': '85/86', 'Merge queue · 2nd': '2nd', 'Claimed · 12m': '12m',
    'CI 12/66 · 54 running': '12/66', 'Soaking · 4m left': 'Soaking', 'Ready for human merge · fenced files': 'Ready for human merge', 'Hive deciding…': 'Deciding', Open: '', Actionable: '', Claimed: '', CI: '', Review: '', 'Merge queue': '',
  })) assert.equal(short(words), want, words);
  // The Detailed strip still draws longer words.
  for (const [words, want] of Object.entries({ 'PR in progress · fixing': 'Fixing', 'Review · waits for merge train slot': 'Waiting', 'CI · 85/86 · 1st': '85/86 · 1st', 'Actionable · claim released': 'Released' })) assert.equal(short(words), want, words);
  assert.equal(short('PR in progress · @sam · hold', 'hold'), 'Hold', 'hold and blocked outrank the rest');
  assert.equal(short('Merge queue · next pass in 42s', '', true), 'Merge queue', 'a countdown would go stale in the short form');
});
// The Simple row's lit chevron is as wide as its words (tracker.css), so it
// draws all of them and never a short form; the Detailed strip keeps equal
// columns and the short form.
test('the Detailed strip draws the short form beside the full text; the Simple row draws only the full text; the hover keeps the full text', () => {
  const claimed = Object.assign({}, CLAIMED, { claimant: claims.person[0] });
  // In both views the block takes the place of the claim's age.
  const blocked = Object.assign({}, claimed, { modifiers: ['blocked'], simple: { stage: 'Claimed', fact: 'blocked', blocked: true, why: 'Waiting for #4 to be done.' } });
  const waiting = Object.assign({}, PR, { work: { active: false, idle: 'nobody' } });
  for (const [item, view, want, full] of [[PR, 'Simple', '', 'PR in progress'], [waiting, 'Simple', '', 'PR waiting'], [claimed, 'Simple', '', 'Claimed · 3h'], [blocked, 'Simple', '', 'Claimed · blocked'], [blocked, 'Detailed', 'Blocked', 'x · blocked']]) {
    const chevron = lit(views[view](item));
    const short = / class="ham-chevron-fit" data-short="([^"]*)"/.exec(chevron);
    assert.equal(short ? short[1] : '', want, view + ': ' + full);
    assert.equal(hoverOf(chevron)[0], full, view);
    assert.equal(textOf(chevron), full, view);
    assert.notEqual(want, 'Fix owed', 'a dropped fact is never the short form');
  }
});

// Every text the Simple row's lit chevron can read, with and without a face:
// the words are the chevron's whole text, in one plain span the styles keep on
// one line, and nothing stands before them but what a screen reader hears.
const SIMPLE_LABELS = {
  Open: ['Open', 'Open · hold', 'Open · blocked'], Actionable: ['Actionable', 'Actionable · hold'], Claimed: ['Claimed · 7m', 'Claimed · starting', 'Claimed · working · updated 4m ago', 'Claimed · quiet for 25m'],
  'PR in progress': ['PR in progress', 'PR waiting', 'PR waiting · worker takes it at 16:27', 'PR · hold'], CI: ['CI · 3/12'], Review: ['Review · 2/5', 'Review', 'Review · passed', 'Review · changes requested', 'Review · not started', 'Review · blocked'],
  'Merge queue': ['Merge queue', 'Merge queue · 2nd', 'Merge queue · testing in batch', 'Merge queue · waiting its turn', 'Hive deciding…'],
};
test('Simple: the lit chevron draws its full label and no icon, with and without a face', () => {
  const face = '<span class="ham-claim-who" data-claim-kind="clanker"><img class="ham-face" alt="sam (clanker)"></span>';
  const say = '<span class="ham-work-say" role="img" aria-label="Working on it now: sam (clanker)."></span>';
  for (const [stage, labels] of Object.entries(SIMPLE_LABELS)) for (const words of labels) for (const work of [{}, { face, say, state: 'working' }]) {
    const name = words + (work.face ? ' with a face' : '');
    const strip = ctx.stageTrackerSimpleStripHtml({ stage }, words, 'k', false, work);
    const chevron = lit(strip);
    const inner = /^<li[^>]*>(.*)<\/li>$/s.exec(chevron)[1];
    assert.equal(inner, (work.say || '') + '<span class="ham-chevron-copy"><span class="ham-seg-t">' + esc(words) + '</span></span>' + (work.face || ''), name);
    assert.ok(!/<svg|ham-ico|ham-chevron-fit|data-short/.test(chevron), name + ': no icon and no short form');
    assert.equal(textOf(chevron), words, name);
    // The other six columns keep their icon, named for the hover, and no words.
    const rest = strip.match(/<li class="ham-seg (?:done|todo)" title="[^"]+"><svg[^>]*><\/svg><\/li>/g) || [];
    assert.equal(rest.length, Object.keys(SIMPLE_LABELS).length - 1, name);
  }
});
test('Simple: the lit chevron\'s column is never narrower than its words, at any width', () => {
  const css = fs.readFileSync(path.join(__dirname, 'static-src/css/tracker.css'), 'utf8');
  const rule = selector => { const at = css.indexOf('\n' + selector + ' {'); assert.ok(at >= 0, selector); return css.slice(at, css.indexOf('}', at)).replace(/^\s+/, ''); };
  // The grid column grows to the lit chevron's one-line width; the rest share what is left.
  assert.match(rule('    .ham-simple > .ham-strip-row > .ham-strip'), /grid-template-columns: repeat\(var\(--ham-visible-columns\), minmax\(min-content, 1fr\)\) 4em;/);
  const copy = rule('    .ham-simple .ham-seg.active > .ham-chevron-copy');
  for (const want of ['display: block', 'flex: 0 0 auto', 'overflow: visible', 'white-space: nowrap', 'max-height: none']) assert.ok(copy.includes(want + ';'), want);
  assert.match(rule('    .ham-simple .ham-seg.active > .ham-chevron-copy > .ham-seg-t'), /white-space: nowrap;/);
  // On a phone the strip is a flex row: the lit chevron does not shrink, the icons do.
  assert.match(rule('      .ham-simple > .ham-strip-row > .ham-strip > .ham-seg.active'), /flex: 1 0 auto;/);
  assert.match(rule('      .ham-simple > .ham-strip-row > .ham-strip > .ham-seg:not(.active):not(.cap)'), /flex: 0 1 1\.5em; min-width: 0;/);
  // Whatever follows the words (a face, the working mark, the security icon)
  // stands one named gap after them and never shrinks, so the gap widens the
  // lit column and clips nothing, at desktop and phone width alike
  // (hivecommons/hive#27631).
  assert.match(rule('    .ham-strip'), /--ham-chevron-mark-gap: 7px;/);
  for (const selector of ['.ham-claim-who', '.ham-work-mark', '.ham-simple-security']) {
    const mark = rule('    ' + selector);
    assert.ok(mark.includes('margin-left: var(--ham-chevron-mark-gap);') && mark.includes('flex: 0 0 auto;'), selector);
  }
  // Nothing in the Simple row puts an icon's gap before the words any more.
  assert.ok(!css.includes('.ham-simple .ham-seg .ham-chevron-copy { margin-left'));
});

// hivecommons/hive#27304: a pull request a merged one replaced, left to the
// operator, shows the decision and its one button. The fix is the server's
// (it now sends needs_decision with the question as `answer` and the close as
// the only action; stage_tracker_waiting_for_27304_test.go fails without it).
// This holds the rendering that payload relies on, which did not change.
test('Simple: a superseded pull request left to the operator asks for a decision and shows its close', () => {
  const question = '#26995 merged and closed the issue this pull request was for. Close this one as replaced by #26995?';
  const state = { stage: 'Review', needs_decision: true, why: question, answer: question, actions: [{ id: 'decide:close-superseded', label: 'Close as superseded by #26995' }] };
  const html = ctx.stageTrackerSimpleMarkerHtml(Object.assign({}, PR, { number: 26881, url: 'https://github.com/acme/api/pull/26881' }), state);
  assert.ok(html.includes('>You: decide<'), html);
  assert.match(html, /<button[^>]*data-ham-act="decide:close-superseded"[^>]*>Close as superseded by #26995<\/button>/);
  assert.ok(html.includes('merged and closed the issue this pull request was for'), html);
  assert.ok(!html.includes('Let hive decide') && !html.includes('>Approve<'), 'the close is the only button: ' + html);
});

// ---- facts other parts of the hive send, drawn when present ----
// hivecommons/hive#27632: a waiting pull request says what it waits for and
// until when, from the server's simple.wait (pr_wait). A payload without the
// words (a hive that does not send them) keeps "PR waiting".
test('Simple: a waiting pull request says what it waits for when the server says it, and reads "PR waiting" when it does not', () => {
  const now = Date.parse('2026-12-28T15:00:00Z');
  // The time is the reader's own: "16:27" today, with the date on another day.
  const clock = iso => ctx.stageTrackerSimpleClock(iso, now);
  assert.match(clock(new Date(now).toISOString()), /^\d\d:\d\d$/);
  assert.match(clock('2026-12-31T15:10:00Z'), /^[A-Z][a-z]{2} \d{1,2} \d\d:\d\d$/);
  assert.equal(clock(''), '');
  const label = (simple, work) => ctx.stageTrackerSimpleLabel(Object.assign({ stage: 'PR in progress' }, simple), PR, 0, { work: work || 'waiting', now }).words;
  const soon = '2026-12-28T15:10:00Z', past = '2026-12-28T14:50:00Z', far = '2026-12-31T15:10:00Z';
  assert.equal(label({ wait: 'worker takes it', wait_until: soon }), 'PR waiting · worker takes it at ' + clock(soon));
  assert.equal(label({ wait: 'offered to a worker' }), 'PR waiting · offered to a worker');
  assert.equal(label({ wait: 'offered to a worker', wait_until: past, wait_overdue: true }), 'PR waiting · offered to a worker, overdue since ' + clock(past));
  assert.equal(label({ wait: 'hive takes it over from sam', wait_until: soon, fact: 'fix owed' }), 'PR waiting · hive takes it over from sam at ' + clock(soon));
  assert.equal(label({ wait: 'hive re-runs its CI', fact: 'red' }), 'PR waiting · hive re-runs its CI');
  assert.equal(label({ wait: "dependabot's next run" }), "PR waiting · dependabot's next run");
  assert.equal(label({ wait: 'hive closes it', wait_until: far }), 'PR waiting · hive closes it at ' + clock(far));
  // No words from the server: the chevron is as it was, whatever else is set.
  for (const simple of [{}, { wait: '' }, { wait: '   ' }, { wait_until: soon }, { wait_overdue: true }, { fact: 'red' }, { fact: 'draft' }]) {
    assert.equal(label(simple), 'PR waiting', JSON.stringify(simple));
  }
  // Somebody is working: the stage keeps its name and says no wait. A row
  // in a state the chevron names keeps that state.
  assert.equal(label({ wait: 'offered to a worker' }, 'working'), 'PR in progress');
  assert.equal(label({ wait: 'offered to a worker', fact: 'stuck: needs you' }), 'PR in progress · stuck: needs you');
  assert.equal(label({ wait: 'offered to a worker', fact: 'changes requested' }), 'PR in progress · changes requested');
  // The whole row draws the same words, the hover opens with them and still
  // says the fact the chevron does not show.
  const row = at('PR in progress', 30, { fact: 'red', wait: 'offered to a worker' }, { work: idle });
  assert.equal(simpleWords(row), 'PR waiting · offered to a worker');
  assert.deepEqual(hoverOf(lit(views.Simple(row))), ['PR waiting · offered to a worker', 'Waiting for a worker: no one is working on this.', 'A check is red.']);
});
// hivecommons/hive#27658: a claimed issue says what its holder has shown, from
// the server's work.claim. A payload without it keeps the claim's age.
test('Simple: a Claimed chevron says what the holder has shown when the server says it, and the claim\'s age when it does not', () => {
  const mins = n => new Date(NOW - n * 60e3).toISOString();
  const claimant = { kind: 'clanker', login: 'sam', source: 'claim-ledger', since: mins(40) };
  const words = claim => simpleWords(Object.assign({}, CLAIMED, { claimant, work: Object.assign({}, CLAIMED.work, claim === undefined ? {} : { claim }) }));
  assert.equal(words(undefined), 'Claimed · 40m', 'no work.claim: the age, as before');
  assert.equal(words({ state: 'starting', started: false }), 'Claimed · starting');
  assert.equal(words({ state: 'working', started: true, last_sign: 'comment', last_sign_at: mins(4) }), 'Claimed · working · updated 4m ago');
  assert.equal(words({ state: 'working', started: true, last_sign: 'commit', last_sign_at: mins(0) }), 'Claimed · working · updated just now');
  assert.equal(words({ state: 'working', started: true }), 'Claimed · working', 'a branch or pull request is under way, with no sign timed');
  assert.equal(words({ state: 'quiet', started: true, last_sign_at: mins(25) }), 'Claimed · quiet for 25m');
  assert.equal(words({ state: 'quiet', started: false }), 'Claimed · quiet for 40m', 'nothing seen since the claim was taken');
  // A state this page does not know, or none, keeps the age.
  for (const claim of [{}, { state: '' }, { state: 'paused' }, null]) assert.equal(words(claim), 'Claimed · 40m', JSON.stringify(claim));
  // A parked row says its park, not the claim.
  const blocked = Object.assign({}, CLAIMED, { claimant, modifiers: ['blocked'], simple: { stage: 'Claimed', fact: 'blocked', blocked: true, why: 'Waiting for #4.' }, work: Object.assign({}, CLAIMED.work, { claim: { state: 'working', last_sign_at: mins(4) } }) });
  assert.equal(simpleWords(blocked), 'Claimed · blocked');
  // The hover opens with the chevron's words and keeps the claim line.
  const hover = hoverOf(lit(views.Simple(Object.assign({}, CLAIMED, { claimant, work: Object.assign({}, CLAIMED.work, { claim: { state: 'starting' } }) }))));
  assert.equal(hover[0], 'Claimed · starting');
  assert.equal(hover[1], 'Claimed by sam (clanker) 40m ago. No pull request yet.');
});
// hivecommons/hive#27656: a member of the batch a merge train pull request is
// testing says so on the Merge queue chevron (simple.fact, from train_batch).
test('Simple: a member of the batch under test reads "Merge queue · testing in batch"', () => {
  const member = at('Merge queue', 80, { fact: 'testing in batch' }, { train_batch: 91 });
  const chevron = lit(views.Simple(member));
  assert.equal(textOf(chevron), 'Merge queue · testing in batch');
  assert.deepEqual(hoverOf(chevron), ['Merge queue · testing in batch', 'A merge train pull request is testing it together with other pull requests.']);
  // Its seat does not replace the fact, and a merging or merged row says that.
  ctx.stageTrackerRowTrain = () => ({ mt: { size: 3, position: 2, members: [5, 7, 9] } });
  ctx.stageTrackerTrainKey = () => 't';
  try {
    assert.equal(simpleWords(member), 'Merge queue · testing in batch');
  } finally { ctx.stageTrackerRowTrain = () => null; }
  assert.equal(simpleWords(Object.assign({}, member, { stage: 100 })), 'Merging');
  // Without the fact the chevron is as it was.
  assert.equal(simpleWords(at('Merge queue', 80, {}, { train_batch: 91 })), 'Merge queue');
});
// The owner's question on five rows that read only "Merge queue": "when will
// these merge?" A row that waits for a refresh slot says so, its hover says
// where it stands among the rows waiting for the slot and for how long, and a
// row in a train of two or more keeps its place.
test('Simple: a row waiting for a refresh slot says so, and its hover says its place for the slot and how long it has waited', () => {
  const slot = { fact: 'waits for merge train slot' };
  const waiting = at('Merge queue', 80, slot, { base_ref: 'v6', preparation: { role: 'waiting', position: 4, number: 7, since: ago(23), state: 'current' } });
  const chevron = lit(views.Simple(waiting));
  assert.equal(textOf(chevron), 'Merge queue · waiting its turn');
  assert.deepEqual(hoverOf(chevron), ['Merge queue · waiting its turn', 'Waiting for a merge train slot.', '4th for the refresh slot on v6 · waiting 23h.']);
  // No ticket on the row, or one that holds the slot: no line about the order.
  assert.equal(ctx.stageTrackerSimpleSlotHint(at('Merge queue', 80, slot), slot, NOW), '');
  assert.equal(ctx.stageTrackerSimpleSlotHint({ base_ref: 'v6', preparation: { role: 'owner', since: ago(1) } }, slot, NOW), '');
  assert.equal(ctx.stageTrackerSimpleSlotHint({ preparation: { role: 'waiting', position: 1 } }, slot, NOW), '1st for the refresh slot.');
  assert.equal(ctx.stageTrackerSimpleSlotHint({ base_ref: 'v6', preparation: { role: 'waiting', position: 2, since: ago(1) } }, { fact: '' }, NOW), '', 'only a row that waits for the slot');
  // A train of one has no place to show; a train of three keeps "2nd".
  ctx.stageTrackerTrainKey = () => 't';
  try {
    ctx.stageTrackerRowTrain = () => ({ mt: { size: 1, position: 1, members: [7] } });
    assert.equal(simpleWords(waiting), 'Merge queue · waiting its turn');
    ctx.stageTrackerRowTrain = () => ({ mt: { size: 3, position: 2, members: [5, 7, 9] } });
    assert.equal(simpleWords(waiting), 'Merge queue · 2nd');
  } finally { ctx.stageTrackerRowTrain = () => null; }
});
test('Simple: the train header counts the rows outside the train that wait for a refresh slot on its base', () => {
  const row = (number, simple, extra) => Object.assign({}, PR, { number, base_ref: 'v6', simple }, extra);
  const member = { stage: 'Merge queue' }, slot = { stage: 'Merge queue', fact: 'waits for merge train slot' };
  const entries = [row(5, member), row(7, member), row(11, slot), row(12, slot), row(13, slot, { base_ref: 'main' }), row(14, slot, { repo: 'acme/web' }), row(15, { stage: 'Review', fact: 'passed' })];
  const train = { key: 't', size: 2, front: 5, place: 1 };
  const trains = [train, train, null, null, null, null, null];
  assert.equal(ctx.stageTrackerSimpleSlotWaiters(entries, trains, entries[0]), 2, 'the same repository and base only');
  assert.equal(ctx.stageTrackerSimpleSlotWaiters(entries.slice(0, 2), trains, entries[0]), 0);
  assert.equal(ctx.stageTrackerSimpleSlotWaiters(entries, [train, train, train, null, null, null, null], entries[0]), 1, 'a row in a train is in the header\'s own count');
});
// hivecommons/hive#27807: "Claimed" says somebody works on it. A claim nobody
// is seen working on says so, and shows nobody's face.
test('Simple: a claim without a worker reads "Claimed · waiting" with no face, and one being taken back never reads Claimed', () => {
  const claimant = { kind: 'clanker', login: 'sam', source: 'claim-ledger', since: ago(0) };
  const why = 'Handed to sam; no worker has started on it yet.';
  for (const outcome of [undefined, { state: 'moving', line: why }]) {
    const row = simple => Object.assign({}, CLAIMED, { claimant, simple: Object.assign({ outcome }, simple) });
    const waiting = lit(views.Simple(row({ stage: 'Claimed', claim: 'waiting', why })));
    assert.equal(textOf(waiting), 'Claimed · waiting');
    assert.deepEqual(hoverOf(waiting), ['Claimed · waiting', why]);
    assert.ok(!waiting.includes('ham-claim-who') && /^<li class="ham-seg active" /.test(waiting), waiting);
    const back = lit(views.Simple(row({ stage: 'Actionable', claim: 'releasing', why })));
    assert.equal(textOf(back), 'Actionable · releasing');
    assert.ok(!back.includes('ham-claim-who'), back);
    const worked = lit(views.Simple(row({ stage: 'Claimed' })));
    assert.ok(worked.includes('ham-claim-who') && !worked.includes('waiting'), worked);
    assert.equal(simpleWords(row({ stage: 'Claimed', claim: 'waiting', marker: 'hold' })), 'Claimed · hold');
  }
});
// hivecommons/hive#27710: a draft shows its checks' count, a row whose checks
// run or that was just pushed is moving, and the hover says what happens
// next and when.
test('Simple: a draft shows its checks, and the hover says what happens next', () => {
  lift('tracker-health', 'stageTrackerQuietLabel');
  vm.runInContext(/const STAGE_TRACKER_QUIET_WORDS = [^\n]*/.exec(src('tracker-health'))[0], ctx);
  const next = 'the hive takes it over in 10m if nothing is pushed';
  const work = { active: false, idle: 'nobody', waiting_for: 'the author (sam) to push', next, moving: 'checks are running on this head' };
  for (const outcome of [undefined, { state: 'moving', line: 'moving' }]) {
    const item = Object.assign({}, PR, { modifiers: ['draft'], simple: { stage: 'PR in progress', fact: 'draft', word: 'draft', checks: '90/95', outcome }, work });
    const moving = lit(views.Simple(item));
    assert.equal(textOf(moving), 'PR in progress · 90/95');
    const conflicted = Object.assign({}, item, { simple: Object.assign({}, item.simple, { word: 'conflicts' }) });
    assert.equal(textOf(lit(views.Simple(conflicted))), 'PR in progress · conflicts', 'the count stands in for "draft" only');
    assert.ok(/^<li class="ham-seg active" /.test(moving), moving);
    assert.equal(ctx.stageTrackerWorkLine(item, NOW), 'Moving: checks are running on this head. Draft. Waiting for the author (sam) to push. The hive takes it over in 10m if nothing is pushed.');
    assert.ok(moving.includes('aria-label="Moving: checks'), moving);
    assert.ok(!lit(views.Detailed(item)).includes('ham-work-idle'), 'a moving row does not wear the pause mark');
  }
  const pushed = Object.assign({}, PR, { work: { active: false, idle: 'nobody', moving: 'pushed 5m ago', last_push_at: ago(0.1) } });
  assert.equal(ctx.stageTrackerWorkLine(pushed, NOW), 'Moving: pushed 5m ago. Waiting for a worker: no one is working on this.');
  const held = Object.assign({}, PR, { modifiers: ['draft'], work: { active: true, kind: 'clanker', login: 'sam', next } });
  assert.equal(ctx.stageTrackerWorkLine(held, NOW), 'Working on it now: sam (clanker). The hive takes it over in 10m if nothing is pushed.');
  // Later tests draw rows without the quiet label.
  ctx.stageTrackerQuietLabel = undefined;
});

test('Simple: a claim whose worker is connected but has shown nothing says so, with its face', () => {
  const claimant = { kind: 'clanker', login: 'sam', source: 'claim-ledger', since: ago(0) };
  const why = 'Held by sam. Last visible output: none yet. The hive takes it back at 02:12 UTC unless more appears.';
  for (const claim of ['starting', 'quiet']) for (const outcome of [undefined, { state: 'moving', line: why }]) {
    const html = lit(views.Simple(Object.assign({}, CLAIMED, { claimant, simple: { stage: 'Claimed', claim, why, outcome } })));
    assert.equal(textOf(html), 'Claimed · ' + claim);
    assert.ok(hoverOf(html).includes(why) && html.includes('ham-claim-who'), html);
  }
});
test('Simple: a claim whose relay vanished reads stalled on the chevron, in both modes (#29473)', () => {
  const claimant = { kind: 'clanker', login: 'sam', source: 'claim-ledger', since: ago(0) };
  const why = "Held by sam; its relay renewed the claim and then lost its heartbeat, so no live connection works the item. Last visible output: none yet. The claim's own expiry and the liveness reaper take it back.";
  for (const outcome of [undefined, { state: 'moving', line: why }]) {
    const html = lit(views.Simple(Object.assign({}, CLAIMED, { claimant, simple: { stage: 'Claimed', claim: 'stalled', why, outcome } })));
    assert.equal(textOf(html), 'Claimed · stalled');
    assert.ok(hoverOf(html).includes(why), html);
  }
});
test('Simple: PR in progress always says why, and its hover says the rest in one line', () => {
  const busy = { active: true, kind: 'clanker', login: 'sam' }, idle = { active: false };
  for (const outcome of [undefined, { state: 'moving', line: 'Waiting: a fix is owed' }]) {
    for (const word of ['fix owed', 'draft', 'conflicts', 'waiting']) {
      const html = lit(views.Simple(Object.assign({}, PR, { work: idle, simple: { stage: 'PR in progress', word, owed: 'Red: build-go.', wait: 'offered to a worker', outcome } })));
      assert.equal(textOf(html), 'PR in progress · ' + word);
      assert.equal(hoverOf(html)[1], 'Red: build-go. Offered to a worker.');
      assert.ok(/^<li class="ham-seg active" /.test(html), html);
    }
    const bright = lit(views.Simple(Object.assign({}, PR, { work: busy, simple: { stage: 'PR in progress', word: 'fixing', owed: 'Red: build-go.', outcome } })));
    assert.equal(textOf(bright), 'PR in progress · fixing');
    assert.equal(hoverOf(bright)[1], 'Red: build-go. Working on it now: sam (clanker).');
    assert.ok(/^<li class="ham-seg active" /.test(bright) && bright.includes('ham-claim-who'), bright);
  }
  const held = Object.assign({}, PR, { work: idle, simple: { stage: 'PR in progress', marker: 'hold', fact: 'hold', outcome: { state: 'held' } } });
  assert.equal(simpleWords(held), 'PR · hold');
});

test('the quiet chevron says the same words from the same fields, one word at most', () => {
  const quiet = vm.createContext({});
  vm.runInContext(/const STAGE_TRACKER_QUIET_WORDS = [^;]*;/.exec(src('tracker-health'))[0] + /function stageTrackerQuietLabel\([^]*?\n    \}/.exec(src('tracker-health'))[0], quiet);
  const says = state => quiet.stageTrackerQuietLabel(Object.assign({ outcome: { state: 'moving' } }, state)).words;
  for (const claim of ['waiting', 'starting', 'quiet', 'stalled']) assert.equal(says({ stage: 'Claimed', claim }), 'Claimed · ' + claim);
  assert.equal(says({ stage: 'Claimed' }), 'Claimed');
  // what an Open row waits for is its line and its hover, never a chevron word (hivecommons/hive#28304)
  const offer = quiet.stageTrackerQuietLabel({ stage: 'Open', why: 'On offer to workers for 3 h.', outcome: { state: 'moving', line: 'On offer to workers for 3 h.' } });
  assert.equal(offer.words, 'Open');
  assert.deepEqual(Array.from(offer.reasons), ['On offer to workers for 3 h.']);
  for (const word of ['fixing', 'conflicts', 'draft', 'fix owed', 'waiting']) assert.equal(says({ stage: 'PR in progress', word, fact: 'red' }), 'PR in progress · ' + word);
  assert.equal(says({ stage: 'PR in progress', word: 'surprise' }), 'PR in progress', 'only words of the vocabulary');
  assert.equal(says({ stage: 'PR in progress', word: 'fix owed', marker: 'hold' }), 'PR in progress · hold');
  assert.equal(says({ stage: 'PR in progress', word: 'fix owed', checking: true }), 'PR in progress · checking');
  for (const state of ['asks', 'parked', 'moving']) {
    assert.equal(says({ stage: 'Review', fact: 'passed', outcome: { state } }), 'Review · passed', 'whatever the row waits for: ' + state);
    assert.equal(says({ stage: 'Review', fact: 'changes requested', outcome: { state } }), 'Review · changes requested', state);
    assert.equal(says({ stage: 'Review', fact: '5/5', outcome: { state } }), 'Review · 5/5');
  }
  assert.equal(says({ stage: 'CI', fact: 'needs a re-run', outcome: { state: 'waiting-for-you' } }), 'CI · needs a re-run');
});

// hivecommons/hive#27866
test('Simple: a reason to act never stands without its buttons', () => {
  const idle = { active: false };
  const line = 'A security flag stands on this pull request.';
  const cols = ctx.stageTrackerHeadColsHtml;
  ctx.stageTrackerHeadColsHtml = (links, lead, chips) => lead + chips;
  const bare = views.Simple(Object.assign({}, PR, { work: idle, simple: { stage: 'Review', outcome: { state: 'asks', line } } }));
  assert.ok(!bare.includes('Why you'), bare);
  const asks = views.Simple(Object.assign({}, PR, { work: { active: false, review: idle }, simple: { stage: 'Review', needs_decision: true, why: line, outcome: { state: 'asks', line } } }));
  assert.ok(asks.includes('Why you') && asks.includes('Let hive decide'), asks);
  const owner = views.Simple(Object.assign({}, PR, { work: idle, simple: { stage: 'PR in progress', word: 'blocked', outcome: { state: 'waiting-for-you', line: 'Waiting for you: CI needs a re-run' } } }));
  assert.ok(owner.includes('Waiting for you: CI needs a re-run') && !owner.includes('You: decide'), owner);
  // Only a CI re-run is missing (hivecommons/hive#28298): the CI stage, the
  // permission in the hover and on the second line, and two buttons.
  const permission = 'Blocked: the hive is not allowed to re-run CI on acme/api (its GitHub App has read-only access to Actions there).';
  const row = rerun => views.Simple(Object.assign({}, PR, { work: idle, simple: { stage: 'CI', fact: 'needs a re-run', outcome: { state: 'waiting-for-you', line: permission }, rerun } }));
  const rerun = row({ url: 'https://github.com/acme/api/actions/runs/42', label: 'Re-run on GitHub' });
  assert.ok(rerun.includes('<p class="ham-simple-why">' + permission), rerun);
  assert.match(rerun, /<a class="ham-lead-act ham-simple-act" href="https:\/\/github\.com\/acme\/api\/actions\/runs\/42" target="_blank" rel="noopener noreferrer"[^>]*>Re-run on GitHub<\/a><button[^>]*>Let hive decide<\/button>/, rerun);
  assert.ok(!/<a class="ham-lead-act/.test(row({ url: 'javascript:alert(1)', label: 'x' })), 'only a link to GitHub over https is drawn');
  ctx.stageTrackerHeadColsHtml = cols;
});
test('Simple: under the age stands how long ago anything happened, when the server knows', () => {
  const cell = work => /<span class="ham-last-active"[^>]*>([^<]*)</.exec(views.Simple(Object.assign({}, PR, { work })));
  assert.equal(cell({ active: true, last_push_at: ago(5), last_progress_at: ago(2) })[1], '2h ago');
  assert.equal(cell({ claim: { state: 'working', last_sign_at: ago(0) } })[1], 'active');
  assert.equal(cell({ active: false }), null);
  assert.equal(cell(undefined), null);
});
test('the issue of a pull request row: the one it closes first, a mention only when open and alone, never a closed one', () => {
  const box = vm.createContext({ STAGE_TRACKER_SOFT_LINK_VIAS: ['refs', 'title', 'mention'], STAGE_TRACKER_CLOSED_ISSUE_TITLE: '(closed issue)', STAGE_TRACKER_UNTITLED_ISSUE: '(untitled)' });
  vm.runInContext(/function stageTrackerPRIssueSlot\([^]*?\n    \}/.exec(src('tracker-filter'))[0], box);
  const slot = (linked_issues, extra) => box.stageTrackerPRIssueSlot(Object.assign({ number: 27730, linked_issues }, extra));
  const refs = (number, state) => ({ number, state, via: 'refs' });
  assert.equal(slot([refs(7199, 'closed')]).number, 0, 'the forward-merge of 27730');
  assert.equal(slot([refs(7199, 'closed')], { nested_under: 7199 }).number, 0);
  assert.equal(slot([refs(5, 'open'), { number: 9, state: 'open' }]).number, 9);
  assert.equal(slot([refs(5, 'open'), refs(7199, 'closed')]).number, 5);
  assert.equal(slot([refs(5, 'open'), refs(6, 'open')]).number, 0, 'two mentions name no one issue');
  assert.equal(slot([]).text, 'no linked issue');
  const closed = slot([{ number: 9, state: 'closed' }]);
  assert.ok(closed.closed, 'the Detailed row still says the issue it closes is closed');
  const keep = [ctx.stageTrackerPRIssueSlot, ctx.stageTrackerHeadColsHtml];
  ctx.stageTrackerPRIssueSlot = () => closed;
  ctx.stageTrackerHeadColsHtml = (links, lead) => lead;
  try {
    const html = views.Simple(PR);
    assert.ok(html.includes('closes #9, already closed') && !html.includes('aria-label="#9 '), html);
  } finally { [ctx.stageTrackerPRIssueSlot, ctx.stageTrackerHeadColsHtml] = keep; }
});

test('the menu of a blocked issue runs its approval under the name Unblock', () => {
  const box = vm.createContext({});
  vm.runInContext(/function stageTrackerSurfaceMenu\([^]*?\n    \}/.exec(src('tracker-health'))[0], box);
  const [unblock] = box.stageTrackerSurfaceMenu({ kind: 'issue' }, [], [{ verb: 'approve', label: 'Unblock' }]);
  assert.deepEqual([unblock.id, unblock.label, unblock.enabled], ['decide:approve', 'Unblock', true]);
});

// Owner: "Claimed · waiting" names its holder on the hover and had no face. The
// server names whoever the row is with (simple.actor), and one component draws
// them on every stage, with the badge of what they are.
test('Simple: every stage draws the face and the badge of whoever the server names', () => {
  const kinds = { worker: ['clanker', 'ClankeR worker'], relay: ['relay', 'contributor relay'], session: ['human', 'person, or a session under their login'], person: ['human', 'person'], agent: ['hive', 'hive agent'] };
  const stages = { Claimed: { claim: 'waiting', why: 'Handed to sam; no worker has started on it yet.' }, 'PR in progress': {}, CI: { fact: '3/9' }, Review: {}, 'Merge queue': {} };
  for (const [stage, extra] of Object.entries(stages)) {
    for (const [kind, [badge, word]] of Object.entries(kinds)) {
      const simple = Object.assign({ stage, needs_decision: false, actor: { login: 'sam', kind, waiting: true } }, extra);
      const chevron = lit(views.Simple(Object.assign({}, PR, { simple, work: { active: false, idle: 'nobody', review: { active: false, idle: 'no-reviewer' } } })));
      const face = chevron.match(/<span class="ham-claim-who"[^]*?<\/span>/g) || [];
      assert.equal(face.length, 1, stage + ' ' + kind + ': one face: ' + chevron);
      assert.ok(face[0].includes('data-claim-kind="' + badge + '"') && face[0].includes('data-icon="' + badge + '"'), stage + ' ' + kind + ': ' + face[0]);
      assert.ok(face[0].includes('sam (waiting for this ' + word + ')'), stage + ' ' + kind + ': ' + face[0]);
      assert.equal(face[0].includes('avatars.test/sam'), kind !== 'agent', stage + ' ' + kind);
      const nobody = Object.assign({}, simple, { actor: undefined });
      assert.ok(!lit(views.Simple(Object.assign({}, PR, { simple: nobody, work: { active: false, idle: 'nobody', review: { active: false, idle: 'no-reviewer' } } }))).includes('ham-claim-who'), stage + ': no face for nobody');
    }
  }
});

// "You: decide" waits for whoever reads the page: their own face, and a
// person's mark when the page does not know them.
test('Simple: a row that asks you wears your face', () => {
  const row = Object.assign({}, PR, { simple: { stage: 'Review', fact: 'passed', needs_decision: true, why: 'Look.', actor: { kind: 'you', waiting: true } } });
  const shown = () => (lit(views.Simple(row)).match(/<span class="ham-claim-who"[^]*?<\/span>/g) || []).join('');
  ctx.window = Object.assign(ctx.window || {}, { _hiveGitHubLogin: 'ann' });
  assert.ok(shown().includes('avatars.test/ann') && shown().includes('data-icon="human"'), shown());
  ctx.window._hiveGitHubLogin = '';
  assert.ok(!shown().includes('avatars.test') && shown().includes('data-icon="human"'), shown());
});
