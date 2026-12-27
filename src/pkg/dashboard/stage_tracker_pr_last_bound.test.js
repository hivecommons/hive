// A tab left open must not keep the whole tracker item of every PR that ever
// merged (hivecommons/hive#27352). Runs the shipped tracker-merged.js.
// Run: node --test src/pkg/dashboard/stage_tracker_pr_last_bound.test.js
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const SRC = fs.readFileSync(path.join(__dirname, 'static-src', 'js', 'tracker-merged.js'), 'utf8');

function load() {
  const toasts = [];
  const ctx = vm.createContext({
    console, setTimeout: () => 0, clearTimeout: () => {},
    document: { addEventListener() {}, getElementById: () => null, querySelector: () => null, body: null, hidden: false },
    window: {}, localStorage: { getItem: () => '0', setItem() {} }, sessionStorage: { getItem: () => null, setItem() {} },
    STAGE_TRACKER_TERMINAL: 110, _stageTrackerMergeState: null, _stageTrackerZapped: {},
    stageTrackerSoundGate: () => false, showToast: text => { toasts.push(text); },
  });
  vm.runInContext(SRC, ctx);
  return { toasts, poll: d => ctx.stageTrackerNoteMerges(d), kept: () => Object.keys(ctx._stageTrackerPRLast).sort() };
}
const pr = (number, extra) => Object.assign({ repo: 'o/r', kind: 'pr', number, stage: 50, title: 'PR ' + number }, extra);
const fact = number => ({ repo: 'o/r', number });

test('merged PRs do not accumulate over a long-lived tab', () => {
  const tab = load();
  const ROUNDS = 200;
  for (let n = 1; n <= ROUNDS; n++) tab.poll({ items: [pr(n)], recently_merged: n > 1 ? [fact(n - 1)] : [] });
  assert.deepStrictEqual(tab.kept(), ['o/r/pr#' + ROUNDS]);
});

test('a merge fact that arrives after the row left still releases the item', () => {
  const tab = load();
  tab.poll({ items: [pr(1), pr(2)] });
  tab.poll({ items: [pr(2)] });
  assert.deepStrictEqual(tab.kept(), ['o/r/pr#1', 'o/r/pr#2']);
  tab.poll({ items: [pr(2)], recently_merged: [fact(1)] });
  assert.deepStrictEqual(tab.kept(), ['o/r/pr#2']);
});

test('a PR closed polls after it left the board still says why, once', () => {
  const tab = load();
  tab.poll({ items: [pr(1, { superseded_by: 9 }), pr(2)] });
  tab.poll({ items: [pr(2)] });
  tab.poll({ items: [pr(2)] });
  tab.poll({ items: [pr(2)], recently_closed: [fact(1)] });
  tab.poll({ items: [pr(2)], recently_closed: [fact(1)] });
  assert.deepStrictEqual(tab.toasts, ['#1 closed · superseded by #9']);
  assert.deepStrictEqual(tab.kept(), ['o/r/pr#2']);
});
