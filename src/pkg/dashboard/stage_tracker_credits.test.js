// Role credit badges on Activity Monitor rows (hivecommons/hive#23629).
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const html = fs.readFileSync(path.join(__dirname, 'static/index.html'), 'utf8');
const pick = (re, name) => {
  const found = html.match(re);
  assert.ok(found, name);
  return found[0];
};
const esc = value => String(value).replace(/[&<>"']/g, ch => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[ch]));

function load() {
  const ctx = vm.createContext({ esc });
  vm.runInContext(pick(/const TRACKER_CREDIT_ROLES = \{[\s\S]*?\n    \};/, 'TRACKER_CREDIT_ROLES'), ctx);
  vm.runInContext(pick(/function stageTrackerCreditHtml\([^\n]*\) \{[\s\S]*?\n    \}/, 'stageTrackerCreditHtml'), ctx);
  return ctx;
}

test('credits render as one badge per role, in order, with distinct glyphs', () => {
  const out = load().stageTrackerCreditHtml(['spektacular', 'decomposer:scanner', 'consolidator:bundle']);
  const roles = [...out.matchAll(/data-credit-role="([^"]+)"/g)].map(m => m[1]);
  assert.deepEqual(roles, ['spektacular', 'decomposer', 'consolidator']);
  assert.match(out, /decomposer: scanner<\/span>/);
  assert.match(out, /consolidator: bundle<\/span>/);
  assert.equal((out.match(/class="ham-credit-sep"/g) || []).length, 2);
  const glyphs = [...out.matchAll(/<span class="ham-credit-ico" aria-hidden="true">([^<]*)<\/span>/g)].map(m => m[1]);
  assert.equal(new Set(glyphs).size, 3);
  assert.match(out, /aria-label="Credited: spektacular, decomposer:scanner, consolidator:bundle"/);
});

test('no credits draw nothing', () => {
  const ctx = load();
  assert.equal(ctx.stageTrackerCreditHtml(undefined), '');
  assert.equal(ctx.stageTrackerCreditHtml([]), '');
  assert.equal(ctx.stageTrackerCreditHtml(['', '  ']), '');
});

test('an unknown role still draws and its text is escaped', () => {
  const out = load().stageTrackerCreditHtml(['<b>x']);
  assert.ok(!out.includes('<b>'));
  assert.match(out, /ham-credit-other/);
});

test('issue rows call the credit renderer with the row credits', () => {
  const render = pick(/function stageTrackerRowHtml\([\s\S]*?stageTrackerCreditHtml\(item\.credits\)/, 'row renderer uses credits');
  assert.ok(render.length > 0);
});

test('PR rows call the credit renderer with the row credits (hivecommons/hive#23707)', () => {
  const render = pick(/prRefs = \[stageTrackerPRRef\(item\.number[^\n]*stageTrackerCreditHtml\(item\.credits\)/, 'PR row renderer uses credits');
  assert.ok(render.length > 0);
});
