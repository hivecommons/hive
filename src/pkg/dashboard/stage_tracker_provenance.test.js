// The provenance icon on every activity monitor row and the card it opens
// (js/tracker-provenance.js, hivecommons/hive#27916). Runs the shipped page's
// own functions; the card is opened in testdata/mini_dom.js. Hit areas and
// painting need a browser.
// Run: node --test src/pkg/dashboard/stage_tracker_provenance.test.js
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const { createDocument } = require('./testdata/mini_dom.js');

const src = name => fs.readFileSync(path.join(__dirname, 'static-src/js', name + '.js'), 'utf8');
const esc = v => String(v == null ? '' : v).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
const NOW = Date.parse('2026-12-28T12:00:00Z');
const ago = minutes => new Date(NOW - minutes * 60e3).toISOString();
const between = (text, from, to) => { const i = text.indexOf(from); assert.ok(i >= 0, from + ' not found'); const j = text.indexOf(to, i); assert.ok(j > i, to + ' not found'); return text.slice(i, j); };
const actions = src('tracker-actions');
const dialog = [
  between(actions, "const STAGE_TRACKER_PLAN_BUTTON_DELEGATE", '    // Pure: the preview\'s visible words'),
  between(actions, 'function stageTrackerDelegatePlanMergeAction(', '    // The plan gathers the PR live'),
].join('\n');
const history = src('tracker-row-history');

// One server answer, as itemProvenanceFor writes it.
const ANSWER = {
  opened: { by: 'hive-app[bot]', kind: 'hive', agent: 'scanner', model: 'claude-opus', at: ago(3 * 24 * 60) },
  clankers: [
    { login: 'alice', contributorId: 'c-aaaa1111', initials: 'AL', role: 'intent-alignment', action: 'reviewed', head: 'abc1234', at: ago(120), count: 3 },
    { login: '@bob', initials: 'BO', role: 'claim', action: 'claimed', at: ago(300), count: 1 },
  ],
};

function page(extra) {
  const { document, windowListeners, location, history: hist } = createDocument('<div id="list"></div>', 'http://hive.test/');
  const timers = [];
  const window = { innerWidth: 1200, innerHeight: 800, addEventListener: (t, f) => { (windowListeners[t] = windowListeners[t] || []).push(f); }, removeEventListener: (t, f) => { windowListeners[t] = (windowListeners[t] || []).filter(x => x !== f); } };
  const calls = [];
  class FixedDate extends Date { static now() { return NOW; } }
  const ctx = vm.createContext(Object.assign({
    esc, hiveDialogEscape: esc, console, document, window, location, history: hist, Date: FixedDate, STAGE_TRACKER_ACTION_LABELS: {}, STAGE_TRACKER_SENTINEL_TIP: '',
    setTimeout: f => { timers.push(f); return timers.length; }, clearTimeout: id => { if (id) timers[id - 1] = null; },
    ghAvatarURL: login => 'https://avatars.test/' + login, avatarImg: url => '<img src="' + esc(url) + '" alt="">',
    agentNowClockTime: ms => 'CLOCK ' + new Date(ms).toISOString().slice(11, 16),
    stageTrackerNestedOpenPRs: it => (it.linked_prs || []).map(lp => Object.assign({ repo: it.repo, kind: 'pr' }, lp)),
    stageTrackerIcon: (key, cls) => '<svg class="' + cls + '" data-icon="' + key + '" aria-hidden="true"></svg>',
    fetch: async url => { calls.push(url); return { ok: true, json: async () => ANSWER }; },
  }, extra));
  vm.runInContext([dialog, history, src('tracker-provenance')].join('\n'), ctx);
  return { ctx, document, timers, calls, windowListeners };
}
const settle = async () => { for (let i = 0; i < 20; i++) await Promise.resolve(); };
const text = html => html.replace(/<[^>]+>/g, ' ').replace(/\s+/g, ' ').trim();

