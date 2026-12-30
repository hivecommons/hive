// Experience layers, the getting-started gate and the Skin Coach (RFC #22969,
// ADR-0102 sections 6 and 9). Executes the shipped static-src functions in a
// vm against a tiny fake DOM and a fake localStorage: no browser, no server.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const source = name => fs.readFileSync(path.join(__dirname, 'static-src/js', name + '.js'), 'utf8');

function classList() {
  const set = new Set();
  return {
    set,
    add(...names) { names.forEach(n => set.add(n)); },
    remove(...names) { names.forEach(n => set.delete(n)); },
    contains(name) { return set.has(name); },
    toggle(name, on) {
      const want = on === undefined ? !set.has(name) : !!on;
      if (want) set.add(name); else set.delete(name);
      return want;
    },
  };
}

function element(id, attrs) {
  const attributes = Object.assign({}, attrs || {});
  return {
    id,
    hidden: false,
    textContent: '',
    innerHTML: '',
    max: 0,
    value: 0,
    style: {},
    classList: classList(),
    getAttribute(name) { return Object.prototype.hasOwnProperty.call(attributes, name) ? attributes[name] : null; },
    setAttribute(name, value) { attributes[name] = String(value); },
    removeAttribute(name) { delete attributes[name]; },
    focus() {},
  };
}

function harness() {
  const store = new Map();
  const listeners = {};
  const elements = {
    'onboarding-gate': element('onboarding-gate'),
    'onboarding-gate-hive-name': element('onboarding-gate-hive-name'),
    'onboarding-gate-progress-text': element('onboarding-gate-progress-text'),
    'onboarding-gate-progress-bar': element('onboarding-gate-progress-bar'),
    'onboarding-gate-role-note': element('onboarding-gate-role-note'),
    'onboarding-gate-steps': element('onboarding-gate-steps'),
    'onboarding-gate-reclaim': element('onboarding-gate-reclaim'),
    'onboarding-gate-optional': element('onboarding-gate-optional'),
    'onboarding-description-prompt': element('onboarding-description-prompt'),
    'hive-description-reminder': element('hive-description-reminder'),
    'skin-coach-overlay': element('skin-coach-overlay'),
    'skin-coach-body': element('skin-coach-body'),
    'skin-coach-close': element('skin-coach-close'),
    'oc-xp-tier': element('oc-xp-tier'),
    'xp-tier-beginner': element('xp-tier-beginner', { 'data-xp-tier-option': 'beginner' }),
    'xp-tier-intermediate': element('xp-tier-intermediate', { 'data-xp-tier-option': 'intermediate' }),
    'xp-tier-advanced': element('xp-tier-advanced', { 'data-xp-tier-option': 'advanced' }),
  };
  const tierOptions = [
    elements['xp-tier-beginner'],
    elements['xp-tier-intermediate'],
    elements['xp-tier-advanced'],
  ];
  // The shipped markup starts the group hidden until a status frame resolves
  // a layer; mirror that so the reveal is exercised.
  elements['oc-xp-tier'].hidden = true;
  const sectionOverview = element('overview-section', { 'data-dashboard-section': 'overview-section' });
  const sectionAgents = element('agents-section', { 'data-dashboard-section': 'agents-section' });
  const sectionRepos = element('repos-section', { 'data-dashboard-section': 'repos-section' });
  const sections = [sectionOverview, sectionAgents, sectionRepos];
  const autoMerge = element('repo-auto-merge-control', {
    'data-experience-control': 'repo-auto-merge',
    'data-acmm-min': '6',
  });
  const debugControl = element('debug-control', { 'data-ux-tier': 'advanced', 'data-acmm-min': '3' });
  const controls = [autoMerge, debugControl];
  const navOverview = element('nav-overview', { 'data-section': 'overview-section' });
  navOverview.classList.add('active');
  const navRepos = element('nav-repos', { 'data-section': 'repos-section' });
  const navItems = [navOverview, navRepos];

  const body = element('body');
  const documentElement = element('html');
  const head = element('head');
  head.appendChild = () => {};
  const document = {
    body,
    documentElement,
    head,
    hidden: false,
    createElement(tag) {
      const el = element('created-' + tag);
      el.appendChild = () => {};
      el.parentNode = null;
      return el;
    },
    addEventListener(type, fn) { (listeners[type] = listeners[type] || []).push(fn); },
    dispatchEvent() {},
    getElementById(id) {
      return elements[id] || sections.find((el) => el.getAttribute('data-dashboard-section') === id) || null;
    },
    querySelector(selector) {
      if (selector === '.oc-nav-item.active[data-section]') return navOverview;
      const section = selector.match(/^\[data-dashboard-section="(.+)"\]$/);
      if (section) return sections.find(el => el.getAttribute('data-dashboard-section') === section[1]) || null;
      const navMatch = selector.match(/^\.oc-nav-item\[data-section="(.+)"\]$/);
      if (navMatch) return navItems.find(el => el.getAttribute('data-section') === navMatch[1]) || null;
      if (selector[0] === '#') return elements[selector.slice(1)] || null;
      return null;
    },
    querySelectorAll(selector) {
      if (selector === '[data-experience-control], [data-acmm-min], [data-ux-tier]') return controls;
      if (selector === '[data-xp-tier-option]') return tierOptions;
      if (selector === '[data-dashboard-section]') return sections;
      if (selector === '.oc-nav-item[data-section]') return navItems;
      return [];
    },
  };
  const toasts = [];
  const window = {
    _lastStatus: { hiveId: 'h1', acmmLevel: 1 },
    innerWidth: 1440,
    matchMedia: () => ({ matches: false }),
    addEventListener() {},
  };
  const ctx = vm.createContext({
    document,
    window,
    console,
    localStorage: {
      getItem: key => (store.has(key) ? store.get(key) : null),
      setItem: (key, value) => { store.set(key, String(value)); },
      removeItem: key => { store.delete(key); },
      key: index => Array.from(store.keys())[index] || null,
      get length() { return store.size; },
    },
    fetch: () => Promise.resolve({ ok: false, json: async () => null }),
    setTimeout, clearTimeout,
    // Timers in the gate (the 30s countdown tick) must not keep the test
    // process alive: stub them so the harness never schedules real work.
    setInterval: () => 0, clearInterval: () => {},
    // The gate rides the shared dashboard interval registry (defined with the
    // dashboard helpers); stub it so the countdown never schedules real work.
    dashboardSetInterval: () => 0, dashboardClearInterval: () => {},
    Date, JSON, Promise, Object, Array, String, Number, parseInt, isFinite,
    CustomEvent: function CustomEvent(type, opts) { this.type = type; this.detail = opts && opts.detail; },
    showToast: (message, kind) => toasts.push([kind, message]),
    escapeHtml: value => String(value == null ? '' : value)
      .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    ocNavigate: () => {},
    toggleSection: () => {},
    hiveExperienceTierLabelFixture: null,
  });
  vm.runInContext(source('experience'), ctx);
  vm.runInContext(source('save-retry') + '\nHIVE_SAVE_RETRY_MS = [0, 0, 0];', ctx);
  vm.runInContext(source('onboarding-gate'), ctx);
  vm.runInContext(source('skin-coach'), ctx);
  const tierOption = tier => elements['xp-tier-' + tier];
  return { ctx, document, window, elements, sections, controls, autoMerge, debugControl, navItems, body, store, toasts, tierOptions, tierOption };
}

