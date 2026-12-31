// The producer rotation flag pill (hivecommons/hive#28769).
//
// Coverage says a producer role is HANDED this repository; this pill says
// when a producer last actually visited it. The incident behind the issue
// was two repositories covered on paper that no producer pass ever reached,
// with nothing reporting the difference. The pill is the report over time:
// silent while the repository is visited within its expected rotation (a
// producer cadence times the repositories that role covers), present when
// it has gone past it or was never visited while the hive's producers visit
// other repositories, and absent on a paused repository, whose pill already
// says no agent work runs there.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const SRC = process.env.HIVE_STATIC_SRC || path.join(__dirname, 'static-src/js');
const read = (f) => fs.readFileSync(path.join(SRC, f), 'utf8');

function extract(src, name) {
  const start = src.indexOf('function ' + name + '(');
  assert.ok(start >= 0, 'function ' + name + ' not found');
  let depth = 0;
  for (let i = src.indexOf('{', start); i < src.length; i++) {
    if (src[i] === '{') depth++;
    else if (src[i] === '}') {
      depth--;
      if (depth === 0) return src.slice(start, i + 1);
    }
  }
  throw new Error('unbalanced braces extracting ' + name);
}

function harness() {
  const escaped = [];
  const ctx = vm.createContext({
    esc: (s) => { escaped.push(String(s)); return '«' + String(s) + '»'; },
    // refresh.js's date formatter, stubbed: the pill only needs SOME text
    // for the last-visit time, and the suite must not depend on a locale.
    formatDashboardDateTime: (v) => (v ? 'DATE(' + v + ')' : ''),
  });
  const src = read('repos-render.js');
  vm.runInContext(
    extract(src, 'repoProducerVisitPillHTML') + '\n' +
      'this.fns = { repoProducerVisitPillHTML };',
    ctx
  );
  return { fns: ctx.fns, escaped };
}

test('no flag renders no pill — the absence of the pill is the report', () => {
  const { fns } = harness();
  assert.equal(fns.repoProducerVisitPillHTML({ name: 'repo1' }), '');
  assert.equal(fns.repoProducerVisitPillHTML({ name: 'repo1', producerRotationOverdue: false }), '');
  assert.equal(fns.repoProducerVisitPillHTML({ name: 'repo1', producerRotationOverdue: false, lastProducerVisit: '2026-12-01T00:00:00Z' }), '');
});

test('an overdue visit renders the pill naming it', () => {
  const { fns } = harness();
  const html = fns.repoProducerVisitPillHTML({
    name: 'repo1',
    producerRotationOverdue: true,
    lastProducerVisit: '2026-12-01T00:00:00Z',
    producerRotationSeconds: 10800,
  });
  assert.match(html, /repo-producer-visit-pill/);
  assert.match(html, /producer overdue/);
  // The tooltip goes through esc, like every pill title in the card.
  assert.ok(html.includes('«'), 'tooltip not escaped: ' + html);
  assert.ok(html.includes('DATE(2026-12-01T00:00:00Z)'), 'last visit not in tooltip: ' + html);
});

test('a never-visited repository renders the pill saying so', () => {
  const { fns } = harness();
  const html = fns.repoProducerVisitPillHTML({
    name: 'repo1',
    producerRotationOverdue: true,
    producerRotationSeconds: 10800,
  });
  assert.match(html, /producer unvisited/);
  assert.match(html, /no producer visit is recorded/);
});

test('the tooltip names the expected rotation window in hours', () => {
  const { fns } = harness();
  const html = fns.repoProducerVisitPillHTML({
    name: 'repo1',
    producerRotationOverdue: true,
    lastProducerVisit: '2026-12-01T00:00:00Z',
    producerRotationSeconds: 10800,
  });
  assert.match(html, /~3h/);
  const dayWindow = fns.repoProducerVisitPillHTML({
    name: 'repo1',
    producerRotationOverdue: true,
    producerRotationSeconds: 86400,
  });
  assert.match(dayWindow, /~24h/);
});

test('a paused repository leaves the rotation flag to the paused pill', () => {
  const { fns } = harness();
  assert.equal(fns.repoProducerVisitPillHTML({
    name: 'repo1',
    producerRotationOverdue: true,
    lastProducerVisit: '2026-12-01T00:00:00Z',
    paused: true,
  }), '');
});

test('the served shell carries the pill wiring', () => {
  const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');
  assert.ok(html.includes('repo-producer-visit-pill'), 'pill class missing from the served shell');
  assert.ok(html.includes('repoProducerVisitPillHTML(r)'), 'repo card does not render the rotation pill');
  assert.ok(html.includes('${producerVisitPill}'), 'rotation pill not placed in the repo header badges');
});
