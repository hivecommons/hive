// Skin layout application (RFC #22969 S-16/S-17): js/skins.js applies the
// server's compiled layout — order, hide, collapse — to the DOM only, and
// this wave extends that apply with the grid spans, regions and widget
// chart preferences, marks the skin's arrangement as the layout menu's
// baseline (the "(modified)" state with Reset to skin) and wires the
// dashboard.skins.lock_layout policy. Exercised without a browser by
// loading skins.js in a vm and driving its exported apply path.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const read = (f) => fs.readFileSync(path.join(__dirname, 'static-src/js', f), 'utf8');

function makeEl(id) {
  return {
    id: id,
    children: [],
    parentNode: null,
    attrs: {},
    classes: new Set(),
    classList: {
      add(c) { this._el.classes.add(c); },
      remove(c) { this._el.classes.delete(c); },
      contains(c) { return this._el.classes.has(c); },
      _el: null,
    },
    getAttribute(n) { return Object.prototype.hasOwnProperty.call(this.attrs, n) ? this.attrs[n] : null; },
    setAttribute(n, v) { this.attrs[n] = String(v); },
    removeAttribute(n) { delete this.attrs[n]; },
    hasAttribute(n) { return Object.prototype.hasOwnProperty.call(this.attrs, n); },
    querySelectorAll(sel) {
      if (sel === ':scope > [data-dashboard-section]') return this.children.filter((c) => c.attrs['data-dashboard-section']);
      return [];
    },
    querySelector() { return null; },
    appendChild(ch) {
      if (ch.parentNode) ch.parentNode.children = ch.parentNode.children.filter((x) => x !== ch);
      ch.parentNode = this;
      this.children.push(ch);
      return ch;
    },
    contains() { return false; },
  };
}

function loadSkins(overrides) {
  const sections = ['overview-section', 'governor', 'runs-section', 'pr-throughput-section', 'faq-section'].map(makeEl);
  sections.forEach((s) => { s.attrs['data-dashboard-section'] = s.id; });
  const root = makeEl('hive-dashboard-root');
  sections.forEach((s) => { s.classList._el = s; root.appendChild(s); });
  const documentElement = makeEl('html');
  // Sidebar entries for the sections the pin tests exercise.
  const navItems = ['overview-section', 'faq-section'].map((id) => {
    const nav = makeEl('nav-' + id);
    nav.attrs['data-section'] = id;
    nav.classList._el = nav;
    return nav;
  });
  const calls = { spans: [], prefs: [], marked: [], locked: [] };
  const state = {
    window: {},
    document: {
      readyState: 'loading',
      documentElement,
      head: { appendChild: () => {} },
      getElementById: (id) => (id === 'hive-dashboard-root' ? root : (sections.find((s) => s.id === id) || null)),
      querySelector: (sel) => {
        const nav = sel.match(/^\.oc-nav-item\[data-section="(.+)"\]$/);
        if (nav) return navItems.find((n) => n.attrs['data-section'] === nav[1]) || null;
        return null;
      },
      createElement: () => makeEl('made'),
      addEventListener: () => {},
      dispatchEvent: () => true,
    },
    localStorage: {
      _s: {},
      getItem(k) { return Object.prototype.hasOwnProperty.call(this._s, k) ? this._s[k] : null; },
      setItem(k, v) { this._s[k] = String(v); },
      removeItem(k) { delete this._s[k]; },
    },
    fetch: () => Promise.resolve({ ok: true, json: () => Promise.resolve({}) }),
    CustomEvent: function (type, o) { this.type = type; this.detail = o && o.detail; },
    URL,
    setTimeout,
    clearTimeout,
    // Dashboard-side helpers the skin apply hands off to; recorders.
    dashboardApplySpansRegions: (snap) => { calls.spans.push(snap); },
    hiveSkinWidgetPrefs: (p) => { if (p !== undefined) calls.prefs.push(p); },
    dashboardMarkAppliedLayout: (kind, name, id, snap) => { calls.marked.push({ kind, name, id, snap }); },
    dashboardSetLayoutLocked: (v) => { calls.locked.push(v); },
    toggleSection: () => {},
    isSectionCollapsed: () => false,
  };
  const ctx = vm.createContext(Object.assign(state, overrides || {}));
  state.window.hiveSkinState = null;
  vm.runInContext(read('skins.js') + '\nthis.applyLayout = window.hiveSkinApplyLayout; this.hiveSkinSectionHidden = window.hiveSkinSectionHidden; this.hiveSkinRevealSection = window.hiveSkinRevealSection; this.hiveSkinPinnedSection = window.hiveSkinPinnedSection; this.skinState = window.hiveSkinState; this.refresh = window.hiveSkinRefresh;', ctx);
  ctx.sections = sections;
  ctx.navItems = navItems;
  ctx.root = root;
  ctx.calls = calls;
  return ctx;
}

