// "Report this row" in the activity monitor's row menu
// (js/tracker-row-report.js, hivecommons/hive#28749): last entry of the menu,
// however the menu's list was made, opening the Report an Issue form with the
// row's facts filled in. Holds the issue's three promises: the facts match
// the row, a private repository's own words (title, sentence, reason token,
// CI check names and caption) are left out, and closing the form sends
// nothing.
// Run: node --test src/pkg/dashboard/stage_tracker_row_report.test.js
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const { createDocument } = require('./testdata/mini_dom.js');

const src = name => fs.readFileSync(path.join(__dirname, 'static-src/js', name + '.js'), 'utf8');
const actions = src('tracker-actions');
const fn = (code, name) => { let i = code.indexOf('async function ' + name + '('); if (i < 0) i = code.indexOf('function ' + name + '('); assert.ok(i >= 0, name); return code.slice(i, code.indexOf('\n    }\n', i) + 6); };
const esc = v => String(v == null ? '' : v).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');

const gh = 'https://github.com/acme/api/';
const surface = { menu: [{ verb: 'send-back', label: 'Send back with a note' }, { verb: 'close', label: 'Close' }, { verb: 'hold', label: 'Hold' }] };
const ROW = {
  repo: 'acme/api', kind: 'pr', number: 7, title: 'A fix', url: gh + 'pull/7',
  stage: 62, stage_label: 'stage/062-ci', caption: 'CI · 13/30', reason: 'needs-rebase', actor: '@sam', head: 'abc123def4567890',
  simple: { stage: 'CI', fact: 'conflicts', surface },
  ci_activity: { head: 'abc123def4567890', state: 'running', caption: 're-running a check', checks_passed: 13, checks_total: 30, checks_failing: ['unit'], url: gh + 'pull/7/checks' },
};
const ISSUE = { repo: 'acme/api', kind: 'issue', number: 5, title: 'An issue', url: gh + 'issues/5', simple: { surface } };

