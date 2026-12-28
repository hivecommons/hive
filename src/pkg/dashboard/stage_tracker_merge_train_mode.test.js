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

function load(modes) {
  const ctx = { esc, Map, Set, JSON, console };
  vm.createContext(ctx);
  vm.runInContext(fs.readFileSync(path.join(__dirname, 'static-src/js/tracker-preparation.js'), 'utf8'), ctx);
  vm.runInContext('_stageTrackerMergeTrainModes = ' + JSON.stringify(modes || []), ctx);
  return ctx;
}
const plain = v => JSON.parse(JSON.stringify(v));

const BATCH = { repo: 'acme/api', base_ref: 'v6', mode: 'batch', text: 'tested together on a temporary branch · batch of 2 · testing #7 + #8', train_pr: 90, members: [7, 8], batch_size: 2, url: 'https://github.com/acme/api/pull/90' };

test('a base the payload does not name, or names as one at a time, reads one at a time with its count and front', () => {
  const rest = '8 PRs · front #7';
  assert.deepEqual(plain(load().stageTrackerMergeTrainHead('acme/api', 'v6', rest)), { text: 'Merge train · one at a time · 8 PRs · front #7', link: NO_LINK });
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
    { text: 'Merge train · tested together on a temporary branch · no batch under test now · 3 PRs · front #7', link: NO_LINK });
  const unsafe = load([Object.assign({}, BATCH, { url: 'javascript:alert(1)' })]);
  assert.equal(unsafe.stageTrackerMergeTrainHead('acme/api', 'v6', NO_LINK).link, NO_LINK);
});
