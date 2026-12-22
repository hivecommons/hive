// Whose face a held row wears (hivecommons/hive#25986). pluk PR 642 was
// authored by one login and remediated by a scanner working under another,
// and its Remediating chevron still showed the author's avatar. The row has
// two faces and they answer different questions:
//
//   - beside the PR number: the PR's author (stageTrackerPRRef);
//   - at the end of the lit chevron: whoever works the row. On a held
//     070/072 PR the payload's stage_actor and claimant are the live
//     holder, so the face, its hover and the holder name are the holder's.
//
// The real chevron renderer is lifted from static-src, as the remediation
// chevron test does, with the real actor / claimant / face helpers.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const root = path.join(__dirname, 'static-src', 'js');
const strip = fs.readFileSync(path.join(root, 'tracker-row-strip.js'), 'utf8');
const anchor = fs.readFileSync(path.join(root, 'tracker-row-anchor.js'), 'utf8');
const rowSource = fs.readFileSync(path.join(root, 'tracker-row.js'), 'utf8');
const contributors = fs.readFileSync(path.join(root, 'contributors.js'), 'utf8');
function fn(source, name) {
  const match = source.match(new RegExp('function ' + name + '\\([^]*?\\n    \\}'));
  assert.ok(match, name);
  return match[0];
}
function constLine(source, name) {
  const match = source.match(new RegExp('const ' + name + ' = [^\\n]*;'));
  assert.ok(match, name);
  return match[0];
}
const esc = text => String(text).replaceAll('&', '&amp;').replaceAll('<', '&lt;').replaceAll('>', '&gt;').replaceAll('"', '&quot;');
const globals = `
const STAGE_TRACKER_PATH = [0, 10, 20, 30, 50, 80];
const STAGE_TRACKER_TERMINAL = 110;
const STAGE_TRACKER_PR_COLUMN = 30, STAGE_TRACKER_MERGE_COLUMN = 80;
const STAGE_TRACKER_NEEDS_DECISION = 85, STAGE_TRACKER_ISSUE_NEEDS_DECISION = 45;
const STAGE_TRACKER_ISSUE_DECISION_COLUMN = 10, STAGE_TRACKER_TRIAGE_NEEDED = 15, STAGE_TRACKER_POSSIBLY_EXISTS = 17, STAGE_TRACKER_OPEN_FOR_DISCUSSION = 18;
const STAGE_TRACKER_PRE_MERGE_SOAK = 95;
`;
const icon = (n, cls, label) => `<svg class="${cls || ''}" data-icon="${n}"${label ? ` aria-label="${esc(label)}"` : ''}></svg>`;
const trackConsts = ['STAGE_TRACKER_WORKFLOW_APPROVAL_BLOCKER', 'STAGE_TRACKER_WORKFLOW_APPROVAL_TIP', 'STAGE_TRACKER_RING_SEGMENT_GAP_MAX', 'STAGE_TRACKER_RING_RADIUS', 'STAGE_TRACKER_RING_GAP_DEG'].map(name => constLine(strip, name)).join('\n');
const trackFns = ['stageTrackerTrackLead', 'stageTrackerWaitingOnPerson', 'stageTrackerTrackRunning', 'stageTrackerWorkflowApprovalPending', 'stageTrackerRingSvg', 'stageTrackerStalledTrack', 'stageTrackerQueueAheadWord', 'stageTrackerStageTrack', 'stageTrackerHiveOwnsRepair', 'stageTrackerTrackWord', 'stageTrackerAgoWord', 'stageTrackerActivityTrackHtml'].map(name => fn(strip, name)).join('\n');
const track = new Function('esc', 'stageTrackerIcon', trackConsts + '\n' + trackFns + ';return stageTrackerActivityTrackHtml;')(esc, icon);
const getAnchor = new Function(globals + anchor + ';return stageTrackerAnchor;')();
const segments = new Function('stageTrackerAnchor', globals + `
const STAGE_TRACKER_ACTIVE_WORD = {70: 'Fixing', 72: 'Returned to contributor'};
const STAGE_TRACKER_HUMAN_GATED = 85, STAGE_TRACKER_READY_FOR_HUMAN_MERGE = 90, STAGE_TRACKER_ADOPTED_BY_HIVE = 74;
function stageTrackerSentinelInLane() { return false; }
function stageTrackerOpenSince(it) { return { ms: Date.parse(it.created_at || '') || 0 }; }
function stageTrackerShortAgo() { return '1d'; }
const STAGE_TRACKER_OPEN_STALE_DAYS = 7;
function stageTrackerUnauthorizedWord() { return ''; }
function stageTrackerManualMergeWord() { return 'Ready for human merge'; }
function stageTrackerAdoptedWord() { return 'Adopted by hive'; }
function stageTrackerReturnedWord(item, fallback) {
  return item.stage === 72 ? 'Returned to @' + item.author : fallback;
}
` + fn(rowSource, 'stageTrackerSegments') + ';return stageTrackerSegments;')(getAnchor);

