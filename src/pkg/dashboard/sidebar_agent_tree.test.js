// "All agents" as a tree (hivecommons/hive#27652): three folding sections
// (Hive agents, ClankeRs as agents, ClankeRs with tasks), a heading per
// person under the two ClankeR sections, counts on every heading, a saved
// fold state, no row markup for a folded person, and rows that stay in
// place from one poll to the next.
//
// Runs the shipped functions from the generated dashboard bundle against a
// small fake DOM; no browser or Go process is started.
const { test } = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');

// The dashboard's preference helper as shipped (js/dashboard-prefs.js), over
// the given storage: the tree keeps its folds through it.
const PREFS_SRC = fs.readFileSync(path.join(__dirname, 'static-src', 'js', 'dashboard-prefs.js'), 'utf8');
function prefsOn(storage) {
  return new Function('window', PREFS_SRC + '\nreturn hivePrefs;')({ localStorage: storage, sessionStorage: storage });
}

// Values built inside the vm context belong to another realm, so they are
// compared by value.
function sameValue(actual, expected, message) {
  assert.deepEqual(JSON.parse(JSON.stringify(actual)), expected, message);
}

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

// A localStorage that keeps what is written, so a fold survives a "reload"
// (a second page built on the same store).
function memoryStorage(initial) {
  const data = Object.assign({}, initial || {});
  return {
    data,
    getItem(k) { return Object.prototype.hasOwnProperty.call(data, k) ? data[k] : null; },
    setItem(k, v) { data[k] = String(v); },
  };
}

// The helper block alone, for the pure functions.
function helpers(storage) {
  storage = storage || memoryStorage();
  const ctx = {
    esc,
    localStorage: storage,
    hivePrefs: prefsOn(storage),
    safeJsonParse: (s, d) => { try { return JSON.parse(s); } catch (e) { return d; } },
    avatarImg: src => '<img class="oc-avatar" src="' + src + '">',
    ghAvatarURL: (login, px) => 'https://avatars.example/' + login + '?s=' + px,
  };
  vm.runInNewContext([
    'const OC_NAV_AVATAR_PX = 18;',
    agentTreeHelpers(html),
    'this.api = { agentTreeTaskRows, agentTreeUsers, agentTreeModel, agentTreeCountText, agentTreeNodeCollapsed,' +
    ' agentTreeSectionKey, agentTreeUserKey, agentTreeFoldsRead, agentTreeFoldSave, agentTreeSectionTip, agentTreeTotalTip,' +
    ' agentTreeUserNode, agentTreeSectionNode, agentTreeNodeHTML,' +
    ' foldOver: AGENT_TREE_USER_FOLD_OVER, storageKey: AGENT_TREE_FOLDS_STORAGE_KEY, legacyKey: AGENT_TREE_FOLDS_LEGACY_KEY, taskRole: CLANKER_TASK_ROLE, taskPersistKey: clankerTaskPersistKey, taskDomKey: clankerTaskDomKey, labels: AGENT_TREE_SECTION_LABELS };',
  ].join('\n'), ctx);
  return ctx.api;
}

// A fake DOM that is just enough for the patcher: elements made from a
// template, with ordered children. An element remembers the markup it was
// made from, so a test can tell a kept element from a rebuilt one.
function fakeDom() {
  let made = 0;
  class El {
    constructor(src) { this.src = src; this.serial = ++made; this.children = []; this.parent = null; this.dataset = {}; }
    get firstElementChild() { return this.children[0] || null; }
    get firstChild() { return this.children[0] || null; }
    get nextElementSibling() {
      if (!this.parent) return null;
      return this.parent.children[this.parent.children.indexOf(this) + 1] || null;
    }
    _detach(child) {
      if (child.parent) {
        const i = child.parent.children.indexOf(child);
        if (i !== -1) child.parent.children.splice(i, 1);
        child.parent = null;
      }
    }
    appendChild(child) { this._detach(child); child.parent = this; this.children.push(child); return child; }
    removeChild(child) { this._detach(child); return child; }
    insertBefore(child, ref) {
      this._detach(child);
      const at = ref ? this.children.indexOf(ref) : this.children.length;
      this.children.splice(at === -1 ? this.children.length : at, 0, child);
      child.parent = this;
      return child;
    }
    replaceChild(next, old) {
      this._detach(next);
      const at = this.children.indexOf(old);
      this.children[at] = next;
      next.parent = this;
      old.parent = null;
      return old;
    }
    contains() { return false; }
    querySelectorAll() { return []; }
    querySelector() { return null; }
    addEventListener(name) { (this.listeners || (this.listeners = [])).push(name); }
  }
  const document = {
    activeElement: null,
    body: {},
    createElement(tag) {
      assert.equal(tag, 'template');
      const tpl = { content: { firstElementChild: null } };
      Object.defineProperty(tpl, 'innerHTML', { set(h) { tpl.content.firstElementChild = new El(h); } });
      return tpl;
    },
  };
  return { El, document, made: () => made };
}

// Every element under el, depth first, with its patch key path.
function walk(el, prefix, out) {
  out = out || {};
  el.children.forEach(child => {
    const at = prefix ? prefix + '/' + child._ocKey : child._ocKey;
    out[at] = child;
    walk(child, at, out);
  });
  return out;
}

// The markup the fake elements stand for: a branch's own tag around its
// children, a leaf's markup as is.
function markup(el) {
  if (!el._ocBranch) return el.src;
  const close = el.src.lastIndexOf('</');
  return el.src.slice(0, close) + el.children.map(markup).join('') + el.src.slice(close);
}

