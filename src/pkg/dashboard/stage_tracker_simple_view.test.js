// The Activity Monitor's Simple view: a row is the issue, its PR, seven
// chevrons with one lit, and an age. The only pill is what the row wants from
// you (with its buttons), "Waiting for <login>", "On hold" or "Blocked". The server decides which
// (stage_tracker_consistency_test.go); this runs the shipped renderer.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const source = fs.readFileSync(path.join(__dirname, 'static-src/js/tracker-row-simple.js'), 'utf8');
// Lift a single function out of a shipped source, as the single-note test
// does: the Simple view's soak countdown must be the real page-side
// derivation (tracker-words-stage.js), not a hand copy that can drift from
// it (the ≥60 min "Xh Ym" branch already had).
const fn = (file, name) => {
  const text = fs.readFileSync(path.join(__dirname, 'static-src/js', file + '.js'), 'utf8');
  const match = text.match(new RegExp('function ' + name + '\\([^\\n]*\\) \\{[^\\n]*\\}\\s*(?:\\n|$)'))
    || text.match(new RegExp('function ' + name + '\\([^\\n]*\\) \\{[\\s\\S]*?\\n    \\}'));
  assert.ok(match, name);
  return match[0];
};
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
  // The real countdown the shipped page appends to a soaking row's words
  // (hivecommons/hive#28840), lifted from its source so a change to the
  // derivation fails here instead of living on as a divergent copy.
  vm.runInContext(fn('tracker-words-stage', 'stageTrackerSoakLeft'), ctx);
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

test('requested changes show on the row even when no decision is owed', () => {
  const app = load();
  const html = row(app, { stage: 'Review', requested_changes: '2 of 2 requested changes done' },
    { requested_changes: [{ done: true, point: 'Check <input>', evidence: 'reader.go:9' }] });
  assert.match(html, /Check &lt;input&gt; — reader.go:9/);
  assert.match(html, /2 of 2 requested changes done/);
  assert.deepEqual(pills(html), []);
});

