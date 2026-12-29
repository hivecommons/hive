// The early head comparison (hivecommons/hive#26250) on the page: a chip on the
// PR row from the server's one-line note ("overlaps #12, #15; in an overlap
// group of 3 PRs; merging #12 will require this PR to rebase"), and the
// measured line in Throughput. The helpers are lifted out of index.html so
// this runs against the shipped source.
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
const fn = name => pick(new RegExp('function ' + name + '\\([^)]*\\) \\{[\\s\\S]*?\\n    \\}\\n'), name);

const src = [
  "function esc(s) { return String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/\"/g, '&quot;'); }",
  "const NATIVE_QUEUE_SECOND_MS = 1000, NATIVE_QUEUE_MINUTE_S = 60;",
  pick(/const STAGE_TRACKER_HEAD_OVERLAP_CHIP_LEAD = '[^']*';/, 'STAGE_TRACKER_HEAD_OVERLAP_CHIP_LEAD'),
  fn('stageTrackerTrain'),
  fn('stageTrackerOverlap'),
  fn('stageTrackerOrdinal'),
  fn('stageTrackerTrainPlace'),
  fn('stageTrackerTrainOrdinalOfN'),
  fn('stageTrackerNativeAgeMs'),
  fn('stageTrackerNativeAge'),
  fn('stageTrackerHeadOverlap'),
  fn('stageTrackerHeadOverlapBadgeText'),
  fn('stageTrackerHeadOverlapTip'),
  fn('stageTrackerHeadOverlapBadgeHtml'),
].join('\n');

const api = new Function(src + '; return { headOverlap: stageTrackerHeadOverlap, badgeText: stageTrackerHeadOverlapBadgeText, tip: stageTrackerHeadOverlapTip, badgeHtml: stageTrackerHeadOverlapBadgeHtml };')();

// The row the issue describes: a PR still at CI whose head has been compared,
// riding no merge train and carrying no planner overlap hint.
const note = 'overlaps #12, #15; in an overlap group of 3 PRs; merging #12 will require this PR to rebase';
const seated = { repo: 'acme/widget', number: 16, kind: 'pr', stage: 50,
  head_overlap: { head: 'h16', with: [{ number: 12, level: 'same-lines' }, { number: 15, level: 'same-file' }], train: { id: 'v6#12', position: 2, size: 3 }, rebase_after: [12], note } };
const related = { repo: 'acme/widget', number: 17, kind: 'pr', stage: 40,
  head_overlap: { head: 'h17', with: [{ number: 12, level: 'same-file' }], note: 'overlaps #12' } };

test('a compared PR short of the merge queue wears the overlap group chip', () => {
  assert.ok(api.headOverlap(seated), 'the comparison is drawn');
  assert.strictEqual(api.badgeText(seated), 'overlap group · 3 PRs');
  assert.strictEqual(api.tip(seated), note);
  const badge = api.badgeHtml(seated);
  assert.match(badge, /class="ham-badge ham-badge-overlap"/);
  assert.match(badge, />overlap group · 3 PRs</);
  assert.match(badge, /title="overlaps #12, #15; in an overlap group of 3 PRs; merging #12 will require this PR to rebase"/);
});

test('a related PR no relation groups into a train yet names who it overlaps', () => {
  assert.strictEqual(api.badgeText(related), 'overlaps #12');
  // An older payload without the note still reads the parts.
  const bare = { kind: 'pr', number: 18, stage: 50, head_overlap: { with: [{ number: 2 }, { number: 3 }], train: { id: 'v6#2', position: 1, size: 2 } } };
  assert.strictEqual(api.badgeText(bare), 'overlap group · 2 PRs');
  assert.strictEqual(api.tip(bare), 'overlaps #2, #3; in an overlap group of 2 PRs');
});

test('the chip yields to the merge queue and to nothing compared', () => {
  const riding = Object.assign({}, seated, { merge_train: { id: 'v6#12', state: 'queued-behind', front: 12, position: 2, size: 3 } });
  assert.strictEqual(api.badgeText(riding), '', 'a PR riding a merge train has the queue\'s own words');
  assert.strictEqual(api.badgeHtml(riding), '');
  const hinted = Object.assign({}, seated, { head_overlap: undefined, overlap: { behind: 12, with: [12], files: ['a.go'] } });
  assert.strictEqual(api.badgeText(hinted), '');
  assert.strictEqual(api.badgeText({ kind: 'pr', number: 1, stage: 50 }), '');
  assert.strictEqual(api.badgeText({ kind: 'pr', number: 1, stage: 50, head_overlap: { with: [], note: 'no open pull request changes the same files' } }), '');
});

// The report block is gone from the monitor: the merge train header says which
// pull requests travel together. Its one measured line is in Throughput
// (hivecommons/hive#27841).
test('the overlap report is not on the page', () => {
  for (const gone of ['activity-monitor-head-trains', 'PR overlap report', 'stageTrackerHeadTrains']) assert.ok(!html.includes(gone), gone);
});

test('Throughput measures overlapping against solo pull requests, without a train or a front', () => {
  const measure = new Function(src + fn('prtOverlapHtml') + '; return prtOverlapHtml;')();
  const data = { head_overlap: { repos: [
    { repo: 'acme/widget', trains: [{ id: 'v6#12', members: [{ number: 12 }] }],
      merged_in_train: { merged: 361, heads_per_pr: 2.44, sibling_rebases: 7, minutes_first_head_to_merge: 41 }, merged_solo: { merged: 1, heads_per_pr: 1, sibling_rebases: 0, minutes_first_head_to_merge: 18 } },
    { repo: 'acme/other', merged_in_train: { merged: 0 }, merged_solo: { merged: 2, heads_per_pr: 1.5, sibling_rebases: 1, minutes_first_head_to_merge: 9 } }] } };
  const out = measure(data, '');
  assert.match(out, /Measured: overlapping and solo pull requests/);
  assert.match(out, /acme\/widget · overlapping: 361 PRs · 2\.4 heads per PR · 7 sibling rebases · 41 min from first head to merge — solo: 1 PR · 1 heads per PR · 0 sibling rebases · 18 min from first head to merge/);
  assert.match(out, /acme\/other · solo: 2 PRs · 1\.5 heads per PR · 1 sibling rebase · 9 min/);
  assert.ok(!/\b(train|front)\b/i.test(out), out);
  assert.ok(!measure(data, 'widget').includes('acme/other'), 'it follows the section\'s Repo');
  assert.strictEqual(measure({ head_overlap: { repos: [{ repo: 'acme/widget', trains: [{ id: 'v6#1' }] }] } }, ''), '', 'nothing measured, nothing drawn');
  assert.strictEqual(measure(null, ''), '');
});