test('the dialog and the hover say the same about the same item', () => {
  const { ctx } = page();
  const view = ctx.stageTrackerDelegatePlanView([Object.assign({ ref: 'acme/api#7', number: 7, summary: 'approve it' }, ANSWER)], '', {});
  const inDialog = ctx.stageTrackerDelegatePlanHtml(view);
  const inHover = ctx.stageTrackerProvenanceBodyHtml(ANSWER, NOW);
  const opened = /<p class="ham-prov-opened">[^]*?<\/p>/;
  assert.ok(opened.test(inDialog), 'the dialog names who opened it');
  assert.equal(opened.exec(inDialog)[0], opened.exec(inHover)[0], 'one sentence, both places');
  assert.match(inDialog, /Who has been on this/);
  assert.match(inHover, /Who has been on this/);
  const faces = html => Array.from(html.matchAll(/<img src="([^"]+)"|ham-plan-actor-initials" aria-hidden="true">([^<]+)</g), m => m[1] || m[2]);
  assert.deepEqual(faces(inHover), faces(inDialog), 'the same people in the same order');
  assert.equal(faces(inHover).length, 2);
});

test('the card is plain sentences, with no code and no mention', () => {
  const { ctx } = page();
  const said = text(ctx.stageTrackerProvenanceBodyHtml(ANSWER, NOW));
  assert.match(said, /^Opened by the hive's scanner agent, using claude-opus, 3 d ago \(CLOCK 12:00\)/);
  assert.match(said, /alice reviewed it against what was asked 2 h ago \(CLOCK 10:00\) \. Commit abc1234\. 3 actions in all\./);
  assert.match(said, /bob claimed it 5 h ago/);
  assert.doesNotMatch(said, /@|intent-alignment|unknown|undefined|null/);
});

test('a fact the hive does not have is left out', () => {
  const { ctx } = page();
  assert.equal(ctx.stageTrackerProvenanceBodyHtml({}, NOW), '');
  assert.equal(ctx.stageTrackerProvenanceBodyHtml(null, NOW), '');
  assert.equal(text(ctx.stageTrackerProvenanceBodyHtml({ opened: { by: 'ann' } }, NOW)), 'Opened by ann.');
  assert.equal(text(ctx.stageTrackerProvenanceBodyHtml({ opened: { by: 'ann', kind: 'clanker' } }, NOW)), "Opened by ann's agent.");
  assert.equal(ctx.stageTrackerProvenanceOpenedHtml({ at: ago(5) }, NOW), '', 'a time alone names nobody');
  const code = text(ctx.stageTrackerProvenanceBodyHtml({ clankers: [{ login: 'ann', role: 'new_code', action: 'reviewed' }] }, NOW));
  assert.match(code, /ann reviewed it\s*\./, 'an unlisted code is not shown');
  assert.match(ctx.stageTrackerProvenanceBodyHtml({ clankers: [{ login: '<b>x', role: 'claim', action: 'claimed' }] }, NOW), /&lt;b&gt;x/);
});

test('the icon is a labelled button with a drawn glyph; no item, no icon', () => {
  const { ctx } = page();
  assert.equal(ctx.stageTrackerProvenanceIconHtml(null), '');
  assert.equal(ctx.stageTrackerProvenanceIconHtml({ repo: 'acme/api', kind: 'pr' }), '');
  const html = ctx.stageTrackerProvenanceIconHtml({ repo: 'acme/api', kind: 'issue', number: 5, linked_prs: [{ number: 7 }] });
  assert.match(html, /^<button type="button" class="ham-prov"[^>]*aria-label="Where acme\/api#5 came from"><svg [^>]*data-icon="provenance" aria-hidden="true"/);
  assert.match(html, /data-ham-prov="acme\/api issue:5,pr:7"/, 'the issue, and the pull request the dialog decides');
  assert.match(ctx.stageTrackerProvenanceIconHtml({ repo: 'acme/api', kind: 'issue', number: 5, linked_prs: [{ number: 7 }] }, true), /data-ham-prov="acme\/api issue:5"/);
});

// Each row template, with everything but the head stubbed out.
test('every kind of row has one icon, first in its head', () => {
  const stubs = {};
  const names = Array.from(new Set([src('tracker-row-render'), src('tracker-row-simple'), src('tracker-pr-group'), src('tracker-row-phone'), src('tracker-row-layout')].join('\n').match(/\b(?:stageTracker|ham)[A-Za-z]+(?=\()/g)));
  names.forEach(n => { stubs[n] = () => ''; });
  const base = {
    esc, console, Date, window: undefined, document: undefined, localStorage: { getItem: () => null, setItem() {} },
    _stageTracker: null, _stageTrackerFilter: {}, _stageTrackerPreparationInline: [], STAGE_TRACKER_PATH: [0, 10, 20, 30, 40, 80], STAGE_TRACKER_PR_COLUMN: 30, STAGE_TRACKER_TERMINAL: 110,
    STAGE_TRACKER_SOFT_LINK_TIP: '', STAGE_TRACKER_LINKED_GLYPH: '',
    stageTrackerPRIssueSlot: () => ({ number: 0, text: 'no linked issue' }), stageTrackerItemKey: it => it.repo + '/' + it.kind + '#' + it.number,
    stageTrackerLinkedSorted: it => it.linked_prs || [], stageTrackerLinkedPROpen: () => true, stageTrackerNestedOpenPRs: it => it.linked_prs || [],
    stageTrackerLinkedPRItem: (it, lp) => Object.assign({ repo: it.repo, kind: 'pr' }, lp), stageTrackerChevronHover: () => '',
  };
  const ctx = vm.createContext(Object.assign({}, stubs, base));
  vm.runInContext([src('tracker-row-layout'), src('tracker-row-history'), src('tracker-provenance')].join('\n'), ctx);
  ctx.stageTrackerNestedOpenPRs = base.stageTrackerNestedOpenPRs;
  ctx.stageTrackerLinkedSorted = base.stageTrackerLinkedSorted;
  ctx.stageTrackerLinkedPRItem = base.stageTrackerLinkedPRItem;
  const lead = html => /<li class="ham-seg ham-head-lead[^"]*">(<button type="button" class="ham-prov"[^]*?<\/button>)/.exec(html);
  const once = html => (html.match(/class="ham-prov"/g) || []).length;
  const pr = { repo: 'acme/api', kind: 'pr', number: 7, title: 't', modifiers: [] }, issue = { repo: 'acme/api', kind: 'issue', number: 5, title: 't', modifiers: [] };
  const render = src('tracker-row-render'), simple = src('tracker-row-simple'), group = src('tracker-pr-group'), phone = src('tracker-row-phone');
  const fn = (code, name) => { const i = code.indexOf('function ' + name + '('); assert.ok(i >= 0, name); const end = code.indexOf('\n    }\n', i); return code.slice(i, end + 6); };

  vm.runInContext(fn(render, 'stageTrackerRowHtml'), ctx);
  ctx.stageTrackerPhoneLayout = () => false;
  for (const item of [pr, issue, Object.assign({ linked_prs: [{ number: 7 }] }, issue)]) {
    const html = ctx.stageTrackerRowHtml(item, [], { nowMs: NOW });
    assert.ok(lead(html), 'Detailed ' + item.kind + ': ' + html.slice(0, 400));
    assert.equal(once(html), 1);
  }
  const sub = ctx.stageTrackerSubRowHtml({ number: 7, stage: 70 }, issue, [], NOW, {});
  assert.ok(lead(sub), 'nested pull request: ' + sub.slice(0, 300));
  assert.equal(once(sub), 1);

  vm.runInContext(fn(simple, 'stageTrackerSimpleHeadHtml'), ctx);
  for (const item of [pr, issue]) {
    const html = ctx.stageTrackerSimpleHeadHtml(item, item, {}, '');
    assert.ok(lead(html), 'Simple ' + item.kind);
    assert.equal(once(html), 1);
  }

  vm.runInContext(fn(group, 'stageTrackerPRGroupIssueHtml'), ctx);
  ctx.stageTrackerSimpleState = () => ({ stage: 'Review' });
  ctx.stageTrackerSimpleOtherPRs = () => [];
  assert.match(ctx.stageTrackerPRGroupIssueHtml(issue, pr, {}), /<div class="ham-row-head"><button type="button" class="ham-prov"/);
  assert.match(group, /<div class="ham-row-head ham-train-head">\$\{typeof stageTrackerProvenanceIconHtml/);
  assert.match(phone, /<div class="ham-phone-line">\$\{typeof stageTrackerProvenanceIconHtml/);
});

test('the card is asked for once, stays open through a refresh, and closes on Escape', async () => {
  const { ctx, document, calls } = page();
  const list = document.getElementById('list');
  const draw = () => { list.innerHTML = ctx.stageTrackerProvenanceIconHtml({ repo: 'acme/api', kind: 'pr', number: 7 }); return list.querySelector('.ham-prov'); };
  let icon = draw();
  icon.getBoundingClientRect = () => ({ left: 40, top: 100, bottom: 112 });
  assert.equal(calls.length, 0, 'a drawn row asks for nothing');
  ctx.stageTrackerProvenanceOpen(icon, true);
  const card = () => document.getElementById('ham-prov-pop');
  assert.match(card().innerHTML, /Loading/);
  await settle();
  assert.match(text(card().innerHTML), /Pull request acme\/api#7 Opened by the hive's scanner agent/);
  assert.equal(icon.getAttribute('aria-expanded'), 'true');
  const before = card(), at = before.innerHTML;
  icon = draw();
  assert.equal(card(), before, 'the refresh leaves the card alone');
  assert.equal(card().innerHTML, at);
  vm.runInContext("_stageTrackerProvPop.onKey({ key: 'Escape', preventDefault() {}, stopPropagation() {} })", ctx);
  assert.equal(card(), null, 'Escape closes it');
  icon.getBoundingClientRect = () => ({ left: 40, top: 100, bottom: 112 });
  ctx.stageTrackerProvenanceOpen(icon, false);
  await settle();
  assert.deepEqual(calls, ['/api/repos/acme/api/items/7/provenance'], 'one request while the answer is fresh');
});

test('a failed request says so and the next open asks again', async () => {
  let n = 0;
  const { ctx } = page({ fetch: async () => { n++; return n === 1 ? { ok: false, status: 502 } : { ok: true, json: async () => ANSWER }; } });
  const first = ctx.stageTrackerProvenanceLoad('acme/api', 7, NOW);
  await first.promise;
  assert.match(ctx.stageTrackerProvenanceCardHtml('acme/api pr:7', [first.value], NOW), /Could not load this/);
  const second = ctx.stageTrackerProvenanceLoad('acme/api', 7, NOW);
  await second.promise;
  assert.equal(n, 2);
  assert.equal(second.value, ANSWER);
  assert.match(ctx.stageTrackerProvenanceCardHtml('acme/api pr:7', [{}], NOW), /Nothing is recorded for this item yet/);
});

test('the card goes with the section in the one-section layout', () => {
  assert.match(src('one-section'), /stageTrackerProvenanceClose\(false\)/);
});

// Header cells take the chevrons' clip-path as the first cell of their strip.
// On a cell without height that hides the icon while its box still measures.
test('a cell that lets the icon stand outside it does not clip it', () => {
  const css = name => fs.readFileSync(path.join(__dirname, 'static-src/css', name), 'utf8');
  const nested = /\.ham-sub \.ham-head-cols \.ham-head-lead:has\(> \.ham-prov:only-child\) \{([^}]*)\}/.exec(css('tracker.css'));
  const touch = /pointer: coarse\) \{\s*\.ham-head-cols \.ham-head-lead \{([^}]*)\}/.exec(css('tracker-provenance.css'));
  for (const rule of [nested, touch]) {
    assert.ok(rule, 'rule not found');
    assert.match(rule[1], /overflow: visible;/);
    assert.match(rule[1], /clip-path: none;/);
  }
});

test('the workers\' attempts are listed with how each ended, in the hover and in the dialog', () => {
  const { ctx } = page();
  const answer = Object.assign({}, ANSWER, { attempts: [
    { login: 'cyd', model: 'opus', at: ago(30), outcome: 'pushed, still red on <unit>' },
    { login: 'ada', at: ago(200), outcome: 'cannot push to the branch' },
  ] });
  const said = text(ctx.stageTrackerProvenanceBodyHtml(answer, NOW));
  assert.match(said, /Attempts to fix it \(2\) cyd with opus: pushed, still red on &lt;unit&gt; 30 min ago/);
  assert.match(said, /ada : cannot push to the branch 3 h ago/);
  const view = ctx.stageTrackerDelegatePlanView([Object.assign({ ref: 'acme/api#7', number: 7, summary: 'x' }, answer)], '', {});
  assert.match(text(ctx.stageTrackerDelegatePlanHtml(view)), /Attempts to fix it \(2\)/);
  assert.equal(ctx.stageTrackerProvenanceAttemptsHtml(ANSWER, NOW), '');
});
