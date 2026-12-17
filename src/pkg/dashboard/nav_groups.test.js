// Tests for static-src/js/nav-groups.js (#23547, #23545): order
// normalization, hidden-group preservation & skipping, heading grip/move
// controls, pointer drop between groups, keyboard pick-up/move/drop/cancel,
// collapsible headings with active and waiting markers, layout lock,
// display-mode non-persistence, and the group arrangement's round trip
// through the layout snapshot in js/layout.js.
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
    removeChild(ch) {
      this.children = this.children.filter((x) => x !== ch);
      ch.parentElement = null;
      return ch;
    },
    get nextElementSibling() {
      if (!this.parentElement) return null;
      const sib = this.parentElement.children;
      return sib[sib.indexOf(this) + 1] || null;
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
    { id: 'hive-doctor-nav-group', label: 'Hive Doctors', hidden: true, items: [] },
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
        classes: ['oc-nav-item'].concat(it.xpHidden ? ['xp-nav-hidden'] : [], it.active ? ['active'] : []),
        attrs,
        hidden: !!it.hidden,
        style: it.display ? { display: it.display } : {},
        doc,
      });
      if (it.count !== undefined) {
        itemEl.appendChild(makeEl('span', {
          classes: ['badge-count', 'oc-nav-count'],
          attrs: it.zero ? { 'data-zero': '' } : {},
          textContent: String(it.count),
          doc,
        }));
      }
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

  // Move Agents down past the hidden Hive Doctors and Resources groups.
  const agentDown = h.byId['oc-agent-nav-group'].querySelector('[data-nav-group-move="down"]');
  h.sidebar.dispatchClick(agentDown);
  const orderAfterDown = Array.from(h.ctx.navGroupsCurrentDomOrder());
  assert.equal(orderAfterDown[0], 'dashboard-section-nav-group');
  assert.equal(orderAfterDown[1], 'collaborate-nav-group');
  assert.deepEqual(orderAfterDown.slice(2, 6), [
    'hive-doctor-nav-group', 'resources-nav-group', 'intelligence-nav-group', 'oc-agent-nav-group',
  ]);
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

  // Resources becomes visible again at its saved position after Hive Doctors.
  h.byId['resources-nav-group'].querySelectorAll('.oc-nav-item').forEach((el) => { el.style.display = ''; });
  h.ctx.navGroupsRefresh();
  assert.equal(h.byId['resources-nav-group'].hidden, false);
  assert.equal(Array.from(h.ctx.navGroupsCurrentDomOrder()).indexOf('resources-nav-group'), 3);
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

// ── #23545: drag, keyboard, collapse, markers and the saved layout ──

const DEFAULT_ORDER = [
  'dashboard-section-nav-group',
  'collaborate-nav-group',
  'oc-agent-nav-group',
  'hive-doctor-nav-group',
  'resources-nav-group',
  'intelligence-nav-group',
  'pull-requests-nav-group',
  'usage-nav-group',
  'troubleshooting-nav-group',
  'help-nav-group',
  'community-nav-group',
  'hf-nav-group',
];

// fire bubbles a synthetic event from target up through its ancestors.
function fire(type, target, props) {
  let stopped = false;
  let prevented = false;
  const ev = Object.assign({
    type,
    target,
    altKey: false,
    stopPropagation() { stopped = true; },
    preventDefault() { prevented = true; },
  }, props || {});
  let cur = target;
  while (cur && !stopped) {
    for (const fn of ((cur._listeners && cur._listeners[type]) || [])) fn.call(cur, ev);
    cur = cur.parentElement;
  }
  return { stopped, prevented, ev };
}

const domOrder = (h) => Array.from(h.ctx.navGroupsCurrentDomOrder());
const gripOf = (h, id) => h.byId[id].querySelector('.oc-nav-group-drag-handle');
const toggleOf = (h, id) => h.byId[id].querySelector('[data-nav-group-toggle]');
const linksOf = (h, id) => h.byId[id].querySelectorAll('.oc-nav-item').map((x) => x.getAttribute('data-section') || x.getAttribute('href'));