test('applySkinLayout carries spans, regions and widget chart picks', () => {
  const ctx = loadSkins();
  ctx.skinState.payload = { effective: { id: 'clubanderson/honey-amp', name: 'Honey Amp' } };
  ctx.applyLayout({
    order: ['overview-section', 'governor'],
    hide: ['faq-section'],
    collapse: ['runs-section'],
    spans: { 'pr-throughput-section': 'half' },
    regions: { aside: ['governor'] },
    widgets: { 'throughput.trend': { chart: 'bars' } },
  });
  // The apply first restores (clearing geometry and picks), then applies:
  // the recorder sees the empty restore, then the skin's snapshot.
  assert.equal(ctx.calls.spans.length, 2);
  assert.equal(JSON.stringify(ctx.calls.spans[0]), '{}', 'the apply restores first');
  assert.equal(ctx.calls.spans[1].spans['pr-throughput-section'], 'half');
  assert.equal(JSON.stringify(ctx.calls.spans[1].regions.aside), JSON.stringify(['governor']));
  assert.equal(ctx.calls.prefs.length, 2);
  assert.equal(JSON.stringify(ctx.calls.prefs[0]), '{}');
  assert.equal(ctx.calls.prefs[1]['throughput.trend'].chart, 'bars');
  // The skin becomes the layout menu's applied baseline: "(modified)" and
  // Reset to skin track against it.
  assert.equal(ctx.calls.marked.length, 1);
  assert.equal(ctx.calls.marked[0].kind, 'skin');
  assert.equal(ctx.calls.marked[0].name, 'Honey Amp');
  const snap = ctx.calls.marked[0].snap;
  assert.equal(JSON.stringify(snap.layout.main.slice(0, 2)), JSON.stringify(['overview-section', 'governor']));
  assert.equal(snap.hidden['faq-section'], true);
  assert.equal(snap.collapsed['runs-section'], true);
  assert.equal(snap.hidden['overview-section'], undefined, 'the denylist section never hides');
  // The ephemeral hide still lands as a class, not stored state.
  const faq = ctx.sections.find((s) => s.id === 'faq-section');
  assert.ok(faq.classes.has('hive-skin-hidden'));
});

test('a layout with only spans, regions or widgets still applies', () => {
  const ctx = loadSkins();
  ctx.applyLayout({ spans: { governor: 'third' } });
  assert.equal(ctx.calls.spans.length, 2);
  assert.equal(ctx.calls.spans[1].spans.governor, 'third');
});

test('an empty layout restores the geometry and chart picks', () => {
  const ctx = loadSkins();
  ctx.applyLayout({ spans: { governor: 'third' }, widgets: { 'cost.trend': { chart: 'line' } } });
  assert.equal(ctx.calls.spans.length, 2);
  ctx.applyLayout(null);
  // restoreLayout cleared the picks before the empty guard returned.
  const lastSpans = ctx.calls.spans[ctx.calls.spans.length - 1];
  assert.equal(JSON.stringify(lastSpans), '{}', 'restoring must clear the spans');
  const lastPrefs = ctx.calls.prefs[ctx.calls.prefs.length - 1];
  assert.equal(JSON.stringify(lastPrefs), '{}', 'restoring must clear the widget chart picks');
});

