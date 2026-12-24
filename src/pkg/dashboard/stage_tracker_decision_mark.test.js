// A row the operator decided ("Let hive decide", Approve) keeps its lit
// chevron animating, with "Hive deciding…" in it, until another chevron lights
// (tracker-decision-mark.js). Runs the shipped request path
// (stageTrackerRunActions) and the shipped Simple renderer over a small DOM.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const src = name => fs.readFileSync(path.join(__dirname, 'static-src/js', name + '.js'), 'utf8');
const esc = v => String(v == null ? '' : v).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
const START = Date.parse('2026-12-23T12:00:00Z');
const MINUTE = 60 * 1000;

// ---- just enough DOM: parse the row's HTML, match the selectors used ----
class El {
  constructor(tag) { this.tag = tag; this.attrs = {}; this.children = []; this.parentNode = null; this.nodeValue = null; }
  get className() { return this.attrs.class || ''; }
  set className(v) { this.attrs.class = v; }
  get classList() {
    const all = () => this.className.split(/\s+/).filter(Boolean);
    return { contains: c => all().includes(c), add: c => { if (!all().includes(c)) this.className = all().concat(c).join(' '); }, remove: c => { this.className = all().filter(x => x !== c).join(' '); } };
  }
  get lastChild() { return this.children[this.children.length - 1]; }
  get textContent() { return this.nodeValue !== null ? this.nodeValue : this.children.map(c => c.textContent).join(''); }
  getAttribute(n) { return n in this.attrs ? this.attrs[n] : null; }
  setAttribute(n, v) { this.attrs[n] = String(v); }
  appendChild(c) { c.parentNode = this; this.children.push(c); return c; }
  removeAttribute(n) { delete this.attrs[n]; }
  get firstChild() { return this.children[0] || null; }
  insertBefore(c, ref) { c.parentNode = this; const i = this.children.indexOf(ref); this.children.splice(i < 0 ? this.children.length : i, 0, c); return c; }
  remove() { this.parentNode.children = this.parentNode.children.filter(c => c !== this); this.parentNode = null; }
  matches(one) {
    if (this.nodeValue !== null) return false;
    const not = /:not\(\.([\w-]+)\)/.exec(one);
    if (not && this.classList.contains(not[1])) return false;
    const bare = one.replace(/:not\([^)]*\)/, '');
    return (bare.match(/\.[\w-]+/g) || []).every(c => this.classList.contains(c.slice(1))) && (bare.match(/\[[\w-]+\]/g) || []).every(a => a.slice(1, -1) in this.attrs);
  }
  all() { return this.children.flatMap(c => [c, ...c.all()]); }
  querySelectorAll(sel) {
    if (!sel.startsWith(':scope >')) return this.all().filter(n => sel.split(',').some(s => n.matches(s.trim())));
    return sel.replace(':scope >', '').split('>').reduce((from, s) => from.flatMap(n => n.children.filter(c => c.matches(s.trim()))), [this]);
  }
  querySelector(sel) { return this.querySelectorAll(sel)[0] || null; }
}
const text = v => { const t = new El('#text'); t.nodeValue = v; return t; };
function parse(html) {
  const root = new El('root');
  let at = root;
  for (const [, close, tag, attrs, words] of html.matchAll(/<(\/?)([a-z]+)((?:\s+[\w-]+(?:="[^"]*")?)*)\s*>|([^<]+)/g)) {
    if (words !== undefined) at.appendChild(text(words));
    else if (close) at = at.parentNode;
    else { const el = new El(tag); for (const [, n, v] of attrs.matchAll(/([\w-]+)(?:="([^"]*)")?/g)) el.attrs[n] = (v || '').replace(/&#10;/g, '\n'); at = at.appendChild(el); }
  }
  return root.children.find(c => c.nodeValue === null);
}

const PR = { repo: 'acme/api', kind: 'pr', number: 7, title: 'Fix it', stage: 50, stage_slug: 'review', caption: 'needs a person', modifiers: ['needs-human'], simple: { stage: 'Review', fact: 'passed', needs_decision: true } };
const KEY = 'acme/api/pr#7';
const ok = body => ({ ok: true, status: 200, json: async () => body });
const decided = action => ok({ status: 'done', result: { action, target: { repo: PR.repo, kind: 'pr', number: PR.number }, outcome: action } });

function load(opts) {
  const o = opts || {};
  const session = o.session || {};
  const stored = { 'hive.tracker.view': o.view || 'simple' };
  const store = s => ({ getItem: k => (k in s ? s[k] : null), setItem: (k, v) => { s[k] = String(v); }, removeItem: k => { delete s[k]; } });
  const panel = new El('div');
  const clock = { now: START };
  const timers = [];
  const ctx = {
    esc, console, session, panel, clock, timers,
    Date: class extends Date { static now() { return clock.now; } },
    setTimeout: (fn, ms) => { timers.push({ at: clock.now + ms, fn }); return timers.length; },
    localStorage: store(stored), sessionStorage: store(session),
    document: { getElementById: id => (id === 'activity-monitor-panel' ? panel : null), querySelectorAll: () => [], createElement: t => new El(t), createTextNode: text, addEventListener() {} },
    fetch: async url => (String(url).startsWith('/api/status') ? ok({}) : ctx.answer()),
    answer: () => decided('approved'),
    _stageTracker: null, _stageTrackerFilter: {}, _stageTrackerPreparationInline: [], _statusSeqFloor: 0, STAGE_TRACKER_TERMINAL: 110, STAGE_TRACKER_ADOPT_LABEL: 'Adopt', STAGE_TRACKER_MENU_FAIL_LINES: 3, STAGE_TRACKER_ACTION_REBASE_QUEUED: 'rebase-queued',
    showToast: () => null, dismissToast() {}, render() {}, fetchStageTracker() {}, renderStageTracker() {},
    stageTrackerItemKey: it => it.repo + '/' + it.kind + '#' + it.number,
    stageTrackerSoakLeft: it => (it.soak ? ' · ' + it.soak + 'm left' : ''), stageTrackerOrdinal: n => n + 'th', stageTrackerShortAgo: ms => Math.floor(ms / MINUTE) + 'm',
    stageTrackerIcon: () => '<svg></svg>', stageTrackerRepoChipHtml: () => '', stageTrackerBasePillHtml: () => '', stageTrackerIssueLeadIcon: () => '',
    stageTrackerPRIssueSlot: () => ({ number: 0, text: '' }), stageTrackerPRRef: () => '', stageTrackerTitleHtml: () => '',
    stageTrackerHeadColsHtml: (refs, lead, chips) => '<span>' + chips + '</span>',
    stageTrackerNotesButtonHtml: () => '', stageTrackerNotesPanelHtml: () => '', hamNotesCtx: () => null, stageTrackerRowPRKeys: () => '', stageTrackerRowToolsHtml: () => '',
    stageTrackerRowTrain: () => null, stageTrackerPreparationRowInfo: () => null, stageTrackerActionBase: id => id,
    stageTrackerDecidedActing: () => 'Adopting…',
  };
  ctx.window = ctx; ctx.globalThis = ctx;
  vm.createContext(ctx);
  // The request table and the toasts are other tests' business.
  vm.runInContext([src('tracker-work-mark'), src('tracker-row-simple'), src('tracker-actions'), src('tracker-decision-mark'),
    'stageTrackerDecisionTarget = () => null; stageTrackerActionRequest = () => ({ url: "/api/decide", body: {}, poll: true }); stageTrackerProgressToast = () => ({ update() {}, done() {} }); stageTrackerResultToast = () => ({}); stageTrackerLinkedPRItem = (it, lp) => Object.assign({ kind: "pr", repo: it.repo }, lp);',
    'function hasPending() { return _stageTrackerPending.length > 0; }'].join('\n'), ctx);
  // One tracker refresh: new row nodes, then the sync the renderer runs.
  ctx.draw = (items, detailedWords, moved) => {
    ctx._stageTracker = { items };
    ctx.stageTrackerPendingExpire(ctx._stageTracker);
    panel.children = [];
    for (const it of items) {
      const html = detailedWords
        ? `<div class="ham-row"><div class="ham-strip-row"><ol class="ham-strip">${moved ? '<li class="ham-seg done"></li>' : ''}<li class="ham-seg done"></li><li class="ham-seg active" title="own words"><span class="ham-chevron-info"><span class="ham-chevron-copy"><button class="ham-decision-trigger">${esc(detailedWords)}</button></span><span class="config-tooltip ham-chevron-tip">hover ${clock.now}</span></span></li><li class="ham-seg cap"></li></ol></div></div>`
        : ctx.stageTrackerSimpleRowHtml(it, [], { nowMs: clock.now, items });
      const node = parse(html.trim());
      node.setAttribute('data-ham-key', ctx.stageTrackerItemKey(it));
      panel.appendChild(node);
    }
    ctx.stageTrackerPendingSync(panel);
  };
  ctx.moving = key => { const n = panel.children.find(c => c.getAttribute('data-ham-key') === (key || KEY)); return !!n && n.classList.contains('cue-acting'); };
  ctx.caption = () => { const c = panel.querySelector('.cue-acting-cap'); return c ? c.textContent : ''; };
  ctx.lit = () => panel.querySelector('.ham-seg.active');
  ctx.decide = (id, item) => ctx.stageTrackerRunActions([item || PR], id || 'decide:delegate', {}, [item || PR]);
  return ctx;
}
const pr = over => Object.assign({}, PR, over);

test('the animation outlives the request, a refresh and three minutes', async () => {
  for (const id of ['decide:delegate', 'decide:approve', 'gate:confirm-sentinel']) {
    for (const action of ['approved', 'adopted', 'dispatched', 'noop-already-applied']) {
      const app = load();
      app.draw([PR]);
      assert.equal(app.moving(), false);
      app.answer = () => decided(action);
      const run = app.decide(id);
      assert.equal(app.moving(), true, 'from the click');
      await run;
      assert.equal(app.moving(), true, id + ' ' + action);
      app.clock.now += 10 * MINUTE;
      // Nothing the chevron shows: other labels, another caption, the pill.
      app.draw([pr({ modifiers: [], caption: 'other', simple: { stage: 'Review', fact: 'passed', needs_decision: false } })]);
      assert.equal(app.moving(), true, id + ' ' + action + ' after a refresh');
      assert.equal(app.hasPending(), false, 'the request entry itself is long gone');
    }
  }
});

test('it ends when the chevron moves on, and when it moves back', async () => {
  for (const [stage, number] of [['Merge queue', 80], ['PR in progress', 70]]) {
    const app = load();
    app.draw([PR]);
    await app.decide();
    app.draw([pr({ stage: number, simple: { stage } })]);
    assert.equal(app.moving(), false, stage);
    app.draw([PR]);
    assert.equal(app.moving(), false, 'cleared for good');
  }
});

test('new words in the same chevron do not end it: it reads Hive deciding until it moves', async () => {
  const app = load();
  app.draw([PR]);
  app.answer = () => decided('adopted');
  await app.decide();
  assert.equal(app.caption(), 'Hive deciding…', 'not the outcome of the request');
  app.draw([pr({ caption: 'other', simple: { stage: 'Review', fact: '2 of 3' } })]);
  assert.equal(app.moving(), true);
  assert.equal(app.caption(), 'Hive deciding…');
});

test('Approve names its own state', async () => {
  const app = load();
  app.draw([PR]);
  await app.decide('decide:approve');
  app.draw([PR]);
  assert.equal(app.caption(), 'Approving…');
});

test('a choice left to the owner stops it, and the hover says what is owed', async () => {
  const app = load();
  app.draw([PR]);
  app.answer = () => ok({ status: 'done', result: { action: 'recommended', target: { repo: PR.repo, kind: 'pr', number: PR.number }, outcome: 'Recommendation only', next: 'Stays at Review; owner to confirm.' } });
  await app.decide();
  assert.equal(app.moving(), false);
  app.draw([PR]);
  assert.equal(app.moving(), false);
  assert.equal(app.lit().getAttribute('title'), 'Review · passed\nYour decision is needed: Stays at Review; owner to confirm.');

  // The same answer read from the row, after a reload mid-request.
  const other = load();
  other.draw([PR]);
  other.stageTrackerDecisionMark('decide:delegate', [KEY], 'Hive deciding…');
  other.draw([pr({ last_operator_action: { action: 'let-hive-decide', at: '2026-12-23T12:00:01Z', state: 'waiting', verdict: 'owner-only', human: 'Release the hold once done.' } })]);
  assert.equal(other.moving(), false);
  assert.equal(other.lit().getAttribute('title'), 'Review · passed\nYour decision is needed: Release the hold once done.');
});

test('a failed or refused request stops it at once', async () => {
  const answers = { 'HTTP 500': () => ({ ok: false, status: 500, json: async () => ({ error: 'boom' }) }), network: () => { throw new Error('failed to fetch'); }, 'job failed': () => ok({ status: 'failed', error: 'no' }), refused: () => decided('refused'), 'no effect': () => decided('no-effect') };
  for (const [name, answer] of Object.entries(answers)) {
    const app = load();
    app.draw([PR]);
    app.answer = answer;
    await app.decide();
    assert.equal(app.moving(), false, name);
  }
});

test('a decision still being worked out when polling gives up keeps moving', async () => {
  const app = load();
  app.draw([PR]);
  app.answer = () => ok({ status: 'running' });
  app.stageTrackerAwaitDelegated = async (url, job) => job;
  const results = await app.decide();
  assert.equal(app.moving(), true);
  assert.equal(results.toasts.length, 0, 'no error toast');
  assert.equal(results[0].ok, true);
  assert.match(vm.runInContext('stageTrackerDelegateTally', app)(results), /0 decided · 0 no-op · 1 still deciding/);
  assert.equal(app.hasPending(), false);
});

// The other rows of a shared pending entry keep waiting.
test('a finished row leaves its pending entry, the others stay in it', () => {
  const app = load();
  const other = pr({ number: 8 });
  app.draw([PR, other]);
  const keys = [KEY, 'acme/api/pr#8'];
  app.stageTrackerDecisionMark('decide:delegate', keys, 'Hive deciding…');
  vm.runInContext(`_stageTrackerPending.push({ keys: ${JSON.stringify(keys)}, marked: ${JSON.stringify(keys)}, key: '${KEY}', caption: 'Hive deciding…', at: Date.now() })`, app);
  app.stageTrackerDecisionUnmark([KEY]);
  assert.equal(vm.runInContext('JSON.stringify(_stageTrackerPending.map(p => p.keys))', app), JSON.stringify([['acme/api/pr#8']]));
  app.stageTrackerDecisionUnmark(['acme/api/pr#8']);
  assert.equal(app.hasPending(), false);
});

test('it ends after the limit without another refresh', async () => {
  const app = load();
  app.draw([PR]);
  await app.decide();
  app.clock.now = START + 29 * MINUTE;
  app.draw([PR]);
  assert.equal(app.moving(), true);
  app.clock.now = START + 30 * MINUTE + 1;
  app.timers.filter(t => t.at <= app.clock.now).forEach(t => t.fn());
  assert.equal(app.moving(), false);
  assert.equal(app.lit().getAttribute('title'), 'Review · passed\nDecision recorded 30m ago; the row has not moved yet');
  app.draw([PR]);
  assert.equal(app.moving(), false);
  assert.match(app.lit().getAttribute('title'), /has not moved yet/, 'a refresh keeps the line');
  app.draw([pr({ simple: { stage: 'CI' } })]);
  assert.equal(app.lit().getAttribute('title'), 'CI', 'gone once the row changes');
});

test('it ends when the server says the decision has not taken effect', async () => {
  const app = load();
  const old = { action: 'approve', at: '2026-12-22T00:00:00Z', state: 'stuck' };
  app.draw([pr({ last_operator_action: old })]);
  await app.decide();
  app.draw([pr({ last_operator_action: old })]);
  assert.equal(app.moving(), true, 'the record of an earlier action does not count');
  app.draw([pr({ last_operator_action: { action: 'let-hive-decide', at: '2026-12-23T12:00:01Z', state: 'waiting' } })]);
  assert.equal(app.moving(), true);
  app.draw([pr({ last_operator_action: { action: 'let-hive-decide', at: '2026-12-23T12:00:01Z', state: 'stuck' } })]);
  assert.equal(app.moving(), false);
  assert.match(app.lit().getAttribute('title'), /has not moved yet/);
});

test('a reload keeps it, leaving the board drops it, a filter does not', async () => {
  const app = load();
  app.draw([PR]);
  await app.decide();
  const reloaded = load({ session: app.session });
  reloaded.draw([PR]);
  assert.equal(reloaded.moving(), true);
  reloaded.panel.children = [];
  reloaded.stageTrackerPendingSync(reloaded.panel);
  reloaded.draw([PR]);
  assert.equal(reloaded.moving(), true, 'filtered out and back');
  reloaded.draw([]);
  reloaded.draw([PR]);
  assert.equal(reloaded.moving(), false, 'left the board');
});

test('an issue row animates for the PR it speaks for', async () => {
  const app = load();
  const issue = { repo: 'acme/api', kind: 'issue', number: 3, title: 'Bug', stage: 50, simple: { stage: 'Review', needs_decision: true, pr: 7 }, linked_prs: [PR] };
  app.draw([issue]);
  await app.stageTrackerRunActions([PR], 'decide:approve', {}, [issue]);
  app.draw([issue]);
  assert.equal(app.moving('acme/api/issue#3'), true);
});

test('Detailed rows: the same rule over the lit chevron and its words', async () => {
  const app = load({ view: 'detailed' });
  app.draw([PR], 'Needs a pick');
  await app.decide();
  app.clock.now += 10 * MINUTE;
  app.draw([PR], 'Needs a pick');
  assert.equal(app.moving(), true, 'the hover text is not the status text');
  app.draw([PR], 'Fixing');
  assert.equal(app.moving(), true, 'words alone do not end it');
  app.draw([PR], 'Fixing', 'moved');
  assert.equal(app.moving(), false);
});

test('Detailed rows: the quiet line leads the hover and leaves with the change', async () => {
  const app = load({ view: 'detailed' });
  app.draw([PR], 'Needs a pick');
  await app.decide();
  app.clock.now += 31 * MINUTE;
  app.stageTrackerPendingSync(app.panel);
  app.stageTrackerPendingSync(app.panel);
  const line = 'Decision recorded 31m ago; the row has not moved yet';
  assert.equal(app.lit().getAttribute('title'), 'own words\n' + line);
  assert.equal(app.lit().querySelector('.ham-chevron-tip').textContent.split(line).length, 2, 'said once');
  app.stageTrackerDecisionUnmark([KEY]);
  assert.equal(app.lit().getAttribute('title'), 'own words');
});

test('every row control that writes marks its row; a follow and a rescan do not', async () => {
  for (const id of ['hold', 'release', 'needs-human', 'accept-triage', 'claim:release', 'wf-dispatch', 'decide:adopt', 'decide:close-issue']) {
    const app = load();
    app.draw([PR]);
    app.answer = () => ok({ ok: true, released: true, status: 'closed', result: { action: 'approved', outcome: 'x' } });
    app.stageTrackerPatchItem = () => {};
    const run = app.decide(id);
    assert.equal(app.moving(), true, id + ' from the click');
    await run;
    assert.equal(app.moving(), true, id + ' after the answer');
  }
  for (const id of ['watch', 'retry']) {
    const app = load();
    app.draw([PR]);
    const run = app.decide(id);
    assert.equal(app.moving(), true, id + ' while the request runs');
    await run;
    assert.deepEqual(Object.keys(vm.runInContext('_stageTrackerDecisionMarks', app)), [], id);
  }
});

test('a hold also ends on new words in its chevron', async () => {
  const app = load();
  const soaking = (left, fact) => pr({ stage: 95, soak: left, simple: { stage: fact || 'Merge queue' } });
  app.draw([soaking(9)]);
  app.answer = () => decided('held');
  await app.decide('hold', soaking(9));
  app.draw([soaking(8)]);
  assert.equal(app.moving(), true, 'a countdown is not a change');
  app.draw([soaking(0)]);
  assert.equal(app.moving(), false);
});

test('a no-op on an action that is not a decision stops it; on a decision it keeps moving', async () => {
  const app = load();
  app.draw([PR]);
  app.answer = () => decided('noop-already-applied');
  await app.decide('hold');
  assert.equal(app.moving(), false);
  const decision = load();
  decision.draw([PR]);
  decision.answer = () => decided('noop-already-applied');
  await decision.decide('decide:delegate');
  assert.equal(decision.moving(), true);
});

test('a hold is visible as its marker: that ends its animation', async () => {
  const app = load();
  app.draw([PR]);
  app.answer = () => decided('held');
  await app.decide('hold');
  app.draw([PR]);
  assert.equal(app.moving(), true);
  app.draw([pr({ modifiers: ['needs-human', 'hold'], simple: { stage: 'Review', fact: 'passed', marker: 'hold' } })]);
  assert.equal(app.moving(), false);
});

test('reduced motion stills the stripes', () => {
  const css = fs.readFileSync(path.join(__dirname, 'static-src/css/tracker.css'), 'utf8');
  assert.ok(css.includes('@media (prefers-reduced-motion: reduce) { .cue-acting > .ham-strip-row .ham-seg.active { animation: none; } }'));
});

test('a released claim animates until the row leaves Claimed; a claim that came back is said', async () => {
  const claimant = { kind: 'clanker', login: 'sam', source: 'claim-ledger', since: new Date(START - 3 * 60 * MINUTE).toISOString() };
  const claimed = over => Object.assign({ repo: PR.repo, kind: 'issue', number: 9, title: '', stage: 20, claimant, simple: { stage: 'Claimed' } }, over);
  const key = 'acme/api/issue#9';
  const release = async app => {
    const calls = [];
    app.repoParts = r => ({ owner: r.split('/')[0], repo: r.split('/')[1] });
    vm.runInContext(src('tracker-actions').match(/    function stageTrackerActionRequest\([^]*?\n    \}/)[0], app);
    app.fetch = async (url, req) => { if (String(url).startsWith('/api/claims')) calls.push([url, req.method, JSON.parse(req.body)]); return ok({ released: true }); };
    app.draw([claimed()]);
    await app.stageTrackerRunActions([claimed()], 'claim:release', { comment: 'stalled' }, [claimed()]);
    return calls;
  };
  const app = load();
  assert.deepEqual(await release(app), [['/api/claims/acme/api/9', 'DELETE', { force: true, reason: 'stalled' }]]);
  assert.equal(app.moving(key), true);
  app.clock.now += 10 * MINUTE;
  app.draw([claimed()]);
  assert.equal(app.moving(key), true, 'the age ticking on is no change');
  app.draw([claimed({ stage: 10, claimant: null, simple: { stage: 'Actionable' } })]);
  assert.equal(app.moving(key), false, 'back at Actionable');

  const back = load();
  await release(back);
  back.clock.now += 31 * MINUTE;
  back.draw([claimed()]);
  assert.equal(back.moving(key), false);
  assert.match(back.lit().getAttribute('title'), /^Claimed · \d+\w\nRelease was recorded but the claim came back\.\n/);

  const failed = load();
  failed.draw([claimed()]);
  failed.answer = () => ({ ok: false, status: 403, json: async () => ({ released: false, error: 'only a hive owner can release a claim another person holds' }) });
  const results = await failed.decide('claim:release', claimed());
  assert.equal(failed.moving(key), false, 'a refusal stops it');
  assert.equal(results[0].ok, false);
});

// Issues fixed by one pull request (tracker-pr-group.js): the pull request's
// strip is the one that animates, and an issue animates only its own question.
test('in a pull request group a decision on the pull request animates the heading alone', () => {
  const app = load();
  Object.assign(app, { stageTrackerRowSet: items => items.filter(it => it.kind === 'issue').map(item => ({ item, members: [item] })), stageTrackerItemStarred: () => false, stageTrackerPRKey: () => KEY });
  vm.runInContext(src('tracker-pr-group'), app);
  const issue = (number, own) => ({ repo: PR.repo, kind: 'issue', number, title: '', stage: 40, linked_prs: [{ number: 7 }], simple: Object.assign({}, PR.simple, { needs_decision: false, pr: 7 }, own) });
  const mine = { own: true, needs_decision: true, approve: 'decide:approve' };
  const draw = issues => {
    const items = [PR].concat(issues);
    app._stageTracker = { items };
    const { rows, units } = app.stageTrackerPRGroupFold(issues, app.stageTrackerPRGroups(items));
    const row = app.stageTrackerPRGroupRow(units.get(app.stageTrackerItemKey(rows[0])), rows[0], [], { nowMs: app.clock.now, items });
    const node = parse(row.html.trim());
    node.setAttribute('data-ham-key', row.key);
    app.panel.children = [];
    app.panel.appendChild(node);
    app.stageTrackerPendingSync(app.panel);
  };
  const captions = () => app.panel.querySelectorAll('.cue-acting-cap').map(c => c.parentNode.className.split(' ')[0]);
  draw([issue(3), issue(4, mine)]);
  // Pressed from the issue's menu: both keys are marked, one strip animates.
  app.stageTrackerDecisionMark('decide:delegate', [KEY, 'acme/api/issue#3'], 'Hive deciding…');
  assert.deepEqual(captions(), ['ham-seg']);
  app.stageTrackerDecisionMark('decide:delegate', ['acme/api/issue#4'], 'Hive deciding…');
  assert.deepEqual(captions(), ['ham-seg', 'ham-pr-group-marks']);
  draw([issue(3), issue(4)]);
  assert.deepEqual(captions(), ['ham-seg'], 'the issue stops when its question is gone');
});