// Give every visible group a 100px tall box stacked in DOM order.
function layoutRects(h) {
  let top = 0;
  h.sidebar.querySelectorAll('.oc-nav-group').forEach((g) => {
    if (g.hidden) {
      g.getBoundingClientRect = () => ({ top, height: 0, bottom: top });
      return;
    }
    const t = top;
    g.getBoundingClientRect = () => ({ top: t, height: 100, bottom: t + 100 });
    top += 100;
  });
}

test('navGroupsDropInOrder moves only the dragged group, directly before or after the target', () => {
  const h = buildHarness();
  const order = ['a', 'b', 'hidden', 'c', 'd'];
  assert.deepEqual(Array.from(h.ctx.navGroupsDropInOrder(order, 'd', 'b', false)), ['a', 'd', 'b', 'hidden', 'c']);
  assert.deepEqual(Array.from(h.ctx.navGroupsDropInOrder(order, 'a', 'c', true)), ['b', 'hidden', 'c', 'a', 'd']);
  assert.equal(h.ctx.navGroupsDropInOrder(order, 'a', 'a', true), null);
  assert.equal(h.ctx.navGroupsDropInOrder(order, 'a', 'nope', true), null);
});

test('pointer drag of a group heading drops between groups, never inside one, and keeps every link in its group', () => {
  const h = buildHarness();
  layoutRects(h);
  const before = {};
  DEFAULT_ORDER.forEach((id) => { before[id] = linksOf(h, id); });

  const grip = gripOf(h, 'usage-nav-group');
  const dataTransfer = { setData() {}, effectAllowed: '', dropEffect: '' };
  fire('dragstart', grip, { dataTransfer });
  assert.equal(grip.getAttribute('aria-pressed'), 'true');
  assert.match(h.live.textContent, /^Moving Usage group, position 6 of 9\./);

  // Hovering over the lower half of Collaborate's links shows the indicator
  // after the Collaborate group, as a sibling of the groups.
  const inbox = h.byId['collaborate-nav-group'].querySelector('.oc-nav-item');
  const collabTop = h.byId['collaborate-nav-group'].getBoundingClientRect().top;
  const over = fire('dragover', inbox, { dataTransfer, clientY: collabTop + 70 });
  assert.equal(over.prevented, true);
  const indicators = h.sidebar.children.filter((c) => c.classList.contains('oc-nav-group-drop-indicator'));
  assert.equal(indicators.length, 1, 'one indicator, directly in the sidebar');
  assert.equal(h.sidebar.children[h.sidebar.children.indexOf(indicators[0]) - 1].id, 'collaborate-nav-group');
  assert.equal(h.byId['collaborate-nav-group'].querySelectorAll('.oc-nav-group-drop-indicator').length, 0);

  fire('drop', inbox, { dataTransfer, clientY: collabTop + 70 });
  const after = domOrder(h);
  assert.equal(after.indexOf('usage-nav-group'), after.indexOf('collaborate-nav-group') + 1);
  assert.equal(h.sidebar.children.filter((c) => c.classList.contains('oc-nav-group-drop-indicator')).length, 0);
  assert.equal(grip.getAttribute('aria-pressed'), 'false');
  assert.match(h.live.textContent, /^Dropped Usage group, position 3 of 9\./);
  DEFAULT_ORDER.forEach((id) => assert.deepEqual(linksOf(h, id), before[id], id + ' links unchanged'));
  assert.deepEqual(JSON.parse(h.lsData['hive.dashboard.navGroupsOrder']).order, after);

  // Dropping onto the upper half of the first group lands before it.
  layoutRects(h);
  fire('dragstart', gripOf(h, 'help-nav-group'), { dataTransfer });
  fire('drop', h.byId['dashboard-section-nav-group'], { dataTransfer, clientY: 10 });
  assert.equal(domOrder(h)[0], 'help-nav-group');
});

