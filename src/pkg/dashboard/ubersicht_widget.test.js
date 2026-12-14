// Übersicht widget palette (RFC #22969 S-51): lifts the pure palette
// resolver out of the canonical widget source (the hive-widget-palette
// markers) and runs it against the /api/widget/skin response of every
// built-in skin, which the Go test writes to the file named by
// HIVE_WIDGET_SPECS before invoking this file.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const widgetPath = path.join(__dirname, 'ubersichtwidget', 'hive-status.widget.jsx');
const source = fs.readFileSync(widgetPath, 'utf8');

const START = '// hive-widget-palette:start';
const END = '// hive-widget-palette:end';
const startIdx = source.indexOf(START);
const endIdx = source.indexOf(END);
assert.ok(startIdx >= 0, 'widget source carries the palette start marker');
assert.ok(endIdx > startIdx, 'widget source carries the palette end marker');
const body = source.slice(startIdx + START.length, endIdx);
assert.ok(body.indexOf('function hiveWidgetPalette') >= 0, 'the marked block defines hiveWidgetPalette');

// Evaluate the function in a realm of its own; it is plain script (no JSX).
// The realm's window.matchMedia decides which palette the resolver picks,
// the way the widget follows macOS appearance.
function paletteFor(preferLight) {
  const ctx = vm.createContext({
    window: { matchMedia: (q) => ({ matches: preferLight ? q.includes('light') : !q.includes('light') }) },
  });
  vm.runInContext(body + '\nthis.hiveWidgetPalette = hiveWidgetPalette;', ctx);
  return ctx.hiveWidgetPalette;
}
const hiveWidgetPalette = paletteFor(false);
const hiveWidgetPaletteLight = paletteFor(true);

const PALETTE_SLOTS = ['background', 'surface', 'text', 'muted', 'border', 'ok', 'warn', 'error', 'info', 'purple'];

test('offline: no spec yields the plain palette', () => {
  const palette = hiveWidgetPalette(null, null);
  for (const slot of PALETTE_SLOTS) {
    assert.equal(typeof palette[slot], 'string', `${slot} is a string`);
    assert.ok(palette[slot].length > 0, `${slot} is non-empty`);
  }
  assert.ok(palette.radius > 0, 'radius is positive');
});

test('a spec with unusable values falls back per slot', () => {
  const palette = hiveWidgetPalette({ dark: { background: 'var(--surface-0)' }, light: {}, radius: 0 }, null);
  assert.ok(!palette.background.startsWith('var('), 'a var() value is not passed through');
  assert.ok(palette.radius > 0, 'a zero radius falls back');
});

test('every built-in skin resolves a complete palette', (t) => {
  const specsPath = process.env.HIVE_WIDGET_SPECS;
  // Driven by the Go test (ubersicht_widget_node_test.go), which writes the
  // fixture and sets the variable; a plain `node --test` run (the CI
  // dashboard helper step) has no fixture to feed and skips this pass.
  if (!specsPath) return t.skip('HIVE_WIDGET_SPECS not set — the Go test drives this pass');
  const specs = JSON.parse(fs.readFileSync(specsPath, 'utf8'));
  assert.ok(Array.isArray(specs) && specs.length > 0, 'the fixture carries at least one built-in skin');
  for (const spec of specs) {
    assert.ok(spec.skin, 'spec names its skin');
    for (const [mode, resolver] of [['dark', hiveWidgetPalette], ['light', hiveWidgetPaletteLight]]) {
      const palette = resolver(spec, null);
      for (const slot of PALETTE_SLOTS) {
        assert.equal(typeof palette[slot], 'string', `${spec.skin} ${mode} ${slot} is a string`);
        assert.ok(palette[slot].length > 0, `${spec.skin} ${mode} ${slot} is non-empty`);
        assert.ok(!palette[slot].startsWith('var('), `${spec.skin} ${mode} ${slot} is a literal colour`);
      }
      assert.ok(palette.radius > 0, `${spec.skin} ${mode} radius is positive`);
    }
    // The resolver passes the right mode's slot through untouched.
    const dark = hiveWidgetPalette(spec, null);
    const light = hiveWidgetPaletteLight(spec, null);
    for (const [mode, palette] of [['dark', dark], ['light', light]]) {
      const slot = spec[mode] && spec[mode].text;
      if (typeof slot === 'string' && slot && !slot.startsWith('var(')) {
        assert.equal(palette.text, slot, `${spec.skin} ${mode} passes the mode's text through`);
      }
    }
  }
});

