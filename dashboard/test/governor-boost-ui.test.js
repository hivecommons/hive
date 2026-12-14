'use strict';

const { test } = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const indexHtml = fs.readFileSync(path.join(__dirname, '..', '..', 'src', 'pkg', 'dashboard', 'static', 'index.html'), 'utf8');

test('Governor card has a Boost for picker, banner and Stop button (#21676)', () => {
  for (const expected of [
    "GOV_BOOST_DURATIONS = ['1h', '2h', '4h', '8h', '24h', '48h', '72h']",
    "fetch('/api/governor/boost')",
    "govBoostRequest('POST', { duration: govBoostDuration })",
    "govBoostRequest('DELETE')",
    'Boost for <select',
    'data-action="stopGovernorBoost"',
    'issues taken so far',
    '${renderGovernorBoost()}',
  ]) {
    assert.ok(indexHtml.includes(expected), `index.html missing ${expected}`);
  }
});

test('Boost banner state is refreshed after the first load (#21676)', () => {
  for (const expected of [
    'GOV_BOOST_REFRESH_MS',
    'function governorBoostNeedsRefresh()',
    'if (governorBoostNeedsRefresh())',
  ]) {
    assert.ok(indexHtml.includes(expected), `index.html missing ${expected}`);
  }
  assert.ok(!indexHtml.includes('if (govBoost === null) { govBoost = { unavailable: true }; loadGovernorBoost(); }'), 'one-shot govBoost === null guard must be gone');
});
