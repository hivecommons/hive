// Settings → Notifications → Operator PR notices (#25307): the panel used to
// read window._hiveRole once, at render time, and never again. A tab opened
// before /api/role settled therefore rendered the read-only form for an owner
// ("Read-write role required") until Settings was reopened.
//
// These tests pin the fix: the gated blocks hold a neutral state until the
// role is known, one role listener is registered (never one per init), and
// when hiveRoleSettled fires the owner/write controls appear without a reopen.
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const SRC = fs.readFileSync(path.join(__dirname, 'static-src', 'js', 'config-pr-notifications.js'), 'utf8');
const BLOCKS = ['prn-owner-block', 'prn-mine-block', 'prn-watched-block', 'prn-recent-block'];
const esc = s => String(s === undefined || s === null ? '' : s)
  .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
const rank = { read: 1, 'read-write': 2, merger: 3, owner: 4 };

// makeDom holds just the four block hosts the panel writes into.
function makeDom() {
  const els = {};
  BLOCKS.forEach(id => { els[id] = { id, innerHTML: '' }; });
  return {
    els,
    document: {
      getElementById: id => els[id] || null,
      querySelector: () => null,
      querySelectorAll: () => []
    }
  };
}

// jsonFetch answers the four endpoints the panel loads, in the shape each
// loader expects, so a settled role can be asserted against real controls.
function jsonFetch(url) {
  let payload = {};
  if (url.indexOf('/api/notifications/pr-events') === 0) {
    payload = { prEvents: {
      enabled: true, settleWindowSeconds: 300, burstThreshold: 5, burstPeriodSeconds: 120,
      allowedChannels: ['ntfy'], knownChannels: ['ntfy', 'slack', 'discord']
    } };
  } else if (url.indexOf('/api/notifications/pr-prefs') === 0) {
    payload = { prefs: {
      events: { merged: { enabled: true, channels: [{ kind: 'ntfy' }], repos: [], stages: [], authors: [], authorKinds: [] } },
      options: { allowedChannels: ['ntfy', 'slack'], channels: ['ntfy', 'slack'], stages: [], authorKinds: [], repos: [] }
    } };
  } else if (url.indexOf('/api/pr-follow') === 0) {
    payload = { watches: [] };
  } else if (url.indexOf('/api/audit') === 0) {
    payload = { entries: [] };
  }
  return Promise.resolve({ ok: true, status: 200, json: () => Promise.resolve(payload) });
}

function load(win, document, fetchImpl) {
  const names = [
    'prnInitPanel', 'prnRoleKnown', 'prnRoleAtLeast', 'renderPRNotificationsPanel',
    'prnOwnerShellHtml', 'prnMineShellHtml', 'prnWatchedShellHtml', 'prnRecentShellHtml',
    'prnOwnerBlockHtml', 'prnMineBlockHtml', 'prnWatchedBlockHtml', 'prnRecentBlockHtml'
  ];
  return new Function('window', 'document', 'dashboardRoleAtLeast', 'esc', 'settingHelpMark',
    'formatDashboardDateTime', 'fetch', 'showToast', '_inceptionAuthHeaders',
    SRC + '\nreturn {' + names.join(',') + '};')(
    win,
    document,
    (role, tier) => (rank[role] || 0) >= (rank[tier] || 0),
    esc,
    (page, anchor, label) => '?' + label,
    v => String(v),
    fetchImpl,
    () => {},
    () => ({})
  );
}

const flush = () => new Promise(resolve => setTimeout(resolve, 0));

test('opening Notifications before the role settles shows a neutral state and fetches nothing', () => {
  const win = {};
  const { document, els } = makeDom();
  let calls = 0;
  const api = load(win, document, () => { calls++; return Promise.resolve({ ok: true, status: 200, json: () => Promise.resolve({}) }); });

  api.prnInitPanel();

  assert.strictEqual(win._hiveRole, undefined, 'the role has not settled');
  BLOCKS.forEach(id => {
    assert.match(els[id].innerHTML, /Checking your role/, id + ' holds the neutral state');
    assert.doesNotMatch(els[id].innerHTML, /Read-write role required/, id + ' does not guess read-only');
  });
  assert.doesNotMatch(els['prn-owner-block'].innerHTML, /Only the hive owner/, 'an owner is not told they are not one');
  assert.strictEqual(calls, 0, 'no endpoint is read before the role is known');

  api.prnInitPanel();
  assert.strictEqual(win._hiveRoleListeners.length, 1, 'the role listener is registered once, not per init');
});

test('an owner who opened early gets the owner and write controls when the role settles', async () => {
  const win = {};
  const { document, els } = makeDom();
  const api = load(win, document, jsonFetch);

  api.prnInitPanel();
  assert.match(els['prn-mine-block'].innerHTML, /Checking your role/);

  // gh-auth.js sets the role, then marks it settled and notifies the listeners.
  win._hiveRole = 'owner';
  win._hiveRoleSettled = true;
  win._hiveRoleListeners.forEach(fn => fn());
  await flush();

  assert.match(els['prn-owner-block'].innerHTML, /id="prn-owner-enabled"/);
  assert.match(els['prn-owner-block'].innerHTML, /data-action="prnSaveOwner"/);
  assert.match(els['prn-mine-block'].innerHTML, /data-action="prnSavePrefs"/);
  assert.match(els['prn-recent-block'].innerHTML, /No PR notices in the last/);
  BLOCKS.forEach(id => {
    assert.doesNotMatch(els[id].innerHTML, /Read-write role required/, id + ' never shows the read-only refusal to an owner');
  });
});

test('a read-only viewer keeps the read-only form once the role settles', async () => {
  const win = {};
  const { document, els } = makeDom();
  const api = load(win, document, jsonFetch);

  api.prnInitPanel();
  win._hiveRole = 'read';
  win._hiveRoleSettled = true;
  win._hiveRoleListeners.forEach(fn => fn());
  await flush();

  assert.match(els['prn-owner-block'].innerHTML, /Only the hive owner/);
  assert.match(els['prn-mine-block'].innerHTML, /Read-write role required/);
  assert.doesNotMatch(els['prn-mine-block'].innerHTML, /prnSavePrefs/);
});
