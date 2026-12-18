// The Activity monitor's per-operator PR watches (hivecommons/hive#25219).
//
// Watch / Unwatch is a row action gated to read-write and above, it posts the
// caller's own /api/pr-follow, and a watched PR wears an eye badge only for
// the operator who watches it. The viewer's list is loaded once from
// GET /api/pr-follow and refreshed on the SSE `stage-tracker` seq, never from
// the shared stage-tracker body.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const source = fs.readFileSync(path.join(__dirname, 'static-src', 'js', 'tracker-actions.js'), 'utf8');
function fn(name) {
  const match = source.match(new RegExp('(?:async )?function ' + name + '\\([^]*?\\n    \\}'));
  assert.ok(match, 'tracker-actions.js defines ' + name);
  return match[0];
}

const globals = `
let _stageTrackerWatches = null;
let _stageTrackerWatchesLoading = false;
let _stageTrackerWatchesTried = false;
let _stageTrackerWatchesSeq = -1;
let _stageTracker = null;
`;

function harness() {
  const roleRank = { read: 1, 'read-write': 2, merger: 3, owner: 4 };
  // The lifted page helpers, each a stub the test controls.
  const env = {
    window: { _hiveRole: 'read-write', _hiveUser: 'alice' },
    fetches: [],
    watches: [],
    authPending: false,
    fetchImpl: null,
  };
  const fetchStub = async (url) => {
    env.fetches.push(url);
    if (env.fetchImpl) return env.fetchImpl(url);
    return { ok: true, json: async () => ({ user: 'alice', watches: env.watches.slice() }) };
  };
  const body = globals + [
    'stageTrackerWatchKey', 'stageTrackerWatched', 'stageTrackerSetWatched', 'stageTrackerWatchAction',
    'stageTrackerWatchBadgeHtml', 'stageTrackerWatchFrameSeq', 'stageTrackerRefreshWatches',
    'stageTrackerLoadWatches', 'stageTrackerActionRequest',
  ].map(fn).join('\n') + `
return {
  watchKey: stageTrackerWatchKey,
  watched: stageTrackerWatched,
  setWatched: stageTrackerSetWatched,
  watchAction: stageTrackerWatchAction,
  badgeHtml: stageTrackerWatchBadgeHtml,
  frameSeq: stageTrackerWatchFrameSeq,
  refreshWatches: stageTrackerRefreshWatches,
  loadWatches: stageTrackerLoadWatches,
  actionRequest: stageTrackerActionRequest,
  state: () => _stageTrackerWatches,
};`;
  const api = new Function(
    'window', 'fetch', 'repoParts', 'stageTrackerAuthPending', 'renderStageTracker',
    'stageIconHtml', 'esc', 'stageTrackerRefOf',
    body,
  )(
    env.window,
    fetchStub,
    repo => ({ owner: repo.split('/')[0], repo: repo.split('/')[1] }),
    () => env.authPending,
    () => { env.renders = (env.renders || 0) + 1; },
    (id, cls) => `<svg class="${cls}" data-icon="${id}"></svg>`,
    text => String(text).replaceAll('&', '&amp;').replaceAll('<', '&lt;').replaceAll('"', '&quot;').replaceAll("'", '&#39;'),
    item => String((item && item.repo) || '') + '#' + ((item && item.number) || 0),
  );
  return { api, env };
}

const pr = { repo: 'hivecommons/hive', kind: 'pr', number: 7, url: 'https://github.com/hivecommons/hive/pull/7' };
const issue = { repo: 'hivecommons/hive', kind: 'issue', number: 7, url: 'https://github.com/hivecommons/hive/issues/7' };
const ctx = extra => Object.assign({ user: true }, extra || {});
const settle = () => new Promise(resolve => setImmediate(resolve));

test('a read-only viewer never sees Watch, at either state', () => {
  const { api, env } = harness();
  env.window._hiveRole = 'read';
  assert.equal(api.watchAction(pr, ctx()), null);
  api.setWatched(pr, true);
  assert.equal(api.watchAction(pr, ctx()), null);
});

