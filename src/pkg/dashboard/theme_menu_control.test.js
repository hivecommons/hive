// The segmented theme control (#23973 follow-up): a glyph button that toggles
// light/dark and a chevron button that opens the menu, plus the menu's single
// light/dark switch and the Skins row's current-skin label. Runs the shipped
// static-src functions in a vm against a small fake DOM: no browser, no server.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const read = (rel) => fs.readFileSync(path.join(__dirname, 'static-src', rel), 'utf8');

function classList() {
  const set = new Set();
  return {
    add(...names) { names.forEach((n) => set.add(n)); },
    remove(...names) { names.forEach((n) => set.delete(n)); },
    contains(name) { return set.has(name); },
    toggle(name, on) {
      const want = on === undefined ? !set.has(name) : !!on;
      if (want) set.add(name); else set.delete(name);
      return want;
    },
  };
}

function makeEl(id) {
  const attrs = {};
  const el = {
    id,
    hidden: false,
    textContent: '',
    style: {},
    classList: classList(),
    _children: new Map(),
    _items: [],
    _inWrap: false,
    _roles: [],
    getAttribute(n) { return Object.prototype.hasOwnProperty.call(attrs, n) ? attrs[n] : null; },
    setAttribute(n, v) { attrs[n] = String(v); },
    removeAttribute(n) { delete attrs[n]; },
    hasAttribute(n) { return Object.prototype.hasOwnProperty.call(attrs, n); },
    focus() { /* focus is asserted through closeThemeMenu's target only */ },
    addEventListener() {},
    querySelector(sel) { return this._children.get(sel) || null; },
    querySelectorAll(sel) {
      return this._items.filter((it) => sel.indexOf('[role="menuitem"]') >= 0 ? it._roles.indexOf('menuitem') >= 0 || it._roles.indexOf('menuitemcheckbox') >= 0 : false);
    },
    // Each container tests a distinct membership flag, so a click can be "in
    // the skin list" without also being "inside the dropdown wrapper".
    _containsProp: '_inWrap',
    contains(other) { return !!other && other[this._containsProp] === true; },
    closest() { return null; },
  };
  return el;
}

function loadLayoutTheme() {
  const src = read('js/layout.js');
  const startMark = '// ── Layout mode (Dark / Light) ──';
  const endMark = '// Body scroll-lock while ANY modal overlay is open';
  const start = src.indexOf(startMark);
  const end = src.indexOf(endMark);
  assert.ok(start >= 0 && end > start, 'layout.js theme block markers found');
  const block = src.slice(start, end);

  const store = new Map();
  const listeners = {};
  const doc = {
    readyState: 'complete',
    activeElement: null,
    body: makeEl('body'),
    addEventListener(type, fn) { (listeners[type] = listeners[type] || []).push(fn); },
    getElementById(id) { return byId[id] || null; },
    querySelector() { return null; },
    querySelectorAll(sel) { return sel === '.layout-toggle' ? [glyph] : []; },
  };

  const wrap = makeEl('oc-theme-menu-wrap');
  const menu = makeEl('oc-theme-menu');
  menu.hidden = true;
  const glyph = makeEl('oc-theme-btn');
  const glyphSpan = makeEl('theme-menu-glyph');
  glyph._children.set('.theme-menu-glyph', glyphSpan);
  const chevron = makeEl('oc-theme-menu-btn');
  const modeRow = makeEl('oc-theme-mode');
  const modeLabel = makeEl('oc-theme-mode-label');
  const coach = makeEl('skin-coach-btn');
  const skin = makeEl('oc-skin-btn');
  const skinMenu = makeEl('oc-skin-menu');
  skinMenu.hidden = true;
  skinMenu.setAttribute('hidden', '');
  skinMenu._containsProp = '_inSkinMenu';
  const modeItem = makeEl('oc-theme-mode');
  modeItem._roles = ['menuitemcheckbox'];
  const coachItem = makeEl('skin-coach-btn');
  coachItem._roles = ['menuitem'];
  [wrap, glyph, chevron, menu, modeItem, coachItem].forEach((e) => { e._inWrap = true; });
  menu._items = [modeItem, coachItem];

  const byId = {
    'oc-theme-menu-wrap': wrap,
    'oc-theme-menu': menu,
    'oc-theme-btn': glyph,
    'oc-theme-menu-btn': chevron,
    'oc-theme-mode': modeRow,
    'oc-theme-mode-label': modeLabel,
    'skin-coach-btn': coach,
    'oc-skin-btn': skin,
    'oc-skin-menu': skinMenu,
  };

  const window = {
    location: { href: 'https://example.test/' },
    hiveSkinCoachRecordDensityChange: null,
  };
  const ctx = vm.createContext({
    window,
    URL,
    document: doc,
    localStorage: {
      getItem: (k) => (store.has(k) ? store.get(k) : null),
      setItem: (k, v) => store.set(k, String(v)),
      removeItem: (k) => store.delete(k),
    },
  });
  vm.runInContext(block, ctx);

  const click = (node, opts = {}) => {
    const inWrap = opts.inWrap !== undefined ? opts.inWrap : true;
    const target = {
      _inWrap: inWrap,
      _inSkinMenu: opts.inSkinMenu === true,
      closest(sel) {
        if (sel === '#oc-theme-menu-btn' && node === chevron) return chevron;
        if (sel === '#oc-theme-btn' && node === glyph) return glyph;
        if (sel === '[data-action]') return opts.action ? node : null;
        if (sel.indexOf('#oc-theme-menu [role="menuitem"]') === 0) {
          if (node === modeItem) return null;
          if (node === coachItem) return coachItem;
          if (node === skin) return skin;
          return null;
        }
        return null;
      },
    };
    const ev = { target, preventDefault() {}, stopPropagation() {} };
    (listeners.click || []).forEach((fn) => fn(ev));
  };

  return { ctx, window, wrap, menu, glyph, glyphSpan, chevron, modeRow, modeLabel, modeItem, skin, skinMenu, store, click, listeners };
}

