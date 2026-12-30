// Mini usage gauges pinned under the navbar (#20894): the arc and number are
// the share LEFT, the same value the Overview "Usage left" dials show, coloured
// with the Overview's thresholds, one gauge per provider with model-specific limits
// left out, and the block is hidden while the Overview usage panel is on
// screen (flying in when it leaves, fading out with no fly-back on return).
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const plain = value => JSON.parse(JSON.stringify(value));

const NOW = Date.parse('2026-12-01T18:00:00Z');

function gaugeModel() {
  const src = fs.readFileSync(path.join(__dirname, 'static-src/js/subscription-gauge.js'), 'utf8');
  const model = src.match(/function subscriptionGaugeModel\([^\n]*\) \{[\s\S]*?\n    \}/);
  assert.ok(model, 'subscriptionGaugeModel found');
  const ctx = vm.createContext({});
  vm.runInContext(model[0] + '\nthis.model = subscriptionGaugeModel;', ctx);
  return ctx.model;
}

const EXPORTS = ['usageMiniLeftPct', 'usageMiniStatus', 'usageMiniPickDial', 'usageMiniItems', 'usageMiniVisibility',
  'usageMiniInView', 'usageMiniArc', 'usageMiniApply', 'usageMiniObserve', 'USAGE_MINI_VISIBLE_RATIO'];

function loadMini(globals) {
  // usage-mini.js leans on usage-mini-place.js (#28602): a render is held
  // while the block is pressed, and the block can be folded into a tab.
  const src = ['usage-mini-place', 'usage-mini'].map((name) => fs.readFileSync(path.join(__dirname, 'static-src/js', name + '.js'), 'utf8')).join('\n');
  const ctx = vm.createContext(Object.assign({}, globals || {}));
  vm.runInContext(src + '\n' + EXPORTS.map(n => 'this.' + n + ' = ' + n + ';').join('\n'), ctx);
  return ctx;
}

const M = loadMini();
const model = gaugeModel();

// Hive's hive shape: Claude weekly (all models), 5-hour and a Fable-only
// weekly limit; Copilot premium requests plus chat.
const HEADROOM = {
  used_by: { anthropic: ['scanner', 'reviewer'], github: ['outreach'] },
  providers: [
    { provider: 'anthropic', captured_at: '2026-12-01T17:58:00Z', limits: [
      { id: 'five_hour', kind: 'session', pct_remaining: 70, duration_mins: 300, resets_at: '2026-12-01T20:00:00Z' },
      { id: 'seven_day_fable', kind: 'weekly', pct_remaining: 5, duration_mins: 10080, scope: { scope: 'fable' }, resets_at: '2026-12-04T22:59:00Z' },
      { id: 'weekly_all', kind: 'weekly', pct_remaining: 12, duration_mins: 10080, resets_at: '2026-12-04T22:59:00Z' },
    ] },
    { provider: 'github', captured_at: '2026-12-01T17:58:00Z', limits: [
      { id: 'chat', kind: 'monthly', pct_remaining: 99, duration_mins: 43200 },
      { id: 'premium_interactions', kind: 'monthly', pct_remaining: 78, duration_mins: 43200, resets_at: '2027-01-01T00:00:00Z' },
    ] },
  ],
};

test('the mini gauge reads the Overview percentage left directly, no inversion', () => {
  assert.equal(M.usageMiniLeftPct(12), 12);
  assert.equal(M.usageMiniLeftPct(78), 78);
  assert.equal(M.usageMiniLeftPct(100), 100);
  assert.equal(M.usageMiniLeftPct(0), 0);
  assert.equal(M.usageMiniLeftPct(-5), 0, 'clamped');
  assert.equal(M.usageMiniLeftPct(140), 100, 'clamped');
  assert.equal(M.usageMiniLeftPct(undefined), 0);
});

test('colour thresholds: red at 10 left or less, amber at 25 or less, else green', () => {
  assert.equal(M.usageMiniStatus(0), 'error');
  assert.equal(M.usageMiniStatus(10), 'error');
  assert.equal(M.usageMiniStatus(11), 'warn');
  assert.equal(M.usageMiniStatus(25), 'warn');
  assert.equal(M.usageMiniStatus(26), 'ok');
  assert.equal(M.usageMiniStatus(100), 'ok');
});

