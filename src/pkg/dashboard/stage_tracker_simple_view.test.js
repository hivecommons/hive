// The Activity Monitor's Simple view: a row is the issue, its PR, seven
// chevrons with one lit, and an age. The only pill is "Needs decision" (with
// its two buttons), "On hold" or "Blocked". The server decides which
// (stage_tracker_consistency_test.go); this runs the shipped renderer.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const source = fs.readFileSync(path.join(__dirname, 'static-src/js/tracker-row-simple.js'), 'utf8');
const esc = v => String(v == null ? '' : v).replace(/[&<>"']/g, ch => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[ch]));
const NOW = Date.parse('2026-12-23T12:00:00Z');

function load(overrides) {
  const stored = {};
  const ctx = Object.assign({
    esc, Date, Map, Set, JSON, console,
    localStorage: { getItem: k => (k in stored ? stored[k] : null), setItem: (k, v) => { stored[k] = String(v); } },
    document: { querySelectorAll: () => [], getElementById: () => null, createElement: () => ({ appendChild() {}, addEventListener() {} }) },
    renders: 0,
    _stageTracker: null, _stageTrackerFilter: { page: 3 }, _stageTrackerPreparationInline: [],
    STAGE_TRACKER_TERMINAL: 110, STAGE_TRACKER_SOFT_LINK_TIP: 'soft link',
    STAGE_TRACKER_ACTION_WORDS: {},
    stageTrackerItemKey: it => it.repo + '/' + it.kind + '#' + it.number,
    stageTrackerRefOf: it => it.repo + '#' + it.number,
    stageTrackerShortAgo: ms => Math.floor(ms / 86400000) + 'd',
    stageTrackerSoakLeft: it => (it.soak_remaining_seconds ? ' — ' + Math.ceil(it.soak_remaining_seconds / 60) + 'm left' : ''),
    stageTrackerOrdinal: n => ({ 1: '1st', 2: '2nd', 3: '3rd' }[n] || n + 'th'),
    stageTrackerIcon: key => '<svg data-icon="' + key + '"></svg>',
    stageTrackerIssueLeadIcon: () => '<svg></svg>',
    stageTrackerRepoChipHtml: () => '<button class="ham-repo-chip">api</button>',
    stageTrackerBasePillHtml: ref => (ref ? '<span class="ham-base-pill">' + ref + '</span>' : ''),
    stageTrackerPRIssueSlot: () => ({ number: 0, text: 'no linked issue' }),
    stageTrackerPRRef: (n, url, kind, author, title, tip, show) => '<a class="ham-pr-ref">#' + n + (show === false ? '' : ' ' + esc(title)) + '</a>',
    stageTrackerTitleHtml: t => '<span class="ham-title">' + esc(t) + '</span>',
    stageTrackerHeadColsHtml: (refs, lead, chips, key, title) => lead + refs.join('') + '<span class="ham-badges">' + chips + '</span>' + title,
    stageTrackerNotesButtonHtml: () => '', stageTrackerNotesPanelHtml: () => '', hamNotesCtx: () => null,
    stageTrackerRowPRKeys: () => '', stageTrackerRowToolsHtml: () => '<span class="ham-row-tools"></span>',
    stageTrackerLinkedPROpen: () => true, stageTrackerLinkedPRItem: (issue, lp) => Object.assign({ kind: 'pr', repo: issue.repo }, lp),
    stageTrackerRowTrain: it => (it.merge_train ? { mt: it.merge_train, pr: it.number } : null),
    stageTrackerTrainKey: it => (it.merge_train ? it.repo + '|' + it.merge_train.id : ''),
    stageTrackerPreparationRowInfo: () => null,
    stageTrackerTrainIconHtml: () => '<svg></svg>',
    stageTrackerRowHtml: () => '<div class="detailed-row">everything else</div>',
  }, overrides || {});
  ctx.renderStageTracker = () => { ctx.renders++; };
  vm.createContext(ctx);
  vm.runInContext(fs.readFileSync(path.join(__dirname, 'static-src/js/tracker-work-mark.js'), 'utf8'), ctx);
  vm.runInContext(source, ctx);
  return ctx;
}

// A row carrying everything the Detailed view would draw.
const noisy = {
  repo: 'acme/api', kind: 'pr', number: 7, title: 'Fix the thing', head: 'aaa1111', base_ref: 'v6',
  created_at: '2026-12-20T12:00:00Z', first_commit_at: '2026-12-13T12:00:00Z', stage_since: '2026-12-23T11:00:00Z',
  modifiers: ['stalled', 'regressed', 'needs-human'], priority_reasons: ['starred'], actor_kind: 'clanker', nudge_count: 4, sentinel_alert: true, sentinel_reason: 'SENTINEL TEXT',
  merge_blocker: { kind: 'waiting', text: 'not in the merge queue yet: merge train of one' }, adopted_from: { number: 5 }, caption: 'A LONG ORANGE SENTENCE', umbrella: 'label:epic',
  push: { login: 'bot', sha: '5dac1f5' },
};
const row = (app, simple, extra) => app.stageTrackerSimpleRowHtml(Object.assign({}, noisy, { simple }, extra), [], { nowMs: NOW, items: [] });
const pills = html => (html.match(/class="[^"]*\bham-badge\b[^"]*"/g) || []);
const lit = html => [...html.matchAll(/<li class="ham-seg active[^>]*>(.*?)<\/li>/g)].map(m => m[1].replace(/<[^>]+>/g, ''));

test('a row that needs nothing has no pill, no button and one lit chevron', () => {
  const app = load();
  for (const stage of ['Open', 'Actionable', 'Claimed', 'PR in progress', 'CI', 'Review', 'Merge queue']) {
    const html = row(app, { stage, needs_decision: false }, { soak_remaining_seconds: 0 });
    assert.deepEqual(pills(html), [], stage);
    assert.ok(!html.includes('ham-lead-act'), stage);
    assert.deepEqual(lit(html), [stage]);
    assert.equal((html.match(/<li class="ham-seg/g) || []).length, 8, 'seven chevrons and the history icon');
    for (const hidden of ['SENTINEL', 'ORANGE', 'stalled', 'merge train', '5dac1f5', 'epic']) assert.ok(!html.includes(hidden), hidden);
  }
});

test('Needs decision comes with something to press, or not at all', () => {
  const app = load();
  const html = row(app, { stage: 'Review', fact: 'passed', needs_decision: true, approve: 'gate:confirm-sentinel', why: '@owner should confirm the choice' });
  assert.equal(pills(html).length, 1);
  assert.match(html, /title="should confirm the choice">Needs decision</);
  assert.deepEqual([...html.matchAll(/data-ham-act="([^"]+)"[^>]*>([^<]+)</g)].map(m => [m[1], m[2]]), [['gate:confirm-sentinel', 'Approve'], ['decide:delegate', 'Let hive decide']]);
  assert.deepEqual(lit(html), ['Review · passed']);
  for (const [marker, word] of [['hold', 'On hold'], ['blocked', 'Blocked']]) {
    const held = row(app, { stage: 'Review', needs_decision: false, marker });
    assert.equal(pills(held).length, 1);
    assert.ok(held.includes('>' + word + '<') && !held.includes('ham-lead-act'), marker);
  }
});

test('an early-stage row nobody is moving offers Let hive decide, and Approve only where it moves the item', () => {
  const app = load();
  const issue = simple => app.stageTrackerSimpleRowHtml({ kind: 'issue', repo: 'acme/api', number: 3, title: 'Broken', simple }, [], { nowMs: NOW, items: [] });
  const acts = html => [...html.matchAll(/data-ham-act="([^"]+)"[^>]*>([^<]+)</g)].map(m => m[1] + '=' + m[2]);
  for (const [stage, approve] of [['Open', ''], ['Actionable', 'decide:approve'], ['Claimed', '']]) {
    const html = issue({ stage, needs_decision: true, approve, why: 'nobody is moving it' });
    assert.ok(html.includes('>Needs decision<'), stage);
    assert.deepEqual(acts(html), (approve ? [approve + '=Approve'] : []).concat('decide:delegate=Let hive decide'), stage);
  }
});

test('the row reads differently after Let hive decide', () => {
  const app = load();
  const issue = simple => app.stageTrackerSimpleRowHtml({ kind: 'issue', repo: 'acme/api', number: 3, title: 'Broken', simple }, [], { nowMs: NOW, items: [] });
  const before = issue({ stage: 'Open', needs_decision: true, why: 'Waits on something outside the hive' });
  const answered = issue({ stage: 'Open', needs_decision: true, why: 'x', answer: 'It stays blocked until this happens: the first <outside> report', actions: [{ id: 'decide:approve', label: 'Unblock' }, { id: 'hold', label: 'Put on hold' }] });
  assert.ok(answered.includes('It stays blocked until this happens: the first &lt;outside&gt; report'));
  assert.ok(before.includes('Let hive decide') && !answered.includes('Let hive decide'));
  assert.ok(answered.includes('>Unblock<') && answered.includes('>Put on hold<'));
  const done = issue({ stage: 'Actionable', needs_decision: true, why: 'x', answer: 'A worker says nothing is left. Close it? It said: all merged.', actions: [{ id: 'decide:close-issue', label: 'Close' }, { id: 'decide:direction', label: 'Say what is left' }] });
  assert.ok(done.includes('A worker says nothing is left. Close it?') && done.includes('>Close<') && done.includes('>Say what is left<') && !done.includes('Let hive decide'));
  for (const fact of ['claim released', 'unblocked', 'accepted', 'approved']) {
    const moved = issue({ stage: 'Actionable', needs_decision: false, fact });
    assert.deepEqual(lit(moved), ['Actionable · ' + fact]);
    assert.ok(!moved.includes('ham-lead-act'), fact);
  }
});

test('the merge queue may carry one fact: the soak left or the place in the train', () => {
  const app = load();
  const merge = { stage: 'Merge queue', needs_decision: false };
  assert.deepEqual(lit(row(app, merge, { stage: 95, soak_remaining_seconds: 240 })), ['Soaking · 4m left']);
  assert.deepEqual(lit(row(app, merge, { stage: 80, merge_train: { id: 't', position: 2, size: 12, front: 6 } })), ['Merge queue · 2nd']);
  // A member whose CI runs again keeps its seat, so the header still counts it.
  assert.deepEqual(lit(row(app, { stage: 'CI', fact: '85/86', needs_decision: false }, { stage: 80, merge_train: { id: 't', position: 2, size: 12, front: 6 } })), ['CI · 85/86 · 2nd']);
});

test('a merge train is one header line over members with no pill', () => {
  const app = load();
  const member = n => Object.assign({}, noisy, { number: n, simple: { stage: 'Merge queue', needs_decision: false }, merge_train: { id: 't', position: n, size: 12, front: 1 } });
  const items = [member(1), member(2), Object.assign({}, noisy, { number: 9, simple: { stage: 'CI', needs_decision: false } })];
  const rows = app.stageTrackerSimpleRows(items, (it, i, rail) => ({ key: String(it.number), html: app.stageTrackerSimpleRowHtml(it, [], { nowMs: NOW, items, simpleTrain: rail }) }), []);
  assert.equal(rows.length, 4);
  assert.equal(rows[0].html.replace(/<[^>]+>/g, '').trim(), 'Merge train · 12 PRs · front #1');
  for (const r of rows.slice(1)) assert.deepEqual(pills(r.html), [], r.key);
  assert.ok(rows[2].html.includes('ham-train-last') && !rows[3].html.includes('ham-train'));
  assert.equal(app.stageTrackerSimpleRows([Object.assign(member(1), { merge_train: { id: 'u', position: 1, size: 1, front: 1 } })], () => ({ key: 'x', html: '' }), []).length, 1, 'a train of one has no header');
});

// The base-refresh train as the server sends it: an owner ticket and waiting
// tickets, some of them for pull requests that left.
function refreshTrain(owner, waiting, stages) {
  const app = load({ stageTrackerAdoptOrphanPRs: items => items, stageTrackerLinkedSorted: () => [], stageTrackerTrainAccentClass: () => '', stageTrackerPreparationAge: () => '4m' });
  vm.runInContext(fs.readFileSync(path.join(__dirname, 'static-src/js/tracker-preparation.js'), 'utf8'), app);
  const open = [owner].concat(waiting).filter(t => t && t.state !== 'inactive');
  const items = open.map(t => Object.assign({}, noisy, { number: t.number, head: 'h' + t.number, simple: Object.assign({ stage: 'Merge queue', needs_decision: false }, (stages || {})[t.number]) }));
  const ticket = t => ({ number: t.number, state: t.state || 'current', head_sha: 'h' + t.number });
  const data = { items, base_preparation: [{ repo: 'acme/api', base_ref: 'v6', state: 'observed', owner: owner && ticket(owner), waiting: waiting.map(ticket) }] };
  const ordered = app.stageTrackerPreparationOrderRows(data, items, []);
  app.stageTrackerPreparationVisualSync(data, ordered, ordered, [], NOW);
  const rows = app.stageTrackerSimpleRows(ordered, (it, i, rail) => ({ key: String(it.number), html: app.stageTrackerSimpleRowHtml(it, [], { nowMs: NOW, items, simpleTrain: rail }) }), []);
  const head = rows.filter(r => r.key.startsWith('simple-train:')).map(r => r.html.replace(/<[^>]+>/g, '').trim());
  return JSON.parse(JSON.stringify({ head, rows: rows.filter(r => !r.key.startsWith('simple-train:')).map(r => [Number(r.key), lit(r.html)[0]]), detailed: app.stageTrackerPreparationHeaderHtml(vm.runInContext('_stageTrackerPreparationInline', app)[0], 'x', false).replace(/<span class="config-info[\s\S]*/, '').replace(/<[^>]+>/g, '').trim() }));
}

test('train places are 1..N over the members it has now, and the front is the 1st', () => {
  const t = n => ({ number: n }), gone = n => ({ number: n, state: 'inactive' });
  const before = refreshTrain(t(14), [t(13), t(99), t(23)]);
  assert.deepEqual(before.head, ['Merge train · 4 PRs · front #14']);
  assert.deepEqual(before.rows, [[14, 'Merge queue · 1st'], [13, 'Merge queue · 2nd'], [99, 'Merge queue · 3rd'], [23, 'Merge queue · 4th']]);
  // The front merges, and tickets of merged pull requests are still in the
  // line: everyone moves up. This is the live report: "3 PRs · front #26214"
  // over rows marked CI, 3rd and 4th.
  const after = refreshTrain(gone(14), [gone(1), t(13), gone(2), t(99), t(23), gone(3)], { 13: { stage: 'CI', fact: '85/86' } });
  assert.deepEqual(after.head, ['Merge train · 3 PRs · front #13']);
  assert.deepEqual(after.rows, [[13, 'CI · 85/86 · 1st'], [99, 'Merge queue · 2nd'], [23, 'Merge queue · 3rd']]);
  assert.equal(after.detailed, 'Merge train · 3 PRs · front: #13');
  // A new member joins at the back; no recorded front at all reads the same.
  assert.deepEqual(refreshTrain(null, [t(99), t(23), t(40)]).rows.map(r => r[1]), ['Merge queue · 1st', 'Merge queue · 2nd', 'Merge queue · 3rd']);
  // One member left is no train: no header and, off the queue, no place.
  const alone = refreshTrain(gone(14), [t(13)], { 13: { stage: 'CI' } });
  assert.deepEqual([alone.head, alone.rows], [[], [[13, 'CI']]]);
});

test('a train the lane orders names its first listed member', () => {
  const app = load();
  const member = (n, position) => Object.assign({}, noisy, { number: n, simple: { stage: 'Merge queue', needs_decision: false }, merge_train: { id: 't', position, size: 2, front: 1, members: [2, 3] } });
  const rows = app.stageTrackerSimpleRows([member(2, 1), member(3, 2)], () => ({ key: 'x', html: '' }), []);
  assert.match(rows[0].html, /Merge train · 2 PRs · front #2/);
});

test('age: the issue, the first commit, or when the PR was opened', () => {
  const app = load();
  const issue = { kind: 'issue', repo: 'acme/api', number: 3, title: 'Broken', created_at: '2026-12-03T12:00:00Z', stage_since: '2026-12-23T11:00:00Z' };
  const day = s => s.ms && Math.round((NOW - s.ms) / 86400000);
  assert.deepEqual([day(app.stageTrackerSimpleAge(issue)), app.stageTrackerSimpleAge(issue).tip], [20, 'issue opened 2026-12-03']);
  assert.deepEqual([day(app.stageTrackerSimpleAge(noisy)), app.stageTrackerSimpleAge(noisy).tip], [10, 'PR first commit 2026-12-13']);
  const late = Object.assign({}, noisy, { first_commit_at: undefined });
  assert.deepEqual([day(app.stageTrackerSimpleAge(late)), app.stageTrackerSimpleAge(late).tip], [3, 'PR opened 2026-12-20']);
  // An issue with a covering PR shows the PR's age, not its own.
  const covered = Object.assign({}, issue, { simple: { stage: 'CI', needs_decision: false, pr: 7 }, linked_prs: [{ number: 7 }] });
  const html = app.stageTrackerSimpleRowHtml(covered, [], { nowMs: NOW, items: [covered, noisy] });
  assert.match(html, /title="PR first commit 2026-12-13">10d</);
  assert.ok(html.includes('#7 Fix the thing') && html.includes('Broken'));
});

test('oldest first by that age, rows on hold after the rest', () => {
  const app = load();
  const mk = (number, created_at, marker) => ({ kind: 'issue', repo: 'a/b', number, created_at, simple: { stage: 'Open', needs_decision: false, marker } });
  const list = [mk(1, '2026-12-20T00:00:00Z'), mk(2, '2026-12-01T00:00:00Z', 'hold'), mk(3, '2026-12-10T00:00:00Z'), mk(4, '')];
  assert.equal(app.stageTrackerSimpleSort(list, list, 'desc').map(i => i.number).join(), '3,1,4,2');
});

test('everything else is behind the expander', () => {
  const app = load();
  const simple = { stage: 'Review', needs_decision: false };
  assert.ok(!row(app, simple).includes('everything else'));
  app.hamSimpleToggle('acme/api/pr#7');
  const open = row(app, simple);
  assert.ok(open.includes('everything else') && open.includes('In this stage for') && open.includes('aria-expanded="true"'));
});

test('Simple is the default; the browser choice wins over the hub default', () => {
  const app = load();
  assert.equal(app.stageTrackerSimpleOn(), true);
  app._stageTracker = { settings: { view: 'detailed' } };
  assert.equal(app.stageTrackerSimpleOn(), false);
  app.hamView('simple');
  assert.equal(app.stageTrackerSimpleOn(), true);
  assert.deepEqual([app.renders, app._stageTrackerFilter.page], [1, 1]);
});

test('a button acts on the PR the row speaks for', () => {
  const app = load();
  const issue = { kind: 'issue', repo: 'acme/api', number: 3, simple: { stage: 'Review', needs_decision: true, pr: 7 }, linked_prs: [{ number: 7 }] };
  app._stageTracker = { items: [issue, noisy] };
  assert.equal(app.stageTrackerSimpleActionItems([issue], 'decide:delegate')[0], noisy);
  assert.equal(app.stageTrackerSimpleActionItems([issue], 'hold'), null);
  assert.equal(app.stageTrackerSimpleActionItems([Object.assign({}, issue, { simple: { stage: 'CI', needs_decision: false } })], 'decide:delegate'), null);
});

test('toasts are one line and never a status code', () => {
  const app = load();
  const item = { repo: 'hivecommons/crux', number: 299 };
  const line = (result, it) => app.stageTrackerSimpleToastLine(result, it || item);
  assert.equal(line({ action: 'approved' }), 'crux#299: approved');
  assert.equal(line({ action: 'directed' }), 'crux#299: sent back for rework');
  assert.equal(line({ action: 'recommended' }), 'crux#299: left to you');
  assert.equal(line({ action: 'noop-already-applied', rule: 'small-low-risk', outcome: 'Approved at 18:29; it is still taking effect.' }), 'crux#299: Approved at 18:29; it is still taking effect.');
  assert.equal(line({ action: 'recommended', rule: 'owner-must-choose-blocked', outcome: 'The hive cannot decide this: x.' }), 'crux#299: The hive cannot decide this: x');
  assert.equal(line({ action: 'released', rule: 'stale-claim-released', outcome: 'Claim released: y.' }), 'crux#299: Claim released: y');
  assert.equal(line({ action: 'error', outcome: 'HTTP 502 from the gateway' }), 'crux#299: could not reach GitHub, try again');
  assert.equal(line({ action: 'error', outcome: 'issue is not waiting on a decision' }), 'crux#299: not done, try again');
  assert.equal(line({ action: 'error', outcome: 'HTTP 409' }, { repo: 'hivecommons/hive', number: 26333, changes_requested_by: ['Danathar'] }), 'hive#26333: not approved, old change request from Danathar is still open');
});