test('the chevron opens the menu without changing the theme', () => {
  const h = loadLayoutTheme();
  assert.equal(h.menu.hidden, true);
  h.click(h.chevron);
  assert.equal(h.menu.hidden, false, 'chevron click opens the menu');
  assert.equal(h.chevron.getAttribute('aria-expanded'), 'true', 'chevron advertises the open menu');
  assert.equal(h.store.has('hive-layout-mode'), false, 'chevron click must not persist a theme change');
});

test('the glyph toggles the theme and never opens the menu', () => {
  const h = loadLayoutTheme();
  // A glyph click must not open the menu in the capture handler; the delegated
  // toggleLayout action then flips the theme.
  h.click(h.glyph);
  assert.equal(h.menu.hidden, true, 'glyph click must not open the menu');
  h.ctx.toggleLayout();
  assert.equal(h.menu.hidden, true, 'toggling the theme leaves the menu shut');
  assert.equal(h.store.get('hive-layout-mode'), 'dark', 'glyph toggle persisted dark');
  assert.equal(h.glyphSpan.textContent, '☀', 'glyph shows the action, not the state');
});

test('the menu has one light/dark switch that reflects the current mode', () => {
  const h = loadLayoutTheme();
  h.ctx.applyLayout(h.ctx.getLayout());
  assert.equal(h.modeRow.getAttribute('aria-checked'), 'true', 'default light mode is on');
  assert.equal(h.modeLabel.textContent, 'Light mode');

  h.ctx.hiveToggleThemeMode();
  assert.equal(h.store.get('hive-layout-mode'), 'dark', 'switch routed through the same persistence');
  assert.equal(h.modeRow.getAttribute('aria-checked'), 'false', 'switch is off in dark mode');
  assert.equal(h.modeLabel.textContent, 'Dark mode');

  h.ctx.hiveToggleThemeMode();
  assert.equal(h.store.get('hive-layout-mode'), 'light');
  assert.equal(h.modeRow.getAttribute('aria-checked'), 'true');
});

test('the switch tracks a theme change made from the glyph button', () => {
  const h = loadLayoutTheme();
  h.ctx.applyLayout(h.ctx.getLayout());
  assert.equal(h.modeRow.getAttribute('aria-checked'), 'true');
  h.ctx.toggleLayout(); // the glyph button's action
  assert.equal(h.modeRow.getAttribute('aria-checked'), 'false', 'glyph toggle updated the switch state');
  assert.equal(h.modeLabel.textContent, 'Dark mode');
});

test('openThemeMenu refreshes the switch from the live mode', () => {
  const h = loadLayoutTheme();
  h.store.set('hive-layout-mode', 'dark');
  h.ctx.openThemeMenu(null);
  assert.equal(h.menu.hidden, false);
  assert.equal(h.modeRow.getAttribute('aria-checked'), 'false');
  assert.equal(h.modeLabel.textContent, 'Dark mode');
});