function matrixFixture() {
  return {
    apiVersion: 'experience.hivecommons.dev/v1',
    levels: [1, 6],
    tiers: ['beginner', 'intermediate', 'advanced'],
    sections: ['overview-section', 'agents-section', 'repos-section'],
    controls: [{ id: 'repo-auto-merge', minLevel: 6, tier: '' }],
    layers: [
      { level: 1, tier: 'beginner', visibleSections: ['overview-section'], hiddenSections: ['agents-section', 'repos-section'], collapsedSections: [], defaults: {}, allowedControls: [], fullConsole: false },
      { level: 1, tier: 'intermediate', visibleSections: ['overview-section', 'agents-section'], hiddenSections: ['repos-section'], collapsedSections: [], defaults: {}, allowedControls: [], fullConsole: false },
      { level: 1, tier: 'advanced', visibleSections: ['overview-section', 'agents-section'], hiddenSections: ['repos-section'], collapsedSections: [], defaults: {}, allowedControls: [], fullConsole: false },
      { level: 6, tier: 'beginner', visibleSections: ['overview-section', 'agents-section', 'repos-section'], hiddenSections: [], collapsedSections: [], defaults: {}, allowedControls: ['repo-auto-merge'], fullConsole: false },
      { level: 6, tier: 'intermediate', visibleSections: ['overview-section', 'agents-section', 'repos-section'], hiddenSections: [], collapsedSections: [], defaults: {}, allowedControls: ['repo-auto-merge'], fullConsole: false },
      { level: 6, tier: 'advanced', visibleSections: ['overview-section', 'agents-section', 'repos-section'], hiddenSections: [], collapsedSections: [], defaults: {}, allowedControls: ['repo-auto-merge'], fullConsole: true },
    ],
  };
}

test('gate stays closed until required steps finish, then opens without a reload', () => {
  const h = harness();
  const gated = h.ctx.hiveApplyOnboardingGate({
    done: false,
    steps: [
      { id: 'github-app', done: false, reason: 'The Forge App is not installed.' },
      { id: 'logins', done: false, reason: 'No model provider is signed in yet.' },
    ],
  });
  assert.equal(gated, 'gated');
  assert.equal(h.body.classList.contains('onboarding-gate-open'), true);
  assert.equal(h.elements['onboarding-gate'].hidden, false);
  assert.match(h.elements['onboarding-gate-steps'].innerHTML, /Install the Forge App/);
  assert.match(h.elements['onboarding-gate-steps'].innerHTML, /Sign in to your AI provider/);
  assert.match(h.elements['onboarding-gate-progress-text'].textContent, /0 of 2/);

  // A partial or stale frame does not flash the dashboard open.
  assert.equal(h.ctx.hiveApplyOnboardingGate({ steps: [{ id: 'github-app', done: true }] }), 'gated');
  assert.equal(h.body.classList.contains('onboarding-gate-open'), true);

  // One step finishing keeps it gated and updates progress.
  h.ctx.hiveApplyOnboardingGate({
    done: false,
    steps: [
      { id: 'github-app', done: true, reason: 'Installed.' },
      { id: 'logins', done: false, reason: 'No model provider is signed in yet.' },
    ],
  });
  assert.match(h.elements['onboarding-gate-progress-text'].textContent, /1 of 2/);

  // The last step finishes on the next status frame: the gate lifts in place.
  const opened = h.ctx.hiveApplyOnboardingGate({
    done: true,
    steps: [
      { id: 'github-app', done: true, reason: 'Installed.' },
      { id: 'logins', done: true, reason: 'Signed in.' },
    ],
  });
  assert.equal(opened, 'open');
  assert.equal(h.body.classList.contains('onboarding-gate-open'), false);
  assert.equal(h.elements['onboarding-gate'].hidden, true);
  assert.ok(h.toasts.some(([kind]) => kind === 'success'));
});

