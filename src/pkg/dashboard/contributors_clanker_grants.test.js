// The contributor card's ClankeR grant controls: rendered from the shipped
// contributors.js, with a tiny DOM and a recording fetch. No browser or Go
// process is started.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const src = fs.readFileSync(path.join(__dirname, 'static-src/js/contributors.js'), 'utf8');
function fn(name) {
  const found = src.match(new RegExp('(?:async )?function ' + name + '\\([^\\n]*\\) \\{[\\s\\S]*?\\n    \\}'));
  assert.ok(found, 'contributors.js has ' + name);
  return found[0];
}

function load(role, response) {
  const calls = [];
  const boxes = {};
  const alerts = [];
  const ctx = vm.createContext({
    window: { _hiveRole: role },
    console,
    Map,
    Set,
    Array,
    String,
    Boolean,
    JSON,
    async fetch(url, opts) {
      calls.push({ url, opts });
      return response || { ok: true, status: 200, json: async () => ({}) };
    },
    _inceptionAuthHeaders() { return { 'Content-Type': 'application/json' }; },
    async hiveAlert(msg) { alerts.push(msg); },
    document: { getElementById(id) { return boxes[id] || null; } },
    renderContributors() {},
    restoreContributorClankerFocus() {},
    _cachedContributors: [],
    esc(s) {
      return String(s === undefined || s === null ? '' : s)
        .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
        .replace(/"/g, '&quot;').replace(/'/g, '&#39;');
    },
    dashboardRoleAtLeast(have, need) {
      const rank = { read: 0, 'read-write': 1, merger: 2, owner: 3 };
      return (rank[have] || 0) >= (rank[need] || 0);
    },
  });
  vm.runInContext(`
    var _clankerAgent = null;
    var _clankerGrantsByLogin = new Map();
    var _clankerGrantLimits = new Map();
    var _clankerRunners = new Map();
    const CONTRIB_CLANKER_TIER_RANK = { newcomer: 0, advisor: 0, contributor: 1, trusted: 2, merger: 3 };
    const _clankerRolesOpen = new Set();
    ${fn('contributorCanGrantClankerRole')}
    ${fn('contributorClankerGranted')}
    ${fn('contributorClankerNumberMap')}
    ${fn('contributorClankerLimit')}
    ${fn('contributorClankerRunning')}
    ${fn('contributorClankerInputID')}
    ${fn('contributorClankerRolesBodyID')}
    ${fn('contributorClankerSection')}
    ${fn('contributorClankerWrite')}
    ${fn('resetContributorClankerCheckbox')}
    ${fn('setContributorClankerGrant')}
    ${fn('removeContributorClankerGrant')}
    ${fn('setContributorClankerMaxRunners')}
    globalThis.harness = {
      setState(agent, grants, limits, runners) {
        _clankerAgent = agent;
        _clankerGrantsByLogin = new Map();
        Object.keys(grants || {}).forEach(k => _clankerGrantsByLogin.set(k, new Set(grants[k])));
        _clankerGrantLimits = contributorClankerNumberMap(limits, true);
        _clankerRunners = contributorClankerNumberMap(runners, false);
      },
      grantsSnapshot() {
        const out = {};
        _clankerGrantsByLogin.forEach((roles, login) => { out[login] = Array.from(roles).sort(); });
        return out;
      },
      section: contributorClankerSection,
      grant: setContributorClankerGrant,
      remove: removeContributorClankerGrant,
      setMax: setContributorClankerMaxRunners,
    };
  `, ctx);
  return { h: ctx.harness, calls, boxes, alerts };
}

const AGENT = {
  roles_available: ['scanner', 'reviewer', 'architect'],
  roles_permitted: ['scanner', 'reviewer'],
  role_floors: { scanner: 'contributor', reviewer: 'trusted', architect: 'trusted' },
  grants: { alice: ['reviewer'] },
};

test('owner card shows the current grant with one-action removal', () => {
  const { h } = load('owner');
  h.setState(AGENT, { alice: ['reviewer'] });
  const html = h.section({ trust_tier: 'trusted' }, 'alice');
  assert.match(html, /data-contrib-clanker-login="alice"/);
  assert.match(html, /checked[^>]*data-change-action="setContributorClankerGrant"/);
  assert.match(html, /data-action="removeContributorClankerGrant"/);
  assert.match(html, /aria-label="Remove grant for alice to run reviewer"/);
  assert.match(html, /may run this role/);
});

test('a role the hive does not permit yet can be ticked and says what the tick does', () => {
  const { h } = load('owner');
  h.setState(AGENT, {});
  const html = h.section({ trust_tier: 'trusted' }, 'alice');
  assert.doesNotMatch(html, /\sdisabled/, 'no role on the card is a dead checkbox');
  const architectRow = html.slice(html.indexOf('contrib-clanker-alice-architect'));
  assert.match(architectRow, /data-change-action="setContributorClankerGrant" data-arg0="alice" data-arg1="architect"/);
  assert.ok(architectRow.includes('not permitted yet on this hive: ticking permits the role and grants it here'), architectRow);
  // A below-floor identity sees both reasons, not only the first.
  const low = h.section({ trust_tier: 'newcomer' }, 'alice');
  const lowRow = low.slice(low.indexOf('contrib-clanker-alice-architect'));
  assert.match(lowRow, /not permitted yet on this hive[^<]*needs trust tier trusted/);
});

test('ticking an unpermitted role permits and grants it in one save', async () => {
  const { h, calls } = load('owner');
  h.setState({ ...AGENT }, { bob: ['scanner'] });
  h.grant('alice', 'architect', true);
  await new Promise(r => setImmediate(r));
  assert.equal(calls.length, 1, 'one save, never a grant without its role');
  assert.equal(calls[0].url, '/api/contribute/clanker-grant');
  assert.equal(calls[0].opts.method, 'POST');
  assert.deepEqual(JSON.parse(calls[0].opts.body), { login: 'alice', role: 'architect', action: 'authorize' });
  assert.deepEqual(JSON.parse(JSON.stringify(h.grantsSnapshot())), { bob: ['scanner'], alice: ['architect'] });
  const html = h.section({ trust_tier: 'trusted' }, 'alice');
  assert.doesNotMatch(html, /not permitted yet/, 'the card knows the role is permitted now');
  // The role is permitted from here on, so the next identity is a plain grant.
  h.grant('bob', 'architect', true);
  await new Promise(r => setImmediate(r));
  assert.equal(calls[1].url, '/api/config/governor/hub');
  // Unticking removes this identity's grant only; the role list is not sent.
  h.grant('alice', 'architect', false);
  await new Promise(r => setImmediate(r));
  assert.deepEqual(JSON.parse(calls[2].opts.body), {
    clanker_agent_grants: [{ login: 'bob', role: 'architect' }, { login: 'bob', role: 'scanner' }],
  });
});

test('a refused save puts the checkbox back and says why', async () => {
  const { h, boxes, alerts } = load('owner', { ok: false, status: 403, json: async () => ({ error: 'owner access required' }) });
  h.setState({ ...AGENT }, {});
  boxes['contrib-clanker-alice-architect'] = { checked: true };
  h.grant('alice', 'architect', true);
  await new Promise(r => setImmediate(r));
  assert.equal(boxes['contrib-clanker-alice-architect'].checked, false);
  assert.match(alerts[0], /owner access required/);
  assert.deepEqual(JSON.parse(JSON.stringify(h.grantsSnapshot())), {});
});

test('below-floor identity is told the grant still fails at admission', () => {
  const { h } = load('owner');
  h.setState(AGENT, {});
  const html = h.section({ trust_tier: 'newcomer' }, 'alice');
  const reviewerRow = html.slice(html.indexOf('contrib-clanker-alice-reviewer'));
  assert.match(reviewerRow, /needs trust tier trusted/);
  assert.match(reviewerRow, /this identity is newcomer/);
  assert.match(reviewerRow, /refuses the claim until the tier reaches trusted/);
});

test('a non-owner card renders no grant controls', () => {
  const { h } = load('read-write');
  h.setState(AGENT, { alice: ['reviewer'] });
  assert.equal(h.section({ trust_tier: 'trusted' }, 'alice'), '');
  const { h: noBlock } = load('owner');
  noBlock.setState(null, {});
  assert.equal(noBlock.section({ trust_tier: 'trusted' }, 'alice'), '');
});

test('ticking a role writes the whole grant list through the settings endpoint', async () => {
  const { h, calls } = load('owner');
  h.setState(AGENT, { alice: ['reviewer'], bob: ['scanner'] });
  h.grant('alice', 'scanner', true);
  await new Promise(r => setImmediate(r));
  assert.equal(calls.length, 1);
  assert.equal(calls[0].url, '/api/config/governor/hub');
  const sent = JSON.parse(calls[0].opts.body);
  assert.deepEqual(sent.clanker_agent_grants, [
    { login: 'alice', role: 'reviewer' },
    { login: 'alice', role: 'scanner' },
    { login: 'bob', role: 'scanner' },
  ]);
  assert.deepEqual(JSON.parse(JSON.stringify(h.grantsSnapshot())), { alice: ['reviewer', 'scanner'], bob: ['scanner'] });
});

test('removing a grant is one action and keeps every other grant', async () => {
  const { h, calls } = load('owner');
  h.setState(AGENT, { alice: ['reviewer', 'scanner'], bob: ['scanner'] });
  h.remove('alice', 'reviewer');
  await new Promise(r => setImmediate(r));
  const sent = JSON.parse(calls[0].opts.body);
  assert.deepEqual(sent.clanker_agent_grants, [
    { login: 'alice', role: 'scanner' },
    { login: 'bob', role: 'scanner' },
  ]);
  assert.deepEqual(JSON.parse(JSON.stringify(h.grantsSnapshot())), { alice: ['scanner'], bob: ['scanner'] });
});

test('a granted role shows its runner cap and how many are running', () => {
  const { h } = load('owner');
  h.setState(AGENT, { alice: ['reviewer'] }, { alice: { reviewer: 2 } }, { alice: { reviewer: 1 } });
  const html = h.section({ trust_tier: 'trusted' }, 'alice');
  assert.match(html, /data-change-action="setContributorClankerMaxRunners"[^>]*data-arg0="alice"/);
  assert.match(html, /value="2"/);
  assert.match(html, /running 1/);
});

test('an ungranted role offers no cap control, and no cap reads as no cap', () => {
  const { h } = load('owner');
  h.setState(AGENT, { alice: ['reviewer'] });
  const html = h.section({ trust_tier: 'trusted' }, 'alice');
  // Only the granted reviewer row carries the numeric control.
  assert.equal((html.match(/setContributorClankerMaxRunners/g) || []).length, 1);
});

test('setting a cap writes every grant and keeps the other caps', async () => {
  const { h, calls } = load('owner');
  h.setState(AGENT, { alice: ['reviewer'], bob: ['scanner'] }, { bob: { scanner: 3 } });
  h.setMax('alice', 'reviewer', '4');
  await new Promise(r => setImmediate(r));
  const sent = JSON.parse(calls[0].opts.body);
  assert.deepEqual(sent.clanker_agent_grants, [
    { login: 'alice', role: 'reviewer', max_runners: 4 },
    { login: 'bob', role: 'scanner', max_runners: 3 },
  ]);
});

test('clearing a cap writes the grant without max_runners', async () => {
  const { h, calls } = load('owner');
  h.setState(AGENT, { alice: ['reviewer'] }, { alice: { reviewer: 2 } });
  h.setMax('alice', 'reviewer', '');
  await new Promise(r => setImmediate(r));
  const sent = JSON.parse(calls[0].opts.body);
  assert.deepEqual(sent.clanker_agent_grants, [{ login: 'alice', role: 'reviewer' }]);
});
