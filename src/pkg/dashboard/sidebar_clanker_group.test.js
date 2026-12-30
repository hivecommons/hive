// The left menu's Clanker rows are one line per PERSON + ROLE: a contributor
// running several instances of the same role — relay sockets, presence
// heartbeats, or a mix — must not repeat the same row N times. The row keeps
// the single-instance markup and classes, adds a "×N" suffix only for a
// group, names every instance id in its hover oldest first, and never becomes
// an activation target. "All agents (n)" keeps its existing instance-count
// semantics.
//
// Executes the shipped ocUpdateSidebarAgents from the generated dashboard
// bundle against a tiny fake DOM; no browser or Go process is started.
const { test } = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');

// The dashboard's preference helper as shipped (js/dashboard-prefs.js), over
// the given storage: the agent tree keeps its folds through it.
const PREFS_SRC = fs.readFileSync(path.join(__dirname, 'static-src', 'js', 'dashboard-prefs.js'), 'utf8');
function prefsOn(storage) {
  return new Function('window', PREFS_SRC + '\nreturn hivePrefs;')({ localStorage: storage, sessionStorage: storage });
}
const source = fs.readFileSync(path.join(__dirname, 'static-src', 'js', 'sidebar.js'), 'utf8');

function extractFunction(text, name) {
  const start = text.indexOf('function ' + name + '(');
  assert.notEqual(start, -1, `${name} function exists`);
  const brace = text.indexOf('{', start);
  let depth = 0;
  for (let i = brace; i < text.length; i++) {
    const ch = text[i];
    if (ch === '{') depth++;
    if (ch === '}') depth--;
    if (depth === 0) return text.slice(start, i + 1);
  }
  throw new Error(`unterminated ${name}`);
}

// The "All agents" tree helpers (#27652) the shipped ocUpdateSidebarAgents
// builds its sections with: one marked block of constants and functions.
function agentTreeHelpers(text) {
  const m = text.match(/\/\/ agent tree helpers begin\n([\s\S]*?)\/\/ agent tree helpers end/);
  assert.ok(m, 'agent tree helpers not found');
  return m[1];
}

function esc(s) {
  return String(s == null ? '' : s).replace(/[&<>"']/g, c => (
    { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]
  ));
}

// Renders the section for a clanker roster and returns the tree HTML plus the
// "(n)" counts the sections wrote. `clankerAgents` is what the fast path
// assigns to window._lastClankerAgents; `options.status` is a full status
// payload (the shape refresh.js renders), and `options.snapshotOnly` leaves
// the fast-path globals unset so the sidebar has to read the snapshot.
function render(clankerAgents, options) {
  options = options || {};
  const els = {};
  const el = id => (els[id] || (els[id] = {
    id, innerHTML: '', textContent: '', dataset: {},
    classList: { add() {}, remove() {}, toggle() {}, contains() { return false; } },
    querySelectorAll() { return []; },
  }));
  const win = { _lastAgents: [] };
  if (clankerAgents !== undefined) win._lastClankerAgents = clankerAgents;
  if (options.status) win._lastStatus = options.status;
  // The sidebar's owner-only actions read the viewer's role the same way the
  // compliance and knowledge surfaces do.
  if (options.role) win._hiveRole = options.role;
  if (!options.snapshotOnly) {
    // A full status render assigns the payload's own lists to the fast-path
    // globals, exactly as refresh.js does; absent that, the empty list is what
    // an older spoke sends.
    win._lastDoctors = options.doctors
      || (options.status && options.status.doctors)
      || [];
  }
  const ctx = {
    window: win,
    document: { getElementById: id => el(id) },
    localStorage: { getItem(k) { return k === 'hive-sidebar-collapsed' && options.collapsed ? JSON.stringify(options.collapsed) : null; }, setItem() {} },
    hivePrefs: prefsOn({ getItem(k) { return k === 'hive-sidebar-collapsed' && options.collapsed ? JSON.stringify(options.collapsed) : null; }, setItem() {} }),
    esc,
    escapeHtml: esc,
    safeJsonParse: (s, d) => { try { return JSON.parse(s); } catch (e) { return d; } },
    _sidebarAgents: () => [],
    _sidebarBuildGroups: () => [{ name: null, agents: [] }],
    agentQueueEffectRenderChips() {},
    agentQueueEffectApplyFilter() {},
    _sidebarAttachDragHandlers() {},
    ocRefreshDrainState() {},
    ocShowDoctorDetail() {},
    navGroupsRefresh() {},
    // avatarImg/ghAvatarURL are present so the login face path is exercised,
    // but the markup is irrelevant to these assertions.
    avatarImg: () => '<img class="oc-avatar">',
    ghAvatarURL: login => 'https://avatars.example/' + login,
    // Drain mode markers (hivecommons/hive#26131) format the deadline with
    // the dashboard's own formatter; a fixed stand-in keeps the test
    // independent of the runner's time zone.
    formatDashboardDateTime: (d, opts, iso) => 'HH:MM<' + iso + '>',
    isNaN,
    Date,
  };
  ctx.window.document = ctx.document;
  vm.runInNewContext([
    'let _drainRowsDrained = false;',
    extractFunction(html, 'agentDrainPaused'),
    extractFunction(html, 'drainPauseReason'),
    extractFunction(html, 'drainPauseUntilText'),
    extractFunction(html, 'drainPauseLabel'),
    extractFunction(html, 'drainPauseMarkerHTML'),
    extractFunction(html, 'roleCadenceFor'),
    extractFunction(html, 'roleCadenceTimeText'),
    extractFunction(html, 'roleCadenceState'),
    extractFunction(html, 'roleCadenceLabel'),
    extractFunction(html, 'roleCadenceTip'),
    extractFunction(html, 'roleCadenceMarkerHTML'),
    extractFunction(html, 'roleLastTurnText'),
    extractFunction(html, 'roleLastTurnHTML'),
    extractFunction(html, 'roleLastTurnItems'),
    extractFunction(html, 'roleLastTurnItemsHTML'),
    extractFunction(html, '_clankerTurnFocus'),
    extractFunction(html, 'clankerRosterAge'),
    'function clankerRosterNowMs() { return Date.parse("2026-12-22T15:20:00Z"); }',
    'const _clankerRoster = {};',
    extractFunction(html, '_clankerRowStateWord'),
    extractFunction(html, '_clankerGroupStateText'),
    extractFunction(html, '_clankerGroupStateHTML'),
    extractFunction(html, '_sidebarRoleCadences'),
    extractFunction(html, '_clankerGroupKey'),
    extractFunction(html, '_clankerSinceMs'),
    extractFunction(html, '_clankerRowGroups'),
    extractFunction(html, '_clankerItemsText'),
    extractFunction(html, '_sidebarClankerAgents'),
    extractFunction(html, '_sidebarClankerTaskAgents'),
    agentTreeHelpers(html),
    extractFunction(html, '_sidebarUnregisteredClankerRoles'),
    extractFunction(html, '_clankerPersistKey'),
    extractFunction(html, '_clankerDomKey'),
    extractFunction(html, '_clankerSafeURL'),
    extractFunction(html, '_clankerActiveItemURL'),
    extractFunction(html, '_clankerActiveItemHTML'),
    extractFunction(html, '_clankerInstanceHTML'),
    extractFunction(html, '_sidebarDoctors'),
    extractFunction(html, '_doctorKey'),
    // The rows' 24-hour scale sparklines (#28700): the shipped
    // ocUpdateSidebarAgents paints them after the rows are patched, so
    // their constants and helpers ride along. The harness never answers
    // the history poll, so the paint pass stays a no-op here.
    'const CLANKER_SCALE_WINDOW_MS = 24 * 60 * 60 * 1000;',
    'const CLANKER_SPARK_W = 56;',
    'const CLANKER_SPARK_H = 14;',
    'const _clankerScale = { groups: null, version: 0, inFlight: false };',
    extractFunction(html, 'clankerScaleKey'),
    extractFunction(html, 'clankerSparklineSteps'),
    extractFunction(html, 'clankerSparklineSVG'),
    extractFunction(html, 'clankerSparklineTitle'),
    extractFunction(html, 'ocPaintClankerSparklines'),
    extractFunction(html, 'ocUpdateSidebarAgents'),
    extractFunction(html, 'ocUpdateSidebarDoctors'),
    'const OC_NAV_AVATAR_PX = 18;',
    'const _doctorOpen = new Set();',
    'ocUpdateSidebarAgents();',
    'ocUpdateSidebarDoctors();',
  ].join('\n'), ctx);
  return {
    body: els['oc-agent-tree'].innerHTML,
    count: els['oc-agent-tree-count'].textContent,
    doctors: els['oc-doctor-tree'].innerHTML,
    doctorsCount: els['oc-doctor-tree-count'].textContent,
  };
}

