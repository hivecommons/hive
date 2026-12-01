// Mini usage gauges pinned under the navbar (#20894): the arc and number are
// the share USED (100 minus the Overview's % left), coloured green / amber /
// red at 60 and 85 used, one gauge per provider with model-specific limits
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

const EXPORTS = ['usageMiniUsedPct', 'usageMiniStatus', 'usageMiniPickDial', 'usageMiniItems', 'usageMiniVisibility',
  'usageMiniInView', 'usageMiniArc', 'usageMiniApply', 'usageMiniObserve', 'USAGE_MINI_VISIBLE_RATIO'];

function loadMini(globals) {
  const src = fs.readFileSync(path.join(__dirname, 'static-src/js/usage-mini.js'), 'utf8');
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

test('used percentage is 100 minus the Overview percentage left', () => {
  assert.equal(M.usageMiniUsedPct(12), 88);
  assert.equal(M.usageMiniUsedPct(78), 22);
  assert.equal(M.usageMiniUsedPct(100), 0);
  assert.equal(M.usageMiniUsedPct(0), 100);
  assert.equal(M.usageMiniUsedPct(-5), 100, 'clamped');
  assert.equal(M.usageMiniUsedPct(140), 0, 'clamped');
  assert.equal(M.usageMiniUsedPct(undefined), 0, 'no number never reads as fully used');
});

test('colour thresholds: green below 60 used, amber 60 to 85, red above 85', () => {
  assert.equal(M.usageMiniStatus(0), 'ok');
  assert.equal(M.usageMiniStatus(59), 'ok');
  assert.equal(M.usageMiniStatus(60), 'warn');
  assert.equal(M.usageMiniStatus(85), 'warn');
  assert.equal(M.usageMiniStatus(86), 'error');
  assert.equal(M.usageMiniStatus(100), 'error');
});

test('one gauge per provider: the provider total, never a model-specific limit', () => {
  const items = M.usageMiniItems(model(HEADROOM, NOW));
  assert.deepEqual(plain(items.map(i => [i.provider, i.name, i.label, i.used, i.status])), [
    ['anthropic', 'Claude', 'Weekly', 88, 'error'],
    ['github', 'Copilot', 'Premium requests', 22, 'ok'],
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
  assert.deepEqual(plain(items.map(i => [i.provider, i.used])), [['anthropic', 60]]);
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
  const host = {
    hidden: false,
    classList: { toggle: (c, on) => (on ? classes.add(c) : classes.delete(c)), contains: c => classes.has(c) },
    getBoundingClientRect: rect({ left: 1300, top: 56, width: 110, height: 46, bottom: 102 }),
    animate: (frames, timing) => { const a = { frames, timing, cancel() {} }; animations.push(a); return a; },
  };
  const panel = { getBoundingClientRect: rect({ left: 300, top: 400, width: 600, height: 200, bottom: 600 }) };
  const els = { 'usage-mini': host, 'overview-usage-gauge': opts.panel === false ? null : panel, 'oc-topbar': { getBoundingClientRect: rect({ bottom: 48 }) } };
  let observerCb = null;
  let observerOpts = null;
  const observed = [];
  class FakeIO {
    constructor(cb, o) { observerCb = cb; observerOpts = o; }
    observe(t) { observed.push(t); }
    disconnect() {}
  }
  const ctx = loadMini({
    document: { getElementById: id => els[id] || null, querySelector: () => panel },
    window: { innerHeight: 900, addEventListener() {}, matchMedia: () => ({ matches: !!opts.reduce }) },
    IntersectionObserver: FakeIO,
  });
  return { ctx, host, classes, animations, fire: e => observerCb([e]), observed, observerOpts: () => observerOpts };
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
  assert.equal(a.timing.duration, 520);
  assert.equal(a.timing.easing, 'cubic-bezier(.2,.8,.2,1)');
  assert.equal(a.frames[0].opacity, 0);
  assert.match(a.frames[0].transform, /^translate\(-755px, 421px\) scale\(2\.2\)$/, 'starts centred on the big gauges');
  assert.equal(a.frames[1].transform, 'translate(0px, 0px) scale(1)');
  d.fire({ isIntersecting: true, intersectionRatio: 0.5 });
  assert.ok(d.classes.has('usage-mini--away'), 'hidden again on return');
  assert.equal(d.animations.length, 1, 'returning only fades out: no reverse animation');
});

test('reduced motion: shows and hides with no fly-in', () => {
  const d = fakeDom({ reduce: true });
  d.ctx.usageMiniObserve();
  d.fire({ isIntersecting: false, intersectionRatio: 0 });
  assert.ok(!d.classes.has('usage-mini--away'));
  assert.equal(d.animations.length, 0);
});

test('no Overview panel rendered: the block shows', () => {
  const d = fakeDom({ panel: false });
  d.ctx.usageMiniObserve();
  assert.equal(d.observed.length, 0);
  assert.ok(!d.classes.has('usage-mini--away'));
});