// The real identity helpers: who the actor is, whose face it is, what the
// face says, who holds the row, and the face markup itself.
const identity = [
  constLine(rowSource, 'STAGE_TRACKER_ACTOR_NONE'), constLine(rowSource, 'STAGE_TRACKER_NOBODY_LEAD'),
  constLine(rowSource, 'STAGE_TRACKER_LIVE_HOLDER_LEAD'), constLine(rowSource, 'STAGE_TRACKER_HIVE_PREFIXES'),
  constLine(rowSource, 'STAGE_TRACKER_CLAIMANT_SOURCE'), constLine(rowSource, 'STAGE_TRACKER_CLAIMANT_ICON'),
  constLine(contributors, 'CLANKER_FACE_PX'),
  'const STAGE_TRACKER_ACTOR = {};',
  'function stageTrackerShortAgo() { return "7m"; }',
  ...['stageTrackerStageActor', 'stageTrackerActorFaceLogin', 'stageTrackerActorFaceLabel', 'stageTrackerActorKind', 'stageTrackerActorTip',
    'stageTrackerShortHive', 'stageTrackerClaimant', 'stageTrackerClaimantIconKind', 'stageTrackerClaimantShort', 'stageTrackerClaimantLine', 'stageTrackerPRRef'].map(name => fn(rowSource, name)),
  fn(contributors, 'ghAvatarURL'), fn(contributors, 'clankerFace'),
].join('\n');
const lifted = new Function('esc', 'stageTrackerIcon', 'stageTrackerSegments', 'stageTrackerActivityTrackHtml', globals + `
const STAGE_TRACKER_MOTION_STATIC = 'static', STAGE_TRACKER_MOTION_ACTIVE = 'active';
const STAGE_TRACKER_READY_FOR_HUMAN_MERGE = 90;
const STAGE_TRACKER_DRAFT_TIP = 'Draft — the author is still working on it.';
function stageTrackerMotion() { return STAGE_TRACKER_MOTION_STATIC; }
` + identity + fn(strip, 'stageTrackerWaitingOnPerson') + fn(strip, 'stageTrackerTrackRunning') + fn(strip, 'stageTrackerStageTrack') + fn(strip, 'stageTrackerStalledTrack') + fn(strip, 'stageTrackerStripItems')
  + ';return { strip: stageTrackerStripItems, label: stageTrackerActorFaceLabel, line: stageTrackerClaimantLine, ref: stageTrackerPRRef };')(esc, icon, segments, track);

const AUTHOR = 'hanthor';
const HOLDER = 'clubanderson';
const HEAD = '88fe6f5b3437';
const stages = [{ number: 70, branch_from: 50 }, { number: 71, branch_from: 50 }, { number: 72, branch_from: 50 }];
const now = Date.parse('2026-12-22T05:40:00Z');
const held = '2026-12-22T05:32:49Z';
const faceOf = login => 'https://avatars.githubusercontent.com/' + login + '?';

