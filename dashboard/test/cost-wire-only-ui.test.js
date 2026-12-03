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

function badgeHelper() {
  const start = costJs.indexOf('const COST_WIRE_ONLY_LABEL');
  const fnStart = costJs.indexOf('function costPRAttributionBadge(row)', start);
  const end = costJs.indexOf('\n    }\n', fnStart);
  assert.ok(start >= 0 && fnStart > start && end > fnStart, 'cost.js wire-only badge helper not found');
  const ctx = {};
  vm.createContext(ctx);
  vm.runInContext(`${costJs.slice(start, end + 6)}\nthis.badge = costPRAttributionBadge; this.label = COST_WIRE_ONLY_LABEL;`, ctx);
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
