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

function load(role) {
  const calls = [];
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
      return { ok: true, status: 200, json: async () => ({}) };
    },
    _inceptionAuthHeaders() { return { 'Content-Type': 'application/json' }; },
    async hiveAlert() {},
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
    ${src.match(/const CLANKER_ROLES_SETTING_PATH = .*;/)[0]}
    ${src.match(/const CLANKER_ROLES_SETTING_HREF = .*;/)[0]}
    ${fn('contributorCanGrantClankerRole')}
    ${fn('contributorClankerGranted')}
    ${fn('contributorClankerNumberMap')}
    ${fn('contributorClankerLimit')}
    ${fn('contributorClankerRunning')}
    ${fn('contributorClankerInputID')}
    ${fn('contributorClankerRolesBodyID')}
    ${fn('contributorClankerSection')}
    ${fn('contributorClankerWrite')}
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
  return { h: ctx.harness, calls };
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

// row returns one role's whole row, opening tag included.
function row(html, role) {
  const found = html.split('<div class="clanker-role-option').slice(1).find(r => r.includes('data-arg1="' + role + '"'));
  assert.ok(found, 'the card has a row for ' + role);
  return found;
}

const LOCK_TIP = 'Not permitted on this hive yet. Turn it on in Settings &gt; Hub &gt; ClankeR-run hive agent roles, save, then tick it here.';

test('a role the hive does not permit is locked, and says how to turn it on', () => {
  const { h } = load('owner');
  h.setState(AGENT, {});
  const architect = row(h.section({ trust_tier: 'trusted' }, 'alice'), 'architect');
  assert.match(architect, /^ contrib-clanker-row contrib-clanker-locked config-tip-host"/, 'the row looks locked and hosts the tooltip');
  assert.match(architect, /<input type="checkbox"[^>]* disabled aria-disabled="true"/);
  assert.match(architect, /tabindex="0" aria-label="architect, not permitted"/, 'the keyboard can reach the explanation');
  assert.ok(architect.includes(' title="' + LOCK_TIP + '"'), 'title fallback: ' + architect);
  assert.ok(architect.includes('<span class="config-tooltip" role="tooltip">' + LOCK_TIP + '</span>'), 'shared tooltip: ' + architect);
  assert.ok(architect.includes('Not permitted on this hive yet. Turn it on in <a href="#settings/hub.clanker_agent_roles">' +
    'Settings &gt; Hub &gt; ClankeR-run hive agent roles</a>.'), 'visible hint with the link: ' + architect);
});

test('once the role is permitted the row is an ordinary checkbox', () => {
  const { h } = load('owner');
  h.setState({ ...AGENT, roles_permitted: ['scanner', 'reviewer', 'architect'] }, {});
  const architect = row(h.section({ trust_tier: 'trusted' }, 'alice'), 'architect');
  assert.doesNotMatch(architect, /disabled|locked|config-tooltip|Not permitted|title=/);
  assert.match(architect, /data-change-action="setContributorClankerGrant" data-arg0="alice" data-arg1="architect"/);
});

test('a leftover grant for an unpermitted role is not told to tick again', () => {
  const { h } = load('owner');
  h.setState(AGENT, { alice: ['architect'] });
  const architect = row(h.section({ trust_tier: 'trusted' }, 'alice'), 'architect');
  assert.match(architect, /checked disabled aria-disabled="true"/);
  assert.match(architect, /and save\. The grant is already here\./);
  assert.doesNotMatch(architect, /then tick it here/);
});

test('the link, the wording and the tooltip hook match Settings and the shared tooltip', () => {
  const read = f => fs.readFileSync(path.join(__dirname, 'static-src', f), 'utf8');
  assert.match(read('js/config-hub.js'), /data-setting-key="hub\.clanker_agent_roles">\s*<label>ClankeR-run hive agent roles /);
  const tips = read('js/tooltips-dialogs.js');
  for (const name of ['configTooltipPointerOver', 'configTooltipPointerOut', 'configTooltipFocusIn']) {
    const body = tips.slice(tips.indexOf('function ' + name + '('));
    assert.ok(body.slice(0, body.indexOf('\n    }')).includes('.config-tip-host'), name + ' opens for a tip host');
  }
  const css = read('css/config-dialog.css');
  assert.match(css, /\.contrib-clanker-locked \{ cursor: not-allowed; \}/);
  assert.match(css, /\.config-tip-host \.config-tooltip \{ display: none; \}/);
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
