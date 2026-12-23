// Inbox item card: the left-edge grab bar and the locked-item marking.
//
// The card used to be one big drag handle: hovering the title, the meta line,
// the chips or the action buttons showed the grab cursor, so the whole card
// looked draggable. Dragging files an item into a folder (the list reorders
// nothing), so the handle is now a narrow bar on the card's left edge and the
// rest of the card keeps its normal cursor and click targets.
//
// A locked item is marked on the card too, not only by its chip: a tint from
// the shared palette plus a decorative, aria-hidden watermark. Both come from
// the live payload on every render, so unlocking (the privacy dialog saves,
// then fetchInbox re-renders) drops them without a reload.
//
// These tests read the generated page the browser runs, plus the CSS sources,
// and pin those invariants.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const indexHtml = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');
const inboxCss = fs.readFileSync(path.join(__dirname, 'static-src', 'css', 'inbox.css'), 'utf8');
const tokensCss = fs.readFileSync(path.join(__dirname, 'static', 'tokens.css'), 'utf8');

// stripComments keeps selectors clean: an authoring note above a rule would
// otherwise be captured as part of it when scanning for cursor declarations.
function stripComments(css) { return css.replace(/\/\*[\s\S]*?\*\//g, ''); }

// ruleFor returns the declarations of the last rule with exactly this
// selector, which is the one the cascade applies.
function ruleFor(selector, css) {
  const source = stripComments(css || inboxCss);
  // Match the selector as a whole selector, not a suffix of a longer one
  // ("…-pointer-dragging .inbox-grab-bar {"). The previous non-space
  // character must open a selector list, not continue it.
  let found = -1;
  for (let i = source.indexOf(selector + ' {'); i >= 0; i = source.indexOf(selector + ' {', i + 1)) {
    let prev = i - 1;
    while (prev >= 0 && /\s/.test(source[prev])) prev--;
    if (prev < 0 || /[{};,]/.test(source[prev])) found = i;
  }
  assert.ok(found >= 0, 'rule not found: ' + selector);
  const open = source.indexOf('{', found);
  const close = source.indexOf('}', open);
  assert.ok(open > found && close > open, 'malformed rule: ' + selector);
  return source.slice(open + 1, close);
}

function extractFunction(name) {
  const start = indexHtml.indexOf('function ' + name + '(');
  assert.notEqual(start, -1, name + ' function exists');
  const brace = indexHtml.indexOf('{', start);
  let depth = 0;
  for (let i = brace; i < indexHtml.length; i++) {
    const ch = indexHtml[i];
    if (ch === '{') depth++;
    if (ch === '}') depth--;
    if (depth === 0) return indexHtml.slice(start, i + 1);
  }
  throw new Error('unterminated ' + name);
}

function cssContext(names) {
  const ctx = {
    escapeHtml: (s) => String(s == null ? '' : s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    inboxFoldersCanFile: () => true,
  };
  vm.createContext(ctx);
  for (const name of names) vm.runInContext(extractFunction(name), ctx);
  return ctx;
}

const lockedItem = { source: 'plaud', id: 'f_1', title: 'Andy friday meeting', private: true, access: ['ana', 'bo'] };
const unlockedItem = { source: 'plaud', id: 'f_1', title: 'Andy friday meeting', private: false, access: [] };

test('only the left-edge bar shows the grab cursor; the card body keeps a normal cursor', () => {
  assert.match(ruleFor('.inbox-grab-bar'), /cursor:\s*grab\b/, 'the bar is the grab handle');
  assert.match(ruleFor('body.inbox-pointer-dragging .inbox-grab-bar'), /cursor:\s*grabbing\b/, 'the bar shows grabbing during a drag');

  // Nothing else in the inbox stylesheet may claim a grab cursor: the card,
  // its title, its meta line and its buttons all keep their own cursor.
  const grabSelectors = [];
  for (const m of stripComments(inboxCss).matchAll(/([^{}]+)\{([^{}]*)\}/g)) {
    if (/cursor:\s*grab(bing)?\b/.test(m[2])) grabSelectors.push(m[1].trim());
  }
  assert.deepEqual(grabSelectors, ['.inbox-grab-bar', 'body.inbox-pointer-dragging .inbox-grab-bar']);

  const card = ruleFor('.inbox-item');
  assert.match(card, /cursor:\s*default/, 'the card body keeps the default cursor');
  assert.match(card, /position:\s*relative/, 'the card is the positioning box for the bar and the watermark');
  assert.doesNotMatch(stripComments(inboxCss), /\.inbox-item-draggable\s*\{[^}]*cursor:/, 'being filable is not a cursor state');
  assert.match(ruleFor('.inbox-title[role="button"]'), /cursor:\s*pointer/, 'the title keeps its click affordance');
});

test('the bar is the only drag handle: it is draggable, focusable and named for what dragging does', () => {
  const ctx = cssContext(['inboxItemGrabBarHtml']);
  const bar = ctx.inboxItemGrabBarHtml(lockedItem);
  assert.match(bar, /class="inbox-grab-bar"/);
  assert.match(bar, /draggable="true"/, 'the bar itself starts the drag');
  assert.match(bar, /data-inbox-drag="plaud\/f_1"/, 'the bar carries the dragged item key');
  assert.match(bar, /tabindex="0"/, 'discoverable and reachable by keyboard');
  assert.match(bar, /role="button"/);
  assert.match(bar, /aria-label="[^"]*folder[^"]*"/, 'the name says what dragging does: file into a folder');
  assert.match(bar, /data-keydown-action="inboxMoveMenu"/, 'Enter opens the existing Move to folder menu');

  // Without the folder rail there is nothing to file into, so no bar.
  ctx.inboxFoldersCanFile = () => false;
  assert.equal(ctx.inboxItemGrabBarHtml(lockedItem), '');
});

test('the card element itself is not draggable any more', () => {
  const card = extractFunction('inboxItemHtml');
  assert.doesNotMatch(card, /draggable="true"/, 'the card must not be a drag handle');
  assert.doesNotMatch(card, /data-inbox-drag="/, 'the drag key lives on the bar, not the card');
  assert.match(card, /inboxItemGrabBarHtml\(it\)/, 'the card renders the bar');
  // The bar markup is built in exactly one place: the drag module.
  assert.equal((indexHtml.match(/data-inbox-drag="/g) || []).length, 1);
});

test('a locked item gets the private class and an aria-hidden watermark; unlocking removes both', () => {
  const ctx = cssContext(['inboxItemPrivateClass', 'inboxItemPrivateWatermarkHtml']);
  assert.equal(ctx.inboxItemPrivateClass(lockedItem), ' is-private');

  const watermark = ctx.inboxItemPrivateWatermarkHtml(lockedItem);
  assert.match(watermark, /class="inbox-private-watermark"/);
  assert.match(watermark, /aria-hidden="true"/, 'the watermark is never announced');
  assert.match(watermark, />private</);
  assert.doesNotMatch(watermark, /data-action|tabindex|role=|href=/, 'the watermark is not interactive');

  // Unlocking is a re-render from the live payload: the same functions with
  // the item no longer private yield neither marker, so both disappear at once.
  assert.equal(ctx.inboxItemPrivateClass(unlockedItem), '');
  assert.equal(ctx.inboxItemPrivateWatermarkHtml(unlockedItem), '');
  // And the unlock path re-renders without a page reload.
  assert.match(extractFunction('inboxPrivacySave'), /await fetchInbox\(\)/);

  // The card wiring reads both helpers on every render.
  const card = extractFunction('inboxItemHtml');
  assert.match(card, /inboxItemPrivateClass\(it\)/);
  assert.match(card, /inboxItemPrivateWatermarkHtml\(it\)/);
});

test('locked state reaches assistive tech through the chip, not the watermark', () => {
  const ctx = cssContext(['inboxItemPrivacyPillHtml']);
  const pill = ctx.inboxItemPrivacyPillHtml(lockedItem);
  assert.match(pill, /private/, 'the chip carries the word a screen reader hears');
  assert.match(pill, /private \(2\)/, 'the chip counts who can see it');
  assert.doesNotMatch(pill, /aria-hidden/, 'the chip stays in the accessibility tree');
  assert.equal(ctx.inboxItemPrivacyPillHtml(unlockedItem), '');
});

test('the private tint and the watermark ink come from the token layer, never a literal colour', () => {
  assert.match(tokensCss, /--inbox-private-tint:\s*color-mix\([^;]*var\(--purple\)/);
  assert.match(tokensCss, /--inbox-private-watermark-ink:\s*color-mix\([^;]*var\(--purple\)/);

  const tint = ruleFor('.inbox-item.is-private');
  assert.match(tint, /background:\s*var\(--inbox-private-tint\)/);
  assert.doesNotMatch(tint, /#[0-9a-fA-F]{3,8}\b|\brgba?\(|\bhsla?\(/, 'no hardcoded colour');

  const watermark = ruleFor('.inbox-private-watermark');
  assert.match(watermark, /pointer-events:\s*none/);
  assert.match(watermark, /font-size:\s*var\(--fs-2xs/);
  assert.match(watermark, /color:\s*var\(--inbox-private-watermark-ink\)/);
  assert.doesNotMatch(watermark, /#[0-9a-fA-F]{3,8}\b|\brgba?\(|\bhsla?\(/, 'no hardcoded colour');
});

test('the watermark paints under the card content, so the real text keeps its contrast', () => {
  const above = ruleFor('.inbox-item.is-private > .inbox-check, .inbox-item.is-private > .inbox-icon, .inbox-item.is-private > .kb-fact-body');
  assert.match(above, /z-index:\s*var\(--inbox-watermark-content-z\)/);
  const watermark = ruleFor('.inbox-private-watermark');
  assert.match(watermark, /z-index:\s*var\(--inbox-watermark-z\)/);
  // The content layer sits above the watermark layer.
  const layer = (name) => Number((tokensCss.match(new RegExp(name + ':\\s*(\\d+)')) || [])[1]);
  assert.ok(layer('--inbox-watermark-content-z') > layer('--inbox-watermark-z'));
});

test('the new affordances add no motion', () => {
  for (const selector of ['.inbox-grab-bar', '.inbox-grab-grip', '.inbox-private-watermark', '.inbox-item.is-private']) {
    const rule = ruleFor(selector);
    assert.doesNotMatch(rule, /\btransition\b|\banimation\b/, selector + ' must not animate');
  }
});
