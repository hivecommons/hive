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
      extract(src, 'dashboardLayoutSpansRead') + '\n' +
      extract(src, 'dashboardApplySpansRegions') + '\n' +
      'this.fns = { dashboardReservedFullWidth, dashboardLayoutSpansRead, dashboardApplySpansRegions };',
    ctx
  );
  return ctx.fns;
}

test('agents-section is reserved full width', () => {
  const fns = harness({});
  assert.equal(fns.dashboardReservedFullWidth('agents-section'), true);
  assert.equal(fns.dashboardReservedFullWidth('runs-section'), false);
});

test('a skin snapshot asking for a half Control panel still applies full width', () => {
  const cards = { 'agents-section': card(['span-half']), 'runs-section': card(['span-half']) };
  const fns = harness(cards);
  fns.dashboardApplySpansRegions({ spans: { 'agents-section': 'half', 'runs-section': 'half' } });
  assert.equal(cards['agents-section'].classList.has('span-full'), true, 'Control panel must render full');
  assert.equal(cards['agents-section'].classList.has('span-half'), false, 'Control panel must not keep a half class');
  assert.equal(cards['runs-section'].classList.has('span-half'), true, 'other sections keep their skin span');
});

test('read-back records the Control panel as full so exports re-apply full', () => {
  const cards = { 'agents-section': card(['span-half']), 'runs-section': card(['span-third']) };
  const fns = harness(cards);
  const spans = fns.dashboardLayoutSpansRead();
  assert.equal(spans['agents-section'], 'full');
  assert.equal(spans['runs-section'], 'third');
});

test('No skin can drop the Control panel from the full-width reservation', () => {
  const src = fs.readFileSync(path.join(__dirname, 'static-src/js/layout.js'), 'utf8');
  assert.match(src, /id==='agents-section'/, 'reserved id must be checked literally');
});
