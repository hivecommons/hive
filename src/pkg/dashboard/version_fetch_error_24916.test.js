// #24916: fetchGitVersion read the /api/version body without checking the
// status, so a 401 {"error":"unauthorized"} from an expired dashboard session
// rendered as version data: chip "unknown unknown", Status "Version current"
// and a disabled "Checking…" upgrade button that never resolved. A failed read
// must say it failed, keep the last good data marked stale, and offer no
// upgrade action.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const source = fs.readFileSync(path.join(__dirname, 'static-src/js/version.js'), 'utf8');

function element(id) {
  const attrs = {};
  return {
    id,
    innerHTML: '',
    hidden: true,
    title: '',
    style: {},
    parentElement: null,
    classList: { toggle() {} },
    setAttribute(k, v) { attrs[k] = String(v); },
    getAttribute(k) { return Object.prototype.hasOwnProperty.call(attrs, k) ? attrs[k] : null; },
    querySelector() { return null; },
  };
}

function load(fetchImpl) {
  const els = {};
  for (const id of ['oc-version-chip', 'oc-version-menu', 'oc-git-version', 'git-version', 'oc-navbar-upgrade', 'release-status']) {
    els[id] = element(id);
  }
  const body = { appendChild(el) { el.parentElement = body; } };
  const sandbox = {
    document: { body, getElementById: id => els[id] || null, querySelector: () => null },
    localStorage: { getItem: () => null, setItem() {}, removeItem() {} },
    fetch: fetchImpl,
    escapeHtml: s => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    showToast() {},
    formatDashboardDateTime: d => String(d),
    VERSION_UPGRADE_STORAGE_KEY: 'hive.version.upgradeProgress',
    VERSION_UPGRADE_HUB_SEEN_KEY: 'hive.version.upgradeHubAttempt',
    VERSION_UPGRADE_DONE_MS: 30000,
    VERSION_UPGRADE_LONG_MS: 15 * 60 * 1000,
    VERSION_UPGRADE_POLL_MS: 5000,
    VERSION_ROLL_POLL_MS: 2000,
  };
  sandbox.window = sandbox;
  vm.createContext(sandbox);
  vm.runInContext(source, sandbox);
  return { ctx: sandbox, els };
}

function errorResponse(status, body) {
  return async () => ({ ok: false, status, json: async () => body });
}

test('a 401 from /api/version is shown as "not signed in", never "Version current" or a Checking… button', async () => {
  const { ctx, els } = load(errorResponse(401, { error: 'unauthorized' }));
  await ctx.fetchGitVersion();
  const menu = els['oc-version-menu'].innerHTML;
  const chip = els['oc-version-chip'].innerHTML;
  assert.match(menu, /Not signed in: reload to sign in again/);
  assert.doesNotMatch(menu, /Version current/);
  assert.doesNotMatch(menu, /Checking…/);
  assert.doesNotMatch(menu, /Up to date/);
  assert.doesNotMatch(chip, /unknown/);
  assert.match(chip, /version unavailable/);
  assert.match(els['oc-version-chip'].title, /Not signed in/);
});

test('a 403 reads as not signed in; a 5xx names the HTTP status', async () => {
  let { ctx, els } = load(errorResponse(403, { error: 'forbidden' }));
  await ctx.fetchGitVersion();
  assert.match(els['oc-version-menu'].innerHTML, /Not signed in/);

  ({ ctx, els } = load(errorResponse(503, { error: 'unavailable' })));
  await ctx.fetchGitVersion();
  const menu = els['oc-version-menu'].innerHTML;
  assert.match(menu, /Version check failed \(HTTP 503\)/);
  assert.doesNotMatch(menu, /Version current/);
  assert.doesNotMatch(menu, /Checking…/);
});

test('a rejected fetch says the check failed instead of staying silent', async () => {
  const { ctx, els } = load(async () => { throw new TypeError('Load failed'); });
  await ctx.fetchGitVersion();
  assert.match(els['oc-version-menu'].innerHTML, /Version check failed/);
});

test('a failed read keeps the last good version on screen, marked stale', async () => {
  const { ctx, els } = load(errorResponse(401, { error: 'unauthorized' }));
  ctx._lastVersionData = { hash: '10c28276a0000000000000000000000000000000', short: '10c2827', channel: 'candidate' };
  ctx._lastVersionContext = { deliveryLabel: 'candidate', hasUpgrade: true, offeredUpgradeHash: '45f66d5', offeredUpgradeShort: '45f66d5' };
  await ctx.fetchGitVersion();
  const menu = els['oc-version-menu'].innerHTML;
  const chip = els['oc-version-chip'].innerHTML;
  assert.match(chip, /10c2827/);
  assert.match(chip, /oc-version-fetch-error/);
  assert.doesNotMatch(chip, /oc-version-update-dot/);
  assert.match(menu, /10c2827/);
  assert.match(menu, /Not signed in: reload to sign in again \(showing last known version\)/);
  assert.doesNotMatch(menu, /spoke-upgrade-btn/);
  assert.equal(ctx._lastVersionData.short, '10c2827');
});

test('a failed read with no earlier data shows a dash for Channel and Tracking, not "unknown"', async () => {
  const { ctx, els } = load(errorResponse(401, { error: 'unauthorized' }));
  await ctx.fetchGitVersion();
  const menu = els['oc-version-menu'].innerHTML;
  assert.match(menu, /release channel is unavailable/);
  assert.match(menu, /hub has not sent a policy yet/);
  assert.doesNotMatch(menu, /tracking unknown/);
});

test('the chip keeps the error glyph while an upgrade is in progress', async () => {
  const { ctx, els } = load(errorResponse(401, { error: 'unauthorized' }));
  ctx._lastVersionData = { hash: '10c28276a0000000000000000000000000000000', short: '10c2827' };
  ctx._lastVersionContext = { upgradeProgress: { startedAt: Date.now(), targetShort: '45f66d5' } };
  await ctx.fetchGitVersion();
  assert.match(els['oc-version-chip'].innerHTML, /oc-version-fetch-error/);
});