test('a hive that goes gated, open, gated shows the gate again', () => {
  const h = harness();
  // In a browser window is the global object, so a window.X assignment can
  // overwrite a top-level function X. Alias them and reload the gate that way.
  vm.runInContext('Object.assign(globalThis, window); window = globalThis;', h.ctx);
  vm.runInContext(source('onboarding-gate'), h.ctx);
  let guideCloses = 0;
  h.ctx.closeWelcomeDialog = () => { guideCloses += 1; };
  const gated = { done: false, steps: [{ id: 'github-app', done: false, reason: 'x' }] };
  // What welcome.js reads before any status has arrived.
  assert.ok(!h.ctx.hiveOnboardingGateActive);

  assert.equal(h.ctx.hiveApplyOnboardingGate(gated), 'gated');
  assert.equal(h.ctx.hiveApplyOnboardingGate(gated), 'gated');
  assert.equal(h.ctx.hiveOnboardingGateActive, true);
  assert.equal(guideCloses, 1, 'a repeat gated frame must not close a guide the user reopened');

  assert.equal(h.ctx.hiveApplyOnboardingGate({ done: true, steps: [] }), 'open');
  assert.equal(h.ctx.hiveOnboardingGateActive, false);
  assert.equal(h.elements['onboarding-gate'].hidden, true);

  assert.equal(h.ctx.hiveApplyOnboardingGate(gated), 'gated');
  assert.equal(h.ctx.hiveOnboardingGateActive, true);
  assert.equal(h.elements['onboarding-gate'].hidden, false);
  assert.equal(h.body.classList.contains('onboarding-gate-open'), true);
  assert.equal(guideCloses, 2);
});

test('layer resolution follows the ACMM level and viewer tier', () => {
  const h = harness();
  h.ctx.hiveSetExperienceMatrix(matrixFixture());
  const l1 = h.ctx.hiveExperienceResolve(1, 'beginner');
  const l1advanced = h.ctx.hiveExperienceResolve(1, 'advanced');
  const l6advanced = h.ctx.hiveExperienceResolve(6, 'advanced');
  assert.deepEqual(l1.visibleSections, ['overview-section']);
  assert.deepEqual(l1advanced.visibleSections, ['overview-section', 'agents-section']);
  assert.equal(l6advanced.fullConsole, true);
  assert.deepEqual(h.ctx.hiveExperienceResolve(0, 'beginner').visibleSections, ['overview-section']);
  assert.equal(h.ctx.hiveExperienceResolve(99, 'advanced').fullConsole, true);
  assert.equal(h.ctx.hiveExperienceResolve(3, 'made-up'), null);
  assert.equal(h.ctx.hiveExperienceNormalizeTier('made-up'), 'beginner');
  assert.equal(h.ctx.hiveExperienceTierLabel('advanced', 5), 'Advanced');
  assert.equal(h.ctx.hiveExperienceTierLabel('advanced', 6), 'Full console');
});

test('an L1 hive never renders an L6-only control, even in the advanced tier', () => {
  const h = harness();
  h.ctx.hiveSetExperienceMatrix(matrixFixture());
  h.ctx.hiveExperienceApplyControls(1, 'advanced', h.ctx.hiveExperienceResolve(1, 'advanced'));
  assert.equal(h.autoMerge.classList.contains('xp-control-hidden'), true);
  assert.equal(h.debugControl.classList.contains('xp-control-hidden'), true);

  h.ctx.hiveExperienceApplyControls(6, 'intermediate', h.ctx.hiveExperienceResolve(6, 'intermediate'));
  assert.equal(h.autoMerge.classList.contains('xp-control-hidden'), false);
  assert.equal(h.debugControl.classList.contains('xp-control-hidden'), true);

  h.ctx.hiveExperienceApplyControls(6, 'advanced', h.ctx.hiveExperienceResolve(6, 'advanced'));
  assert.equal(h.autoMerge.classList.contains('xp-control-hidden'), false);
  assert.equal(h.debugControl.classList.contains('xp-control-hidden'), false);
});

test('the persisted tier round-trips per hive and applies the resolved sections', () => {
  const h = harness();
  h.ctx.hiveSetExperienceMatrix(matrixFixture());
  h.window._lastStatus = { hiveId: 'h1', acmmLevel: 1 };
  assert.equal(h.ctx.hiveExperiencePersistedTier('h1'), 'beginner');
  h.ctx.hiveExperienceSetTier('advanced', h.window._lastStatus);
  assert.equal(h.store.get('hive.experience.tier.h1'), 'advanced');
  assert.equal(h.ctx.hiveExperiencePersistedTier('h1'), 'advanced');
  // Another person on the same browser keeps their own tier.
  assert.equal(h.ctx.hiveExperiencePersistedTier('h2'), 'beginner');
  h.ctx.hiveExperienceSetTier('intermediate', h.window._lastStatus);
  assert.equal(h.ctx.hiveExperiencePersistedTier('h1'), 'intermediate');
});

