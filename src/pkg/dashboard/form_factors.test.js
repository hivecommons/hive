// Form-factor detection (RFC #22969 S-18): the RFC §5 detection table, the
// resolve order (?ff= override, viewer pin, detection) and the pin
// persistence, exercised without a browser the same way
// skin_engine.test.js loads its subject.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const read = (f) => fs.readFileSync(path.join(__dirname, 'static-src/js', f), 'utf8');

function loadFormFactors(globals) {
  const html = {
    attrs: {},
    setAttribute(k, v) { this.attrs[k] = v; },
    getAttribute(k) { return this.attrs[k]; },
  };
  const defaults = {
    window: {
      innerWidth: 1440,
      innerHeight: 900,
      location: { href: 'https://hive.test/dashboard' },
      addEventListener: () => {},
      dispatchEvent: () => {},
      matchMedia: () => ({ matches: false, addEventListener: () => {} }),
      requestAnimationFrame: () => {},
    },
    document: {
      documentElement: html,
      getElementById: () => null,
      addEventListener: () => {},
    },
    localStorage: {
      _s: {},
      getItem(k) { return Object.prototype.hasOwnProperty.call(this._s, k) ? this._s[k] : null; },
      setItem(k, v) { this._s[k] = String(v); },
      removeItem(k) { delete this._s[k]; },
    },
    CustomEvent: class CustomEvent {
      constructor(type, opts) { this.type = type; this.detail = opts && opts.detail; }
    },
    navigator: { maxTouchPoints: 0 },
  };
  const ctx = vm.createContext(Object.assign(defaults, globals || {}));
  vm.runInContext(read('form-factors.js') +
    '\nthis.detect = window.hiveFormFactorDetect; this.resolve = window.hiveFormFactor;' +
    '\nthis.current = window.hiveFormFactorCurrent; this.pin = window.hiveFormFactorPin;', ctx);
  ctx.html = html;
  return ctx;
}

test('detection table: the RFC §5 rows', () => {
  const ctx = loadFormFactors();
  const detect = ctx.detect;
  // phone: width < 640
  assert.equal(detect({ width: 390, height: 844, coarse: true }), 'phone');
  assert.equal(detect({ width: 360, height: 780, coarse: false }), 'phone');
  // phone: coarse pointer, portrait, under 820
  assert.equal(detect({ width: 768, height: 1024, coarse: true }), 'phone');
  // …but the same width in landscape is a tablet
  assert.equal(detect({ width: 1024, height: 768, coarse: true }), 'tablet');
  // tablet: coarse pointer 640–1366 (820×1180 and 1180×820 reference sizes)
  assert.equal(detect({ width: 820, height: 1180, coarse: true }), 'tablet');
  assert.equal(detect({ width: 1366, height: 1024, coarse: true }), 'tablet');
  // iPadOS desktop UA: fine pointer reported, but maxTouchPoints > 1
  assert.equal(detect({ width: 1180, height: 820, coarse: false, maxTouchPoints: 5 }), 'tablet');
  // desktop: fine pointer below 1920
  assert.equal(detect({ width: 1440, height: 900, coarse: false }), 'desktop');
  assert.equal(detect({ width: 1280, height: 800, coarse: false }), 'desktop');
  // wide: fine pointer at 1920 and up
  assert.equal(detect({ width: 1920, height: 1080, coarse: false }), 'wide');
  assert.equal(detect({ width: 3440, height: 1440, coarse: false }), 'wide');
  // tv: pointer-less and at least 1280, on a TV-signalling user agent
  assert.equal(detect({ width: 1920, height: 1080, pointerNone: true, tvUA: true }), 'tv');
  assert.equal(detect({ width: 1280, height: 720, pointerNone: true, tvUA: true }), 'tv');
  // tv: a pointer-less screen under 1280 is not a tv
  assert.equal(detect({ width: 1024, height: 768, pointerNone: true, tvUA: true }), 'desktop');
  // tv: pointer-less alone is not a tv — headless Chrome and desktops with
  // no pointing device attached also report (pointer: none), and handing
  // them the 10-foot layout (and the D-pad key handler) breaks desktop
  // keyboard UI (hivecommons/hive#23140). A TV browser with a vanilla
  // desktop UA pins ?ff=tv instead.
  assert.equal(detect({ width: 1440, height: 900, pointerNone: true, tvUA: false }), 'desktop');
  assert.equal(detect({ width: 1920, height: 1080, pointerNone: true, tvUA: false }), 'wide');
  // tv: tv-density display mode
  assert.equal(detect({ width: 1920, height: 1080, coarse: false, displayTV: true }), 'tv');
});