const HARNESS_FUNCS = [
  'agentDrainPaused', 'drainPauseReason', 'drainPauseUntilText', 'drainPauseLabel', 'drainPauseMarkerHTML',
  'roleCadenceFor', 'roleCadenceTimeText', 'roleCadenceState', 'roleCadenceLabel', 'roleCadenceTip',
  'roleCadenceMarkerHTML', '_sidebarRoleCadences', '_clankerGroupKey', '_clankerSinceMs', '_clankerRowGroups',
  '_clankerItemsText', '_sidebarClankerAgents', '_sidebarClankerTaskAgents', '_sidebarUnregisteredClankerRoles',
  '_clankerPersistKey', '_clankerDomKey', '_clankerSafeURL', '_clankerActiveItemURL', '_clankerActiveItemHTML',
  '_clankerInstanceHTML', '_clankerItemMetaHTML', '_clankerInstanceMetaHTML', 'clankerRosterAge', 'clankerRosterNowMs',
  '_clankerRowStateWord', '_clankerGroupStateText', '_clankerGroupStateHTML', 'roleLastTurnText', 'roleLastTurnHTML', 'roleLastTurnItems', 'roleLastTurnItemsHTML', '_clankerTurnFocus',
  '_sidebarDoctors', 'agentQueueEffect', 'agentQueueEffectPaused', 'agentQueueEffectMatches',
  'ocUpdateSidebarAgents',
  // The rows' 24-hour scale sparklines (#28700): the shipped
  // ocUpdateSidebarAgents paints them after the rows are patched, so their
  // helpers ride along. The harness never answers the history poll, so the
  // paint pass stays a no-op here (clankerRosterAge is extracted above).
  'clankerScaleKey', 'clankerSparklineSteps', 'clankerSparklineSVG',
  'clankerSparklineTitle', 'ocPaintClankerSparklines',
];

// A page: the shipped renderer in one context. With options.dom the tree is
// a fake element the patcher works on; without it the tree only takes
// innerHTML, which is the whole-write path.
function page(options) {
  options = options || {};
  const storage = options.storage || memoryStorage();
  const dom = options.dom ? fakeDom() : null;
  const els = {};
  const el = id => (els[id] || (els[id] = {
    id, innerHTML: '', textContent: '', title: '', dataset: {},
    classList: { add() {}, remove() {}, toggle() {}, contains() { return false; } },
    querySelectorAll() { return []; },
  }));
  if (dom) els['oc-agent-tree'] = new dom.El('<div id="oc-agent-tree"></div>');
  const calls = { drag: 0 };
  const state = { filter: options.filter || '' };
  const win = { _lastAgents: [], _lastDoctors: [] };
  const document = dom ? dom.document : {};
  document.getElementById = id => el(id);
  const ctx = {
    window: win,
    document,
    localStorage: storage,
    hivePrefs: prefsOn(storage),
    esc,
    escapeHtml: esc,
    safeJsonParse: (s, d) => { try { return JSON.parse(s); } catch (e) { return d; } },
    _sidebarAgents: () => options.agents || [],
    _sidebarBuildGroups: agents => [{ name: null, agents: agents.map(a => a.name) }],
    _sidebarRenderAgent: a => '<a class="oc-nav-item" data-agent-nav="' + esc(a.name) + '">' + esc(a.name) + '</a>',
    agentQueueEffectRenderChips() {},
    agentQueueEffectApplyFilter() {},
    agentQueueEffectActiveFilter: () => state.filter,
    _sidebarAttachDragHandlers() { calls.drag++; },
    ocRefreshDrainState() {},
    ocUpdateSidebarDoctors() {},
    navGroupsRefresh() {},
    avatarImg: src => '<img class="oc-avatar" src="' + esc(src) + '">',
    ghAvatarURL: (login, px) => 'https://avatars.example/' + login + '?s=' + px,
    formatDashboardDateTime: (d, opts, iso) => 'HH:MM<' + iso + '>',
    isNaN,
    Date,
  };
  win.document = document;
  vm.runInNewContext([
    'let _drainRowsDrained = false;',
    'const OC_NAV_AVATAR_PX = 18;',
    'const CLANKER_ROSTER_HEAD_CHARS = 7;',
    'const CLANKER_ROSTER_STALE_AFTER_MS = 30000;',
    // No roster answer yet: the status channels are the source.
    'const _clankerRoster = { agents: null, taskAgents: null, generatedAtMs: 0, receivedAtMs: 0 };',
    'const QUEUE_EFFECTS = { produces: {}, resolves: {}, gates: {} };',
    "const QUEUE_EFFECT_ROLE_DEFAULTS = { architect: 'produces', scanner: 'resolves', reviewer: 'gates' };",
    'const CLANKER_SCALE_WINDOW_MS = 24 * 60 * 60 * 1000;',
    'const CLANKER_SPARK_W = 56;',
    'const CLANKER_SPARK_H = 14;',
    'const _clankerScale = { groups: null, version: 0, inFlight: false };',
    HARNESS_FUNCS.map(n => extractFunction(html, n)).join('\n'),
    agentTreeHelpers(html),
    'this.api = { render: ocUpdateSidebarAgents, toggle: ocToggleAgentTreeNode };',
  ].join('\n'), ctx);
  return {
    win, storage, calls, state, dom,
    render() { ctx.api.render(); return this; },
    toggle(key, expanded) {
      ctx.api.toggle({ dataset: { agentTreeNode: key }, getAttribute: n => (n === 'aria-expanded' ? String(!!expanded) : null) });
    },
    tree: () => els['oc-agent-tree'],
    body: () => (dom ? els['oc-agent-tree'].children.map(markup).join('') : els['oc-agent-tree'].innerHTML),
    count: () => els['oc-agent-tree-count'].textContent,
    countTip: () => els['oc-agent-tree-count'].title,
  };
}

