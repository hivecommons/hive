// CI exercises the shipped projection and actual root/nested row renderers.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const source = name => fs.readFileSync(path.join(__dirname, 'static-src/js', name + '.js'), 'utf8');
const fn = (file, name) => {
  const found = source(file).match(new RegExp('function ' + name + '\\([^\\n]*\\) \\{[^\\n]*\\}\\s*(?:\\n|$)'))
    || source(file).match(new RegExp('function ' + name + '\\([^\\n]*\\) \\{[\\s\\S]*?\\n    \\}'));
  assert.ok(found, name);
  return found[0];
};
const NOW = Date.parse('2026-10-31T01:00:00Z');
const REPO = 'hivecommons/hive';
const esc = value => String(value).replace(/[&<>"']/g, ch => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[ch]));
const plain = value => JSON.parse(JSON.stringify(value));

function load() {
  const elements = new Map();
  const ctx = vm.createContext({
    console, Date, esc, document: { getElementById: id => elements.get(id) || null },
    STAGE_TRACKER_TERMINAL: 100, STAGE_TRACKER_PR_COLUMN: 40,
    STAGE_TRACKER_PATH: [0, 10, 20, 40, 50, 80],
    STAGE_TRACKER_LINKED_GLYPH: '<span class="ham-linked-ico">↳</span>',
    STAGE_TRACKER_SOFT_LINK_TIP: 'soft link',
    stageTrackerAnchor: stage => Number(stage) || 0,
    stageTrackerLeadStage: it => it.stage,
    stageTrackerAttentionTier: () => 1, stageTrackerNormalizeFilter: f => f,
    stageTrackerTrainKey: it => it && it.merge_train ? it.merge_train.id : '',
    stageTrackerTrainRowClass: it => it.merge_train ? ' ham-train ham-train-k0' : '',
    stageTrackerPRRef: (n, url, kind, author, title) => `<a href="${esc(url)}">#${n} ${esc(title || '')}</a>`,
    stageTrackerPRPillsHtml: ref => ref,
    stageTrackerTitleHtml: title => `<span class="ham-title">${esc(title)}</span>`,
    stageTrackerTooltip: it => it.caption || '',
    stageTrackerLinkedTip: () => 'linked PR',
    stageTrackerIcon: () => '',
    stageTrackerActedBadgeHtml: () => '',
    stageTrackerRowToolsHtml: () => '<span class="ham-row-tools"></span>',
    stageTrackerMoveAttrs: () => '',
    stageTrackerSinceHtml: () => '<span class="ham-since"></span>',
    stageTrackerCurrentStageHtml: it => `<span class="ham-current-stage">${it.stage}</span>`,
    stageTrackerStripItems: (it, stages, range) => `<li data-stage="${it.stage}" data-range="${esc(JSON.stringify(range))}"></li>`,
    stageTrackerEventHtml: (key, near) => near && near.events && near.events[key] ? `<p class="cue-event">${esc(near.events[key].text)}</p>` : '',
  });
  const core = source('tracker-words-core');
  for (const name of ['STAGE_TRACKER_TRAIN_ICON_PATH', 'STAGE_TRACKER_TRAIN_ICON_TITLE', 'STAGE_TRACKER_TRAIN_ACCENTS']) {
    const found = core.match(new RegExp('const ' + name + ' = [^\\n]+'));
    assert.ok(found, name);
    vm.runInContext(found[0], ctx);
  }
  for (const name of ['stageTrackerTrainIconHtml', 'stageTrackerTrainAccentClass', 'stageTrackerOrdinal']) vm.runInContext(fn('tracker-words-core', name), ctx);
  for (const name of ['stageTrackerLinkedSuperseder', 'stageTrackerLinkedSupersededGone', 'stageTrackerLinkedSupersededText', 'stageTrackerLinkedSupersededTip']) vm.runInContext(fn('tracker-words-gate', name), ctx);
  for (const name of ['stageTrackerPRKey', 'stageTrackerItemKey', 'stageTrackerRowPRKeys']) vm.runInContext(fn('tracker-merged', name), ctx);
  for (const name of ['stageTrackerLinkedPRItem', 'stageTrackerLinkedPROpen', 'stageTrackerLinkedDrawnHere', 'stageTrackerLinkedSorted', 'stageTrackerAdoptOrphanPRs', 'stageTrackerHeadColsHtml', 'stageTrackerSubRowHtml', 'stageTrackerBasePillHtml']) vm.runInContext(fn('tracker-row-layout', name), ctx);
  vm.runInContext(fn('tracker-row-render', 'stageTrackerRowHtml'), ctx);
  for (const name of ['stageTrackerPreparationWord', 'stageTrackerPreparationAge', 'stageTrackerPreparationChipHtml']) vm.runInContext(fn('tracker-queue', name), ctx);
  for (const name of ['stageTrackerSort', 'stageTrackerPage', 'stageTrackerPRIssueSlot']) vm.runInContext(fn('tracker-filter', name), ctx);
  ctx.stageTrackerChipsHtml = item => ctx.stageTrackerPreparationChipHtml(item);
  vm.runInContext(source('tracker-preparation'), ctx);
  return { ctx, elements };
}
function fixture() {
  const pr = (number, stage, caption) => ({ kind: 'pr', repo: REPO, number, stage, caption, state: 'open',
    head: 'head-' + number, base_ref: 'v5', title: 'PR ' + number, url: 'https://github.com/' + REPO + '/pull/' + number,
    created_at: '2026-10-30T00:00:00Z' });
  const owner = pr(45, 70, 'Review swarm requested; waiting for a verdict on the current head');
  const first = pr(9, 50, 'CI · checks pending');
  const second = pr(2, 70, 'Review · exact-head bundle pending');
  const ticket = (it, role) => ({ role, number: it.number, state: 'current', head_sha: it.head,
    current_head: it.head, since: '2026-10-31T00:30:00Z', pipeline: it.caption,
    detail: 'Ticket matches the current open PR snapshot', ...(role === 'waiting' ? { behind: owner.number } : {}) });
  const q = { repo: REPO, base_ref: 'v5', state: 'observed', observed_at: '2026-10-31T00:59:00Z',
    owner: ticket(owner, 'owner'), waiting: [ticket(first, 'waiting'), ticket(second, 'waiting')] };
  owner.preparation = q.owner; first.preparation = q.waiting[0]; second.preparation = q.waiting[1];
  return { owner, first, second, q, data: { items: [second, first, owner], base_preparation: [q] } };
}
function render(ctx, f, page = f.data.items, listed = page, events = {}) {
  ctx.stageTrackerPreparationVisualSync(f.data, listed, page, [], NOW);
  const items = ctx.stageTrackerAdoptOrphanPRs(page);
  const rows = items.map((item, i) => ({ key: ctx.stageTrackerItemKey(item),
    html: ctx.stageTrackerRowHtml(item, [], { nowMs: NOW, events, prevRow: items[i - 1], nextRow: items[i + 1] }) }));
  return plain(ctx.stageTrackerPreparationInlineRows(rows, items, []));
}
function content(rows) { return rows.map(row => row.html).join(''); }
function rootKeys(rows) { return rows.filter(row => !row.key.startsWith('preparation')).map(row => row.key); }
function rootRow(rows, number, kind = 'pr') {
  const row = rows.find(row => row.key === REPO + '/' + kind + '#' + number);
  assert.ok(row, 'actual ' + kind + ' row #' + number);
  return row;
}
function model(ctx, f, listed = f.data.items, page = listed) {
  return ctx.stageTrackerPreparationVisualModel(f.data, listed, page, []);
}

test('original compact pill and connector decorate actual rows with FIFO help and live comments, not copied cards', () => {
  const { ctx } = load(), f = fixture(), before = plain(f.data);
  const rows = render(ctx, f, [f.owner, f.first, f.second]), html = content(rows);
  assert.deepEqual(rootKeys(rows), [45, 9, 2].map(n => REPO + '/pr#' + n));
  assert.equal(rows[0].key, 'preparation:' + REPO + '/pr#45');
  assert.match(rows[0].html, /ham-train-head ham-train-k3 ham-preparation-head/);
  assert.match(rows[0].html, /ham-train-chip.*Merge train · one at a time · 3 PRs · front: #45/);
  assert.match(rows[1].html, /class="ham-row ham-train ham-train-k3 ham-preparation-member ham-train-front"/);
  assert.match(rows[2].html, /class="ham-row ham-train ham-train-k3 ham-preparation-member"/);
  assert.match(rows[3].html, /ham-train-last/);
  assert.match(rows[1].html, /data-ham-stage="70"/);
  assert.match(rows[2].html, /data-ham-stage="50"/);
  assert.match(rows[2].html, /CI · checks pending · queued for base refresh behind PR #45 · ticket issued 30m ago/);
  assert.match(rows[1].html, /Review swarm requested; waiting for a verdict on the current head · refreshing on the new base/);
  assert.match(rows[3].html, /merge train · 3rd of 3/);
  assert.doesNotMatch(html, /<li class="ham-preparation|<section|ham-preparation-rail|Preparation owner · unverified|data-ham-train=|overlapping files|Ready for merge/);
  assert.deepEqual(plain(f.data), before);
});

test('preparation FIFO overrides custom row sort before pagination without mutating its input', () => {
  const { ctx } = load(), f = fixture();
  const ordered = ctx.stageTrackerSort(f.data.items, [], { sort: 'number', dir: 'asc' });
  const original = plain(ordered);
  const prepared = ctx.stageTrackerPreparationOrderRows(f.data, ordered, []);
  const page = ctx.stageTrackerPage(prepared, { size: 25, page: 1 });
  const before = plain(page), rows = render(ctx, f, page.rows, ordered);
  assert.deepEqual(plain(ordered), original);
  assert.deepEqual(plain(page), before);
  assert.deepEqual(rootKeys(rows), [45, 9, 2].map(n => REPO + '/pr#' + n));
  assert.equal(rows.filter(row => row.key.startsWith('preparation:')).length, 1);
  assert.doesNotMatch(content(rows), /continuation/);
  const members = rows.filter(row => !row.key.startsWith('preparation:'));
  for (const row of members.slice(0, -1)) assert.doesNotMatch(row.html, /ham-train-last|ham-preparation-gap/);
  assert.match(members.at(-1).html, /ham-train-last/);
  assert.deepEqual(plain(model(ctx, f)[0].waiting.map(e => [e.ticket.number, e.position])), [[9, 1], [2, 2]]);
});

test('scrambled preparation units form one front-first block while nonmembers retain their relative order', () => {
  const { ctx } = load(), f = fixture();
  const others = [81, 82, 83].map(number => ({ ...f.first, number, preparation: null, head: 'other-' + number }));
  const source = [others[0], f.second, others[1], f.owner, others[2], f.first];
  f.data.items = source;
  const before = plain(source);
  const ordered = ctx.stageTrackerPreparationOrderRows(f.data, source, []);
  assert.deepEqual(plain(ordered.map(it => it.number)), [81, 45, 9, 2, 82, 83]);
  assert.equal(new Set(ordered).size, source.length);
  assert.deepEqual(plain(source), before);
  const rows = render(ctx, f, ordered);
  assert.equal(rows.filter(row => row.key.startsWith('preparation:')).length, 1);
  for (const other of others) assert.doesNotMatch(rootRow(rows, other.number).html, /ham-preparation-member|ham-preparation-node/);
});

test('a nested front moves its complete issue unit and preserves unrelated children without duplicate PR rows', () => {
  const { ctx } = load(), f = fixture();
  const unrelated = { ...f.first, number: 84, head: 'unrelated', preparation: null };
  const issue = { kind: 'issue', repo: REPO, number: 500, stage: 40, linked_prs: [unrelated, f.owner] };
  f.data.items = [f.second, issue, f.first];
  const before = plain(f.data);
  const ordered = ctx.stageTrackerPreparationOrderRows(f.data, f.data.items, []);
  assert.deepEqual(plain(ordered.map(it => [it.kind, it.number])), [['issue', 500], ['pr', 9], ['pr', 2]]);
  assert.deepEqual(plain(issue.linked_prs.map(it => it.number)), [84, 45]);
  assert.deepEqual(plain(f.data), before);
  const rows = render(ctx, f, ordered), html = content(rows);
  assert.deepEqual(rootKeys(rows), [REPO + '/issue#500', REPO + '/pr#9', REPO + '/pr#2']);
  assert.equal((html.match(/data-ham-sub-key="hivecommons\/hive\/pr#45"/g) || []).length, 1);
  assert.doesNotMatch(html, /data-ham-key="hivecommons\/hive\/pr#45"/);
});

test('nested preparation children follow FIFO as one block while nonmember siblings keep their original order', () => {
  const { ctx } = load(), f = fixture();
  const others = [85, 86].map(number => ({ ...f.first, number, preparation: null, head: 'other-' + number }));
  const issue = { kind: 'issue', repo: REPO, number: 501, stage: 40,
    linked_prs: [others[0], f.second, others[1], f.owner, f.first] };
  f.data.items = [issue];
  ctx.stageTrackerPreparationVisualSync(f.data, f.data.items, f.data.items, [], NOW);
  const ordered = ctx.stageTrackerPreparationOrderLinked(issue.linked_prs, issue);
  assert.deepEqual(plain(ordered.map(lp => lp.number)), [85, 45, 9, 2, 86]);
  assert.deepEqual(plain(issue.linked_prs.map(lp => lp.number)), [85, 2, 86, 45, 9]);
});

test('missing, closed and stale recorded fronts never become verified owners or fabricated rows when ordering', () => {
  for (const state of ['missing', 'closed', 'stale']) {
    const { ctx } = load(), f = fixture();
    if (state === 'missing') f.data.items = [f.second, f.first];
    if (state === 'closed') f.owner.state = 'closed';
    if (state === 'stale') f.owner.head = 'new-owner-head';
    const ordered = ctx.stageTrackerPreparationOrderRows(f.data, f.data.items, []);
    assert.equal(new Set(ordered).size, f.data.items.length, state);
    if (state === 'missing') assert.deepEqual(plain(ordered.map(it => it.number)), [9, 2]);
    const rows = render(ctx, f, ordered), html = content(rows);
    assert.doesNotMatch(html, /ham-train-front/);
    assert.match(rows.find(row => row.key.startsWith('preparation:')).html, /recorded front: #45/);
    if (state === 'missing') assert.doesNotMatch(html, /data-ham-key="hivecommons\/hive\/pr#45"/);
    if (state === 'stale') assert.match(rootRow(rows, 45).html, /ham-preparation-unverified/);
  }
});

test('unrelated rows terminate rails; filtered FIFO gaps use dashed continuation without inventing adjacency', () => {
  const { ctx } = load(), f = fixture();
  const other = { ...f.first, number: 80, head: 'other', preparation: null };
  f.data.items.push(other);
  let rows = render(ctx, f, [f.owner, other, f.first, f.second]);
  assert.match(rootRow(rows, 45).html, /ham-train-last/);
  assert.doesNotMatch(rootRow(rows, 80).html, /ham-preparation-member|ham-preparation-node/);
  assert.equal(rows.filter(row => row.key.startsWith('preparation:')).length, 2);
  rows = render(ctx, f, [f.owner, f.second], [f.owner, f.second]);
  assert.match(rootRow(rows, 2).html, /ham-preparation-gap/);
  assert.match(rows[0].html, /2 of 3 PRs here/);
  assert.match(rows[0].html, /#9 · merge train · 2nd of 3 · hidden by filters/);
  assert.deepEqual(rootKeys(rows), [45, 2].map(n => REPO + '/pr#' + n));
});

test('off-page owner remains truthful in compact header/help with real waiting ordinal', () => {
  const { ctx } = load(), f = fixture();
  const rows = render(ctx, f, [f.second], [f.owner, f.second]);
  assert.match(rows[0].html, /1 of 3 PRs here · front: #45/);
  assert.match(rows[0].html, /#45 · merge train · 1st of 3 · refreshing on the new base · another page or collapsed repo/);
  assert.match(rows[1].html, /merge train · 3rd of 3/);
  assert.equal(rootKeys(rows).length, 1);
});

// hivecommons/hive#26491: a train header with zero members on the page draws
// nothing. The board floated "Merge train · 0 of 9 PRs here" above an issue
// row with no pull request; a header earns its line only above members the
// page draws, and the only permitted train term is "merge train".
test('a train header with zero members on the page draws nothing', () => {
  const { ctx } = load(), f = fixture();
  const issue = { kind: 'issue', repo: REPO, number: 500, stage: 20, linked_prs: [] };
  const rows = render(ctx, f, [issue], f.data.items);
  assert.deepEqual(rootKeys(rows), [REPO + '/issue#500']);
  assert.doesNotMatch(content(rows), /ham-preparation-head/);
  assert.doesNotMatch(content(rows), /0 of 3 PRs here|0 confirmed PRs/);
  assert.doesNotMatch(content(rows), /Preparation train/);
  // The unavailable snapshot still explains itself: the missing-rows header
  // is for a queue that cannot be read, not for one that is merely elsewhere.
  f.q.state = 'unavailable';
  f.q.message = 'durable snapshot read failed';
  const unreadable = render(ctx, f, [issue], f.data.items);
  assert.match(content(unreadable), /Merge train · unavailable/);
});

test('preparation commentary deduplicates the exact canonical clause, not a different owner-number prefix', () => {
  const { ctx } = load(), f = fixture();
  f.first.caption = 'Review swarm requested; waiting for a verdict on the current head — queued for base refresh behind PR #45';
  let html = rootRow(render(ctx, f, [f.owner, f.first, f.second]), 9).html;
  let body = html.match(/ham-preparation-comment"><span class="cue-event-body">([^<]*)/)[1];
  assert.equal((body.match(/queued for base refresh behind PR #45/g) || []).length, 1);
  f.first.caption = 'Review pending — queued for base refresh behind PR #4';
  html = rootRow(render(ctx, f, [f.owner, f.first, f.second]), 9).html;
  body = html.match(/ham-preparation-comment"><span class="cue-event-body">([^<]*)/)[1];
  assert.match(body, /behind PR #4 · queued for base refresh behind PR #45/);
});

test('release/handoff clears former owner decoration and pill suppression; readmission preserves durable FIFO', () => {
  const { ctx } = load(), f = fixture();
  render(ctx, f);
  assert.equal(ctx.stageTrackerPreparationChipHtml(f.first), '');
  f.q.owner = { ...f.first.preparation, role: 'owner' };
  f.first.preparation = f.q.owner;
  f.q.waiting = [f.second.preparation];
  f.second.preparation.behind = f.first.number;
  const rows = render(ctx, f, [f.first, f.second, f.owner]);
  assert.match(rows[0].html, /front: #9/);
  assert.doesNotMatch(rootRow(rows, 45).html, /ham-preparation-member/);
  assert.equal(ctx.stageTrackerPreparationRepresented(f.owner), false);
  f.q.waiting.push({ ...f.owner.preparation, role: 'waiting', behind: 9 });
  assert.deepEqual(plain(model(ctx, f)[0].waiting.map(e => e.ticket.number)), [2, 45]);
});

test('unverified owner gets a hollow node and concise current commentary, never old-head review proof or redundant badge', () => {
  const { ctx } = load(), f = fixture();
  f.owner.head = 'refreshed';
  f.q.owner.state = 'unverified'; f.q.owner.current_head = f.owner.head;
  f.q.owner.detail = 'Head changed; current preparation unverified';
  f.q.owner.pipeline = 'OLD HEAD APPROVED';
  const rows = render(ctx, f, [f.owner, f.first, f.second]);
  assert.match(rows[0].html, /2 confirmed PRs · recorded front: #45/);
  assert.match(rows[1].html, /ham-preparation-unverified/);
  assert.doesNotMatch(rows[1].html, /ham-train-front|OLD HEAD APPROVED|<span class="ham-badge"/);
  assert.match(rows[1].html, /Recorded first for the base refresh · ticket issued for an earlier head · re-checked on refresh/);
  assert.match(rows[1].html, /Review swarm requested; waiting for a verdict on the current head/);
  assert.equal(ctx.stageTrackerPreparationChipHtml(f.owner), '');
});

// hivecommons/hive#17335: @Karibhou pushed c15a343 to PR #17308 while its
// base-refresh ticket was still recorded for the old head. The detail line
// read "push seen 3m ago → CI/re-review queued · Recorded preparation owner ·
// unverified · Head changed; current preparation unverified · ticket age 4m".
test('a push during review reads in operator words: no "preparation", no "unverified", said once', () => {
  const { ctx } = load(), f = fixture();
  f.owner.head = 'c15a343f00d';
  f.owner.caption = 'push seen 3m ago → CI/re-review queued';
  f.owner.push = { state: 'pushed', login: 'Karibhou', sha: 'c15a343f00d', since: new Date(NOW - 3 * 60000).toISOString(), next: 're-review' };
  f.owner.ci_activity = { head: f.owner.head, state: 'running', active: true, checks_passed: 7, checks_total: 11 };
  f.q.owner.state = 'unverified'; f.q.owner.current_head = f.owner.head;
  f.q.owner.detail = 'Head changed; current preparation unverified';
  f.q.owner.since = new Date(NOW - 4 * 60000).toISOString();
  const html = render(ctx, f, [f.owner, f.first, f.second])[1].html;
  const comment = html.match(/<div class="cue-event ham-preparation-comment"><span class="cue-event-body">(.*?)<\/span><\/div>/)[1];
  assert.equal(comment, 'New push c15a343 by @Karibhou 3m ago → CI running, review will rerun · previous review no longer applies · Recorded first for the base refresh · ticket issued for an earlier head · re-checked on c15a343 · ticket issued 4m ago');
  assert.doesNotMatch(comment, /preparation|unverified|ticket age|Head changed/i);
  assert.equal((comment.match(/no longer applies|not yet confirmed|earlier head/g) || []).length, 2, 'each signal said once');
  // The popover / help keep the same words.
  assert.doesNotMatch(ctx.stageTrackerPreparationHelp(model(ctx, f)[0]), /\bunverified\b|ticket age|current preparation/);
});

// hivecommons/hive#26485: the footer read "queued for base refresh · owner
// unknown"; a fragment that only states an unknown is left out.
test('the row comment and the help leave unknowns out', () => {
  const { ctx } = load(), f = fixture();
  delete f.q.waiting[0].behind; delete f.q.waiting[0].since;
  f.first.caption = 'A human decision is owed';
  const html = content(render(ctx, f));
  assert.match(html, /cue-event-body">A human decision is owed · queued for base refresh</);
  assert.doesNotMatch(html, /owner unknown|ticket time unknown|blocker unknown|head unknown/);
  for (const detail of ['Current head unknown', 'Ticket age unknown']) {
    assert.equal(ctx.stageTrackerPreparationPlainDetail({ ticket: { detail } }), '', detail);
  }
});

test('unknown predecessor and exact repo/base/head mismatches never fabricate confirmed positions', () => {
  for (const change of [
    f => { f.first.head = 'new-head'; }, f => { f.first.base_ref = 'other'; },
    f => { f.first.repo = 'someone/else'; }, f => { f.first.preparation.current_head = 'other'; },
    f => { f.data.items = [f.owner, f.second]; },
  ]) {
    const { ctx } = load(), f = fixture(); change(f);
    const group = model(ctx, f)[0];
    assert.ok(group.unverified.some(e => e.ticket.number === 9));
    assert.equal(group.waiting[0].position, 0);
    assert.match(content(render(ctx, f)), /merge train · (?:\d\w\w, )?position not yet confirmed/);
  }
});

test('inactive, closed, held and draft candidates do not become active rail members', () => {
  for (const change of [
    f => { f.q.waiting[0].state = 'inactive'; },
    f => { f.first.state = 'closed'; }, f => { f.first.hold = { reason: 'human' }; },
    f => { f.first.modifiers = ['draft']; },
  ]) {
    const { ctx } = load(), f = fixture(); change(f);
    const group = model(ctx, f)[0];
    assert.equal(group.inactive, 1);
    assert.deepEqual(plain(group.waiting.map(e => [e.ticket.number, e.position])), [[2, 1]]);
    const rows = render(ctx, f);
    assert.doesNotMatch(rootRow(rows, 9).html, /ham-preparation-member/);
  }
});

test('multiple/shared issue trees keep their actual nested rows and PR stages without duplication or reparenting', () => {
  const { ctx } = load(), f = fixture();
  const issue = { kind: 'issue', repo: REPO, number: 500, stage: 40, title: 'linked issue',
    linked_prs: [{ ...f.first, drawn_under: 500 }, { ...f.second, drawn_under: 500 }] };
  const other = { ...issue, number: 501, linked_prs: issue.linked_prs.map(lp => ({ ...lp })) };
  f.data.items = [issue, other, f.owner];
  const before = plain(f.data), rows = render(ctx, f), html = content(rows);
  assert.deepEqual(rootKeys(rows), [REPO + '/issue#500', REPO + '/issue#501', REPO + '/pr#45']);
  assert.equal((html.match(/data-ham-sub-key="/g) || []).length, 2);
  assert.match(html, /data-ham-stage="50" data-ham-sub-key="hivecommons\/hive\/pr#9"/);
  assert.match(html, /data-ham-stage="70" data-ham-sub-key="hivecommons\/hive\/pr#2"/);
  assert.match(html, /shown under issue #500/);
  assert.deepEqual(plain(f.data), before);
  assert.doesNotMatch(rootRow(rows, 500, 'issue').html, /ham-preparation-gap/);
});

test('mixed linked trees mark only preparation children and stop before an unrelated child', () => {
  const { ctx } = load(), f = fixture();
  const unrelated = { ...f.first, number: 80, stage: 60, preparation: null, head: 'other' };
  const issue = { kind: 'issue', repo: REPO, number: 500, stage: 40, linked_prs: [f.first, unrelated, f.second] };
  f.data.items = [issue, f.owner];
  const html = content(render(ctx, f));
  assert.equal((html.match(/data-ham-sub-key="/g) || []).length, 3);
  assert.match(html, /<div class="ham-row" tabindex="0" data-ham-kind="issue"/);
  assert.match(html, /class="ham-sub ham-train ham-train-k3 ham-preparation-member ham-train-last" data-ham-kind="pr" data-ham-stage="70"/);
  assert.match(html, /class="ham-sub" data-ham-kind="pr" data-ham-stage="60"/);
  assert.equal((html.match(/ham-preparation-node/g) || []).length, 3);
});

test('single covering PR retains the original issue stage and PR-driven strip; its queue note names the actual issue', () => {
  const { ctx } = load(), f = fixture();
  const issue = { kind: 'issue', repo: REPO, number: 500, stage: 40, linked_prs: [f.first] };
  f.data.items = [issue, f.owner, f.second];
  const html = rootRow(render(ctx, f), 500, 'issue').html;
  assert.match(html, /data-ham-kind="issue".*data-ham-stage="40"/);
  assert.match(html, /data-stage="50"/);
  assert.match(html, /shown under issue #500/);
  assert.doesNotMatch(html, /data-ham-sub-key=|<span class="ham-badge"/);
});

test('still-rendered closed children prevent a parent rail through unrelated work', () => {
  const { ctx } = load(), f = fixture();
  const closed = { ...f.first, number: 80, stage: 75, state: 'closed', head: 'closed', preparation: null, superseded_by: f.first.number };
  const issue = { kind: 'issue', repo: REPO, number: 500, stage: 40, linked_prs: [f.first, closed] };
  f.data.items = [issue, f.owner, f.second];
  const html = rootRow(render(ctx, f), 500, 'issue').html;
  assert.match(html, /<div class="ham-row" tabindex="0" data-ham-kind="issue"/);
  assert.match(html, /class="ham-sub ham-sub-superseded" data-ham-kind="pr" data-ham-stage="75"/);
  assert.match(html, /superseded · closed · hive adopted → #9/);
  assert.match(html, /class="ham-sub ham-train ham-train-k3 ham-preparation-member ham-train-last"/);
  assert.equal((html.match(/ham-preparation-node/g) || []).length, 1);
});

test('real ready/native train attributes and rails remain untouched rather than claiming preparation seats', () => {
  const { ctx } = load(), f = fixture();
  f.owner.merge_train = { id: 'real-ready', position: 2 };
  const before = plain(f.data), rows = render(ctx, f), owner = rootRow(rows, 45);
  assert.match(owner.html, /class="ham-row ham-train ham-train-k0"/);
  assert.match(owner.html, /data-ham-train="real-ready"/);
  assert.doesNotMatch(owner.html, /ham-train-k3|ham-preparation-member/);
  assert.match(owner.html, /refreshing on the new base/);
  assert.deepEqual(plain(f.data), before);
  const filter = source('tracker-filter-render');
  assert.match(filter, /stageTrackerNativeQueueSync/);
  assert.match(filter, /stageTrackerTrainContiguous\(stageTrackerSort/);
});

test('comments dedupe current captions, retain current event detail, and use no synthetic event timestamp', () => {
  const { ctx } = load(), f = fixture(), key = ctx.stageTrackerItemKey(f.first);
  const events = { [key]: { text: f.first.caption, who: 'hive', at: NOW - 1000 } }, before = plain(events);
  const html = render(ctx, f, [f.first], f.data.items, events)[1].html;
  const comment = html.match(/<div class="cue-event ham-preparation-comment">.*?<\/div>/)[0];
  assert.doesNotMatch(comment, /CI · checks pending/);
  assert.equal((html.match(/CI · checks pending<\/p>/g) || []).length, 1);
  assert.match(comment, /ticket issued 30m ago/);
  assert.doesNotMatch(comment, /data-at=|data-cue-key=/);
  assert.deepEqual(events, before);
  f.first.caption = 'CI · failing current check';
  assert.match(content(render(ctx, f, [f.first])), /CI · failing current check · queued for base refresh/);
  events[key].text = 'You approved';
  const actionHtml = content(render(ctx, f, [f.first], f.data.items, events));
  assert.match(actionHtml, /<p class="cue-event">You approved<\/p>/);
  assert.match(actionHtml, /CI · failing current check · queued for base refresh/);
});

test('a lone ticket draws no train header: the owner row keeps its comment and rail, a second ticket brings the header back', () => {
  const { ctx } = load(), f = fixture();
  // hive #17151: the owner's base refresh moved its head, so the ticket is unverified and the only member.
  f.owner.head = 'refreshed-45';
  f.q.waiting = [];
  f.data.items = [f.owner];
  let rows = render(ctx, f), html = content(rows);
  assert.deepEqual(rootKeys(rows), [REPO + '/pr#45']);
  assert.doesNotMatch(html, /ham-preparation-head|Merge train|0 confirmed PRs/);
  assert.match(html, /ham-preparation-member/);
  assert.match(html, /Recorded first for the base refresh · ticket matches the current open PR snapshot/i);
  rows = render(ctx, f, [], []);
  assert.doesNotMatch(content(rows), /ham-preparation-head/);
  f.q.waiting = [f.first.preparation];
  f.data.items = [f.owner, f.first];
  html = content(render(ctx, f));
  assert.equal((html.match(/ham-preparation-head/g) || []).length, 1);
  assert.match(html, /Merge train · one at a time · 1 confirmed PRs · recorded front: #45/);
  const issue = { kind: 'issue', repo: REPO, number: 500, stage: 40, linked_prs: [f.owner] };
  f.q.waiting = []; f.data.items = [issue];
  assert.doesNotMatch(content(render(ctx, f)), /ham-preparation-head/);
});

test('policy omission adds no preparation; read errors and missing snapshots explicitly say unavailable, not zero', () => {
  const { ctx } = load(), f = fixture();
  render(ctx, f);
  f.data.base_preparation = [];
  assert.doesNotMatch(content(render(ctx, f)), /ham-preparation-head|ham-preparation-member/);
  assert.match(ctx.stageTrackerPreparationChipHtml(f.first), /Merge train · waiting behind/);
  delete f.data.base_preparation;
  assert.deepEqual(plain(model(ctx, f)), []);
  f.data.base_preparation = [{ repo: REPO, base_ref: 'v5', state: 'unavailable', message: 'durable snapshot read failed' }];
  const html = content(render(ctx, f));
  assert.match(html, /Merge train · unavailable/);
  assert.match(html, /durable snapshot read failed/);
  assert.doesNotMatch(html, /0 PRs/);
  ctx.stageTrackerPreparationVisualSync(null, [], [], [], NOW);
  assert.match(content(plain(ctx.stageTrackerPreparationMissingRows())), /Waiting for a current tracker snapshot/);
});

test('suppression starts only on actual rendered context, clears on handoff, and rejects changed heads', () => {
  const { ctx } = load(), f = fixture();
  ctx.stageTrackerPreparationVisualSync(f.data, f.data.items, [f.first], [], NOW);
  assert.match(ctx.stageTrackerPreparationChipHtml(f.first), /Merge train · waiting behind/);
  ctx.stageTrackerRowHtml(f.first, [], { nowMs: NOW });
  assert.equal(ctx.stageTrackerPreparationChipHtml(f.first), '');
  assert.match(ctx.stageTrackerPreparationChipHtml(f.second), /Merge train · waiting behind/);
  f.first.head = 'changed-after-render';
  assert.match(ctx.stageTrackerPreparationChipHtml(f.first), /Merge train · waiting behind/);
});

test('old CSS/token geometry and accessible styled help are reused; no external prep region, polling or animation', () => {
  const { ctx } = load(), f = fixture();
  f.q.owner.detail = '<script>bad()</script>';
  f.owner.head = 'changed'; f.q.owner.state = 'unverified';
  const html = content(render(ctx, f));
  assert.match(html, /tabindex="0" data-stop="1" aria-label=/);
  assert.match(html, /class="config-tooltip".*role="tooltip"/);
  assert.match(html, /&lt;script&gt;bad\(\)&lt;\/script&gt;/);
  assert.doesNotMatch(html, /<script>/);
  assert.match(ctx.stageTrackerTrainIconHtml(), /aria-label="Merge queue"/);
  assert.doesNotMatch(source('tracker-preparation'), /setInterval|setTimeout|fetch\(|\.merge_train\s*=/);
  const css = fs.readFileSync(path.join(__dirname, 'static-src/css/tracker.css'), 'utf8');
  assert.match(css, /\.ham-train-chip \{.*padding: 0 0\.6em;.*border-radius: var\(--r-pill\); line-height: 1\.6/);
  // The train rail keeps its 2px offset from the row's reserved left
  // channel (--ham-tab-w, the HAM row left-edge tab band), not from the
  // row edge itself: the tab appearing or disappearing must not move it.
  assert.match(css, /\.ham-row\.ham-train::before \{.*left: calc\(var\(--ham-tab-w\) \+ var\(--sp-2\) \+ 2px\)/);
  assert.match(css, /\.ham-preparation-comment \{ animation: none; \}/);
  const template = fs.readFileSync(path.join(__dirname, 'static-src/html/tracker.html'), 'utf8');
  assert.doesNotMatch(template, /id="activity-monitor-preparation"/);
  assert.match(template, /id="activity-monitor-native-queue"/);
});

test('gold summary stays ready-only without the removed external region', () => {
  const { ctx, elements } = load(), f = fixture();
  const count = { textContent: '' };
  const chip = { hidden: false, title: '', querySelector: () => count, classList: { toggle() {} }, setAttribute() {} };
  elements.set('activity-monitor-queue', chip);
  vm.runInContext(`
    var _stageTrackerQueueItems = [], _stageTrackerPreparationQueues = [];
    function stageTrackerTrain(it) { return it && it.merge_train || null; }
    function stageTrackerQueuePopDraw() {}
    function hamQueueToggle() {}
  `, ctx);
  for (const name of ['stageTrackerQueueTrains', 'stageTrackerQueueChip', 'stageTrackerQueueSync']) vm.runInContext(fn('tracker-queue', name), ctx);
  ctx.stageTrackerQueueSync(f.data.items, NOW, [f.q]);
  assert.equal(chip.hidden, true);
  assert.deepEqual(plain(ctx._stageTrackerPreparationQueues), []);
  f.owner.merge_train = { id: 'real-ready', front: 45, position: 1 };
  ctx.stageTrackerQueueSync(f.data.items, NOW, [f.q]);
  assert.equal(chip.hidden, false);
  assert.equal(count.textContent, '1');
  assert.doesNotMatch(chip.title, /preparation|owner|waiting/);
});

test('expanded captions and adjacent nested members share a full-height connector without moving unrelated children', () => {
  const { ctx } = load(), f = fixture();
  f.owner.stage = 50; f.first.stage = 70;
  f.first.caption = 'Expanded current-head CI and review detail. '.repeat(24);
  f.q.waiting = [f.first.preparation];
  const unrelated = { ...f.second, number: 80, stage: 90, preparation: null, head: 'other' };
  const issue = { kind: 'issue', repo: REPO, number: 500, stage: 40, linked_prs: [f.owner, unrelated, f.first] };
  f.data.items = [issue];
  const before = plain(f.data), html = content(render(ctx, f));
  assert.deepEqual(plain(f.data), before);
  assert.equal((html.match(/ham-preparation-head/g) || []).length, 1);
  assert.equal((html.match(/ham-train-last/g) || []).length, 1);
  assert.doesNotMatch(html, /continuation/);
  assert.match(html, /class="ham-sub" data-ham-kind="pr" data-ham-stage="90"/);
  assert.match(html, /ham-preparation-member ham-train-last" data-ham-kind="pr" data-ham-stage="70"/);
  assert.match(html, /ham-preparation-member ham-train-front" data-ham-kind="pr" data-ham-stage="50"/);
  assert.match(html, /Expanded current-head CI and review detail\./);
  const childKey = number => html.indexOf('data-ham-sub-key="' + REPO + '/pr#' + number + '"');
  assert.ok(childKey(80) < childKey(45));
  assert.ok(childKey(45) < childKey(9));
  const css = fs.readFileSync(path.join(__dirname, 'static-src/css/tracker.css'), 'utf8');
  assert.match(css, /\.ham-row\.ham-preparation-member::before \{ top: calc\(-1 \* var\(--line-width\)\)/);
});
