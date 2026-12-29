// The early head comparison (hivecommons/hive#26250) reached the payload in
// #26266 but nothing drew it. #26260 draws it twice: a chip on the PR row
// from the server's one-line note ("overlaps #12, #15; position 2 of 3 in
// merge train v6#12; merging #12 will require this PR to rebase"), and the
// per-train rail from head_overlap.repos[].trains[] with the members in
// order, heads per member, the rebases a sibling's merge caused, the time
// since the first head, the consolidation signal and the merged_in_train /
// merged_solo comparison. The helpers are lifted out of index.html so this
// runs against the shipped source.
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
  pick(/const STAGE_TRACKER_OVERLAP_TITLE = '[^']*';/, 'STAGE_TRACKER_OVERLAP_TITLE'),
  pick(/const STAGE_TRACKER_OVERLAP_MERGED = '[^']*';/, 'STAGE_TRACKER_OVERLAP_MERGED'),
  pick(/const STAGE_TRACKER_OVERLAP_FILES = \d+;/, 'STAGE_TRACKER_OVERLAP_FILES'),
  fn('stageTrackerHeadTrainsFiles'),
  fn('stageTrackerHeadTrainsFilesHtml'),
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
  fn('stageTrackerHeadTrainsNum'),
  fn('stageTrackerHeadTrainsRepos'),
  fn('stageTrackerHeadTrainsMemberLine'),
  fn('stageTrackerHeadTrainsConsolidation'),
  fn('stageTrackerHeadTrainsOutcomes'),
  fn('stageTrackerHeadTrainsHtml'),
].join('\n');

const api = new Function(src + '; return { headOverlap: stageTrackerHeadOverlap, badgeText: stageTrackerHeadOverlapBadgeText, tip: stageTrackerHeadOverlapTip, badgeHtml: stageTrackerHeadOverlapBadgeHtml,'
  + ' trainsNum: stageTrackerHeadTrainsNum, trainsRepos: stageTrackerHeadTrainsRepos, memberLine: stageTrackerHeadTrainsMemberLine, consolidation: stageTrackerHeadTrainsConsolidation, outcomes: stageTrackerHeadTrainsOutcomes, rail: stageTrackerHeadTrainsHtml };')();

// The row the issue describes: a PR still at CI whose head has been compared,
// riding no merge train and carrying no planner overlap hint.
const note = 'overlaps #12, #15; position 2 of 3 in merge train v6#12; merging #12 will require this PR to rebase';
const seated = { repo: 'acme/widget', number: 16, kind: 'pr', stage: 50,
  head_overlap: { head: 'h16', with: [{ number: 12, level: 'same-lines' }, { number: 15, level: 'same-file' }], train: { id: 'v6#12', position: 2, size: 3 }, rebase_after: [12], note } };
const related = { repo: 'acme/widget', number: 17, kind: 'pr', stage: 40,
  head_overlap: { head: 'h17', with: [{ number: 12, level: 'same-file' }], note: 'overlaps #12' } };

test('a compared PR short of the merge queue wears the head train chip', () => {
  assert.ok(api.headOverlap(seated), 'the comparison is drawn');
  assert.strictEqual(api.badgeText(seated), 'head train · 2nd of 3');
  assert.strictEqual(api.tip(seated), note);
  const badge = api.badgeHtml(seated);
  assert.match(badge, /class="ham-badge ham-badge-overlap"/);
  assert.match(badge, />head train · 2nd of 3</);
  assert.match(badge, /title="Not in the merge queue yet: overlaps #12, #15; position 2 of 3 in merge train v6#12; merging #12 will require this PR to rebase"/);
});