test('the View control renders all three tiers and marks the persisted one', () => {
  const h = harness();
  h.store.set('hive.experience.tier.h1', 'intermediate');
  h.window._lastStatus = { hiveId: 'h1', acmmLevel: 3 };
  h.ctx.hiveApplyExperienceLayer(h.window._lastStatus);
  assert.equal(h.elements['oc-xp-tier'].hidden, false);
  assert.deepEqual(h.tierOptions.map(o => o.textContent), ['Beginner', 'Intermediate', 'Advanced']);
  // Each cell's title repeats its rendered label, so a cell that ellipsizes in
  // a narrow popover still reads in full on hover.
  assert.deepEqual(h.tierOptions.map(o => o.getAttribute('title')), ['Beginner', 'Intermediate', 'Advanced']);
  assert.equal(h.tierOption('intermediate').getAttribute('aria-checked'), 'true');
  assert.equal(h.tierOption('intermediate').getAttribute('tabindex'), '0');
  assert.equal(h.tierOption('beginner').getAttribute('aria-checked'), 'false');
  assert.equal(h.tierOption('advanced').getAttribute('aria-checked'), 'false');
  assert.equal(h.tierOption('advanced').getAttribute('tabindex'), '-1');
});

test('picking a View option sets that tier directly, never the next one', () => {
  const h = harness();
  h.window._lastStatus = { hiveId: 'h1', acmmLevel: 2 };
  h.store.set('hive.experience.tier.h1', 'beginner');
  // The markup wires each option to setExperienceTier with its own tier, so a
  // click on Advanced cannot land on the tier after Beginner by cycling.
  const topbar = fs.readFileSync(path.join(__dirname, 'static-src', 'html', 'topbar.html'), 'utf8');
  for (const tier of ['beginner', 'intermediate', 'advanced']) {
    assert.match(topbar, new RegExp('data-xp-tier-option="' + tier + '"[^>]*data-action="setExperienceTier" data-arg0="' + tier + '"'));
  }
  h.ctx.setExperienceTier('advanced');
  assert.equal(h.store.get('hive.experience.tier.h1'), 'advanced');
  assert.equal(h.tierOption('advanced').getAttribute('aria-checked'), 'true');
  assert.equal(h.tierOption('intermediate').getAttribute('aria-checked'), 'false');
  // The toast keeps the same wording the cycling action used.
  assert.deepEqual(h.toasts[h.toasts.length - 1], ['info', 'View: Advanced']);
});

test('the View control shows Full console for advanced only at ACMM L6', () => {
  const h = harness();
  h.store.set('hive.experience.tier.h1', 'advanced');
  h.ctx.hiveApplyExperienceLayer({ hiveId: 'h1', acmmLevel: 5 });
  assert.equal(h.tierOption('advanced').textContent, 'Advanced');
  assert.equal(h.tierOption('advanced').getAttribute('title'), 'Advanced');
  h.ctx.hiveApplyExperienceLayer({ hiveId: 'h1', acmmLevel: 6 });
  assert.equal(h.tierOption('advanced').textContent, 'Full console');
  // The tooltip tracks the rendered label, not the static markup text.
  assert.equal(h.tierOption('advanced').getAttribute('title'), 'Full console');
  // The other two options keep their plain names at L6.
  assert.equal(h.tierOption('beginner').textContent, 'Beginner');
  assert.equal(h.tierOption('intermediate').textContent, 'Intermediate');
});

test('the View control stays hidden until a status frame resolves a layer', () => {
  const h = harness();
  assert.equal(h.elements['oc-xp-tier'].hidden, true);
  h.ctx.hiveApplyExperienceLayer({ hiveId: 'h1', acmmLevel: 1 });
  assert.equal(h.elements['oc-xp-tier'].hidden, false);
});

test('arrow keys move the View selection along the radio group', () => {
  const h = harness();
  h.window._lastStatus = { hiveId: 'h1', acmmLevel: 2 };
  h.store.set('hive.experience.tier.h1', 'beginner');
  h.ctx.hiveApplyExperienceLayer(h.window._lastStatus);
  const key = (target, keyName) => ({ target, key: keyName, preventDefault() {} });
  h.ctx.hiveExperienceTierKeydown(key(h.tierOption('beginner'), 'ArrowRight'));
  assert.equal(h.store.get('hive.experience.tier.h1'), 'intermediate');
  h.ctx.hiveExperienceTierKeydown(key(h.tierOption('intermediate'), 'End'));
  assert.equal(h.store.get('hive.experience.tier.h1'), 'advanced');
  h.ctx.hiveExperienceTierKeydown(key(h.tierOption('advanced'), 'ArrowRight'));
  assert.equal(h.store.get('hive.experience.tier.h1'), 'beginner');
});

test('coach suggestion is propose-only until the person confirms', () => {
  const h = harness();
  h.ctx.hiveSetExperienceMatrix(matrixFixture());
  h.window._lastStatus = { hiveId: 'h1', acmmLevel: 1 };
  h.store.clear();
  const proposal = h.ctx.hiveSkinCoachPropose(
    { focus: 'review', where: 'phone', amount: 'essentials', vibe: 'dark' },
    { sections: { 'pr-throughput-section': { opens: 4 } }, devices: { phone: 3 }, densityChanges: 2 }
  );
  assert.equal(proposal.tier, 'beginner');
  assert.equal(proposal.skin, 'hive/hive-dark');
  assert.equal(proposal.density, 'compact');
  assert.ok(proposal.reasons.length >= 4);
  // Proposing writes nothing and applies nothing.
  assert.equal(h.store.size, 0);
  assert.equal(h.body.classList.contains('xp-tier-advanced'), false);

  h.ctx.hiveSkinCoachApplyProposal(proposal);
  assert.equal(h.store.get('hive.skin.selected.h1'), 'hive/hive-dark');
  assert.equal(h.store.get('hive.experience.tier.h1'), 'beginner');
  const record = JSON.parse(h.store.get('hive.skin.coach.record.h1'));
  assert.equal(record.proposal.skin, 'hive/hive-dark');
  assert.ok(record.appliedAt);
});

