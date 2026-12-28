// #26127: the hub's digest-verifiable channel verdict renders on the spoke's
// version chip and release-status panel. A verified channel follower shows
// "✓ verified", a drifted one shows "✗ drifted" with the hub's reason in the
// hover, and every unknown state (old hub, unreported digest, unresolved
// channel, digest pin) renders NOTHING — unknown must never read as drift.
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

function load(versionBody) {
  const els = {};
  for (const id of ['oc-version-chip', 'oc-version-menu', 'oc-git-version', 'git-version', 'oc-navbar-upgrade', 'release-status']) {
    els[id] = element(id);
  }
  const body = { appendChild(el) { el.parentElement = body; } };
  const sandbox = {
    document: { body, getElementById: id => els[id] || null, querySelector: () => null },
    localStorage: { getItem: () => null, setItem() {}, removeItem() {}, },
    fetch: async () => ({ ok: true, json: async () => versionBody }),
    escapeHtml: s => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    showToast() {},
    formatDashboardDateTime: d => String(d),
    relativeAge: () => '',
    VERSION_UPGRADE_STORAGE_KEY: 'hive.version.upgradeProgress',
    VERSION_UPGRADE_HUB_SEEN_KEY: 'hive.version.hubAttempt',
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

function versionBody(digestVerdict, digestReason) {
  return {
    hash: '10c28276a0000000000000000000000000000000',
    short: '10c2827',
    branch: 'v6',
    channel: 'stable',
    tracking: 'floating',
    releaseStatus: {
      channel: {
        channel: 'stable',
        resolved: true,
        digestVerdict,
        digestReason,
      },
    },
  };
}

test('a verified channel follower shows the verified marker on chip and panel', async () => {
  const { ctx, els } = load(versionBody('verified', ''));
  await ctx.fetchGitVersion();
  const chip = els['oc-version-chip'].innerHTML;
  assert.match(chip, /oc-version-digest is-verified/);
  assert.match(chip, /✓ verified/);
  const panel = els['release-status'].innerHTML;
  assert.match(panel, /Running image <strong>verified<\/strong>/);
  assert.match(panel, /release-status-row--success/);
});

test('a drifted follower shows drifted with the hub reason in the hover', async () => {
  const reason = 'running digest a1b2c3d does not match the stable channel digest feedbee — the pod is not running the channel\'s current image';
  const { ctx, els } = load(versionBody('drifted', reason));
  await ctx.fetchGitVersion();
  const chip = els['oc-version-chip'].innerHTML;
  assert.match(chip, /oc-version-digest is-drifted/);
  assert.match(chip, /✗ drifted/);
  assert.match(els['oc-version-chip'].innerHTML, /title="/);
  const panel = els['release-status'].innerHTML;
  assert.match(panel, /Running image <strong>drifted<\/strong>/);
  assert.match(panel, /release-status-row--danger/);
  // The hub's reason is the hover, so "drifted" answers from-what-to-what.
  assert.match(panel, new RegExp(reason.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')));
});

test('an unknown verdict (old hub, unreported digest, pin) renders no marker at all', async () => {
  for (const absent of [undefined, '', null]) {
    const { ctx, els } = load(versionBody(absent, ''));
    await ctx.fetchGitVersion();
    const chip = els['oc-version-chip'].innerHTML;
    assert.doesNotMatch(chip, /oc-version-digest/);
    assert.doesNotMatch(chip, /verified/);
    assert.doesNotMatch(chip, /drifted/);
    const panel = els['release-status'].innerHTML;
    assert.doesNotMatch(panel, /verified/);
    assert.doesNotMatch(panel, /drifted/);
  }
});
