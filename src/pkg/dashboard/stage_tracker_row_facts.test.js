// An Activity Monitor row draws no status pills and no sentence under its
// chevrons: only identity, the title, the chevrons, the Needs human control,
// the hold marker, the star and the age. Everything else the payload says is
// in the hover of the lit chevron. This runs the shipped tracker sources whole
// (not helpers lifted by name), so a helper the row reaches but the page does
// not define fails here.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const root = path.join(__dirname, 'static-src');
const NOW = Date.parse('2026-12-23T18:00:00Z');
const MIN = 60000;
const iso = ms => new Date(ms).toISOString();
const STAGES = [
  { number: 10, label: 'Actionable', short: 'Actionable' }, { number: 20, label: 'Claimed', short: 'Claimed' },
  { number: 30, label: 'PR in progress', short: 'PR in progress' }, { number: 40, label: 'Covered by PR', short: 'Covered by PR' },
  { number: 50, label: 'Review pending', short: 'CI / Review' }, { number: 60, label: 'Reviewed', short: 'Reviewed' },
  { number: 72, label: 'Returned to contributor', short: 'Returned to contributor', branch_from: 50 },
  { number: 80, label: 'Awaiting merge admission', short: 'Merge queue' },
  { number: 85, label: 'Needs human decision', short: 'Needs human decision', branch_from: 80 },
  { number: 110, label: 'Merged', short: 'Merged' },
];