test('a related PR no relation groups into a train yet names who it overlaps', () => {
  assert.strictEqual(api.badgeText(related), 'overlaps #12');
  // An older payload without the note still reads the parts.
  const bare = { kind: 'pr', number: 18, stage: 50, head_overlap: { with: [{ number: 2 }, { number: 3 }], train: { id: 'v6#2', position: 1, size: 2 } } };
  assert.strictEqual(api.badgeText(bare), 'head train · 1st of 2');
  assert.strictEqual(api.tip(bare), 'overlaps #2, #3; position 1 of 2 in merge train v6#2');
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

test('the rail draws the trains, their members and the merged comparison', () => {
  const nowMs = Date.parse('2026-12-22T12:00:00Z');
  const firstHeadAt = '2026-12-22T09:00:00Z';
  const data = { items: [
      { repo: 'acme/widget', number: 12, kind: 'pr', url: 'https://github.com/acme/widget/pull/12' },
      { repo: 'acme/widget', number: 15, kind: 'pr', url: 'https://github.com/acme/widget/pull/15' },
      { repo: 'acme/widget', number: 16, kind: 'pr', url: 'https://github.com/acme/widget/pull/16' },
    ],
    head_overlap: { repos: [
      { repo: 'acme/widget', compared: 5, pending: 2,
        trains: [
          { id: 'v6#12', base: 'v6', heads: 4, sibling_rebases: 2, first_head_at: firstHeadAt,
            members: [
              { number: 12, ready: true, priority: 1, heads: 2, sibling_rebases: 1, first_head_at: firstHeadAt },
              { number: 16, priority: 1, heads: 1, first_head_at: '2026-12-22T10:00:00Z' },
              { number: 15, heads: 1 },
            ],
            consolidation: { candidate: true, reasons: ['same-issue'], members: 3, files: 8, shared_files: 5, shared_file_share_pct: 62, pairs: 3, same_line_pairs: 2, same_issues: [45], same_author_kind: 'hive', trial_merge: 'not-run' } },
        ],
        merged_in_train: { merged: 5, heads_per_pr: 2.4, sibling_rebases: 7, minutes_first_head_to_merge: 41 },
        merged_solo: { merged: 9, heads_per_pr: 1.2, sibling_rebases: 0, minutes_first_head_to_merge: 18 } },
      { repo: 'acme/other', compared: 3, pending: 0, trains: [] },
    ] } };
  const out = api.rail(data, nowMs, '');
  assert.match(out, /PR overlap report/);
  assert.match(out, /1 train · 3 PRs overlap/);
  assert.match(out, /1 consolidation candidate/);
  assert.match(out, /5 merged with overlapping PRs/);
  // Members in merge order, the first linked to its row's PR. The rail's
  // member link opens externally like every other PR link on the board
  // (target="_blank" rel="noopener", tracker-native-queue.js).
  assert.match(out, /<a href="https:\/\/github.com\/acme\/widget\/pull\/12" target="_blank" rel="noopener">#12<\/a>/);
  assert.match(out, /ready · priority · 2 heads · 1 rebase after a sibling merged/);
  // Each member's own facts follow its link in the meta span.
  assert.match(out, /#16<\/a><\/span><span class="ham-merged-meta">priority · 1 head/);
  assert.match(out, /#15<\/a><\/span><span class="ham-merged-meta">1 head</);
  // Train totals: heads, sibling rebases, time since the first head.
  assert.match(out, /4 heads · 2 rebases after a sibling merged · first head 180m ago/);
  // The consolidation signal, and the merged comparison behind the buzzsaw
  // numbers the trains exist to cut.
  assert.match(out, /consolidation candidate: same issue #45 · same author kind hive · 62% of files shared \(5 of 8\) · 2 of 3 pairs change the same lines/);
  assert.match(out, /merged with overlapping PRs: 5 PRs · 2\.4 heads\/PR · 7 sibling rebases · 41m first head→merge — solo: 9 PRs · 1\.2 heads\/PR · 18m first head→merge/);
  assert.match(out, /acme\/widget · 2 heads not compared yet/);
});

test('the rail hides without trains and follows the repo filter', () => {
  assert.strictEqual(api.rail({}, 0, ''), '');
  assert.strictEqual(api.rail({ head_overlap: { repos: [{ repo: 'acme/widget', trains: [] }] } }, 0, ''), '');
  assert.strictEqual(api.rail(null, 0, ''), '');
  const data = { head_overlap: { repos: [{ repo: 'acme/widget', trains: [{ id: 'v6#1', base: 'v6', members: [{ number: 1 }, { number: 2 }] }] }, { repo: 'acme/other', trains: [{ id: 'v6#3', base: 'v6', members: [{ number: 3 }, { number: 4 }] }] }] } };
  assert.match(api.rail(data, 0, 'widget'), /v6#1/);
  assert.ok(!api.rail(data, 0, 'widget').includes('v6#3'), 'a filtered-out repo draws no trains');
  assert.match(api.rail(data, 0, 'acme/widget'), /v6#1/);
  assert.match(api.rail(data, 0, ''), /v6#3/);
});

test('the outcomes line drops empty halves and keeps one decimal', () => {
  assert.strictEqual(api.trainsNum(2.44), '2.4');
  assert.strictEqual(api.trainsNum(undefined), '0');
  assert.strictEqual(api.outcomes({ merged_in_train: { merged: 1, heads_per_pr: 1, minutes_first_head_to_merge: 5 } }), 'merged with overlapping PRs: 1 PR · 1 heads/PR · 5m first head→merge');
  assert.strictEqual(api.outcomes({ merged_solo: { merged: 2, heads_per_pr: 1.5, minutes_first_head_to_merge: 9 } }), 'solo: 2 PRs · 1.5 heads/PR · 9m first head→merge');
  assert.strictEqual(api.outcomes({}), '');
});
