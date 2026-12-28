// The merge train header always says how the train merges
// (hivecommons/hive#27656): "one at a time", or "tested together on a
// temporary branch" with the batch under test and a link to the train pull
// request where the combined CI run reports. The words are the server's
// (merge_train_modes[].text), resolved from the merge engine.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const esc = v => String(v == null ? '' : v).replace(/[&<>"']/g, ch => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[ch]));
const NO_LINK = '';

// The dashboard's own renderer, stubbed: what it was asked to draw is the test.
const drawn = [];
function renderSparkline(el, values, opts) {
  drawn.push({ el, values: Array.from(values), opts: JSON.parse(JSON.stringify(opts)) });
  return '<svg data-points="' + values.join(',') + '"></svg>';
}

function load(modes, noRenderer) {
  const ctx = { esc, Map, Set, JSON, console, Number };
  if (!noRenderer) ctx.renderSparkline = renderSparkline;
  vm.createContext(ctx);
  vm.runInContext(fs.readFileSync(path.join(__dirname, 'static-src/js/tracker-preparation.js'), 'utf8'), ctx);
  vm.runInContext('_stageTrackerMergeTrainModes = ' + JSON.stringify(modes || []), ctx);
  return ctx;
}
const plain = v => JSON.parse(JSON.stringify(v));

// The box the header reserves before the engine has sampled the base: the
// same two fixed-size spans as with data, empty and hidden from a reader.
const EMPTY_SPARK = '<span class="ham-train-spark" aria-hidden="true"></span><span class="ham-train-trend" aria-hidden="true"></span>';
const HISTORY = { window_s: 86400, step_s: 1200, n: [-1, -1, 2, 2, 11, 5, 7], now: 7, min: 2, max: 11, trend: 'rising', merged: 12,
  alt: 'Train length over 24h: now 7, min 2, max 11, rising', title: 'Train length over 24h: now 7, min 2, max 11, rising · 12 merged in acme/api in that time' };

const BATCH = { repo: 'acme/api', base_ref: 'v6', mode: 'batch', text: 'tested together on a temporary branch · batch of 2 · testing #7 + #8', train_pr: 90, members: [7, 8], batch_size: 2, url: 'https://github.com/acme/api/pull/90' };

test('a base the payload does not name, or names as one at a time, reads one at a time with its count and front', () => {
  const rest = '8 PRs · front #7';
  assert.deepEqual(plain(load().stageTrackerMergeTrainHead('acme/api', 'v6', rest)), { text: 'Merge train · one at a time · 8 PRs · front #7', link: NO_LINK, spark: EMPTY_SPARK });
  const named = load([{ repo: 'acme/api', base_ref: 'v6', mode: 'one-at-a-time', text: 'one at a time' }]);
  assert.equal(named.stageTrackerMergeTrainHead('ACME/api', 'v6', rest).text, 'Merge train · one at a time · 8 PRs · front #7');
});

test('a batch under test names its members and links the train pull request, and only for its own base', () => {
  const app = load([BATCH]);
  const head = app.stageTrackerMergeTrainHead('acme/api', 'v6', '8 PRs · front #7');
  assert.equal(head.text, 'Merge train · tested together on a temporary branch · batch of 2 · testing #7 + #8');
  assert.match(head.link, /<a class="ham-train-link" href="https:\/\/github\.com\/acme\/api\/pull\/90"[^>]*>combined CI run<\/a>/);
  assert.equal(app.stageTrackerMergeTrainHead('acme/api', 'v5', '2 PRs · front #3').text, 'Merge train · one at a time · 2 PRs · front #3');
});

