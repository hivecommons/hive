// Hub My Hives experience tiers + settings popover (hub package). Executes
// the SHIPPED script sections from assets/dashboard.html in a vm against a
// tiny fake DOM and a fake localStorage: no browser, no server. This is the
// behavioral half of the wiring tests - the view-level bug shipped because
// every Go test only checked markup, while the click path did not exist.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const html = fs.readFileSync(path.join(__dirname, 'assets', 'dashboard.html'), 'utf8');

// The experience tier section and the settings popover section are
// contiguous in the main script block; extract them by their marker
// comments so the shipped code (not a copy) is what runs.
const SECTION_START = '/* ---- Experience tiers (hub My Hives)';
const SECTION_END = '/* ---- Quadrant kite';
function shippedSections() {
  const start = html.indexOf(SECTION_START);
  const end = html.indexOf(SECTION_END);
  assert.ok(start >= 0, 'experience tier section marker not found');
  assert.ok(end > start, 'quadrant kite section marker not found');
  return html.slice(start, end);
}

function classList() {
  const set = new Set();
  return {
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
  const listeners = {};
  const el = {
    id,
    hidden: false,
    textContent: '',
    focusCalls: 0,
    classList: classList(),
    getAttribute(name) { return Object.prototype.hasOwnProperty.call(attributes, name) ? attributes[name] : null; },
    setAttribute(name, value) { attributes[name] = String(value); },
    addEventListener(type, fn) { (listeners[type] = listeners[type] || []).push(fn); },
    contains() { return false; },
    closest(selector) { return selector === this.closestSelector ? this : null; },
    fire(type, ev) { (listeners[type] || []).forEach(fn => fn(ev)); },
    focus() { this.focusCalls++; },
  };
  el.listeners = listeners;
  return el;
}

function harness() {
  const store = new Map();
  const listeners = {};

  const tierButtons = [
    element('tier-beginner', { 'data-xp-tier-option': 'beginner' }),
    element('tier-intermediate', { 'data-xp-tier-option': 'intermediate' }),
    element('tier-advanced', { 'data-xp-tier-option': 'advanced' }),
  ];
  // The click handlers reach buttons through event.target.closest(); give
  // each fake its match so the delegated path resolves like a real click.
  tierButtons.forEach(b => { b.closestSelector = '[data-xp-tier-option]'; });
  // Gated blocks the apply loop walks: an intermediate-only block, an
  // advanced-only block and a beginner-only block.
  const gatedIntermediate = element('gated-intermediate', {
    'data-experience-control': 'fleet-table', 'data-ux-tier': 'intermediate',
  });
  const gatedAdvanced = element('gated-advanced', {
    'data-experience-control': 'version-detail', 'data-ux-tier': 'advanced',
  });
  const gatedBeginner = element('gated-beginner', {
    'data-experience-control': 'beginner-cards', 'data-ux-tier': 'beginner',
  });
  const gated = [gatedIntermediate, gatedAdvanced, gatedBeginner];

  const group = element('hub-experience-tier');
  group.querySelectorAll = () => tierButtons;

  const themeLabel = element('hub-theme-mode-label');
  const themeSwitch = element('hub-theme-mode', { role: 'switch' });
  const settingsBtn = element('hub-settings-btn');
  settingsBtn.closestSelector = '#hub-settings-btn';
  const popover = element('hub-settings-popover');
  // The shipped markup starts the popover hidden; the toggle opens it.
  popover.hidden = true;
  popover.querySelectorAll = () => [themeSwitch];
  const skinPicker = element('hub-skin-picker');
  skinPicker.hidden = true;

  const body = element('body');
  const document = {
    body,
    addEventListener(type, fn) { (listeners[type] = listeners[type] || []).push(fn); },
    getElementById(id) {
      return {
        'hub-experience-tier': group,
        'hub-settings-popover': popover,
        'hub-settings-btn': settingsBtn,
        'hub-theme-mode': themeSwitch,
        'hub-theme-mode-label': themeLabel,
        'hub-skin-picker': skinPicker,
      }[id] || null;
    },
    querySelectorAll(selector) {
      if (selector === '[data-experience-control][data-ux-tier]') return gated;
      if (selector === '[data-xp-tier-option]') return tierButtons;
      return [];
    },
  };
  const localStorage = {
    getItem: k => (store.has(k) ? store.get(k) : null),
    setItem: (k, v) => store.set(k, String(v)),
    removeItem: k => store.delete(k),
  };

  const context = {
    document,
    localStorage,
    console,
    window: { location: { search: '' } },
    URLSearchParams: class { constructor() {} get() { return null; } },
  };
  vm.createContext(context);
  vm.runInContext(shippedSections(), context, { filename: 'hub-experience-sections.js' });

  const fire = (type, ev) => (listeners[type] || []).forEach(fn => fn(ev));
  return {
    context, store, fire,
    tierButtons, gatedIntermediate, gatedAdvanced, gatedBeginner,
    group, settingsBtn, popover, themeSwitch, themeLabel, skinPicker, body,
  };
}

test('clicking a tier option applies the gating class and persists it', () => {
  const h = harness();
  // The failure mode this guards: markup renders, arrow keys work, but the
  // CLICK path does not exist, so the page never changes.
  h.fire('click', { target: h.tierButtons[1] });

  assert.ok(h.body.classList.contains('xp-tier-intermediate'),
    'clicking Intermediate must apply body class xp-tier-intermediate');
  assert.equal(h.store.get('hive.hub.experience.tier.anonymous'), 'intermediate',
    'clicking a tier must persist the choice');
  assert.equal(h.tierButtons[1].getAttribute('aria-pressed'), 'true',
    'the clicked option must be marked selected');
  assert.equal(h.tierButtons[0].getAttribute('aria-pressed'), 'false');

  // Gating actually flips: intermediate block shows, advanced hides.
  assert.ok(h.gatedIntermediate.classList.contains('xp-tier-hidden') === false,
    'intermediate block must show at intermediate');
  assert.ok(h.gatedAdvanced.classList.contains('xp-tier-hidden'),
    'advanced block must hide at intermediate');
  assert.ok(h.gatedBeginner.classList.contains('xp-tier-hidden'),
    'beginner-only block must hide at intermediate');

  // Switching back to beginner re-applies in the other direction.
  h.fire('click', { target: h.tierButtons[0] });
  assert.ok(h.body.classList.contains('xp-tier-beginner'),
    'clicking Beginner must apply body class xp-tier-beginner');
  assert.ok(h.gatedIntermediate.classList.contains('xp-tier-hidden'),
    'intermediate block must hide at beginner');
  assert.ok(h.gatedBeginner.classList.contains('xp-tier-hidden') === false,
    'beginner-only block must show at beginner');
});

test('clicking outside the tier options does not switch tiers', () => {
  const h = harness();
  h.fire('click', { target: h.tierButtons[0] });
  assert.ok(h.body.classList.contains('xp-tier-beginner'));
  const bystander = element('some-other-button');
  h.fire('click', { target: bystander });
  assert.ok(h.body.classList.contains('xp-tier-beginner'),
    'an unrelated click must not change the tier');
});

test('admin sections require BOTH hub_admin and a non-beginner tier', () => {
  const h = harness();
  // The shipped predicate is what loadAdminUsers and the tier switch call.
  // A non-admin (including a read-only "View as <user>" session, whose auth
  // payload reports hub_admin=false) never sees the operator console, and
  // neither does anyone on Beginner, however privileged.
  assert.equal(typeof h.context.hubAdminSectionsVisible, 'function',
    'hubAdminSectionsVisible must be defined in the shipped experience section');
  const visible = h.context.hubAdminSectionsVisible;

  assert.equal(visible(true, 'intermediate'), true, 'an admin at Intermediate sees the console');
  assert.equal(visible(true, 'advanced'), true, 'an admin at Full sees the console');
  assert.equal(visible(true, 'beginner'), false, 'Beginner hides the console even for an admin');
  assert.equal(visible(false, 'beginner'), false, 'a non-admin beginner never sees the console');
  assert.equal(visible(false, 'intermediate'), false, 'a read-only non-admin at Intermediate must not see the console');
  assert.equal(visible(false, 'advanced'), false, 'a read-only non-admin at Full must not see the console');
  assert.equal(visible(undefined, 'advanced'), false, 'an unresolved identity is not an admin');
});

test('switching to Beginner re-evaluates the admin sections without throwing', () => {
  const h = harness();
  // The harness has no admin DOM nodes, which is the point: the extracted
  // section must survive the call (the real applier is guarded by typeof) and
  // still apply the tier class so CSS-side hiding works.
  assert.doesNotThrow(() => h.fire('click', { target: h.tierButtons[0] }));
  assert.ok(h.body.classList.contains('xp-tier-beginner'));
});

test('settings popover opens on click, Escape closes it and returns focus', () => {
  const h = harness();
  // Clicking the gear opens the popover and moves focus into it.
  h.fire('click', { target: h.settingsBtn });
  assert.equal(h.popover.hidden, false, 'popover must open on gear click');
  assert.equal(h.settingsBtn.getAttribute('aria-expanded'), 'true');
  assert.ok(h.themeSwitch.focusCalls > 0, 'focus must move into the popover');

  // Escape closes the popover and returns focus to the button.
  h.fire('keydown', { key: 'Escape' });
  assert.equal(h.popover.hidden, true, 'Escape must close the popover');
  assert.equal(h.settingsBtn.getAttribute('aria-expanded'), 'false');
  assert.ok(h.settingsBtn.focusCalls > 0, 'focus must return to the gear button');
});

test('click outside an open popover closes it without stealing focus', () => {
  const h = harness();
  h.fire('click', { target: h.settingsBtn });
  assert.equal(h.popover.hidden, false);
  const outside = element('page-body');
  outside.contains = () => false;
  h.fire('click', { target: outside });
  assert.equal(h.popover.hidden, true, 'click-outside must close the popover');
  assert.equal(h.settingsBtn.focusCalls, 0, 'click-outside must not move focus');
});

test('theme toggle flips light mode and persists the choice', () => {
  const h = harness();
  // Default is dark: the switch reads unchecked, the label says Dark mode.
  assert.equal(h.themeSwitch.getAttribute('aria-checked'), 'false');
  assert.equal(h.themeLabel.textContent, 'Dark mode');
  // Clicking the switch toggles to light.
  h.themeSwitch.fire('click', {});
  assert.ok(h.body.classList.contains('light-mode'), 'toggle must apply body.light-mode');
  assert.equal(h.themeSwitch.getAttribute('aria-checked'), 'true');
  assert.equal(h.themeLabel.textContent, 'Light mode');
  assert.equal(h.store.get('hive.hub.theme.mode'), 'light', 'toggle must persist the mode');
  // And back to dark.
  h.themeSwitch.fire('click', {});
  assert.ok(!h.body.classList.contains('light-mode'));
  assert.equal(h.store.get('hive.hub.theme.mode'), 'dark');
});