test('a row that needs nothing has no pill, no button and one lit chevron', () => {
  const app = load();
  for (const stage of ['Open', 'Actionable', 'Claimed', 'PR in progress', 'CI', 'Review', 'Merge queue']) {
    const html = row(app, { stage, needs_decision: false }, {});
    assert.deepEqual(pills(html), [], stage);
    assert.ok(!html.includes('ham-lead-act'), stage);
    assert.deepEqual(lit(html), [stage]);
    assert.equal((html.match(/<li class="ham-seg/g) || []).length, 8, 'seven chevrons and the history icon');
    for (const hidden of ['SENTINEL', 'ORANGE', 'stalled', 'merge train', '5dac1f5', 'epic']) assert.ok(!html.includes(hidden), hidden);
  }
});

test('an Open issue nobody is asked about says what it waits for under its title; its chevron gets no new word', () => {
  const app = load();
  const why = 'On offer to workers for 3 h. 2 workers gave it back.';
  const simple = { stage: 'Open', needs_decision: false, why, outcome: { state: 'moving', line: why } };
  const html = row(app, simple);
  assert.ok(html.includes(`<p class="ham-simple-why">${why}</p>`), html);
  assert.deepEqual(lit(html), ['Open']);
  assert.deepEqual(pills(html), []);
  const blocked = row(app, Object.assign({}, simple, { marker: 'blocked', fact: 'blocked', blocked: true, why: 'Waiting until 29 Jun 2027: no owner.' }));
  assert.deepEqual(lit(blocked), ['Open · blocked']);
  assert.equal(blocked.split('>Waiting until 29 Jun 2027: no owner.<').length, 2, 'said once, beside its marker');
  assert.ok(!row(app, Object.assign({}, simple, { stage: 'CI' })).includes('ham-simple-why'), 'only an Open row');
});

test('a pill that asks comes with something to press, or not at all', () => {
  const app = load();
  const html = row(app, { stage: 'Review', fact: 'passed', needs_decision: true, approve: 'decide:approve', send_back: true, why: 'The reviewer wants your sign-off.', why_full: '@owner should confirm the choice' });
  assert.equal(pills(html).length, 1);
  assert.match(html, /title="@owner should confirm the choice">You: decide</);
  assert.match(html, /<p class="ham-simple-why ham-simple-why-you" title="@owner should confirm the choice">Why you: The reviewer wants your sign-off\.<\/p>/);
  assert.deepEqual([...html.matchAll(/data-ham-act="([^"]+)"[^>]*>([^<]+)</g)].map(m => [m[1], m[2]]), [['decide:approve', 'Approve and merge'], ['decide:delegate', 'Let hive decide']]);
  assert.deepEqual(lit(html), ['Review · passed']);
  for (const [marker, word] of [['hold', 'On hold'], ['blocked', 'Blocked']]) {
    const held = row(app, { stage: 'Review', needs_decision: false, marker });
    assert.equal(pills(held).length, 1);
    assert.ok(held.includes('>' + word + '<') && !held.includes('ham-lead-act'), marker);
  }
});

// hivecommons/hive#27631: one pill, one lead button, no "Send back", and never a
// decision with nothing to press, whichever approval the server put behind the
// button and whatever else the state carries.
test('every row that needs a decision draws "You: decide" and something to press', () => {
  const app = load();
  const acts = html => [...html.matchAll(/data-ham-act="([^"]+)"[^>]*>([^<]+)</g)].map(m => m[2]);
  const pill = html => (/class="[^"]*\bham-simple-decision\b[^"]*"[^>]*>([^<]*)</.exec(html) || [])[1];
  for (const approve of ['decide:approve', 'decide:queue-merge', 'decide:merge-now', 'gate:confirm-sentinel', '']) {
    for (const send_back of [true, false]) {
      for (const fact of ['passed', 'changes requested', 'not started', 'red', '']) {
        for (const security of [true, false]) {
          const html = row(app, { stage: 'Review', fact, needs_decision: true, approve, send_back, security, why: 'Is it wanted?' });
          const what = JSON.stringify({ approve, send_back, fact, security });
          assert.equal(pill(html), 'You: decide', what);
          assert.deepEqual(acts(html), (approve ? ['Approve and merge'] : []).concat('Let hive decide'), what);
        }
      }
    }
  }
  const issue = row(app, { stage: 'Actionable', needs_decision: true, approve: 'decide:approve', send_back: true, why: 'Which one?' }, { kind: 'issue' });
  assert.equal(pill(issue), 'You: decide');
  assert.deepEqual(acts(issue), ['Approve', 'Let hive decide'], 'an issue has nothing to merge');
  const answered = row(app, { stage: 'Review', needs_decision: true, answer: 'It stays blocked.', actions: [{ id: 'decide:approve', label: 'Unblock' }] });
  assert.equal(pill(answered), 'You: decide');
  assert.deepEqual(acts(answered), ['Unblock']);
});

test('a security sign-off is a security icon after the Review chevron\'s words', () => {
  const app = load({ stageIconHtml: (icon, cls, label) => '<svg data-icon="' + icon + '" class="' + cls + '" role="img" aria-label="' + esc(label) + '"></svg>' });
  const icon = /<span class="ham-seg-t">Review · passed<\/span><\/span><span class="ham-simple-security" title="Security sign-off needed"><svg data-icon="shield-check" class="ham-ico ham-simple-security-ico" role="img" aria-label="Security sign-off needed"><\/svg><\/span>/;
  // The security check flagged a ready head.
  const flagged = row(app, { stage: 'Review', fact: 'passed', needs_decision: true, security: true, approve: 'decide:approve', send_back: true, why: 'Sentinel flagged deploy/job.yaml' });
  assert.deepEqual(lit(flagged), ['Review · passed']);
  assert.match(flagged, icon);
  assert.match(flagged, /<li class="ham-seg active[^>]*title="[^"]*Security sign-off needed\./, 'the hover says it too');
  // The security review's own verdict is the ask: the server sends no fact.
  const verdict = row(app, { stage: 'Review', needs_decision: true, security: true, approve: 'decide:approve', why: 'Should this page a person?' });
  assert.deepEqual(lit(verdict), ['Review']);
  assert.match(verdict, /class="ham-simple-security"/);
  for (const state of [
    { stage: 'Review', fact: 'passed', needs_decision: true, approve: 'decide:approve' },
    { stage: 'PR in progress', fact: 'red', needs_decision: true, security: true },
    { stage: 'Merge queue', security: true },
  ]) {
    assert.ok(!row(app, state).includes('ham-simple-security'), JSON.stringify(state));
  }
});

test('a PR parked on its own filed-for-help issue names the park on the chevron', () => {
  const app = load();
  // hivecommons/hive#26992: the park used to read only "Review", with the
  // reason hidden behind the pill's tooltip.
  const html = row(app, { stage: 'Review', fact: 'filed for help', needs_decision: true, why: 'guide, which opened this PR, filed #134 without claiming it, so the hive holds this PR for someone else' });
  assert.deepEqual(lit(html), ['Review · filed for help']);
});

test('an early-stage row nobody is moving offers Let hive decide, and Approve only where it moves the item', () => {
  const app = load();
  const issue = simple => app.stageTrackerSimpleRowHtml({ kind: 'issue', repo: 'acme/api', number: 3, title: 'Broken', simple }, [], { nowMs: NOW, items: [] });
  const acts = html => [...html.matchAll(/data-ham-act="([^"]+)"[^>]*>([^<]+)</g)].map(m => m[1] + '=' + m[2]);
  for (const [stage, approve] of [['Open', ''], ['Actionable', 'decide:approve'], ['Claimed', '']]) {
    const html = issue({ stage, needs_decision: true, approve, why: 'nobody is moving it' });
    assert.ok(html.includes('>You: decide<'), stage);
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
    // The chevron names the stage; what came of the decision is the hover.
    assert.deepEqual(lit(moved), ['Actionable']);
    assert.ok(moved.includes('aria-current="step" title="Actionable&#10;' + fact.charAt(0).toUpperCase() + fact.slice(1) + '."'), fact);
    assert.ok(!moved.includes('ham-lead-act'), fact);
  }
});

test('the merge queue may carry one fact: the soak left or the place in the train', () => {
  const app = load();
  const merge = { stage: 'Merge queue', needs_decision: false };
  assert.deepEqual(lit(row(app, merge, { stage: 95, soak: { until: new Date(Date.now() + 240000).toISOString() } })), ['Soaking · 4m left']);
  assert.deepEqual(lit(row(app, merge, { stage: 80, merge_train: { id: 't', position: 2, size: 12, front: 6 } })), ['Merge queue · 2nd']);
  // A member whose CI runs again keeps its seat, so the header still counts
  // it; the chevron has one qualifier, so the seat is in the hover.
  const rerun = row(app, { stage: 'CI', fact: '85/86', needs_decision: false }, { stage: 80, merge_train: { id: 't', position: 2, size: 12, front: 6 } });
  assert.deepEqual(lit(rerun), ['CI · 85/86']);
  assert.ok(rerun.includes('aria-current="step" title="CI · 85/86&#10;2nd in the merge queue, behind #6."'));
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
function refreshTrain(owner, waiting, stages, train, modes) {
  const app = load({ stageTrackerAdoptOrphanPRs: items => items, stageTrackerLinkedSorted: () => [], stageTrackerTrainAccentClass: () => '', stageTrackerPreparationAge: () => '4m' });
  for (const f of ['tracker-preparation.js', 'tracker-health.js']) vm.runInContext(fs.readFileSync(path.join(__dirname, 'static-src/js', f), 'utf8'), app);
  const open = [owner].concat(waiting).filter(t => t && t.state !== 'inactive');
  const items = open.map(t => Object.assign({}, noisy, { number: t.number, head: 'h' + t.number, simple: Object.assign({ stage: 'Merge queue', needs_decision: false }, (stages || {})[t.number]) }));
  const ticket = t => ({ number: t.number, state: t.state || 'current', head_sha: 'h' + t.number, refreshing: !!t.refreshing });
  const data = { items, base_preparation: [{ repo: 'acme/api', base_ref: 'v6', state: 'observed', owner: owner && ticket(owner), waiting: waiting.map(ticket) }] };
  if (train) data.base_preparation[0].train = train;
  if (modes) data.merge_train_modes = modes;
  const ordered = app.stageTrackerPreparationOrderRows(data, items, []);
  app.stageTrackerPreparationVisualSync(data, ordered, ordered, [], NOW);
  const rows = app.stageTrackerSimpleRows(ordered, (it, i, rail) => ({ key: String(it.number), html: app.stageTrackerSimpleRowHtml(it, [], { nowMs: NOW, items, simpleTrain: rail }) }), []);
  const head = rows.filter(r => r.key.startsWith('simple-train:')).map(r => r.html.replace(/<[^>]+>/g, '').trim());
  return JSON.parse(JSON.stringify({ head, rows: rows.filter(r => !r.key.startsWith('simple-train:')).map(r => [Number(r.key), lit(r.html)[0]]), detailed: app.stageTrackerPreparationHeaderHtml(vm.runInContext('_stageTrackerPreparationInline', app)[0], 'x', false).replace(/<span class="config-info[\s\S]*/, '').replace(/<[^>]+>/g, '').trim() }));
}

test('train places are 1..N over the members it has now, and the front is the 1st', () => {
  const t = n => ({ number: n }), gone = n => ({ number: n, state: 'inactive' });
  const before = refreshTrain(t(14), [t(13), t(99), t(23)]);
  assert.deepEqual(before.head, ['Merge queue · one at a time · 4 PRs · front #14']);
  assert.deepEqual(before.rows, [[14, 'Merge queue · 1st'], [13, 'Merge queue · 2nd'], [99, 'Merge queue · 3rd'], [23, 'Merge queue · 4th']]);
  // The front merges, and tickets of merged pull requests are still in the
  // line: everyone moves up. This is the live report: "3 PRs · front #26214"
  // over rows marked CI, 3rd and 4th.
  const after = refreshTrain(gone(14), [gone(1), t(13), gone(2), t(99), t(23), gone(3)], { 13: { stage: 'CI', fact: '85/86' } });
  assert.deepEqual(after.head, ['Merge queue · one at a time · 3 PRs · front #13']);
  assert.deepEqual(after.rows, [[13, 'CI · 85/86'], [99, 'Merge queue · 2nd'], [23, 'Merge queue · 3rd']]);
  assert.equal(after.detailed, 'Merge queue · one at a time · 3 PRs · front: #13');
  // A new member joins at the back; no recorded front at all reads the same.
  assert.deepEqual(refreshTrain(null, [t(99), t(23), t(40)]).rows.map(r => r[1]), ['Merge queue · 1st', 'Merge queue · 2nd', 'Merge queue · 3rd']);
  // One member left is no train: no header and, off the queue, no place.
  const alone = refreshTrain(gone(14), [t(13)], { 13: { stage: 'CI' } });
  assert.deepEqual([alone.head, alone.rows], [[], [[13, 'CI']]]);
});

test('a ticket still in CI is not drawn in the train, and the header counts the rows drawn', () => {
  const t = n => ({ number: n });
  const modes = [{ repo: 'acme/api', base_ref: 'v6', mode: 'batch-waiting', text: 'tested together on a temporary branch · no batch under test now' }];
  const seen = refreshTrain(t(27813), [t(27753), t(27792), t(27800)], { 27813: { stage: 'CI', fact: '77/82' }, 27792: { stage: 'CI', fact: '88/89' } }, [27753, 27800], modes);
  assert.deepEqual(seen.head, ['Merge train · tested together on a temporary branch · no batch under test now · 2 PRs · front #27753']);
  assert.deepEqual(seen.rows.filter(r => /^Merge queue/.test(r[1])), [[27753, 'Merge queue · 1st'], [27800, 'Merge queue · 2nd']]);
  assert.deepEqual(seen.rows.filter(r => /^CI/.test(r[1])), [[27813, 'CI · 77/82'], [27792, 'CI · 88/89']]);
  assert.match(seen.detailed, /2 PRs · front: #27753$/);
  // Two of three in CI leave one: no train, so no header.
  assert.deepEqual(refreshTrain(t(27813), [t(27753), t(27792)], {}, [27753]).head, []);
});

// hivecommons/hive#28786: with trains on and a batch under test, the
// combined change request is a row of its own under the header, linked and
// naming the members it is testing, once per base — in the Simple view and
// under the Detailed view's header alike. With trains off it is not drawn.
test('a batch under test draws the combined change request as its own row', () => {
  const app = load({ stageTrackerAdoptOrphanPRs: items => items, stageTrackerLinkedSorted: () => [], stageTrackerTrainAccentClass: () => '', stageTrackerPreparationAge: () => '4m' });
  for (const f of ['tracker-preparation.js', 'tracker-health.js']) vm.runInContext(fs.readFileSync(path.join(__dirname, 'static-src/js', f), 'utf8'), app);
  const item = n => Object.assign({}, noisy, { number: n, simple: { stage: 'Merge queue', needs_decision: false } });
  const items = [item(14), item(13)];
  const ticket = n => ({ number: n, state: 'current', head_sha: 'h' + n, refreshing: false });
  const data = { items, base_preparation: [{ repo: 'acme/api', base_ref: 'v6', state: 'observed', owner: ticket(14), waiting: [ticket(13)] }],
    merge_train_modes: [{ repo: 'acme/api', base_ref: 'v6', mode: 'batch', text: 'tested together on a temporary branch · batch of 2 · testing #7 + #8', train_pr: 90, members: [7, 8], url: 'https://github.com/acme/api/pull/90' }] };
  const draw = () => {
    const ordered = app.stageTrackerPreparationOrderRows(data, items, []);
    app.stageTrackerPreparationVisualSync(data, ordered, ordered, [], NOW);
    return app.stageTrackerSimpleRows(ordered, (it, i, rail) => ({ key: String(it.number), html: app.stageTrackerSimpleRowHtml(it, [], { nowMs: NOW, items, simpleTrain: rail }) }), []);
  };
  const rows = draw();
  const combined = rows.filter(r => r.key.startsWith('simple-combined:'));
  assert.equal(combined.length, 1, 'one combined row for the base');
  assert.match(combined[0].html, /Combined change request #90 · testing #7 \+ #8/);
  assert.match(combined[0].html, /href="https:\/\/github\.com\/acme\/api\/pull\/90"/);
  assert.match(app.stageTrackerPreparationHeaderHtml(vm.runInContext('_stageTrackerPreparationInline', app)[0], 'x', false), /Combined change request #90/, 'the Detailed view header carries the row too');
  // Trains off: the base merges one at a time and no combined row is drawn.
  data.merge_train_modes = [];
  assert.equal(draw().filter(r => r.key.startsWith('simple-combined:')).length, 0);
});

test('a front being re-checked is not called the front: the header says so and names the ready one after it', () => {
  const seen = refreshTrain({ number: 27852, refreshing: true }, [{ number: 27860 }], { 27852: { stage: 'CI', fact: '41/77' } }, [27852, 27860]);
  assert.deepEqual(seen.head, ['Merge queue · one at a time · 2 PRs · #27852 re-checked before it merges · next #27860']);
  assert.match(seen.detailed, /2 PRs · #27852 re-checked before it merges · next #27860$/);
});

// The live report: rows that carry the one rule's answer (simple.outcome) read
// a bare "Merge queue"; their place stood only in the hover.
test('a queued row that carries the one rule\'s answer shows its place in the header\'s order', () => {
  const t = n => ({ number: n }), nums = [28098, 28126, 28118, 28131, 28140];
  const outcome = { state: 'moving', line: 'In the merge queue: it is ready', step: 'merge' };
  const slot = { fact: 'waits for merge train slot', outcome };
  const stages = front => Object.assign(Object.fromEntries(nums.map(n => [n, slot])), front);
  const queued = refreshTrain(t(28098), nums.slice(1).map(t), stages(), nums);
  assert.deepEqual(queued.head, ['Merge queue · one at a time · 5 PRs · front #28098']);
  assert.deepEqual(queued.rows, nums.map((n, i) => [n, 'Merge queue · ' + ['1st', '2nd', '3rd', '4th', '5th'][i]]));
  // The front is back in CI after its base refresh: the others keep their numbers.
  const again = refreshTrain({ number: 28098, refreshing: true }, nums.slice(1).map(t), stages({ 28098: { stage: 'CI', fact: '99/106', outcome } }), nums);
  assert.deepEqual(again.head, ['Merge queue · one at a time · 5 PRs · #28098 re-checked before it merges · next #28126']);
  assert.deepEqual(again.rows, [[28098, 'CI · 99/106']].concat(queued.rows.slice(1)));
  // A pull request in no train keeps its words.
  assert.deepEqual(refreshTrain(t(28098), [], stages(), [28098]).rows, [[28098, 'Merge queue · waiting its turn']]);
});

test('a queued row that carries the one rule\'s answer says what stands before its merge, the first that applies', () => {
  const app = load();
  vm.runInContext(fs.readFileSync(path.join(__dirname, 'static-src/js/tracker-health.js'), 'utf8'), app);
  const outcome = { state: 'moving', line: 'In the merge queue: it is ready', step: 'merge' };
  const words = (fact, over) => lit(row(app, { stage: 'Merge queue', needs_decision: false, fact, outcome }, Object.assign({ stage: 80 }, over)))[0];
  const train = { merge_train: { id: 't', position: 2, size: 5, front: 6 } }, soaking = { stage: 95, soak: { until: new Date(Date.now() + 240000).toISOString() } };
  const batch = 'testing in batch', slot = 'waits for merge train slot';
  // Each word alone.
  assert.equal(words(batch), 'Merge queue · testing in batch');
  assert.equal(words('', soaking), 'Soaking · 4m left');
  assert.equal(words('', train), 'Merge queue · 2nd');
  assert.equal(words(slot), 'Merge queue · waiting its turn');
  assert.equal(words(''), 'Merge queue');
  // Two at once: under test now, then the soak, then the place, then the wait.
  assert.equal(words(batch, Object.assign({}, soaking, train)), 'Merge queue · testing in batch');
  assert.equal(words('', Object.assign({}, soaking, train)), 'Soaking · 4m left');
  assert.equal(words(slot, train), 'Merge queue · 2nd');
  // A soak that is over says the place again.
  assert.equal(words('', Object.assign({ }, train, { stage: 95, merge_gate: { state: 'soaking', soak_over: true } })), 'Merge queue · 2nd');
  // A soak whose time left the hive does not know is still a soak
  // (hivecommons/hive#28611).
  assert.equal(words('', Object.assign({ }, train, { stage: 95 })), 'Soaking');
});

// The live report: the first member was drawn under its issue, which has no
// base, so the header looked up no mode and its hover knew no files.
test('a header above an issue row reads the train\'s own repository and base', () => {
  const app = load({ stageTrackerRowTrain: () => null, stageTrackerPreparationRowInfo: () => ({ groupIndex: 0, members: [] }) });
  app.asked = [];
  vm.runInContext(`_stageTrackerPreparationInline = [{ queue: { repo: 'acme/api', base_ref: 'v6' }, members: [{ row: {}, ticket: { number: 7 } }, { row: {}, ticket: { number: 8 } }] }];
    function stageTrackerTrainFrontWords(members, lead) { return ' · ' + lead + '#' + members[0].ticket.number; }
    function stageTrackerMergeTrainHead(repo, base, rest) { asked.push([repo, base, rest]); return {}; }
    function stageTrackerMergeTrainPillHtml() { return ''; }`, app);
  app.stageTrackerSimpleRows([{ kind: 'issue', repo: 'acme/api', number: 1 }], () => ({ key: 'x', html: '' }), []);
  assert.deepEqual(JSON.parse(JSON.stringify(app.asked)), [['acme/api', 'v6', '2 PRs · front #7']]);
});

test('held CI reads "CI · held" and asks with its own button and the facts; without a button it says no why', () => {
  const app = load({ stageTrackerOrdinal: n => n + 'th' });
  vm.runInContext(fs.readFileSync(path.join(__dirname, 'static-src/js/tracker-health.js'), 'utf8'), app);
  const outcome = { state: 'asks', ask: 'pr-untrusted-author', run_approval: true, line: 'Allow CI to run on this pull request?' };
  const ask = { stage: 'CI', fact: 'held', needs_decision: true, approve: 'decide:allow-ci', no_delegate: true, why: outcome.line, facts: 'Opened by octocat · 1 file changed: a.go · no workflow file changed.', outcome };
  const html = app.stageTrackerSimpleRowHtml(Object.assign({}, noisy, { number: 602, simple: ask }), [], { nowMs: NOW, items: [] });
  assert.deepEqual(lit(html), ['CI · held']);
  assert.match(html, /data-ham-act="decide:allow-ci"[^>]*>Allow CI to run<\/button>/);
  assert.ok(!html.includes('decide:delegate') && !html.includes('Approve and merge'));
  assert.ok(html.includes('Why you: Allow CI to run on this pull request?') && html.includes('no workflow file changed'));
  const bare = app.stageTrackerSimpleRowHtml(Object.assign({}, noisy, { number: 602, simple: { stage: 'CI', fact: 'held', needs_decision: false, outcome } }), [], { nowMs: NOW, items: [] });
  assert.ok(!bare.includes('Why you:'), 'never a why line with nothing to press');
});

test('what the adjudicator recorded is one plain line beside the choice, and nothing when there is none', () => {
  const app = load({ stageTrackerOrdinal: n => n + 'th' });
  vm.runInContext(fs.readFileSync(path.join(__dirname, 'static-src/js/tracker-health.js'), 'utf8'), app);
  const ask = { stage: 'Review', needs_decision: true, approve: 'decide:approve', why: 'It is yours to merge.' };
  const row = extra => app.stageTrackerSimpleRowHtml(Object.assign({}, noisy, { number: 602, simple: ask }, extra), [], { nowMs: NOW, items: [] });
  const line = '<p class="ham-simple-why">The adjudicator has looked at this. &lt;b&gt; see #12</p>';
  const said = row({ adjudicator_says: 'The adjudicator has looked at this. <b> see #12' });
  assert.ok(said.includes(line), 'escaped text with no link or button in it');
  assert.equal(said.replace(line, ''), row({}), 'the rest of the row, its buttons included, is the same');
});

test('a finished review reads "Review · passed", asked or not', () => {
  const app = load({ stageTrackerOrdinal: n => n + 'th' });
  vm.runInContext(fs.readFileSync(path.join(__dirname, 'static-src/js/tracker-health.js'), 'utf8'), app);
  const words = (stage, fact) => app.stageTrackerQuietLabel({ stage, fact, outcome: { state: 'moving', line: 'x' } }).words;
  assert.equal(words('Review', 'passed'), 'Review · passed');
  assert.equal(words('Review', '4/5'), 'Review · 4/5');
  assert.equal(words('CI', '99/106'), 'CI · 99/106');
});

test('a train the lane orders names its first listed member', () => {
  const app = load();
  const member = (n, position) => Object.assign({}, noisy, { number: n, simple: { stage: 'Merge queue', needs_decision: false }, merge_train: { id: 't', position, size: 2, front: 1, members: [2, 3] } });
  const rows = app.stageTrackerSimpleRows([member(2, 1), member(3, 2)], () => ({ key: 'x', html: '' }), []);
  assert.match(rows[0].html, /Merge train · 2 PRs · front #2/);
});

// ---- pull request groups ----
const file = name => fs.readFileSync(path.join(__dirname, 'static-src/js', name + '.js'), 'utf8');
function groupBoard(numbers, prSimple, own) {
  const app = load({
    stageTrackerPRKey: (repo, n) => repo + '/pr#' + n,
    stageTrackerItemStarred: (it, stars) => !!stars && stars.has(it.number),
    stageTrackerRowSet: items => items.filter(it => it.nested_under === undefined).map(item => ({ item, members: [item] })),
    stageTrackerRowToolsHtml: it => '<span class="ham-row-tools"><button type="button" class="ham-star" data-n="' + it.number + '">x</button></span>',
  });
  vm.runInContext(file('tracker-pr-group'), app);
  const pr = Object.assign({}, noisy, { nested_under: numbers[0], simple: Object.assign({ stage: 'PR in progress', fact: 'fixing', needs_decision: false }, prSimple) });
  const issues = numbers.map(n => ({ kind: 'issue', repo: 'acme/api', number: n, title: 'Issue ' + n, created_at: '2026-12-03T12:00:00Z',
    linked_prs: [{ number: 7, title: pr.title, drawn_under: numbers[0], merge_train: pr.merge_train }],
    simple: Object.assign({}, pr.simple, { pr: 7, needs_decision: false }, (own || {})[n]) }));
  app._stageTracker = { items: [pr].concat(issues) };
  const draw = (shown, stars) => {
    const { rows, units } = app.stageTrackerPRGroupFold(shown || issues, app.stageTrackerPRGroups(app._stageTracker.items));
    return rows.map(it => { const u = units.get(app.stageTrackerItemKey(it)); return u ? app.stageTrackerPRGroupRow(u, it, [], { nowMs: NOW, items: app._stageTracker.items, starred: stars }) : { key: app.stageTrackerItemKey(it), html: app.stageTrackerSimpleRowHtml(it, [], { nowMs: NOW, items: app._stageTracker.items }) }; });
  };
  return { app, pr, issues, draw };
}
const words = html => html.replace(/<[^>]+>/g, ' ').replace(/\s+/g, ' ').trim();
const linesOf = html => [...html.matchAll(/<li class="ham-sub ham-pr-group-issue"[\s\S]*?<\/li>/g)].map(m => m[0]);

test('issues fixed by one pull request are one heading with one strip, and a line each', () => {
  const { draw, issues, pr } = groupBoard([3, 4, 5]);
  const [row, ...rest] = draw();
  assert.equal(rest.length, 0);
  assert.equal(row.key, 'acme/api/pr#7', 'the heading carries the key of the pull request');
  assert.deepEqual([...row.subs], ['acme/api/issue#3', 'acme/api/issue#4', 'acme/api/issue#5']);
  assert.match(words(row.html.match(/<span class="ham-train-chip">[\s\S]*?<\/span>/)[0]), /^Pull request #7 · fixes 3 issues$/);
  assert.deepEqual(lit(row.html), ['PR in progress'], 'one strip');
  assert.equal(row.html.split('Fix the thing').length - 1, 1, 'the title once');
  assert.equal((row.html.match(/ham-simple-age/g) || []).length, 1, 'one age');
  assert.match(row.html, /aria-current="step" title="PR in progress&#10;Fixing\."/, 'its hover opens with the chevron\'s text, then the fact');
  const lines = linesOf(row.html);
  assert.deepEqual(lines.map(l => /Issue \d/.exec(l)[0]), ['Issue 3', 'Issue 4', 'Issue 5']);
  for (const l of lines) assert.ok(!l.includes('ham-strip') && !l.includes('ham-lead-act') && !l.includes('#7'), l);
  assert.match(row.html, /role="group" aria-label="Pull request #7 fixes 3 issues"/);
  assert.match(row.html, /<ul class="ham-pr-group-list" role="list" aria-label="3 issues fixed by pull request #7">/);
  assert.match(draw(issues.slice(1))[0].html, /aria-label="Pull request #7 fixes 3 issues · showing 2"/);
  // The pull request on a row of its own is that heading, not a second row.
  const both = draw([pr].concat(issues));
  assert.deepEqual([both.length, both[0].key], [1, 'acme/api/pr#7']);
});

test('one issue, or none, keeps its ordinary row', () => {
  const { draw } = groupBoard([3]);
  const [row] = draw();
  assert.equal(row.key, 'acme/api/issue#3');
  assert.ok(!row.html.includes('ham-pr-group') && row.html.includes('#7 Fix the thing'));
});

test('the decision is asked once, on the heading; an issue asks only for itself', () => {
  const own = { 4: { own: true, needs_decision: true, approve: 'decide:approve', why: 'Is it wanted?' }, 5: { own: true, marker: 'hold', why: 'waits for the vendor' } };
  const { app, draw, issues, pr } = groupBoard([3, 4, 5], { stage: 'Review', needs_decision: true, approve: 'decide:queue-merge' }, own);
  issues[0].simple.needs_decision = true; // the row the server counts the pull request's question on
  const html = draw()[0].html;
  const lines = linesOf(html);
  const heading = html.slice(0, html.indexOf('<ul'));
  assert.deepEqual([...heading.matchAll(/data-ham-act="([^"]+)"/g)].map(m => m[1]), ['decide:queue-merge', 'decide:delegate']);
  assert.ok(!lines[0].includes('>You: '), 'not again on the issue');
  assert.ok(lines[1].includes('>You: decide<') && lines[1].includes('Why you: Is it wanted?') && lines[1].includes('data-ham-act="decide:approve"') && lines[1].includes('data-ham-own="1"'));
  assert.ok(lines[2].includes('On hold') && !lines[2].includes('ham-lead-act'));
  assert.equal(app.stageTrackerSimpleActionItems([issues[1]], 'decide:delegate')[0], issues[1], 'its button acts on the issue');
  assert.equal(app.stageTrackerSimpleActionItems([pr], 'decide:delegate')[0], pr);
});

test('the heading never takes over a question that is an issue\'s own', () => {
  const ask = { own: true, needs_decision: true, approve: 'decide:approve', why: 'Is it wanted?' };
  const { app, pr, draw } = groupBoard([3, 4], {}, { 3: ask, 4: ask });
  pr.simple = undefined; // a payload whose pull request has no resolved state
  app._stageTracker.items.splice(0, 1, pr);
  const html = draw()[0].html;
  assert.ok(!html.slice(0, html.indexOf('<ul')).includes('>You: '));
  assert.equal(linesOf(html).filter(l => l.includes('>You: decide<')).length, 2);
});

test('a starred issue shows on the heading, which has no star of its own', () => {
  const { draw } = groupBoard([3, 4]);
  assert.ok(!draw()[0].html.includes('ham-star-sign'));
  const html = draw(null, new Set([4]))[0].html;
  assert.equal((html.match(/ham-star-sign/g) || []).length, 1);
  assert.deepEqual([...html.matchAll(/class="ham-star" data-n="(\d)"/g)].map(m => m[1]), ['3', '4']);
  const itself = draw(null, new Set([7]))[0].html;
  assert.deepEqual([...itself.matchAll(/class="ham-star" data-n="(\d)"/g)].map(m => m[1]), ['7', '3', '4'], 'a starred pull request keeps its button, to unstar it');
});

test('in a merge train the group is one member', () => {
  const { app, draw } = groupBoard([3, 4], { stage: 'Merge queue', fact: '' });
  const inTrain = (n, position) => Object.assign({}, noisy, { number: n, simple: { stage: 'Merge queue', needs_decision: false }, merge_train: { id: 't', position, size: 2, front: 6 } });
  const items = app._stageTracker.items;
  items.forEach(it => { if (it.kind === 'issue') it.merge_train = { id: 't', position: 2, size: 2, front: 6 }; });
  const { rows, units } = app.stageTrackerPRGroupFold([inTrain(6, 1)].concat(items.slice(1)), app.stageTrackerPRGroups(items));
  const out = app.stageTrackerSimpleRows(rows, (it, i, rail) => {
    const u = units.get(app.stageTrackerItemKey(it));
    return u ? app.stageTrackerPRGroupRow(u, it, [], { nowMs: NOW, items, simpleTrain: rail }) : { key: 'plain', html: '' };
  }, []);
  assert.deepEqual(Array.from(out, r => r.key), ['simple-train:acme/api|t:1', 'plain', 'acme/api/pr#7']);
  assert.match(out[2].html, /class="ham-row ham-simple ham-pr-group ham-train ham-train-last"/);
  assert.deepEqual(lit(out[2].html), ['Merge queue · 2nd']);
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

test('an issue that joins or leaves a group does not flash as new or removed', () => {
  const lift = name => file('tracker-motion').match(new RegExp('    function ' + name + '\\([\\s\\S]*?\\n    \\}'))[0];
  const log = [];
  const node = (key, subs) => ({
    dataset: { hamKey: key }, classList: { contains: () => false }, src: key + (subs || []),
    querySelectorAll: () => (subs || []).map(k => ({ getAttribute: () => k })), remove() { el.children = el.children.filter(c => c !== this); },
  });
  const el = { children: [], insertBefore(n, ref) { el.children = el.children.filter(c => c !== n); const i = el.children.indexOf(ref); el.children.splice(i < 0 ? el.children.length : i, 0, n); }, replaceChild(n, o) { el.children[el.children.indexOf(o)] = n; } };
  const ctx = vm.createContext({
    STAGE_TRACKER_HEADER_KEY: '__cols', stageTrackerRowReduced: () => false, stageTrackerRowMotionOn: () => true, stageTrackerRowHasMove: () => false, stageTrackerRowAnimating: () => false,
    stageTrackerRowSrcKey: h => h, stageTrackerRowSrcOf: n => n.src, stageTrackerRowNode: key => node(key, key.includes('/pr#7') ? ['i#3', 'i#4'] : []),
    stageTrackerRowExit: n => { log.push('removed ' + n.dataset.hamKey); n.remove(); }, stageTrackerRowEnter: n => log.push('new ' + n.dataset.hamKey),
  });
  vm.runInContext(lift('stageTrackerRowSetDiff') + '\n' + lift('stageTrackerReconcile'), ctx);
  const row = (key, subs) => ({ key, html: key, subs });
  const draw = (...rows) => { log.length = 0; ctx.stageTrackerReconcile(el, rows, {}); return [el.children.map(c => c.dataset.hamKey).join(), log.join()]; };
  draw(row('i#3'), row('i#9'));
  assert.deepEqual(draw(row('a/pr#7', ['i#3', 'i#4']), row('i#9')), ['a/pr#7,i#9', ''], 'joined');
  assert.deepEqual(draw(row('i#3'), row('i#9')), ['i#3,i#9', ''], 'left');
  assert.deepEqual(draw(row('i#3'), row('i#5')), ['i#3,i#5', 'removed i#9,new i#5'], 'a real arrival still shows');
});
