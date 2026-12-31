// Every Activity Monitor filter, on a recorded /api/stage-tracker payload
// (testdata/activity_monitor_filters.json: all 144 items of a busy hive, only
// the fields the filters and the rows read). The stage chips used to be raw
// GitHub stage labels while a row lights the stage the server resolved, so
// "actionable" listed rows lit at Claimed, Open and PR in progress. These
// tests hold every filter, and every pair of them, to four promises:
//   (a) the number on a chip is the number of rows it shows,
//   (b) every row shown satisfies the filter as the row itself reads,
//   (c) the nine stage chips put every row in exactly one stage,
//   (d) shown + filtered out is the total.
// Run: node --test src/pkg/dashboard/activity_monitor_filters.test.js
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const data = JSON.parse(fs.readFileSync(path.join(__dirname, 'testdata/activity_monitor_filters.json'), 'utf8'));
const NOW = Date.parse(data.generated_at);
const STAGES = ['Open', 'Actionable', 'Claimed', 'PR in progress', 'CI', 'Review', 'Merge queue', 'Needs decision', 'On hold'];
const esc = v => String(v == null ? '' : v).replace(/[&<>"']/g, ch => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[ch]));
// Everything on a row: its item and the pull requests drawn on it.
const nestedOn = it => data.items.filter(x => x !== it && x.kind === 'pr' && it.kind === 'issue' && x.repo === it.repo && x.nested_under === it.number);

function load(store) {
  store = store || {};
  const window = { _hiveUser: 'clubanderson', _hiveGitHubLogin: 'clubanderson', location: { href: 'https://hive.example/' } };
  const ctx = {
    esc, window, URL, URLSearchParams, console, setTimeout, clearTimeout,
    localStorage: { getItem: k => (k in store ? store[k] : null), setItem: (k, v) => { store[k] = String(v); } },
    document: { getElementById: () => null, querySelector: () => null, querySelectorAll: () => [], addEventListener() {} },
    STAGE_TRACKER_ICONS: {}, STAGE_TRACKER_TERMINAL: 110, STAGE_TRACKER_ADOPT_LABEL: 'Adopt',
    stageTrackerIcon: () => '', stageTrackerRefOf: it => it.repo + '#' + it.number,
    stageTrackerItemKey: it => it.repo + '/' + it.kind + '#' + it.number,
    stageTrackerRegressionHandled: () => false,
    renderStageTracker() {},
  };
  vm.createContext(ctx);
  for (const file of ['tracker-words-stage', 'tracker-row-acted', 'tracker-waiting', 'tracker-work-mark', 'tracker-row-simple', 'tracker-people', 'tracker-filter', 'tracker-filter-state', 'tracker-row-render', 'tracker-pr-group']) {
    vm.runInContext(fs.readFileSync(path.join(__dirname, 'static-src/js', file + '.js'), 'utf8'), ctx);
  }
  vm.runInContext(fs.readFileSync(path.join(__dirname, 'static-src/js/tracker-display.js'), 'utf8').match(/function stageTrackerDisplayCapPage[\s\S]*?\n    \}/)[0], ctx);
  return ctx;
}
const app = load();
const starred = [data.items.find(it => it.kind === 'issue' && !nestedOn(it).length), data.items.find(it => it.kind === 'pr' && it.nested_under)];
const stars = new Set(starred.map(it => app.hamStarKey(it)));
const ctx = { nowMs: NOW, stages: data.stages, items: data.items, viewerLogin: 'clubanderson', starred: stars };
const F = over => Object.assign(app.stageTrackerDefaultFilter(), over);
const show = over => app.stageTrackerVisible(data.items, F(over), ctx);
const facets = over => app.stageTrackerLabelFacets(data.items, F(over), data.your_turn.count, stars, ctx);
const id = it => it.repo + '#' + it.number;
const ids = rows => Array.from(rows, id).sort();
const plain = v => JSON.parse(JSON.stringify(v));

// The row's stage, as the chips and the counts name it: the pill, else the
// lit chevron's stage — not its words, for a pull request nobody is on reads
// "PR waiting" while its stage stays "PR in progress". stageTrackerSimpleWords
// still names the stage; the row's label builder goes through it only for the
// Merge queue branch.
function drawnStage(it) {
  const state = it.simple;
  const pill = app.stageTrackerSimpleMarkerHtml(it, state).replace(/<button.*$/, '').replace(/<[^>]+>/g, '');
  if (pill === 'On hold') return pill;
  if (/^(You: |Waiting for )/.test(pill)) return 'Needs decision';
  const lit = app.stageTrackerSimpleStripHtml(state, app.stageTrackerSimpleWords(state, it, 0), id(it), false, {}).match(/<li class="ham-seg active[^>]*>(.*?)<\/li>/)[1].replace(/<[^>]+>/g, '');
  const word = lit.split(' · ')[0];
  return ['Soaking', 'Merging', 'Merged'].includes(word) ? 'Merge queue' : word;
}
const drawnAge = it => {
  const subject = app.stageTrackerSimpleSubject(it, data.items);
  return NOW - Date.parse((subject.kind === 'pr' && subject.first_commit_at) || subject.created_at);
};
const HOUR = 3600000;
const onRow = it => [it].concat(nestedOn(it));

// Every choice of every filter: { group, name, over, ok }. ok(row) is what the
// control's own words promise, written against the row, not the filter code.
const choices = [];
const add = (group, name, over, ok) => choices.push({ group, name, over, ok });
STAGES.forEach(s => add('stage', s, { stages: [s] }, it => drawnStage(it) === s));
[...new Set(data.items.map(it => it.repo))].forEach(r => add('repo', r, { repo: r }, it => it.repo === r));
[['1h', HOUR], ['1d', 24 * HOUR], ['1w', 168 * HOUR]].forEach(([k, ms]) => add('since', k, { age: k }, it => drawnAge(it) > ms));
[['stage-1h', HOUR], ['stage-1d', 24 * HOUR]].forEach(([k, ms]) => add('since', k, { age: k }, it => NOW - Date.parse(app.stageTrackerSimpleSubject(it, data.items).stage_since) > ms));
add('since', 'stale', { age: 'stale' }, () => true);
['human', 'clanker', 'hive'].forEach(k => add('author', k, { author: k }, it => onRow(it).some(m => m.author_kind === k)));
[...new Set(data.items.map(it => it.author).filter(Boolean))].concat('@me').forEach(l => add('filed by', l, { filedBy: l.toLowerCase() }, it => onRow(it).some(m => m.author === (l === '@me' ? 'clubanderson' : l))));
add('attention', 'on', { attention: true }, it => it.simple.needs_decision || onRow(it).some(m => m.modifiers.length || [45, 71, 72, 85, 90].includes(m.stage)));
add('your turn', 'on', { waitingOnYou: true }, it => onRow(it).some(m => m.waiting_on_you));
add('decisions', 'awaiting', { acted: 'awaiting' }, it => it.simple.needs_decision);
add('decisions', 'acted', { acted: 'acted' }, it => onRow(it).some(m => m.last_operator_action || (m.linked_prs || []).some(lp => lp.last_operator_action)));
add('decisions', 'stuck', { acted: 'stuck' }, () => true);
add('starred', 'on', { starred: true }, it => onRow(it).some(m => stars.has(app.hamStarKey(m))));
facets({}).all.forEach(c => add('label:' + (app.stageTrackerLabelFamily(c.label) || c.label), c.label, { labels: [c.label] }, it => c.label === 'blocked' ? app.stageTrackerParkedWord(it) === 'blocked' : onRow(it).some(m => m.labels.some(l => l.toLowerCase() === c.label))));
const prRow = data.items.find(it => it.kind === 'pr' && it.nested_under);
add('search', 'number', { q: '#' + prRow.number }, it => id(it) === prRow.repo + '#' + prRow.nested_under || (it.linked_prs || []).some(lp => lp.number === prRow.number));
add('search', 'a list of references', { q: 'nobody/else#1 ' + prRow.repo.toUpperCase() + '#' + prRow.number }, it => id(it) === prRow.repo + '#' + prRow.nested_under);
add('search', 'title', { q: 'activity monitor' }, it => JSON.stringify([it.title, it.linked_prs, it.linked_issues, nestedOn(it).map(m => m.title)]).toLowerCase().includes('activity monitor'));
add('search', 'author:', { q: 'author:' + prRow.author }, it => onRow(it).some(m => m.author === prRow.author));

const total = data.rows;
// "showing 1–15 of 15 (80 filtered out)" → [15, 80].
const line = (over, tabRows) => {
  const rows = show(over);
  const text = app.stageTrackerCountsText(app.stageTrackerPage(rows, F(over)), total, 0, null, 0, 0, 0, tabRows).showing;
  const m = text.match(/of (\d+)(?: \((\d+) filtered out\))?$/);
  return [Number(m[1]), Number(m[2] || 0)];
};

test('the payload is the busy board it claims to be', () => {
  assert.equal(data.items.length, 144);
  assert.equal(show({}).length, total, 'the default view is the rows the server counts');
  const label = it => (it.labels || []).find(l => /^stage\/\d/.test(l)) || '';
  const lag = data.items.filter(it => label(it).startsWith('stage/010') && drawnStage(it) !== 'Actionable');
  assert.ok(lag.length > 5, 'labels and lit chevrons disagree here, which is what the chips must survive');
});

test('(a) each number on a chip or in the Repo menu is the rows it shows alone', () => {
  const f = facets({});
  assert.deepEqual(plain(f.stages.map(c => c.name)), STAGES);
  f.stages.forEach(c => assert.equal(show({ stages: [c.name] }).length, c.count, c.name));
  f.all.forEach(c => assert.equal(show({ labels: [c.label] }).length, c.count, c.label));
  assert.equal(show({ starred: true }).length, f.starred.count);
  assert.equal(f.starred.count, 2);
  assert.equal(show({ waitingOnYou: true }).length, f.yourTurn.count, 'Your turn');
  assert.equal(app.stageTrackerYourTurn(data).count, f.yourTurn.count, 'the toggle, the chip and the header pill read one number');
  const repos = app.stageTrackerRepoCounts(data.items, F({}), ctx);
  repos.repos.forEach(r => assert.equal(show({ repo: r }).length, repos.byRepo[r], r));
  assert.equal(repos.all, total);
});

test('(b) every row shown reads what the filter says, and no such row is left out', () => {
  assert.deepEqual(ids(show({ acted: 'awaiting' })), ids(show({ stages: ['Needs decision'] })), 'no answer is in flight here, so both list the rows that ask');
  for (const c of choices) {
    const rows = show(c.over);
    for (const it of rows) assert.ok(c.ok(it), `${c.group} ${c.name}: ${id(it)} is shown but reads otherwise (${drawnStage(it)})`);
    if (['stale', 'stuck', 'awaiting', 'title', 'number'].includes(c.name)) continue;
    assert.deepEqual(ids(rows), ids(show({}).filter(c.ok)), `${c.group} ${c.name} misses rows`);
  }
});

test('the blocked chip lists the rows that say blocked, not every row with the label', () => {
  const labelled = show({}).filter(it => it.labels.includes('blocked'));
  const working = labelled.find(it => it.simple.stage === 'PR in progress' && !it.simple.marker);
  const held = labelled.find(it => it.simple.marker === 'hold');
  assert.ok(working && held, 'the recorded board has a row at work and a row on hold that carry the label');
  const rows = ids(show({ labels: ['blocked'] }));
  assert.ok(rows.length > 0);
  assert.ok(!rows.includes(id(working)) && !rows.includes(id(held)));
  const lists = (labels, simple) => app.stageTrackerVisible([{ kind: 'issue', repo: 'a/b', number: 1, labels, simple }], F({ labels: ['blocked'] }), ctx).length;
  assert.equal(lists(['blocked'], { stage: 'CI', pr: 2 }), 0, 'covered by a pull request whose CI runs');
  assert.equal(lists(['blocked'], { stage: 'Claimed' }), 0, 'claimed');
  assert.equal(lists(['blocked'], { stage: 'Open', marker: 'blocked', blocked: true }), 1);
  assert.equal(lists([], { stage: 'Actionable', blocked: true }), 1, 'waits for its child issues, with no label');
});

test('(c) the nine stage chips put every row of every tab in exactly one stage', () => {
  for (const kind of ['all', 'issue', 'pr']) {
    const parts = STAGES.map(s => ids(show({ kind, stages: [s] })));
    assert.deepEqual(parts.flat().sort(), ids(show({ kind })), kind);
    assert.equal(facets({ kind }).stages.reduce((n, c) => n + c.count, 0), show({ kind }).length, kind);
  }
  const held = facets({}).stages.find(c => c.name === 'On hold').count;
  assert.equal(facets({}).stages.slice(0, 8).reduce((n, c) => n + c.count, 0), total - held, 'the first eight are the rows not on hold');
  assert.deepEqual(ids(show({ stages: ['Claimed', 'CI'] })), ids(show({ stages: ['Claimed'] })).concat(ids(show({ stages: ['CI'] }))).sort(), 'two stage chips add up');
});

test('(d) shown + filtered out is the total, for every filter in every tab', () => {
  const tabs = { all: total, issue: show({ kind: 'issue' }).length, pr: show({ kind: 'pr' }).length };
  assert.equal(tabs.pr, data.open_prs, 'Pull requests lists every open PR once');
  for (const [kind, rows] of Object.entries(tabs)) {
    assert.equal(app.stageTrackerRowSet(data.items, kind).length, rows, kind);
    for (const c of choices) {
      const [shown, out] = line(Object.assign({ kind }, c.over), rows);
      assert.equal(shown, show(Object.assign({ kind }, c.over)).length);
      assert.equal(shown + out, rows, `${kind} ${c.group} ${c.name}`);
    }
  }
});

test('any two filters together show exactly the rows both show', () => {
  const alone = new Map(choices.map(c => [c, new Set(ids(show(c.over)))]));
  for (let i = 0; i < choices.length; i++) {
    const a = choices[i];
    const chips = facets(a.over);
    const chipCount = b => b.group === 'stage' ? chips.stages.find(c => c.name === b.name).count
      : b.group.startsWith('label:') ? chips.all.find(c => c.label === b.name).count : null;
    for (let j = 0; j < choices.length; j++) {
      const b = choices[j];
      if (a.group === b.group) continue;
      const both = ids(show(Object.assign({}, a.over, b.over, a.over.labels && b.over.labels ? { labels: a.over.labels.concat(b.over.labels) } : {})));
      const want = [...alone.get(a)].filter(k => alone.get(b).has(k)).sort();
      assert.deepEqual(both, want, `${a.group} ${a.name} + ${b.group} ${b.name}`);
      const n = chipCount(b);
      if (n !== null) assert.equal(n, want.length, `the ${b.name} chip while ${a.group} ${a.name} is on`);
    }
  }
});

test('each pull request is on exactly one row, and the tabs draw them sensibly', () => {
  const seen = {};
  app.stageTrackerRowSet(data.items, 'all').forEach(r => r.members.forEach(m => { seen[m.kind + id(m)] = (seen[m.kind + id(m)] || 0) + 1; }));
  assert.ok(Object.values(seen).every(n => n === 1));
  assert.equal(Object.keys(seen).length, data.items.filter(it => it.bucket !== 'hive_advisory' && it.bucket !== 'dependency_dashboard').length);
  assert.ok(show({ kind: 'issue' }).every(it => it.kind === 'issue'));
  assert.ok(show({ kind: 'pr' }).every(it => it.kind === 'pr'));
});

test('no raw stage label is a chip, and a choice nothing matches any more can still be cleared', () => {
  const html = app.stageTrackerLabelsHtml(facets({ labels: ['gone-label'], stages: ['Claimed'] }));
  assert.doesNotMatch(html, /stage\/\d/);
  assert.deepEqual([...html.matchAll(/data-arg0="stage" data-arg1="([^"]+)" aria-pressed="(\w+)"/g)].filter(m => m[2] === 'true').map(m => m[1]), ['Claimed']);
  assert.match(html, /gone-label<span class="ham-chip-n">0</);
  assert.ok(facets({}).all.every(c => !/^stage\/\d/.test(c.label)));
});

test('a filter survives a refresh and a reload; Clear filters shows everything again', () => {
  const store = {};
  const tab = load(store);
  const rowsOf = t => ids(t.stageTrackerVisible(data.items, null, ctx));
  tab.hamFilter('stage', 'Claimed');
  tab.hamFilter('stage', 'CI');
  tab.hamFilter('repo', 'hivecommons/hive');
  tab.hamFilter('sort', 'newest');
  const want = ids(show({ stages: ['Claimed', 'CI'], repo: 'hivecommons/hive' }));
  assert.ok(want.length > 0 && want.length < total);
  assert.deepEqual(rowsOf(tab), want);
  assert.deepEqual(ids(tab.stageTrackerVisible(JSON.parse(JSON.stringify(data.items)), null, ctx)), want, 'the next payload');
  const reloaded = load(store);
  reloaded.stageTrackerLoadFilter();
  assert.deepEqual(rowsOf(reloaded), want, 'a reload');
  reloaded.hamFilter('stage', 'CI');
  assert.deepEqual(rowsOf(reloaded), ids(show({ stages: ['Claimed'], repo: 'hivecommons/hive' })), 'a second press takes the chip off');
  reloaded.hamFilter('reset');
  assert.equal(rowsOf(reloaded).length, total);
  assert.equal(reloaded.stageTrackerFilterActive(vm.runInContext('_stageTrackerFilter', reloaded)), false);
  assert.equal(vm.runInContext('_stageTrackerFilter.sort', reloaded), 'newest', 'sort and page size are not filters');
});

test('a saved raw stage label or On hold flag becomes the matching stage chip', () => {
  const store = { 'hive-activity-monitor-filter': JSON.stringify({ labels: ['stage/010-actionable', 'bug', 'stage/085-needs-decision'], onHold: true }) };
  const tab = load(store);
  tab.stageTrackerLoadFilter();
  const f = plain(vm.runInContext('_stageTrackerFilter', tab));
  assert.deepEqual([f.stages, f.labels, f.onHold], [['Actionable', 'Needs decision', 'On hold'], ['bug'], false]);
  assert.deepEqual(plain(app.stageTrackerNormalizeFilter({ stages: STAGES }).stages), STAGES, 'the filter and the chips know the same nine names');
});

test('paging and grouping show every row once', () => {
  const rows = show({});
  for (const size of [25, 50, 100]) {
    const pages = Math.ceil(rows.length / size);
    const seen = [];
    for (let page = 1; page <= pages; page++) seen.push(...app.stageTrackerPage(rows, F({ size, page })).rows);
    assert.deepEqual(seen.map(id), Array.from(rows, id), 'per page ' + size);
  }
  const people = app.stageTrackerPersonGroups(rows, {});
  assert.deepEqual(ids(people.flatMap(g => g.rows)), ids(rows));
  assert.equal(app.stageTrackerGroupPage(people, F({})).total, total);
});

test('the direction arrow turns the age order around and leaves rows on hold last', () => {
  const rows = show({});
  const free = dir => app.stageTrackerSimpleSort(rows, data.items, dir).filter(it => it.simple.marker !== 'hold').map(drawnAge);
  assert.deepEqual(free('desc'), free('desc').slice().sort((a, b) => b - a), 'oldest first');
  assert.deepEqual(free('asc'), free('asc').slice().sort((a, b) => a - b), 'newest first');
  for (const dir of ['asc', 'desc']) {
    const held = app.stageTrackerSimpleSort(rows, data.items, dir).map(it => it.simple.marker === 'hold');
    assert.equal(held.indexOf(true), held.length - held.filter(Boolean).length);
  }
});

// ---- issues fixed by one pull request (tracker-pr-group.js) ----
// The recorded board, with ten more of its issues fixed by one of its pull
// requests. The rows are still the issues: the line over them is a heading.
const grouped = (() => {
  const items = plain(data.items);
  const pr = items.find(it => it.kind === 'pr' && it.nested_under && it.simple.stage !== 'Open' && it.simple.marker !== 'hold');
  const issues = items.filter(it => it.kind === 'issue' && it.repo === pr.repo && !it.simple.pr && !nestedOn(it).length && it.bucket !== 'hive_advisory' && it.bucket !== 'dependency_dashboard' && !it.review_note_of).slice(0, 10);
  issues.forEach(it => {
    it.linked_prs = [{ number: pr.number, title: pr.title, stage: pr.stage, drawn_under: pr.nested_under }];
    it.simple = Object.assign({}, pr.simple, { pr: pr.number, needs_decision: false });
  });
  return { items, pr, size: issues.length + 1 };
})();
const showGrouped = over => app.stageTrackerVisible(grouped.items, F(over), Object.assign({}, ctx, { items: grouped.items }));
const foldOf = rows => app.stageTrackerPRGroupFold(rows, app.stageTrackerPRGroups(grouped.items));

test('a group changes no count: its issues are the rows, for every filter', () => {
  const key = app.stageTrackerItemKey(grouped.pr);
  for (const over of [{}, { kind: 'issue' }].concat(choices.map(c => c.over))) {
    const rows = showGrouped(over);
    const { rows: entries, units } = foldOf(rows);
    const drawn = entries.flatMap(it => app.stageTrackerPRGroupMembers(it, units));
    assert.deepEqual(ids(drawn), ids(rows), JSON.stringify(over));
    const page = app.stageTrackerPage(entries, F(over), it => app.stageTrackerPRGroupMembers(it, units).length);
    assert.equal(page.total, rows.length, 'the showing line counts the same rows');
    const unit = [...units.values()].find(u => u.group.key === key);
    const members = rows.filter(it => it.kind === 'issue' && Number(it.simple.pr) === grouped.pr.number);
    assert.equal(unit ? unit.issues.length : 0, members.length, 'only the issues that match are drawn');
    if (unit) assert.equal(unit.group.issues.length, grouped.size, 'the heading still names all of them');
  }
  const c = Object.assign({}, ctx, { items: grouped.items });
  const f = app.stageTrackerLabelFacets(grouped.items, F({}), 0, stars, c);
  f.stages.forEach(s => assert.equal(showGrouped({ stages: [s.name] }).length, s.count, s.name));
  assert.equal(f.stages.reduce((n, s) => n + s.count, 0), showGrouped({}).length, 'every issue is in one stage');
});

test('a group is never split across pages, and the pages still show every row once', () => {
  const { rows: entries, units } = foldOf(showGrouped({}));
  const membersOf = it => app.stageTrackerPRGroupMembers(it, units);
  const weightOf = it => membersOf(it).length;
  const groupings = {
    flat: f => app.stageTrackerPage(entries, f, weightOf),
    person: f => app.stageTrackerGroupPage(app.stageTrackerPersonGroups(entries, { membersOf }), f, weightOf),
  };
  for (const [name, pageOf] of Object.entries(groupings)) {
    const seen = [];
    let next = 1, last = 1;
    for (let page = 1; page <= last; page++) {
      const p = pageOf(F({ size: 25, page }));
      last = p.pages;
      const rows = p.rows.map(e => (e.group && !e.kind ? e.item : e)).filter(Boolean).flatMap(membersOf);
      assert.deepEqual([p.from, p.to], [next, next + rows.length - 1], name);
      assert.ok(rows.length <= 25, name);
      assert.equal(p.total, showGrouped({}).length, name);
      next += rows.length;
      seen.push(...rows);
    }
    assert.deepEqual(ids(seen), ids(showGrouped({})), name);
  }
  const wall = app.stageTrackerDisplayCapPage(entries, 5, weightOf);
  assert.deepEqual([wall.rows.length, wall.to + wall.more, wall.total], [5, showGrouped({}).length, showGrouped({}).length], 'a TV draws a group as one line and counts its issues');
  assert.deepEqual(plain(app.stageTrackerUnitPages([24, 3, 1, 40, 2], 25)), [
    { page: 1, from: 1, to: 24 }, { page: 2, from: 25, to: 27 }, { page: 2, from: 28, to: 28 }, { page: 3, from: 29, to: 68 }, { page: 4, from: 69, to: 70 }], 'a group larger than a page has one to itself');
});

test('a group stands where its first issue sorts', () => {
  const sorted = app.stageTrackerSimpleSort(showGrouped({}), grouped.items, 'desc');
  const { rows: entries, units } = foldOf(sorted);
  const lead = entries.find(it => units.get(app.stageTrackerItemKey(it))?.group.number === grouped.pr.number);
  const before = sorted.slice(0, sorted.findIndex(it => Number(it.simple.pr) === grouped.pr.number)).map(id);
  assert.deepEqual(entries.slice(0, entries.indexOf(lead)).flatMap(it => app.stageTrackerPRGroupMembers(it, units)).map(id).sort(), before.sort());
});
