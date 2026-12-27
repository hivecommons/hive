// A tab left open must not accumulate one ResizeObserver (and its detached
// target) per full redraw of the agent detail pane (hivecommons/hive#27352).
// Runs the shipped agent-detail.js.
// Run: node --test src/pkg/dashboard/agent_detail_summary_observer.test.js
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
  const constructed = [];
  const stored = [];
  class StubResizeObserver {
    constructor(cb) { this.cb = cb; this.targets = new Set(); constructed.push(this); }
    observe(el) { this.targets.add(el); }
    unobserve(el) { this.targets.delete(el); }
    disconnect() { this.targets.clear(); }
    // A real observer only delivers entries for targets it still observes.
    fire(...els) {
      const live = els.filter((e) => this.targets.has(e));
      if (live.length) this.cb(live.map((el) => ({ target: el })));
    }
  }
  const ctx = vm.createContext({
    ResizeObserver: StubResizeObserver,
    localStorage: {
      getItem: () => null,
      setItem: (k, v) => { stored.push([k, v]); },
    },
  });
  // The shared-instance declaration the shipped file owns; re-declared here
  // so the extracted bind function runs exactly as it does in the page.
  vm.runInContext(
    'let _ocSummaryResizeObserver = null;\n' + extract(read('agent-detail.js'), 'ocBindSummaryResize') + '\nthis.bind = ocBindSummaryResize;',
    ctx
  );
  return { constructed, stored, bind: (el) => ctx.bind(el) };
}

const el = (height) => ({ style: { height }, offsetHeight: 220 });

test('full redraws of the detail pane construct one observer, not one per redraw', () => {
  const h = harness();
  // Every full redraw of ocRenderAgentDetail rebuilds #oc-summary-scroll via
  // innerHTML and binds the fresh element. Pre-fix, each redraw ran
  // `new ResizeObserver(...)` inline and never disconnected it.
  const REDRAWS = 200;
  for (let n = 0; n < REDRAWS; n++) h.bind(el('220px'));
  assert.equal(h.constructed.length, 1, 'one shared observer across ' + REDRAWS + ' redraws');
  assert.equal(h.constructed[0].targets.size, 1, 'only the latest summary element stays observed');
});

test('rebinding drops the previous redraw\'s element from the observer', () => {
  const h = harness();
  const first = el('220px');
  const second = el('240px');
  h.bind(first);
  h.bind(second);
  const obs = h.constructed[0];
  assert.ok(obs.targets.has(second), 'the current element is observed');
  assert.ok(!obs.targets.has(first), 'the replaced element is no longer observed');
  obs.fire(first, second);
  assert.deepEqual(h.stored, [['hive-oc-summary-height', '240px']],
    'only the live element\'s height is persisted');
});

test('the persisted height falls back to offsetHeight without an inline height', () => {
  const h = harness();
  const bare = el('');
  h.bind(bare);
  h.constructed[0].fire(bare);
  assert.deepEqual(h.stored, [['hive-oc-summary-height', '220px']]);
});

test('the full render path binds the shared observer instead of creating one', () => {
  const src = read('agent-detail.js');
  const render = extract(src, 'ocRenderAgentDetail');
  assert.ok(!render.includes('new ResizeObserver'),
    'ocRenderAgentDetail must not construct its own ResizeObserver on a full redraw');
  assert.match(render, /ocBindSummaryResize\(summaryEl\)/,
    'the full redraw must bind the shared summary observer');
});
