// Reserved full-width sections (Control panel).
//
// The Control panel (agents-section) carries the per-agent tile strip in its
// collapsed header. In a half or third column the strip cannot fit and paints
// over the title, so full width is a layout invariant: a skin must not be able
// to narrow it, and a snapshot saved by an older skin that asked for half must
// still render full. The Go compiler enforces the same rule (FullWidthSections
// in pkg/dashboard/skin/layout.go); this suite proves the browser renderer and
// the snapshot read-back do too.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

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

function card(classNames) {
  const set = new Set(classNames || []);
  return {
    classList: {
      contains: (c) => set.has(c),
      add: (c) => set.add(c),
      remove: (...cs) => cs.forEach((c) => set.delete(c)),
      has: (c) => set.has(c),
    },
  };
}

function harness(cards) {
  const ctx = vm.createContext({
    dashboardLayoutAllIds: () => Object.keys(cards),
    dashboardCardEl: (id) => cards[id],
  });
  const src = fs.readFileSync(path.join(__dirname, 'static-src/js/layout.js'), 'utf8');
  vm.runInContext(
    extract(src, 'dashboardReservedFullWidth') + '\n' +
      extract(src, 'dashboardRowFillSpans') + '\n' +
      extract(src, 'dashboardLayoutSpansRead') + '\n' +
      extract(src, 'dashboardApplySpansRegions') + '\n' +
      'this.fns = { dashboardReservedFullWidth, dashboardRowFillSpans, dashboardLayoutSpansRead, dashboardApplySpansRegions };',
    ctx
  );
  return ctx.fns;
}

test('agents-section is reserved full width', () => {
  const fns = harness({});
  assert.equal(fns.dashboardReservedFullWidth('agents-section'), true);
  assert.equal(fns.dashboardReservedFullWidth('runs-section'), false);
});

test('a lone half is promoted to full; a half pair stays half', () => {
  const cards = { 'a-section': card(), 'full-section': card(), 'b-section': card(), 'c-section': card() };
  const fns = harness(cards);
  const lone = fns.dashboardRowFillSpans(['a-section', 'full-section'], { 'a-section': 'half' }, [], []);
  assert.equal(lone['a-section'], 'full', 'a lone half leaves a gap and must render full');
  const pair = fns.dashboardRowFillSpans(['a-section', 'b-section'], { 'a-section': 'half', 'b-section': 'half' }, [], []);
  assert.equal(pair['a-section'], 'half');
  assert.equal(pair['b-section'], 'half', 'two halves fill the row and keep their spans');
});

test('a third trio fills its row; a partial third group is promoted', () => {
  const fns = harness({});
  const trio = fns.dashboardRowFillSpans(['a-section', 'b-section', 'c-section'],
    { 'a-section': 'third', 'b-section': 'third', 'c-section': 'third' }, [], []);
  assert.deepEqual([trio['a-section'], trio['b-section'], trio['c-section']], ['third', 'third', 'third']);
  const pair = fns.dashboardRowFillSpans(['a-section', 'b-section', 'c-section', 'd-section', 'e-section'],
    { 'a-section': 'third', 'b-section': 'third', 'c-section': 'third', 'd-section': 'half', 'e-section': 'half' }, [], []);
  assert.equal(pair['d-section'], 'half', 'the next row is independent');
  assert.equal(pair['e-section'], 'half');
  const partial = fns.dashboardRowFillSpans(['a-section', 'b-section'],
    { 'a-section': 'third', 'b-section': 'third' }, [], []);
  assert.equal(partial['a-section'], 'full');
  assert.equal(partial['b-section'], 'full', 'a partial third row leaves a gap and both stragglers render full');
});

test('a half plus a third under-fills and is promoted', () => {
  const fns = harness({});
  const spans = fns.dashboardRowFillSpans(['a-section', 'b-section'], { 'a-section': 'half', 'b-section': 'third' }, [], []);
  assert.deepEqual([spans['a-section'], spans['b-section']], ['full', 'full']);
});

test('hidden sections do not fill a row', () => {
  const fns = harness({});
  const spans = fns.dashboardRowFillSpans(['a-section', 'hidden-section'], { 'a-section': 'half', 'hidden-section': 'half' }, [], ['hidden-section']);
  assert.equal(spans['a-section'], 'full', 'a hidden sibling cannot complete the row');
});

test('aside-region members do not fill a main-grid row', () => {
  const fns = harness({});
  const spans = fns.dashboardRowFillSpans(['a-section', 'aside-section'], { 'a-section': 'half', 'aside-section': 'half' }, ['aside-section'], []);
  assert.equal(spans['a-section'], 'full');
  assert.equal(spans['aside-section'], 'half', 'region geometry is not the main grid row flow');
});

test('the Control panel invariant wins, and its orphaned half neighbor is promoted', () => {
  const cards = { 'agents-section': card(), 'runs-section': card() };
  const fns = harness(cards);
  fns.dashboardApplySpansRegions({ spans: { 'agents-section': 'half', 'runs-section': 'half' } });
  assert.equal(cards['agents-section'].classList.has('span-full'), true, 'agents-section is reserved full');
  assert.equal(cards['runs-section'].classList.has('span-full'), true, 'the half orphaned by the invariant is promoted');
  assert.equal(cards['runs-section'].classList.has('span-half'), false, 'a lone half never renders half');
});

test('two halves after the Control panel still pair up', () => {
  const cards = { 'agents-section': card(), 'runs-section': card(), 'repos-section': card() };
  const fns = harness(cards);
  fns.dashboardApplySpansRegions({ spans: { 'agents-section': 'half', 'runs-section': 'half', 'repos-section': 'half' } });
  assert.equal(cards['agents-section'].classList.has('span-full'), true, 'agents-section is reserved full');
  assert.equal(cards['runs-section'].classList.has('span-half'), true, 'the remaining pair still fills its row');
  assert.equal(cards['repos-section'].classList.has('span-half'), true);
});

test('a skin snapshot asking for a half Control panel still applies full width', () => {
  const cards = { 'agents-section': card(['span-half']), 'runs-section': card(['span-half']), 'repos-section': card(['span-half']) };
  const fns = harness(cards);
  fns.dashboardApplySpansRegions({ spans: { 'agents-section': 'half', 'runs-section': 'half', 'repos-section': 'half' } });
  assert.equal(cards['agents-section'].classList.has('span-full'), true, 'Control panel must render full');
  assert.equal(cards['agents-section'].classList.has('span-half'), false, 'Control panel must not keep a half class');
  assert.equal(cards['runs-section'].classList.has('span-half'), true, 'the following half pair still fills its row');
});

test('read-back omits the reserved span so a reset still compares equal', () => {
  const cards = { 'agents-section': card(['span-full']), 'runs-section': card(['span-third']) };
  const fns = harness(cards);
  const spans = fns.dashboardLayoutSpansRead();
  assert.equal('agents-section' in spans, false, 'the reservation is applied at render time, not part of the skin document');
  assert.equal(spans['runs-section'], 'third');
});

test('No skin can drop the Control panel from the full-width reservation', () => {
  const src = fs.readFileSync(path.join(__dirname, 'static-src/js/layout.js'), 'utf8');
  assert.match(src, /id==='agents-section'/, 'reserved id must be checked literally');
});
