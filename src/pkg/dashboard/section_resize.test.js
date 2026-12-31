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

// A declaration that bounds a height (height or max-height, not min-height).
const boundsHeight = body => {
  const m = /(?:^|[;{\s])(max-)?height\s*:\s*([^;]+)/.exec(body);
  return !!m && m[2].trim() !== 'auto' && m[2].trim() !== 'none';
};

test('no inner fixed-height scroller: the section\'s box is the only scroll box a section has', () => {
  // A live check of hivecommons/hive#27779 found lists still scrolling
  // inside their section's box: the Projects inbox list and the pill
  // columns in its cards, the Review queue panel and the pipeline columns,
  // and the Advisory journeys list. A rule that bounds one of these by
  // height and scrolls it is a scroll box inside the section's scroll box:
  // it hides rows behind its own edge and traps the wheel there (the same
  // wheel trap as overscroll-behavior: contain, one level down).
  const rules = cssRules();
  const panels = ['.yt-inbox-body', '.repo-pill-col', '.review-queue-panel', '.review-pipeline-cards', '.lc-journeys'];
  for (const panel of panels) {
    const bad = rules.filter(r => r.selector.split(',').some(sel => sel.includes(panel)) && boundsHeight(r.body) && scrolls(r.body));
    assert.deepEqual(bad.map(r => r.selector), [], panel + ' is a scroll box inside its section');
  }
  // The checker itself sees such a rule when there is one, and does not
  // take a bound without scrolling, or scrolling without a bound, for one.
  const bad = { selector: '.review-queue-panel', body: ' max-height: 520px; overflow-y: auto; ' };
  assert.ok(bad.selector.includes('.review-queue-panel') && boundsHeight(bad.body) && scrolls(bad.body));
  assert.ok(!boundsHeight(' margin-top: var(--sp-2); ') && !boundsHeight(' max-height: none; ') && !boundsHeight(' min-height: 0; '));
  assert.ok(!(boundsHeight(' padding: 0; ') && scrolls(' padding: 0; ')) && !(boundsHeight(' max-height: 420px; ') && scrolls(' padding: 0; ')));
});

// ---- heights saved by the removed mechanism --------------------------------
const PREFS_SRC = between('// ── Per-viewer dashboard preferences', '// ── View level before the first paint');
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

// ---- inner fixed-height scrollers (hivecommons/hive#27779) -------------------
// A list inside a section that caps its own height and scrolls is a scroll
// box inside the section's box: the reader has to scroll the inner one to its
// end before the outer one moves. A live check found four after the section
// boxes landed: the Projects inbox list, the review queue, the review
// pipeline columns and the lifecycle journeys list. They now grow to their
// content and the section scrolls.
//
// Every rule on the page that caps a height AND scrolls is listed here. A new
// one fails this test until it is either changed to grow with its content
// (when it is a list inside a section) or added to the list it belongs in.
// OVERLAYS are drawn over the page, not inside a section: menus, dialogs,
// tooltips, popovers.
const SCROLLER_OVERLAYS = [
  '.oc-version-menu', '.gh-setup-modal', '.config-tooltip.ham-chevron-tip', '.ham-merged-pop', '.ham-decision-pop', '.ham-train-pop',
  '.acmm-dialog', '.hive-dialog', '.hive-export-text', '.contributor-online-tooltip', '.model-combo-list',
  '.gh-auth-modal, .gh-setup-modal, .config-modal, .hive-dialog, .nous-config-dialog, .acmm-dialog',
  '#oc-help-menu, #oc-gh-user-menu', 'body.onboarding-gate-open .onboarding-gate', '.skin-coach-panel', '.skin-menu', '.skin-diff',
  '.oc-detail-summary', '.agent-card .agent-card-details', '.ev-explainer', '.feedback-preview', '.gov-bulk-preview',
  '.config-stats-list', '.config-pre', '.customers-picker-list', '.overview-repo-filter',
];
// PANES are inside a section and keep a height of their own: a block of
// preformatted text, a transcript or a log, a detail that opens on request,
// and the audit table (which has its own drag handle). These were not flagged
// by the live check; any of them that turns out to be a section's main list
// belongs with the four above, not here.
// The Meetings transcript and intents panes kept their height here until
// their rules moved to the sheet the page serves as its own file
// (static/meetings.css, #29081); this scan reads index.html only, so their
// entries left with them, like .flow-table and .wtw-detail before them.
const SCROLLER_PANES = [
  '.kick-outcome-list', '.doing', '.gov-pr-model-prlist ol', '.wf-json pre', '.twf-prompt pre, .twf-result pre',
  '.chat-raw-details pre', '.nous-lab-principles', '.kb-fact-list', '.inbox-transcript-text', '.inbox-folders-rail', '.inbox-reading-pre', '.inbox-reading',
  '.inbox-privacy-people', '#audit-panel.audit-resizable', '.run-log-pre',
  '.run-transcript-entry pre', '.run-markdown', '.run-detail-raw', '.sessions-log',
];
// Not a list: the banners above the one section on screen, capped so that
// several at once cannot leave the section without room (css/one-section.css).
SCROLLER_PANES.push('html.hive-one-section #dash-notices.one-notices-tall');
// The section box itself, and the hidden probe that measures its scrollbar.
const SCROLLER_SECTION = [
  'html.hive-sec-sized :is(#hive-dashboard-root, body) > :is([data-dashboard-section], #governor):not(.collapsed):not([hidden]):not(.dashboard-section-hidden):not(.hive-skin-hidden):not(.xp-section-hidden)',
  '.sec-gutter-probe',
];
// A rule that caps a height (height or max-height with a real value) and scrolls.
const capsHeight = body => {
  const m = /(?:^|[;\s])(?:max-)?height\s*:\s*([^;]+)/.exec(body);
  return !!m && !['auto', 'none', '100%'].includes(m[1].trim());
};
const cappedScrollers = () => cssRules().filter(r => scrolls(r.body) && capsHeight(r.body)).map(r => r.selector.replace(/\s+/g, ' '));

test('the four lists that scrolled inside their section no longer cap their height', () => {
  const rules = cssRules();
  for (const sel of ['.yt-inbox-body', '.review-queue-panel', '.review-pipeline-cards', '.lc-journeys']) {
    const own = rules.filter(r => r.selector.split(',').map(x => x.trim()).includes(sel));
    assert.ok(own.length > 0, sel + ' still has a rule');
    for (const r of own) {
      assert.ok(!scrolls(r.body), sel + ' must not scroll on its own: the section is the scroll box');
      assert.ok(!capsHeight(r.body), sel + ' must not cap its height');
    }
  }
});

test('every rule that caps a height and scrolls is a known overlay or pane: a new inner scroller fails here', () => {
  const known = new Set([...SCROLLER_OVERLAYS, ...SCROLLER_PANES, ...SCROLLER_SECTION]);
  const found = cappedScrollers();
  const unknown = [...new Set(found.filter(sel => !known.has(sel)))];
  assert.deepEqual(unknown, [], 'a rule caps its height and scrolls. If it is a list inside a dashboard section, let it grow (the section scrolls); if it is an overlay or a reading pane, add it to the list it belongs in');
  // The lists stay honest: an entry whose rule is gone is removed.
  const gone = [...known].filter(sel => !found.includes(sel));
  assert.deepEqual(gone, [], 'listed here but no longer on the page');
  // The checker sees the kind of rule it is for.
  assert.ok(capsHeight(' max-height: 520px; overflow-y: auto; ') && scrolls(' max-height: 520px; overflow-y: auto; '));
  assert.ok(capsHeight(' height: 65vh; ') && !capsHeight(' max-height: none; ') && !capsHeight(' min-height: 0; '));
});