// ── Skins row as a submenu trigger ──────────────────────────────────────
test('clicking the Skins row opens the list but keeps the theme menu open', () => {
  const h = loadLayoutTheme();
  h.click(h.chevron);
  assert.equal(h.menu.hidden, false, 'theme menu opened');
  // The skins row is a role="menuitem" inside the dropdown, but it is the
  // submenu trigger: it must not trip the one-shot menuitem close.
  h.click(h.skin);
  assert.equal(h.menu.hidden, false, 'the theme menu stays open under the submenu');
});

test('a plain click inside the skins list keeps the theme menu open', () => {
  const h = loadLayoutTheme();
  h.click(h.chevron);
  h.skinMenu.removeAttribute('hidden'); // the submenu is open
  h.click(h.skin, { inWrap: false, inSkinMenu: true });
  assert.equal(h.menu.hidden, false, 'a click in the list counts as inside the dropdown');
});

test('a skin-action click in the list closes the theme menu too', () => {
  const h = loadLayoutTheme();
  h.click(h.chevron);
  h.skinMenu.removeAttribute('hidden');
  h.click(h.skin, { inWrap: false, inSkinMenu: true, action: true });
  assert.equal(h.menu.hidden, true, 'choosing a skin leaves both menus');
});

test('a click truly outside both menus closes the theme menu', () => {
  const h = loadLayoutTheme();
  h.click(h.chevron);
  h.skinMenu.removeAttribute('hidden');
  h.click(makeEl('elsewhere'), { inWrap: false, inSkinMenu: false });
  assert.equal(h.menu.hidden, true, 'outside clicks still dismiss the menu');
});

test('closing the theme menu dismisses the skin submenu with it', () => {
  const h = loadLayoutTheme();
  let closed = 0;
  h.window.hiveSkinCloseMenu = () => { closed++; };
  h.click(h.chevron); // open
  h.skinMenu.removeAttribute('hidden');
  h.click(h.chevron); // close via the chevron
  assert.equal(h.menu.hidden, true, 'the chevron closed the theme menu');
  assert.equal(closed, 1, 'the submenu is closed with its parent, not stranded');
});

// ── Skins row label ─────────────────────────────────────────────────────
function loadSkinRowLabel() {
  const src = read('js/skins.js');
  const grab = (name) => {
    const start = src.indexOf('function ' + name + '(');
    assert.ok(start >= 0, name + ' found');
    let i = src.indexOf('{', start);
    let depth = 0;
    for (; i < src.length; i++) {
      if (src[i] === '{') depth++;
      else if (src[i] === '}' && --depth === 0) return src.slice(start, i + 1);
    }
    throw new Error('unbalanced ' + name);
  };
  const label = makeEl('oc-skin-btn-label');
  const ctx = vm.createContext({
    document: { getElementById: (id) => (id === 'oc-skin-btn-label' ? label : null) },
  });
  vm.runInContext(grab('skinRowLabel') + '\n' + grab('updateThemeSkinRow'), ctx);
  return { ctx, label };
}

const skinsPayload = (over) => Object.assign({
  selection: { id: '', source: 'default' },
  skins: [{ id: 'basic', name: 'Basic View' }, { id: 'nord', name: 'Nord' }],
}, over);

test('the skins row says follow when the viewer follows the hive default', () => {
  const { ctx } = loadSkinRowLabel();
  assert.equal(ctx.skinRowLabel(skinsPayload()), 'Skins: follow');
});

test('the skins row names the selected skin from the picker catalogue', () => {
  const { ctx } = loadSkinRowLabel();
  assert.equal(ctx.skinRowLabel(skinsPayload({ selection: { id: 'basic', source: 'person' } })), 'Skins — Basic View');
  assert.equal(ctx.skinRowLabel(skinsPayload({ selection: { id: 'nord', source: 'person' } })), 'Skins — Nord');
});

test('a selected skin missing from the catalogue falls back to its id', () => {
  const { ctx } = loadSkinRowLabel();
  assert.equal(ctx.skinRowLabel(skinsPayload({ selection: { id: 'ghost', source: 'person' } })), 'Skins — ghost');
});

test('updateThemeSkinRow writes the label into the menu row', () => {
  const { ctx, label } = loadSkinRowLabel();
  ctx.updateThemeSkinRow(skinsPayload({ selection: { id: 'basic', source: 'person' } }));
  assert.equal(label.textContent, 'Skins — Basic View');
  ctx.updateThemeSkinRow(skinsPayload());
  assert.equal(label.textContent, 'Skins: follow');
});
