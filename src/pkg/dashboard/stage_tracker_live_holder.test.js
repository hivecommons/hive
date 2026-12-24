// Render proof for the live-holder rule (hivecommons/hive#25460, #25820,
// #25866, #25896, #25842, #25815): a 070/072 row with a live holder must
// draw all three row elements from the being-worked state at once —
//
//   1. the chevron/state word reads Remediating;
//   2. no "waiting on @author" adoption chip is drawn;
//   3. no Adopt-now affordance is offered.
//
// The negative payload is the pre-fix shape (author-owned adoption plus the
// waiting-owner code activity): it must keep that wording when no live
// holder exists, so the gate cannot swallow the truthful wait.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const root = path.join(__dirname, 'static-src', 'js');
const strip = fs.readFileSync(path.join(root, 'tracker-row-strip.js'), 'utf8');
const anchor = fs.readFileSync(path.join(root, 'tracker-row-anchor.js'), 'utf8');
const rowSource = fs.readFileSync(path.join(root, 'tracker-row.js'), 'utf8');
const words = fs.readFileSync(path.join(root, 'tracker-words.js'), 'utf8');

function fn(source, name) {
  const match = source.match(new RegExp('function ' + name + '\\([^]*?\\n    \\}'));
  assert.ok(match, name);
  return match[0];
}
const esc = text => String(text).replaceAll('&', '&amp;').replaceAll('<', '&lt;').replaceAll('"', '&quot;');

// The segment builder: lift stageTrackerSegments and its pure dependencies.
const globals = `
const STAGE_TRACKER_PATH = [0, 10, 20, 30, 50, 80];
const STAGE_TRACKER_TERMINAL = 110;
const STAGE_TRACKER_PR_COLUMN = 30, STAGE_TRACKER_MERGE_COLUMN = 80;
const STAGE_TRACKER_NEEDS_DECISION = 85, STAGE_TRACKER_ISSUE_NEEDS_DECISION = 45;
const STAGE_TRACKER_ISSUE_DECISION_COLUMN = 10, STAGE_TRACKER_TRIAGE_NEEDED = 15, STAGE_TRACKER_POSSIBLY_EXISTS = 17, STAGE_TRACKER_OPEN_FOR_DISCUSSION = 18;
const STAGE_TRACKER_PRE_MERGE_SOAK = 95;
`;
const getAnchor = new Function(globals + anchor + ';return stageTrackerAnchor;')();
const segments = new Function('stageTrackerAnchor', globals + `
const STAGE_TRACKER_ACTIVE_WORD = {70: 'Remediating', 72: 'Returned to contributor'};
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

// The chip and adopt predicate: lift the 072 adoption helpers, including the
// one Adopt-now presence predicate stageTrackerAdoptionChipText reads (it
// composes the policy offer and the takeover offer). The guarded helpers they
// may call are absent on purpose; the lifted code checks typeof before
// calling them.
const chip = new Function('esc', `
const STAGE_TRACKER_ADOPTION_QUEUED_CHIP = 'adopting… (queued)';
` + fn(words, 'stageTrackerAdoptionTip') + fn(words, 'stageTrackerAdoptOffered')
  + fn(words, 'stageTrackerTakeoverAdoptNowOffered') + fn(words, 'stageTrackerAdoptNowOffered')
  + fn(words, 'stageTrackerAdoptionQueued') + fn(words, 'stageTrackerAdoptionChipText')
  + ';return { tip: stageTrackerAdoptionTip, offered: stageTrackerAdoptOffered, text: stageTrackerAdoptionChipText };')(esc);

function liveItem(over) {
  return Object.assign({
    kind: 'pr', repo: 'hivecommons/hive', number: 25460, stage: 72, head: 'f1cba43b98bc',
    author: 'clubanderson', author_kind: 'clanker', display_column: 30,
    live_holder: { login: 'clubanderson', role: 'scanner', instance: 'clanker-scanner-farm-t7vmj', source: 'worker-presence' },
    code_activity: { head: 'f1cba43b98bc', state: 'remediating', caption: 'Remediating', detail: 'Live holder: @clubanderson\'s scanner clanker', source: 'live-holder+worker-presence', active: true },
    adoption: null, takeover: null, presence: null, deferral: null, rework: null,
  }, over);
}

function detourWord(item) {
  const active = segments(item, [{ number: 70 }, { number: 72 }], Date.now(), {}).find(sg => sg.state === 'active');
  assert.ok(active && active.detour, 'no active detour for #' + item.number);
  return String(active.detour.text);
}

for (const [name, item] of [
  ['#25460 072 scanner claim', liveItem({ number: 25460, stage: 72 })],
  ['#25820 070 scanner presence', liveItem({ number: 25820, stage: 70, live_holder: { login: 'clubanderson', role: 'scanner', source: 'role-work-claim' } })],
  ['#25866 072 scanner presence', liveItem({ number: 25866, stage: 72 })],
  ['#25896 072 reviewer presence', liveItem({ number: 25896, stage: 72, live_holder: { login: 'clubanderson', role: 'reviewer', source: 'worker-presence' } })],
  ['#25842 070 scanner claim', liveItem({ number: 25842, stage: 70, live_holder: { login: 'clubanderson', role: 'scanner', source: 'role-work-claim' } })],
  ['#25815 072 scanner claim', liveItem({ number: 25815, stage: 72, live_holder: { login: 'clubanderson', role: 'scanner', source: 'role-work-claim' } })],
]) {
  test('live holder renders all three row elements as being worked: ' + name, () => {
    assert.equal(detourWord(item), 'Remediating', 'chevron/state word');
    assert.equal(chip.text(item), '', 'no waiting-on-author chip');
    assert.equal(chip.offered(item), false, 'no Adopt-now offer');
    const rendered = JSON.stringify(item) + detourWord(item) + chip.text(item);
    for (const word of ['Waiting for', 'Deferred', 'author-owned', 'waiting on']) {
      assert.ok(!rendered.includes(word), 'held row still carries ' + word);
    }
  });
}

test('no live holder keeps the waiting wording', () => {
  const item = liveItem({
    number: 25460, stage: 72, live_holder: null,
    code_activity: { head: 'f1cba43b98bc', state: 'waiting_owner', caption: 'Waiting for @clubanderson · fix owed', source: 'native-author-wait' },
    adoption: { author: 'clubanderson', due: true, blocked_by: 'author-is-person', text: 'author-owned — @clubanderson remains the owner; human availability is unknown' },
    presence: { login: 'clubanderson', state: 'unknown', kind: 'clanker', next: 'wait' },
  });
  assert.equal(detourWord(item), 'Waiting for @clubanderson · fix owed');
  assert.equal(chip.text(item), 'waiting on @clubanderson');
  assert.equal(chip.tip(item), 'author-owned — @clubanderson remains the owner; human availability is unknown');
});

test('an expired holder reverts to the waiting wording, not Remediating', () => {
  const item = liveItem({
    number: 25896, stage: 72, live_holder: null,
    code_activity: { head: 'f1cba43b98bc', state: 'waiting_owner', caption: 'Waiting for @clubanderson · fix owed', source: 'native-author-wait' },
    adoption: { author: 'clubanderson', due: true, blocked_by: 'author-is-person', text: 'author-owned — @clubanderson remains the owner; human availability is unknown' },
  });
  assert.notEqual(detourWord(item), 'Remediating');
  assert.equal(chip.text(item), 'waiting on @clubanderson');
});