// The row the server serves once the live-holder pass names the holder: the
// author is untouched, stage_actor and claimant are the scanner's.
function heldRow(over) {
  return Object.assign({
    kind: 'pr', repo: 'hivecommons/pluk', number: 642, stage: 72, head: HEAD, modifiers: ['needs-rebase'],
    author: AUTHOR, author_kind: 'clanker', display_column: 30, caption: 'Remediating', actor: HOLDER,
    live_holder: { login: HOLDER, role: 'scanner', instance: 'clanker-scanner-farm-phc2q', source: 'role-work-claim', since: held },
    stage_actor: { kind: 'clanker', login: HOLDER, since: held, why: "@clubanderson's scanner clanker is remediating it" },
    claimant: { kind: 'clanker', login: HOLDER, since: held, source: 'role-work-claim' },
    code_activity: { head: HEAD, state: 'remediating', caption: 'Remediating', actor: HOLDER, active: true, source: 'live-holder+role-work-claim', since: held, observed_at: '2026-12-22T05:40:00Z', detail: "Live holder: @clubanderson's scanner clanker, role scanner (evidence: role-work-claim)." },
    ci_activity: { head: HEAD, state: 'passing', caption: 'CI green', source: 'checks', observed_at: '2026-12-22T05:39:00Z' },
    review_activity: { head: HEAD, state: 'changes_requested', caption: 'Review findings', source: 'verified-review-bundle', observed_at: '2026-12-22T05:39:00Z' },
  }, over);
}
// The same PR with nobody holding it: every identity field is the author's.
function unheldRow(over) {
  return heldRow(Object.assign({
    live_holder: null, caption: 'Returned to @hanthor', actor: AUTHOR,
    stage_actor: { kind: 'clanker', login: AUTHOR, why: "contributor agent's PR" },
    claimant: { kind: 'clanker', login: AUTHOR, source: 'author' },
    code_activity: { head: HEAD, state: 'waiting_owner', caption: 'Waiting for @hanthor · fix owed', source: 'native-author-wait' },
  }, over));
}
function chevron(item) {
  const cells = [...lifted.strip(item, stages, null, now, {}).matchAll(/<li\b[^]*?<\/li>/g)].map(m => m[0]);
  const lit = cells.filter(c => /aria-current="step"/.test(c) && !/data-track=/.test(c));
  assert.equal(lit.length, 1, 'exactly one lit stage chevron');
  return lit[0];
}
const faces = html => [...html.matchAll(/<img\b[^>]*>/g)].map(m => m[0]);

