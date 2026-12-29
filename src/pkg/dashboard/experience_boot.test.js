// Experience tier pre-paint step (hivecommons/hive#27779): the tier every
// hive this browser visited agrees on is on <html> before any dashboard
// markup is parsed, so css/experience.css gates the tier-tagged controls at
// render time and a control above the tier never shows first and hides
// again when the first status frame arrives — which, on a hive that is
// still starting, can be half a minute away.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const read = f => fs.readFileSync(path.join(__dirname, 'static-src', 'js', f), 'utf8');

function loadBoot(store) {
  const data = Object.assign({}, store || {});
  const classes = { html: new Set(), body: new Set() };
  const attrs = {};
  const ctx = vm.createContext({
    document: {
      documentElement: {
        classList: { add(n) { classes.html.add(n); }, remove(n) { classes.html.delete(n); }, contains(n) { return classes.html.has(n); } },
        setAttribute(k, v) { attrs[k] = v; },
        removeAttribute(k) { delete attrs[k]; },
      },
      body: {
        classList: { add(n) { classes.body.add(n); }, remove(n) { classes.body.delete(n); }, contains(n) { return classes.body.has(n); } },
        setAttribute(k, v) { attrs['body:' + k] = v; },
        removeAttribute(k) { delete attrs['body:' + k]; },
      },
    },
    localStorage: {
      getItem(k) { return Object.prototype.hasOwnProperty.call(data, k) ? data[k] : null; },
      setItem() {}, removeItem() {},
      key(i) { return Object.keys(data)[i] || null; },
      get length() { return Object.keys(data).length; },
    },
  });
  vm.runInContext(read('experience-boot.js'), ctx);
  return { classes, attrs };
}

test('the tier every hive in this browser agrees on is on the page before the first paint', () => {
  const one = loadBoot({ 'hive.experience.tier.h1': 'intermediate' });
  assert.ok(one.classes.html.has('xp-tier-intermediate'), 'the class is on <html> before any markup is parsed');
  assert.ok(one.classes.body.has('xp-tier-intermediate'), 'and on <body>');
  assert.equal(one.attrs['data-xp-tier'], 'intermediate');
  // Several hives, all at the same tier: still agreed.
  const two = loadBoot({ 'hive.experience.tier.h1': 'beginner', 'hive.experience.tier.hive-bold-hawk': 'beginner', 'other.key': 'x' });
  assert.ok(two.classes.html.has('xp-tier-beginner'));
  assert.ok(!two.classes.html.has('xp-tier-intermediate') && !two.classes.html.has('xp-tier-advanced'));
  // An unknown stored value ranks as beginner, as everywhere else.
  const odd = loadBoot({ 'hive.experience.tier.h1': 'full-console' });
  assert.ok(odd.classes.html.has('xp-tier-beginner'), 'an unknown tier is beginner');
});

test('hives at different tiers, or no pick at all, paint ungated', () => {
  const split = loadBoot({ 'hive.experience.tier.h1': 'beginner', 'hive.experience.tier.h2': 'advanced' });
  assert.equal(split.classes.html.size, 0, 'nothing is guessed');
  assert.equal(split.attrs['data-xp-tier'], undefined);
  const none = loadBoot({});
  assert.equal(none.classes.html.size, 0);
  // A denied localStorage is not an error either.
  const denied = vm.createContext({
    document: {
      documentElement: { classList: { add() { throw new Error('no body yet'); } } },
      body: null,
    },
    localStorage: {
      get length() { throw new Error('denied'); },
      key() { return null; }, getItem() { return null; }, setItem() {}, removeItem() {},
    },
  });
  vm.runInContext(read('experience-boot.js'), denied);
});

test('the style sheet gates the tier-tagged controls at render time off that class alone', () => {
  const css = fs.readFileSync(path.join(__dirname, 'static-src', 'css', 'experience.css'), 'utf8');
  for (const rule of [
    'html.xp-tier-beginner [data-ux-tier="intermediate"]',
    'html.xp-tier-beginner [data-ux-tier="advanced"]',
    'html.xp-tier-intermediate [data-ux-tier="advanced"]',
  ]) assert.ok(css.includes(rule), rule + ' gates a control above the tier at render time');
  assert.ok(/\.xp-section-hidden,\s*\.xp-nav-hidden,\s*\.xp-control-hidden\s*\{\s*display: none !important;/.test(css), 'the layer\'s own classes still hide what they hide');
});

test('the boot step runs in the page\'s boot script, before the dashboard markup', () => {
  // The manifest places it beside section-boot.js, ahead of the glue that
  // closes the boot script and opens the body markup; the layer that owns
  // the tier (js/experience.js) sits in the main script, after it.
  const manifest = fs.readFileSync(path.join(__dirname, 'static-src', 'manifest.txt'), 'utf8').split('\n');
  const at = name => manifest.indexOf(name);
  assert.ok(at('js/experience-boot.js') >= 0, 'the boot step is listed');
  assert.ok(at('js/skin-boot.js') < at('js/experience-boot.js') && at('js/experience-boot.js') < at('glue/boot-script-close.html'), 'it runs in the boot script');
  assert.ok(at('glue/boot-script-close.html') < at('js/experience.js'), 'ahead of the layer that re-resolves it');
});