function load() {
  const noop = () => {};
  const node = { addEventListener: noop, querySelectorAll: () => [], querySelector: () => null, classList: { add: noop, remove: noop, toggle: noop, contains: () => false }, style: { setProperty: noop, removeProperty: noop } };
  const store = { getItem: () => null, setItem: noop, removeItem: noop };
  const c = vm.createContext({ console, URL, URLSearchParams, Intl,
    document: Object.assign({}, node, { hidden: false, readyState: 'complete', getElementById: () => null, documentElement: node, body: node, createElement: () => Object.assign({}, node) }),
    localStorage: store, sessionStorage: store, location: { href: 'https://hive.example/', search: '', hash: '' }, navigator: {},
    setTimeout: () => 0, clearTimeout: noop, setInterval: () => 0, clearInterval: noop, dashboardSetInterval: () => 0, requestAnimationFrame: () => 0,
    addEventListener: noop,
    esc: s => String(s == null ? '' : s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    formatDashboardTime: d => new Date(d).toISOString().slice(11, 16) + ' UTC',
    formatDashboardDate: d => new Date(d).toISOString().slice(0, 10),
    formatDashboardDateTime: d => new Date(d).toISOString().slice(0, 16),
    clankerFace: () => '', stageIconHtml: () => '',
  });
  vm.runInContext('var window = globalThis; Date.now = () => ' + NOW + ';', c);
  const files = fs.readFileSync(path.join(root, 'manifest.txt'), 'utf8').split('\n')
    .filter(l => /^js\/tracker-/.test(l) && !/tracker-(sound|popout|display|merged)\.js$/.test(l));
  const sources = files.map(l => fs.readFileSync(path.join(root, l), 'utf8')).join('\n');
  // agent-now.js owns the shared stage constants (STAGE_TRACKER_PATH and
  // friends) the tracker sources read at load; the page loads that script
  // first, this vm runs its constant lines. A name the tracker sources
  // declare themselves is skipped so no const is declared twice.
  const agentNow = fs.readFileSync(path.join(root, 'js/agent-now.js'), 'utf8');
  const consts = [...agentNow.matchAll(/^[ \t]*const (STAGE_TRACKER_[A-Z0-9_]+) = .+;$/gm)]
    .filter(m => !new RegExp('(?:const|let|var) ' + m[1] + '\\b').test(sources))
    .map(m => m[0].trim());
  assert.ok(consts.some(l => l.startsWith('const STAGE_TRACKER_PATH ')), 'STAGE_TRACKER_PATH line found');
  vm.runInContext(consts.join('\n'), c);
  vm.runInContext(sources, c);
  // tracker-merged.js listens on a real document and agent-now.js renders the
  // agent panel at load; the row needs these helpers only.
  for (const [file, name] of [['tracker-merged', 'stageTrackerItemKey'], ['tracker-merged', 'stageTrackerPRKey'], ['tracker-merged', 'stageTrackerRowPRKeys'], ['agent-now', 'agentNowAgo'], ['agent-now', 'agentNowClockTime']]) {
    const source = fs.readFileSync(path.join(root, 'js', file + '.js'), 'utf8');
    const m = source.match(new RegExp('function ' + name + '\\([^\\n]*\\) \\{[^\\n]*\\}\\s*(?:\\n|$)')) || source.match(new RegExp('function ' + name + '\\([^\\n]*\\) \\{[\\s\\S]*?\\n    \\}'));
    assert.ok(m, name);
    vm.runInContext(m[0], c);
  }
  return c;
}

// What a reader sees: tooltips and attributes gone. The stacked-width
// caption stays: it is visible text under the strip on narrow windows.
const visible = html => html.replace(/<span[^>]*class="config-tooltip[^"]*"[^>]*>[\s\S]*?<\/span>/g, '')
  .replace(/<template[\s\S]*?<\/template>/g, '').replace(/<[^>]*>/g, ' ').replace(/\s+/g, ' ');
const hovers = html => (html.match(/<li [^>]*aria-current="step"[^>]*>/g) || []).join(' ') + (html.match(/data-ham-tip="[^"]*"/g) || []).join(' ');

const pr = over => Object.assign({ repo: 'acme/api', number: 312, kind: 'pr', title: 'Fix the parser', url: 'https://github.com/acme/api/pull/312', stage: 80, stage_since: iso(NOW - 3 * 60 * MIN),
  head: 'abc1234def', base_ref: 'v6', author: 'mona', author_kind: 'clanker', modifiers: [], stage_actor: { kind: 'hive' } }, over);

const noisy = pr({
  modifiers: ['stalled', 'needs-rebase', 'unauthorized'], unauthorized: 'the hive may not take the next step',
  merge_blocker: { kind: 'conflict', text: 'conflicts with v6 · the hive rebases it' },
  priority_reasons: ['high_priority'], sentinel_alert: true, sentinel_notice: true, sentinel_reason: 'touches OWNERS',
  adoption: { author: 'mona', text: 'waiting on @mona (offline 26h, 2 nudges)', nudges: 2 },
  presence: { login: 'mona', state: 'offline', kind: 'clanker', since: iso(NOW - 60 * MIN) },
  push: { state: 'pushed', login: 'mona', sha: 'abc1234def', since: iso(NOW - 22 * 60 * MIN), next: 're-review' },
  adopted_from: { number: 300, author: 'octo', state: 'closed' }, supersedes: { number: 299, closed_at: iso(NOW - 60 * MIN) },
  linked_issues: [{ number: 41, state: 'closed', title: 'Parser drops a token', closed_by: 290 }],
  also_closes: [{ number: 42, title: 'Same bug' }], credits: ['decomposer:scanner'], actor_kind: 'clanker', actor_session: 'codex',
  last_operator_action: { action: 'approve', actor: 'owner', at: iso(NOW - 5 * MIN), outcome: 'applied', state: 'waiting' }, operator_action_count: 3,
});

test('a row draws none of the status pills, and its lit chevron says them on hover', () => {
  const c = load();
  const html = c.stageTrackerRowHtml(noisy, STAGES, { nowMs: NOW, events: { 'acme/api/pr#312': { who: 'hive', text: 'moved to Merge queue', at: NOW - MIN } } });
  assert.doesNotMatch(html, /class="ham-badge[ "]/, html);
  assert.doesNotMatch(html, /cue-event|ham-row-result|ham-human-context|ham-preparation-comment/, 'no sentence under the chevrons');
  const seen = visible(html);
  for (const gone of ['conflicts with', 'stalled', 'priority', 'Sentinel', 'adopted from', 'waiting on', 're-review pending', 'supersedes', 'closed by', 'next step', 'moved to']) {
    assert.ok(!seen.includes(gone), gone + ' is still on the row: ' + seen);
  }
  const said = hovers(html);
  for (const kept of ['Not merging: conflicts with v6 · the hive rebases it', 'stalled', 'the hive may not take the next step', 'high-priority label', 'touches OWNERS', 'waiting on @mona',
    '@mona pushed abc1234 · re-review pending · 22h', 'adopted from #300', 'Replaces #299', 'issue #41 closed by #290', '#42 (Same bug)', 'decomposer:scanner', 'clanker session (codex)', 'moved to Merge queue', 'chose Approve']) {
    assert.ok(said.includes(kept), kept + ' is not in the hover: ' + said);
  }
  assert.match(seen, /#312/); assert.match(seen, /Fix the parser/); assert.match(seen, /3h/, 'the age stays');
});

// The stacked-width caption replaces only the chevron words that width
// hides (#26571): the step, its detour and the next mover. The regressed
// clause and the CI / Review activity sentences ride the hover, never the
// caption.
test('the current-stage caption carries no clause beyond the step', () => {
  const c = load();
  const item = pr({ stage: 80, modifiers: ['regressed', 'stalled'], regressed_from: 100, regressed_to: 80, regressed_at: iso(NOW - 5 * MIN), regressed_reason: 'a red check',
    ci_activity: { head: 'abc1234def', state: 'failing', caption: 'CI 3/4 · 1 failing', observed_at: iso(NOW - MIN) },
    review_activity: { head: 'abc1234def', state: 'waiting_ci', caption: 'Review · waiting on CI', observed_at: iso(NOW - MIN) } });
  const html = c.stageTrackerRowHtml(item, STAGES, { nowMs: NOW });
  const cap = (html.match(/<p class="ham-current-stage">([^<]*)<\/p>/) || [])[1] || '';
  assert.ok(cap, 'the caption renders: ' + html);
  assert.ok(!cap.includes('regressed') && !cap.includes('CI 3/4') && !cap.includes('waiting on CI'), 'the caption carries a hover clause: ' + cap);
  const said = hovers(html);
  assert.ok(said.includes('regressed: 100'), 'the regressed clause is not in the hover: ' + said);
  assert.ok(/title="[^"]*CI 3\/4/.test(html) && /title="[^"]*Review · waiting on CI/.test(html), 'the CI / Review sentences are not in a chevron hover: ' + html);
});