test('dismiss and never paths persist, and never applies a proposal', () => {
  const h = harness();
  h.window._lastStatus = { hiveId: 'h1', acmmLevel: 1 };
  h.store.clear();
  h.ctx.hiveSkinCoachDismiss();
  let record = JSON.parse(h.store.get('hive.skin.coach.record.h1'));
  assert.ok(record.dismissedAt);
  assert.equal(record.proposal, undefined);
  assert.equal(h.store.has('hive.skin.selected.h1'), false);

  h.ctx.hiveSkinCoachNever();
  record = JSON.parse(h.store.get('hive.skin.coach.record.h1'));
  assert.equal(record.off, true);
  assert.equal(h.store.has('hive.skin.selected.h1'), false);
});

test('the Skin Coach has no network path (local signals only)', () => {
  const coach = source('skin-coach');
  assert.equal(/\bfetch\s*\(/.test(coach), false);
  assert.equal(/EventSource|sendBeacon|navigator\.sendBeacon/.test(coach), false);
  assert.match(coach, /stay in this browser on this spoke/);
});

test('section opens and density changes are counts stored locally', () => {
  const h = harness();
  h.window._lastStatus = { hiveId: 'h1', acmmLevel: 1 };
  h.store.clear();
  h.ctx.hiveSkinCoachRecordSection('pr-throughput-section');
  h.ctx.hiveSkinCoachRecordSection('pr-throughput-section');
  h.ctx.hiveSkinCoachRecordSection('cost-panel');
  h.ctx.hiveSkinCoachRecordDensityChange();
  const signals = JSON.parse(h.store.get('hive.experience.signals.h1'));
  assert.equal(signals.sections['pr-throughput-section'].opens, 2);
  assert.equal(signals.sections['cost-panel'].opens, 1);
  assert.equal(signals.densityChanges, 1);
  assert.equal(Object.prototype.hasOwnProperty.call(signals, 'titles'), false);
});

test('raising the ACMM level plays the New-at-L reveal once, and only upward', () => {
  const h = harness();
  h.ctx.hiveSetExperienceMatrix(matrixFixture());
  h.window._lastStatus = { hiveId: 'h1', acmmLevel: 1 };
  // A first visit records the level without fanfare.
  h.ctx.hiveApplyExperienceLayer(h.window._lastStatus);
  assert.equal(h.toasts.length, 0);
  assert.equal(h.store.get('hive.experience.level.h1'), '1');
  // The same level stays quiet.
  h.ctx.hiveApplyExperienceLayer({ hiveId: 'h1', acmmLevel: 1 });
  assert.equal(h.toasts.length, 0);
  // A rise toasts and highlights the sections the level made visible.
  h.ctx.hiveApplyExperienceLayer({ hiveId: 'h1', acmmLevel: 6 });
  assert.ok(h.toasts.some(([kind, message]) => kind === 'success' && /^New at L6/.test(message)));
  assert.equal(h.sections[0].classList.contains('xp-levelup'), false);
  assert.equal(h.sections[1].classList.contains('xp-levelup'), true);
  assert.equal(h.sections[2].classList.contains('xp-levelup'), true);
  // Re-applying the same level does not repeat the reveal.
  const toastsBefore = h.toasts.length;
  h.ctx.hiveApplyExperienceLayer({ hiveId: 'h1', acmmLevel: 6 });
  assert.equal(h.toasts.length, toastsBefore);
  // A drop stores the level quietly.
  h.ctx.hiveApplyExperienceLayer({ hiveId: 'h1', acmmLevel: 2 });
  assert.equal(h.toasts.length, toastsBefore);
  assert.equal(h.store.get('hive.experience.level.h1'), '2');
  // Another hive keeps its own level record.
  h.ctx.hiveApplyExperienceLayer({ hiveId: 'h2', acmmLevel: 3 });
  assert.equal(h.store.get('hive.experience.level.h2'), '3');
});

// S-27 (#23036): the untagged-control ratchet. A dashboard control is an
// element wired with data-action / data-change-action; RFC #22969 section 6
// defaults untagged controls to the intermediate tier, so the count may only
// fall. Tag new controls with data-ux-tier (plus data-acmm-min where the
// ACMM level matters) or lower this baseline in the same PR.
const UNTAGGED_CONTROL_BASELINE = 1969;

test('untagged-control ratchet: the shipped dashboard controls carry an experience tag', () => {
  const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');
  const controlAttribute = /data-(?:change-)?action="[^"]*"/g;
  let untagged = 0;
  let match;
  while ((match = controlAttribute.exec(html))) {
    const tagStart = html.lastIndexOf('<', match.index);
    const tagEnd = html.indexOf('>', match.index);
    const tag = html.slice(tagStart, tagEnd < 0 ? match.index + match[0].length : tagEnd + 1);
    if (!/data-(?:ux-tier|acmm-min|experience-control)=/.test(tag)) untagged += 1;
  }
  assert.ok(untagged <= UNTAGGED_CONTROL_BASELINE,
    'untagged dashboard controls rose to ' + untagged + ' (baseline ' + UNTAGGED_CONTROL_BASELINE + '): ' +
    'tag the new control with data-ux-tier, and data-acmm-min where the ACMM level matters, ' +
    'or lower the baseline in the same PR that removes untagged controls');
});

