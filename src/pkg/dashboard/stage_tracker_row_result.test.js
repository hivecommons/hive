// One-line result of the last row action (hivecommons/hive#25432): for
// ten minutes after an action the row shows what happened and, when the
// block is still there, what is in the way; after that only the history
// badge remains. Lifted from the generated index.html like
// stage_tracker_acted.test.js.
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');
const renderSrc = fs.readFileSync(path.join(__dirname, 'static-src', 'js', 'tracker-row-render.js'), 'utf8');
const clockSrc = fs.readFileSync(path.join(__dirname, 'static-src', 'js', 'tracker-filter-render.js'), 'utf8');

function pick(re, what) {
  const m = html.match(re);
  assert.ok(m, what + ' not found in index.html');
  return m[0];
}

const src = [
  'const window = { _hiveUser: "maint-one" };',
  'const _stageTracker = { stages: [{ number: 85, short: "Merge gate" }, { number: 100, short: "Merged" }] };',
  'function esc(s) { return String(s).replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;"); }',
  'let decidingKeys = [];',
  'function stageTrackerItemKey(it) { return it.repo + "/" + it.kind + "#" + it.number; }',
  'function stageTrackerRowDeciding(key) { return decidingKeys.indexOf(key) >= 0; }',
  pick(/const STAGE_TRACKER_ADOPT_LABEL = [^\n]*\n/, 'STAGE_TRACKER_ADOPT_LABEL'),
  pick(/const STAGE_TRACKER_ACTED_LABELS = \{[\s\S]*?\n    \};\n/, 'STAGE_TRACKER_ACTED_LABELS'),
  pick(/const STAGE_TRACKER_ACTED_STATES = [^\n]*\n/, 'STAGE_TRACKER_ACTED_STATES'),
  pick(/const STAGE_TRACKER_ACTED_STUCK_DEFAULT_S = [^\n]*\n/, 'STAGE_TRACKER_ACTED_STUCK_DEFAULT_S'),
  pick(/function stageTrackerActedLabel\(action\) \{[^\n]*\n/, 'stageTrackerActedLabel'),
  pick(/function stageTrackerActedSource\(item\) \{[\s\S]*?\n    \}\n/, 'stageTrackerActedSource'),
  pick(/function stageTrackerActedState\(action, nowMs\) \{[\s\S]*?\n    \}\n/, 'stageTrackerActedState'),
  pick(/function stageTrackerActedOutcomeWords\(action\) \{[\s\S]*?\n    \}\n/, 'stageTrackerActedOutcomeWords'),
  pick(/function stageTrackerActedStageName\(n\) \{[\s\S]*?\n    \}\n/, 'stageTrackerActedStageName'),
  pick(/const STAGE_TRACKER_ACTED_PLAIN = \{[\s\S]*?\n    \};\n/, 'STAGE_TRACKER_ACTED_PLAIN'),
  pick(/function stageTrackerActedPlain\(text\) \{[\s\S]*?\n    \}\n/, 'stageTrackerActedPlain'),
  pick(/const STAGE_TRACKER_ROW_RESULT_WINDOW_MS = [^\n]*\n/, 'STAGE_TRACKER_ROW_RESULT_WINDOW_MS'),
  pick(/function stageTrackerRowResultHtml\(item, nowMs\) \{[\s\S]*?\n    \}\n/, 'stageTrackerRowResultHtml'),
  pick(/function stageTrackerRowResultStanding\(action, state\) \{[\s\S]*?\n    \}\n/, 'stageTrackerRowResultStanding'),
  pick(/function stageTrackerRowResultExpire\(root, nowMs\) \{[\s\S]*?\n    \}\n/, 'stageTrackerRowResultExpire'),
].join('\n');
const api = new Function(src + '; return { result: stageTrackerRowResultHtml, expire: stageTrackerRowResultExpire, setDeciding: k => { decidingKeys = k; } };')();

const NOW = Date.parse('2026-10-28T16:00:00Z');
const MIN = 60000;
function act(over) {
  return Object.assign({ action: 'approve', actor: 'maint-one', at: new Date(NOW - 5 * MIN).toISOString(), outcome: 'applied', stage_at: 85, state: 'waiting', stuck_after_seconds: 1800 }, over || {});
}
function row(over) {
  return Object.assign({ repo: 'hivecommons/hive', number: 42, kind: 'pr', stage: 85, modifiers: [], caption: 'waiting on merge gate', last_operator_action: act(), operator_action_count: 1 }, over || {});
}
const kindOf = h => (h.match(/data-ham-row-result="([^"]*)"/) || [])[1];
const textOf = h => h.replace(/<[^>]+>/g, '');

test('row result: fresh approve renders one line with kind, until and text', () => {
  assert.strictEqual(api.result(row(), NOW),
    '<p class="ham-row-result ham-row-result-waiting" data-ham-row-result="waiting" data-ham-row-result-until="' + (NOW + 5 * MIN) + '">✓ Approve · done · waiting for the hive to pick it up</p>');
  assert.strictEqual(textOf(api.result(row({ last_operator_action: act({ action: 'accept-triage', detail: 'unparked' }) }), NOW)),
    '✓ Accept triage · done — released to the hive · waiting for the hive to pick it up');
  assert.strictEqual(textOf(api.result(row({ last_operator_action: act({ progress: 'rebase-kicked' }) }), NOW)),
    '✓ Approve · done · waiting for the hive to pick it up · hive now: started the rebase');
});

test('row result: shown for ten minutes only', () => {
  assert.notStrictEqual(api.result(row({ last_operator_action: act({ at: new Date(NOW - (10 * MIN - 1000)).toISOString() }) }), NOW), '');
  assert.strictEqual(api.result(row({ last_operator_action: act({ at: new Date(NOW - 10 * MIN).toISOString() }) }), NOW), '');
  assert.strictEqual(api.result(row({ last_operator_action: act({ at: '' }) }), NOW), '');
});

test('row result: nothing without a recorded action or while this client is deciding', () => {
  assert.strictEqual(api.result(null, NOW), '');
  assert.strictEqual(api.result({ repo: 'r', number: 1, kind: 'pr', stage: 85 }, NOW), '');
  api.setDeciding(['hivecommons/hive/pr#42']);
  assert.strictEqual(api.result(row(), NOW), '');
  api.setDeciding([]);
  assert.notStrictEqual(api.result(row(), NOW), '');
});

test('row result: addressed says where the item is now; trailing ellipsis dropped from the label', () => {
  const h = api.result(row({ stage: 100, last_operator_action: act({ state: 'addressed' }) }), NOW);
  assert.strictEqual(kindOf(h), 'addressed');
  assert.strictEqual(textOf(h), '✓ Approve · done — now at Merged');
  assert.strictEqual(textOf(api.result(row({ stage: 100, last_operator_action: act({ action: 'merge-now', state: 'addressed', detail: 'merged' }) }), NOW)), '✓ Merge PR · done — now at Merged');
  assert.strictEqual(kindOf(api.result(row({ stage: 100, last_operator_action: act({ outcome: 'no-op', state: 'addressed' }) }), NOW)), 'addressed');
});

test('row result: an action that changed nothing says what is still in the way', () => {
  const h = api.result(row({ last_operator_action: act({ outcome: 'no-op', detail: 'already accepted' }) }), NOW);
  assert.strictEqual(kindOf(h), 'nochange');
  assert.strictEqual(textOf(h), 'Approve changed nothing — still in the way: waiting on merge gate');
  assert.strictEqual(textOf(api.result(row({ last_operator_action: act({ outcome: 'no-effect' }) }), NOW)), 'Approve changed nothing — still in the way: waiting on merge gate');
  assert.strictEqual(textOf(api.result(row({ caption: '', last_operator_action: act({ outcome: 'no-op' }) }), NOW)), 'Approve changed nothing');
});

test('row result: stuck (server-judged or aged here) says still at the stage and what is in the way', () => {
  const server = api.result(row({ last_operator_action: act({ state: 'stuck' }) }), NOW);
  assert.strictEqual(kindOf(server), 'stuck');
  assert.strictEqual(textOf(server), 'Approve · still at Merge gate — still in the way: waiting on merge gate');
  const aged = api.result(row({ last_operator_action: act({ stuck_after_seconds: 300, at: new Date(NOW - 6 * MIN).toISOString() }) }), NOW);
  assert.strictEqual(kindOf(aged), 'stuck');
  assert.strictEqual(textOf(api.result(row({ caption: '', last_operator_action: act({ state: 'stuck' }) }), NOW)), 'Approve · still at Merge gate');
});

test('row result: failed and blocked name the reason, without a check mark', () => {
  const failed = api.result(row({ last_operator_action: act({ outcome: 'failed', detail: 'github 502', state: 'failed' }) }), NOW);
  assert.strictEqual(kindOf(failed), 'failed');
  assert.strictEqual(textOf(failed), 'Approve failed — github 502');
  assert.strictEqual(textOf(api.result(row({ last_operator_action: act({ outcome: 'failed', state: 'failed' }) }), NOW)), 'Approve failed — try again, or act on GitHub');
  const blocked = api.result(row({ last_operator_action: act({ outcome: 'blocked', state: 'blocked', progress: 'head-not-pushable' }) }), NOW);
  assert.strictEqual(kindOf(blocked), 'blocked');
  assert.strictEqual(textOf(blocked), 'Approve blocked — the hive cannot push to this fork');
  assert.doesNotMatch(failed + blocked, /✓/);
});

test('row result: executing and pending say what the hive is doing', () => {
  assert.strictEqual(textOf(api.result(row({ last_operator_action: act({ action: 'adopt', outcome: 'executing', state: 'executing', progress: 'adopted as #15123' }) }), NOW)), '✓ Adopt now · adopted as #15123');
  assert.strictEqual(textOf(api.result(row({ last_operator_action: act({ action: 'adopt', outcome: 'executing', state: 'executing' }) }), NOW)), '✓ Adopt now · the hive is carrying it out…');
  assert.strictEqual(textOf(api.result(row({ last_operator_action: act({ action: 'let-hive-decide', outcome: 'pending', state: 'pending' }) }), NOW)), '✓ Let hive decide · the hive is deciding…');
  assert.strictEqual(textOf(api.result(row({ last_operator_action: act({ action: 'merge-now', outcome: 'pending', state: 'pending' }) }), NOW)), '✓ Merge PR · rebasing, then merging…');
});

test('row result: a decided row follows the decision effect like the badge', () => {
  const lhd = act({ action: 'let-hive-decide' });
  assert.strictEqual(textOf(api.result(row({ decided: { effect: 'landed' }, last_operator_action: lhd }), NOW)), '✓ Let hive decide · done — now at Merge gate');
  assert.strictEqual(kindOf(api.result(row({ decided: { effect: 'timed-out' }, last_operator_action: lhd }), NOW)), 'stuck');
  assert.strictEqual(kindOf(api.result(row({ decided: { effect: 'pending' }, last_operator_action: lhd }), NOW)), 'waiting');
});

test('row result: another operator is named; an issue row reads its single covering PR', () => {
  assert.strictEqual(textOf(api.result(row({ last_operator_action: act({ actor: 'someone-else' }) }), NOW)), '✓ Approve · done · waiting for the hive to pick it up (by @someone-else)');
  assert.strictEqual(textOf(api.result(row({ last_operator_action: act({ actor: '' }) }), NOW)), '✓ Approve · done · waiting for the hive to pick it up');
  const issue = { repo: 'hivecommons/hive', number: 7, kind: 'issue', stage: 85, caption: 'covered', linked_prs: [{ number: 42, stage: 85, caption: 'waiting on merge gate', last_operator_action: act({ outcome: 'no-op' }), operator_action_count: 1 }] };
  assert.strictEqual(textOf(api.result(issue, NOW)), 'Approve changed nothing — still in the way: waiting on merge gate');
});

test('row result: text is HTML-escaped', () => {
  const h = api.result(row({ caption: '<b>x</b>', last_operator_action: act({ outcome: 'no-op' }) }), NOW);
  assert.match(h, /still in the way: &lt;b&gt;x&lt;\/b&gt;<\/p>$/);
  assert.doesNotMatch(h, /<b>/);
});

test('row result expire: removes only lines whose window has passed', () => {
  const removed = [];
  const mk = until => ({ getAttribute: n => (n === 'data-ham-row-result-until' ? String(until) : null), remove() { removed.push(until); } });
  const els = [mk(NOW - 1), mk(NOW), mk(NOW + 1)];
  let sel = '';
  const root = { querySelectorAll(s) { sel = s; return els; } };
  assert.strictEqual(api.expire(root, NOW), 2);
  assert.strictEqual(sel, '.ham-row-result[data-ham-row-result-until]');
  assert.deepStrictEqual(removed, [NOW - 1, NOW]);
  assert.strictEqual(api.expire(null, NOW), 0);
});

test('row result wiring: rowTail leads with it, the clock expires it, the CSS ships', () => {
  assert.ok(renderSrc.includes("const rowTail = (typeof stageTrackerRowResultHtml === 'function' ? stageTrackerRowResultHtml(item, nowMs) : '')\n        + (typeof stageTrackerForgeWarningsHtml === 'function' ? stageTrackerForgeWarningsHtml(item) : '')\n        + humanNote\n"), 'rowTail must start with the row result');
  assert.ok(clockSrc.includes("    function stageTrackerTickClock() {\n      if (typeof stageTrackerRowResultExpire === 'function') stageTrackerRowResultExpire(document, Date.now());\n"), 'the tracker clock must expire row results first');
  assert.ok(html.includes('const STAGE_TRACKER_ROW_RESULT_WINDOW_MS = 10 * 60 * 1000;'), 'index.html regenerated with the window');
  assert.ok(html.includes('.ham-row-result { margin: 0; font-size: var(--fs-xs); color: var(--muted); overflow-wrap: anywhere; }'), 'index.html carries the row result CSS');
  assert.ok(html.includes("const rowTail = (typeof stageTrackerRowResultHtml === 'function'"), 'index.html regenerated with the rowTail change');
});

// hivecommons/hive#26254: a release to the fix queue says what became of it.
// The line no longer stops at "waiting for the hive to pick it up" once a
// relay took the item, and a release that produced nothing keeps its line,
// with what to press, past the ten-minute window.
function released(over) {
  return act(Object.assign({ action: 'release-queue', detail: 'released-to-queue', stage_at: 72 }, over || {}));
}

test('row result: a queued release names its place in the queue', () => {
  const html = api.result(row({ stage: 72, last_operator_action: released({ progress: 'in the fix queue with 2 ahead; no relay has taken it yet' }) }), NOW);
  assert.strictEqual(kindOf(html), 'waiting');
  assert.match(textOf(html), /waiting for the hive to pick it up · hive now: in the fix queue with 2 ahead; no relay has taken it yet$/);
});

test('row result: a release a relay is working reads as in progress, not waiting', () => {
  const html = api.result(row({ stage: 72, last_operator_action: released({ state: 'executing', progress: "@bee2's relay took it from the fix queue and is working on it (3 min so far)" }) }), NOW);
  assert.strictEqual(kindOf(html), 'executing');
  assert.strictEqual(textOf(html), "✓ Release to the fix queue · @bee2's relay took it from the fix queue and is working on it (3 min so far)");
  assert.doesNotMatch(textOf(html), /waiting for the hive to pick it up/);
});

test('row result: a release whose run pushed nothing stays on the row and says what to press', () => {
  const a = released({
    at: new Date(NOW - 300 * MIN).toISOString(), state: 'stuck',
    progress: "@bee2's relay took it and ended its run after 4 min; GitHub shows no commit from that run on the PR. Nothing is queued now",
    human: 'Press Adopt now: the hive opens its own PR carrying the author\'s commits and sign-off. Or release it again for another relay attempt.',
    progress_at: new Date(NOW - 296 * MIN).toISOString(),
  });
  const html = api.result(row({ stage: 72, last_operator_action: a }), NOW);
  assert.strictEqual(kindOf(html), 'stuck');
  assert.doesNotMatch(html, /data-ham-row-result-until/, 'a standing result must not be expired by the tracker clock');
  assert.ok(textOf(html).startsWith("Release to the fix queue · @bee2's relay took it"), textOf(html));
  assert.match(textOf(html), /Nothing is queued now\. Press Adopt now/);
  assert.doesNotMatch(textOf(html), /waiting for the hive to pick it up/);
});

test('row result: the window runs from progress_at when the hive reports later than the click', () => {
  const a = released({ at: new Date(NOW - 40 * MIN).toISOString(), state: 'addressed', progress: "@bee2's relay took it and pushed", progress_at: new Date(NOW - 2 * MIN).toISOString() });
  const html = api.result(row({ stage: 72, last_operator_action: a }), NOW);
  assert.notStrictEqual(html, '');
  assert.match(html, new RegExp('data-ham-row-result-until="' + (NOW + 8 * MIN) + '"'));
  // Without progress_at the same action is past its window.
  assert.strictEqual(api.result(row({ stage: 72, last_operator_action: released({ at: new Date(NOW - 40 * MIN).toISOString(), state: 'addressed' }) }), NOW), '');
});

test('row result: a stuck action other than a release still expires', () => {
  const a = act({ at: new Date(NOW - 45 * MIN).toISOString(), state: 'stuck', progress: 'something', human: 'do something' });
  assert.strictEqual(api.result(row({ last_operator_action: a }), NOW), '');
});