function relay(login, role, n, extra) {
  return Object.assign({
    login, role, contributorId: 'c-' + login, instanceId: 'c-' + login + '-' + n,
    since: '2026-12-20T00:0' + (n % 10) + ':00Z', admitted: true, transport: 'relay', state: 'idle',
  }, extra || {});
}

// A task-driven session as the hub sends it: an empty role.
function session(login, n, extra) {
  return relay(login, '', n, Object.assign({ admitted: false }, extra || {}));
}

function many(count, make) {
  return Array.from({ length: count }, (_, i) => make(i + 1));
}

function sectionHeader(body, id) {
  const re = new RegExp('<div class="oc-agent-section" data-agent-section="' + id + '"><button[^>]*>[\\s\\S]*?</button>');
  const m = re.exec(body);
  assert.ok(m, 'section ' + id + ' has a heading: ' + body);
  return m[0];
}

function userHeader(body, section, login) {
  const re = new RegExp('<button type="button" class="oc-nav-item oc-agent-user-header[^"]*" data-action="ocToggleAgentTreeNode" data-agent-tree-node="agent-tree:user:' + section + ':' + login + '"[^>]*>[\\s\\S]*?</button>');
  const m = re.exec(body);
  assert.ok(m, 'a heading for ' + login + ' in ' + section + ': ' + body);
  return m[0];
}

test('people are ordered with the hive owner first, then by count, then by login', () => {
  const h = helpers();
  const rows = [].concat(
    many(2, i => relay('zed', 'scanner', i)),
    many(5, i => relay('amy', 'scanner', i)),
    many(1, i => relay('Owner', 'scanner', i)),
    many(2, i => relay('bob', 'reviewer', i)),
  );
  sameValue(h.agentTreeUsers(rows, 'owner').map(u => u.login + ':' + u.count),
    ['Owner:1', 'amy:5', 'bob:2', 'zed:2']);
  // Without a known owner the order is count, then login.
  sameValue(h.agentTreeUsers(rows, '').map(u => u.login), ['amy', 'bob', 'zed', 'Owner']);
  // Logins that differ only in case are one person.
  const mixed = h.agentTreeUsers([relay('Amy', 'scanner', 1), relay('amy', 'reviewer', 2)], '');
  assert.equal(mixed.length, 1);
  assert.equal(mixed[0].count, 2);
});

test('the three section counts add up to the total, and a person counts instances', () => {
  const h = helpers();
  const agents = many(14, i => ({ name: 'agent-' + i }));
  const roleRows = [].concat(many(30, i => relay('owner', 'scanner', i)), many(9, i => relay('owner', 'reviewer', i)),
    many(12, i => relay('owner', 'role-' + i, i)));
  const taskRows = h.agentTreeTaskRows([].concat(many(4, i => session('owner', i)), many(3, i => session('dana', i)), [session('kari', 1)]));
  const model = h.agentTreeModel({ agents, roleRows, taskRows, saved: {}, ownerLogin: 'owner' });
  sameValue(model.sections.map(s => s.id + ':' + s.count), ['hive:14', 'role:51', 'task:8']);
  assert.equal(model.total, 14 + 51 + 8);
  assert.equal(model.total, model.sections.reduce((n, s) => n + s.count, 0));
  const [, role, task] = model.sections;
  sameValue(role.users.map(u => u.login + ':' + u.count), ['owner:51']);
  assert.equal(role.people, 1);
  sameValue(task.users.map(u => u.login + ':' + u.count), ['owner:4', 'dana:3', 'kari:1']);
  assert.equal(task.people, 3);
  role.users.concat(task.users).forEach(u => assert.equal(u.count, u.rows.length));
  sameValue(Object.assign({}, h.labels), { hive: 'Hive agents', role: 'ClankeRs as agents', task: 'ClankeRs with tasks' });
});

test('sections start open; a person starts folded only past the threshold; a saved choice wins', () => {
  const h = helpers();
  const roleRows = [].concat(many(h.foldOver + 1, i => relay('big', 'scanner', i)), many(h.foldOver, i => relay('edge', 'scanner', i)));
  const fresh = h.agentTreeModel({ agents: [], roleRows, taskRows: [], saved: {}, ownerLogin: '' });
  sameValue(fresh.sections.map(s => s.collapsed), [false, false, false]);
  sameValue(fresh.sections[1].users.map(u => u.login + ':' + u.collapsed), ['big:true', 'edge:false']);

  const saved = {};
  saved[h.agentTreeUserKey('role', 'BIG')] = false;
  saved[h.agentTreeUserKey('role', 'edge')] = true;
  saved[h.agentTreeSectionKey('hive')] = true;
  const chosen = h.agentTreeModel({ agents: [], roleRows, taskRows: [], saved, ownerLogin: '' });
  sameValue(chosen.sections.map(s => s.collapsed), [true, false, false]);
  sameValue(chosen.sections[1].users.map(u => u.login + ':' + u.collapsed), ['big:false', 'edge:true']);
  // The same login in the other section keeps its own state.
  assert.notEqual(h.agentTreeUserKey('role', 'big'), h.agentTreeUserKey('task', 'big'));
});

