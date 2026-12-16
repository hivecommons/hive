// The skins quick-switcher list must open at its trigger.
//
// The list was pinned to the viewport's top-right corner (`.skin-menu`'s fixed
// right/top), which was right when the trigger was a topbar chip. The trigger
// now lives inside the centered avatar menu, so the pinned corner put the list
// across the page and under the mini gauges, nowhere near the row that opened
// it. skins.js anchors the open list to the trigger: a flyout on the dropdown's
// left, or below the trigger when there is no room, always inside the viewport.
// The <=768px full-width layout stays CSS's job.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const source = fs.readFileSync(path.join(__dirname, 'static-src/js/skins.js'), 'utf8');

function rect(left, top, width, height) {
  return { left, top, width, height, right: left + width, bottom: top + height, x: left, y: top };
}

function makeElement(id, box) {
  return {
    id,
    innerHTML: '',
    textContent: '',
    style: {},
    offsetWidth: 0,
    offsetHeight: 0,
    _attrs: {},
    getBoundingClientRect: () => box,
    hasAttribute(name) { return Object.prototype.hasOwnProperty.call(this._attrs, name); },
    setAttribute(name, value) { this._attrs[name] = String(value); },
    removeAttribute(name) { delete this._attrs[name]; },
    getAttribute(name) { return this._attrs[name] === undefined ? null : this._attrs[name]; },
    querySelectorAll() { return []; },
    contains() { return false; },
    addEventListener() {},
  };
}

function loadRuntime(opts) {
  const theme = makeElement('oc-theme-menu', opts.themeRect);
  const btn = makeElement('oc-skin-btn', opts.btnRect);
  const menu = makeElement('oc-skin-menu', rect(0, 0, 0, 0));
  menu.offsetWidth = opts.menuWidth;
  menu.offsetHeight = opts.menuHeight;
  menu._attrs.hidden = '';
  const elements = { 'oc-theme-menu': theme, 'oc-skin-btn': btn, 'oc-skin-menu': menu };
  const ctx = vm.createContext({
    URL,
    window: {
      innerWidth: opts.innerWidth,
      innerHeight: opts.innerHeight,
      location: { href: 'https://hive.example/dashboard', reload() {} },
      addEventListener() {},
      matchMedia: () => ({ matches: !!opts.mobile }),
    },
    document: {
      // 'loading' keeps init() off: these tests drive the placement directly.
      readyState: 'loading',
      addEventListener() {},
      dispatchEvent() {},
      getElementById: (id) => elements[id] || null,
      createElement: () => makeElement('created', rect(0, 0, 0, 0)),
      documentElement: makeElement('html', rect(0, 0, 0, 0)),
      head: { appendChild() {} },
    },
    navigator: {},
    history: { replaceState() {} },
    localStorage: { getItem: () => null, setItem() {}, removeItem() {}, key: () => null, length: 0 },
    fetch: () => Promise.reject(new Error('unused')),
  });
  vm.runInContext(
    source + '\nthis.place = window.hiveSkinPlaceMenu; this.toggle = window.toggleSkinMenu;',
    ctx
  );
  return { ctx, theme, btn, menu };
}

test('the list opens as a flyout on the dropdown\'s left, level with its trigger', () => {
  const rt = loadRuntime({
    themeRect: rect(900, 44, 280, 400),
    btnRect: rect(895, 263, 278, 35.5),
    menuWidth: 296,
    menuHeight: 420,
    innerWidth: 1280,
    innerHeight: 720,
  });
  rt.ctx.place(rt.menu, rt.btn);
  assert.equal(rt.menu.style.left, '598px', 'right edge sits one gap left of the dropdown');
  assert.equal(rt.menu.style.top, '263px', 'top aligns with the skins row');
  assert.equal(rt.menu.style.right, 'auto', 'the pinned corner must not fight the anchor');
});

test('with no room on the left the list drops below the trigger and stays in the viewport', () => {
  const rt = loadRuntime({
    themeRect: rect(100, 44, 280, 400),
    btnRect: rect(95, 263, 278, 35.5),
    menuWidth: 296,
    menuHeight: 420,
    innerWidth: 1280,
    innerHeight: 720,
  });
  rt.ctx.place(rt.menu, rt.btn);
  assert.equal(rt.menu.style.left, '77px', 'right-aligned under the trigger');
  assert.equal(rt.menu.style.top, '292px', 'clamped so the list ends inside the viewport');
});

test('a small viewport keeps the CSS full-width layout', () => {
  const rt = loadRuntime({
    themeRect: rect(20, 44, 240, 300),
    btnRect: rect(20, 200, 240, 34),
    menuWidth: 296,
    menuHeight: 420,
    innerWidth: 420,
    innerHeight: 720,
    mobile: true,
  });
  rt.menu.style.left = '7px';
  rt.ctx.place(rt.menu, rt.btn);
  assert.equal(rt.menu.style.left, '', 'inline anchoring is cleared on mobile');
  assert.equal(rt.menu.style.right, '');
});

test('no placement is attempted while the parent theme menu is hidden', () => {
  const rt = loadRuntime({
    themeRect: rect(900, 44, 280, 400),
    btnRect: rect(895, 263, 278, 35.5),
    menuWidth: 296,
    menuHeight: 420,
    innerWidth: 1280,
    innerHeight: 720,
  });
  rt.theme.setAttribute('hidden', ''); // the avatar menu closed under us
  rt.menu.style.left = '700px';
  rt.menu.style.top = '250px';
  rt.ctx.place(rt.menu, rt.btn);
  assert.equal(rt.menu.style.left, '700px', 'the list keeps its last good position');
  assert.equal(rt.menu.style.top, '250px', 'nothing is recomputed from a hidden parent');
  assert.ok(!('right' in rt.menu.style), 'no inline anchor is written');
});

test('opening the list places it as it appears', () => {
  const rt = loadRuntime({
    themeRect: rect(900, 44, 280, 400),
    btnRect: rect(895, 263, 278, 35.5),
    menuWidth: 296,
    menuHeight: 420,
    innerWidth: 1280,
    innerHeight: 720,
  });
  rt.ctx.toggle();
  assert.equal(rt.menu.hasAttribute('hidden'), false, 'the list is shown');
  assert.equal(rt.btn.getAttribute('aria-expanded'), 'true');
  assert.equal(rt.menu.style.left, '598px', 'placement happens on open, not on a later frame');
});

test('a hidden trigger does not move the list to the viewport corner', () => {
  const rt = loadRuntime({
    themeRect: rect(900, 44, 280, 400),
    btnRect: rect(0, 0, 0, 0),
    menuWidth: 296,
    menuHeight: 420,
    innerWidth: 1687,
    innerHeight: 1068,
  });
  rt.menu.style.left = '781px';
  rt.menu.style.top = '263px';
  rt.ctx.place(rt.menu, rt.btn);
  assert.equal(rt.menu.style.left, '781px', 'the last good anchor is kept');
  assert.equal(rt.menu.style.top, '263px');
  assert.ok(!('right' in rt.menu.style), 'nothing is rewritten while the trigger has no box');
});