// ── activity-detail merge animation ──
// The widget has no test harness of its own, so the same pattern the palette
// test uses applies here: lift the pure merge planner out of the canonical
// source by its markers and execute it. The planner is what decides whether a
// poll animates, so these are the behaviours that matter: only a lane change
// into the final merged lane is fresh; the first paint and an unchanged poll
// are not; reduced motion is silent; and the duration is a named constant.
const detailSource = fs.readFileSync(path.join(__dirname, 'ubersichtwidget', 'activity-detail.widget.jsx'), 'utf8');
const MERGE_START = '// hive-widget-merge:start';
const MERGE_END = '// hive-widget-merge:end';
const mergeStartIdx = detailSource.indexOf(MERGE_START);
const mergeEndIdx = detailSource.indexOf(MERGE_END);
assert.ok(mergeStartIdx >= 0, 'activity-detail source carries the merge start marker');
assert.ok(mergeEndIdx > mergeStartIdx, 'activity-detail source carries the merge end marker');
const mergeBody = detailSource.slice(mergeStartIdx + MERGE_START.length, mergeEndIdx);
assert.ok(mergeBody.indexOf('function hiveWidgetMergePlan') >= 0, 'the marked block defines hiveWidgetMergePlan');

const mergeCtx = vm.createContext({ window: { matchMedia: () => ({ matches: false }) } });
vm.runInContext(mergeBody + `
this.hiveWidgetMergePlan = hiveWidgetMergePlan;
this.hiveWidgetReducedMotion = hiveWidgetReducedMotion;
this.MERGE_FLASH_MS = MERGE_FLASH_MS;
this.MERGE_FLOURISH_MS = MERGE_FLOURISH_MS;
`, mergeCtx);
const mergePlan = mergeCtx.hiveWidgetMergePlan;

const LANES = [0, 10, 20, 30, 50, 80, 100];
const MERGED_LANE = LANES.length - 1;
const item = (number, lane, extra) => Object.assign({ repo: 'hivecommons/hive', number, lane }, extra || {});
const plan = (prev, items, opts) => mergePlan(prev, items, LANES, opts || {});

// The planner runs in its own realm, so its arrays/objects do not share this
// realm's prototypes; assert on values, not cross-realm deep equality.
const freshKeys = (res) => res.fresh.map((f) => f.key);
const freshVanished = (res) => res.fresh.map((f) => f.vanished);

test('merge animation: first paint records lanes and animates nothing', () => {
  const started = plan(null, [item(1, 3), item(2, MERGED_LANE)]);
  assert.equal(started.fresh.length, 0, 'no animation on initial mount, even for a row already merged');
  assert.equal(started.next['hivecommons/hive#1'], 3);
  assert.equal(started.next['hivecommons/hive#2'], MERGED_LANE);
});

test('merge animation: an unchanged poll animates nothing', () => {
  const first = plan(null, [item(1, 3), item(2, MERGED_LANE)]);
  const again = plan(first.next, [item(1, 3), item(2, MERGED_LANE)]);
  assert.equal(again.fresh.length, 0);
});

test('merge animation: a lane change into merged animates exactly once', () => {
  const first = plan(null, [item(7, 5)]);
  const moved = plan(first.next, [item(7, MERGED_LANE)]);
  assert.equal(moved.fresh.length, 1);
  assert.equal(moved.fresh[0].key, 'hivecommons/hive#7');
  assert.equal(moved.fresh[0].vanished, false);
  const after = plan(moved.next, [item(7, MERGED_LANE)]);
  assert.equal(after.fresh.length, 0, 'the same merge never animates again');
});

test('merge animation: a change between pre-merge lanes does not animate', () => {
  const first = plan(null, [item(8, 4)]);
  const moved = plan(first.next, [item(8, 5)]);
  assert.equal(moved.fresh.length, 0);
});

test('merge animation: a row first seen already merged does not animate', () => {
  const first = plan(null, [item(9, 3)]);
  const seenMerged = plan(first.next, [item(9, 3), item(10, MERGED_LANE)]);
  assert.equal(seenMerged.fresh.length, 0);
});

test('merge animation: a pre-merge row that vanished counts once, unless truncated', () => {
  const first = plan(null, [item(11, 4)]);
  const gone = plan(first.next, [], { truncated: false });
  assert.equal(freshKeys(gone).join(','), 'hivecommons/hive#11');
  assert.equal(freshVanished(gone).join(','), 'true');
  assert.equal(plan(first.next, [], { truncated: true }).fresh.length, 0, 'a truncated payload never reads as a merge');
});

test('merge animation: reduced motion skips every effect', () => {
  const first = plan(null, [item(12, 5)]);
  const moved = plan(first.next, [item(12, MERGED_LANE)], { reducedMotion: true });
  assert.equal(moved.fresh.length, 0);
  const gone = plan(first.next, [], { reducedMotion: true });
  assert.equal(gone.fresh.length, 0);
});

test('merge animation: durations are named numeric constants', () => {
  assert.ok(Number.isFinite(mergeCtx.MERGE_FLASH_MS) && mergeCtx.MERGE_FLASH_MS > 0, 'MERGE_FLASH_MS is a positive number');
  assert.ok(Number.isFinite(mergeCtx.MERGE_FLOURISH_MS) && mergeCtx.MERGE_FLOURISH_MS > 0, 'MERGE_FLOURISH_MS is a positive number');
  assert.match(detailSource, /const MERGE_FLASH_MS = \d+;/, 'the flash duration is declared as a named constant');
  assert.match(detailSource, /const MERGE_FLOURISH_MS = \d+;/, 'the flourish duration is declared as a named constant');
});