test('a held row wears the holder on its Remediating chevron, never the author', () => {
  const cell = chevron(heldRow());
  assert.match(cell, /Remediating/);
  const drawn = faces(cell);
  assert.equal(drawn.length, 1, 'one face on the chevron: ' + cell);
  assert.ok(drawn[0].includes(faceOf(HOLDER)), 'the face is the holder: ' + drawn[0]);
  assert.ok(drawn[0].includes('title="Remediating: @clubanderson\'s scanner clanker"'), 'the face says who is remediating: ' + drawn[0]);
  assert.ok(drawn[0].includes('data-face-label="Remediating: @clubanderson\'s scanner clanker"'), 'the glyph fallback keeps the same name: ' + drawn[0]);
  assert.match(cell, /<span class="ham-holder"> · @clubanderson's clanker<\/span>/, 'the holder name after the word');
  assert.match(cell, /Held by: @clubanderson's clanker since 7m ago \(role-work claim\)/, 'the hover names the holder and its evidence');
  assert.ok(!cell.includes(AUTHOR), 'the chevron still names the author: ' + cell);
});

test('the face beside the PR number stays the author on a held row', () => {
  const item = heldRow();
  const ref = lifted.ref(item.number, 'https://example.test/pull/642', item.author_kind, item.author, '', '', false);
  const drawn = faces(ref);
  assert.equal(drawn.length, 1, ref);
  assert.ok(drawn[0].includes(faceOf(AUTHOR)), 'the PR number face is the author: ' + drawn[0]);
  assert.ok(!ref.includes(HOLDER), 'the PR number names the holder: ' + ref);
  assert.match(ref, /Author: clanker · @hanthor/);
});

test('with no live holder the chevron is what it was: the author, as the next mover', () => {
  const cell = chevron(unheldRow());
  const drawn = faces(cell);
  assert.equal(drawn.length, 1, cell);
  assert.ok(drawn[0].includes(faceOf(AUTHOR)), 'the unheld face is the author: ' + drawn[0]);
  assert.ok(drawn[0].includes('title="Next move: clanker"'), 'the unheld face keeps its next-move name: ' + drawn[0]);
  assert.ok(!cell.includes('Remediating: '), 'an unheld row claims a remediator: ' + cell);
  assert.ok(!cell.includes(HOLDER), 'an unheld row names a holder: ' + cell);
  assert.match(cell, /Held by: @hanthor's clanker \(PR author\)/);
});

// An issue covered by a held PR (stage 040, actor "its PR") inherits that
// PR's stage_actor from the server, so its lit PR-in-progress chevron shows
// who is working the PR instead of no face at all.
test('an issue covered by a held PR shows the holder on its own chevron', () => {
  const issue = {
    kind: 'issue', repo: 'hivecommons/pluk', number: 640, stage: 40, modifiers: [], actor: 'its PR', linked_pr: 642,
    author: 'someone-else', author_kind: 'human',
    stage_actor: { kind: 'clanker', login: HOLDER, since: held, why: "@clubanderson's scanner clanker is remediating it" },
    linked_prs: [{ number: 642, drawn_under: 640, stage: 72, author: AUTHOR, author_kind: 'clanker', stage_actor: { kind: 'clanker', login: HOLDER }, claimant: { kind: 'clanker', login: HOLDER, source: 'role-work-claim' } }],
  };
  const cell = chevron(issue);
  const drawn = faces(cell);
  assert.equal(drawn.length, 1, 'one face on the covered issue: ' + cell);
  assert.ok(drawn[0].includes(faceOf(HOLDER)), 'the covered issue shows the holder: ' + drawn[0]);
  assert.match(cell, /Next move: clanker @clubanderson — @clubanderson's scanner clanker is remediating it/, 'the hover says who is remediating');
  assert.ok(!cell.includes(AUTHOR), 'the covered issue names the PR author: ' + cell);
  // Before the fix the inherited actor was the PR author as a person with
  // nothing owed by a person, which drew no face at all.
  const before = Object.assign({}, issue, { stage_actor: { kind: 'human', login: AUTHOR, why: '@hanthor must act', human_reason: '#642 @hanthor must act' } });
  assert.equal(faces(chevron(before)).length, 0, 'the pre-fix shape drew no face');
});

test('the remediating name is used only for the holder\'s own face', () => {
  const live = { login: HOLDER, role: 'scanner', source: 'role-work-claim' };
  assert.equal(lifted.label({ live_holder: live }, 'clanker', HOLDER), "Remediating: @clubanderson's scanner clanker");
  assert.equal(lifted.label({ live_holder: live }, 'clanker', '@ClubAnderson'), "Remediating: @clubanderson's scanner clanker", 'logins compare without case or a leading @');
  assert.equal(lifted.label({ live_holder: { login: HOLDER } }, 'clanker', HOLDER), "Remediating: @clubanderson's clanker", 'a holder with no role');
  // A face that is somebody else's (a recorded claim the server kept, an
  // older payload) is never labelled with the holder's name.
  assert.equal(lifted.label({ live_holder: live }, 'clanker', AUTHOR), 'Next move: clanker');
  assert.equal(lifted.label({ live_holder: live }, 'human', ''), 'Next move: human');
  assert.equal(lifted.label({ live_holder: { login: '  ' } }, 'clanker', ''), 'Next move: clanker', 'a holder with no login names nobody');
  assert.equal(lifted.label({ live_holder: 'clubanderson' }, 'clanker', HOLDER), 'Next move: clanker', 'a malformed holder names nobody');
  assert.equal(lifted.label({}, 'hive', ''), 'Next move: hive');
  assert.equal(lifted.label(null, 'hive', ''), 'Next move: hive');
});

test('a live holder\'s evidence reads in words on the Held by line', () => {
  for (const [source, words] of [['role-work-claim', 'role-work claim'], ['worker-presence', 'worker presence'], ['live-roster', 'live roster']]) {
    assert.equal(lifted.line({ kind: 'clanker', login: HOLDER, source }), "Held by: @clubanderson's clanker (" + words + ')');
  }
});
