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
