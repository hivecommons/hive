// The left menu's one line about an in-pod agent: what it does while it works,
// and otherwise when it was last kicked and what that kick left behind.
const { test } = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

// The page as shipped: a source edited without regenerating it fails here too.
const page = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');
function fn(name) {
  const start = page.indexOf('    function ' + name + '(');
  assert.notEqual(start, -1, name);
  return page.slice(start, page.indexOf('\n    }', start) + 6);
}
const constant = name => new RegExp('const ' + name + ' = [^\\n]*').exec(page)[0];

const NOW = Date.parse('2026-12-22T13:00:00Z');
const ctx = {
  window: { _lastStatus: { repos: [{ name: 'widgets', full: 'acme/widgets' }] } }, _agentNowClock: null, _agentNowClaims: {},
  agentIsDisabled: a => a.disabled === true, agentHeldByMode: () => false, agentSessionDown: a => a.state === 'stopped',
  roleCadenceTimeText: iso => 'T' + iso.slice(11, 16), esc: s => String(s).replace(/</g, '&lt;').replace(/"/g, '&quot;'),
  Date: class extends Date { static now() { return NOW; } },
};
vm.runInNewContext([
  ...['AGENT_NOW_UPDATE_MS', 'AGENT_NOW_MISSED_UPDATES', 'AGENT_NOW_PR_ACTIONS', 'AGENT_DID_WORDS', 'AGENT_KICK_ENDED_WORDS'].map(constant),
  ...['agentNowHiveMs', 'agentNowIsOutdated', 'agentNowItem', 'agentNowStateOf', 'agentNowContext', 'agentDoingText', 'agentDoingLineHTML'].map(fn),
  fn('clankerRosterAge'),
].join('\n'), ctx);

const agent = extra => Object.assign({ name: 'scanner', state: 'running', busy: 'idle', lastKickAt: '2026-12-22T12:57:00Z' }, extra);
const action = (name, extra) => Object.assign({ repo: 'acme/widgets', number: 42, action: name, at: '2026-12-22T12:58:00Z', current: true }, extra);
const text = a => ctx.agentDoingText(a, ctx.agentNowContext(NOW));

test('a working agent says on what, and since when', () => {
  assert.equal(text(agent({ busy: 'working', doing: 'acme/widgets#42', lastAction: action('agent_pr_created') })), 'working widgets#42 · 3m');
  assert.equal(text(agent({ busy: 'working', doing: '' })), 'working · 3m', 'no item yet');
  assert.equal(text(agent({ busy: 'working', busySince: '2026-12-22T12:59:00Z' })), 'working · 1m');
  assert.equal(text(agent({ busy: 'working', awaitingCI: true })), 'waiting on CI · 3m');
  assert.equal(text(agent({ busy: 'working', doing: 'other/hidden#1', lastAction: action('agent_pr_created', { repo: 'other/hidden', number: 1 }) })), 'working · 3m',
    'a repository this viewer is not shown is not named');
});

test('an idle agent says when it was last kicked and what came of it', () => {
  assert.equal(text(agent({ lastAction: action('agent_pr_created') })), 'last kick T12:57: opened widgets#42');
  assert.equal(text(agent({ lastAction: action('something_new') })), 'last kick T12:57: worked on widgets#42');
  assert.equal(text(agent({ lastAction: action('agent_pr_created', { current: false }), kickOutcome: 'ended' })), 'last kick T12:57', 'an action before the kick is not its yield');
  assert.equal(text(agent({ lastAction: action('agent_pr_created', { repo: 'other/hidden' }) })), 'last kick T12:57', 'nor here');
  assert.equal(text(agent({ kickOutcome: 'no-op' })), 'last kick T12:57: reported nothing to do');
  for (const quiet of [{ lastKickAt: '' }, { paused: true }, { state: 'stopped' }, { starting: true, state: 'queued' }]) {
    assert.equal(text(agent(quiet)), '', JSON.stringify(quiet));
  }
});

test('the line is one escaped line in the ClankeR rows\' style', () => {
  assert.equal(ctx.agentDoingLineHTML(agent({ paused: true })), '');
  const html = ctx.agentDoingLineHTML(agent({ kickOutcome: 'question' }));
  assert.match(html, /^<span class="oc-nav-role-cadence oc-nav-clanker-state" data-agent-doing title="last kick T12:57: asked the operator">/);
  assert.match(fn('_sidebarRenderAgent'), /agentDoingLineHTML\(a\)/, 'every in-pod row carries it');
});
