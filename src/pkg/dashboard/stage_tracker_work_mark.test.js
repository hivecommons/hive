// The "PR in progress" and "Review" chevrons say whether somebody is on the item
// (tracker-work-mark.js, from the server's `work` field and its `review`): a
// filled dot while somebody is, pause bars when nobody is, and the reason in the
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
      assert.deepEqual(hoverOf(chevron).slice(0, 2), [textOf(chevron), line], name + ': the hover is the full text, then who is on it');
      assert.ok(!/<(circle|path|svg)[^>]*(animate|spin)/.test(chevron), 'still');
    }
  });
  test(view + ': no mark on another chevron, or from a server without the field', () => {
    const work = { active: false, idle: 'nobody' };
    assert.ok(!render(Object.assign({}, PR, { work, lit: 80, simple: { stage: 'Merge queue' } })).includes('ham-work-mark'));
    assert.ok(!render(PR).includes('ham-work-mark'));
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
      const marks = chevron.match(/class="ham-work-mark [^"]*"/g) || [];
      assert.deepEqual(marks, ['class="ham-work-mark ' + (review.active ? 'ham-work-active' : 'ham-work-idle') + '"'], name);
      assert.ok(chevron.includes('aria-label="' + line + '"'), name + ': ' + chevron);
      assert.deepEqual(hoverOf(chevron).slice(0, 2), [textOf(chevron), line], name + ': the hover is the full text, then who is on it');
    }
    assert.ok(!render(Object.assign({}, REVIEW, { work: { active: false, idle: 'nobody' } })).includes('ham-work-mark'), 'an older server has no answer for Review');
  });
}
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
        const words = view === 'Simple' ? 'PR in progress · ' + fact : 'Remediating';
        assert.equal(hoverOf(chevron)[0], words, view);
        assert.equal(hoverOf(chevron)[1] === 'No one is working on this.', !!work, view);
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

test('a blocked row says why beside its pill, with the numbers as links', () => {
  const item = Object.assign({}, PR, { url: 'https://github.com/acme/api/issues/7' });
  const html = state => ctx.stageTrackerSimpleMarkerHtml(item, Object.assign({ stage: 'Open', blocked: true, why: 'Waiting for #194, then acme/web#4.' }, state));
  for (const state of [{ marker: 'blocked' }, { needs_decision: true }]) {
    assert.match(html(state), /<span class="ham-simple-answer">Waiting for <a class="ham-ref" href="https:\/\/github\.com\/acme\/api\/issues\/194"[^>]*>#194<\/a>, then <a class="ham-ref" href="https:\/\/github\.com\/acme\/web\/issues\/4"[^>]*>acme\/web#4<\/a>\.<\/span>/);
  }
  const answered = html({ needs_decision: true, answer: 'Waiting for #194, then acme/web#4.', actions: [] });
  assert.equal(answered.split('Waiting for <a').length, 2, 'the hive\'s answer is the same sentence, shown once');
});

// ---- the Claimed chevron ----
Object.assign(ctx, { STAGE_TRACKER_WHY_WRITE: 'Sign in with write access to this repo', STAGE_TRACKER_ACTION_LABELS: { 'claim:release': 'Release claim' }, ghAvatarURL: (login, px) => 'https://avatars.test/' + login + '?s=' + px, CLANKER_FACE_PX: 12 });
ctx.stageTrackerIcon = (kind, cls, label) => '<svg data-icon="' + kind + '"' + (label ? ' aria-label="' + label + '"' : '') + '></svg>';
const lift = (file, name) => vm.runInContext(new RegExp('    function ' + name + '\\([^]*?\\n    \\}').exec(src(file))[0], ctx);
lift('contributors', 'clankerFace');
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
        assert.equal((chevron.match(work.active ? /ham-work-active/g : /ham-work-idle/g) || []).length, 1, name + ' ' + view);
      }
    }
  }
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

// Which of the two a browser shows is measured in webstatic/testdata/tracker-chevron-fit.js.
test('a chevron too narrow for its words has a short form that keeps the qualifier', () => {
  const short = (words, parked, live) => ctx.stageTrackerChevronShort(words, parked, live);
  for (const [words, want] of Object.entries({
    'Open · blocked': 'Blocked', 'PR in progress · fixing': 'Fixing', 'PR in progress · draft': 'Draft', 'PR in progress · fix owed': 'Fix owed', 'Review · 3/5': '3/5', 'Review · passed': 'Passed',
    'Review · waits for merge train slot': 'Waiting', 'CI · 85/86 · 1st': '85/86 · 1st', 'Merge queue · 2nd': '2nd', 'Claimed · 12m': '12m', 'Actionable · claim released': 'Released',
    'CI 12/66 · 54 running': '12/66', 'Soaking · 4m left': 'Soaking', 'Ready for human merge · workflow files': 'Ready for human merge', 'Hive deciding…': 'Deciding', Open: '', 'PR in progress': '',
  })) assert.equal(short(words), want, words);
  assert.equal(short('PR in progress · @sam · hold', 'hold'), 'Hold', 'hold and blocked outrank the rest');
  assert.equal(short('Merge queue · next pass in 42s', '', true), 'Merge queue', 'a countdown would go stale in the short form');
});
test('both views draw the short form beside the full text, and the hover keeps the full text', () => {
  const claimed = Object.assign({}, CLAIMED, { claimant: claims.person[0] });
  // In both views the block takes the place of the claim's age.
  const blocked = Object.assign({}, claimed, { modifiers: ['blocked'], simple: { stage: 'Claimed', fact: 'blocked', blocked: true, why: 'Waiting for #4 to be done.' } });
  for (const [item, view, want] of [[PR, 'Simple', 'Fix owed'], [claimed, 'Simple', '3h'], [blocked, 'Simple', 'Blocked'], [blocked, 'Detailed', 'Blocked']]) {
    const chevron = lit(views[view](item));
    assert.equal(/ class="ham-chevron-fit" data-short="([^"]*)"/.exec(chevron)[1], want, view);
    assert.ok(hoverOf(chevron)[0].endsWith(' · ' + (want === '3h' ? want : want.toLowerCase())), hoverOf(chevron)[0]);
    if (want === 'Blocked') assert.ok(!hoverOf(chevron)[0].includes('3h'), view);
  }
});