test('colour matches the Overview dial at every percentage left', () => {
  for (let left = 0; left <= 100; left++) {
    const m = model({ used_by: { anthropic: ['a'] }, providers: [{ provider: 'anthropic', limits: [
      { id: 'weekly_all', kind: 'weekly', pct_remaining: left, duration_mins: 10080 }] }] }, NOW);
    assert.equal(M.usageMiniStatus(left), m.rows[0].dials[0].status, left + '% left');
    assert.equal(M.usageMiniItems(m)[0].status, m.rows[0].dials[0].status);
  }
});

test('one gauge per provider: the provider total, never a model-specific limit', () => {
  const items = M.usageMiniItems(model(HEADROOM, NOW));
  assert.deepEqual(plain(items.map(i => [i.provider, i.name, i.label, i.left, i.status])), [
    ['anthropic', 'Claude', 'Weekly', 12, 'warn'],
    ['github', 'Copilot', 'Premium requests', 78, 'ok'],
  ]);
  assert.ok(!items.some(i => /Fable|model-specific/.test(i.label)), 'Weekly (Fable) is left out even though it has the least left');
  assert.equal(items[0].resetsAt, '2026-12-04T22:59:00.000Z');
});

test('providers are deduplicated and rows without a reading get no gauge', () => {
  const dial = { id: 'weekly_all', shortName: '', label: 'Weekly', pctLeft: 40 };
  const items = M.usageMiniItems({ shown: true, rows: [
    { provider: 'anthropic', name: 'Claude', state: 'reading', dials: [dial] },
    { provider: 'anthropic', name: 'Claude', state: 'reading', dials: [Object.assign({}, dial, { pctLeft: 1 })] },
    { provider: 'github', name: 'Copilot', state: 'no-reading', reason: 'not signed in' },
    { provider: 'openai', name: 'Codex', state: 'reading', dials: [{ id: 'seven_day_x', shortName: 'model', label: 'Weekly (X)', pctLeft: 3 }] },
  ] });
  assert.deepEqual(plain(items.map(i => [i.provider, i.left])), [['anthropic', 40]]);
  assert.deepEqual(plain(M.usageMiniItems(null)), []);
  assert.deepEqual(plain(M.usageMiniItems({ shown: false, rows: [] })), []);
});

test('a provider with only a 5-hour limit still gets its one gauge', () => {
  const pick = M.usageMiniPickDial([
    { id: 'seven_day_fable', shortName: 'model', pctLeft: 1 },
    { id: 'five_hour', shortName: '5-hour', pctLeft: 50 },
  ]);
  assert.equal(pick.id, 'five_hour');
  assert.equal(M.usageMiniPickDial([{ id: 'seven_day_fable', shortName: 'model', pctLeft: 1 }]), null);
});

test('horseshoe arc: empty track spans 270 degrees with the large-arc flag', () => {
  assert.match(M.usageMiniArc(135, 405), / 0 1 1 /);
  assert.match(M.usageMiniArc(135, 135 + 270 * 0.3), / 0 0 1 /);
});

test('visibility: hidden while the Overview panel is on screen, fly-in only when it leaves', () => {
  assert.deepEqual(plain(M.usageMiniVisibility(null, true, false)), { shown: false, effect: 'fade-out' });
  assert.deepEqual(plain(M.usageMiniVisibility(false, true, false)), { shown: false, effect: 'none' });
  assert.deepEqual(plain(M.usageMiniVisibility(false, false, false)), { shown: true, effect: 'fly-in' });
  assert.deepEqual(plain(M.usageMiniVisibility(true, true, false)), { shown: false, effect: 'fade-out' }, 'no fly-back');
  assert.deepEqual(plain(M.usageMiniVisibility(false, false, true)), { shown: true, effect: 'show' }, 'reduced motion');
  assert.deepEqual(plain(M.usageMiniVisibility(true, true, true)), { shown: false, effect: 'hide' });
  assert.equal(M.usageMiniInView({ isIntersecting: true, intersectionRatio: 0.5 }), true);
  assert.equal(M.usageMiniInView({ isIntersecting: true, intersectionRatio: M.USAGE_MINI_VISIBLE_RATIO / 2 }), false);
  assert.equal(M.usageMiniInView({ isIntersecting: false, intersectionRatio: 0 }), false);
});