function rows(body) {
  // A hover may carry literal newlines, so rows are delimited by their end,
  // not by line breaks. A row ends at its last badge: the runner badge, or
  // the not-authorized lock pill when a row carries one.
  return body.match(/<button type="button" class="oc-nav-item oc-clanker-agent oc-clanker-group-header[^"]*"[\s\S]*?(?:ClankeR|external|🔒 [^<]*)<\/span><\/button>/g) || [];
}

function titleOf(row) {
  const m = / title="([^"]*)"/.exec(row);
  assert.ok(m, 'row carries a title: ' + row);
  return m[1].replace(/&quot;/g, '"').replace(/&#39;/g, "'").replace(/&amp;/g, '&');
}

// A relay instance as /api/status reports it. `since` is RFC3339.
function clanker(login, role, id, since, extra) {
  return Object.assign({ login, role, contributorId: id, since, admitted: true }, extra || {});
}

// An external presence row exactly as the wire carries it: FrontendClankerAgent
// has no omitempty on Admitted and the presence builder never sets it, so every
// heartbeat arrives with admitted:false.
function presence(login, role, instance, since, items) {
  return { login, role, transport: 'external', instance, since, admitted: false, items: items || [] };
}

// A doctor as the status payload's `doctors` list reports it (FrontendDoctor:
// login, role, since — no contributorId).
function doctor(login, since) {
  return { login, role: 'hive-doctor', since };
}

test('seven instances of one role collapse to one row with a ×7 suffix', () => {
  const seven = [1, 2, 3, 4, 5, 6, 7].map(i => clanker('clubanderson', 'scanner', 'c-0' + i, `2026-12-1${i}T00:00:00Z`));
  const { body, count } = render(seven.concat([clanker('kellyaa', 'scanner', 'c-k1', '2026-12-10T00:00:00Z')]));
  const lines = rows(body);
  assert.equal(lines.length, 2, 'one line per person+role: ' + body);
  assert.match(lines[0], /×7/, 'the clubanderson group carries the instance count');
  assert.match(lines[0], /@clubanderson/);
  assert.match(lines[1], /@kellyaa/);
  assert.doesNotMatch(lines[1], /×/, 'a single instance has no count suffix');
  assert.match(lines[1], /ClankeR<\/span><\/button>$/, 'the ClankeR badge stays the last element');
  // The section count is unchanged: it counts instances, not groups.
  assert.equal(count, '(8)', 'All agents (n) keeps counting represented instances');
});