test('the reclaim countdown renders only from a valid server deadline', () => {
  const h = harness();
  const remaining = h.ctx.hiveOnboardingGateReclaimRemaining;
  // Absent, empty and invalid deadlines never render a timer.
  assert.equal(remaining('', Date.now()), null);
  assert.equal(remaining(undefined, Date.now()), null);
  assert.equal(remaining('not-a-time', Date.now()), null);
  // Valid deadline: derived from the server value, never a client TTL.
  const now = Date.parse('2026-12-11T10:00:00Z');
  const r = remaining('2026-12-11T12:30:00Z', now);
  assert.equal(r.expired, false);
  assert.equal(r.text, '2h 30m');
  // A passed deadline is "expired", not a negative countdown.
  const past = remaining('2026-12-11T09:00:00Z', now);
  assert.equal(past.expired, true);

  h.ctx.hiveApplyOnboardingGate({ done: false, steps: [{ id: 'github-app', done: false, reason: 'x' }], reclaim_deadline: '2099-12-11T12:30:00Z' });
  assert.equal(h.elements['onboarding-gate-reclaim'].hidden, false);
  assert.match(h.elements['onboarding-gate-reclaim'].textContent, /Time left to finish setup/);

  h.ctx.hiveApplyOnboardingGate({ done: false, steps: [{ id: 'github-app', done: false, reason: 'x' }] });
  assert.equal(h.elements['onboarding-gate-reclaim'].hidden, true);
  assert.equal(h.elements['onboarding-gate-reclaim'].textContent, '');
});

test('auto-switch to the beginner tier happens once and never overrides a personal pick', async () => {
  const h = harness();
  h.window._lastStatus = { hiveId: 'h1', acmmLevel: 4 };
  h.store.clear();
  // No personal pick: the switch runs, sets beginner and marks completion.
  const first = await h.ctx.hiveFirstRunAutoSwitch(h.window._lastStatus);
  assert.equal(first, true);
  assert.equal(h.store.get('hive.experience.tier.h1'), 'beginner');
  assert.equal(h.store.get('hive.first-run.completed.v1:h1'), '1');
  // Idempotent: a second call does nothing.
  assert.equal(await h.ctx.hiveFirstRunAutoSwitch(h.window._lastStatus), false);

  // A person with a personal skin pick is never overridden, and a completed
  // first run is never re-switched.
  const h2 = harness();
  h2.window._lastStatus = { hiveId: 'h2', acmmLevel: 2 };
  h2.store.clear();
  assert.equal(h2.ctx.hiveFirstRunShouldSwitch('person', h2.window._lastStatus), false);
  assert.equal(h2.ctx.hiveFirstRunShouldSwitch('device', h2.window._lastStatus), true);
  h2.ctx.hiveFirstRunMarkCompleted(h2.window._lastStatus);
  assert.equal(h2.ctx.hiveFirstRunShouldSwitch('device', h2.window._lastStatus), false);
  assert.equal(await h2.ctx.hiveFirstRunAutoSwitch(h2.window._lastStatus), false);
});

test('description prompts follow the viewer role, setup state and current description', () => {
  const h = harness();
  const firstRun = h.elements['onboarding-description-prompt'];
  const reminder = h.elements['hive-description-reminder'];
  const status = { done: false, steps: [], description_missing: true };

  h.window._hiveRole = 'read-write';
  h.ctx.hiveApplyOnboardingGate(status);
  assert.equal(firstRun.hidden, true);
  assert.equal(reminder.hidden, true);

  h.window._hiveRole = 'owner';
  assert.equal(h.ctx.hiveApplyOnboardingGate(status), 'gated');
  assert.equal(firstRun.hidden, false, 'private self-hosted setup prompts the owner');
  assert.equal(reminder.hidden, true);

  assert.equal(h.ctx.hiveApplyOnboardingGate({ ...status, done: true }), 'open');
  assert.equal(firstRun.hidden, true);
  assert.equal(reminder.hidden, true, 'private hives only prompt during setup');

  const publicStatus = { ...status, done: true, public_hive: true };
  h.ctx.hiveApplyOnboardingGate(publicStatus);
  assert.equal(reminder.hidden, true, 'not before the hive said whether this viewer dismissed it');
  h.ctx._descriptionReminderDismissed = false;
  h.ctx.hiveApplyOnboardingGate(publicStatus);
  assert.equal(reminder.hidden, false);
  h.ctx.hiveApplyOnboardingGate({ ...publicStatus, description_missing: false });
  assert.equal(reminder.hidden, true, 'saving a description hides the reminder');
  h.ctx.hiveApplyOnboardingGate(publicStatus);
  assert.equal(reminder.hidden, false, 'clearing a description brings the reminder back');

  h.window._hiveRole = 'read';
  h.ctx.hiveApplyOnboardingGate(publicStatus);
  assert.equal(reminder.hidden, true);
});

// The page as an owner opens it: GET /api/onboarding/status answers, then the
// shared status stream repaints. `dismissed` is what the hive has stored.
async function ownerPage(server) {
  const h = harness();
  const reminder = h.elements['hive-description-reminder'];
  const calls = [];
  h.window._hiveRole = 'owner';
  h.ctx.fetch = async (url, opts) => {
    calls.push([url, opts && opts.body]);
    if (url === '/api/banner-dismissed') {
      const answer = server.answers && server.answers.length ? server.answers.shift() : 200;
      if (answer === null) throw new TypeError('Failed to fetch');
      if (server.fails) return { ok: false, status: 500 };
      if (answer !== 200) return { ok: false, status: answer, json: async () => ({ error: 'read-only users cannot dismiss banners' }) };
      server.dismissed = true;
      return { ok: true, json: async () => ({ ok: true }) };
    }
    return { ok: true, json: async () => ({ done: true, steps: [], description_missing: server.missing, public_hive: true, description_reminder_dismissed: server.dismissed }) };
  };
  const frame = () => h.ctx.hiveApplyOnboardingGate({ done: true, steps: [], description_missing: server.missing, public_hive: true });
  frame();
  assert.equal(reminder.hidden, true, 'it does not flash up before the answer');
  await h.ctx.hiveLoadOnboardingStatus();
  return { h, reminder, calls, frame };
}