test('a fold is saved through the two persistence functions and read back after a reload', () => {
  const storage = memoryStorage({ 'hive-sidebar-collapsed': JSON.stringify({ 'my group': true }) });
  const h = helpers(storage);
  assert.equal(h.storageKey, 'hive.dashboard.agentTreeFolds');
  const key = h.agentTreeUserKey('task', 'dana');
  h.agentTreeFoldSave(key, true);
  h.agentTreeFoldSave(h.agentTreeSectionKey('role'), false);
  // A second page on the same browser storage reads the same choices.
  const again = helpers(storage).agentTreeFoldsRead();
  sameValue(again, { [key]: true, [h.agentTreeSectionKey('role')]: false });
  // They are a dashboard preference, with a version, under their own key;
  // the menu's other saved folds are neither read as tree folds nor touched.
  sameValue(JSON.parse(storage.data['hive.dashboard.agentTreeFolds']), { v: 1, folds: { [key]: true, [h.agentTreeSectionKey('role')]: false } });
  sameValue(JSON.parse(storage.data['hive-sidebar-collapsed']), { 'my group': true });
  // Unreadable storage is "nothing saved", never a throw.
  const broken = helpers({ getItem() { throw new Error('denied'); }, setItem() { throw new Error('denied'); } });
  sameValue(Object.assign({}, broken.agentTreeFoldsRead()), {});
  assert.doesNotThrow(() => broken.agentTreeFoldSave(key, true));
});

test('folds saved by the first build of the tree are still read, and move to the new key on the next save', () => {
  // The first build kept the tree's folds inside the menu's shared object.
  const storage = memoryStorage({ 'hive-sidebar-collapsed': JSON.stringify({
    'my group': true, 'clanker:scanner:amy': true,
    'agent-tree:section:hive': true, 'agent-tree:user:role:amy': false,
  }) });
  const h = helpers(storage);
  assert.equal(h.legacyKey, 'hive-sidebar-collapsed');
  // Read old: only the tree's own entries, with nothing written yet.
  sameValue(h.agentTreeFoldsRead(), { 'agent-tree:section:hive': true, 'agent-tree:user:role:amy': false });
  assert.equal(storage.data['hive.dashboard.agentTreeFolds'], undefined);
  // Write new: the next fold is saved under the new key, with the old
  // choices beside it, and the old object is left exactly as it was.
  const before = storage.data['hive-sidebar-collapsed'];
  h.agentTreeFoldSave('agent-tree:section:hive', false);
  sameValue(JSON.parse(storage.data['hive.dashboard.agentTreeFolds']).folds, { 'agent-tree:section:hive': false, 'agent-tree:user:role:amy': false });
  assert.equal(storage.data['hive-sidebar-collapsed'], before);
  // From then on the new key wins over the same heading in the old one.
  sameValue(helpers(storage).agentTreeFoldsRead(), { 'agent-tree:section:hive': false, 'agent-tree:user:role:amy': false });
  // A stored value of another shape or version is ignored, not trusted.
  storage.data['hive.dashboard.agentTreeFolds'] = JSON.stringify({ v: 99, folds: { 'agent-tree:section:hive': true } });
  assert.equal(helpers(storage).agentTreeFoldsRead()['agent-tree:section:hive'], true, 'the old key still answers');
  storage.data['hive.dashboard.agentTreeFolds'] = '{not json';
  assert.doesNotThrow(() => helpers(storage).agentTreeFoldsRead());
});