function fakeDom(opts) {
  const classes = new Set(['usage-mini', 'usage-mini--away']);
  const animations = [];
  const rect = (r) => () => Object.assign({ left: 0, top: 0, width: 0, height: 0, bottom: 0 }, r);
  const doc = { activeElement: null };
  const focusedChild = { name: 'gauge-button' };
  const host = {
    hidden: false,
    classList: {
      add: c => classes.add(c),
      toggle: (c, on) => (on ? classes.add(c) : classes.delete(c)),
      contains: c => classes.has(c),
    },
    contains: el => el === focusedChild,
    getBoundingClientRect: rect({ left: 1300, top: 56, width: 110, height: 46, bottom: 102 }),
    animate: (frames, timing) => {
      const a = { frames, timing, flyingAtStart: classes.has('usage-mini--flying'), awayAtStart: classes.has('usage-mini--away'), cancel() {} };
      animations.push(a);
      return a;
    },
  };
  const attrs = {};
  const panel = {
    getBoundingClientRect: rect({ left: 300, top: 400, width: 600, height: 200, bottom: 600 }),
    hasAttribute: n => n in attrs,
    setAttribute: (n, v) => { attrs[n] = v; },
    focus: () => { doc.activeElement = panel; },
  };
  const els = { 'usage-mini': host, 'overview-usage-gauge': opts.panel === false ? null : panel, 'oc-topbar': { getBoundingClientRect: rect({ bottom: 48 }) } };
  let observerCb = null;
  let observerOpts = null;
  const observed = [];
  class FakeIO {
    constructor(cb, o) { observerCb = cb; observerOpts = o; }
    observe(t) { observed.push(t); }
    disconnect() {}
  }
  doc.getElementById = id => els[id] || null;
  doc.querySelector = () => (opts.panel === false ? null : panel);
  const ctx = loadMini({
    document: doc,
    window: { innerHeight: 900, addEventListener() {}, matchMedia: () => ({ matches: !!opts.reduce }) },
    IntersectionObserver: FakeIO,
  });
  return { ctx, host, doc, panel, attrs, focusedChild, classes, animations, fire: e => observerCb([e]), observed, observerOpts: () => observerOpts };
}

test('wired to the Overview panel: hidden while it intersects, flies in when it scrolls away, no fly-back', () => {
  const d = fakeDom({});
  d.ctx.usageMiniObserve();
  assert.equal(d.observed.length, 1, 'observes the Overview usage panel');
  assert.equal(d.observerOpts().rootMargin, '-48px 0px 0px 0px', 'the fixed navbar does not count as viewport');
  d.fire({ isIntersecting: true, intersectionRatio: 0.9 });
  assert.ok(d.classes.has('usage-mini--away'), 'hidden while the Overview gauges are on screen');
  assert.equal(d.animations.length, 0);
  d.fire({ isIntersecting: false, intersectionRatio: 0 });
  assert.ok(!d.classes.has('usage-mini--away'), 'shown once the panel leaves the viewport');
  assert.equal(d.animations.length, 1, 'flies in');
  const a = d.animations[0];
  assert.equal(a.flyingAtStart, true, 'CSS transitions are off while the fly-in runs');
  assert.equal(a.timing.duration, 520);
  assert.equal(a.timing.easing, 'cubic-bezier(.2,.8,.2,1)');
  assert.equal(a.frames[0].opacity, 0);
  assert.match(a.frames[0].transform, /^translate\(-755px, 421px\) scale\(2\.2\)$/, 'starts centred on the big gauges');
  assert.equal(a.frames[1].transform, 'translate(0px, 0px) scale(1)');
  a.onfinish();
  assert.ok(!d.classes.has('usage-mini--flying'), 'transitions come back after the flight');
  d.fire({ isIntersecting: true, intersectionRatio: 0.5 });
  assert.ok(d.classes.has('usage-mini--away'), 'hidden again on return');
  assert.equal(d.animations.length, 1, 'returning only fades out: no reverse animation');
});

test('a focused gauge hands keyboard focus to the Overview panel when the block hides', () => {
  const d = fakeDom({});
  d.ctx.usageMiniObserve();
  d.fire({ isIntersecting: false, intersectionRatio: 0 });
  d.doc.activeElement = d.focusedChild;
  d.fire({ isIntersecting: true, intersectionRatio: 0.9 });
  assert.equal(d.doc.activeElement, d.panel);
  assert.equal(d.attrs.tabindex, '-1');
});

test('reduced motion: shows and hides with no fly-in', () => {
  const d = fakeDom({ reduce: true });
  d.ctx.usageMiniObserve();
  d.fire({ isIntersecting: false, intersectionRatio: 0 });
  assert.ok(!d.classes.has('usage-mini--away'));
  assert.equal(d.animations.length, 0);
});