test('dismissing the description reminder hides it, and it stays hidden after a reload', async () => {
  const server = { missing: true, dismissed: false };
  const p = await ownerPage(server);
  assert.equal(p.reminder.hidden, false);
  await p.h.ctx.dismissHiveDescriptionReminder();
  assert.equal(p.reminder.hidden, true);
  assert.deepEqual(p.calls.at(-1), ['/api/banner-dismissed', '{"id":"hive-description"}']);
  p.frame();
  assert.equal(p.reminder.hidden, true, 'a status frame does not bring it back');
  const again = await ownerPage(server);
  assert.equal(again.reminder.hidden, true, 'nor does a reload, though there is still no description');
});

const dismissals = p => p.calls.filter(c => c[0] === '/api/banner-dismissed').length;

test('a dismissal clicked while the hive is starting is saved without an error', async () => {
  const server = { missing: true, dismissed: false, answers: [503, null, 502] };
  const p = await ownerPage(server);
  const saving = p.h.ctx.dismissHiveDescriptionReminder();
  assert.equal(p.reminder.hidden, true, 'it goes on the click, before the hive answers');
  p.frame();
  assert.equal(p.reminder.hidden, true, 'and stays away while the save is retried');
  await saving;
  assert.equal(dismissals(p), 4);
  assert.equal(server.dismissed, true);
  assert.equal(p.reminder.hidden, true);
  assert.deepEqual(p.h.toasts.map(t => t[0]), ['info']);
});

test('a dismissal that is never saved brings the reminder back and says so once', async () => {
  const p = await ownerPage({ missing: true, dismissed: false, fails: true });
  await p.h.ctx.dismissHiveDescriptionReminder();
  assert.equal(p.reminder.hidden, false);
  assert.equal(dismissals(p), 4, 'the first try and three more');
  assert.deepEqual(p.h.toasts, [['error', 'Could not dismiss this: the hive did not answer. Try again in a minute.']]);
});

test('a refused dismissal is reported at once and not sent again', async () => {
  const p = await ownerPage({ missing: true, dismissed: false, answers: [403] });
  await p.h.ctx.dismissHiveDescriptionReminder();
  assert.equal(p.reminder.hidden, false);
  assert.equal(dismissals(p), 1);
  assert.deepEqual(p.h.toasts, [['error', 'Could not dismiss this: read-only users cannot dismiss banners']]);
});

test('the reminder goes away when a description is saved, also under an older status frame', async () => {
  assert.equal((await ownerPage({ missing: false, dismissed: false })).reminder.hidden, true);
  const p = await ownerPage({ missing: true, dismissed: false });
  p.h.ctx.hiveDescriptionSaved('What this hive works on');
  assert.equal(p.reminder.hidden, true);
  p.frame();
  assert.equal(p.reminder.hidden, true);
});

test('the description stays in Settings, General, whatever became of the reminder', () => {
  const settings = source('config-governor');
  assert.match(settings, /data-setting-key="project\.description"[^]*?id="cfg-hive-description"[^]*?data-action="saveHiveDescription"/);
  assert.match(settings, /hiveDescriptionSaved\(input\.value\)/);
  assert.match(source('config-state'), /tab: 'General'[^}]*key: 'project\.description'/);
  const notice = fs.readFileSync(path.join(__dirname, 'static-src/html/root-notices.html'), 'utf8');
  assert.match(notice, /id="hive-description-reminder"[^]*?<button type="button"[^>]*data-action="dismissHiveDescriptionReminder" aria-label="Dismiss"/);
});

test('both description prompts link directly to the Description setting', () => {
  for (const file of ['root-notices.html', 'onboarding-gate.html']) {
    const html = fs.readFileSync(path.join(__dirname, 'static-src/html', file), 'utf8');
    assert.match(html, /href="#settings\/project\.description"[^>]*>Describe this hive for contributors<\/a>/);
  }
});

test('the optional budget step is never part of the required steps', () => {
  const h = harness();
  h.ctx.hiveApplyOnboardingGate({
    done: false,
    steps: [{ id: 'github-app', done: false, reason: 'x' }],
    budget_presets: [{ id: 'small', label: 'Small', totalTokens: 5000000, periodDays: 7, recommended: true }],
  });
  assert.doesNotMatch(h.elements['onboarding-gate-steps'].innerHTML, /budget/i);
  assert.equal(h.elements['onboarding-gate-optional'].hidden, false);
  assert.match(h.elements['onboarding-gate-optional'].innerHTML, /optional, recommended/);
});

