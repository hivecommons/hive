// #20679: expanding a customer opens the profile in place under the clicked
// row. The page must not jump to the profile (no scrollIntoView, no focus that
// scrolls), the clicked row keeps its screen position on expand and collapse,
// and the page only scrolls when the opened profile would be entirely
// off-screen, and then just enough to show its top.
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const src = fs.readFileSync(path.join(__dirname, 'static-src', 'js', 'customers.js'), 'utf8');

// Pull a top-level `[async] function name(...) {...}` out of the source by
// brace matching.
function fn(name) {
  let start = src.indexOf('function ' + name + '(');
  assert.ok(start >= 0, name + ' not found');
  if (src.slice(start - 'async '.length, start) === 'async ') start -= 'async '.length;
  let i = src.indexOf('{', src.indexOf(')', start));
  let depth = 0;
  for (; i < src.length; i++) {
    if (src[i] === '{') depth++;
    else if (src[i] === '}' && --depth === 0) return src.slice(start, i + 1);
  }
  throw new Error('unbalanced ' + name);
}

function constant(name) {
  const m = src.match(new RegExp('const ' + name + ' = [^;]+;'));
  assert.ok(m, name + ' not found');
  return m[0];
}

const NAMES = ['renderCustomers', 'customersRowEl', 'customersKeepRow', 'customersShow', 'customersOpen', 'customersToggle', 'customersClose'];
const HELPERS = ['customersRevealRow'];

const ABOVE_PX = 200; // section header and other sections above the list
const ROW_PX = 60;
const PROFILE_PX = 1200; // a profile taller than a phone or laptop screen
const DESKTOP = { w: 1280, h: 800 };
const PHONE = { w: 390, h: 640 };

// A fake page: the customers list laid out top to bottom under ABOVE_PX of
// other content, with the open customer's profile under its row. Replacing
// the panel's innerHTML re-lays the list from the current open state and,
// like a browser, leaves scrollY alone. shiftOnRender grows the content above
// the list on every re-draw, as the section summary line does when its text
// changes, so a row only stays put if the code puts it back.
function makePage(ids, viewport, scrollY, shiftOnRender) {
  const st = { scrollY, ids, open: '', log: [], focusOpts: [], intoView: 0, cardIntoView: [], above: ABOVE_PX };
  const itemTop = id => {
    let y = st.above;
    for (const x of st.ids) {
      if (x === id) return y - st.scrollY;
      y += ROW_PX + (x === st.open ? PROFILE_PX : 0);
    }
    return null;
  };
  const rect = (top, h) => ({ top, bottom: top + h, height: h });
  const makeItem = id => ({
    getAttribute: a => (a === 'data-customer-item' ? id : null),
    getBoundingClientRect: () => rect(itemTop(id), ROW_PX + (id === st.open ? PROFILE_PX : 0)),
    scrollIntoView: () => { st.intoView++; },
    querySelector: sel => {
      if (sel === '.customers-card') return { scrollIntoView: o => { st.cardIntoView.push([id, o]); } };
      if (sel === '.customers-profile' && id === st.open) return { getBoundingClientRect: () => rect(itemTop(id) + ROW_PX, PROFILE_PX), scrollIntoView: () => { st.intoView++; }, focus: o => st.focusOpts.push(o) };
      return null;
    },
  });
  const makeChevron = id => ({ getAttribute: a => (a === 'data-arg0' ? id : null), focus: o => st.focusOpts.push(o), scrollIntoView: () => { st.intoView++; } });
  const host = {
    contains: () => false,
    set innerHTML(v) { st.open = v; st.above += shiftOnRender || 0; },
    querySelectorAll: sel => {
      if (sel === '[data-customer-item]') return st.ids.map(makeItem);
      if (sel === '.row-chevron') return st.ids.map(makeChevron);
      return [];
    },
    querySelector: () => null,
  };
  const win = {
    get scrollY() { return st.scrollY; }, scrollX: 0, innerHeight: viewport.h, innerWidth: viewport.w,
    scrollBy: (x, y) => { st.scrollY += y; st.log.push(['scrollBy', y]); },
    scrollTo: (x, y) => { st.scrollY = y; st.log.push(['scrollTo', y]); },
  };
  const doc = {
    activeElement: null,
    documentElement: { clientHeight: viewport.h },
    getElementById: id => (id === 'customers-panel' ? host : null),
    querySelector: () => ({ scrollIntoView: () => { st.intoView++; } }),
  };
  const body = [
    constant('CUSTOMERS_ANCHOR_MIN_DELTA_PX'),
    constant('CUSTOMERS_REVEAL_PX'),
    'let _customersUi = { open: {}, expanded: {}, picker: "", profilePicker: false, focusRow: "", anchorRow: "" };',
    'let _customersOpen = null; let _customersError = ""; let _customersData = { enabled: true };',
    'function refreshSectionCardShell() {} function setSectionSummary() {} function customersSummaryText() { return ""; }',
    'function customersRoleDenied() { return false; }',
    'function customersListHtml() { return _customersOpen ? (_customersOpen.me ? "me" : _customersOpen.id) : ""; }',
    'function customersTimelineLoad() {} function fetchCustomers() { return Promise.resolve(); } function showToast(m) { throw new Error(m); }',
    'function customersRequest(method, p) { const id = decodeURIComponent(p.split("/").pop()); return Promise.resolve({ id: id, me: id === "me" }); }',
    ...NAMES.map(fn),
    ...HELPERS.map(fn),
    'return { customersToggle, customersOpen, renderCustomers, setEnabled: on => { _customersData = { enabled: on }; }, state: () => _customersOpen };',
  ].join('\n');
  const api = new Function('window', 'document', body)(win, doc);
  return { st, api, itemTop };
}