test('every merge_blocker kind draws no pill', () => {
  const c = load();
  for (const kind of ['sentinel', 'hold', 'needs-human', 'permission', 'blocked', 'conflict', 'sign-off', 'change-request', 'human-merge', 'decision', 'merge-train', 'waiting']) {
    const html = c.stageTrackerRowHtml(pr({ merge_blocker: { kind, text: 'words for ' + kind } }), STAGES, { nowMs: NOW });
    assert.doesNotMatch(html, /class="ham-badge[ "]/, kind);
    assert.ok(!visible(html).includes('words for'), kind + ': ' + visible(html));
    assert.ok(hovers(html).includes('Not merging: words for ' + kind), kind + ' is not in the hover: ' + hovers(html));
  }
});

test('a row that needs a person keeps the Needs human marker, and a held row its hold marker', () => {
  const c = load();
  const ask = c.stageTrackerRowHtml(pr({ stage: 85, modifiers: ['needs-decision', 'stalled'], decision_needed: { question: 'Merge it?', options: [{ action: 'decide:approve', label: 'Approve', enabled: true }, { action: 'decide:delegate', label: 'Let hive decide', enabled: true }] } }), STAGES, { nowMs: NOW });
  assert.equal((ask.match(/class="ham-human-gate"/g) || []).length, 1, ask);
  assert.match(ask, />Let hive decide</);
  assert.doesNotMatch(ask, /class="ham-badge[ "]/);
  const held = c.stageTrackerRowHtml(pr({ kind: 'issue', stage: 10, modifiers: ['hold', 'draft'], base_ref: '' }), STAGES, { nowMs: NOW });
  assert.match(held, /ham-mod-hold/);
  assert.doesNotMatch(held, /ham-mod-draft|\+1</);
  const blocked = c.stageTrackerRowHtml(pr({ kind: 'issue', stage: 0, modifiers: ['blocked'], base_ref: '', bucket: 'filtered', bucket_reason: 'blocked until 2026-12-24T03:04:00Z' }), [{ number: 0, label: 'Open', short: 'Open' }].concat(STAGES), { nowMs: NOW });
  assert.doesNotMatch(blocked, /class="ham-badge[ "]/);
  assert.match(blocked, /re-check at /);
});

test('an issue whose several PRs carry the chevrons puts its facts on the strip itself', () => {
  const c = load();
  const issue = { repo: 'acme/api', number: 41, kind: 'issue', title: 'Parser drops a token', url: 'https://github.com/acme/api/issues/41', stage: 40, stage_since: iso(NOW - MIN), author: 'ada', end_user_issue: true, modifiers: [],
    linked_prs: [pr({ merge_blocker: { kind: 'waiting', text: 'nested words' } }), pr({ number: 313, stage: 50, title: 'Another' })] };
  const html = c.stageTrackerRowHtml(issue, STAGES, { nowMs: NOW });
  assert.match(html, /<ol class="ham-strip" aria-label="Pipeline progress" title="[^"]*Filed by an end-user customer \(@ada\)/);
  assert.doesNotMatch(html, /class="ham-badge[ "]/);
  assert.ok(hovers(html).includes('Not merging: nested words'), 'the sub-row says its own: ' + hovers(html));
});