test('onboarding gate passes step.agent to welcomeShowAgentCard and welcomeShowAgentCard selects it', () => {
  const h = harness();
  h.window._hiveRole = 'owner';
  vm.runInContext("_onboardingGateRole = 'owner'", h.ctx);
  h.ctx.hiveApplyOnboardingGate({
    done: false,
    steps: [
      { id: 'methods', done: false, agent: 'architect', reason: 'Agent architect has no model chosen yet.' },
      { id: 'models', done: false, reason: 'Agent guide has no model chosen yet.' },
    ],
  });
  const html = h.elements['onboarding-gate-steps'].innerHTML;
  assert.match(html, /data-action="welcomeShowAgentCard" data-arg0="architect"/);
  assert.match(html, /data-action="welcomeShowAgentCard">Pick a method and model</);

  const selected = [];
  const welcomeCtx = vm.createContext({
    document: h.document,
    window: Object.assign({}, h.window, {
      _lastStatus: {
        hiveId: 'h1',
        agents: [
          { name: 'guide', cli: 'claude', model: 'claude-opus-4-6' },
          { name: 'architect', cli: 'copilot', model: 'auto' },
        ],
      },
    }),
    console,
    localStorage: h.ctx.localStorage,
    fetch: () => Promise.resolve({ ok: false, json: async () => null }),
    setTimeout, clearTimeout,
    dashboardScheduleWork: () => Promise.resolve(),
    dashboardSetInterval: () => 0,
    checkGHAuth: () => {},
    GH_AUTH_CHECK_INTERVAL_MS: 60000,
    initNPSSurvey: () => {},
    SINGLE_OPTION_BACKENDS: ['bob'],
    modelsForBackend: () => [],
    isAutoModelSentinel: (b, m) => b === 'copilot' && m === 'auto',
    ocSelectAgent: name => selected.push(name),
    Date, JSON, Promise, Object, Array, String, Number, Set,
  });
  vm.runInContext(source('welcome'), welcomeCtx);

  welcomeCtx.welcomeShowAgentCard('architect');
  assert.deepEqual(selected, ['architect']);

  // Without an explicit agent name, pick the first agent missing a method or model instead of agents[0].
  welcomeCtx.welcomeShowAgentCard();
  assert.deepEqual(selected, ['architect', 'architect']);

  // When all agents are configured, fall back to the first agent.
  welcomeCtx.window._lastStatus.agents[1].model = 'claude-sonnet-4-6';
  welcomeCtx.welcomeShowAgentCard();
  assert.deepEqual(selected, ['architect', 'architect', 'guide']);
});

// Regression: a visible sidebar entry whose section the layer hides must open
// on click (and stay open for the session), instead of scrolling to a
// display:none card. The reveal is session-only; a reload returns to the
// tier's intended default.
test('an explicit click reveals a section the layer hides, for the session', () => {
  const h = harness();
  h.ctx.hiveSetExperienceMatrix(matrixFixture());
  // L1 beginner hides repos-section; apply the layer to the fake DOM.
  h.ctx.hiveApplyExperienceLayer({ hiveId: 'h1', acmmLevel: 1 });
  const repos = h.sections.find((s) => s.getAttribute('data-dashboard-section') === 'repos-section');
  assert.equal(repos.classList.contains('xp-section-hidden'), true);
  const navRepos = h.navItems.find((n) => n.getAttribute('data-section') === 'repos-section');
  assert.equal(navRepos.classList.contains('xp-nav-hidden'), true);

  assert.equal(h.ctx.hiveExperienceSectionHidden('repos-section'), true);
  assert.equal(h.ctx.hiveExperienceRevealSection('repos-section'), true);
  assert.equal(repos.classList.contains('xp-section-hidden'), false);
  assert.equal(navRepos.classList.contains('xp-nav-hidden'), false);

  // Re-applying the same layer must not re-hide what the viewer opened.
  h.ctx.hiveApplyExperienceLayer({ hiveId: 'h1', acmmLevel: 1 });
  assert.equal(repos.classList.contains('xp-section-hidden'), false);

  // A section the layer already shows is a no-op.
  assert.equal(h.ctx.hiveExperienceRevealSection('overview-section'), false);
});

// Regression (#27061): a skin that leads with a section (basic-view leads
// with customers) pins it past this layer, so the level and tier matrix
// cannot hide the section or its sidebar entry from a beginner. The pin is
// presentation only: the role and feature gates are untouched.
test('a section pinned by the current skin stays visible under the layer', () => {
  const h = harness();
  h.ctx.hiveSetExperienceMatrix(matrixFixture());
  // js/skins.js exposes the pin through window.hiveSkinPinnedSection once
  // its layout applies; simulate that for a section the layer hides.
  h.window.hiveSkinPinnedSection = (id) => id === 'repos-section';
  h.ctx.hiveApplyExperienceLayer({ hiveId: 'h1', acmmLevel: 1 });
  const repos = h.sections.find((s) => s.getAttribute('data-dashboard-section') === 'repos-section');
  assert.equal(repos.classList.contains('xp-section-hidden'), false, 'a pinned section must not be hidden by the layer');
  const navRepos = h.navItems.find((n) => n.getAttribute('data-section') === 'repos-section');
  assert.equal(navRepos.classList.contains('xp-nav-hidden'), false, 'a pinned section keeps its sidebar entry');

  // An unpinned section the same layer hides stays hidden.
  const agents = h.sections.find((s) => s.getAttribute('data-dashboard-section') === 'agents-section');
  assert.equal(agents.classList.contains('xp-section-hidden'), true);

  // A skin that goes away (a layout without the pin) drops the promise, and
  // the next apply returns the section to the layer's default.
  delete h.window.hiveSkinPinnedSection;
  h.ctx.hiveApplyExperienceLayer({ hiveId: 'h1', acmmLevel: 1 });
  assert.equal(repos.classList.contains('xp-section-hidden'), true, 'without the pin the layer hides the section again');
});