const flush = () => new Promise(r => setImmediate(r));

test('expanding a customer keeps the clicked row in place and does not scroll to the profile', async () => {
  for (const vp of [DESKTOP, PHONE]) {
    const page = makePage(['a', 'b', 'c', 'd'], vp, 300, 40);
    const before = page.itemTop('c');
    page.api.customersToggle('c');
    await flush();
    assert.strictEqual(page.api.state().id, 'c', 'the profile did not open');
    assert.strictEqual(page.itemTop('c'), before, 'the clicked row moved on screen (' + vp.w + 'px)');
    assert.strictEqual(page.st.cardIntoView.length, 0, 'the row was scrolled into view on a click on the row');
    assert.strictEqual(page.st.intoView, 0, 'scrollIntoView was called on expand');
    assert.ok(page.st.focusOpts.length > 0 && page.st.focusOpts.every(o => o && o.preventScroll === true), 'focus moved without preventScroll: ' + JSON.stringify(page.st.focusOpts));
  }
});

test('collapsing a customer keeps the row in place', async () => {
  const page = makePage(['a', 'b', 'c', 'd'], PHONE, 300, 40);
  page.api.customersToggle('c');
  await flush();
  const before = page.itemTop('c');
  page.st.focusOpts.length = 0;
  page.api.customersToggle('c');
  await flush();
  assert.strictEqual(page.api.state(), null, 'the profile did not close');
  assert.strictEqual(page.itemTop('c'), before, 'the row moved on collapse');
  assert.strictEqual(page.st.intoView, 0, 'scrollIntoView was called on collapse');
  assert.ok(page.st.focusOpts.every(o => o && o.preventScroll === true), 'focus moved without preventScroll on collapse');
});

test('opening a row below an open profile keeps the clicked row where it was', async () => {
  const page = makePage(['a', 'b', 'c', 'd'], DESKTOP, 0);
  page.api.customersToggle('a');
  await flush();
  // Scroll down to row d, past a's profile, and open it: a's profile folds
  // above d, which must not pull d up the screen.
  page.st.scrollY = 1300;
  const before = page.itemTop('d');
  page.api.customersToggle('d');
  await flush();
  assert.strictEqual(page.api.state().id, 'd');
  assert.strictEqual(page.itemTop('d'), before, 'the clicked row moved when a profile above it folded');
  assert.strictEqual(page.st.intoView, 0);
});