test('read-write and above see Watch, which flips to Unwatch once the viewer watches the PR', () => {
  for (const role of ['read-write', 'merger', 'owner']) {
    const { api, env } = harness();
    env.window._hiveRole = role;
    const entry = api.watchAction(pr, ctx());
    assert.equal(entry && entry.id, 'watch', role + ' sees Watch');
    assert.equal(entry.label, 'Watch');
    api.setWatched(pr, true);
    const off = api.watchAction(pr, ctx());
    assert.equal(off && off.id, 'unwatch', role + ' sees Unwatch on a watched PR');
    assert.equal(off.label, 'Unwatch');
    assert.equal(off.enabled, true);
  }
});

test('Watch is offered optimistically while auth is still loading and only on PRs', () => {
  const { api } = harness();
  assert.equal(api.watchAction(pr, ctx({ authPending: true })).id, 'watch');
  assert.equal(api.watchAction(issue, ctx()), null, 'issues carry no watch');
  assert.equal(api.watchAction(pr, { user: false }), null, 'no identity, no action');
});

test('watching posts this operator\'s own follow, unwatching clears it', () => {
  const { api } = harness();
  assert.deepEqual(api.actionRequest(pr, 'watch'), {
    url: '/api/pr-follow', body: { repo: 'hivecommons/hive', number: 7, watching: true },
  });
  assert.deepEqual(api.actionRequest(pr, 'unwatch'), {
    url: '/api/pr-follow', body: { repo: 'hivecommons/hive', number: 7, watching: false },
  });
  assert.equal(api.actionRequest(issue, 'watch'), null);
});

test('the eye badge shows only on a watched PR of this viewer', () => {
  const { api } = harness();
  assert.equal(api.badgeHtml(pr), '', 'nothing before any watch');
  api.setWatched(pr, true);
  const html = api.badgeHtml(pr);
  assert.match(html, /class="ham-badge ham-watch-eye"/);
  assert.match(html, /you watch|You watch/i);
  assert.match(html, /data-icon="eye"/);
  assert.match(html, /watching/);
  assert.equal(api.badgeHtml(issue), '', 'an issue with the same number shows no watch badge');
  assert.equal(api.badgeHtml({ repo: 'hivecommons/hive', kind: 'pr', number: 8 }), '', 'another PR is not watched');
});

test('the viewer\'s follows load once from GET /api/pr-follow', async () => {
  const { api, env } = harness();
  env.watches = ['hivecommons/hive#7'];
  await api.loadWatches(false);
  assert.deepEqual(env.fetches, ['/api/pr-follow'], 'one read, not the shared stage-tracker body');
  assert.equal(api.watched(pr), true);
  assert.match(api.badgeHtml(pr), /ham-watch-eye/);
  await api.loadWatches(false);
  assert.equal(env.fetches.length, 1, 'a second render does not refetch');
});

test('the follows refresh once per new SSE stage-tracker seq, not for a repeated one', async () => {
  const { api, env } = harness();
  await api.loadWatches(false);
  assert.equal(env.fetches.length, 1);

  api.refreshWatches({ data: '{"seq":5}' });
  await settle();
  assert.equal(env.fetches.length, 2, 'a new seq refetches');

  api.refreshWatches({ data: '{"seq":5}' });
  await settle();
  assert.equal(env.fetches.length, 2, 'the same seq is a no-op');

  env.watches = ['hivecommons/hive#7'];
  api.refreshWatches({ data: '{"seq":6}' });
  await settle();
  assert.equal(env.fetches.length, 3);
  assert.equal(api.watched(pr), true, 'the refreshed list reaches the row');
});

test('an unreadable follow answer keeps the previous state instead of inventing a list', async () => {
  const { api, env } = harness();
  env.watches = ['hivecommons/hive#7'];
  await api.loadWatches(false);
  assert.equal(api.watched(pr), true);
  env.fetchImpl = async () => ({ ok: false, status: 503, json: async () => ({ error: 'store unavailable' }) });
  api.refreshWatches({ data: '{"seq":9}' });
  await settle();
  assert.equal(api.watched(pr), true, 'the last known watch survives a failed refresh');
});