test('refresh wires the lock_layout policy from the payload', async () => {
  const ctx = loadSkins({
    fetch: () => Promise.resolve({
      ok: true,
      json: () => Promise.resolve({ lock_layout: true, effective: {}, skins: [] }),
    }),
  });
  await ctx.refresh();
  assert.equal(ctx.calls.locked.length, 1, 'lock_layout must reach the dashboard lock');
  assert.equal(ctx.calls.locked[0], true);
});

// Regression: basic-view (an only-view skin) deliberately hides maintainer
// sections. Because the sidebar still lists those destinations, clicking one
// used to scroll to a display:none card and look like nothing happened. An
// explicit click must reveal the section for the session, and the reveal must
// survive the next skin apply (device change, skin refresh, level-up repaint).
test('an explicit click reveals a section an only-view skin hides, for the session', () => {
  const ctx = loadSkins();
  ctx.skinState.payload = { effective: { id: 'hive/basic-view', name: 'Basic View' } };
  const onlyView = { only: true, order: ['overview-section', 'governor'] };
  ctx.applyLayout(onlyView);
  const faq = ctx.sections.find((s) => s.id === 'faq-section');
  assert.equal(faq.classList.contains('hive-skin-hidden'), true, 'an only-view skin hides unlisted sections on first paint');
  assert.equal(ctx.hiveSkinSectionHidden('faq-section'), true);

  // A second apply keeps it hidden: this is the deliberate default.
  ctx.applyLayout(onlyView);
  assert.equal(faq.classList.contains('hive-skin-hidden'), true);

  // The viewer clicks FAQ in the sidebar: the section becomes visible and the
  // click is explained to them.
  assert.equal(ctx.hiveSkinRevealSection('faq-section'), true);
  assert.equal(faq.classList.contains('hive-skin-hidden'), false);
  assert.equal(ctx.hiveSkinSectionHidden('faq-section'), false);

  // A later skin apply must not re-hide a destination the viewer opened.
  ctx.applyLayout(onlyView);
  assert.equal(faq.classList.contains('hive-skin-hidden'), false, 'the reveal must survive a skin re-apply');

  // Revealing a section the skin already shows is a no-op, so the caller does
  // not show a misleading "hidden by skin" message.
  assert.equal(ctx.hiveSkinRevealSection('overview-section'), false);
});

// Regression (#27061): basic-view leads with customers-section, but the
// experience layer's level and tier matrix hides customers-section from
// beginner viewers, so the skin's lead section never showed. A layout may
// pin a section past that layer: the pin lifts the layer's hide from the
// section and its sidebar entry, survives re-applies, and clears when a
// layout without it applies.
test('a layout pin lifts the experience layer hide from the pinned section and its sidebar entry', () => {
  const ctx = loadSkins();
  ctx.skinState.payload = { effective: { id: 'hive/basic-view', name: 'Basic View' } };
  const faq = ctx.sections.find((s) => s.id === 'faq-section');
  const navFaq = ctx.navItems.find((n) => n.attrs['data-section'] === 'faq-section');
  // The experience layer (js/experience.js) hid both before the skin payload
  // arrived — the status frame usually wins that race.
  faq.classList.add('xp-section-hidden');
  navFaq.classList.add('xp-nav-hidden');

  // A layout that only pins still applies the pin.
  ctx.applyLayout({ pin: ['faq-section'] });
  assert.equal(ctx.hiveSkinPinnedSection('faq-section'), true, 'the pin must be recorded');
  assert.equal(faq.classList.contains('xp-section-hidden'), false, 'the pinned section must lose the experience hide');
  assert.equal(navFaq.classList.contains('xp-nav-hidden'), false, 'the pinned section keeps its sidebar entry');
  assert.equal(ctx.hiveSkinPinnedSection('governor'), false, 'unpinned sections are unaffected');

  // A later apply keeps the pin: this is the skin's standing choice.
  ctx.applyLayout({ pin: ['faq-section'], order: ['overview-section', 'faq-section'] });
  assert.equal(ctx.hiveSkinPinnedSection('faq-section'), true);

  // A layout without a pin clears it, so the experience layer owns the
  // section again.
  ctx.applyLayout({ order: ['overview-section'] });
  assert.equal(ctx.hiveSkinPinnedSection('faq-section'), false, 'a layout without a pin must clear it');
});