test('a link drag never activates the group drop target', () => {
  const h = buildHarness();
  layoutRects(h);
  const link = h.byId['dashboard-section-nav-group'].querySelector('.oc-nav-item');
  const dataTransfer = { setData() {}, effectAllowed: '', dropEffect: '' };
  fire('dragstart', link, { dataTransfer });
  const over = fire('dragover', h.byId['usage-nav-group'], { dataTransfer, clientY: 650 });
  assert.equal(over.prevented, false, 'group dragover ignores link drags');
  const before = domOrder(h);
  fire('drop', h.byId['usage-nav-group'], { dataTransfer, clientY: 650 });
  assert.deepEqual(domOrder(h), before);
});

test('keyboard pick up, move two positions, drop; Escape restores; Alt+arrow moves one step', () => {
  const h = buildHarness();
  const grip = gripOf(h, 'usage-nav-group');
  grip.focus();

  fire('keydown', grip, { key: ' ' });
  assert.equal(grip.getAttribute('aria-pressed'), 'true');
  assert.match(h.live.textContent, /^Picked up Usage group, position 6 of 9\./);

  fire('keydown', grip, { key: 'ArrowUp' });
  assert.match(h.live.textContent, /^Usage group, position 5 of 9\./);
  assert.equal(h.doc.activeElement, grip, 'focus stays on the grip');
  fire('keydown', grip, { key: 'ArrowUp' });
  assert.match(h.live.textContent, /^Usage group, position 4 of 9\./);
  fire('keydown', grip, { key: 'Enter' });
  assert.equal(grip.getAttribute('aria-pressed'), 'false');
  assert.match(h.live.textContent, /^Dropped Usage group, position 4 of 9\./);
  const dropped = domOrder(h);
  assert.deepEqual(dropped.slice(0, 7), [
    'dashboard-section-nav-group', 'collaborate-nav-group', 'oc-agent-nav-group',
    'hive-doctor-nav-group', 'resources-nav-group', 'usage-nav-group', 'intelligence-nav-group',
  ], 'hidden groups keep their slots when Usage moves two visible positions');

  // Pick up again, move, and cancel: order is exactly as before the pick-up.
  fire('keydown', grip, { key: 'Enter' });
  fire('keydown', grip, { key: 'ArrowDown' });
  fire('keydown', grip, { key: 'ArrowDown' });
  assert.notDeepEqual(domOrder(h), dropped);
  fire('keydown', grip, { key: 'Escape' });
  assert.deepEqual(domOrder(h), dropped);
  assert.equal(grip.getAttribute('aria-pressed'), 'false');
  assert.match(h.live.textContent, /^Move cancelled\. Usage group, position 4 of 9\./);
  assert.deepEqual(JSON.parse(h.lsData['hive.dashboard.navGroupsOrder']).order, dropped);
  assert.equal(h.doc.activeElement, grip);

  // Plain arrows without a pick-up do nothing.
  fire('keydown', grip, { key: 'ArrowDown' });
  assert.deepEqual(domOrder(h), dropped);

  // Alt+ArrowDown is the single-step shortcut.
  const res = fire('keydown', grip, { key: 'ArrowDown', altKey: true });
  assert.equal(res.prevented, true);
  const stepped = domOrder(h);
  assert.equal(stepped.indexOf('usage-nav-group'), stepped.indexOf('intelligence-nav-group') + 1);
  assert.equal(h.doc.activeElement, grip);
});