test('Split View and Slide Over widths resolve to phone or tablet by width', () => {
  const ctx = loadFormFactors();
  const detect = ctx.detect;
  // Slide Over and a one-third Split View are phone-width in either
  // orientation.
  assert.equal(detect({ width: 320, height: 1024, coarse: true }), 'phone');
  assert.equal(detect({ width: 320, height: 768, coarse: true }), 'phone');
  // A one-half Split View on an 11-inch iPad (507 wide) is phone, whether
  // the page is portrait or the split leaves a portrait-shaped window.
  assert.equal(detect({ width: 507, height: 1024, coarse: true }), 'phone');
  assert.equal(detect({ width: 507, height: 768, coarse: true }), 'phone');
  // A two-thirds split in portrait (678 wide) stays phone, while the same
  // window shape in landscape is a tablet and gets the two-column halves.
  assert.equal(detect({ width: 678, height: 1024, coarse: true }), 'phone');
  assert.equal(detect({ width: 981, height: 678, coarse: true }), 'tablet');
  // A 12.9-inch two-thirds window (981 wide, portrait height) is a tablet.
  assert.equal(detect({ width: 981, height: 1024, coarse: true }), 'tablet');
  // Full-screen reference sizes stay tablet.
  assert.equal(detect({ width: 1180, height: 820, coarse: true }), 'tablet');
  // Stage Manager and Split View on iPadOS with a trackpad report a fine
  // pointer, but maxTouchPoints > 1 keeps the touch rules on.
  assert.equal(detect({ width: 678, height: 1024, coarse: false, maxTouchPoints: 5 }), 'phone');
  assert.equal(detect({ width: 1180, height: 820, coarse: false, maxTouchPoints: 5 }), 'tablet');
});

test('resolve order: ?ff= override beats the pin and detection', () => {
  const ctx = loadFormFactors();
  assert.equal(ctx.resolve({ param: 'tv', stored: 'phone', detect: { width: 1440 } }), 'tv');
  assert.equal(ctx.resolve({ param: 'bogus', stored: 'phone', detect: { width: 1440 } }), 'phone');
  assert.equal(ctx.resolve({ param: '', stored: 'wide', detect: { width: 1440 } }), 'wide');
  assert.equal(ctx.resolve({ param: '', stored: '', detect: { width: 1440, coarse: false } }), 'desktop');
});

test('resolve order: a shared surface never inherits the viewer pin', () => {
  const ctx = loadFormFactors();
  assert.equal(ctx.resolve({ param: '', stored: 'phone', sharedSurface: true, detect: { width: 1440 } }), 'desktop');
});

test('boot writes data-ff and data-orient on the html element', () => {
  const ctx = loadFormFactors();
  assert.equal(ctx.html.attrs['data-ff'], 'desktop');
  assert.equal(ctx.html.attrs['data-orient'], 'landscape');
});

test('pin persists per hive and re-resolves', () => {
  const ctx = loadFormFactors();
  assert.equal(ctx.pin('phone'), true);
  assert.equal(ctx.current(), 'phone');
  assert.equal(ctx.localStorage._s['hive.skin.ff.local'], 'phone');
  // An invalid class is refused, not stored.
  assert.equal(ctx.pin('watch'), false);
  assert.equal(ctx.current(), 'phone');
  // Clearing returns to detection.
  assert.equal(ctx.pin(''), true);
  assert.equal(ctx.current(), 'desktop');
});

test('the ff change event fires only when the class changes', () => {
  const events = [];
  const ctx = loadFormFactors({
    window: {
      innerWidth: 1440,
      innerHeight: 900,
      location: { href: 'https://hive.test/' },
      addEventListener: () => {},
      dispatchEvent: (e) => events.push(e),
      matchMedia: () => ({ matches: false, addEventListener: () => {} }),
      requestAnimationFrame: (fn) => fn(),
    },
  });
  // apply() is invoked by the pin path; the boot already fired once for the
  // initial class, so a second identical resolve is silent and a new class
  // fires exactly one event.
  ctx.pin('tv');
  const before = events.length;
  ctx.pin('tv');
  assert.equal(events.length, before);
  ctx.pin('wide');
  assert.equal(events.length, before + 1);
  assert.equal(events[events.length - 1].detail.formFactor, 'wide');
});