test('a real role named "task" and a task-driven session of the same person never share a key', () => {
  // The task row shows the word "task" where a role row shows its role. A
  // hive can have a real role with that name; the two rows of one person
  // must still have their own saved fold, element id and data key.
  const storage = memoryStorage({ 'hive-sidebar-collapsed': JSON.stringify({ 'clanker:task:amy': false, 'clanker-task:amy': true }) });
  const p = page({ storage });
  p.win._lastClankerAgents = [relay('amy', 'task', 1)];
  p.win._lastClankerTaskAgents = [session('amy', 2)];
  p.render();
  const body = p.body();
  const taskAt = body.indexOf('data-agent-section="task"');
  const roleRow = body.slice(body.indexOf('data-agent-section="role"'), taskAt);
  const taskRow = body.slice(taskAt);
  const attr = (text, name) => { const m = new RegExp(' ' + name + '="([^"]*)"').exec(text.slice(text.indexOf('oc-clanker-group-header'))); return m ? m[1] : null; };

  // The role row keeps the keys every role row has.
  assert.equal(attr(roleRow, 'data-clanker-agent'), 'task:amy');
  assert.equal(attr(roleRow, 'data-clanker-group'), 'clanker:task:amy');
  assert.equal(attr(roleRow, 'aria-controls'), 'oc-clanker-instances-task-amy');
  // The task row has its own, and none that names a role.
  assert.equal(attr(taskRow, 'data-clanker-task'), 'amy');
  assert.equal(attr(taskRow, 'data-clanker-agent'), null, 'a task row is not a role:login pair');
  assert.equal(attr(taskRow, 'data-clanker-group'), 'clanker-task:amy');
  assert.equal(attr(taskRow, 'aria-controls'), 'oc-clanker-task-instances-amy');
  // Each fold is its own: the role row was opened, the task row was folded.
  assert.equal(attr(roleRow, 'aria-expanded'), 'true');
  assert.equal(attr(taskRow, 'aria-expanded'), 'false');
  // No element id is used twice.
  const ids = (body.match(/ id="[^"]*"/g) || []);
  assert.equal(new Set(ids).size, ids.length, 'duplicate ids: ' + ids);
  assert.ok(ids.includes(' id="oc-clanker-instances-task-amy"') && ids.includes(' id="oc-clanker-task-instances-amy"'));

  // No role name can produce a task row's keys: a role row's saved fold
  // always starts "clanker:" and its element id "oc-clanker-instances-".
  const h = helpers();
  for (const role of ['task', 'task-driven', 'clanker-task', 'instances', '']) {
    for (const login of ['amy', 'task', 'task:amy', '']) {
      assert.notEqual('clanker:' + role + ':' + login, h.taskPersistKey(login));
      assert.notEqual(('oc-clanker-instances-' + role + '-' + login).replace(/[^A-Za-z0-9_-]/g, '_'), h.taskDomKey(login));
    }
  }
  assert.equal(h.taskPersistKey('amy'), 'clanker-task:amy');
  assert.equal(h.taskDomKey('a.b c'), 'oc-clanker-task-instances-a_b_c');
});

test('the whole tree is usable at the beginner view: every heading and row is tagged beginner', () => {
  // Found live (hivecommons/hive#27779): the per-person headings were tagged
  // intermediate, so at the beginner view "ClankeRs as agents (45)" showed
  // nothing under it and could not be opened.
  const p = page({ agents: many(2, i => ({ name: 'agent-' + i })) });
  p.win._lastClankerAgents = [relay('amy', 'scanner', 1), relay('bob', 'reviewer', 1, { notAuthorized: true, authorizationReason: 'no grant' })];
  p.win._lastClankerTaskAgents = [session('cat', 1)];
  p.win._hiveRole = 'owner';
  p.render();
  const body = p.body();
  const tierOf = cls => (body.match(new RegExp('<button type="button" class="[^"]*\\b' + cls + '\\b[^"]*"[^>]*>', 'g')) || [])
    .map(tag => (/ data-ux-tier="([^"]*)"/.exec(tag) || [])[1]);
  const sections = tierOf('oc-agent-section-header'), people = tierOf('oc-agent-user-header'), rows = tierOf('oc-clanker-group-header');
  assert.equal(sections.length, 3);
  assert.equal(people.length, 3, 'amy, bob and cat');
  assert.equal(rows.length, 3);
  for (const tier of [...sections, ...people, ...rows]) assert.equal(tier, 'beginner');
  // The page hides a control tagged above the viewer's level with one style
  // rule, so a heading drawn between two status frames is right at once.
  assert.match(html, /html\.xp-tier-beginner \[data-ux-tier="intermediate"\],\s*html\.xp-tier-beginner \[data-ux-tier="advanced"\],\s*html\.xp-tier-intermediate \[data-ux-tier="advanced"\] \{\s*display: none !important;/);
  // Nothing in the tree's own markup is tagged intermediate any more; the
  // owner's Authorize and Block stay advanced.
  assert.doesNotMatch(body, /data-ux-tier="intermediate"/);
});

test('the rendered tree has three headings with counts, a heading per person, and plain logins', () => {
  const p = page({ agents: many(3, i => ({ name: 'agent-' + i })) });
  p.win._lastClankerAgents = [].concat(many(2, i => relay('amy', 'scanner', i)), [relay('bob', 'reviewer', 1)]);
  p.win._lastClankerTaskAgents = [session('amy', 1)];
  p.render();
  const body = p.body();
  assert.equal(p.count(), '(7)', 'All agents counts every instance of the three sections');
  assert.match(p.countTip(), /3 hive agents \+ 3 ClankeR role instances \+ 1 ClankeR task sessions/);
  assert.match(sectionHeader(body, 'hive'), /Hive agents<\/span><span class="oc-tree-count">\(3\)<\/span>/);
  assert.match(sectionHeader(body, 'role'), /ClankeRs as agents<\/span><span class="oc-tree-count">\(3\)<\/span>/);
  assert.match(sectionHeader(body, 'task'), /ClankeRs with tasks<\/span><span class="oc-tree-count">\(1\)<\/span>/);
  // Order: hive, then roles, then tasks.
  assert.ok(body.indexOf('data-agent-section="hive"') < body.indexOf('data-agent-section="role"'));
  assert.ok(body.indexOf('data-agent-section="role"') < body.indexOf('data-agent-section="task"'));
  // Every heading is a disclosure button that names what it controls.
  for (const id of ['hive', 'role', 'task']) {
    const head = sectionHeader(body, id);
    assert.match(head, /<button type="button" class="oc-agent-section-header"/);
    assert.match(head, /aria-expanded="true"/);
    assert.match(head, new RegExp('aria-controls="oc-agent-section-' + id + '"'));
    assert.match(body, new RegExp('id="oc-agent-section-' + id + '" role="group"'));
  }
  // A person heading: the face from the login, the login as plain text, the count.
  const amy = userHeader(body, 'role', 'amy');
  assert.match(amy, /<img class="oc-avatar" src="https:\/\/avatars\.example\/amy\?s=36">/);
  assert.match(amy, /<span class="oc-nav-text">amy<\/span><span class="oc-tree-count">\(2\)<\/span>/);
  assert.doesNotMatch(amy, /@amy/, 'a person heading never prints a raw mention');
  assert.match(amy, /aria-expanded="true"/);
  assert.match(userHeader(body, 'role', 'bob'), /\(1\)/);
  assert.match(userHeader(body, 'task', 'amy'), /\(1\)/);
  // amy has more instances than bob, so she is first.
  assert.ok(body.indexOf('agent-tree:user:role:amy') < body.indexOf('agent-tree:user:role:bob'));
  // The hive rows are the rows the flat list had.
  assert.match(body, /data-agent-nav="agent-1"/);
});

test('a task-driven session is drawn with the role row: task in the role slot, its item where the work goes', () => {
  const p = page();
  p.win._lastClankerAgents = [relay('amy', 'scanner', 1, {
    items: [{ repo: 'acme/widgets', number: 7, kind: 'issue', state: 'working', title: 'Role work', url: 'https://example.test/acme/widgets/issues/7' }],
    state: 'working',
  })];
  p.win._lastClankerTaskAgents = [
    session('amy', 1, {
      state: 'working', lastSeen: '2026-12-20T00:10:00Z', cliBackend: 'claude', relayVersion: 'v6.1.0',
      items: [{ repo: 'acme/widgets', number: 42, kind: 'issue', state: 'working', title: 'Fix the widget', url: 'https://example.test/acme/widgets/issues/42', since: '2026-12-20T00:05:00Z' }],
    }),
    session('amy', 2),
  ];
  p.render();
  const body = p.body();
  const taskAt = body.indexOf('data-agent-section="task"');
  const task = body.slice(taskAt);
  const role = body.slice(body.indexOf('data-agent-section="role"'), taskAt);
  // The same row markup in both sections: same classes, same parts, same order.
  const shape = s => (s.match(/class="(oc-nav-item oc-clanker-agent oc-clanker-group-header[^"]*|oc-clanker-arrow|oc-avatar|oc-nav-text|oc-clanker-owner|oc-clanker-count|oc-runner-badge|oc-clanker-instances[^"]*|oc-clanker-instance|oc-clanker-instance-id|oc-clanker-instance-sep|oc-clanker-item-ref|oc-clanker-item-title|oc-clanker-item-state|oc-clanker-idle|oc-clanker-seen)"/g) || []);
  const roleShape = shape(role.slice(role.indexOf('oc-clanker-group"')));
  const taskShape = shape(task.slice(task.indexOf('oc-clanker-group"')));
  assert.ok(roleShape.length > 5, 'the role row has its parts: ' + roleShape);
  // The role row here is one working instance; the task row adds a count
  // (two sessions), a last-seen time and a second, idle instance. Every part
  // of the role row appears in the task row, in the same order.
  let at = 0;
  for (const part of roleShape.map(s => s.replace(' collapsed', ''))) {
    const found = taskShape.map(s => s.replace(' collapsed', '')).indexOf(part, at);
    assert.notEqual(found, -1, 'the task row has the role row part ' + part + ' in order: ' + taskShape);
    at = found + 1;
  }
  // The role slot says "task", with the login where a role row has it.
  assert.match(task, /<span class="oc-nav-text">task <span class="oc-clanker-owner">@amy<\/span><\/span>/);
  assert.match(task, /<span class="oc-clanker-count">×2<\/span>/);
  assert.match(task, /aria-label="Runs in a ClankeR">ClankeR<\/span>/);
  assert.match(task, /data-clanker-task="amy"/);
  // The hover does not speak of a role claim or a grant.
  const tip = / data-clanker-task="amy"[\s\S]*? title="([^"]*)"/.exec(task)[1];
  assert.match(tip, /connected without a role: it takes whatever task the hive offers/);
  assert.doesNotMatch(tip, /role claim|granted agent/);
  assert.match(tip, /working on: acme\/widgets#42 \(issue\)/);
  // It is open by default: the person heading is the fold.
  assert.match(task, /oc-clanker-group-header"[^>]*aria-expanded="true"/);
  // The instance rows: id, the item it holds (linked), its state, last seen.
  const instances = task.match(/<div class="oc-clanker-instance"[^>]*>[\s\S]*?<\/div>/g) || [];
  assert.equal(instances.length, 2, 'one row per session: ' + task);
  assert.match(instances[0], />c-amy-1</);
  assert.match(instances[0], /title="c-amy-1 · connected 2026-12-20T00:01:00Z · claude · relay v6\.1\.0"/);
  assert.match(instances[0], /<a class="oc-clanker-active-item" href="https:\/\/example\.test\/acme\/widgets\/issues\/42"/);
  assert.match(instances[0], /<span class="oc-clanker-item-ref">acme\/widgets#42<\/span> <span class="oc-clanker-item-title">Fix the widget<\/span> <span class="oc-clanker-item-state">working<\/span>/);
  assert.match(instances[0], /class="oc-clanker-item-since"[^>]*>for /);
  assert.match(instances[0], /class="oc-clanker-seen"[^>]*>seen /);
  assert.match(instances[1], />c-amy-2</);
  assert.match(instances[1], /<span class="oc-clanker-idle">idle<\/span>/);
});

test('a folded person builds no row markup; opening builds it; the choice is saved', () => {
  const p = page();
  p.win._lastClankerAgents = [].concat(many(30, i => relay('owner', 'scanner', i)), many(9, i => relay('owner', 'reviewer', i)),
    [relay('amy', 'scanner', 1)]);
  p.win._lastClankerTaskAgents = many(14, i => session('owner', i));
  p.render();
  let body = p.body();
  assert.equal(p.count(), '(54)');
  // owner is past the threshold in both sections: a heading and nothing under it.
  assert.match(userHeader(body, 'role', 'owner'), /aria-expanded="false"[\s\S]*\(39\)/);
  assert.match(userHeader(body, 'task', 'owner'), /aria-expanded="false"[\s\S]*\(14\)/);
  assert.doesNotMatch(body, /data-clanker-agent="scanner:owner"/, 'no row is built for a folded person');
  assert.doesNotMatch(body, /data-clanker-task="owner"/);
  assert.doesNotMatch(body, /c-owner-/, 'and none of the instance rows');
  assert.equal((body.match(/class="oc-clanker-instance"/g) || []).length, 1, 'only amy, who is open, has an instance row');
  // The folded heading still says what is under it.
  assert.match(userHeader(body, 'role', 'owner'), /title="owner: 39 live instances\.\nscanner ×30, reviewer ×9"/);

  // Opening owner under "as agents" builds that person's rows only.
  p.toggle('agent-tree:user:role:owner', false);
  body = p.body();
  assert.match(userHeader(body, 'role', 'owner'), /aria-expanded="true"/);
  assert.match(body, /data-clanker-agent="scanner:owner"/);
  assert.match(body, /data-clanker-agent="reviewer:owner"/);
  assert.doesNotMatch(body, /data-clanker-task="owner"/, 'the task section keeps its own fold');
  assert.equal(JSON.parse(p.storage.data['hive.dashboard.agentTreeFolds']).folds['agent-tree:user:role:owner'], false);

  // A reload (a new page on the same storage) keeps it open.
  const reloaded = page({ storage: p.storage });
  reloaded.win._lastClankerAgents = p.win._lastClankerAgents;
  reloaded.win._lastClankerTaskAgents = p.win._lastClankerTaskAgents;
  reloaded.render();
  assert.match(userHeader(reloaded.body(), 'role', 'owner'), /aria-expanded="true"/);
  assert.match(reloaded.body(), /data-clanker-agent="scanner:owner"/);

  // Folding a whole section removes its people too, and keeps its count.
  reloaded.toggle('agent-tree:section:role', true);
  const folded = reloaded.body();
  assert.match(sectionHeader(folded, 'role'), /aria-expanded="false"[\s\S]*\(40\)/);
  assert.doesNotMatch(folded, /agent-tree:user:role:/);
  assert.match(folded, /agent-tree:user:task:owner/, 'the other section is untouched');
});

test('the queue-effect chips apply to the whole tree, and a heading says how many rows the chip keeps', () => {
  const p = page({ agents: [{ name: 'a1', role: 'scanner' }, { name: 'a2', role: 'architect' }] });
  p.win._lastClankerAgents = [].concat(many(3, i => relay('amy', 'scanner', i)), many(2, i => relay('amy', 'reviewer', i)),
    [relay('bob', 'architect', 1, { pauseSource: 'drain' })]);
  p.win._lastClankerTaskAgents = many(2, i => session('cat', i));

  p.state.filter = 'resolves';
  let body = p.render().body();
  assert.equal(p.count(), '(10)', 'the total stays the total');
  assert.match(sectionHeader(body, 'hive'), /\(1 of 2\)/);
  assert.match(sectionHeader(body, 'role'), /\(3 of 6\)/);
  assert.match(userHeader(body, 'role', 'amy'), /\(3 of 5\)/);
  assert.match(body, /data-clanker-agent="scanner:amy"/);
  assert.doesNotMatch(body, /data-clanker-agent="reviewer:amy"/, 'a checker row is hidden by the Drainers chip');
  assert.doesNotMatch(body, /agent-tree:user:role:bob/, 'a person with no matching row is left out');
  // Task-driven sessions drain the queue, so the Drainers chip keeps them.
  assert.match(sectionHeader(body, 'task'), /\(2\)/);
  assert.match(body, /data-clanker-task="cat"/);

  p.state.filter = 'gates';
  body = p.render().body();
  assert.match(body, /data-clanker-agent="reviewer:amy"/);
  assert.match(sectionHeader(body, 'task'), /\(0 of 2\)/);
  assert.doesNotMatch(body, /data-clanker-task="cat"/);

  // Paused: only what Drain mode holds; a task-driven session is never held.
  p.state.filter = 'paused';
  body = p.render().body();
  assert.match(sectionHeader(body, 'role'), /\(1 of 6\)/);
  assert.match(body, /data-clanker-agent="architect:bob"/);
  assert.match(sectionHeader(body, 'task'), /\(0 of 2\)/);

  p.state.filter = '';
  body = p.render().body();
  assert.match(sectionHeader(body, 'role'), /\(6\)/);
  assert.match(body, /data-clanker-agent="reviewer:amy"/);
});

test('the section hovers say what is counted, with the pool figure beside it', () => {
  const h = helpers();
  const model = h.agentTreeModel({
    agents: [{ name: 'a' }], roleRows: [relay('amy', 'scanner', 1)],
    taskRows: h.agentTreeTaskRows([session('amy', 1), session('bob', 1)]), saved: {}, ownerLogin: '',
  });
  const pool = { active: 6, presence_window: '15m', by_role: { 'task-driven': 8, scanner: 26 } };
  const task = h.agentTreeSectionTip(model.sections[2], pool);
  assert.match(task, /^2 live sessions from 2 people that connected without a role/);
  assert.match(task, /Live means a signed-in relay whose heartbeat is current/);
  assert.match(task, /The contributor pool counts 8 task-driven connections/);
  assert.match(h.agentTreeSectionTip(model.sections[1], pool), /^1 live instance from 1 person that connected with a role/);
  // An older hub's pool without the figure: no sentence about it.
  assert.doesNotMatch(h.agentTreeSectionTip(model.sections[2], {}), /contributor pool counts/);
  const total = h.agentTreeTotalTip(1, 1, 2, pool);
  assert.match(total, /These are instances, not people\. "Contributors active" \(6\) counts people seen in the last 15m\./);
});

test('a poll leaves unchanged rows in place and rebuilds only what changed', () => {
  const p = page({ dom: true, agents: [{ name: 'a1' }] });
  p.win._lastClankerAgents = [relay('amy', 'scanner', 1), relay('bob', 'reviewer', 1)];
  p.win._lastClankerTaskAgents = [session('cat', 1)];
  p.render();
  const before = walk(p.tree(), '');
  const made = p.dom.made();
  assert.ok(before['s:hive/body/rows'], 'the hive rows are in the tree: ' + Object.keys(before));
  assert.ok(before['s:role/body/list/u:amy/body/g:scanner:amy']);
  assert.ok(before['s:task/body/list/u:cat/body/g:task:cat']);
  assert.equal(p.calls.drag, 1, 'drag handlers are attached to the new hive rows');

  // The same data again: nothing is built, every element is the same object.
  p.render();
  assert.equal(p.dom.made(), made, 'an unchanged poll builds no element');
  const same = walk(p.tree(), '');
  sameValue(Object.keys(same), Object.keys(before));
  Object.keys(before).forEach(k => assert.equal(same[k], before[k], k + ' is the same element'));
  assert.equal(p.calls.drag, 1, 'and no second set of drag handlers');

  // bob's instance starts working: bob's row is rebuilt, nothing else is.
  p.win._lastClankerAgents = [relay('amy', 'scanner', 1), relay('bob', 'reviewer', 1, {
    state: 'reviewing', items: [{ repo: 'acme/widgets', number: 9, kind: 'review', state: 'working' }],
  })];
  p.render();
  const after = walk(p.tree(), '');
  const bobRow = 's:role/body/list/u:bob/body/g:reviewer:bob';
  assert.notEqual(after[bobRow], before[bobRow], "bob's row was rebuilt");
  assert.match(after[bobRow].src, /acme\/widgets#9/);
  Object.keys(before).filter(k => k !== bobRow).forEach(k => assert.equal(after[k], before[k], k + ' stayed in place'));
  assert.equal(p.dom.made(), made + 1, 'exactly one element was built');

  // A person leaves and another arrives: one removed, one added, the order
  // follows the model, and the people who stayed keep their elements.
  p.win._lastClankerAgents = [relay('amy', 'scanner', 1), relay('dan', 'scanner', 1), relay('dan', 'scanner', 2)];
  p.render();
  const moved = walk(p.tree(), '');
  assert.equal(moved['s:role/body/list/u:bob'], undefined, 'bob is gone');
  assert.equal(moved['s:role/body/list/u:amy'], before['s:role/body/list/u:amy'], 'amy kept her element');
  const order = moved['s:role/body/list'].children.map(c => c._ocKey);
  sameValue(order, ['u:dan', 'u:amy'], 'dan has more instances, so he is listed first');
  assert.equal(moved['s:hive/body/rows'], before['s:hive/body/rows'], 'the hive rows were never touched');
  assert.equal(p.calls.drag, 1);

  // Folding a section changes its heading and empties its body; the body
  // element of the other sections is not rebuilt.
  p.toggle('agent-tree:section:role', true);
  const folded = walk(p.tree(), '');
  assert.equal(folded['s:role/body/list'], undefined);
  assert.match(folded['s:role/head'].src, /aria-expanded="false"/);
  assert.equal(folded['s:task/body/list/u:cat/body/g:task:cat'], before['s:task/body/list/u:cat/body/g:task:cat']);
  assert.equal(folded['s:hive/body/rows'], before['s:hive/body/rows']);
});

test('without a DOM to patch the tree is written whole, with the same markup', () => {
  const data = p => {
    p.win._lastClankerAgents = [relay('amy', 'scanner', 1), relay('bob', 'reviewer', 1)];
    p.win._lastClankerTaskAgents = [session('cat', 1)];
    return p.render();
  };
  const whole = data(page({ agents: [{ name: 'a1' }] }));
  const patched = data(page({ dom: true, agents: [{ name: 'a1' }] }));
  assert.equal(patched.body(), whole.body());
  assert.match(whole.body(), /data-agent-section="task"/);
});

test('the tree is fully usable at every view level: no heading or row is gated above beginner', () => {
  // hivecommons/hive#27779: at the beginner view the per-person headings
  // were hidden by their experience tag, so "ClankeRs as agents (45)"
  // showed nothing and could not be opened. What a view level narrows is
  // which sections the page shows, not whether the menu can be opened: the
  // tree's headings and the rows under them are for every level.
  const p = page({ agents: many(1, i => ({ name: 'agent-' + i })) });
  p.win._lastClankerAgents = [].concat(many(2, i => relay('amy', 'scanner', i)), [relay('bob', 'reviewer', 1)]);
  p.win._lastClankerTaskAgents = [session('amy', 1)];
  p.render();
  const body = p.body();
  for (const id of ['hive', 'role', 'task']) {
    assert.match(sectionHeader(body, id), /data-ux-tier="beginner"/, 'the ' + id + ' heading is for every view level');
  }
  assert.match(userHeader(body, 'role', 'amy'), /data-ux-tier="beginner"/, 'a person heading is for every view level');
  assert.match(userHeader(body, 'task', 'amy'), /data-ux-tier="beginner"/, 'a task-session heading too');
  const rows = body.match(/<button type="button" class="oc-nav-item oc-clanker-agent oc-clanker-group-header[^"]*"[\s\S]*?>/g) || [];
  assert.ok(rows.length >= 3, 'the rows under the person headings are drawn: ' + rows.length);
  for (const row of rows) assert.match(row, /data-ux-tier="beginner"/, 'a row heading is for every view level: ' + row);
});