test('every heading is a collapse button; collapsing hides links, keeps order, and persists', () => {
  const h = buildHarness();
  h.sidebar.querySelectorAll('.oc-nav-group').forEach((g) => {
    const toggle = g.querySelector('[data-nav-group-toggle]');
    assert.ok(toggle, g.id + ' has a collapse control');
    assert.equal(toggle.tagName, 'BUTTON');
    assert.equal(toggle.type, 'button');
    assert.equal(toggle.getAttribute('aria-expanded'), 'true', 'every group starts expanded');
    assert.equal(toggle.getAttribute('data-action'), null);
    assert.ok(!g.classList.contains('oc-nav-group-collapsed'));
  });
  const css = readSrc('css/sidebar.css');
  assert.ok(css.includes('.oc-nav-group.oc-nav-group-collapsed > :not(.oc-nav-label) { display: none !important; }'));

  const before = domOrder(h);
  const toggle = toggleOf(h, 'usage-nav-group');
  h.sidebar.dispatchClick(toggle);
  assert.ok(h.byId['usage-nav-group'].classList.contains('oc-nav-group-collapsed'));
  assert.equal(toggle.getAttribute('aria-expanded'), 'false');
  assert.deepEqual(domOrder(h), before, 'collapsing never moves a group');
  assert.equal(gripOf(h, 'usage-nav-group').getAttribute('aria-pressed'), 'false', 'collapsing never picks a group up');
  assert.deepEqual(JSON.parse(h.lsData['hive.dashboard.navGroupsCollapsed']).collapsed, ['usage-nav-group']);
  assert.match(h.live.textContent, /Usage group collapsed\./);

  // Reload keeps it collapsed.
  const h2 = buildHarness({ localStorage: Object.assign({}, h.lsData) });
  assert.ok(h2.byId['usage-nav-group'].classList.contains('oc-nav-group-collapsed'));
  assert.equal(toggleOf(h2, 'usage-nav-group').getAttribute('aria-expanded'), 'false');

  h.sidebar.dispatchClick(toggle);
  assert.ok(!h.byId['usage-nav-group'].classList.contains('oc-nav-group-collapsed'));
  assert.equal(toggle.getAttribute('aria-expanded'), 'true');
  assert.equal(h.lsData['hive.dashboard.navGroupsCollapsed'], undefined);
});

test('collapsed headings show the active marker and a waiting marker that clears at zero', () => {
  const groups = [
    { id: 'dashboard-section-nav-group', label: 'Dashboard', items: [{ section: 'overview-section', active: true }] },
    { id: 'collaborate-nav-group', label: 'Collaborate', items: [{ section: 'inbox-section', count: 2 }, { section: 'calendar-section', count: 0, zero: true }] },
    { id: 'usage-nav-group', label: 'Usage', items: [{ section: 'token-panel', count: 0, zero: true }] },
  ];
  const h = buildHarness({ groups });
  const marker = (id, kind) => h.byId[id].querySelector('[data-nav-group-marker="' + kind + '"]');

  // Expanded groups show no markers: their links already show it.
  assert.equal(marker('dashboard-section-nav-group', 'active').hidden, true);
  assert.equal(marker('collaborate-nav-group', 'waiting').hidden, true);

  h.ctx.navGroupsSetCollapsed('dashboard-section-nav-group', true);
  h.ctx.navGroupsSetCollapsed('collaborate-nav-group', true);
  h.ctx.navGroupsSetCollapsed('usage-nav-group', true);
  assert.equal(marker('dashboard-section-nav-group', 'active').hidden, false);
  assert.equal(marker('dashboard-section-nav-group', 'waiting').hidden, true);
  assert.equal(marker('collaborate-nav-group', 'waiting').hidden, false);
  assert.equal(marker('collaborate-nav-group', 'active').hidden, true);
  assert.equal(marker('usage-nav-group', 'waiting').hidden, true, 'a zero count is not waiting');
  assert.match(toggleOf(h, 'dashboard-section-nav-group').getAttribute('aria-label'), /contains the page you are on/);
  assert.match(toggleOf(h, 'collaborate-nav-group').getAttribute('aria-label'), /something is waiting/);

  // The count returns to zero: the waiting marker disappears.
  const count = h.byId['collaborate-nav-group'].querySelector('.oc-nav-count');
  count.setAttribute('data-zero', '');
  count.textContent = '0';
  h.ctx.navGroupsRefresh();
  assert.equal(marker('collaborate-nav-group', 'waiting').hidden, true);

  // The active page moves into Usage.
  h.byId['dashboard-section-nav-group'].querySelector('.oc-nav-item').classList.remove('active');
  h.byId['usage-nav-group'].querySelector('.oc-nav-item').classList.add('active');
  h.ctx.navGroupsRefresh();
  assert.equal(marker('dashboard-section-nav-group', 'active').hidden, true);
  assert.equal(marker('usage-nav-group', 'active').hidden, false);

  // Expanding hides the markers again.
  h.ctx.navGroupsSetCollapsed('usage-nav-group', false);
  assert.equal(marker('usage-nav-group', 'active').hidden, true);
});

