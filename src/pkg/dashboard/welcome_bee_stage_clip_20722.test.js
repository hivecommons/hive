// #20722: the Getting Started bee-to-hive strip must never clip the bee or the
// hive. The strip sits in the .config-modal flex column above the scrolling
// checklist; it must not shrink, must let its frames paint past its box, must
// stack above the checklist body, and the bee's full bob path must fit.
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const src = (...p) => fs.readFileSync(path.join(__dirname, 'static-src', ...p), 'utf8');
const welcomeCSS = src('css', 'welcome.css').replace(/\/\*[\s\S]*?\*\//g, '');
const dialogCSS = src('css', 'config-dialog.css').replace(/\/\*[\s\S]*?\*\//g, '');
const dialogJS = src('js', 'config-dialog.js');
const dialogsHTML = src('html', 'dialogs.html');

// Declarations of the first rule whose whole selector is exactly `sel` (so
// `.wb-stage` does not match `.welcome-modal > .wb-stage`).
function rule(css, sel) {
  const esc = sel.replace(/[.*+?^${}()|[\]\\>]/g, '\\$&').replace(/\s+/g, '\\s*');
  const m = css.match(new RegExp('(?:^|[;{}])\\s*' + esc + '\\s*\\{([^}]*)\\}'));
  assert.ok(m, 'missing CSS rule ' + sel);
  const decls = {};
  for (const part of m[1].split(';')) {
    const i = part.indexOf(':');
    if (i > 0) decls[part.slice(0, i).trim()] = part.slice(i + 1).trim();
  }
  return decls;
}

const px = v => {
  const m = /^(-?\d+(?:\.\d+)?)px$/.exec(String(v || '').trim());
  assert.ok(m, 'expected a px length, got ' + v);
  return Number(m[1]);
};

test('welcome strip sits between the header and the scrolling checklist', () => {
  assert.match(dialogsHTML, /class="config-modal welcome-modal">[\s\S]*?<div class="wb-stage" id="welcome-bee-stage"[^>]*><\/div>\s*<div class="config-body welcome-body modal-scroll"/);
});

test('welcome strip does not shrink or clip, and stacks above the checklist', () => {
  const stage = rule(welcomeCSS, '.wb-stage');
  const welcomeStage = rule(welcomeCSS, '.welcome-modal > .wb-stage');
  assert.strictEqual(stage.position, 'relative', 'z-index needs a positioned strip');
  assert.ok(welcomeStage.flex === 'none' || welcomeStage['flex-shrink'] === '0', 'strip must not flex-shrink in the modal column');
  assert.strictEqual(welcomeStage.overflow, 'visible');
  const z = Number(welcomeStage['z-index']);
  assert.ok(Number.isInteger(z) && z > 0, 'strip needs a positive z-index, got ' + welcomeStage['z-index']);
  for (const sel of ['.welcome-body', '.config-body', '.modal-scroll']) {
    const bodyZ = rule(sel === '.welcome-body' ? welcomeCSS : dialogCSS, sel)['z-index'];
    assert.ok(bodyZ === undefined || Number(bodyZ) < z, sel + ' must stack below the strip');
  }
});

test('the dialog panel still contains the animation', () => {
  const modal = rule(dialogCSS, '.config-modal');
  assert.strictEqual(modal.overflow, 'hidden', 'bee must not escape the dialog over the page');
  assert.strictEqual(rule(welcomeCSS, '.welcome-body')['overflow-y'], 'auto', 'checklist must keep scrolling');
});

test('every bee and hive frame fits inside the strip', () => {
  const stage = rule(welcomeCSS, '.wb-stage');
  const stageH = px(stage['--wb-stage-h']);
  const beeBox = px(stage['--wb-bee-box']);
  const bob = px(stage['--wb-bob']);
  assert.strictEqual(stage.height, 'var(--wb-stage-h)');
  assert.strictEqual(px(rule(welcomeCSS, '.wb-bee')['font-size']) <= beeBox, true, 'bee glyph larger than its box');

  const flyer = rule(welcomeCSS, '.wb-flyer');
  assert.strictEqual(flyer.top.replace(/\s+/g, ''), 'calc(50%-var(--wb-bee-box)/2)', 'flyer must be centered on the strip');
  assert.strictEqual(flyer['line-height'], '0');
  assert.match(welcomeCSS, /@keyframes wb-bob\{\s*0%,100%\{\s*transform:translateY\(calc\(-1 \* var\(--wb-bob\)\)\);\s*\}\s*50%\{\s*transform:translateY\(var\(--wb-bob\)\);\s*\}\s*\}/);

  const top = stageH / 2 - beeBox / 2;
  assert.ok(top - bob >= 0, 'bee leaves the top of the strip at the high bob');
  assert.ok(top + beeBox + bob <= stageH, 'bee leaves the bottom of the strip at the low bob');

  const hiveH = Number((/<svg class="wb-hive"[^>]*height="(\d+)"/.exec(dialogJS) || [])[1]);
  assert.ok(hiveH > 0, 'hive svg height not found');
  assert.ok(hiveH <= stageH, 'hive taller than the strip');
  assert.match(welcomeCSS, /@keyframes wb-sway\{[^}]*translateY\(-50%\)/, 'hive must stay vertically centered');
});

test('reduced motion still stops the animation', () => {
  assert.match(welcomeCSS, /@media \(prefers-reduced-motion: reduce\)\{\s*\.wb-flyer,\.wb-facing,\.wb-bob,\.wb-bee,\.wb-trail,\.wb-trail i,\.wb-hive\{ animation:none !important; \}/);
});
