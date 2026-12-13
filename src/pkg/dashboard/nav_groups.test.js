// Tests for static-src/js/nav-groups.js (#23547): order normalization,
// hidden-group preservation & skipping, heading grip/move controls, layout
// lock and display-mode non-persistence.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const readSrc = (rel) => fs.readFileSync(path.join(__dirname, 'static-src', rel), 'utf8');

function makeClassList(el) {
  return {
    add(...cs) { cs.forEach((c) => el._classes.add(c)); },
    remove(...cs) { cs.forEach((c) => el._classes.delete(c)); },
    toggle(c, force) {
      if (force === undefined) {
        if (el._classes.has(c)) { el._classes.delete(c); return false; }
        el._classes.add(c); return true;
      }
      if (force) { el._classes.add(c); return true; }
      el._classes.delete(c); return false;
    },
    contains(c) { return el._classes.has(c); },
  };
}

function makeEl(tag, opts) {
  const o = opts || {};
  const el = {
    tagName: String(tag || 'DIV').toUpperCase(),
    id: o.id || '',
    type: o.type || '',
    _classes: new Set(o.classes || []),
    attrs: Object.assign({}, o.attrs || {}),
    dataset: {},
    style: Object.assign({}, o.style || {}),
    children: [],
    parentElement: null,
    hidden: !!o.hidden,
    disabled: !!o.disabled,
    draggable: !!o.draggable,
    title: o.title || '',
    _text: o.textContent || '',
    _listeners: {},
    _doc: o.doc || null,
    get className() { return Array.from(this._classes).join(' '); },
    set className(v) {
      this._classes = new Set(String(v || '').split(/\s+/).filter(Boolean));
    },
    get textContent() {
      if (this.children.length === 0) return this._text;
      return this._text + this.children.map((c) => c.textContent).join('');
    },
    set textContent(v) {
      this._text = String(v == null ? '' : v);
      this.children = [];
    },
    getAttribute(n) {
      if (n === 'id') return this.id || null;
      return Object.prototype.hasOwnProperty.call(this.attrs, n) ? this.attrs[n] : null;
    },
    setAttribute(n, v) {
      if (n === 'id') this.id = String(v);
      this.attrs[n] = String(v);
      if (n === 'hidden') this.hidden = true;
    },
    removeAttribute(n) {
      delete this.attrs[n];
      if (n === 'hidden') this.hidden = false;
    },
    hasAttribute(n) {
      if (n === 'hidden' && this.hidden) return true;
      return Object.prototype.hasOwnProperty.call(this.attrs, n);
    },
    appendChild(ch) {
      if (ch.parentElement) ch.parentElement.children = ch.parentElement.children.filter((x) => x !== ch);
      ch.parentElement = this;
      this.children.push(ch);
      return ch;
    },
    insertBefore(ch, before) {
      if (ch.parentElement) ch.parentElement.children = ch.parentElement.children.filter((x) => x !== ch);
      ch.parentElement = this;
      const idx = before ? this.children.indexOf(before) : -1;
      if (idx < 0) this.children.push(ch);
      else this.children.splice(idx, 0, ch);
      return ch;
    },
    matches(sel) {
      return sel.split(',').some((part) => {
        const s = part.trim();
        if (!s) return false;
        const mAttr = s.match(/^([.\w-]*)(\[([\w-]+)(?:="([^"]*)")?\])$/);
        if (mAttr) {
          const base = mAttr[1];
          const attr = mAttr[3];
          const val = mAttr[4];
          if (base && !this.matches(base)) return false;
          if (!this.hasAttribute(attr)) return false;
          return val === undefined ? true : this.getAttribute(attr) === val;
        }
        if (s.startsWith('.')) return this._classes.has(s.slice(1));
        if (s.startsWith('#')) return this.id === s.slice(1);
        return this.tagName === s.toUpperCase();
      });
    },
    closest(sel) {
      let cur = this;
      while (cur) {
        if (cur.matches(sel)) return cur;
        cur = cur.parentElement;
      }
      return null;
    },
    querySelectorAll(sel) {
      const out = [];
      const walk = (node) => {
        for (const ch of node.children) {
          if (ch.matches(sel)) out.push(ch);
          walk(ch);
        }
      };
      walk(this);
      return out;
    },
    querySelector(sel) {
      return this.querySelectorAll(sel)[0] || null;
    },
    addEventListener(type, fn) {
      if (!this._listeners[type]) this._listeners[type] = [];
      this._listeners[type].push(fn);
    },
    dispatchClick(target) {
      let stopped = false;
      let prevented = false;
      const ev = {
        target: target || this,
        stopPropagation() { stopped = true; },
        preventDefault() { prevented = true; },
      };
      let cur = target || this;
      while (cur && !stopped) {
        for (const fn of (cur._listeners.click || [])) fn.call(cur, ev);
        cur = cur.parentElement;
      }
      return { stopped, prevented };
    },
    focus() {
      if (this._doc && !this.disabled && !this.hidden) this._doc.activeElement = this;
    },
  };
  el.classList = makeClassList(el);
  return el;
}

function buildHarness(opts) {
  const o = opts || {};
  const lsData = Object.assign({}, o.localStorage || {});
  const byId = {};
  const doc = {
    readyState: 'loading',
    activeElement: null,
    _listeners: {},
    body: null,
    getElementById(id) { return byId[id] || null; },
    createElement(tag) { return makeEl(tag, { doc }); },
    addEventListener(type, fn) {
      if (!this._listeners[type]) this._listeners[type] = [];
      this._listeners[type].push(fn);
    },
    fireReady() {
      this.readyState = 'complete';
      for (const fn of (this._listeners.DOMContentLoaded || [])) fn();
    },
  };
  const body = makeEl('body', { doc });
  if (o.locked) body.classList.add('dashboard-layout-locked');
  doc.body = body;

  const live = makeEl('div', { id: 'dashboard-layout-live', doc });
  byId[live.id] = live;

  const sidebar = makeEl('nav', { id: 'oc-sidebar', classes: ['oc-sidebar'], doc });
  byId[sidebar.id] = sidebar;
  sidebar.appendChild(makeEl('div', { classes: ['oc-sidebar-logo'], doc }));

  const groups = o.groups || [
    { id: 'dashboard-section-nav-group', label: 'Dashboard', items: [{ section: 'overview-section' }] },
    { id: 'collaborate-nav-group', label: 'Collaborate', items: [{ section: 'inbox-section' }] },
    { id: 'oc-agent-nav-group', label: 'Agents', items: [{ section: 'agents-section' }] },
    { id: 'resources-nav-group', label: 'Resources', items: [{ section: 'repos-section', display: 'none' }, { section: 'contributors-section', display: 'none' }] },
    { id: 'intelligence-nav-group', label: 'Intelligence', items: [{ section: 'advisory-section' }] },
    { id: 'pull-requests-nav-group', label: 'Pull requests', items: [{ section: 'review-queue-section' }] },
    { id: 'usage-nav-group', label: 'Usage', items: [{ section: 'token-panel' }] },
    { id: 'troubleshooting-nav-group', label: 'Troubleshooting', items: [{ section: 'debug-section' }] },
    { id: 'help-nav-group', label: 'Help', items: [{ section: 'faq-section' }] },
    { id: 'community-nav-group', label: 'Community', items: [{ href: 'https://hivecommons.dev/discord' }] },
    { id: 'hf-nav-group', label: 'Filters', hidden: true, items: [] },
  ];

  groups.forEach((g) => {
    const gEl = makeEl('div', { id: g.id, classes: ['oc-nav-group'], hidden: !!g.hidden, doc });
    byId[g.id] = gEl;
    const lbl = makeEl('div', { classes: ['oc-nav-label'], textContent: g.label, doc });
    gEl.appendChild(lbl);
    (g.items || []).forEach((it) => {
      const attrs = {};
      if (it.section) attrs['data-section'] = it.section;
      if (it.href) attrs.href = it.href;
      const itemEl = makeEl('a', {
        classes: ['oc-nav-item'].concat(it.xpHidden ? ['xp-nav-hidden'] : []),
        attrs,
        hidden: !!it.hidden,
        style: it.display ? { display: it.display } : {},
        doc,
      });
      gEl.appendChild(itemEl);
    });
    sidebar.appendChild(gEl);
  });

  const gauges = makeEl('div', { id: 'system-gauges', classes: ['system-gauges'], doc });
  byId[gauges.id] = gauges;
  sidebar.appendChild(gauges);

  const footer = makeEl('div', { classes: ['oc-sidebar-footer'], doc });
  sidebar.appendChild(footer);

  const localStorage = {
    getItem(k) { return Object.prototype.hasOwnProperty.call(lsData, k) ? lsData[k] : null; },
    setItem(k, v) { lsData[k] = String(v); },
    removeItem(k) { delete lsData[k]; },
  };

  let displayMode = !!o.displayMode;
  const announcements = [];
  let layoutMenuUpdates = 0;

  const ctx = vm.createContext({
    document: doc,
    localStorage,
    window: {
      hiveDisplayMode: () => displayMode,
    },
    dashboardLayoutAnnounce(msg) { announcements.push(msg); live.textContent = msg; },
    dashboardUpdateLayoutMenuState() { layoutMenuUpdates++; },
    setDisplayMode(v) { displayMode = !!v; },
  });
  vm.runInContext(readSrc('js/nav-groups.js'), ctx);
  doc.fireReady();
  return {
    ctx,
    doc,
    body,
    sidebar,
    byId,
    live,
    lsData,
    announcements,
    getLayoutMenuUpdates: () => layoutMenuUpdates,
  };
}

test('navGroupsNormalizeOrder drops unknown and duplicate ids and slots missing groups next to default neighbour', () => {
  const h = buildHarness();
  const def = ['g1', 'g2', 'g3', 'g4', 'g5'];
  const got = Array.from(h.ctx.navGroupsNormalizeOrder({ v: 9, order: ['g4', 'unknown', 'g2', 'g4', 'stale-group'] }, def));
  // Missing: g1 (before g2), g3 (after g2), g5 (after g4).
  assert.deepEqual(got, ['g4', 'g5', 'g1', 'g2', 'g3']);

  const withFirstMissing = Array.from(h.ctx.navGroupsNormalizeOrder(['g3', 'g2'], ['g1', 'g2', 'g3']));
  assert.deepEqual(withFirstMissing, ['g3', 'g1', 'g2']);

  const realDefault = Array.from(h.ctx.NAV_GROUP_DEFAULT_ORDER);
  const olderSaved = realDefault.filter((id) => id !== 'intelligence-nav-group');
  const upgraded = Array.from(h.ctx.navGroupsNormalizeOrder(olderSaved, realDefault));
  assert.equal(upgraded.indexOf('intelligence-nav-group'), upgraded.indexOf('resources-nav-group') + 1,
    'newly added group slots directly after its preceding default neighbour, not at the end');
});

test('every group heading shows grip and move buttons that are not navigation links', () => {
  const h = buildHarness();
  const css = readSrc('css/sidebar.css');
  const lockCss = readSrc('css/skin-layout.css');

  // CSS visibility rules: hover/focus on desktop, always on touch, hidden on layout lock.
  assert.ok(css.includes('.oc-nav-label:hover .oc-nav-group-drag-handle'));
  assert.ok(css.includes('.oc-nav-label:focus-within .oc-nav-group-controls'));
  assert.ok(css.includes('@media (hover: none), (pointer: coarse)'));
  assert.ok(lockCss.includes('body.dashboard-layout-locked .oc-nav-group-drag-handle'));
  assert.ok(lockCss.includes('body.dashboard-layout-locked .oc-nav-group-move-btn'));

  h.sidebar.querySelectorAll('.oc-nav-group').forEach((g) => {
    const grip = g.querySelector('.oc-nav-group-drag-handle');
    const up = g.querySelector('[data-nav-group-move="up"]');
    const down = g.querySelector('[data-nav-group-move="down"]');
    assert.ok(grip, g.id + ' has grip');
    assert.ok(up, g.id + ' has Move up');
    assert.ok(down, g.id + ' has Move down');
    [grip, up, down].forEach((btn) => {
      assert.equal(btn.tagName, 'BUTTON');
      assert.equal(btn.type, 'button');
      assert.equal(btn.getAttribute('data-stop'), '1');
      assert.ok(!btn.classList.contains('oc-nav-item'), 'must not be .oc-nav-item');
      assert.equal(btn.getAttribute('href'), null, 'must not have href');
      assert.equal(btn.getAttribute('data-section'), null, 'must not have data-section');
      assert.equal(btn.getAttribute('data-action'), null, 'must not trigger ocNavigate');
    });
  });

  // Clicking the grip stops propagation and changes no order.
  const before = Array.from(h.ctx.navGroupsCurrentDomOrder());
  const grip = h.byId['dashboard-section-nav-group'].querySelector('.oc-nav-group-drag-handle');
  const res = h.sidebar.dispatchClick(grip);
  assert.equal(res.stopped, true);
  assert.equal(res.prevented, true);
  assert.deepEqual(Array.from(h.ctx.navGroupsCurrentDomOrder()), before);
});

test('Move up/down moves whole group one visible position, skips hidden groups, disables ends, and preserves link membership', () => {
  const h = buildHarness();
  // Resources (all links display:none) and Filters (no links) are hidden.
  assert.equal(h.byId['resources-nav-group'].hidden, true);
  assert.equal(h.byId['hf-nav-group'].hidden, true);

  // First visible group (Dashboard) has Move up disabled; last visible (Community) has Move down disabled.
  assert.equal(h.byId['dashboard-section-nav-group'].querySelector('[data-nav-group-move="up"]').disabled, true);
  assert.equal(h.byId['dashboard-section-nav-group'].querySelector('[data-nav-group-move="down"]').disabled, false);
  assert.equal(h.byId['community-nav-group'].querySelector('[data-nav-group-move="up"]').disabled, false);
  assert.equal(h.byId['community-nav-group'].querySelector('[data-nav-group-move="down"]').disabled, true);

  // Move Agents down -> skips hidden Resources and lands after Intelligence.
  const agentDown = h.byId['oc-agent-nav-group'].querySelector('[data-nav-group-move="down"]');
  h.sidebar.dispatchClick(agentDown);
  const orderAfterDown = Array.from(h.ctx.navGroupsCurrentDomOrder());
  assert.equal(orderAfterDown[0], 'dashboard-section-nav-group');
  assert.equal(orderAfterDown[1], 'collaborate-nav-group');
  assert.equal(orderAfterDown[2], 'resources-nav-group', 'hidden group keeps its place');
  assert.equal(orderAfterDown[3], 'intelligence-nav-group');
  assert.equal(orderAfterDown[4], 'oc-agent-nav-group');
  assert.equal(h.doc.activeElement, agentDown, 'focus stays on Move down button');
  assert.match(h.live.textContent, /Agents group, position 4 of 9/);

  // Group still owns the exact same links and sidebar logo/footer stay anchored.
  assert.deepEqual(
    h.byId['oc-agent-nav-group'].querySelectorAll('.oc-nav-item').map((x) => x.getAttribute('data-section')),
    ['agents-section']
  );
  assert.ok(h.sidebar.children[0].classList.contains('oc-sidebar-logo'));
  assert.equal(h.sidebar.children[h.sidebar.children.length - 2].id, 'system-gauges');

  // Move Dashboard up (disabled) does nothing.
  const dashUp = h.byId['dashboard-section-nav-group'].querySelector('[data-nav-group-move="up"]');
  h.sidebar.dispatchClick(dashUp);
  assert.deepEqual(Array.from(h.ctx.navGroupsCurrentDomOrder()), orderAfterDown);

  // Move Collaborate up -> becomes first visible group; Move up becomes disabled and focus moves to grip.
  const collabUp = h.byId['collaborate-nav-group'].querySelector('[data-nav-group-move="up"]');
  h.sidebar.dispatchClick(collabUp);
  assert.equal(h.ctx.navGroupsCurrentDomOrder()[0], 'collaborate-nav-group');
  assert.equal(collabUp.disabled, true);
  assert.equal(h.byId['dashboard-section-nav-group'].querySelector('[data-nav-group-move="up"]').disabled, false);
  assert.equal(h.doc.activeElement, h.byId['collaborate-nav-group'].querySelector('.oc-nav-group-drag-handle'));

  // Hidden group becomes visible again -> appears at its saved position (index 2, between Dashboard and Intelligence).
  h.byId['resources-nav-group'].querySelectorAll('.oc-nav-item').forEach((el) => { el.style.display = ''; });
  h.ctx.navGroupsRefresh();
  assert.equal(h.byId['resources-nav-group'].hidden, false);
  assert.equal(Array.from(h.ctx.navGroupsCurrentDomOrder()).indexOf('resources-nav-group'), 2);
});

test('hidden groups keep saved position across reload', () => {
  const saved = [
    'dashboard-section-nav-group',
    'hf-nav-group',
    'collaborate-nav-group',
    'oc-agent-nav-group',
    'resources-nav-group',
    'intelligence-nav-group',
    'pull-requests-nav-group',
    'usage-nav-group',
    'troubleshooting-nav-group',
    'help-nav-group',
    'community-nav-group',
  ];
  const h = buildHarness({
    localStorage: {
      'hive.dashboard.navGroupsOrder': JSON.stringify({ v: 1, order: saved }),
    },
  });
  // hf-nav-group is hidden (no pinned filters) yet keeps index 1.
  assert.equal(h.byId['hf-nav-group'].hidden, true);
  assert.equal(Array.from(h.ctx.navGroupsCurrentDomOrder()).indexOf('hf-nav-group'), 1);

  // Moving Dashboard down skips hidden hf-nav-group and places Dashboard after Collaborate.
  h.sidebar.dispatchClick(h.byId['dashboard-section-nav-group'].querySelector('[data-nav-group-move="down"]'));
  const after = Array.from(h.ctx.navGroupsCurrentDomOrder());
  assert.equal(after[0], 'hf-nav-group');
  assert.equal(after[1], 'collaborate-nav-group');
  assert.equal(after[2], 'dashboard-section-nav-group');
});

test('layout lock disables and hides grip and move buttons and blocks moves', () => {
  const h = buildHarness({ locked: true });
  const orderBefore = Array.from(h.ctx.navGroupsCurrentDomOrder());

  h.sidebar.querySelectorAll('.oc-nav-group').forEach((g) => {
    const grip = g.querySelector('.oc-nav-group-drag-handle');
    const controls = g.querySelector('.oc-nav-group-controls');
    const up = g.querySelector('[data-nav-group-move="up"]');
    const down = g.querySelector('[data-nav-group-move="down"]');
    assert.equal(grip.hidden, true);
    assert.equal(grip.disabled, true);
    assert.equal(controls.hidden, true);
    assert.equal(up.disabled, true);
    assert.equal(down.disabled, true);
  });

  // Clicking or calling navGroupsMove directly must not move anything.
  h.sidebar.dispatchClick(h.byId['collaborate-nav-group'].querySelector('[data-nav-group-move="down"]'));
  assert.equal(h.ctx.navGroupsMove('collaborate-nav-group', 'down'), false);
  assert.deepEqual(Array.from(h.ctx.navGroupsCurrentDomOrder()), orderBefore);
  assert.equal(h.lsData['hive.dashboard.navGroupsOrder'], undefined);

  // Unlocking restores controls and proper end-button states.
  h.body.classList.remove('dashboard-layout-locked');
  h.ctx.navGroupsSyncLock();
  assert.equal(h.byId['collaborate-nav-group'].querySelector('.oc-nav-group-drag-handle').hidden, false);
  assert.equal(h.byId['collaborate-nav-group'].querySelector('[data-nav-group-move="down"]').disabled, false);
  assert.equal(h.byId['dashboard-section-nav-group'].querySelector('[data-nav-group-move="up"]').disabled, true);
});

test('display mode shows saved order but never writes order to localStorage', () => {
  const initial = JSON.stringify({
    v: 1,
    order: [
      'usage-nav-group',
      'dashboard-section-nav-group',
      'collaborate-nav-group',
      'oc-agent-nav-group',
      'resources-nav-group',
      'intelligence-nav-group',
      'pull-requests-nav-group',
      'troubleshooting-nav-group',
      'help-nav-group',
      'community-nav-group',
      'hf-nav-group',
    ],
  });
  const h = buildHarness({
    displayMode: true,
    localStorage: { 'hive.dashboard.navGroupsOrder': initial },
  });
  assert.equal(h.ctx.navGroupsCurrentDomOrder()[0], 'usage-nav-group');

  // Moving in display mode updates the live session view without mutating localStorage.
  h.sidebar.dispatchClick(h.byId['usage-nav-group'].querySelector('[data-nav-group-move="down"]'));
  assert.equal(h.ctx.navGroupsCurrentDomOrder()[0], 'dashboard-section-nav-group');
  assert.equal(h.lsData['hive.dashboard.navGroupsOrder'], initial);
  assert.equal(h.getLayoutMenuUpdates(), 0);
});
