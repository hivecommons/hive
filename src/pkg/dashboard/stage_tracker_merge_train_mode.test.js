// The merge train header always says how the train merges
// (hivecommons/hive#27656): "one at a time", or "tested together on a
// temporary branch" with the batch under test and a link to the train pull
// request where the combined CI run reports. It ends in a fixed-size
// sparkline of the train's length, and its pill is a button whose popover
// lists the files more than one pull request of the train changes. The words
// are the server's (merge_train_modes[]), resolved from the merge engine.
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
const one = extra => Object.assign({ repo: 'acme/api', base_ref: 'v6', mode: 'one-at-a-time', text: 'one at a time' }, extra);
const head = (modes, rest, noRenderer) => load(modes, noRenderer).stageTrackerMergeTrainHead('acme/api', 'v6', rest == null ? NO_LINK : rest);

// The box the header reserves before the engine has sampled the base: the
// same two fixed-size spans as with data, empty and hidden from a reader.
const EMPTY_SPARK = '<span class="ham-train-spark" aria-hidden="true"></span><span class="ham-train-trend" aria-hidden="true"></span>';
const HISTORY = { window_s: 86400, step_s: 1200, n: [-1, -1, 2, 2, 11, 5, 7], now: 7, min: 2, max: 11, trend: 'rising', merged: 12,
  alt: 'Merge queue length over 24h: now 7, min 2, max 11, rising', title: 'Merge queue length over 24h: now 7, min 2, max 11, rising · 12 merged in acme/api in that time' };
const OVERLAP = { members: 8, total: 2, files: [
  { path: 'src/pkg/dashboard/stage_tracker_consistency.go', prs: [27606, 27637, 27640] },
  { path: 'src/pkg/<odd>&name.js', prs: [27606, 27637] },
] };
const BATCH = { repo: 'acme/api', base_ref: 'v6', mode: 'batch', text: 'tested together on a temporary branch · batch of 2 · testing #7 + #8', train_pr: 90, members: [7, 8], batch_size: 2, url: 'https://github.com/acme/api/pull/90' };

test('a base the payload does not name, or names as one at a time, reads one at a time with its count and front', () => {
  const rest = '8 PRs · front #7';
  const unnamed = head([], rest);
  assert.equal(unnamed.text, 'Merge queue · one at a time · 8 PRs · front #7');
  assert.equal(unnamed.link, NO_LINK);
  assert.equal(unnamed.spark, EMPTY_SPARK);
  assert.equal(unnamed.key, 'acme/api|v6');
  assert.equal(load([one()]).stageTrackerMergeTrainHead('ACME/api', 'v6', rest).text, 'Merge queue · one at a time · 8 PRs · front #7');
});

test('a batch under test names its members and links the train pull request, and only for its own base', () => {
  const app = load([BATCH]);
  const batch = app.stageTrackerMergeTrainHead('acme/api', 'v6', '8 PRs · front #7');
  assert.equal(batch.text, 'Merge train · tested together on a temporary branch · batch of 2 · testing #7 + #8');
  assert.match(batch.link, /<a class="ham-train-link" href="https:\/\/github\.com\/acme\/api\/pull\/90"[^>]*>combined CI run<\/a>/);
  assert.equal(app.stageTrackerMergeTrainHead('acme/api', 'v5', '2 PRs · front #3').text, 'Merge queue · one at a time · 2 PRs · front #3');
});

test('a base served by train pull requests with no batch open says so and keeps its count; a link that is not https is not drawn', () => {
  const waiting = head([{ repo: 'acme/api', base_ref: 'v6', mode: 'batch-waiting', text: 'tested together on a temporary branch · no batch under test now', batch_size: 2 }], '3 PRs · front #7');
  assert.equal(waiting.text, 'Merge train · tested together on a temporary branch · no batch under test now · 3 PRs · front #7');
  assert.equal(waiting.link, NO_LINK);
  assert.equal(head([Object.assign({}, BATCH, { url: 'javascript:alert(1)' })]).link, NO_LINK);
});