test('no Overview panel rendered: the block shows, fading in without flying from anywhere', () => {
  const d = fakeDom({ panel: false });
  d.ctx.usageMiniObserve();
  assert.equal(d.observed.length, 0);
  assert.ok(!d.classes.has('usage-mini--away'));
  assert.equal(d.animations.length, 1);
  assert.equal(d.animations[0].frames[0].transform, 'translate(0px, 0px) scale(1)');
  assert.equal(d.animations[0].frames[0].opacity, 0);
});

function fakeEl(tag) {
  const el = {
    tag, attrs: {}, dataset: {}, children: [], textContent: '', className: '',
    setAttribute(n, v) { this.attrs[n] = String(v); },
    appendChild(c) { this.children.push(c); return c; },
  };
  return el;
}
const walk = (el, out = []) => { out.push(el); (el.children || []).forEach(c => walk(c, out)); return out; };
const textOf = el => walk(el).map(n => (n.children && n.children.length ? '' : (n.textContent || ''))).join('');

test('renderUsageMini: one gauge per provider, number without a % sign, details only in the tooltip and aria-label', () => {
  // The gauges are drawn into #usage-mini-gauges, the only part a refresh
  // rebuilds; the host carries them and the drag/collapse controls (#28602).
  const gauges = { kids: [], contains: () => false, replaceChildren(...k) { this.kids = k; } };
  const host = {
    hidden: true, kids: [gauges], addEventListener() {},
    style: { setProperty() {}, removeProperty() {} },
    classList: { add() {}, toggle() {}, contains: () => false },
    contains: () => false,
    replaceChildren(...k) { this.kids = k; },
    getBoundingClientRect: () => ({ left: 0, top: 0, width: 0, height: 0, bottom: 0 }),
  };
  const els = { 'usage-mini': host, 'usage-mini-gauges': gauges };
  const ctx = loadMini({
    document: {
      activeElement: null,
      getElementById: id => els[id] || null,
      querySelector: () => null,
      createElement: fakeEl,
      createElementNS: (ns, tag) => fakeEl(tag),
      createTextNode: t => ({ textContent: t }),
    },
    window: { innerHeight: 900, addEventListener() {}, matchMedia: () => ({ matches: true }) },
    subscriptionGaugeOwner: () => true,
    subscriptionGaugeOverviewEnabled: () => true,
    subscriptionGaugeCurrentModel: () => model(HEADROOM, NOW),
    formatDashboardDateTime: iso => 'at ' + iso.slice(0, 10),
  });
  vm.runInContext('renderUsageMini();', ctx);
  assert.equal(host.hidden, false);
  assert.equal(gauges.kids.length, 2, 'Claude and Copilot only; no Fable gauge');
  const [claude, copilot] = gauges.kids;
  assert.equal(claude.dataset.provider, 'anthropic');
  assert.equal(claude.dataset.status, 'warn');
  assert.equal(claude.dataset.action, 'openSubscriptionGaugeOverview', 'click goes to the Overview usage panel');
  assert.equal(copilot.dataset.status, 'ok');
  const centre = walk(claude).find(n => n.tag === 'text');
  assert.equal(centre.textContent, '12', 'percentage remaining with no % sign');
  const svg = claude.children[0];
  assert.equal(svg.attrs['aria-hidden'], 'true');
  const tip = claude.children[1];
  assert.equal(tip.className, 'usage-mini__tip');
  assert.equal(textOf(tip), 'Claude · 12% remaining · resets at 2026-12-04');
  assert.match(claude.attrs['aria-label'], /^Claude plan: 12% remaining of the Weekly limit, resets at 2026-12-04\./);
  const visible = walk(claude).filter(n => n !== tip && !walk(tip).includes(n)).map(n => n.textContent || '').join('');
  assert.ok(!/Claude|remaining|left|%/.test(visible), 'no provider name or caption outside the tooltip');
});

test('renderUsageMini hides the block when there is nothing to show', () => {
  const gauges = { kids: ['x'], replaceChildren(...k) { this.kids = k; } };
  const host = { hidden: false, kids: ['x'], addEventListener() {}, replaceChildren(...k) { this.kids = k; } };
  const ctx = loadMini({
    document: { getElementById: id => (id === 'usage-mini' ? host : id === 'usage-mini-gauges' ? gauges : null) },
    window: {},
    subscriptionGaugeOwner: () => true,
    subscriptionGaugeOverviewEnabled: () => true,
    subscriptionGaugeCurrentModel: () => model({ providers: [] }, NOW),
  });
  vm.runInContext('renderUsageMini();', ctx);
  assert.equal(host.hidden, true);
  assert.equal(gauges.kids.length, 0);
});