test('layout lock blocks keyboard and drag moves but still allows collapse', () => {
  const h = buildHarness({ locked: true });
  const before = domOrder(h);
  const grip = gripOf(h, 'usage-nav-group');
  fire('keydown', grip, { key: ' ' });
  fire('keydown', grip, { key: 'ArrowUp' });
  fire('keydown', grip, { key: 'ArrowUp', altKey: true });
  assert.equal(grip.getAttribute('aria-pressed'), 'false');
  const drag = fire('dragstart', grip, { dataTransfer: { setData() {} } });
  assert.equal(drag.prevented, true, 'a locked grip cannot start a drag');
  assert.equal(h.ctx.navGroupsDrop('usage-nav-group', 'dashboard-section-nav-group', false), false);
  assert.deepEqual(domOrder(h), before);
  assert.equal(h.lsData['hive.dashboard.navGroupsOrder'], undefined);

  h.sidebar.dispatchClick(toggleOf(h, 'usage-nav-group'));
  assert.ok(h.byId['usage-nav-group'].classList.contains('oc-nav-group-collapsed'));
  assert.equal(toggleOf(h, 'usage-nav-group').disabled, false);

  // Locking while a group is picked up puts the grip down.
  const h2 = buildHarness();
  const g2 = gripOf(h2, 'usage-nav-group');
  fire('keydown', g2, { key: ' ' });
  h2.body.classList.add('dashboard-layout-locked');
  h2.ctx.navGroupsSyncLock();
  assert.equal(g2.getAttribute('aria-pressed'), 'false');
});

test('hidden groups keep their collapsed state and saved slot until they reappear', () => {
  const saved = DEFAULT_ORDER.filter((id) => id !== 'resources-nav-group');
  saved.splice(1, 0, 'resources-nav-group');
  const h = buildHarness({
    localStorage: {
      'hive.dashboard.navGroupsOrder': JSON.stringify({ v: 1, order: saved }),
      'hive.dashboard.navGroupsCollapsed': JSON.stringify({ v: 1, collapsed: ['resources-nav-group'] }),
    },
  });
  assert.equal(h.byId['resources-nav-group'].hidden, true);
  // Moving Collaborate up skips the hidden Resources group, which stays
  // right after Dashboard where it was saved.
  h.ctx.navGroupsMove('collaborate-nav-group', 'up');
  assert.deepEqual(domOrder(h).slice(0, 3), ['collaborate-nav-group', 'dashboard-section-nav-group', 'resources-nav-group']);
  assert.deepEqual(JSON.parse(h.lsData['hive.dashboard.navGroupsCollapsed']).collapsed, ['resources-nav-group']);

  h.byId['resources-nav-group'].querySelectorAll('.oc-nav-item').forEach((el) => { el.style.display = ''; });
  h.ctx.navGroupsRefresh();
  assert.equal(h.byId['resources-nav-group'].hidden, false);
  assert.equal(domOrder(h).indexOf('resources-nav-group'), 2);
  assert.ok(h.byId['resources-nav-group'].classList.contains('oc-nav-group-collapsed'));
});