// The row-menu half: the shipped menu code on rows parsed by
// testdata/mini_dom.js, with the feedback form stubbed to a log.
function page(phone) {
  const rows = `<div class="ham-row ham-simple" data-ham-key="acme/api/pr#7"><span class="ham-row-tools"><button type="button" class="ham-kebab">x</button></span><div class="ham-row-head"><a class="ham-pr-ref" href="${gh}pull/7"><span class="ham-pr-num">#7</span></a></div></div>`
    + `<div class="ham-row ham-simple" data-ham-key="acme/api/issue#5"><span class="ham-row-tools"><button type="button" class="ham-kebab">x</button></span><div class="ham-row-head"><a class="ham-ref" href="${gh}issues/5">#5</a></div></div>`
    + `<div class="ham-row" data-ham-key="acme/api/issue#3"><div class="ham-row-head"><a class="ham-ref" href="${gh}issues/3">#3</a></div></div>`;
  const { document } = createDocument('<div id="activity-monitor-panel">' + rows + '</div>', 'http://hive.test/');
  // The small DOM has no <template>: a div stands in for its content.
  const make = document.createElement.bind(document);
  document.createElement = tag => { if (tag !== 'template') return make(tag); const host = make('div'); return { set innerHTML(h) { host.innerHTML = h; }, get content() { return { firstElementChild: host.children[0] }; } }; };
  const log = { reports: [], toasts: [] };
  const ctx = vm.createContext({
    esc, console, document, URL, window: { innerWidth: 1000, innerHeight: 800, addEventListener() {}, removeEventListener() {} },
    showToast: (text, kind) => log.toasts.push([text, kind]),
    openFeedbackModal: (tab, prefill) => log.reports.push([tab, prefill]),
    _stageTracker: { items: [ROW, ISSUE] }, _stageTrackerSel: new Set(), _stageTrackerMenu: null, STAGE_TRACKER_MENU_MARGIN: 8, STAGE_TRACKER_ACTION_LABELS: { copy: 'Copy link' }, STAGE_TRACKER_TERMINAL: 110,
    stageTrackerActionCtx: () => ({}), stageTrackerIsPhoneSheet: () => false, stageTrackerPhoneLayout: () => !!phone, stageTrackerPrefetchDelegatePlan() {},
    stageTrackerRowActions: () => [{ id: 'decide:direction', label: 'Send back…', enabled: true }, { id: 'hold', label: 'Hold', enabled: true }, { id: 'decide:merge-now', label: 'Merge PR…', enabled: false, why: 'Needs the owner role' }, { id: 'copy', label: 'Copy link', enabled: true }],
  });
  const names = ['stageTrackerRefOf', 'stageTrackerItemByKey', 'stageTrackerItemsForKeys', 'stageTrackerRowMenu', 'stageTrackerMenuItemHtml', 'stageTrackerMenuHasHints', 'stageTrackerMenuTextHtml', 'stageTrackerMenuHtml', 'stageTrackerMenuPosition', 'stageTrackerMenuItems', 'stageTrackerMenuFocus', 'stageTrackerSetMenuOpen', 'stageTrackerCloseMenu', 'stageTrackerMenuOffersDelegate', 'stageTrackerOpenMenu', 'stageTrackerMenuTargets', 'hamRowMenu', 'stageTrackerCopyLink', 'runRowAction', 'stageTrackerDoAction'];
  const oneLine = /function (?:stageTrackerRefOf|stageTrackerItemKey)\([^\n]*\n|async function stageTrackerDoAction\([^\n]*\n/g;
  const lines = (actions.match(oneLine) || []).concat(src('tracker-merged').match(oneLine) || []);
  const layout = src('tracker-row-layout');
  vm.runInContext(lines.concat(names.filter(n => n !== 'stageTrackerRefOf' && n !== 'stageTrackerDoAction').map(n => fn(actions, n)), fn(src('tracker-health'), 'stageTrackerSurfaceMenu'), fn(layout, 'stageTrackerLinkedPRItem'), fn(layout, 'stageTrackerLinkedPROpen'), fn(src('tracker-row-phone'), 'stageTrackerPhoneMenuExtras'), src('tracker-row-copy'), src('tracker-row-report')).join('\n'), ctx);
  const open = el => { const t = ctx.stageTrackerMenuTargets(el); ctx.stageTrackerOpenMenu(t.items, { x: 1, y: 1, restore: t.restore }); return ctx._stageTrackerMenu; };
  return { ctx, log, open, q: s => document.querySelector(s), entries: m => Array.from(m.el.querySelectorAll('.ham-menu-item')) };
}

test('Report this row is the last entry of the row menu', () => {
  const p = page();
  const said = p.entries(p.open(p.q('[data-ham-key="acme/api/pr#7"] .ham-kebab'))).map(b => b.textContent);
  assert.deepEqual(said, ['Copy link', 'Send back with a note…', 'Close', 'Hold', 'Report this row…']);
  const last = p.entries(p.ctx._stageTrackerMenu).pop();
  assert.equal(last.getAttribute('data-ham-act'), 'report');
  assert.equal(last.getAttribute('aria-disabled'), null, 'it is always available: it only opens a form');
});

test('picking it opens the Report an Issue form with the row filled in', async () => {
  const p = page();
  const menu = p.open(p.q('[data-ham-key="acme/api/pr#7"] .ham-kebab'));
  await p.ctx.stageTrackerDoAction(menu.items, 'report');
  assert.equal(p.log.reports.length, 1, 'one call, nothing sent');
  const [tab, prefill] = p.log.reports[0];
  assert.equal(tab, 'submit');
  assert.equal(prefill.title, 'Activity monitor row acme/api#7');
  for (const line of [
    'Item: acme/api#7 (pull request) — A fix · ' + gh + 'pull/7',
    'Stage: CI · stage/062-ci',
    'Sentence shown: “CI · 13/30”',
    'State and reason: fact “conflicts” · reason “needs-rebase” · next: @sam',
    'Actions offered: Copy link · Send back with a note… · Close (not available: Not available on this row right now) · Hold',
    'Head: abc123def4567890',
    'Running build: running · 13/30 checks · failing: unit · “re-running a check” · ' + gh + 'pull/7/checks',
  ]) assert.ok(prefill.description.includes(line), line + '\nin:\n' + prefill.description);
  assert.ok(prefill.description.endsWith('What did you expect the row to say, or offer?'), 'the person is asked what they expected');
});

test('a row with nothing to say still lists every fact', () => {
  const p = page();
  const facts = p.ctx.stageTrackerRowReportFacts({ repo: 'acme/api', kind: 'issue', number: 5, simple: {} }, []);
  for (const line of ['Item: acme/api#5 (issue)', 'Stage: none', 'Sentence shown: none', 'State and reason: none', 'Actions offered: none', 'Head: none', 'Running build: none']) {
    assert.ok(facts.description.includes('\n' + line + '\n'), line);
  }
});

test('an item the board only links to is not a row: no report entry', () => {
  const p = page();
  const said = p.entries(p.open(p.q('[data-ham-key="acme/api/issue#3"] .ham-ref'))).map(b => b.textContent);
  assert.deepEqual(said, ['Copy link']);
});

test('a private repository leaves its own words out', () => {
  const p = page();
  const facts = p.ctx.stageTrackerRowReportFacts(Object.assign({}, ROW, { repo: 'acme/secret', private: true, title: 'Secret fix', caption: 'hidden sentence' }), []);
  assert.ok(facts.description.includes('Item: acme/secret#7 (pull request) — title left out (private repository) · ' + gh + 'pull/7'), facts.description);
  assert.ok(facts.description.includes('Sentence shown: left out (private repository)'), facts.description);
  // The reason token can embed the repository's check names
  // (check-failing:<name>), and the CI caption and failing names quote its
  // workflows — all its own words, all left out.
  assert.ok(!facts.description.includes('Secret fix') && !facts.description.includes('hidden sentence'), 'nothing of the repository\u2019s own text is prefilled');
  assert.ok(!facts.description.includes('needs-rebase'), 'the reason token is left out');
  assert.ok(!facts.description.includes('failing: unit') && !facts.description.includes('re-running a check'), 'the CI check names and caption are left out');
  for (const line of ['Stage: CI · stage/062-ci', 'State and reason: fact “conflicts”', 'Head: abc123def4567890', 'Running build: running · 13/30 checks']) {
    assert.ok(facts.description.includes(line), 'the hive\u2019s own vocabulary stays: ' + line);
  }
});

test('a private repository\u2019s nested sub-row leaves its own words out', () => {
  const p = page();
  // A covering PR nested under a private repository's issue, as the server
  // stamps it: the linked entry carries the same `private` flag as its
  // parent row, and the sub-row the menu acts on is rebuilt from it.
  const issue = { repo: 'acme/secret', kind: 'issue', number: 11, private: true,
    linked_prs: [{ number: 12, title: 'Secret covering PR', url: 'https://github.com/acme/secret/pull/12', caption: 'CI \u00b7 1/2', state: 'open', private: true, head: 'fff0000000000000', reason: 'check-failing:secret-workflow',
      ci_activity: { head: 'fff0000000000000', state: 'failing', checks_passed: 1, checks_total: 2, checks_failing: ['secret-workflow'], caption: 'CI failing \u00b7 secret-workflow red', url: 'https://github.com/acme/secret/pull/12/checks' } }] };
  const sub = p.ctx.stageTrackerLinkedPRItem(issue, issue.linked_prs[0]);
  assert.equal(sub.repo, 'acme/secret');
  assert.equal(sub.private, true, 'the sub-row carries the linked entry\u2019s stamped flag');
  const facts = p.ctx.stageTrackerRowReportFacts(sub, []);
  assert.ok(facts.description.includes('Item: acme/secret#12 (pull request) \u2014 title left out (private repository) \u00b7 https://github.com/acme/secret/pull/12'), facts.description);
  assert.ok(facts.description.includes('Sentence shown: left out (private repository)'), facts.description);
  assert.ok(!facts.description.includes('Secret covering PR') && !facts.description.includes('CI \u00b7 1/2'), 'nothing of the repository\u2019s own text is prefilled');
  assert.ok(!facts.description.includes('check-failing:secret-workflow'), 'the reason token is left out');
  assert.ok(!facts.description.includes('secret-workflow'), 'the CI check names and caption are left out');
  assert.ok(facts.description.includes('Head: fff0000000000000'), 'the hive\u2019s own vocabulary stays');
  assert.ok(facts.description.includes('Running build: failing \u00b7 1/2 checks'), 'the running build\u2019s state and counts stay');
});

test('a private repository\u2019s linked-issue badge leaves its title out', () => {
  const p = page();
  const pr = { repo: 'acme/secret', kind: 'pr', number: 9, private: true, title: 'Secret PR',
    linked_issues: [{ number: 10, title: 'Secret linked issue', state: 'open', private: true }] };
  const issue = p.ctx.stageTrackerItemByKey({ items: [pr] }, 'acme/secret/issue#10');
  assert.ok(issue, 'the linked issue has its own row target');
  assert.equal(issue.private, true, 'the linked-issue row carries the linked entry\u2019s stamped flag');
  const facts = p.ctx.stageTrackerRowReportFacts(issue, []);
  assert.ok(facts.description.includes('Item: acme/secret#10 (issue) \u2014 title left out (private repository)'), facts.description);
  assert.ok(!facts.description.includes('Secret linked issue'), 'nothing of the repository\u2019s own text is prefilled');
});

test('on a phone the report names the actions the sheet offered', () => {
  const p = page(true);
  p.ctx.stageTrackerOpenRowReport(ROW);
  assert.equal(p.log.reports.length, 1, 'one call, nothing sent');
  const line = (p.log.reports[0][1].description.split('\n').find(l => l.startsWith('Actions offered: ')) || '');
  assert.ok(line.includes('Select multiple rows'), 'the phone sheet\u2019s own entries are named: ' + line);
  assert.ok(line.includes('Copy link') && line.includes('Hold'), 'the row\u2019s own entries stay: ' + line);
});

test('the report entry is never listed twice', () => {
  const p = page();
  const actions = p.ctx.stageTrackerMenuReportLast(ROW, [p.ctx.stageTrackerReportMenuItem(), { id: 'hold', label: 'Hold', enabled: true }]);
  assert.equal(actions.filter(a => a.id === 'report').length, 1);
});

// ---- the form half: the shipped feedback form on the same page ----------

function formPage() {
  const { document } = createDocument('<div id="activity-monitor-panel"></div>', 'https://hive.test/');
  const fetches = [];
  const ctx = vm.createContext({
    console, document, URL, URLSearchParams,
    fetch: async (url, opts) => { fetches.push([String(url), (opts && opts.method) || 'GET']); return { ok: false, status: 503, statusText: '', text: async () => '', json: async () => ({}) }; },
    setTimeout: () => 0, setInterval: () => 0, clearTimeout() {}, clearInterval() {},
    addEventListener() {}, removeEventListener() {},
    localStorage: { getItem: () => null, setItem() {}, removeItem() {} },
    navigator: { userAgent: 'node-test', platform: 'linux', language: 'en' },
    screen: { width: 1200, height: 800 },
    location: { href: 'https://hive.test/', hash: '', search: '', pathname: '/', origin: 'https://hive.test/' },
    showToast: () => {}, hiveRememberModalOpen: () => {},
  });
  ctx.window = ctx;
  ctx.window.innerWidth = 1200; ctx.window.innerHeight = 800;
  vm.runInContext(src('feedback'), ctx);
  vm.runInContext(src('tracker-row-report'), ctx);
  return { ctx, document, fetches };
}
const settle = async () => { for (let i = 0; i < 20; i++) await Promise.resolve(); };

test('the form opens with the row\u2019s facts, and closing it sends nothing', async () => {
  const p = formPage();
  p.ctx.stageTrackerOpenRowReport(ROW);
  await settle();
  const overlay = p.document.getElementById('feedback-overlay');
  assert.ok(overlay, 'the Report an Issue form is open');
  assert.equal(p.document.getElementById('feedback-title').value, 'Activity monitor row acme/api#7');
  assert.ok(p.document.getElementById('feedback-description').value.includes('Sentence shown: “CI · 13/30”'), 'the row\u2019s facts are filled in');
  p.ctx.closeFeedbackModal();
  await settle();
  assert.ok(!p.document.getElementById('feedback-overlay'), 'the form is closed');
  assert.ok(!p.fetches.some(([url, method]) => url === '/api/feedback/report'), 'closing the form sent nothing: ' + JSON.stringify(p.fetches));
});
