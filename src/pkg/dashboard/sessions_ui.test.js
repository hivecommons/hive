// Sessions section (tabbed shared CLI sessions): tab grouping/selection state,
// role gating, input-bar limit checks and the layout feature gate that swaps
// Sessions in for Inception. Helpers are cut out of the generated dashboard so
// the tests run the shipped code. Run: node --test src/pkg/dashboard/*.test.js
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');
const start = html.indexOf('const SESSIONS_API');
const end = html.indexOf('// ── Storage conveniences');
assert.ok(start >= 0 && end > start, 'sessions helper block not found in index.html');
const names = ['sessionsRoleCanWrite', 'sessionsGroupSessions', 'sessionsExistingGroups', 'sessionsPickSelected', 'sessionsTabOrder',
  'sessionsNextTab', 'sessionsViewMode', 'sessionsCheckInput', 'sessionsCheckUpload', 'sessionsCanCreate', 'sessionsTerminalPath',
  'sessionsFormatBytes', 'sessionsIsEnabled', 'sessionsWorkspaceLabel', 'sessionsWorkspaceRepos', 'sessionsRepoFieldHtml', 'sessionsSessionWorkspace', 'sessionsIsLive', 'sessionsHasPreparing',
  'sessionsStatusText', 'sessionsCanSend', 'sessionsKeyboardAction', 'sessionsPresenceText', 'sessionsQueueLabel', 'sessionsQueuedToast',
  'sessionsStartupBadge', 'sessionsHasStartupPreparing', 'sessionsSelectionGoneText', 'sessionsRestartText', 'sessionsPaneMode',
  'sessionsPatchRegion', 'sessionsKeepFocus', 'sessionsFormValues', 'sessionsRestoreFormValues', 'sessionsCloseMenuOnOutsideClick'];
const esc = (s) => String(s == null ? '' : s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;').replace(/'/g, '&#39;');
const h = new Function('window', 'esc', html.slice(start, end) + '\nreturn {' + names.join(',') + '};')({}, esc);

const S = (id, group, status) => ({ id, name: id, group, status: status || 'running' });

test('sessions are grouped alphabetically with the ungrouped bucket last', () => {
  const groups = h.sessionsGroupSessions([S('a', ''), S('b', 'zeta'), S('c', 'alpha'), S('d', 'alpha'), null, {}]);
  assert.deepStrictEqual(groups.map(g => g.label), ['alpha', 'zeta', 'Ungrouped']);
  assert.deepStrictEqual(groups[0].sessions.map(s => s.id), ['c', 'd']);
  assert.deepStrictEqual(h.sessionsExistingGroups([S('a', ''), S('b', 'x'), S('c', 'x')]), ['x']);
  assert.deepStrictEqual(h.sessionsGroupSessions(undefined), []);
});

test('selected tab falls back to the first session, then to none', () => {
  const list = [S('a', ''), S('b', '')];
  assert.strictEqual(h.sessionsPickSelected(list, 'b'), 'b');
  assert.strictEqual(h.sessionsPickSelected(list, 'gone'), 'a');
  // The retired Campaigns tab id, still remembered in some browsers, falls through.
  assert.strictEqual(h.sessionsPickSelected(list, 'campaigns'), 'a');
  assert.strictEqual(h.sessionsPickSelected([], 'gone'), '');
  assert.strictEqual(h.sessionsPickSelected(null, ''), '');
});