test('display mode shows the saved collapse but never writes it', () => {
  const stored = JSON.stringify({ v: 1, collapsed: ['help-nav-group'] });
  const h = buildHarness({ displayMode: true, localStorage: { 'hive.dashboard.navGroupsCollapsed': stored } });
  assert.ok(h.byId['help-nav-group'].classList.contains('oc-nav-group-collapsed'));
  h.sidebar.dispatchClick(toggleOf(h, 'help-nav-group'));
  h.sidebar.dispatchClick(toggleOf(h, 'usage-nav-group'));
  assert.ok(!h.byId['help-nav-group'].classList.contains('oc-nav-group-collapsed'));
  assert.ok(h.byId['usage-nav-group'].classList.contains('oc-nav-group-collapsed'));
  assert.equal(h.lsData['hive.dashboard.navGroupsCollapsed'], stored);
  assert.equal(h.getLayoutMenuUpdates(), 0);
});

test('navGroupsNormalizeCollapsed drops unknown and duplicate ids and accepts old shapes', () => {
  const h = buildHarness();
  const norm = (v) => Object.keys(h.ctx.navGroupsNormalizeCollapsed(v)).sort();
  assert.deepEqual(norm(['usage-nav-group', 'bogus', 'usage-nav-group']), ['usage-nav-group']);
  assert.deepEqual(norm({ v: 1, collapsed: ['help-nav-group'] }), ['help-nav-group']);
  assert.deepEqual(norm({ 'help-nav-group': true, 'usage-nav-group': false, bogus: true }), ['help-nav-group']);
  assert.deepEqual(norm(null), []);
  assert.deepEqual(norm('usage-nav-group'), []);
});

// Load the snapshot functions from js/layout.js (one function per line, in
// that file's compact style) into the harness, with stubs for the section
// parts the group arrangement does not touch.
function loadLayoutSnapshot(h) {
  const src = readSrc('js/layout.js').split('\n');
  const fn = (name) => {
    const re = new RegExp('^\\s*(async\\s+)?function ' + name + '\\(');
    const line = src.find((l) => re.test(l));
    assert.ok(line, 'layout.js defines ' + name);
    return line;
  };
  const stubs = `
    var DASHBOARD_LAYOUT_KEY='hive.dashboard.layout', DASHBOARD_LAYOUT_VERSION=1, DASHBOARD_LAYOUT_SNAPSHOT_VERSION=1;
    var DASHBOARD_LAYOUT_SPANS=['full','half','third'], DASHBOARD_LAYOUT_REGIONS=['aside'];
    var DASHBOARD_HIDDEN_SECTIONS_KEY='hive.dashboard.hiddenSections', SECTION_LS_PREFIX='hive-section-collapsed-';
    var AGENT_COMPACT_LS_PREFIX='hive-agent-compact-', ALL_AGENTS_COMPACT_KEY='hive-all-agents-compact';
    function dashboardAliasSectionId(id){return id;}
    function dashboardLayoutAllIds(){return ['overview-section','governor'];}
    function dashboardLayoutCurrent(){return {v:1,main:['overview-section','governor']};}
    function isSectionCollapsed(){return false;}
    function dashboardHiddenSectionsRead(){return [];}
    function dashboardHiddenSectionsWrite(){}
    function dashboardCanHideSection(){return true;}
    function dashboardLayoutExtraKeys(){return [];}
    function dashboardLayoutSpansRead(){return {};}
    function dashboardLayoutRegionsRead(){return {};}
    function dashboardApplySpansRegions(){}
    function dashboardLayoutDefaultCollapsed(){return {};}
    function writeSectionCollapsedKey(){}
    function dashboardApplyLayout(){}
    function applySectionCollapse(){}
    function dashboardApplyHiddenSections(){}
    function dashboardMarkAppliedLayout(){}
    function hiveConfirm(){return Promise.resolve(true);}
    var lastToast=null;
    function showToast(msg,kind,opts){lastToast=opts||null;}
  `;
  const names = ['dashboardLayoutNormalize', 'dashboardLayoutEquals', 'dashboardLayoutSnapshot', 'dashboardNormalizeSnapshot',
    'dashboardSnapshotEquals', 'dashboardLayoutDefaultSnapshot', 'dashboardApplySnapshotState', 'resetDashboardLayout'];
  vm.runInContext(stubs + names.map(fn).join('\n'), h.ctx);
  return h;
}

