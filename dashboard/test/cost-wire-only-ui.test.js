'use strict';

// #21095 (ADR-0027 P3): a cost row measured only on the wire is labelled
// "agent-level, no PR attribution" and never rendered as PR-attributed.

const { test } = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const dashboardDir = path.join(__dirname, '..', '..', 'src', 'pkg', 'dashboard');
const indexHtml = fs.readFileSync(path.join(dashboardDir, 'static', 'index.html'), 'utf8');
const costJs = fs.readFileSync(path.join(dashboardDir, 'static-src', 'js', 'cost.js'), 'utf8');

// Slices the label constant and the badge function out of cost.js by matching
// the function's braces, so reformatting or reindenting cost.js does not break
// the extraction. Template-literal `${...}` braces are balanced, so a plain
// depth count is enough for this function.
function badgeHelper() {
  const start = costJs.indexOf('const COST_WIRE_ONLY_LABEL');
  const fnStart = costJs.indexOf('function costPRAttributionBadge(', start);
  const bodyStart = costJs.indexOf('{', fnStart);
  assert.ok(start >= 0 && fnStart > start && bodyStart > fnStart, 'cost.js wire-only badge helper not found');
  let depth = 0;
  let end = -1;
  for (let i = bodyStart; i < costJs.length; i++) {
    if (costJs[i] === '{') depth++;
    else if (costJs[i] === '}' && --depth === 0) { end = i + 1; break; }
  }
  assert.ok(end > bodyStart, 'cost.js wire-only badge helper body not closed');
  const ctx = {};
  vm.createContext(ctx);
  vm.runInContext(`${costJs.slice(start, end)}\nthis.badge = costPRAttributionBadge; this.label = COST_WIRE_ONLY_LABEL;`, ctx);
  return ctx;
}

test('wire-only row carries the agent-level, no PR attribution label', () => {
  const h = badgeHelper();
  assert.equal(h.label, 'agent-level, no PR attribution');
  const html = h.badge({ name: 'bare', measure_source: 'wire', pr_attribution: 'none' });
  assert.match(html, /class="cost-badge wire"/);
  assert.match(html, />agent-level, no PR attribution</);
});

test('transcript and pre-provenance rows get no wire-only label', () => {
  const h = badgeHelper();
  assert.equal(h.badge({ name: 'scanner', measure_source: 'transcript', pr_attribution: 'inferred' }), '');
  assert.equal(h.badge({ name: 'scanner' }), '');
  assert.equal(h.badge(null), '');
});

test('wire-only label and bucket are wired into both static-src and the generated index.html', () => {
  for (const expected of [
    '${esc(a.name || \'unknown\')}${costPRAttributionBadge(a)}',
    '${esc(sn.agent || \'unknown\')}${costPRAttributionBadge(sn)}',
    '${unattr}${unsup}${wireOnly}',
  ]) {
    assert.ok(costJs.includes(expected), `cost.js missing ${expected}`);
    assert.ok(indexHtml.includes(expected), `index.html missing ${expected}`);
  }
});