test('the header draws the length sparkline in a fixed-size box with the trend as a word; the box has no hover of its own', () => {
  drawn.length = 0;
  const h = head([one({ history: HISTORY })], '7 PRs · front #7');
  assert.equal(h.text, 'Merge queue · one at a time · 7 PRs · front #7');
  assert.equal(drawn.length, 1);
  assert.deepEqual(drawn[0].values, [2, 2, 11, 5, 7], 'steps with no sample are not drawn as zero');
  assert.equal(drawn[0].el, null);
  assert.equal(drawn[0].opts.width, 72);
  assert.equal(drawn[0].opts.height, 14);
  assert.equal(drawn[0].opts.min, 0);
  assert.equal(drawn[0].opts.ariaLabel, HISTORY.alt);
  assert.equal(drawn[0].opts.wrapper, false);
  assert.equal(h.spark, '<span class="ham-train-spark" aria-hidden="true"><svg data-points="2,2,11,5,7"></svg></span><span class="ham-train-trend" aria-hidden="true">↑ rising</span>');
  assert.doesNotMatch(h.spark, /title=/, 'the popover carries the summary, so two hovers never fight on one pill');
  const word = trend => head([one({ history: Object.assign({}, HISTORY, { trend }) })]).spark.match(/ham-train-trend[^>]*>([^<]*)</)[1];
  assert.deepEqual(['rising', 'falling', 'flat', 'sideways'].map(word), ['↑ rising', '↓ falling', '→ flat', NO_LINK]);
});

test('the box is the same two spans with no history, with only empty steps, and without the renderer: the header never changes size', () => {
  const spans = html => (html.match(/<span class="ham-train-(spark|trend)"/g) || []).length;
  assert.equal(head([one()]).spark, EMPTY_SPARK);
  assert.equal(head([one({ history: { n: [-1, -1], trend: 'flat' } })]).spark, EMPTY_SPARK);
  const bare = head([one({ history: HISTORY })], NO_LINK, true).spark;
  assert.equal(spans(bare), 2);
  assert.doesNotMatch(bare, /<svg/);
  assert.match(bare, /↑ rising/, 'the trend word stands without the chart');
  assert.equal(spans(head([BATCH]).spark), 2);
});