const collapsedIds = (h) => DEFAULT_ORDER.filter((id) => h.byId[id].classList.contains('oc-nav-group-collapsed'));

test('the layout snapshot carries group order and collapse through presets, export and import', () => {
  const h = loadLayoutSnapshot(buildHarness());
  const ctx = h.ctx;
  const fresh = ctx.dashboardLayoutSnapshot();
  assert.deepEqual(Array.from(fresh.navGroupOrder), DEFAULT_ORDER);
  assert.deepEqual(Object.keys(fresh.navGroupCollapsed), []);
  assert.equal(ctx.dashboardSnapshotEquals(fresh, ctx.dashboardLayoutDefaultSnapshot()), true);

  // Arrange: Usage to the top, Help collapsed. The layout now differs from default.
  for (let i = 0; i < 5; i++) ctx.navGroupsMove('usage-nav-group', 'up');
  ctx.navGroupsSetCollapsed('help-nav-group', true);
  const preset = JSON.parse(JSON.stringify(ctx.dashboardLayoutSnapshot()));
  assert.equal(preset.navGroupOrder[0], 'usage-nav-group');
  assert.deepEqual(preset.navGroupCollapsed, { 'help-nav-group': true });
  assert.equal(ctx.dashboardSnapshotEquals(preset, ctx.dashboardLayoutDefaultSnapshot()), false, 'shown as modified from default');

  // Change things again: the preset now reads as modified...
  ctx.navGroupsMove('community-nav-group', 'up');
  ctx.navGroupsSetCollapsed('usage-nav-group', true);
  assert.equal(ctx.dashboardSnapshotEquals(ctx.dashboardLayoutSnapshot(), preset), false);
  // Applying the preset restores both order and collapse, unmodified again.
  ctx.dashboardApplySnapshotState(preset);
  assert.deepEqual(domOrder(h), Array.from(preset.navGroupOrder));
  assert.deepEqual(collapsedIds(h), ['help-nav-group']);
  assert.equal(ctx.dashboardSnapshotEquals(ctx.dashboardLayoutSnapshot(), preset), true);
  ctx.navGroupsSetCollapsed('troubleshooting-nav-group', true);
  assert.equal(ctx.dashboardSnapshotEquals(ctx.dashboardLayoutSnapshot(), preset), false, 'a collapse alone marks it modified');

  // Export from this browser, import into a browser with a different arrangement.
  const exported = JSON.stringify(preset, null, 2);
  const other = loadLayoutSnapshot(buildHarness({
    localStorage: { 'hive.dashboard.navGroupsCollapsed': JSON.stringify({ v: 1, collapsed: ['usage-nav-group'] }) },
  }));
  other.ctx.navGroupsMove('dashboard-section-nav-group', 'down');
  other.ctx.dashboardApplySnapshotState(other.ctx.dashboardNormalizeSnapshot(JSON.parse(exported)));
  assert.deepEqual(domOrder(other), Array.from(preset.navGroupOrder));
  assert.deepEqual(collapsedIds(other), ['help-nav-group']);
  assert.deepEqual(JSON.parse(other.lsData['hive.dashboard.navGroupsOrder']).order, Array.from(preset.navGroupOrder));
});

