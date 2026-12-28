'use strict';

// One section, one box (hivecommons/hive#27640).
//
// Two implementations of fixed-height dashboard sections once met on the
// same page: #27668 gave the card body inside a section a fixed height and a
// drag bar, and the fixed-size sections of #27640 (css/section-size.css,
// js/section-boot.js, js/section-size.js) make the whole section the box.
// Git merged the two without a conflict and every unit test passed, because
// each lifts its own functions; the page had a scroll box inside a scroll
// box, two drag bars per section, and one function name, sectionResizeBar,
// declared by both with different meanings (the later declaration silently
// replaced the earlier).
//
// The section is the box. These tests fail if a second sizing mechanism
// comes back, and check that a height saved by the first one is carried
// over once.
// Run: node --test src/pkg/dashboard/section_resize.test.js
const { test } = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const html = fs.readFileSync(path.join(__dirname, 'static/index.html'), 'utf8');
const between = (head, tail) => {
  const begin = html.indexOf(head);
  const end = html.indexOf(tail, begin);
  assert.ok(begin >= 0 && end > begin, head + ' not found in index.html');
  return html.slice(begin, end);
};
const count = needle => html.split(needle).length - 1;

// Every CSS rule of the page as { selector, body }. Comments are dropped and
// at-rule wrappers (@media, @container) are looked through.
function cssRules() {
  const rules = [];
  const sheets = html.match(/<style[^>]*>[\s\S]*?<\/style>/g) || [];
  for (const sheet of sheets) {
    const css = sheet.replace(/<\/?style[^>]*>/g, '').replace(/\/\*[\s\S]*?\*\//g, '');
    const re = /([^{}]+)\{([^{}]*)\}/g;
    let m;
    while ((m = re.exec(css))) rules.push({ selector: m[1].trim(), body: m[2] });
  }
  return rules;
}
// A declaration that fixes a height (not min-height or max-height).
const fixesHeight = body => {
  const m = /(?:^|[;{\s])height\s*:\s*([^;]+)/.exec(body);
  return !!m && m[1].trim() !== 'auto';
};
const scrolls = body => /overflow(-y)?\s*:\s*[^;]*\b(auto|scroll)\b/.test(body);

test('the page declares each section-sizing function once', () => {
  // A second declaration of the same name in one script replaces the first
  // without an error: that is how #27668's bar code came to call the other
  // implementation's function.
  for (const name of ['sectionResizeBar', 'sectionResizeEnsure', 'sectionSizeSet', 'sectionSizeClamp', 'sectionScrollerOf', 'initSectionSize']) {
    assert.equal(count('function ' + name + '('), 1, name + ' must be declared exactly once in the generated page');
  }
  const declared = (html.match(/function (section(?:Resize|Size|Height)\w*)\(/g) || []);
  assert.equal(new Set(declared).size, declared.length, 'a section sizing function is declared twice: ' + declared.filter((d, i) => declared.indexOf(d) !== i));
});

test('nothing of the second sizing mechanism is on the page', () => {
  for (const gone of ['initSectionResize', 'data-section-resizable', 'data-section-loading', '--section-h', 'SECTION_HEIGHT_LS_KEY', 'sectionHeightApply', 'sectionScrollBody']) {
    assert.equal(count(gone), 0, gone + ' belongs to the removed card-body sizing (#27668) and must not come back beside the section boxes');
  }
  // Its drag bar's class is gone too: one bar per section, the .sec-resize
  // one that js/section-size.js adds. (The morph in agent-cards.js keeps
  // that bar out of a re-render.)
  assert.equal((html.match(/\.section-resize\b/g) || []).length, 0, 'a .section-resize rule: a second drag bar');
  assert.equal((html.match(/['"]section-resize['"]/g) || []).length, 0, 'a section-resize class in script: a second drag bar');
  assert.ok(html.includes("const SECTION_RESIZE_CLASS = 'sec-resize';"));
  assert.ok(html.includes("indexOf(' sec-resize ')"), 'a re-render must leave the bar alone');
});

test('a section holds no second sized scroll box: only the section itself has a fixed height and scrolls', () => {
  const rules = cssRules();
  assert.ok(rules.length > 500, 'the page style was parsed: ' + rules.length + ' rules');
  // The one box: the section element under the root.
  const box = rules.filter(r => /html\.hive-sec-sized :is\(#hive-dashboard-root, body\) > :is\(\[data-dashboard-section\], #governor\):not\(\.collapsed\):not\(\[hidden\]\)/.test(r.selector) && /height: var\(--sec-h\)/.test(r.body));
  assert.equal(box.length, 1, 'exactly one rule makes the section a fixed-height box');
  assert.ok(scrolls(box[0].body), 'and it scrolls inside');
  // No rule gives the body of a section or of its card a fixed height and
  // its own scrolling as well: that is a scroll box inside the section box.
  const inner = /\[data-dashboard-section\][^,{]*\s*>\s*(?:\.dash-card\s*>\s*)?\.(?:section-body|dash-card-body)\b/;
  const nested = rules.filter(r => r.selector.split(',').some(sel => inner.test(sel)) && fixesHeight(r.body) && scrolls(r.body));
  assert.deepEqual(nested.map(r => r.selector), [], 'a second sized scroll box inside a section');
  // The checker itself sees such a rule when there is one.
  const bad = { selector: '[data-dashboard-section][data-x] > .dash-card > .dash-card-body', body: ' height: var(--h, 420px); overflow-y: auto; ' };
  assert.ok(bad.selector.split(',').some(sel => inner.test(sel)) && fixesHeight(bad.body) && scrolls(bad.body));
  assert.ok(!fixesHeight(' max-height: 200px; min-height: 0; ') && !fixesHeight(' height: auto; '));
});

// ---- one scroll box per section: no inner fixed-height scroller ---------
// A section is ONE box that scrolls (hivecommons/hive#27640); a list inside
// it that gets its own fixed height and its own scrollbar is a second scroll
// box, and the reader is back to two scrollbars for one list: the wheel
// traps at the inner box's edge and the place the section keeps is not the
// place the list keeps (hivecommons/hive#27779: the Projects inbox list, the
// Review queue panel and pipeline columns, the Advisory journeys list).
// Every rule that bounds an element's height and makes it scroll vertically
// must be the section box itself, the measurement probe, or one of the
// patterns below — an overlay or a widget with a reason to scroll alone.
// A NEW rule of this shape fails this test: fold the list into the section's
// own box (drop the bound and the overflow), or, if it is genuinely an
// overlay or an inline widget, add the pattern here with its reason.
const SECTION_BOX_RULE = /html\.hive-sec-sized :is\(#hive-dashboard-root, body\) > :is\(\[data-dashboard-section\], #governor\)/;
const INNER_SCROLLER_ALLOWED = [
  [/\.sec-gutter-probe/, 'the scrollbar measurement probe, never seen'],
  [/menu|dialog|modal|gate|popover|-pop\b|tooltip|combo|picker|filter|skin-/i, 'an overlay surface (menu, dialog, popover, picker) floating over the page'],
  [/\bpre\b|transcript|-log\b|log-|raw|export|diff|markdown|scrollback/i, 'a text pane (code, log, transcript) inside a card or dialog'],
  [/details|summary|doing|explainer|preview|intents|rail|pill|privacy|config|run-|resizable|outcome/i, 'a widget inside a card, pane or dialog, not the section\'s own content'],
];
// Pure: true when a rule is an inner fixed-height scroller that is not
// allowed. boundsHeight also counts max-height: a capped list scrolls just
// the same.
const boundsHeight = body => {
  const fixed = v => !!v && !/^(auto|none)\b/.test(v.trim());
  const h = /(?:^|[;{\s])height\s*:\s*([^;]+)/.exec(body);
  const mh = /(?:^|[;{\s])max-height\s*:\s*([^;]+)/.exec(body);
  return fixed(h && h[1]) || fixed(mh && mh[1]);
};
const innerScrollerOffender = rule =>
  !SECTION_BOX_RULE.test(rule.selector) &&
  boundsHeight(rule.body) && scrolls(rule.body) &&
  !INNER_SCROLLER_ALLOWED.some(([re]) => re.test(rule.selector));

test('no rule makes a list inside a section its own fixed-height scroll box', () => {
  const rules = cssRules();
  const offenders = rules.filter(innerScrollerOffender);
  assert.deepEqual(offenders.map(r => r.selector), [], 'an inner fixed-height scroller: fold it into the section\'s one box, or allow it with a reason above');
  // The checker itself catches the shapes this is about.
  for (const bad of [
    { selector: '.yt-inbox-body', body: ' margin-top: var(--sp-2); max-height: min(24rem, 50vh); overflow-y: auto; ' },
    { selector: '.review-pipeline-cards', body: ' display: flex; flex-direction: column; gap: var(--sp-3); max-height: 520px; overflow-y: auto; ' },
    { selector: '.lc-journeys', body: ' display: flex; max-height: 420px; overflow-y: auto; ' },
    { selector: '.some-new-section-list', body: ' height: 300px; overflow-y: scroll; ' },
  ]) assert.ok(innerScrollerOffender(bad), bad.selector + ' must be caught');
  // ...and passes the overlays and widgets that scroll alone for a reason.
  for (const fine of [
    { selector: '.ham-decision-pop', body: ' max-height: calc(100vh - 2 * var(--sp-4)); overflow-y: auto; ' },
    { selector: '.sessions-log', body: ' height: 65vh; overflow: auto; ' },
    { selector: '.customers-picker-list', body: ' max-height: 12rem; overflow-y: auto; ' },
    { selector: 'html.hive-sec-sized :is(#hive-dashboard-root, body) > :is([data-dashboard-section], #governor):not(.collapsed)', body: ' height: var(--sec-h); overflow-y: auto; ' },
  ]) assert.ok(!innerScrollerOffender(fine), fine.selector + ' is allowed');
  assert.ok(!boundsHeight(' max-height: none; min-height: 0; ') && !boundsHeight(' height: auto; '));
});

test('a collapsed section keeps its drag bar: hidden while collapsed, back when expanded', () => {
  // A collapsed section shows its header only, so it has nothing to resize:
  // the bar is hidden on purpose. What must never happen is losing it: the
  // bar element stays the section's last child (js/section-size.js puts it
  // back on every child change), so expanding the section brings the bar
  // back with the content (hivecommons/hive#27779).
  assert.ok(/\.sec-resize\s*\{\s*display:\s*none;?\s*\}/.test(html), 'the bar is hidden by default');
  const showAt = html.indexOf('> .sec-resize {');
  const showSelector = html.slice(Math.max(0, showAt - 400), showAt);
  assert.ok(/:not\(\.collapsed\)/.test(showSelector), 'the bar is drawn only for a section that is not collapsed');
  assert.ok(/display:\s*flex/.test(html.slice(showAt, html.indexOf('}', showAt))), 'and it is drawn');
  // The bar is put back whatever state the section is in: the ensure
  // function never looks at the collapsed class.
  const start = html.indexOf('function sectionResizeEnsure(');
  const ensure = html.slice(start, html.indexOf('\n    function ', start));
  assert.ok(start >= 0 && ensure.length > 0, 'sectionResizeEnsure is on the page');
  assert.ok(!/collapsed/.test(ensure), 'sectionResizeEnsure must not skip a collapsed section: the bar comes back when it expands');
});

// ---- heights saved by the removed mechanism --------------------------------
const PREFS_SRC = between('// ── Per-viewer dashboard preferences', '// ── Fixed-size dashboard sections: boot');
const BOOT_SRC = between('// ── Fixed-size dashboard sections: boot', '(function() {\n  // One section full screen');
function bootOn(store) {
  const writes = [];
  const storage = {
    getItem: k => (k in store ? store[k] : null),
    setItem: (k, v) => { store[k] = String(v); writes.push(k); },
    removeItem: k => { delete store[k]; writes.push(k); },
  };
  const api = new Function('window', `${PREFS_SRC}\n${BOOT_SRC}
    return { fromLegacy: sectionSizeFromLegacy, migrate: sectionSizeMigrateLegacy, parse: sectionSizeParse,
      KEY: SECTION_SIZE_KEY, LEGACY: SECTION_SIZE_LEGACY_KEY, DONE: SECTION_SIZE_MIGRATED_KEY, CHROME: SECTION_SIZE_LEGACY_CHROME_PX, min: SECTION_SIZE_MIN_PX, max: SECTION_SIZE_MAX_PX };`)({ localStorage: storage, sessionStorage: storage });
  api.writes = writes;
  return api;
}

test('a height dragged under the removed mechanism is carried over once, and its key is never written', () => {
  const store = { 'hive.dashboard.section-heights': JSON.stringify({ 'pr-throughput-section': 700, 'cost-panel': 300, 'no-such-section': 500, 'runs-section': 'x' }) };
  const b = bootOn(store);
  assert.equal(b.LEGACY, 'hive.dashboard.section-heights');
  const before = store[b.LEGACY];
  assert.equal(b.migrate(), 2, 'the two sections with a usable height');
  // The old height was the card body's; the section box is that plus the
  // card around it, so the content area the reader chose stays the same.
  assert.deepEqual(b.parse(store[b.KEY]), { 'pr-throughput-section': 700 + b.CHROME, 'cost-panel': 300 + b.CHROME });
  assert.equal(store[b.LEGACY], before, 'the old key is left exactly as it was');
  assert.ok(!b.writes.includes(b.LEGACY), 'and is never written or removed');
  // Once: a second load does not read it again, so a size the reader has
  // since reset does not come back.
  delete store[b.KEY];
  assert.equal(bootOn(store).migrate(), 0);
  assert.equal(store[b.KEY], undefined);
});

test('a size the reader already set here wins over an old one; nothing saved means nothing to do', () => {
  const store = {
    'hive.dashboard.sectionSizes': JSON.stringify({ v: 1, sizes: { 'cost-panel': 640 } }),
    'hive.dashboard.section-heights': JSON.stringify({ 'cost-panel': 300, 'overview-section': 2400 }),
  };
  const b = bootOn(store);
  assert.equal(b.migrate(), 1);
  assert.deepEqual(b.parse(store[b.KEY]), { 'cost-panel': 640, 'overview-section': 2400 + b.CHROME });
  // Pure part: malformed input adds nothing and never throws.
  assert.deepEqual(b.fromLegacy({ a: 1 }, '{not json'), { sizes: { a: 1 }, moved: 0 });
  assert.deepEqual(b.fromLegacy(null, ''), { sizes: {}, moved: 0 });
  assert.deepEqual(b.fromLegacy({}, JSON.stringify({ 'cost-panel': -5, 'runs-section': 0 })), { sizes: {}, moved: 0 });
  assert.equal(b.fromLegacy({}, JSON.stringify({ 'cost-panel': 10 })).sizes['cost-panel'], b.min, 'kept inside the allowed range');
  // No old key at all: nothing is written but the marker.
  const fresh = {};
  const f = bootOn(fresh);
  assert.equal(f.migrate(), 0);
  assert.deepEqual(Object.keys(fresh), [f.DONE]);
  // Storage that is denied never throws.
  const denied = new Function('window', `${PREFS_SRC}\n${BOOT_SRC}\nreturn sectionSizeMigrateLegacy;`)({ get localStorage() { throw new Error('denied'); } });
  assert.doesNotThrow(() => denied());
});