test('long-press row menu: tablet opens the row actions, click proxies the original button', () => {
  const handlers = {};
  const body = { kids: [], appendChild(n) { n.parentNode = this; this.kids.push(n); }, removeChild(n) { this.kids = this.kids.filter((k) => k !== n); n.parentNode = null; } };
  const mkEl = () => ({
    attrs: {}, kids: [], style: {}, listeners: {},
    setAttribute(k, v) { this.attrs[k] = v; },
    getAttribute(k) { return this.attrs[k]; },
    appendChild(n) { n.parentNode = this; this.kids.push(n); this.firstChild = this.kids[0]; },
    addEventListener(t, fn) { this.listeners[t] = fn; },
    focus() {},
  });
  let clicked = 0;
  const btn = { disabled: false, getAttribute: (k) => (k === 'title' ? 'Delete' : null), textContent: 'x', click() { clicked++; } };
  const row = {
    querySelector: () => ({ querySelectorAll: () => [btn] }),
    querySelectorAll: () => [{ querySelectorAll: () => [btn] }],
    closest: () => null,
    parentElement: null,
  };
  const ctx = loadFormFactors({
    document: {
      documentElement: { attrs: {}, setAttribute(k, v) { this.attrs[k] = v; }, getAttribute(k) { return this.attrs[k]; } },
      body,
      createElement: mkEl,
      addEventListener: (t, fn) => { handlers[t] = fn; },
    },
  });
  ctx.pin('tablet');
  const menu = ctx.window.hiveRowActionMenu(row, 40, 50);
  assert.equal(menu.attrs.role, 'menu');
  assert.equal(menu.kids.length, 1);
  assert.equal(menu.kids[0].attrs.role, 'menuitem');
  assert.equal(menu.kids[0].textContent, 'Delete');
  menu.kids[0].listeners.click({ stopPropagation() {} });
  assert.equal(clicked, 1);
  assert.equal(body.kids.length, 0);
  // Escape dismisses an open menu
  ctx.window.hiveRowActionMenu(row, 1, 1);
  assert.equal(body.kids.length, 1);
  handlers.keydown({ key: 'Escape' });
  assert.equal(body.kids.length, 0);
  // desktop: no menu
  ctx.pin('desktop');
  assert.equal(ctx.window.hiveRowActionMenu(row, 1, 1), null);
});

test('long-press gestures: hold opens menu and swallows the release click; move/up cancel; contextmenu suppressed while pressing', () => {
  const handlers = {};
  const timers = [];
  const body = { kids: [], appendChild(n) { n.parentNode = this; this.kids.push(n); }, removeChild(n) { this.kids = this.kids.filter((k) => k !== n); n.parentNode = null; } };
  const mkEl = () => ({
    attrs: {}, kids: [], style: {}, listeners: {},
    className: '',
    setAttribute(k, v) { this.attrs[k] = v; },
    getAttribute(k) { return this.attrs[k]; },
    appendChild(n) { n.parentNode = this; this.kids.push(n); this.firstChild = this.kids[0]; },
    addEventListener(t, fn) { this.listeners[t] = fn; },
    focus() {},
  });
  let clicked = 0;
  const btn = { disabled: false, getAttribute: () => 'Delete', textContent: 'x', click() { clicked++; } };
  const box = { querySelectorAll: () => [btn] };
  const row = {
    querySelector: () => box,
    querySelectorAll: () => [box],
    closest: () => null,
    parentElement: null,
  };
  const target = { closest: () => null, querySelector: () => null, parentElement: row };
  const ctx = loadFormFactors({
    setTimeout: (fn) => { timers.push(fn); return timers.length; },
    clearTimeout: (id) => { timers[id - 1] = null; },
    document: {
      documentElement: { attrs: {}, setAttribute(k, v) { this.attrs[k] = v; }, getAttribute(k) { return this.attrs[k]; } },
      body,
      createElement: mkEl,
      addEventListener: (t, fn) => { handlers[t] = fn; },
    },
  });
  ctx.pin('tablet');

  // Press and hold: firing the 500ms timer opens the menu.
  handlers.pointerdown({ target, button: 0, clientX: 10, clientY: 10 });
  assert.equal(timers.length, 1);
  assert.equal(body.kids.length, 0);
  timers[0]();
  assert.equal(body.kids.length, 1, 'hold should open the row menu');

  // The click that follows the long-press is swallowed, not delivered.
  let swallowed = false;
  handlers.click({ target, preventDefault() { swallowed = true; }, stopPropagation() {} });
  assert.equal(swallowed, true);
  assert.equal(clicked, 0);

  // Move tolerance: a press moved beyond tolerance is cancelled before opening.
  handlers.pointerdown({ target, button: 0, clientX: 10, clientY: 10 });
  handlers.pointermove({ clientX: 100, clientY: 10 });
  assert.equal(timers[timers.length - 1], null, 'move beyond tolerance should clear the timer');

  // Release before the hold elapses cancels too.
  handlers.pointerdown({ target, button: 0, clientX: 10, clientY: 10 });
  handlers.pointerup({});
  assert.equal(timers[timers.length - 1], null, 'pointerup should clear the timer');

  // contextmenu is suppressed while a press is active on a row.
  handlers.pointerdown({ target, button: 0, clientX: 10, clientY: 10 });
  let prevented = false;
  handlers.contextmenu({ target, preventDefault() { prevented = true; } });
  assert.equal(prevented, true);
});