// The withheld sentence steps aside for both covering-PR payload shapes:
// linked_prs (several) and linked_pr (the single one, #26485) — a row that
// already names its covering PR does not repeat what holds it.
test('a withheld issue that names its covering PR says no withheld sentence', () => {
  const c = load();
  const withheld = { pill: 'waiting for PR #152 to merge or close', short: 'an agent is working on it', reason: 'claimed_by_pr' };
  const issue = over => pr(Object.assign({ kind: 'issue', number: 60, stage: 10, base_ref: '', modifiers: [] }, over));
  for (const [name, over] of [['linked_pr', { withheld, linked_pr: 152 }], ['linked_prs', { withheld, linked_prs: [pr({ number: 152 })] }]]) {
    const html = c.stageTrackerRowHtml(issue(over), STAGES, { nowMs: NOW });
    assert.ok(!hovers(html).includes('waiting for PR #152 to merge or close'), name + ': the withheld sentence repeats the covering PR: ' + hovers(html));
  }
  const alone = c.stageTrackerRowHtml(issue({ withheld }), STAGES, { nowMs: NOW });
  assert.ok(hovers(alone).includes('waiting for PR #152 to merge or close'), 'the withheld sentence is missing: ' + hovers(alone));
});

// Without adopted_from.state the hover still says what becomes of the
// original — the fallback clause the chip's tooltip always carried.
test('an adopted-from hover without a state keeps the superseded fallback clause', () => {
  const c = load();
  const html = c.stageTrackerRowHtml(pr({ adopted_from: { number: 300, author: 'octo' } }), STAGES, { nowMs: NOW });
  assert.ok(hovers(html).includes('adopted from #300'), 'the adoption fact is missing: ' + hovers(html));
  assert.ok(hovers(html).includes('#300 is closed as superseded when this merges'), 'the fallback clause is missing: ' + hovers(html));
});

test('the early head comparison is in the hover, not a chip', () => {
  const c = load();
  const note = 'overlaps #12; position 2 of 2 in merge train v6#12; merging #12 will require this PR to rebase';
  const html = c.stageTrackerRowHtml(pr({ stage: 50, head_overlap: { with: [{ number: 12 }], train: { id: 'v6#12', position: 2, size: 2 }, note } }), STAGES, { nowMs: NOW });
  assert.doesNotMatch(html, /class="ham-badge[ "]/);
  assert.ok(!visible(html).includes('overlaps #12'), visible(html));
  assert.ok(hovers(html).includes('Not in the merge queue yet: ' + note), hovers(html));
});

// The Simple view draws from the same shared helpers; its one marker is its
// own, and the Detailed row it opens has no pills either.
test('a Simple row draws with the shipped helpers and opens a Detailed row without pills', () => {
  const c = load();
  const item = Object.assign({}, noisy, { simple: { stage: 'Merge queue', needs_decision: false, why: 'conflicts with v6' } });
  const closed = c.stageTrackerSimpleRowHtml(item, STAGES, { nowMs: NOW });
  assert.match(closed, /ham-simple/);
  assert.doesNotMatch(closed, /class="ham-badge[ "]/);
  c.hamSimpleToggle(c.stageTrackerItemKey(item));
  const open = c.stageTrackerSimpleRowHtml(item, STAGES, { nowMs: NOW });
  assert.match(open, /ham-simple-detail/);
  assert.doesNotMatch(open, /class="ham-badge[ "]/);
  const asks = c.stageTrackerSimpleRowHtml(pr({ simple: { stage: 'Review', needs_decision: true, why: 'sign-off' } }), STAGES, { nowMs: NOW });
  assert.match(asks, /ham-simple-decision[^>]*>Needs decision</);
});

// The PR in progress work mark (#26616) leads the hover; the row's facts follow.
test('the work line leads the lit chevron hover and the facts follow it', () => {
  const c = load();
  const html = c.stageTrackerRowHtml(pr({ stage: 30, work: { active: false, idle: 'nobody' }, priority_reasons: ['high_priority'] }), STAGES, { nowMs: NOW });
  assert.match(html, /ham-work-idle/);
  assert.match(hovers(html), /title="No one is working on this\.[^"]*high-priority label/);
  assert.doesNotMatch(html, /class="ham-badge[ "]/);
});