test('the pill is a button that owns the popover, labelled with the mode, the size, the shared files and the length; the batch link sits outside it', () => {
  const app = load([one({ history: HISTORY, overlap: OVERLAP })]);
  const h = app.stageTrackerMergeTrainHead('acme/api', 'v6', '8 PRs · front #7');
  assert.equal(h.label, 'Merge queue, one at a time, 8 pull requests, 2 files changed by more than one pull request, Merge queue length over 24h: now 7, min 2, max 11, rising');
  const pill = app.stageTrackerMergeTrainPillHtml(h, '<svg class="icon"></svg>');
  assert.match(pill, /^<button type="button" class="ham-train-chip ham-train-pop-trigger" data-ham-train-pop="acme\/api\|v6" data-stop="1" aria-haspopup="dialog" aria-expanded="false" aria-label="Merge queue, one at a time, 8 pull requests, 2 files changed by more than one pull request, [^"]*">/);
  assert.match(pill, /<svg class="icon"><\/svg> Merge queue · one at a time · 8 PRs · front #7<span class="ham-train-spark"/);
  assert.match(pill, /<\/button>$/);
  // Without the overlap list the label is the header's own words.
  assert.equal(head([one()], '8 PRs · front #7').label, 'Merge queue, one at a time, 8 PRs, front #7');
  const batch = load([BATCH]);
  const batchPill = batch.stageTrackerMergeTrainPillHtml(batch.stageTrackerMergeTrainHead('acme/api', 'v6', NO_LINK), NO_LINK);
  assert.match(batchPill, /<\/button> <a class="ham-train-link"/, 'a link cannot sit inside a button');
});

test('the popover leads with the length summary and lists each shared file on its own line with its pull requests, escaped', () => {
  const html = load().stageTrackerMergeTrainPopHtml(one({ history: HISTORY, overlap: OVERLAP }));
  assert.match(html, /^<div class="ham-train-pop" role="dialog" aria-label="[^"]+" tabindex="-1">/);
  assert.match(html, /<div class="ham-train-pop-length">Merge queue length over 24h: now 7, min 2, max 11, rising · 12 merged in acme\/api in that time<\/div><div class="ham-train-pop-head">Files changed by more than one PR in this group \(2\)<\/div>/);
  const rows = html.match(/<li>.*?<\/li>/g);
  assert.deepEqual(rows, [
    '<li><code class="ham-train-pop-path">src/pkg/dashboard/stage_tracker_consistency.go</code><span class="ham-train-pop-prs">#27606 #27637 #27640</span></li>',
    '<li><code class="ham-train-pop-path">src/pkg/&lt;odd&gt;&amp;name.js</code><span class="ham-train-pop-prs">#27606 #27637</span></li>',
  ]);
  assert.doesNotMatch(html, /and \d+ more|not read yet/);
});

test('the popover says when nothing is shared, caps a long list with "and N more", names unread file lists, and does not claim "none" without data', () => {
  const app = load();
  const none = app.stageTrackerMergeTrainPopHtml(one({ overlap: { members: 3, total: 0, files: [] } }));
  assert.match(none, /Files changed by more than one PR in this group \(0\)<\/div><div class="ham-train-pop-none">These pull requests share no files\.<\/div>/);
  assert.doesNotMatch(none, /<ul|ham-train-pop-length/);
  const CAP = 30;
  const many = Array.from({ length: CAP + 5 }, (_, i) => ({ path: 'src/f' + i + '.go', prs: [1, 2] }));
  const long = app.stageTrackerMergeTrainPopHtml(one({ overlap: { members: 4, unread: [{ pr: 9, why: 'GitHub answered <404>' }], total: CAP + 12, files: many } }));
  assert.equal((long.match(/<li>/g) || []).length, CAP);
  assert.match(long, /in this group \(42 known\)/);
  assert.match(long, /<div class="ham-train-pop-more">and 12 more<\/div>/);
  assert.match(long, /Files of #9 not known: GitHub answered &lt;404&gt;\./);
  // An unread member never lets the popover say that nothing is shared.
  const unread = (members, list) => app.stageTrackerMergeTrainPopHtml(one({ overlap: { members, total: 0, files: [], unread: list } }));
  assert.match(unread(3, [{ pr: 9, why: 'its file list is being read now' }]), /The other 2 pull requests share no files\.<\/div><div class="ham-train-pop-more">Files of #9 not known: its file list is being read now\./);
  assert.doesNotMatch(unread(2, [{ pr: 9, why: 'x' }]), /share no files/);
  const unknown = app.stageTrackerMergeTrainPopHtml(one({ history: HISTORY }));
  assert.match(unknown, /ham-train-pop-length/);
  assert.match(unknown, /come with the next refresh/);
  assert.doesNotMatch(unknown, /share no files/);
  assert.match(app.stageTrackerMergeTrainPopHtml(null), /come with the next refresh/);
});

test('each group has its own popover: the base\'s line, and every train of overlapping pull requests on it', () => {
  const app = load([one({ overlap: OVERLAP, trains: [{ id: 'v6#3', overlap: { members: 2, prs: [3, 4], total: 1, files: [{ path: 'only/train.go', prs: [3, 4] }] } }] })]);
  const h = app.stageTrackerMergeTrainHead('acme/api', 'v6', '2 PRs · front #3', 'v6#3');
  assert.equal(h.key, 'acme/api|v6|v6#3');
  const found = app.stageTrackerMergeTrainByKey(h.key);
  const html = app.stageTrackerMergeTrainPopHtml(found.m, found.train);
  assert.match(html, /only\/train\.go<\/code><span class="ham-train-pop-prs">#3 #4</);
  assert.doesNotMatch(html, /stage_tracker_consistency/);
  const line = app.stageTrackerMergeTrainByKey('acme/api|v6');
  assert.match(app.stageTrackerMergeTrainPopHtml(line.m, line.train), /stage_tracker_consistency/);
  assert.equal(app.stageTrackerMergeTrainByKey('acme/api|v5').m, null);
  assert.equal(app.stageTrackerTrainBase({ kind: 'issue' }, 'release/1#3'), 'release/1');
});

// Two pairs that share files and three pull requests that share none
// (hivecommons/hive#28277): the line is no train of seven.
const WAITING = { prs: 7, refreshing: [2, 5, 6], slots: 6, alone: [5, 6, 7], trains: [
  { prs: [2, 1], total: 4, files: [{ path: 'src/a.go', prs: [1, 2] }] }, { prs: [3, 4], total: 1, files: [{ path: 'src/c.go', prs: [3, 4] }] }] };

test('the line header counts what waits, what refreshes and the real trains; only a train of shared files is called one', () => {
  const app = load([one({ waiting: WAITING, history: HISTORY, overlap: OVERLAP, trains: [{ id: 'v6#3', overlap: { members: 2, prs: [3, 4], total: 1, files: [] } }] })]);
  const h = app.stageTrackerMergeTrainHead('acme/api', 'v6', '5 PRs · #2 re-checked before it merges · next #5');
  assert.equal(h.text, 'Merge queue · 7 PRs waiting to merge · 3 of 6 refreshing · 2 groups share files (2, 2)');
  assert.equal(h.label, 'Merge queue, 7 PRs waiting to merge, 3 of 6 refreshing, 2 groups share files (2, 2), ' + HISTORY.alt);
  assert.equal(app.stageTrackerMergeTrainHead('acme/api', 'v6', '2 PRs · front #3', 'v6#3').text, 'Merge queue · one at a time · 2 PRs · front #3');
  const words = w => head([one({ waiting: Object.assign({}, WAITING, w) })]).text;
  assert.equal(words({ trains: [], refreshing: [], slots: 0 }), 'Merge queue · 7 PRs waiting to merge · 0 refreshing · no groups share files');
  assert.equal(words({ trains: [WAITING.trains[0]], unread: [{ pr: 9, why: 'x' }] }), 'Merge queue · 7 PRs waiting to merge · 3 of 6 refreshing · 1 group shares files known (2)');
});

test('the line hover lists the shared files under each train and the independent pull requests apart', () => {
  const html = load().stageTrackerMergeTrainPopHtml(one({ waiting: Object.assign({}, WAITING, { unread: [{ pr: 9, why: 'GitHub answered <404>' }] }), overlap: OVERLAP }));
  const text = html.replace(/<[^>]+>/g, '|').replace(/\|+/g, '|');
  assert.equal(text, '|Refreshing on the new base now: #2 #5 #6|Group of 2: #2 #1 · 4 shared files|src/a.go|#1 #2|and 3 more|Group of 2: #3 #4 · 1 shared file|src/c.go|#3 #4|'
    + 'In no group, no shared files (3)|#5 #6 #7|Files of #9 not known: GitHub answered &lt;404&gt;.|');
});

test('a batch under test is described as one, with its members, on the line and not on a train it takes nobody from', () => {
  const train = (id, prs) => ({ id, overlap: { members: 2, prs, total: 1, files: [] } });
  const app = load([Object.assign({}, BATCH, { waiting: WAITING, trains: [train('v6#3', [3, 4]), train('v6#7', [7, 8])] })]);
  const line = app.stageTrackerMergeTrainHead('acme/api', 'v6', '5 PRs · front #7');
  assert.equal(line.text, 'Merge train · tested together on a temporary branch · batch of 2 · testing #7 + #8 · 7 PRs waiting to merge · 3 of 6 refreshing · 2 trains (2, 2)');
  assert.match(line.link, /combined CI run/);
  const found = app.stageTrackerMergeTrainByKey(line.key);
  assert.match(app.stageTrackerMergeTrainPopHtml(found.m, found.train), /Tested together now: #7 #8</);
  const other = app.stageTrackerMergeTrainHead('acme/api', 'v6', '2 PRs · front #3', 'v6#3');
  assert.equal(other.text, 'Merge train · one at a time · 2 PRs · front #3');
  assert.equal(other.link, NO_LINK);
  assert.match(app.stageTrackerMergeTrainHead('acme/api', 'v6', '2 PRs · front #7', 'v6#7').text, /testing #7 \+ #8$/);
});

// hivecommons/hive#28786: with merge trains off, no word the header says may
// contain "train" — the groups are groups of pull requests that share files,
// and no combined branch exists to look for. The words checked are the ones a
// reader sees or hears: the header's text, its label, and its popover's text
// (markup stripped, so a class name like ham-train-chip is not "a word").
test('with trains off, no word of the header or its popover contains "train"', () => {
  const m = one({ waiting: WAITING, history: HISTORY, overlap: OVERLAP, trains: [{ id: 'v6#3', overlap: { members: 2, prs: [3, 4], total: 1, files: [] } }] });
  const app = load([m]);
  const line = app.stageTrackerMergeTrainHead('acme/api', 'v6', '5 PRs · front #2');
  const group = app.stageTrackerMergeTrainHead('acme/api', 'v6', '2 PRs · front #3', 'v6#3');
  const byKey = app.stageTrackerMergeTrainByKey(group.key);
  const plain = html => String(html).replace(/<[^>]+>/g, ' ');
  for (const words of [line.text, line.label, group.text, group.label,
    plain(app.stageTrackerMergeTrainPillHtml(line, '<svg class="icon"></svg>')),
    plain(app.stageTrackerMergeTrainPopHtml(m)),
    plain(app.stageTrackerMergeTrainPopHtml(byKey.m, byKey.train)),
    plain(app.stageTrackerMergeTrainSparkHtml(m))]) {
    assert.doesNotMatch(words, /train/i, JSON.stringify(words));
  }
});

// hivecommons/hive#28786: with trains on and a batch under test, the combined
// change request is a row of its own under the header, linked and naming the
// members it is testing — not only the header's "combined CI run" link.
test('with trains on and a train open, the combined change request is drawn as its own row', () => {
  const app = load([BATCH]);
  const row = app.stageTrackerCombinedRowHtml(BATCH);
  assert.match(row, /^<div class="ham-train-head ham-train-combined" role="row">/);
  assert.match(row, /href="https:\/\/github\.com\/acme\/api\/pull\/90"/);
  assert.equal((row.match(/<a class="ham-train-link"[^>]*>Combined change request #90 · testing #7 \+ #8<\/a>/) || []).length, 1);
  assert.equal(app.stageTrackerCombinedRowHtml(one()), NO_LINK, 'trains off draws no combined row');
  assert.equal(app.stageTrackerCombinedRowHtml(Object.assign({}, BATCH, { url: 'javascript:alert(1)' })), NO_LINK, 'a link that is not https is not drawn');
  const waiting = Object.assign({}, BATCH, { mode: 'batch-waiting', train_pr: 0 });
  assert.equal(app.stageTrackerCombinedRowHtml(waiting), NO_LINK, 'no batch under test draws no combined row');
});

// The popover is fixed to the viewport and appended to the body, so it
// changes neither the header's size nor the page's scroll position; it
// closes on Escape, on a scroll outside it, on a resize and on a press away,
// and a scroll inside its own list keeps it open.
test('the popover opens under its pill without scrolling the page and closes on Escape, an outside scroll, a resize and a press away', () => {
  const listeners = { document: {}, window: {} };
  const on = bag => (type, fn) => { (bag[type] = bag[type] || []).push(fn); };
  const off = bag => (type, fn) => { bag[type] = (bag[type] || []).filter(f => f !== fn); };
  const fire = (bag, type, e) => (bag[type] || []).slice().forEach(fn => fn(Object.assign({ type, preventDefault() {}, stopPropagation() {} }, e)));
  const body = { children: [], appendChild(el) { this.children.push(el); el.parentNode = this; }, removeChild(el) { this.children = this.children.filter(c => c !== el); el.parentNode = null; } };
  const makePop = html => ({ html, nodeType: 1, offsetWidth: 300, offsetHeight: 120, parentNode: null, style: { props: {}, setProperty(k, v) { this.props[k] = v; } },
    inner: { nodeType: 1 }, contains(t) { return t === this || t === this.inner; }, addEventListener() {}, matches: () => false });
  const focusCalls = [];
  const trigger = { nodeType: 1, dataset: { hamTrainPop: 'acme/api|v6' }, attrs: {}, setAttribute(k, v) { this.attrs[k] = v; },
    getBoundingClientRect: () => ({ left: 40, top: 100, bottom: 120 }), focus(o) { focusCalls.push(o); }, matches: () => false };
  trigger.closest = sel => (sel === '.ham-train-pop-trigger' ? trigger : null);
  const scrolls = [];
  const ctx = { esc, Map, Set, JSON, console, Number, Date, Math, setTimeout: () => 0, clearTimeout() {},
    window: { innerWidth: 1000, innerHeight: 800, addEventListener: on(listeners.window), removeEventListener: off(listeners.window), scrollTo(...a) { scrolls.push(a); } },
    document: { body, addEventListener: on(listeners.document), removeEventListener: off(listeners.document), querySelectorAll: () => [trigger],
      createElement: () => { const t = { content: {} }; Object.defineProperty(t, 'innerHTML', { set(v) { t.content.firstElementChild = makePop(v); } }); return t; } } };
  vm.createContext(ctx);
  vm.runInContext(fs.readFileSync(path.join(__dirname, 'static-src/js/tracker-preparation.js'), 'utf8'), ctx);
  vm.runInContext(fs.readFileSync(path.join(__dirname, 'static-src/js/tracker-train-pop.js'), 'utf8'), ctx);
  vm.runInContext('_stageTrackerMergeTrainModes = ' + JSON.stringify([one({ history: HISTORY, overlap: OVERLAP })]), ctx);
  ctx.stageTrackerTrainPopWire();
  ctx.stageTrackerTrainPopWire();
  assert.equal(listeners.document.click.length, 1, 'the listeners are installed once');
  const open = () => body.children.length;

  // Hover opens it under the pill, inside the viewport.
  fire(listeners.document, 'pointerover', { target: trigger, pointerType: 'mouse' });
  assert.equal(open(), 1);
  const pop = body.children[0];
  assert.match(pop.html, /Files changed by more than one PR in this group \(2\)/);
  assert.deepEqual(pop.style.props, { left: '40px', top: '124px' });
  assert.equal(trigger.attrs['aria-expanded'], 'true');
  assert.equal(scrolls.length, 0);
  // A touch pointer does not open it by moving over the pill; the tap does.
  fire(listeners.document, 'keydown', { key: 'a' });
  assert.equal(open(), 1, 'another key leaves it open');
  fire(listeners.document, 'keydown', { key: 'Escape' });
  assert.equal(open(), 0);
  assert.equal(trigger.attrs['aria-expanded'], 'false');
  assert.equal(JSON.stringify(focusCalls), JSON.stringify([{ preventScroll: true }]), 'Escape gives focus back to the pill without scrolling');
  fire(listeners.document, 'pointerover', { target: trigger, pointerType: 'touch' });
  assert.equal(open(), 0);

  // A tap pins it; a second tap closes it.
  fire(listeners.document, 'pointerdown', { target: trigger });
  fire(listeners.document, 'focusin', { target: trigger });
  assert.equal(open(), 0, 'the focus a press causes leaves the opening to the click');
  fire(listeners.document, 'click', { target: trigger });
  assert.equal(open(), 1);
  fire(listeners.document, 'click', { target: trigger });
  assert.equal(open(), 0);

  // Keyboard focus opens it; a scroll inside its own list keeps it, a scroll
  // of the page closes it.
  fire(listeners.document, 'focusin', { target: trigger });
  assert.equal(open(), 1);
  fire(listeners.window, 'scroll', { target: body.children[0].inner });
  assert.equal(open(), 1);
  fire(listeners.window, 'scroll', { target: { nodeType: 9 } });
  assert.equal(open(), 0);

  // A resize and a press away close it too; a press on the pill does not.
  fire(listeners.document, 'focusin', { target: trigger });
  fire(listeners.window, 'resize', { target: ctx.window });
  assert.equal(open(), 0);
  fire(listeners.document, 'focusin', { target: trigger });
  fire(listeners.document, 'pointerdown', { target: trigger });
  assert.equal(open(), 1);
  fire(listeners.document, 'pointerdown', { target: { nodeType: 1, closest: () => null } });
  assert.equal(open(), 0);
  assert.equal(scrolls.length, 0, 'nothing scrolled the page');
  assert.equal((listeners.window.scroll || []).length, 0, 'a closed popover leaves no listener behind');
});
