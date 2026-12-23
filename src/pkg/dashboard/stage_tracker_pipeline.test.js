// Actor trail note on Activity Monitor rows (hivecommons/hive#22377 follow-up).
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
  vm.runInContext(pick(/function stageTrackerPipelineText\([^\n]*\) \{[\s\S]*?\n    \}/, 'stageTrackerPipelineText'), ctx);
  return ctx;
}

test('a consolidated PR row names the stages it assembled', () => {
  const out = load().stageTrackerPipelineText({
    children: 6,
    filer: 'scanner',
    filer_role: 'decomposer',
    consolidator: 'bundle',
    pr: 'o/r#201',
    note: 'consolidated 6 child issues filed by decomposer scanner',
  });
  assert.match(out, /consolidated 6 child issues filed by decomposer scanner/);
  assert.match(out, /filed by: decomposer scanner/);
  assert.match(out, /consolidated by: bundle/);
});

test('a child issue row names its root RFC and consolidating PR', () => {
  const out = load().stageTrackerPipelineText({
    root: 'o/r#100',
    pr: 'o/r#201',
    note: 'from RFC o/r#100; consolidated into PR o/r#201',
  });
  assert.match(out, /from RFC o\/r#100; consolidated into PR o\/r#201/);
  assert.match(out, /root: o\/r#100/);
});

test('an ordinary row with no pipeline draws nothing', () => {
  const ctx = load();
  assert.equal(ctx.stageTrackerPipelineText(undefined), '');
  assert.equal(ctx.stageTrackerPipelineText(null), '');
  assert.equal(ctx.stageTrackerPipelineText({}), '');
  assert.equal(ctx.stageTrackerPipelineText({ note: '  ' }), '');
});

test('the row hover names the pipeline and the row draws no pipeline pill', () => {
  assert.match(pick(/function stageTrackerRowFacts\([\s\S]*?\n    \}\n/, 'row facts'), /stageTrackerPipelineText\(item\.pipeline\)/);
  assert.doesNotMatch(html, /ham-badge ham-pipeline/);
});