test('a base served by train pull requests with no batch open says so and keeps its count; a link that is not https is not drawn', () => {
  const waiting = load([{ repo: 'acme/api', base_ref: 'v6', mode: 'batch-waiting', text: 'tested together on a temporary branch · no batch under test now', batch_size: 2 }]);
  assert.deepEqual(plain(waiting.stageTrackerMergeTrainHead('acme/api', 'v6', '3 PRs · front #7')),
    { text: 'Merge train · tested together on a temporary branch · no batch under test now · 3 PRs · front #7', link: NO_LINK, spark: EMPTY_SPARK });
  const unsafe = load([Object.assign({}, BATCH, { url: 'javascript:alert(1)' })]);
  assert.equal(unsafe.stageTrackerMergeTrainHead('acme/api', 'v6', NO_LINK).link, NO_LINK);
});

test('the header draws the length sparkline in a fixed-size box, with the words beside it and the server alt as its text alternative', () => {
  drawn.length = 0;
  const app = load([{ repo: 'acme/api', base_ref: 'v6', mode: 'one-at-a-time', text: 'one at a time', history: HISTORY }]);
  const head = app.stageTrackerMergeTrainHead('acme/api', 'v6', '7 PRs · front #7');
  assert.equal(head.text, 'Merge train · one at a time · 7 PRs · front #7');
  assert.equal(drawn.length, 1);
  assert.deepEqual(drawn[0].values, [2, 2, 11, 5, 7], 'steps with no sample are not drawn as zero');
  assert.equal(drawn[0].el, null);
  assert.equal(drawn[0].opts.width, 72);
  assert.equal(drawn[0].opts.height, 14);
  assert.equal(drawn[0].opts.min, 0);
  assert.equal(drawn[0].opts.ariaLabel, HISTORY.alt);
  assert.equal(drawn[0].opts.wrapper, false);
  assert.match(head.spark, /^<span class="ham-train-spark" title="Train length over 24h: now 7, min 2, max 11, rising · 12 merged in acme\/api in that time"><svg data-points="2,2,11,5,7"><\/svg><\/span>/);
  assert.match(head.spark, /<span class="ham-train-trend" aria-label="Train length over 24h: now 7, min 2, max 11, rising">↑ rising<\/span>$/);
  const word = trend => load([{ repo: 'acme/api', base_ref: 'v6', mode: 'one-at-a-time', text: 'one at a time', history: Object.assign({}, HISTORY, { trend }) }])
    .stageTrackerMergeTrainHead('acme/api', 'v6', NO_LINK).spark.match(/ham-train-trend[^>]*>([^<]*)</)[1];
  assert.deepEqual(['rising', 'falling', 'flat', 'sideways'].map(word), ['↑ rising', '↓ falling', '→ flat', NO_LINK]);
});

test('the box is the same two spans with no history, with only empty steps, and without the renderer: the header never changes size', () => {
  const spans = html => (html.match(/<span class="ham-train-(spark|trend)"/g) || []).length;
  const none = load([{ repo: 'acme/api', base_ref: 'v6', mode: 'one-at-a-time', text: 'one at a time' }]).stageTrackerMergeTrainHead('acme/api', 'v6', NO_LINK).spark;
  assert.equal(none, EMPTY_SPARK);
  const gaps = load([{ repo: 'acme/api', base_ref: 'v6', mode: 'one-at-a-time', text: 'one at a time', history: { n: [-1, -1], trend: 'flat' } }]).stageTrackerMergeTrainHead('acme/api', 'v6', NO_LINK).spark;
  assert.equal(gaps, EMPTY_SPARK);
  const bare = load([{ repo: 'acme/api', base_ref: 'v6', mode: 'one-at-a-time', text: 'one at a time', history: HISTORY }], true).stageTrackerMergeTrainHead('acme/api', 'v6', NO_LINK).spark;
  assert.equal(spans(bare), 2);
  assert.doesNotMatch(bare, /<svg/);
  assert.match(bare, /↑ rising/, 'the trend word stands without the chart');
  assert.equal(spans(load([BATCH]).stageTrackerMergeTrainHead('acme/api', 'v6', NO_LINK).spark), 2);
});