test('a vanished tab falls back to a live session, never silently to an ended one', () => {
  const mixed = [S('old', '', 'ended'), S('live', '', 'running')];
  assert.strictEqual(h.sessionsPickSelected(mixed, 'gone'), 'live', 'a live session wins over an older ended one');
  assert.strictEqual(h.sessionsPickSelected([S('old', '', 'ended'), S('prep', '', 'preparing')], 'gone'), 'prep');
  assert.strictEqual(h.sessionsPickSelected([S('old', '', 'ended')], 'gone'), '', 'only ended sessions left: select none');
  assert.strictEqual(h.sessionsPickSelected([S('old', '', 'ended')], 'old'), 'old', 'an ended session stays selected while it exists');
  assert.strictEqual(h.sessionsPickSelected([S('old', '', 'ended')], ''), 'old', 'with nothing wanted the first session is fine');
  // The switch is announced, unless the user deleted the tab here.
  assert.strictEqual(h.sessionsSelectionGoneText({ id: 'x', name: 'mine' }, mixed, 'live'), 'Session mine is no longer listed; now showing live.');
  assert.match(h.sessionsSelectionGoneText({ id: 'x', name: 'mine' }, [S('old', '', 'ended')], ''), /mine is no longer listed\. Pick a tab or start a new session/);
  assert.strictEqual(h.sessionsSelectionGoneText({ id: 'x', status: 'deleting' }, mixed, 'live'), '');
  assert.strictEqual(h.sessionsSelectionGoneText({ id: 'live' }, mixed, 'live'), '');
  assert.strictEqual(h.sessionsSelectionGoneText(null, mixed, 'live'), '');
  const render = html.slice(html.indexOf('function renderSessions('), html.indexOf('function sessionsSyncPreparingPoll('));
  assert.match(render, /!sessionsSelectedSession\(\)\) \{ empty\.hidden = false; empty\.textContent = 'No session selected/, 'no selection shows a notice, not a blank pane');
  assert.match(html, /const goneText = sessionsSelectionGoneText\(prevSelected[^]*showToast\(goneText/);
});

test('+ New session always opens the form and the created session is selected', () => {
  const toolbar = html.slice(html.indexOf('function sessionsToolbarHtml('), html.indexOf('function sessionsKeyboardHtml('));
  assert.match(toolbar, /sessions-new-btn" data-action="sessionsOpenNew" aria-controls="sessions-new" aria-expanded=/, 'the toolbar button opens, it does not toggle');
  assert.match(html, /function sessionsOpenNew\(\) \{\s*_sessionsNewOpen = true;/);
  assert.match(html, /async function sessionsSubmitCreate\(body\)[^]*_sessionsSelected = data\.session\.id;/);
});

test('arrow keys walk the visible tabs and wrap; collapsed groups keep only the selected tab', () => {
  const list = [S('a', 'g1'), S('b', 'g1'), S('c', 'g2')];
  const order = h.sessionsTabOrder(list, { g1: true }, 'b');
  assert.deepStrictEqual(order, ['b', 'c']);
  assert.strictEqual(h.sessionsNextTab(order, 'c', 'ArrowRight'), 'b');
  assert.strictEqual(h.sessionsNextTab(order, 'b', 'ArrowLeft'), 'c');
  assert.strictEqual(h.sessionsNextTab(order, 'c', 'Home'), 'b');
  assert.strictEqual(h.sessionsNextTab(order, 'b', 'End'), 'c');
  assert.strictEqual(h.sessionsNextTab(order, 'b', 'x'), '');
  assert.strictEqual(h.sessionsNextTab([], 'b', 'ArrowRight'), '');
});

test('every role gets the live terminal (read-only unless it holds the keyboard); ended sessions never attach', () => {
  const run = S('a', '');
  const ended = S('a', '', 'ended');
  for (const role of ['owner', 'read-write', 'read', 'merger', '', undefined]) assert.strictEqual(h.sessionsViewMode(role, run), 'terminal');
  assert.strictEqual(h.sessionsViewMode('owner', ended), 'ended');
  assert.strictEqual(h.sessionsViewMode('owner', null), 'none');
  assert.strictEqual(h.sessionsRoleCanWrite('read'), false);
  // Send and the keyboard stay with the write roles.
  for (const role of ['owner', 'read-write']) assert.strictEqual(h.sessionsCanSend(role, run), true);
  for (const role of ['read', 'merger', '']) assert.strictEqual(h.sessionsCanSend(role, run), false);
  assert.strictEqual(h.sessionsCanSend('owner', ended), false);
});

test('keyboard button: release for the holder, take for another writer, nothing for read or non-running', () => {
  const mine = Object.assign(S('a', ''), { keyboard_mine: true, keyboard_holder: 'andy' });
  const theirs = Object.assign(S('a', ''), { keyboard_mine: false, keyboard_holder: 'bob' });
  assert.strictEqual(h.sessionsKeyboardAction('read-write', mine), 'release');
  assert.strictEqual(h.sessionsKeyboardAction('owner', theirs), 'take');
  assert.strictEqual(h.sessionsKeyboardAction('read-write', Object.assign({}, theirs, { keyboard_holder: '' })), 'take', 'a free keyboard is taken, not released');
  assert.strictEqual(h.sessionsKeyboardAction('read', theirs), '');
  assert.strictEqual(h.sessionsKeyboardAction('owner', Object.assign({}, mine, { status: 'ended' })), '');
  const js = html.slice(html.indexOf('function sessionsKeyboardHtml('), html.indexOf('function sessionsHeaderHtml('));
  assert.match(js, /data-action="sessionsKeyboard"[^>]*SESSIONS_KEYBOARD_RELEASE[^>]*>Release keyboard</);
  assert.match(js, /data-action="sessionsKeyboard"[^>]*SESSIONS_KEYBOARD_TAKE[^>]*>Take keyboard</);
  assert.match(js, /class="sessions-watching" title="Your role can watch this session but not type into it">watching \(read-only\)</, 'a read-only viewer sees the plain watching pill');
  assert.doesNotMatch(js, /you have the keyboard\?/, 'no placeholder copy in the badge');
});

test('presence line names the keyboard holder and the watchers', () => {
  const s = { id: 'a', status: 'running', keyboard_holder: 'andy', viewers: [{ user: 'bob', keyboard: false }, { user: 'andy', keyboard: true }, { user: 'carol', keyboard: false }, null] };
  assert.strictEqual(h.sessionsPresenceText(s), 'keyboard: andy · watching: bob, carol');
  assert.strictEqual(h.sessionsPresenceText({ keyboard_holder: 'andy', viewers: [{ user: 'bob' }] }), 'keyboard: andy (away) · watching: bob', 'a holder who is not attached is marked away');
  assert.strictEqual(h.sessionsPresenceText({ keyboard_holder: '', viewers: [] }), 'keyboard: free');
  assert.strictEqual(h.sessionsPresenceText(null), 'keyboard: free');
  const head = html.slice(html.indexOf('function sessionsHeaderHtml('), html.indexOf('function sessionsQueueHtml('));
  assert.match(head, /class="sessions-presence' \+ \(s\.keyboard_mine \? ' mine' : ''\)/, 'the holder\'s own presence line is accented');
  assert.match(head, /sessionsKeyboardHtml\(s\)/);
  const tab = html.slice(html.indexOf('function sessionsTabHtml('), html.indexOf('function sessionsTabsHtml('));
  assert.match(tab, /sessionsPresenceText\(s\)/, 'the tab tooltip carries presence');
});

test('Send shows the queue depth, the toast says queued or sent, and the queue list offers Cancel on own items', () => {
  assert.strictEqual(h.sessionsQueueLabel('Send', { length: 0 }), 'Send');
  assert.strictEqual(h.sessionsQueueLabel('Send and run', { length: 2 }), 'Send and run · queued behind 2');
  assert.strictEqual(h.sessionsQueueLabel('Send', undefined), 'Send');
  assert.match(h.sessionsQueuedToast('fix', { position: 1 }), /^Sent to fix/);
  assert.match(h.sessionsQueuedToast('fix', { position: 3 }), /position 3/);
  const js = html.slice(html.indexOf('function sessionsQueueHtml('), html.indexOf('function sessionsInputBarHtml('));
  assert.match(js, /data-action="sessionsCancelQueued"/);
  assert.match(js, /it\.mine && !it\.delivering \?/, 'only own, not-yet-delivering items can be cancelled');
  assert.doesNotMatch(js, /it\.text/, 'the queue never renders text (the server does not send it)');
  const bar = html.slice(html.indexOf('function sessionsInputBarHtml('), html.indexOf('function sessionsRefreshQueueUI('));
  assert.match(bar, /sessionsQueueLabel\('Send', s\.queue\)/);
  assert.match(bar, /sessionsQueueHtml\(s\)/);
  const css = html.slice(html.indexOf('.sessions-presence {'), html.indexOf('.sessions-queue-item .hv-btn'));
  assert.doesNotMatch(css, /#[0-9a-fA-F]{3,8}\b/, 'presence and queue CSS must not add hex literals');
});

test('a successful send clears its draft only if it has not been edited', async () => {
  const js = html.slice(html.indexOf('// ── Input bar ──'), html.indexOf('async function sessionsCancelQueued('));
  const counter = { textContent: '', classList: { toggle() {} } };
  const bar = { querySelector: () => counter };
  const box = { value: 'first prompt', closest: () => bar };
  const requests = [];
  let finishSend;
  const { sessionsSend, sessionsInputChanged } = new Function(
    'sessionsSelectedSession', 'document', 'sessionsCheckInput', '_sessionsData', 'sessionsApi',
    'sessionsByteLength', 'sessionsFormatBytes', 'showToast', 'sessionsQueuedToast',
    js + '\nreturn { sessionsSend, sessionsInputChanged };')(
    () => S('a', ''), { getElementById: () => box }, h.sessionsCheckInput,
    { limits: { max_input_bytes: 100 }, sessions: [] },
    (route, method, body) => {
      requests.push({ route, method, ...body });
      return new Promise(resolve => { finishSend = resolve; });
    }, value => Buffer.byteLength(value), h.sessionsFormatBytes, () => {}, h.sessionsQueuedToast);
  const edit = value => {
    box.value = value;
    sessionsInputChanged(box);
  };

  const first = sessionsSend(true);
  edit('follow-up draft');
  finishSend({ queued: { position: 1 } });
  await first;
  assert.strictEqual(box.value, 'follow-up draft');

  const second = sessionsSend(false);
  edit('temporary edit');
  edit('follow-up draft');
  finishSend({ queued: { position: 2 } });
  await second;
  assert.strictEqual(box.value, 'follow-up draft');
  assert.strictEqual(counter.textContent, '15 bytes / 100 bytes');

  const third = sessionsSend(false);
  finishSend({ queued: { position: 3 } });
  await third;
  assert.strictEqual(box.value, '');
  assert.strictEqual(counter.textContent, '0 bytes / 100 bytes');
  assert.deepStrictEqual(requests, [
    { route: '/a/input', method: 'POST', text: 'first prompt', submit: true },
    { route: '/a/input', method: 'POST', text: 'follow-up draft', submit: false },
    { route: '/a/input', method: 'POST', text: 'follow-up draft', submit: false },
  ]);
});

test('a failed terminal handoff falls back to scrollback until Retry terminal or re-selecting the tab (#23427)', () => {
  // The fallback applies only to a running session whose handoff failed.
  assert.strictEqual(h.sessionsPaneMode('owner', S('a', ''), true), 'scrollback');
  assert.strictEqual(h.sessionsPaneMode('owner', S('a', ''), false), 'terminal');
  assert.strictEqual(h.sessionsPaneMode('read', S('a', ''), undefined), 'terminal');
  assert.strictEqual(h.sessionsPaneMode('owner', S('a', '', 'ended'), true), 'ended');
  const pane = html.slice(html.indexOf('function sessionsEnsurePane('), html.indexOf('function renderSessions('));
  assert.match(pane, /const mode = sessionsPaneMode\(_sessionsRole, s, _sessionsFrameFailed\[s\.id\]\);/);
  const show = html.slice(html.indexOf('function sessionsShowSelected('), html.indexOf('async function sessionsHandoff('));
  assert.match(show, /const mode = sessionsPaneMode\(_sessionsRole, s, _sessionsFrameFailed\[s\.id\]\);[^]*if \(mode === 'terminal'\) \{ sessionsStopLogPoll\(\); sessionsAttachTerminal\(s\);/);
  const body = html.slice(html.indexOf('function sessionsPaneBodyHtml('), html.indexOf('function sessionsEnsurePane('));
  assert.match(body, /could not be opened, so you see a read-only scrollback[^]*data-action="sessionsRetryTerminal" data-arg0="' \+ esc\(s\.id\) \+ '">Retry terminal</, 'the scrollback note offers Retry terminal');

  // Drive the shipped select and retry actions with fakes.
  const helpers = html.slice(start, end);
  const actions = html.slice(html.indexOf('// ── Actions (data-action handlers) ──'), html.indexOf('function sessionsTabKey('));
  let renders = 0;
  const env = new Function('window', 'document', 'renderSessions', 'sessionsVoiceStop', 'sessionsStoreSet',
    helpers + '\n' + actions + '\nreturn { sessionsSelect, sessionsRetryTerminal, failed: _sessionsFrameFailed, selected: () => _sessionsSelected };')(
    {}, { getElementById: () => null, activeElement: null }, () => { renders++; }, () => {}, () => {});
  env.failed.a = true;
  env.sessionsRetryTerminal('a');
  assert.strictEqual(env.failed.a, undefined, 'Retry terminal clears the failed flag');
  assert.strictEqual(renders, 1, 'and re-renders so the pane attaches again');
  env.sessionsSelect('a');
  env.failed.b = true;
  env.sessionsSelect('b');
  assert.strictEqual(env.selected(), 'b');
  assert.strictEqual(env.failed.b, undefined, 're-selecting the tab tries the terminal again');
});

test('a keyboard hand-over re-attaches the iframe with a fresh handoff', () => {
  const js = html.slice(html.indexOf('function sessionsSyncKeyboardFrame('), html.indexOf('async function sessionsHandoff('));
  assert.match(js, /_sessionsFrameKeyboard\[s\.id\] === mine\) return/);
  assert.match(js, /sessionsAttachTerminal\(s\)/);
});

test('input bar rejects empty and oversize text using the server limits', () => {
  const limits = { max_input_bytes: 10, max_upload_bytes: 100 };
  assert.strictEqual(h.sessionsCheckInput('   ', limits).ok, false);
  assert.strictEqual(h.sessionsCheckInput('0123456789', limits).ok, true);
  const over = h.sessionsCheckInput('01234567890', limits);
  assert.strictEqual(over.ok, false);
  assert.match(over.error, /limited to 10 bytes/);
  assert.strictEqual(h.sessionsCheckInput('é'.repeat(6), limits).ok, false, 'limit counts bytes, not characters');
  assert.strictEqual(h.sessionsCheckInput('x'.repeat(1000), {}).ok, true, 'no limit advertised means no client cap');
});

test('uploads are checked against max_upload_bytes before any request', () => {
  const limits = { max_upload_bytes: 2048 };
  assert.strictEqual(h.sessionsCheckUpload(null, limits).ok, false);
  assert.strictEqual(h.sessionsCheckUpload({ name: 'a', size: 0 }, limits).ok, false);
  assert.strictEqual(h.sessionsCheckUpload({ name: 'a', size: 2048 }, limits).ok, true);
  const big = h.sessionsCheckUpload({ name: 'big.bin', size: 3 * 1024 * 1024 }, limits);
  assert.strictEqual(big.ok, false);
  assert.match(big.error, /limited to 2 KiB/);
});

test('New session is gated by role, vendor availability and the running-session cap', () => {
  const data = { vendors: [{ id: 'claude', available: true }, { id: 'codex', available: false }], sessions: [S('a', '')], limits: { max_sessions: 2 } };
  assert.strictEqual(h.sessionsCanCreate('owner', data).ok, true);
  assert.strictEqual(h.sessionsCanCreate('read', data).ok, false);
  assert.strictEqual(h.sessionsCanCreate('owner', { vendors: [{ id: 'x', available: false }], sessions: [], limits: {} }).ok, false);
  const full = Object.assign({}, data, { sessions: [S('a', ''), S('b', ''), S('c', '', 'ended')] });
  assert.strictEqual(h.sessionsCanCreate('read-write', full).ok, false);
  assert.match(h.sessionsCanCreate('read-write', full).reason, /limit of 2/);
});

test('terminal iframe path attaches hive-sess-<id> with the handoff code', () => {
  assert.strictEqual(h.sessionsTerminalPath('abc', 'c0de'), '/terminal/?arg=hive-sess-abc&code=c0de');
  assert.strictEqual(h.sessionsTerminalPath('abc', ''), '/terminal/?arg=hive-sess-abc');
});

test('terminal pane and iframe take the dashboard terminal surface token, never a literal colour', () => {
  const css = html.slice(html.indexOf('.sessions-terminal {'), html.indexOf('.sessions-log {'));
  assert.match(css, /\.sessions-terminal \{[^}]*background: var\(--terminal-bg\)/);
  assert.match(css, /\.sessions-frame \{[^}]*background: var\(--terminal-bg\)/);
  assert.doesNotMatch(css, /#[0-9a-fA-F]{3,8}\b/, 'sessions pane CSS must not add hex literals');
});

test('Settings → Dashboard stages dashboard.sessions.* as one nested block', () => {
  const src = html.slice(html.indexOf('function markDashboardSessions'), html.indexOf('function markBackendsPolicy'));
  const dirty = {};
  const state = { data: { dashboard: { sessions: { enabled: false, max_sessions: 6 } } } };
  const mark = new Function('_configState', 'markDirty', src + '\nreturn markDashboardSessions;')(state, (section, key, value) => { dirty[section + '.' + key] = value; });
  mark('enabled', true);
  mark('max_per_user', '3');
  mark('idle_ttl_hours', '-4');
  assert.deepStrictEqual(dirty['dashboard.sessions'], { enabled: true, max_sessions: 6, max_per_user: 3, idle_ttl_hours: 0 });
  assert.match(html, /data-section="dashboard-sessions" data-key="enabled"/, 'Sessions toggle is rendered in the Dashboard tab');
  assert.match(html, /yamlHint\('dashboard\.sessions\.enabled'\)/);
  for (const key of ['max_sessions', 'max_per_user', 'idle_ttl_hours']) {
    assert.match(html, new RegExp("limit\\('" + key + "', "), 'limit field for dashboard.sessions.' + key);
  }
  assert.match(html, /HIVE_SESSIONS_ENABLED environment variable, when set, overrides this switch/);
});

test('Settings → Dashboard publish switch shows the saved value and states the effective one (#23355)', () => {
  const src = html.slice(html.indexOf('function renderGovDashboardSessionsPublish'), html.indexOf('// dashboard.effective_models.*'));
  const render = new Function('yamlHint', 'settingHelpMark', src + '\nreturn renderGovDashboardSessionsPublish;')(k => '[' + k + ']', () => '');
  const isOn = out => /config-toggle-switch on"/.test(out);

  const byDefault = render({ publish: false, publish_effective: false, publish_source: 'default' });
  assert.ok(!isOn(byDefault), 'off by default');
  assert.match(byDefault, /data-section="dashboard-sessions" data-key="publish"/);
  assert.match(byDefault, /Effective: <strong>off<\/strong> \(default\)/);

  const saved = render({ publish: true, publish_effective: true, publish_source: 'config' });
  assert.ok(isOn(saved));
  assert.match(saved, /Effective: <strong>on<\/strong> \(saved setting\)/);

  // HIVE_SESSIONS_PUBLISH=false over a saved true: the switch is on, but the
  // note must not let the saved value pass for the one in effect.
  const env = render({ publish: true, publish_effective: false, publish_source: 'env' });
  assert.ok(isOn(env), 'the switch shows the saved value');
  assert.match(env, /Effective: <strong>off<\/strong>, set by <code>HIVE_SESSIONS_PUBLISH<\/code>/);
  assert.match(env, /takes effect only once that variable is unset/);

  const dirty = {};
  const markSrc = html.slice(html.indexOf('function markDashboardSessions'), html.indexOf('function markBackendsPolicy'));
  const mark = new Function('_configState', 'markDirty', markSrc + '\nreturn markDashboardSessions;')({ data: { dashboard: { sessions: { enabled: true } } } }, (section, key, value) => { dirty[section + '.' + key] = value; });
  mark('publish', true);
  assert.deepStrictEqual(dirty['dashboard.sessions'], { enabled: true, publish: true });
});

test('layout gate shows Inception (spek) only when sessions are enabled; the wizard section is gone', () => {
  const m = /function sessionsFeatureEnabled\(\)\{[^\n]*\n\s*function dashboardFeatureSectionHidden\(id\)\{[^\n]*\}/.exec(html);
  assert.ok(m, 'layout gate not found');
  const gate = enabled => new Function('window', 'dashboardAliasSectionId', 'experimentLabEnabled',
    m[0] + '\nreturn dashboardFeatureSectionHidden;')({ _sessionsEnabled: enabled }, id => id, () => true);
  const off = gate(false);
  assert.strictEqual(off('sessions-section'), true);
  const on = gate(true);
  assert.strictEqual(on('sessions-section'), false);
  assert.strictEqual(on('nous-section'), false);
  assert.doesNotMatch(html, /id="inception-section"/, 'the Inception wizard section must be removed');
  assert.doesNotMatch(html, /data-section="inception-section"/, 'the Inception wizard sidebar item must be removed');
});

test('#inception-section deep links and saved layouts alias to the Inception (spek) section', () => {
  const m = /function dashboardAliasSectionId\(id\)\{[^\n]*?return id;\}/.exec(html);
  assert.ok(m, 'dashboardAliasSectionId not found');
  const alias = new Function(m[0] + '\nreturn dashboardAliasSectionId;')();
  assert.strictEqual(alias('inception-section'), 'sessions-section');
  assert.strictEqual(alias('review-pipeline-section'), 'review-queue-section');
  assert.strictEqual(alias('knowledge-section'), 'knowledge-section');
});

test('workspace label names the shared checkout or says sessions start empty', () => {
  assert.match(h.sessionsWorkspaceLabel({ repo: 'acme/widgets', path: '/data/session-sandbox/workspace/acme/widgets' }), /acme\/widgets \(\/data\/session-sandbox\/workspace\/acme\/widgets\)/);
  assert.match(h.sessionsWorkspaceLabel({ repo: 'acme/widgets' }), /Workspace: acme\/widgets, one persistent clone per repository/);
  assert.match(h.sessionsWorkspaceLabel({}), /empty directory/);
  assert.match(h.sessionsWorkspaceLabel(undefined), /empty directory/);
  assert.deepStrictEqual(h.sessionsSessionWorkspace({ id: 'a', workspace_repo: 'acme/widgets', workspace: '/w' }), { repo: 'acme/widgets', path: '/w' });
  assert.deepStrictEqual(h.sessionsSessionWorkspace({ id: 'a' }), { repo: '', path: '' });
  assert.deepStrictEqual(h.sessionsSessionWorkspace(null), {});
});

test('repository picker lists the offered repos with the configured default selected, or the workspace note when there are none', () => {
  assert.deepStrictEqual(h.sessionsWorkspaceRepos({ repos: ['acme/widgets', '', 42, 'acme/other'] }), ['acme/widgets', 'acme/other']);
  assert.deepStrictEqual(h.sessionsWorkspaceRepos({}), []);
  assert.deepStrictEqual(h.sessionsWorkspaceRepos(undefined), []);
  const field = h.sessionsRepoFieldHtml({ repo: 'acme/widgets', repos: ['acme/widgets', 'acme/other'] });
  assert.match(field, /<label for="sessions-new-repo">Repository<\/label><select id="sessions-new-repo" data-ux-tier="beginner"/);
  assert.match(field, /<option value="acme\/widgets" selected>acme\/widgets<\/option>/);
  assert.match(field, /<option value="acme\/other">acme\/other<\/option>/);
  assert.match(h.sessionsRepoFieldHtml({ repo: 'acme/other', repos: ['acme/widgets', 'acme/other'] }), /<option value="acme\/other" selected>/);
  const none = h.sessionsRepoFieldHtml({ repo: 'acme/widgets', path: '/data/ws' });
  assert.doesNotMatch(none, /sessions-new-repo/);
  assert.match(none, /Workspace: acme\/widgets/);
});

test('a preparing session is its own view mode, counts as live and carries the server message with the clone hint', () => {
  const prep = { id: 'p', name: 'p', status: 'preparing', message: 'preparing workspace: cloning acme/widgets (first session on this hive)' };
  const failed = { id: 'f', name: 'f', status: 'failed', error: 'preparing session workspace: git clone acme/widgets: exit 128' };
  for (const role of ['owner', 'read-write', 'read']) {
    assert.strictEqual(h.sessionsViewMode(role, prep), 'preparing', 'no terminal and no scrollback while preparing');
    assert.strictEqual(h.sessionsViewMode(role, failed), 'failed');
  }
  assert.strictEqual(h.sessionsIsLive(prep), true);
  assert.strictEqual(h.sessionsIsLive(S('a', '')), true);
  assert.strictEqual(h.sessionsIsLive(failed), false);
  assert.strictEqual(h.sessionsIsLive(S('a', '', 'ended')), false);
  assert.strictEqual(h.sessionsHasPreparing([S('a', ''), prep]), true);
  assert.strictEqual(h.sessionsHasPreparing([S('a', '')]), false);
  assert.strictEqual(h.sessionsHasPreparing(undefined), false);
  const text = h.sessionsStatusText(prep);
  assert.match(text, /^Preparing workspace: cloning acme\/widgets \(first session on this hive\)… /);
  assert.match(text, /couple of minutes/);
  assert.match(h.sessionsStatusText({ status: 'preparing' }), /^Preparing the session… /, 'a missing message still reads as progress');
  assert.strictEqual(h.sessionsStatusText(failed), 'Could not start this session: preparing session workspace: git clone acme/widgets: exit 128.');
  assert.match(h.sessionsStatusText({ status: 'failed' }), /unknown error/);
  assert.match(h.sessionsStatusText({ status: 'ended', error: 'spoke is out of uids' }), /last resume failed: spoke is out of uids/);
  assert.strictEqual(h.sessionsStatusText(S('a', '')), '');
  assert.strictEqual(h.sessionsStatusText(null), '');
});

test('preparing sessions count against the running-session cap', () => {
  const data = { vendors: [{ id: 'claude', available: true }], sessions: [S('a', ''), S('b', '', 'preparing')], limits: { max_sessions: 2 } };
  assert.strictEqual(h.sessionsCanCreate('owner', data).ok, false, 'two quick clicks must not overshoot the cap');
  assert.strictEqual(h.sessionsCanCreate('owner', Object.assign({}, data, { sessions: [S('a', ''), S('b', '', 'failed')] })).ok, true);
});

test('preparing and failed tabs and panes are rendered with a spinner, the message, and Retry/Delete', () => {
  const js = html.slice(html.indexOf('function sessionsTabHtml('), html.indexOf('function sessionsEnsurePane('));
  assert.match(js, /sessions-spinner[^<]*aria-label="Preparing"/, 'the preparing tab shows a spinner in place of the status dot');
  assert.match(js, /class="sessions-status sessions-status-preparing" role="status" aria-live="polite"/);
  assert.match(js, /sessionsStatusText\(s\)/);
  assert.match(js, /role="alert"[^]*data-action="sessionsRetry"[^]*data-action="sessionsClose"/, 'a failed pane offers Retry and Delete');
  assert.match(js, /SESSIONS_STATUS_PREPARING\) closeItem = ''/, 'a preparing session cannot be closed from the menu');
  const css = html.slice(html.indexOf('.sessions-spinner {'), html.indexOf('.sessions-status-failed {'));
  assert.match(css, /animation: spin/);
  assert.doesNotMatch(css, /#[0-9a-fA-F]{3,8}\b/, 'status CSS must not add hex literals');
  // The empty-state text is hidden as soon as a session (preparing included) exists.
  const render = html.slice(html.indexOf('function renderSessions('), html.indexOf('function sessionsSyncPreparingPoll('));
  assert.match(render, /empty\.hidden = sessions\.length > 0/);
  assert.match(render, /sessionsSyncPreparingPoll\(sessions\)/, 'polling speeds up while a session is preparing');
});

test('an ended pane offers Resume only when resumable, and Start again either way', () => {
  const js = html.slice(html.indexOf('function sessionsPaneBodyHtml('), html.indexOf('function sessionsEnsurePane('));
  assert.match(js, /if \(s\.resumable\)[^]*data-action="sessionsResume"[^]*\} else \{[^]*cannot be resumed[^]*\}/, 'Resume sits only in the resumable branch');
  assert.match(js, /data-action="sessionsRestart"[^]*>Start again…</);
  assert.doesNotMatch(js, /restartBtn\('btn-primary'\)/, 'Start again is never styled like the primary + New session');
  assert.match(js, /if \(s\.resumable\)[^]*restartBtn\('btn-secondary'\)[^]*\} else \{[^]*restartBtn\('btn-secondary'\)/);
  // A confirm naming the copied settings comes before the create.
  assert.match(html, /async function sessionsRestart\(id\)[^]*await hiveConfirm\(\{[^}]*sessionsRestartText\(s\)[^]*\)\) return;[^]*sessionsSubmitCreate\(body\)/);
  const shared = h.sessionsRestartText({ id: 'a', name: 'Dashboard Consolidation', group: 'ui', vendor: 'claude', shared: true });
  assert.match(shared, /new claude session/);
  assert.match(shared, /name Dashboard Consolidation, group ui, shared with the team/);
  assert.match(shared, /ended session and its scrollback stay/);
  assert.match(h.sessionsRestartText({ id: 'a', vendor: 'codex' }), /name a, no group, private to you and the hive owners/);
});

test('startup badge: getting the CLI ready, started, and which screen needs a person', () => {
  const now = Date.parse('2026-11-17T12:00:00Z');
  const run = (startup) => ({ id: 'a', name: 'a', status: 'running', startup });
  const busy = h.sessionsStartupBadge(run({ state: 'preparing', message: 'Getting the CLI ready…' }), now);
  assert.strictEqual(busy.kind, 'busy');
  assert.strictEqual(busy.text, 'Getting the CLI ready…');
  assert.match(busy.title, /never answers a permission prompt and never signs in/);
  assert.strictEqual(h.sessionsStartupBadge(run({ state: 'preparing' }), now).text, 'Getting the CLI ready…', 'a missing message still reads as progress');

  const started = h.sessionsStartupBadge(run({ state: 'started', message: 'Started', since: '2026-11-17T11:59:30Z', answered: ['claude workspace trust'] }), now);
  assert.strictEqual(started.kind, 'ok');
  assert.strictEqual(started.text, 'Started');
  assert.match(started.title, /Hive answered: claude workspace trust/);
  assert.strictEqual(h.sessionsStartupBadge(run({ state: 'started', since: '2026-11-17T11:00:00Z' }), now), null, 'Started is shown only for a moment');
  assert.strictEqual(h.sessionsStartupBadge(run({ state: 'started' }), now), null);

  const signin = h.sessionsStartupBadge(run({ state: 'needs_signin', message: 'Needs sign-in. Sign in from the terminal; Hive never signs in for you.' }), now);
  assert.strictEqual(signin.kind, 'attention');
  assert.strictEqual(signin.text, 'Needs sign-in');
  assert.match(signin.title, /never signs in for you/);
  const blocked = h.sessionsStartupBadge(run({ state: 'blocked', screen: 'claude permission dialog', message: 'Waiting for you: claude permission dialog is on screen, and Hive does not answer it.' }), now);
  assert.strictEqual(blocked.text, 'Waiting for you: claude permission dialog', 'the badge names the screen');
  assert.match(blocked.title, /does not answer it/);
  assert.strictEqual(h.sessionsStartupBadge(run({ state: 'manual' }), now).text, 'Left to you');
  assert.strictEqual(h.sessionsStartupBadge(run({ state: 'unknown' }), now).text, 'Check the terminal');
  assert.strictEqual(h.sessionsStartupBadge(run({ state: 'something-new' }), now).kind, 'attention');

  assert.strictEqual(h.sessionsStartupBadge(run(undefined), now), null, 'no startup block, no badge');
  assert.strictEqual(h.sessionsStartupBadge({ id: 'a', status: 'ended', startup: { state: 'preparing' } }, now), null, 'only running sessions');
  assert.strictEqual(h.sessionsStartupBadge(null, now), null);

  assert.strictEqual(h.sessionsHasStartupPreparing([run({ state: 'started' }), run({ state: 'preparing' })]), true, 'polls faster while the CLI is being readied');
  assert.strictEqual(h.sessionsHasStartupPreparing([run({ state: 'needs_signin' }), run(undefined)]), false);
  assert.strictEqual(h.sessionsHasStartupPreparing(undefined), false);
  assert.match(html, /presence \+ sessionsStartupHtml\(s\)/, 'the pane header renders the badge');
  assert.match(html, /sessionsHasPreparing\(sessions\) \|\| sessionsHasStartupPreparing\(sessions\)/);
  assert.match(html, /data-section="dashboard-sessions" data-key="autostart"/, 'the startup switch is rendered in the Dashboard tab');
});

// A fake region for the polling re-render (#23426): writing markup replaces
// its controls (one per <button ...>, carrying the id) the way innerHTML does.
function fakeDoc() {
  const doc = { activeElement: null, regions: [] };
  doc.getElementById = (id) => doc.regions.flatMap(r => r.controls).find(c => c.id === id) || null;
  doc.region = () => {
    let markup = '';
    const el = {
      writes: 0, menuOpen: false, controls: [],
      get innerHTML() { return markup; },
      set innerHTML(v) {
        markup = v;
        el.writes++;
        el.controls = (v.match(/<button[^>]*>/g) || []).map(tag => ({ id: (tag.match(/ id="([^"]+)"/) || [])[1] || '', tag, focus() { doc.activeElement = this; } }));
      },
      querySelector: (sel) => (sel === 'details[open]' && el.menuOpen ? {} : null),
      querySelectorAll: () => el.controls,
      contains: (n) => el.controls.includes(n),
    };
    doc.regions.push(el);
    return el;
  };
  return doc;
}

test('a poll rewrites a region only when its markup changed, and never under an open menu', () => {
  const doc = fakeDoc();
  const head = doc.region();
  assert.strictEqual(h.sessionsPatchRegion(head, '<button>Take keyboard</button>'), true, 'first render writes');
  assert.strictEqual(h.sessionsPatchRegion(head, '<button>Take keyboard</button>'), false, 'same markup: no write, no flicker');
  assert.strictEqual(head.writes, 1);
  head.menuOpen = true;
  assert.strictEqual(h.sessionsPatchRegion(head, '<button>Release keyboard</button>'), false, 'an open ⋯ menu stays open');
  assert.strictEqual(head.innerHTML, '<button>Take keyboard</button>');
  head.menuOpen = false;
  assert.strictEqual(h.sessionsPatchRegion(head, '<button>Release keyboard</button>'), true, 'the next render after the menu closes catches up');
  assert.strictEqual(head.writes, 2);
  assert.strictEqual(h.sessionsPatchRegion(null, 'x'), false);
});

test('focus dropped by a rewrite returns to the same control, by id or by position', () => {
  const doc = fakeDoc();
  const head = doc.region();
  h.sessionsPatchRegion(head, '<button class="a"><button class="kb">Take keyboard</button>');
  head.controls[1].focus();
  h.sessionsKeepFocus(head, doc, () => h.sessionsPatchRegion(head, '<button class="a"><button class="kb">Release keyboard</button>'));
  assert.strictEqual(doc.activeElement, head.controls[1], 'focus stays on the keyboard button after it changed');

  const tabs = doc.region();
  h.sessionsPatchRegion(tabs, '<button id="sessions-tab-a"><button id="sessions-tab-b">');
  tabs.controls[1].focus();
  h.sessionsKeepFocus(tabs, doc, () => h.sessionsPatchRegion(tabs, '<button id="sessions-tab-new"><button id="sessions-tab-a"><button id="sessions-tab-b">'));
  assert.strictEqual(doc.activeElement.id, 'sessions-tab-b', 'a tab keeps focus when a new tab is added before it');

  const kept = tabs.controls[0];
  kept.focus();
  h.sessionsKeepFocus(tabs, doc, () => h.sessionsPatchRegion(tabs, tabs.innerHTML));
  assert.strictEqual(doc.activeElement, kept, 'no rewrite: focus is not touched');
});

test('a rewritten New session form keeps what the user entered', () => {
  const field = (id, extra) => Object.assign({ id, type: 'text', tagName: 'INPUT', value: '' }, extra);
  const form = (fields) => ({ querySelectorAll: () => fields });
  const before = form([field('sessions-new-name', { value: 'fix flaky test' }), field('sessions-new-group', { value: 'ci' }),
    field('sessions-new-vendor', { tagName: 'SELECT', value: 'codex' }), field('sessions-new-shared', { type: 'checkbox', checked: true })]);
  const values = h.sessionsFormValues(before);
  assert.deepStrictEqual(values, { 'sessions-new-name': 'fix flaky test', 'sessions-new-group': 'ci', 'sessions-new-vendor': 'codex', 'sessions-new-shared': true });

  const opts = (...v) => v.map(value => ({ value }));
  const after = [field('sessions-new-name'), field('sessions-new-group'), field('sessions-new-vendor', { tagName: 'SELECT', value: 'claude', options: opts('claude', 'codex', 'copilot') }),
    field('sessions-new-shared', { type: 'checkbox', checked: false })];
  h.sessionsRestoreFormValues(form(after), values);
  assert.deepStrictEqual(after.map(f => f.type === 'checkbox' ? f.checked : f.value), ['fix flaky test', 'ci', 'codex', true]);

  const gone = field('sessions-new-vendor', { tagName: 'SELECT', value: 'claude', options: opts('claude') });
  h.sessionsRestoreFormValues(form([gone]), values);
  assert.strictEqual(gone.value, 'claude', 'a CLI no longer offered falls back to the first one, not a blank select');
});

test('a click outside an open ⋯ menu closes it, so its pane header resumes updating', () => {
  const inside = {};
  const menu = (child) => ({ open: true, contains: (n) => n === child });
  const a = menu(inside);
  const b = menu({});
  global.document = { querySelectorAll: () => [a, b].filter(d => d.open) };
  try {
    h.sessionsCloseMenuOnOutsideClick({ target: inside });
    assert.deepStrictEqual([a.open, b.open], [true, false], 'a click inside menu a keeps it open and closes the other');
    h.sessionsCloseMenuOnOutsideClick({ target: {} });
    assert.strictEqual(a.open, false, 'a click elsewhere closes it');
  } finally { delete global.document; }
});

function loadSessionsHarness() {
  const a = html.indexOf('const _sessionsUndeliveredSeen = {};');
  const b = html.indexOf('// Deep link: #section-sessions-section');
  assert.ok(a >= 0 && b > a, 'loadSessions block not found in index.html');
  const rendered = [];
  const pending = [];
  const stubs = {
    SESSIONS_API: '/api/sessions',
    fetch: () => new Promise((resolve, reject) => pending.push({ resolve, reject })),
    sessionsHeaders: () => ({}), sessionsApplyVisibility() {}, sessionsLoadRole: async () => {},
    sessionsSettleDeletes() {}, sessionsPickSelected: () => '', sessionsClaimFocus: () => '', sessionsStoreGet: () => '',
    sessionsSelectedSession: () => null, sessionsSelectionGoneText: () => '', sessionsUndeliveredToasts: () => [],
    showToast() {}, dashboardClearInterval() {}, SESSIONS_SELECTED_KEY: 'k', sessionsIsEnabled: () => true,
    sessionsApplyNavLive() {},
  };
  const body = 'let _sessionsData = { sessions: [] }, _sessionsLoaded = true, _sessionsSelected = "", _sessionsRole = "r";\n' +
    html.slice(a, b) + '\nreturn { loadSessions, data: () => _sessionsData };';
  const api = new Function('window', 'renderSessions', ...Object.keys(stubs), body)({}, () => rendered.push(api.data().sessions[0].status), ...Object.values(stubs));
  const reply = (status) => ({ ok: true, json: async () => ({ enabled: true, sessions: [{ id: 'a', status }] }) });
  return { api, rendered, pending, reply };
}

test('an older session list response that lands after a newer one is dropped', async () => {
  const { api, rendered, pending, reply } = loadSessionsHarness();
  const first = api.loadSessions();
  const second = api.loadSessions();
  pending[1].resolve(reply('running'));
  await second;
  pending[0].resolve(reply('preparing'));
  await first;
  assert.strictEqual(api.data().sessions[0].status, 'running', 'the newer response wins');
  assert.deepStrictEqual(rendered, ['running'], 'the stale response is not rendered');
});

test('a slow session list response is applied while a newer request is still in flight', async () => {
  // Polls start a new request every 2s/5s; when every response outlasts the
  // interval, each one must still land or the list never updates.
  const { api, rendered, pending, reply } = loadSessionsHarness();
  const first = api.loadSessions();
  const second = api.loadSessions();
  pending[0].resolve(reply('preparing'));
  await first;
  assert.deepStrictEqual(rendered, ['preparing'], 'the older response lands while nothing newer has');
  pending[1].resolve(reply('running'));
  await second;
  assert.deepStrictEqual(rendered, ['preparing', 'running'], 'the newer response then lands over it');
});

test('a stale session list error after a newer response is ignored', async () => {
  const { api, rendered, pending, reply } = loadSessionsHarness();
  const first = api.loadSessions();
  const second = api.loadSessions();
  pending[1].resolve(reply('running'));
  await second;
  pending[0].reject(new Error('network'));
  await first;
  assert.strictEqual(api.data().sessions[0].status, 'running', 'the stale error leaves the newer data');
  assert.deepStrictEqual(rendered, ['running']);
});