test('a profile that would open entirely off-screen scrolls just enough to show its top', async () => {
  // The last row sits at the very bottom of a phone screen: its profile
  // would start below the fold.
  const ROWS = 12;
  const ids = Array.from({ length: ROWS }, (_, i) => 'p' + i);
  const last = ids[ROWS - 1];
  const scrollY = ABOVE_PX + ROWS * ROW_PX - PHONE.h;
  const page = makePage(ids, PHONE, scrollY);
  const rowBefore = page.itemTop(last);
  assert.strictEqual(rowBefore + ROW_PX, PHONE.h, 'setup: the row should end at the bottom of the screen');
  page.api.customersToggle(last);
  await flush();
  const profileTop = page.itemTop(last) + ROW_PX;
  const reveal = Number(constant('CUSTOMERS_REVEAL_PX').match(/\d+/)[0]);
  assert.strictEqual(profileTop, PHONE.h - reveal, 'the profile top is not just inside the screen: ' + profileTop);
  assert.strictEqual(rowBefore - page.itemTop(last), reveal, 'the page scrolled more than needed to show the profile top');
  assert.strictEqual(page.st.intoView, 0);
});

test('the viewer\'s own "me" row also opens and folds in place', async () => {
  const page = makePage(['me', 'a', 'b'], PHONE, 100, 40);
  const before = page.itemTop('me');
  page.api.customersToggle('me');
  await flush();
  assert.ok(page.api.state() && page.api.state().me, 'the me profile did not open');
  assert.strictEqual(page.itemTop('me'), before, 'the me row moved on expand');
  page.api.customersToggle('me');
  await flush();
  assert.strictEqual(page.api.state(), null, 'the me profile did not fold');
  assert.strictEqual(page.itemTop('me'), before, 'the me row moved on collapse');
  assert.strictEqual(page.st.intoView + page.st.cardIntoView.length, 0);
});

test('a row the person scrolled away from is not chased with a scroll', async () => {
  // The row is below the screen when the profile arrives: nothing scrolls.
  const ROWS = 30;
  const ids = Array.from({ length: ROWS }, (_, i) => 'p' + i);
  const page = makePage(ids, PHONE, 0);
  page.api.customersToggle(ids[ROWS - 1]);
  await flush();
  assert.strictEqual(page.api.state().id, ids[ROWS - 1]);
  assert.deepStrictEqual(page.st.log, [], 'the page scrolled to a row that was off-screen: ' + JSON.stringify(page.st.log));
});

test('a profile opened from another profile\'s graph brings only its row into view', async () => {
  const page = makePage(['a', 'b', 'c', 'd'], DESKTOP, 0);
  // The graph node calls customersOpen with only the id.
  await page.api.customersOpen('d');
  assert.strictEqual(page.api.state().id, 'd');
  assert.deepStrictEqual(page.st.cardIntoView, [['d', { block: 'nearest' }]], 'the row was not brought into view: ' + JSON.stringify(page.st.cardIntoView));
  assert.strictEqual(page.st.intoView, 0, 'the whole profile was scrolled into view');
});

test('an expand whose re-draw stops early does not leave an anchor for a later refresh', async () => {
  // The last row ends at the bottom of a phone screen, so a stale anchor
  // would reveal its profile on the next background refresh.
  const ROWS = 12;
  const ids = Array.from({ length: ROWS }, (_, i) => 'p' + i);
  const page = makePage(ids, PHONE, ABOVE_PX + ROWS * ROW_PX - PHONE.h);
  page.api.setEnabled(false);
  page.api.customersToggle(ids[ROWS - 1]);
  await flush();
  page.api.setEnabled(true);
  page.api.renderCustomers();
  assert.deepStrictEqual(page.st.log, [], 'a background refresh scrolled the page: ' + JSON.stringify(page.st.log));
});

test('the open, toggle and close paths never call scrollIntoView', () => {
  for (const n of NAMES) assert.ok(!/scrollIntoView/.test(fn(n)), n + ' calls scrollIntoView');
  assert.ok(!/\.focus\(\)/.test(fn('renderCustomers').split('row-chevron')[1] || ''), 'the chevron focus must pass preventScroll');
});