test('the grouped hover lists every member relay id, oldest first', () => {
  // Deliberately out of order; the sort is by connection time, not position.
  const instances = [
    clanker('clubanderson', 'scanner', 'c-late', '2026-12-17T10:00:00Z'),
    clanker('clubanderson', 'scanner', 'c-first', '2026-12-10T08:00:00Z'),
    clanker('clubanderson', 'scanner', 'c-mid', '2026-12-14T12:00:00Z'),
  ];
  const [row] = rows(render(instances).body);
  const title = titleOf(row);
  assert.match(title, /^scanner is running in clubanderson's ClankeR/);
  assert.ok(title.includes('c-first, c-mid, c-late'), 'oldest first: ' + title);
  assert.match(title, /3 instances, oldest first:/);
});

test('a missing since does not lose its relay id or break the row', () => {
  const instances = [
    clanker('clubanderson', 'scanner', 'c-new', '2026-12-17T10:00:00Z'),
    { login: 'clubanderson', role: 'scanner', contributorId: 'c-no-since', admitted: true },
    { login: 'clubanderson', role: 'scanner', admitted: true },
  ];
  const [row] = rows(render(instances).body);
  const title = titleOf(row);
  assert.match(title, /3 instances, oldest first:/);
  assert.ok(title.includes('c-new, c-no-since, (relay id unavailable)'), title);
});

test('a single instance keeps the row identity attributes and classes', () => {
  const { body } = render([clanker('kellyaa', 'scanner', 'c-k1', '2026-12-10T00:00:00Z')]);
  const [row] = rows(body);
  assert.match(row, /class="oc-nav-item oc-clanker-agent oc-clanker-group-header collapsed"/);
  assert.match(row, /data-clanker-agent="scanner:kellyaa"/);
  assert.match(row, /data-clanker-contributor="c-k1"/);
  assert.match(row, /class="oc-clanker-owner">@kellyaa</);
  assert.match(row, /class="oc-runner-badge" role="img" aria-label="Runs in a ClankeR">ClankeR</);
  assert.doesNotMatch(row, /oc-clanker-count/, 'no count suffix for one instance');
  assert.doesNotMatch(row, /data-clanker-count/);
  const title = titleOf(row);
  assert.match(title, /\(c-k1\)/, 'the single relay id stays in the hover');
  assert.doesNotMatch(title, /instances, oldest first/);
});

test('different logins and roles group independently', () => {
  const roster = [
    clanker('alice', 'scanner', 'c-a1', '2026-12-10T00:00:00Z'),
    clanker('alice', 'scanner', 'c-a2', '2026-12-11T00:00:00Z'),
    clanker('alice', 'reviewer', 'c-a3', '2026-12-12T00:00:00Z'),
    clanker('bob', 'scanner', 'c-b1', '2026-12-13T00:00:00Z'),
  ];
  const { body, count } = render(roster);
  const lines = rows(body);
  assert.equal(lines.length, 3);
  assert.match(lines[0], /data-clanker-agent="scanner:alice"/);
  assert.match(lines[0], /×2/);
  assert.match(lines[1], /data-clanker-agent="reviewer:alice"/);
  assert.doesNotMatch(lines[1], /×/);
  assert.match(lines[2], /data-clanker-agent="scanner:bob"/);
  assert.equal(count, '(4)');
});

test('a grouped row only toggles its own panel', () => {
  const [row] = rows(render([
    clanker('clubanderson', 'scanner', 'c-1', '2026-12-10T00:00:00Z'),
    clanker('clubanderson', 'scanner', 'c-2', '2026-12-11T00:00:00Z'),
  ]).body);
  assert.deepEqual(row.match(/data-action="[^"]*"/g), ['data-action="ocToggleClankerInstances"'],
    'the only action is the disclosure, never one broadened to every instance');
  assert.match(row, /aria-expanded="false"/, 'starts collapsed');
  assert.match(row, /aria-controls="oc-clanker-instances-scanner-clubanderson"/, 'names its own panel');
  assert.doesNotMatch(row, /role="button"|tabindex=/, 'a native button needs neither');
});

test('malformed entries render without throwing', () => {
  const { body } = render([{}, { login: 'carol' }, { role: 'scanner' }, null]);
  // Missing login+role fold into one safe group; the named partials stay rows.
  const lines = rows(body);
  assert.ok(lines.length >= 1 && lines.length <= 3, 'no crash, bounded rows: ' + body);
  assert.ok(body.includes('ClankeR'));
});

// The bug behind hivecommons/hive#25349/#25356: the rows rode ONLY the fast
// agent-status frame, so after a reload the menu showed an empty section
// while the hive was running relays. The full status payload now carries the
// same lists, and a status render must fill the section from it.
test('a full status render fills the section from the payload clankerAgents', () => {
  const payload = {
    clankerAgents: [
      clanker('clubanderson', 'scanner', 'c-01', '2026-12-11T00:00:00Z'),
      clanker('clubanderson', 'scanner', 'c-02', '2026-12-12T00:00:00Z'),
      clanker('kellyaa', 'scanner', 'c-k1', '2026-12-10T00:00:00Z'),
    ],
    doctors: [],
  };
  // refresh.js copies the payload's lists onto the globals the fast path uses.
  const { body, count } = render(payload.clankerAgents, { status: payload });
  const lines = rows(body);
  assert.equal(lines.length, 2, 'grouping still applies to the payload list: ' + body);
  assert.match(lines[0], /×2/);
  assert.equal(count, '(3)');
});

test('a status snapshot alone fills the section when the fast path never ran', () => {
  // No window._lastClankerAgents at all: the page loaded, the agent-status
  // stream stayed quiet, and only the status payload arrived.
  const payload = {
    clankerAgents: [
      clanker('clubanderson', 'scanner', 'c-01', '2026-12-11T00:00:00Z'),
      clanker('clubanderson', 'scanner', 'c-02', '2026-12-12T00:00:00Z'),
    ],
    doctors: [],
  };
  const { body, count } = render(undefined, { status: payload, snapshotOnly: true });
  const lines = rows(body);
  assert.equal(lines.length, 1, 'the snapshot list groups the same way: ' + body);
  assert.match(lines[0], /×2/);
  assert.match(lines[0], /@clubanderson/);
  assert.equal(count, '(2)');
});

test('an explicit empty list wins over a stale snapshot', () => {
  // The newest render said "no relays"; the older snapshot must not resurrect
  // rows the server already cleared.
  const payload = { clankerAgents: [clanker('clubanderson', 'scanner', 'c-01', '2026-12-11T00:00:00Z')], doctors: [] };
  const { body, count } = render([], { status: payload });
  assert.equal(rows(body).length, 0, 'empty explicit list clears the rows: ' + body);
  assert.equal(count, '(0)');
});

test('doctors from the status payload are counted separately and not duplicated', () => {
  const payload = {
    // A doctor is also a live Clanker run, so the payload lists it in both.
    clankerAgents: [
      clanker('clubanderson', 'scanner', 'c-01', '2026-12-11T00:00:00Z'),
      clanker('kellyaa', 'hive-doctor', 'c-k1', '2026-12-10T00:00:00Z'),
    ],
    doctors: [doctor('kellyaa', '2026-12-10T00:00:00Z')],
  };
  const { body, count, doctors, doctorsCount } = render(undefined, { status: payload, snapshotOnly: true });
  assert.equal(doctorsCount, '(1)', 'Doctors (n) counts the payload doctors');
  assert.match(doctors, /data-doctor="kellyaa"/);
  const lines = rows(body);
  assert.equal(lines.length, 1, 'the doctor is not repeated among All agents: ' + body);
  assert.match(lines[0], /@clubanderson/);
  assert.doesNotMatch(body, /@kellyaa/);
  assert.equal(count, '(1)', 'All agents excludes the doctor row');
});

test('the shipped source and the generated bundle carry the same helpers', () => {
  for (const name of ['_clankerGroupKey', '_clankerSinceMs', '_clankerRowGroups', '_clankerItemsText', '_sidebarUnregisteredClankerRoles']) {
    assert.equal(extractFunction(html, name), extractFunction(source, name), `${name} is in sync`);
  }
});

// The operator's grouping rule: ONE top-level row per person+role across
// BOTH transports. A five-worker reviewer farm used to render five separate
// "reviewer @login" rows, each expanding to a single instance, while relay
// instances of the same role grouped into one "×N" row. Presence-heartbeat
// instances are now child rows of the same single parent, counted like relay
// instances.
test('multiple external reviewer instances collapse into one parent row', () => {
  const roster = [
    { login: 'clubanderson', role: 'reviewer', transport: 'external', instance: 'worker-1', since: '2026-12-19T00:00:00Z', items: [{ repo: 'acme/widgets', number: 42, kind: 'review' }] },
    { login: 'clubanderson', role: 'reviewer', transport: 'external', instance: 'worker-2', since: '2026-12-19T00:01:00Z', items: [{ repo: 'acme/widgets', number: 43, kind: 'review' }] },
  ];
  const { body, count } = render(roster);
  const lines = rows(body);
  assert.equal(lines.length, 1, 'one parent row per role+login across presence workers: ' + body);
  assert.match(lines[0], /data-clanker-agent="reviewer:clubanderson"/);
  assert.match(lines[0], /data-clanker-transport="external"/);
  assert.match(lines[0], /×2/, 'the parent carries the live instance count');
  assert.match(lines[0], /aria-label="External worker \(presence heartbeat\)"/);
  assert.match(body, /aria-controls="oc-clanker-instances-reviewer-clubanderson"/, 'one panel holds the whole group');
  // The workers are the group's child rows, each keeping its own items.
  const instances = body.match(/<div class="oc-clanker-instance">[\s\S]*?<\/div>/g) || [];
  assert.equal(instances.length, 2, 'one child row per instance: ' + body);
  assert.match(instances[0], />worker-1</);
  assert.match(instances[1], />worker-2</);
  assert.match(body, /acme\/widgets#42 \(review\)/);
  assert.match(body, /acme\/widgets#43 \(review\)/);
  // The hover names every worker, oldest first, like a relay group.
  const title = titleOf(lines[0]);
  assert.match(title, /2 instances, oldest first: worker-1, worker-2/, 'hover: ' + title);
  assert.equal(count, '(2)', 'the count still counts represented instances');
});

// A person+role may mix transports: a relay socket and a presence heartbeat
// of the same pair are ONE parent row. The parent keeps the ClankeR badge
// (the heartbeat did not replace the relay); the external child carries its
// own transport marker so the mix stays honest.
test('relay and external instances of one person+role share a single parent row', () => {
  const roster = [
    // A relay row as the payload reports it: contributorId for the hover,
    // instanceId (contributor id + ordinal) for the child row.
    clanker('clubanderson', 'scanner', 'c-01', '2026-12-10T00:00:00Z', { instanceId: 'c-01-1' }),
    presence('clubanderson', 'scanner', 'worker-9', '2026-12-19T00:00:00Z'),
  ];
  const { body, count } = render(roster);
  const lines = rows(body);
  assert.equal(lines.length, 1, 'one parent row whatever the transport mix: ' + body);
  assert.match(lines[0], /data-clanker-transport="relay"/);
  assert.match(lines[0], /aria-label="Runs in a ClankeR">ClankeR</);
  assert.match(lines[0], /×2/);
  const instances = body.match(/<div class="oc-clanker-instance">[\s\S]*?<\/div>/g) || [];
  assert.equal(instances.length, 2, 'both instances are child rows: ' + body);
  assert.match(instances[0], />c-01-1</);
  assert.match(instances[1], />worker-9</);
  assert.match(instances[1], /<span class="oc-clanker-transport" title="Announced over the display-only presence channel/, 'the external child carries its own transport marker');
  const title = titleOf(lines[0]);
  assert.match(title, /1 of 2 instances are presence heartbeats, display only/, 'hover: ' + title);
  assert.match(title, /2 instances, oldest first: c-01, worker-9/);
  // The heartbeat's wire admitted:false is not a relay role claim: the
  // admitted relay group must not gain the ordinary-claim caveat.
  assert.doesNotMatch(title, /ordinary relay role claim|ordinary role claims/, 'a heartbeat must not un-admit the group: ' + title);
  assert.equal(count, '(2)');
});

// Before grouping, an external row persisted its expanded state per instance
// (clanker:role:login:instance). An upgrade must not silently collapse a row
// the operator had opened; a choice saved under the group key wins.
test('a legacy per-instance expanded key keeps the grouped row expanded', () => {
  const roster = [
    presence('clubanderson', 'reviewer', 'worker-1', '2026-12-19T00:00:00Z'),
    presence('clubanderson', 'reviewer', 'worker-2', '2026-12-19T00:01:00Z'),
  ];
  const legacy = render(roster, { collapsed: { 'clanker:reviewer:clubanderson:worker-2': false } });
  assert.doesNotMatch(rows(legacy.body)[0], /oc-clanker-group-header collapsed/, 'legacy expanded key opens the group: ' + legacy.body);
  const explicit = render(roster, { collapsed: { 'clanker:reviewer:clubanderson:worker-2': false, 'clanker:reviewer:clubanderson': true } });
  assert.match(rows(explicit.body)[0], /oc-clanker-group-header collapsed/, 'the group key wins over a legacy key: ' + explicit.body);
  const none = render(roster);
  assert.match(rows(none.body)[0], /oc-clanker-group-header collapsed/, 'absent any key the group starts collapsed');
});

test('a granted role with no registered runner renders as a warning row, not an agent', () => {
  const payload = {
    clankerAgents: [],
    unregisteredClankerRoles: [
      { role: 'ci-maintainer', grantedLogins: ['alice'], reason: 'granted to a contributor but no live relay and no presence heartbeat is registered for this role' },
    ],
  };
  const { body, count } = render([], { status: payload });
  assert.match(body, /data-clanker-unregistered="ci-maintainer"/);
  assert.match(body, /no runner registered/);
  assert.equal(count, '(0)', 'a warning row is not an agent');
});

// The operator's layout requirement: inside an expanded group, one instance
// is ONE line — its id and the item it holds (or "idle") sit together, e.g.
// "c-2b86ea8084e7-1 · acme/widgets#42 working" / "c-…-2 · idle" — instead of
// the id on its own header row with each item stacked below it.
test('an instance row keeps its id and its active items on one line', () => {
  const roster = [
    { login: 'clubanderson', role: 'reviewer', transport: 'external', instance: 'worker-1', since: '2026-12-19T00:00:00Z', items: [{ repo: 'acme/widgets', number: 42, kind: 'review', state: 'working' }] },
    { login: 'clubanderson', role: 'reviewer', transport: 'external', instance: 'worker-2', since: '2026-12-19T00:00:00Z', items: [] },
  ];
  const { body } = render(roster);
  const instances = body.match(/<div class="oc-clanker-instance">[\s\S]*?<\/div>/g) || [];
  assert.equal(instances.length, 2, 'one row per instance: ' + body);
  assert.doesNotMatch(body, /oc-clanker-instance-head/, 'the id is not on its own header row');
  const [working, idle] = instances;
  // id, then the middot separator, then the item — all inside the one row.
  // The separator search starts at the id TEXT: the id's title attribute
  // carries its own middot ("worker-1 · connected …") before the text.
  const idAt = working.indexOf('>worker-1<');
  const sepAt = working.indexOf('·', idAt);
  const itemAt = working.indexOf('acme/widgets#42');
  assert.ok(idAt !== -1 && sepAt !== -1 && itemAt !== -1, 'the working row carries id, separator and item: ' + working);
  assert.ok(idAt < sepAt && sepAt < itemAt, 'id, separator and item are in order on one line: ' + working);
  assert.ok(working.indexOf('</div>') === working.length - 6, 'no nested block rows inside the instance: ' + working);
  assert.match(working, /<span class="oc-clanker-item-state">working<\/span>/, 'the state word rides the same line');
  assert.match(idle, />worker-2</);
  assert.match(idle, /<span class="oc-clanker-idle">idle<\/span>/, 'an idle instance says idle on the same line');
  const idleIdAt = idle.indexOf('>worker-2<');
  assert.ok(idle.indexOf('·', idleIdAt) > idleIdAt, 'the idle marker follows the separator');
});

// Every item a runner reports is listed under that runner, whatever the
// role/kind pairing: remediation is not only a reviewer's work and review is
// not only a scanner's. The panel never filters by item kind or state, and it
// prints the runner's own state word, so a board chip and this row agree.
test('a scanner-role row lists a PR item with its remediating state', () => {
  const roster = [
    { login: 'alice', role: 'scanner', transport: 'external', instance: 'worker-1', since: '2026-12-21T00:00:00Z', items: [{ repo: 'hivecommons/hive', number: 25813, kind: 'pr', state: 'remediating' }] },
  ];
  const { body } = render(roster);
  assert.match(body, /scanner <span class="oc-clanker-owner">@alice<\/span>/, 'the group is the scanner-role worker: ' + body);
  assert.match(body, /hivecommons\/hive#25813/, 'the PR item is listed under it');
  assert.match(body, /<span class="oc-clanker-item-state">remediating<\/span>/, 'the state word is the runner\'s own');
  assert.doesNotMatch(body, /oc-clanker-idle/, 'a worker holding an item is not shown idle');
});

test('a reviewer-role row lists an issue item the same way', () => {
  const roster = [
    { login: 'bob', role: 'reviewer', transport: 'relay', instanceId: 'c-bob-1', since: '2026-12-21T00:00:00Z', items: [{ repo: 'hivecommons/forager', number: 155, kind: 'issue', state: 'working' }] },
  ];
  const { body } = render(roster);
  assert.match(body, /reviewer <span class="oc-clanker-owner">@bob<\/span>/, 'the group is the reviewer-role worker: ' + body);
  assert.match(body, /hivecommons\/forager#155/, 'the issue item is listed under it');
  assert.match(body, /<span class="oc-clanker-item-state">working<\/span>/);
});

test('a worker with no items still renders idle', () => {
  const roster = [
    { login: 'carol', role: 'scanner', transport: 'external', instance: 'worker-2', since: '2026-12-21T00:00:00Z', items: [] },
  ];
  const { body } = render(roster);
  assert.match(body, /<span class="oc-clanker-idle">idle<\/span>/, 'an unheld worker says idle: ' + body);
});

// ── Expandable left-menu rows (#25223) ────────────────────────────────────
// The six disclosure chevrons use the tree rows' chevron shape: the same ▼
// glyph at --fs-2xs with normal line height, the same rotation, and the
// glyph flush right in its button so it sits as close to the row's icon as
// the All agents / Hive Doctors arrow does to its label. Each row is still a
// native button with aria-expanded/aria-controls that toggles its own panel.
const NAV_EXPANDABLE = [
  ['inbox-section', 'Inbox folders'],
  ['calendar-section', 'upcoming meetings'],
  ['customers-section', 'customers'],
  ['sessions-section', 'Inception sessions'],
  ['repos-section', 'projects'],
  ['contributors-section', 'contributors'],
];

function navRowHTML(section) {
  const rows = html.match(/<div class="oc-nav-row">[\s\S]*?<\/div>/g) || [];
  return rows.find(r => r.includes(`data-arg0="${section}"`)) || '';
}

test('expandable nav rows: tree chevron glyph, size and rotation', () => {
  for (const [section, label] of NAV_EXPANDABLE) {
    const row = navRowHTML(section);
    assert.ok(row, `${section} row is in the bundle`);
    assert.match(row, /<button type="button" class="oc-nav-disclosure"[\s\S]*?><span class="oc-nav-disclosure-arrow" aria-hidden="true">▼<\/span><\/button>/,
      `${section} keeps a native disclosure button with the tree chevron glyph: ${row}`);
    assert.match(row, /aria-expanded="false"/, `${section} starts collapsed`);
    assert.match(row, new RegExp(`aria-controls="oc-nav-children-${section}"`), `${section} names its panel`);
    assert.match(row, new RegExp(`aria-label="Show ${label}"`), `${section} has an accessible name`);
  }
  // Parity with .oc-tree-arrow (agent-detail.css): same size token and line
  // box, and the same expanded/collapsed rotation convention.
  assert.match(html, /\.oc-tree-arrow \{ font-size: var\(--fs-2xs\);/, 'the tree chevron is sized from --fs-2xs');
  const arrowCSS = html.match(/\.oc-nav-disclosure-arrow \{[^}]*\}/);
  assert.ok(arrowCSS, 'the disclosure arrow has its own rule');
  assert.match(arrowCSS[0], /font-size: var\(--fs-2xs\);/, 'same glyph size as the tree chevron');
  assert.match(arrowCSS[0], /line-height: normal;/, 'same line box as the tree chevron');
  assert.match(arrowCSS[0], /transform: rotate\(-90deg\);/, 'collapsed points right, like the tree chevron');
  assert.match(html, /\.oc-nav-disclosure\[aria-expanded="true"\] \.oc-nav-disclosure-arrow \{ transform: none; \}/,
    'expanded points down, like the tree chevron');
  assert.match(html, /\.oc-nav-disclosure \{[^}]*justify-content: flex-end;/,
    'the arrow sits flush right so the gap to the icon is the tree rows\' gap');
});

// ── Contributors child list (#25223): active-only rows and avatar box ─────
// The left menu lists only contributors who are online inside the presence
// window or working an item right now; the rest sit behind View all. The
// avatar tile must also be the same box as a Customers row, with the picture
// filling it (the old inline 20px image could not grow with a density-scaled
// wrapper). These run the shipped source helpers against small fake globals.

function constValue(text, name) {
  const m = new RegExp('(?:var|let|const)\\s+' + name + '\\s*=\\s*([0-9]+)\\s*;').exec(text);
  assert.ok(m, `${name} is declared in the source`);
  return m[1];
}

function contributor(login, extra) {
  return Object.assign({
    github_username: login,
    contributor_id: 'c-' + login,
    online: false,
    active: false,
    active_tasks: [],
    total_tasks_completed: 0,
  }, extra || {});
}

// Renders ocNavContributorsRows with a roster and, when `options.pool` is
// given, a status payload carrying that contributorPool. `pool: null` means
// window._lastStatus exists but has no pool; omitting it leaves it unset.
function renderContributors(roster, options) {
  options = options || {};
  const context = {
    _cachedContributors: roster,
    _contributorsLoaded: true,
    window: Object.create(null),
    document: { getElementById() { return null; } },
    escapeHtml: esc,
    ghAvatarURL: login => 'https://avatars.example/' + login,
  };
  if (options.pool === null) context.window._lastStatus = {};
  else if (options.pool !== undefined) context.window._lastStatus = { contributorPool: options.pool };
  vm.runInNewContext([
    'const NAV_CHILD_LIMIT_DEFAULT = ' + constValue(source, 'NAV_CHILD_LIMIT_DEFAULT') + ';',
    'const NAV_CHILD_AVATAR_PX = ' + constValue(source, 'NAV_CHILD_AVATAR_PX') + ';',
    'const NAV_CHILD_AVATAR_FETCH_PX = ' + constValue(source, 'NAV_CHILD_AVATAR_FETCH_PX') + ';',
    extractFunction(source, 'ocNavChildText'),
    extractFunction(source, 'ocNavChildEmpty'),
    extractFunction(source, 'ocNavChildRow'),
    extractFunction(source, 'ocNavViewAllRow'),
    extractFunction(source, 'ocNavAvatarHtml'),
    extractFunction(source, 'ocNavContributorStats'),
    extractFunction(source, 'ocNavContributorActiveLogins'),
    extractFunction(source, 'ocNavContributorsRows'),
    'globalThis.__rows = ocNavContributorsRows();',
  ].join('\n'), context);
  return context.__rows;
}

function contributorRows(rendered) {
  return rendered.match(/<button type="button" class="oc-nav-child" /g) || [];
}

test('contributor avatars use the Customers row box and the image fills it', () => {
  const avatarRule = html.match(/\.oc-nav-child-avatar \{([^}]*)\}/);
  assert.ok(avatarRule, 'the contributor avatar has a rule');
  assert.match(avatarRule[1], /width: 1\.75rem;/, 'same width as .customers-avatar');
  assert.match(avatarRule[1], /height: 1\.75rem;/, 'same height as .customers-avatar');
  const imgRule = html.match(/\.oc-nav-child-avatar-img \{([^}]*)\}/);
  assert.ok(imgRule, 'the contributor avatar image has a rule');
  assert.match(imgRule[1], /position: absolute;/, 'the image is the fill layer');
  assert.match(imgRule[1], /inset: 0;/, 'no padding gap around the image');
  assert.match(imgRule[1], /width: 100%;/, 'image width follows the box');
  assert.match(imgRule[1], /height: 100%;/, 'image height follows the box');
  assert.match(imgRule[1], /object-fit: cover;/, 'image covers the tile');
  const customerRule = html.match(/\.customers-avatar \{([^}]*)\}/);
  assert.ok(customerRule, 'the Customers avatar rule is still present');
  assert.match(customerRule[1], /width: 1\.75rem; height: 1\.75rem;/, 'the shared size contract');

  const rendered = renderContributors([contributor('alice')], { pool: { online_logins: ['alice'] } });
  assert.match(rendered, /class="oc-nav-child-avatar"/);
  assert.match(rendered, /<img class="oc-nav-child-avatar-img" src="https:\/\/avatars\.example\/alice"[^>]*width="28" height="28"/);
  assert.doesNotMatch(rendered, /style="width:/, 'no inline px width that would beat the CSS fill');
});

test('only online or working contributors render in the menu', () => {
  const roster = [
    contributor('online1', { online: true }),
    contributor('working1'),
    contributor('idle1'),
    contributor('idle2'),
  ];
  const rendered = renderContributors(roster, {
    pool: {
      online_logins: ['online1'],
      working_by_login: { working1: 2 },
      presence_window: '15m',
    },
  });
  assert.match(rendered, /@online1/);
  assert.match(rendered, /@working1/);
  assert.doesNotMatch(rendered, /@idle1|@idle2/, 'idle contributors are behind View all');
  assert.equal(contributorRows(rendered).length, 2);
  assert.match(rendered, /View all contributors/, 'the hidden contributors stay reachable');
});

test('a missing pool falls back to the full roster', () => {
  const roster = [contributor('a'), contributor('b'), contributor('c')];
  for (const pool of [undefined, null]) {
    const rendered = renderContributors(roster, pool === undefined ? {} : { pool });
    assert.equal(contributorRows(rendered).length, 3, 'nothing is hidden without a pool');
    assert.match(rendered, /@a/);
    assert.match(rendered, /@b/);
    assert.match(rendered, /@c/);
    assert.doesNotMatch(rendered, /View all contributors/, 'no hidden rows, no link');
  }
});

test('the view-all link is present when anyone is hidden and targets the section', () => {
  const rendered = renderContributors(
    [contributor('active', { online: true }), contributor('idle')],
    { pool: { online_logins: ['active'] } });
  assert.equal(contributorRows(rendered).length, 1);
  const link = rendered.match(/<button[^>]*class="oc-nav-child oc-nav-children-viewall"[^>]*>/);
  assert.ok(link, 'the link renders');
  assert.match(link[0], /data-action="ocNavigate"/);
  assert.match(link[0], /data-arg0="contributors-section"/, 'navigates to the Contributors section');
  assert.match(rendered, />View all contributors</, 'clear accessible name');
});

test('the cap still applies to active rows and keeps the link', () => {
  const roster = [];
  for (let n = 0; n < 12; n++) roster.push(contributor('active' + String(n).padStart(2, '0'), { online: true }));
  const rendered = renderContributors(roster, { pool: { online_logins: roster.map(p => p.github_username) } });
  assert.equal(contributorRows(rendered).length, 8, 'the lazy-load cap is unchanged');
  assert.match(rendered, /View all contributors/);
});

test('an all-idle pool explains itself and still links to the full roster', () => {
  const rendered = renderContributors([contributor('idle1'), contributor('idle2')], {
    pool: { online_logins: [], working_by_login: {} },
  });
  assert.equal(contributorRows(rendered).length, 0);
  assert.match(rendered, /No contributors active right now\./);
  assert.match(rendered, /View all contributors/);
});

test('expandable nav rows: all six disclosures still expand and collapse', () => {
  const buttons = {};
  const panels = {};
  const renders = [];
  for (const [section, label] of NAV_EXPANDABLE) {
    const attrs = { 'aria-expanded': 'false', 'data-arg0': section, 'data-nav-label': label };
    buttons[section] = {
      title: '',
      getAttribute(k) { return Object.prototype.hasOwnProperty.call(attrs, k) ? attrs[k] : null; },
      setAttribute(k, v) { attrs[k] = String(v); },
    };
    panels[section] = {
      id: 'oc-nav-children-' + section,
      hidden: true,
      innerHTML: '',
      classList: {
        collapsed: true,
        toggle(name, on) { this.collapsed = !!on; },
      },
    };
  }
  const ctx = {
    document: { getElementById: id => panels[id.replace('oc-nav-children-', '')] || null },
    ocNavStartChildrenRefresh() {},
    ocNavRenderChildren(section) { renders.push(section); },
  };
  vm.runInNewContext([
    extractFunction(source, 'ocNavChildrenEl'),
    extractFunction(source, 'ocNavApplyDisclosure'),
    extractFunction(source, 'ocToggleNavSection'),
    'globalThis.__toggle = ocToggleNavSection;',
  ].join('\n'), ctx);

  for (const [section, label] of NAV_EXPANDABLE) {
    const btn = buttons[section];
    const panel = panels[section];
    ctx.__toggle(btn);
    assert.equal(btn.getAttribute('aria-expanded'), 'true', `${section} expands`);
    assert.equal(panel.hidden, false, `${section} reveals its panel`);
    assert.equal(panel.classList.collapsed, false, `${section} drops the collapsed class`);
    assert.equal(btn.getAttribute('aria-label'), `Hide ${label}`, `${section} renames to Hide`);
    assert.equal(btn.title, `Hide ${label}`, `${section} retitles to Hide`);
    assert.deepEqual(renders, [section], `${section} lazily renders its own children once`);

    ctx.__toggle(btn);
    assert.equal(btn.getAttribute('aria-expanded'), 'false', `${section} collapses`);
    assert.equal(panel.hidden, true, `${section} hides its panel`);
    assert.equal(panel.classList.collapsed, true, `${section} recloses`);
    assert.equal(btn.getAttribute('aria-label'), `Show ${label}`, `${section} renames back to Show`);
    assert.deepEqual(renders, [section], `${section} does not reload on collapse`);

    renders.length = 0;
  }
});

// ── Instance-row indent (#25611 follow-up) ─────────────────────────────────
// The operator's screenshot showed child instance rows flush with the panel
// edge, left of the role row's own text: the instances container's flat
// --sp-6 inset was smaller than the role row's content inset (8px margin +
// calc(12px + grip + gap) padding). The container now indents by the SAME
// nav tokens the role row uses, so the guide line begins under the parent's
// text and tracks any grip/gap change.
test('instance rows are indented under the role row they belong to', () => {
  const rule = html.match(/\.oc-clanker-instances \{([^}]*)\}/);
  assert.ok(rule, 'the instances container has a rule');
  assert.match(rule[1], /margin: var\(--sp-0\) 8px;/, 'mirrors the role row\'s 8px side margin');
  assert.match(rule[1], /padding: [^;]*calc\(var\(--oc-nav-item-pad-x\) \+ var\(--oc-nav-child-inset\)/,
    'the left inset is built from the role row\'s own nav tokens');
  const inst = html.match(/\.oc-clanker-instance \{([^}]*)\}/);
  assert.ok(inst, 'the instance row has a rule');
  assert.match(inst[1], /border-left: 1px solid var\(--border\);/, 'the guide line stays on the row');
  // And the DOM keeps the rows inside that container (grouped render above
  // already pins one child row per instance inside the panel).
  const { body } = render([presence('clubanderson', 'reviewer', 'worker-1', '2026-12-19T00:00:00Z')]);
  assert.match(body, /<div class="oc-clanker-instances[^"]*" id="oc-clanker-instances-reviewer-clubanderson"[^>]*><div class="oc-clanker-instance">/,
    'instance rows render inside the indented container');
});

// ── Live but not authorized ────────────────────────────────────────────────
// Three states per role/runner: authorized and live (normal), LIVE BUT NOT
// AUTHORIZED (a lock pill naming the missing gate, never the "no runner
// registered" warning, which means the opposite), and authorized with no
// runner (the warning, only when work or a configured floor justifies it).
function unauthorized(login, role, instance, reason, extra) {
  return Object.assign({
    login, role, transport: 'external', instance, since: '2026-12-19T00:00:00Z',
    admitted: false, items: [], notAuthorized: true, authorizationReason: reason,
  }, extra || {});
}

test('a live but not authorized runner carries a lock pill naming the gate', () => {
  const reason = 'contributor "clubanderson" has no grant to run agent role "reviewer" in a Clanker; add one to hub.clanker_agent_grants';
  const { body } = render([unauthorized('clubanderson', 'reviewer', 'worker-1', reason)]);
  const [row] = rows(body);
  assert.match(body, /data-clanker-unauthorized="reviewer:clubanderson"/, 'the group is marked');
  const pill = row.match(/<span class="oc-clanker-unauthorized"[^>]*>/);
  assert.ok(pill, 'the lock pill renders on the role row: ' + row);
  const quoted = esc(reason).replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
  assert.match(pill[0], new RegExp('title="' + quoted + '"'),
    'the pill hover carries the hub refusal verbatim');
  assert.match(row, />🔒 not authorized</, 'the pill text is its own state, not the runner warning');
  assert.doesNotMatch(row, /no runner registered/, 'never the unregistered warning');
  const title = titleOf(row);
  assert.match(title, /not authorized - the hub would refuse this role claim today/, 'the hover names the state');
  assert.ok(title.includes(reason), 'the hover names the missing gate');
  // The child instance keeps its own marker with the reason on hover.
  const instances = body.match(/<div class="oc-clanker-instance">[\s\S]*?<\/div>/g) || [];
  assert.match(instances[0], /<span class="oc-clanker-instance-unauth"[^>]*>not authorized<\/span>/, 'the instance row is marked');
  assert.match(instances[0], new RegExp('title="' + quoted + '"'), 'the instance marker carries the reason');
});

test('owner actions render for the owner only, and refresh from the hub', () => {
  const reason = 'agent role "reviewer" is not enabled for contributor delegation';
  const roster = [unauthorized('clubanderson', 'reviewer', 'worker-1', reason)];
  const owner = render(roster, { role: 'owner' }).body;
  const authRow = owner.match(/<div class="oc-clanker-auth-row">[\s\S]*?<\/span><\/div>/);
  assert.ok(authRow, 'the owner sees an action bar: ' + owner);
  assert.match(authRow[0], /data-action="ocClankerAuthorize" data-clanker-agent="reviewer:clubanderson"/, 'Authorize targets the pair');
  assert.match(authRow[0], /data-action="ocClankerBlock" data-clanker-agent="reviewer:clubanderson"/, 'Block targets the pair');
  assert.match(authRow[0], new RegExp(esc(reason).replace(/[.*+?^${}()|[\]\\]/g, '\\$&')), 'the bar shows the reason inline');
  const viewer = render(roster).body;
  assert.match(viewer, /oc-clanker-unauthorized/, 'a non-owner still sees the state');
  assert.doesNotMatch(viewer, /ocClankerAuthorize|ocClankerBlock/, 'a non-owner gets no actions');
  // The click handlers exist in the shipped source and end in a hub refresh,
  // never an optimistic flip.
  for (const name of ['ocClankerRunnerAuthAction', 'ocClankerAuthorize', 'ocClankerBlock']) {
    assert.ok(source.includes('function ' + name + '('), name + ' is defined in sidebar.js');
  }
  const handler = source.match(/async function ocClankerRunnerAuthAction[\s\S]*?\n    \}/);
  assert.ok(handler, 'the handler is extractable');
  assert.match(handler[0], /\/api\/contribute\/clanker-grant/, 'it posts the grant endpoint');
  assert.match(handler[0], /refreshStatus\(\)/, 'it refreshes from the hub');
});

test('a mixed group counts its unauthorized instances without un-admitting the rest', () => {
  const reason = 'trust tier "newcomer" cannot claim agent role "scanner"';
  const roster = [
    clanker('clubanderson', 'scanner', 'c-01', '2026-12-10T00:00:00Z', { instanceId: 'c-01-1' }),
    unauthorized('clubanderson', 'scanner', 'worker-9', reason),
  ];
  const { body } = render(roster);
  const [row] = rows(body);
  assert.match(row, />🔒 1 not authorized</, 'the pill counts the refused instances');
  const instances = body.match(/<div class="oc-clanker-instance">[\s\S]*?<\/div>/g) || [];
  assert.equal(instances.length, 2, 'both instances stay child rows');
  assert.doesNotMatch(instances[0], /oc-clanker-instance-unauth/, 'the authorized relay child is not marked');
  assert.match(instances[1], /oc-clanker-instance-unauth/, 'the refused worker child is marked');
  const title = titleOf(row);
  assert.match(title, /1 of 2 instances are not authorized/, 'the hover keeps the count honest');
  assert.ok(title.includes(reason), 'the hover carries the refusal');
});

// Drain mode (hivecommons/hive#26131): a Clanker producer the hive is holding
// says so on its row, and stops saying so on the next render after the mark
// is gone. The mark is the server's pauseSource; nothing here guesses it from
// the role name.
test('a Clanker producer held by Drain mode shows the pause marker and until when', () => {
  const until = '2026-12-22T16:30:00Z';
  const roster = [
    { login: 'octocat', role: 'quality', transport: 'relay', instanceId: 'c-1-1', pauseSource: 'drain', pauseUntil: until },
    { login: 'octocat', role: 'quality', transport: 'relay', instanceId: 'c-1-2', pauseSource: 'drain', pauseUntil: until },
    { login: 'octocat', role: 'scanner', transport: 'relay', instanceId: 'c-1-1' },
  ];
  const out = render(roster, { status: { governor: { producer_hold: { engaged: true, until, reason: 'backlog at 400' } } } });
  const tree = out.body;
  const groups = tree.split('<div class="oc-clanker-group"').slice(1);
  const quality = groups.find(g => g.includes('data-clanker-agent="quality:octocat"'));
  const scanner = groups.find(g => g.includes('data-clanker-agent="scanner:octocat"'));
  assert.ok(quality && scanner, 'both groups render');
  assert.match(quality, /oc-clanker-group-header[^"]* drain-paused"/, 'the producer group row is drawn as drain-paused');
  assert.match(quality, /data-pause-source="drain"/, 'the producer row carries the pause marker');
  assert.ok(quality.includes('⏸'), 'the marker is a pause glyph');
  assert.ok(quality.includes('paused by drain until HH:MM&lt;' + until + '&gt; (backlog at 400)'),
    'the row says paused by drain, until when, and why');
  assert.equal((quality.match(/data-pause-source="drain"/g) || []).length, 1, 'one marker per person and role, not one per instance');

  assert.doesNotMatch(scanner, /data-pause-source="drain"/, 'a drainer is never marked');
  assert.doesNotMatch(scanner, /oc-clanker-group-header[^"]* drain-paused"/, 'a drainer row is not dimmed');
});

test('the Clanker drain marker clears on the next render once the mark is gone', () => {
  const held = render([{ login: 'octocat', role: 'quality', transport: 'relay', instanceId: 'c-1-1', pauseSource: 'drain' }]);
  assert.match(held.body, /data-pause-source="drain"/);
  assert.ok(held.body.includes('paused by drain until turned off'), 'a hold with no deadline says so');
  const released = render([{ login: 'octocat', role: 'quality', transport: 'relay', instanceId: 'c-1-1' }]);
  assert.doesNotMatch(released.body, /data-pause-source="drain"/, 'no marker without the mark');
  assert.doesNotMatch(released.body, /drain-paused/, 'no dimming without the mark');
});

// The governor's cadence of a Clanker-run role (hivecommons/hive#26195): a
// Clanker row shows the role's cadence, mode, next allowed time and why it is
// waiting, the way a hive agent row shows its cadence.
const CADENCE_WAITING = { role: 'quality', mode: 'busy', enforced: true, cadence: '30m', source: 'mode_cadence', due: false,
  refusal: 'governor_cadence', reason: 'the governor cadence for role quality in busy mode is 30m', next_allowed_at: '2026-12-22T15:30:00Z',
  last_turn: { turn_id: 'quality-1', started_at: '2026-12-22T15:00:00Z', status: 'running', issues_filed: 0, reported: true }, last_asked_at: '2026-12-22T15:10:00Z' };
const CADENCE_PAUSED = { role: 'strategist', mode: 'surge', enforced: true, cadence: 'pause', source: 'mode_policy', paused: true, due: false,
  refusal: 'governor_paused', reason: 'the governor pauses role strategist in surge mode', last_asked_at: '2026-12-22T15:10:00Z' };

test('a Clanker row shows its role cadence, mode, next allowed time and why it waits', () => {
  const roster = [
    { login: 'octocat', role: 'quality', transport: 'relay', instanceId: 'c-1-1' },
    { login: 'octocat', role: 'quality', transport: 'relay', instanceId: 'c-1-2' },
    { login: 'octocat', role: 'scanner', transport: 'relay', instanceId: 'c-1-1' },
  ];
  const out = render(roster, { status: { clankerRoleCadences: [CADENCE_WAITING] } });
  const groups = out.body.split('<div class="oc-clanker-group"').slice(1);
  const quality = groups.find(g => g.includes('data-clanker-agent="quality:octocat"'));
  const scanner = groups.find(g => g.includes('data-clanker-agent="scanner:octocat"'));
  assert.ok(quality && scanner, 'both groups render');
  assert.match(quality, /oc-clanker-group-header[^"]* has-role-cadence"/, 'the row makes room for the cadence line');
  assert.match(quality, /data-role-cadence="waiting"/);
  assert.match(quality, /data-cadence-wait="governor_cadence"/);
  assert.ok(quality.includes('30m (busy mode) · next HH:MM&lt;2026-12-22T15:30:00Z&gt;'), 'cadence, mode and next allowed time');
  assert.ok(quality.includes('Waiting: the governor cadence for role quality in busy mode is 30m'), 'the hover says why it waits');
  assert.ok(quality.includes('Last turn: started HH:MM&lt;2026-12-22T15:00:00Z&gt;'), 'the hover names the last turn');
  assert.equal((quality.match(/data-role-cadence=/g) || []).length, 1, 'one marker per person and role, not one per instance');

  assert.doesNotMatch(scanner, /data-role-cadence=/, 'a role with no cadence entry carries no marker');
  assert.doesNotMatch(scanner, /has-role-cadence/);
});

test('Drain mode wins over the cadence marker on a held Clanker row', () => {
  const out = render([{ login: 'octocat', role: 'quality', transport: 'relay', instanceId: 'c-1-1', pauseSource: 'drain' }],
    { status: { clankerRoleCadences: [CADENCE_WAITING] } });
  assert.match(out.body, /data-pause-source="drain"/);
  assert.doesNotMatch(out.body, /data-role-cadence=/, 'a drained row shows only the drain marker');
});

test('a role run as scheduled turns reads as scheduled, with its cadence, not as nobody running it', () => {
  const status = {
    clankerRoleCadences: [CADENCE_PAUSED],
    unregisteredClankerRoles: [
      { role: 'strategist', grantedLogins: ['octocat'], reason: 'no live relay and no presence heartbeat' },
      { role: 'outreach', grantedLogins: ['octocat'], reason: 'no live relay and no presence heartbeat' },
    ],
  };
  const out = render([], { status, snapshotOnly: true });
  const rows = out.body.split('data-clanker-unregistered="').slice(1);
  const strategist = rows.find(r => r.startsWith('strategist"'));
  const outreach = rows.find(r => r.startsWith('outreach"'));
  assert.ok(strategist && outreach, 'both roles are listed');
  assert.match(strategist, /data-clanker-scheduled="1"/);
  assert.ok(strategist.includes('scheduled turns'), 'a role the hive has heard from is scheduled');
  assert.doesNotMatch(strategist, /no runner registered/);
  assert.match(strategist, /data-role-cadence="paused"/);
  assert.ok(strategist.includes('paused by governor (surge mode)'), 'the row says the governor pauses it and in which mode');
  assert.ok(strategist.includes('Waiting: the governor pauses role strategist in surge mode'), 'the hover carries the reason');

  assert.ok(outreach.includes('no runner registered'), 'a role the hive never heard from is still a warning');
  assert.doesNotMatch(outreach, /data-clanker-scheduled|data-role-cadence=/);
});

// What the role line says the workers are doing.
function groupLine(body, key) {
  const group = body.split('<div class="oc-clanker-group"').slice(1).find(g => g.includes('data-clanker-agent="' + key + '"'));
  assert.ok(group, 'group ' + key);
  const m = /data-clanker-doing="([^"]*)"><span class="oc-agent-dot ([^"]*)"[^>]*><\/span><span class="oc-nav-role-cadence-text">([^<]*)</.exec(group);
  assert.ok(m, 'group carries a state line: ' + group);
  assert.equal(m[1], m[2], 'the dot agrees with the state');
  return { dot: m[2], text: m[3], group };
}
const DOING_SINCE = '2026-12-22T15:18:00Z';
const reviewing = (instance, number) => Object.assign(presence('octocat', 'reviewer', instance, DOING_SINCE,
  [{ repo: 'acme/widgets', number, kind: 'review', state: 'working', since: DOING_SINCE, url: 'https://github.com/acme/widgets/pull/' + number }]), { state: 'reviewing' });
const idling = (role, instance) => Object.assign(presence('octocat', role, instance, DOING_SINCE), { state: 'idle' });

test('the role line says what one worker does, and counts several by state', () => {
  const one = groupLine(render([reviewing('w1', 42)]).body, 'reviewer:octocat');
  assert.deepEqual([one.dot, one.text], ['running', 'reviewing widgets#42 · 2m']);
  assert.match(one.group, /<a class="oc-clanker-active-item" href="https:\/\/github.com\/acme\/widgets\/pull\/42"/);

  const many = groupLine(render([idling('reviewer', 'w0'), reviewing('w1', 1), reviewing('w2', 2),
    Object.assign(idling('reviewer', 'w3'), { state: 'claiming' }), idling('reviewer', 'w4'), idling('reviewer', 'w5')]).body, 'reviewer:octocat');
  assert.deepEqual([many.dot, many.text], ['running', '2 reviewing · 1 claiming · 3 idle']);

  const none = groupLine(render([idling('reviewer', 'w0')]).body, 'reviewer:octocat');
  assert.deepEqual([none.dot, none.text], ['idle', 'idle']);

  // A row from an older hub has no state word: its items say it.
  const older = groupLine(render([presence('octocat', 'scanner', 'a', DOING_SINCE), presence('octocat', 'scanner', 'b', DOING_SINCE, [{ repo: 'acme/widgets', number: 3 }])]).body, 'scanner:octocat');
  assert.equal(older.text, '1 working · 1 idle');
});

test('a scheduled producer turn is listed beside the idle long-lived worker, and the last turn under the role', () => {
  const run = instance => Object.assign(presence('octocat', 'architect', instance, DOING_SINCE,
    [{ kind: 'turn', state: 'producing', since: DOING_SINCE, source: 'turn' }]), { state: 'producing' });
  const status = { clankerRoleCadences: [{ role: 'architect', mode: 'idle', queue_effect: 'produces', enforced: true, cadence: '1h', refusal: 'governor_cadence',
    next_allowed_at: '2026-12-22T16:18:00Z', last_finished_turn: { turn_id: 'a-1', transport: 'one_shot', finished_at: '2026-12-22T14:30:00Z', status: 'ok', issues_filed: 1 } }] };
  const both = groupLine(render([idling('architect', 'long-lived'), run('clanker-produce-architect-1')], { status }).body, 'architect:octocat');
  assert.deepEqual([both.dot, both.text], ['running', '1 producing · 1 idle']);
  assert.ok(both.group.includes('1h (idle mode) · next HH:MM'), 'the governor mode does not read as an idle worker');
  assert.ok(both.group.includes('last turn HH:MM&lt;2026-12-22T14:30:00Z&gt;: filed 1 issue'));
  const row = both.group.split('<div class="oc-clanker-instance"').slice(1).find(r => r.includes('clanker-produce-architect-1'));
  assert.match(row, />scheduled run<\/span>/);
  assert.match(row, /<span class="oc-clanker-item-state">producing<\/span>/);
  assert.doesNotMatch(row, /oc-clanker-item-ref/, 'a turn is no item on a repository');

  const alone = groupLine(render([run('scheduled run')], { status }).body, 'architect:octocat');
  assert.equal(alone.text, 'producing · 2m');
  assert.equal((alone.group.match(/scheduled run<\/span>/g) || []).length, 1, 'an unnamed run is not labelled twice');
});

test('a turn names its focus and no placeholder, and the opened row links what the last one left', () => {
  const run = repo => Object.assign(presence('octocat', 'architect', 'run-1', DOING_SINCE, [{ repo, number: 0, kind: 'turn', state: 'producing', since: DOING_SINCE, source: 'turn' }]), { state: 'producing' });
  const status = { clankerRoleCadences: [{ role: 'architect', mode: 'busy', queue_effect: 'produces', cadence: '1h', last_finished_turn: {
    turn_id: 'a-1', transport: 'one_shot', finished_at: '2026-12-22T14:30:00Z', status: 'ok', issues_filed: 1,
    issues: [{ ref: 'acme/widgets#481', url: 'https://github.com/acme/widgets/issues/481' }], pulls: [{ ref: 'acme/widgets#484', url: 'javascript:alert(1)' }] } }] };
  const focused = groupLine(render([run('acme/widgets')], { status }).body, 'architect:octocat');
  assert.equal(focused.text, 'producing on widgets · 2m');
  assert.match(focused.group, /<span class="oc-clanker-item-state">producing on widgets<\/span>/);
  assert.ok(focused.group.includes('last turn HH:MM&lt;2026-12-22T14:30:00Z&gt;: filed 1 issue, opened 1 pull request\nacme/widgets#481\nacme/widgets#484'), 'the hover names them: ' + focused.group);
  assert.match(focused.group, /<a class="oc-clanker-active-item" href="https:\/\/github.com\/acme\/widgets\/issues\/481"/);
  assert.doesNotMatch(focused.group, /href="javascript/);

  // Neither an old worker that names nothing nor a lane turn's reserved name.
  for (const repo of ['', 'cadence:turn']) {
    const plain = groupLine(render([run(repo)]).body, 'architect:octocat');
    assert.equal(plain.text, 'producing · 2m');
    assert.doesNotMatch(plain.group, />item<|cadence:turn/);
  }
});

// The role name is the header: its own lines start under the name, past the
// arrow and the face, and its workers one step further in. Built from the nav
// tokens, so a change of one moves all three.
test('the lines under an agent start under its name, and the workers sit one step further in', () => {
  const rule = selector => {
    const at = html.indexOf('\n    ' + selector + ' {');
    assert.notEqual(at, -1, selector);
    return html.slice(at, html.indexOf('}', at));
  };
  assert.match(html, /--oc-nav-role-name: calc\(var\(--oc-nav-arrow-w\) \+ var\(--oc-nav-item-gap\) \+ var\(--oc-nav-face-w\) \+ var\(--sp-1\) \+ var\(--oc-nav-item-gap\)\);/);
  assert.match(html, /\.oc-clanker-group-header \{ --oc-nav-info-indent: var\(--oc-nav-role-name\); \}/);
  assert.match(html, /\.oc-nav-item\[data-agent-nav\] \{ --oc-nav-info-indent: calc\(var\(--oc-nav-dot-w\)/, 'the in-pod rows follow the same rule');
  for (const line of ['.oc-nav-role-cadence', '.oc-nav-drain-pause']) {
    assert.match(rule(line), /margin-left: var\(--oc-nav-info-indent, 0px\);/, line);
    assert.match(rule(line), /flex-basis: calc\(100% - var\(--oc-nav-info-indent, 0px\)\);/, line);
  }
  assert.match(rule('.oc-nav-role-cadence-text'), /white-space: normal;/, 'a long line wraps under its own start');
  assert.match(rule('.oc-clanker-instances'), /var\(--oc-nav-role-name\) \+ var\(--sp-4\)\)/, 'the workers are deeper than the lines');
});