test('old and malformed snapshots apply the default arrangement and ignore bad entries', () => {
  const h = loadLayoutSnapshot(buildHarness());
  const ctx = h.ctx;
  ctx.navGroupsMove('usage-nav-group', 'up');
  ctx.navGroupsSetCollapsed('help-nav-group', true);

  // A preset, export or skin snapshot from before #23545 has no group fields.
  const old = { v: 1, layout: { v: 1, main: ['governor', 'overview-section'] }, collapsed: {}, hidden: {}, extras: {} };
  ctx.dashboardApplySnapshotState(old);
  assert.deepEqual(domOrder(h), DEFAULT_ORDER);
  assert.deepEqual(collapsedIds(h), []);
  assert.equal(h.lsData['hive.dashboard.navGroupsOrder'], undefined);
  assert.equal(h.lsData['hive.dashboard.navGroupsCollapsed'], undefined);

  // Unknown and duplicate entries are dropped without error.
  const bad = ctx.dashboardNormalizeSnapshot({
    layout: { main: [] },
    navGroupOrder: ['help-nav-group', 'bogus-nav-group', 'help-nav-group', 42, 'usage-nav-group'],
    navGroupCollapsed: { 'usage-nav-group': true, 'bogus-nav-group': true },
  });
  const order = Array.from(bad.navGroupOrder);
  assert.equal(order[0], 'help-nav-group');
  assert.equal(order.length, DEFAULT_ORDER.length);
  assert.deepEqual(order.slice().sort(), DEFAULT_ORDER.slice().sort());
  assert.deepEqual(Object.keys(bad.navGroupCollapsed), ['usage-nav-group']);
  ctx.dashboardApplySnapshotState(bad);
  assert.deepEqual(domOrder(h), order);

  // A garbage value for either field means default.
  const garbage = ctx.dashboardNormalizeSnapshot({ navGroupOrder: 'usage-nav-group', navGroupCollapsed: 'help-nav-group' });
  assert.deepEqual(Array.from(garbage.navGroupOrder), DEFAULT_ORDER);
  assert.deepEqual(Object.keys(garbage.navGroupCollapsed), []);

  // A group added after the arrangement was saved slots in after its default neighbour.
  const savedBeforeIntelligence = ['usage-nav-group'].concat(DEFAULT_ORDER.filter((id) => id !== 'usage-nav-group' && id !== 'intelligence-nav-group'));
  const upgraded = Array.from(ctx.dashboardNormalizeSnapshot({ navGroupOrder: savedBeforeIntelligence }).navGroupOrder);
  assert.equal(upgraded.indexOf('intelligence-nav-group'), upgraded.indexOf('resources-nav-group') + 1);
});

test('reset layout restores the default arrangement and its undo restores the previous one', async () => {
  const h = loadLayoutSnapshot(buildHarness());
  const ctx = h.ctx;
  ctx.navGroupsMove('community-nav-group', 'up');
  ctx.navGroupsMove('community-nav-group', 'up');
  ctx.navGroupsSetCollapsed('usage-nav-group', true);
  ctx.navGroupsSetCollapsed('dashboard-section-nav-group', true);
  const arranged = domOrder(h);

  await ctx.resetDashboardLayout();
  assert.deepEqual(domOrder(h), DEFAULT_ORDER);
  assert.deepEqual(collapsedIds(h), []);
  assert.equal(h.lsData['hive.dashboard.navGroupsOrder'], undefined);
  assert.equal(h.lsData['hive.dashboard.navGroupsCollapsed'], undefined);

  assert.ok(ctx.lastToast && typeof ctx.lastToast.onAction === 'function', 'reset offers Undo');
  ctx.lastToast.onAction();
  assert.deepEqual(domOrder(h), arranged);
  assert.deepEqual(collapsedIds(h), ['dashboard-section-nav-group', 'usage-nav-group']);
});
