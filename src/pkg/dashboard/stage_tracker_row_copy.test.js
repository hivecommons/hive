// "Copy link" is the first entry of the activity monitor's row menu
// (js/tracker-row-copy.js, hivecommons/hive#28014), from each way in: a right
// click on the issue number, one on the pull request number, and the row's ⋯
// button. Runs the shipped menu code on rows parsed by testdata/mini_dom.js.
// Run: node --test src/pkg/dashboard/stage_tracker_row_copy.test.js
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
const ISSUE = { repo: 'acme/api', kind: 'issue', number: 5, title: 'An issue', url: gh + 'issues/5', simple: { surface }, linked_prs: [{ number: 7, url: gh + 'pull/7' }] };
const PR = { repo: 'acme/api', kind: 'pr', number: 7, title: 'A fix', url: gh + 'pull/7', simple: { surface } };
const ALONE = { repo: 'acme/api', kind: 'pr', number: 9, title: 'Alone', url: gh + 'pull/9', simple: { surface }, closed_issue: { number: 3 } };
const refs = { issue5: `<a class="ham-ref" href="${gh}issues/5">#5</a>`, pr7: `<a class="ham-pr-ref" href="${gh}pull/7"><span class="ham-pr-num">#7</span></a>`, pr9: `<a class="ham-pr-ref" href="${gh}pull/9"><span class="ham-pr-num">#9</span></a>`, closed3: `<a class="ham-ref" href="${gh}issues/3">#3</a>` };
const kebab = '<span class="ham-row-tools"><button type="button" class="ham-kebab">x</button></span>';
const row = (key, cls, head) => `<div class="ham-row ham-simple ${cls}" data-ham-key="${key}">${kebab}<div class="ham-row-head">${head}</div></div>`;

function page(opts = {}) {
  const rows = opts.rows || row('acme/api/issue#5', '', refs.issue5 + refs.pr7 + `<span class="ham-badges"><a class="ham-ref" href="${gh}issues/99">#99</a></span>`)
    + row('acme/api/pr#9', 'ham-train', refs.closed3 + refs.pr9)
    + `<div class="ham-row ham-pr-group" data-ham-key="acme/api/pr#7">${kebab}<div class="ham-row-head ham-train-head">${refs.pr7}</div><ul><li class="ham-sub" data-ham-sub-key="acme/api/issue#5">${kebab}<div class="ham-row-head">${refs.issue5}</div></li></ul></div>`;
  const { document } = createDocument('<div id="activity-monitor-panel">' + rows + '</div>', 'http://hive.test/');
  // The small DOM has no <template>: a div stands in for its content.
  const make = document.createElement.bind(document);
  document.createElement = tag => { if (tag !== 'template') return make(tag); const host = make('div'); return { set innerHTML(h) { host.innerHTML = h; }, get content() { return { firstElementChild: host.children[0] }; } }; };
  const log = { copied: [], toasts: [], viewer: [] };
  const ctx = vm.createContext({
    esc, console, document, URL, window: { innerWidth: 1000, innerHeight: 800, addEventListener() {}, removeEventListener() {} },
    navigator: { clipboard: opts.clipboard === undefined ? { writeText: async t => { log.copied.push(t); } } : opts.clipboard },
    showToast: (text, kind) => log.toasts.push([text, kind]), hiveExportViewer: o => log.viewer.push(o),
    _stageTracker: { items: [ISSUE, PR, ALONE] }, _stageTrackerSel: new Set(), _stageTrackerMenu: null, STAGE_TRACKER_MENU_MARGIN: 8, STAGE_TRACKER_ACTION_LABELS: { copy: 'Copy link' },
    stageTrackerLinkedPRItem: (it, lp) => Object.assign({ repo: it.repo, kind: 'pr' }, lp),
    stageTrackerActionCtx: () => ({}), stageTrackerIsPhoneSheet: () => false, stageTrackerPhoneLayout: () => false, stageTrackerPrefetchDelegatePlan() {},
    // The full list, as the page makes it: Copy link is last there.
    stageTrackerRowActions: it => [{ id: 'decide:direction', label: 'Send back…', enabled: true }, { id: 'hold', label: 'Hold', enabled: true }, { id: 'decide:close-superseded', label: 'Close…', enabled: true }, { id: 'copy', label: 'Copy link', enabled: !!it.url }],
  });
  const names = ['stageTrackerRefOf', 'stageTrackerItemByKey', 'stageTrackerItemsForKeys', 'stageTrackerRowMenu', 'stageTrackerMenuItemHtml', 'stageTrackerMenuHasHints', 'stageTrackerMenuTextHtml', 'stageTrackerMenuHtml', 'stageTrackerMenuPosition', 'stageTrackerMenuItems', 'stageTrackerMenuFocus', 'stageTrackerSetMenuOpen', 'stageTrackerCloseMenu', 'stageTrackerMenuOffersDelegate', 'stageTrackerOpenMenu', 'stageTrackerMenuTargets', 'hamRowMenu', 'stageTrackerCopyLink', 'runRowAction', 'stageTrackerDoAction'];
  const oneLine = /function (?:stageTrackerRefOf|stageTrackerItemKey)\([^\n]*\n|async function stageTrackerDoAction\([^\n]*\n/g;
  const lines = (actions.match(oneLine) || []).concat(src('tracker-merged').match(oneLine) || []);
  vm.runInContext(lines.concat(names.filter(n => n !== 'stageTrackerRefOf' && n !== 'stageTrackerDoAction').map(n => fn(actions, n)), fn(src('tracker-health'), 'stageTrackerSurfaceMenu'), src('tracker-row-copy')).join('\n'), ctx);
  const rightClick = el => { const t = ctx.stageTrackerMenuTargets(el); ctx.stageTrackerOpenMenu(t.items, { x: 1, y: 1, restore: t.restore }); return ctx._stageTrackerMenu; };
  const dots = el => { ctx.hamRowMenu(null, el); return ctx._stageTrackerMenu; };
  return { ctx, log, document, rightClick, dots, q: s => document.querySelector(s), entries: m => Array.from(m.el.querySelectorAll('.ham-menu-item')) };
}
const settle = async () => { for (let i = 0; i < 20; i++) await Promise.resolve(); };

// [how the menu is opened, the element, the address it copies]
const WAYS = [
  ['right click on the issue number', 'rightClick', '[data-ham-key="acme/api/issue#5"] .ham-ref', ISSUE.url],
  ['right click on the pull request number of the same row', 'rightClick', '[data-ham-key="acme/api/issue#5"] .ham-pr-num', PR.url],
  ['the ⋯ button of that row', 'dots', '[data-ham-key="acme/api/issue#5"] .ham-kebab', ISSUE.url],
  ['right click on a pull request row in a merge train', 'rightClick', '.ham-train .ham-pr-num', ALONE.url],
  ['the ⋯ button of a pull request row', 'dots', '.ham-train .ham-kebab', ALONE.url],
  ['right click on the closed issue a pull request row names', 'rightClick', '.ham-train .ham-ref', gh + 'issues/3'],
  ['right click on the heading of a pull request group', 'rightClick', '.ham-pr-group .ham-pr-num', PR.url],
  ['the ⋯ button of a pull request group', 'dots', '.ham-pr-group .ham-kebab', PR.url],
  ['right click on an issue in that group', 'rightClick', '.ham-sub .ham-ref', ISSUE.url],
  ['the ⋯ button of an issue in that group', 'dots', '.ham-sub .ham-kebab', ISSUE.url],
];
for (const [name, how, where, url] of WAYS) {
  test('Copy link is first and copies the right address: ' + name, async () => {
    const p = page();
    const menu = p[how](p.q(where));
    const first = p.entries(menu)[0];
    assert.equal(first.textContent, 'Copy link');
    assert.equal(first.getAttribute('data-ham-act'), 'copy');
    assert.equal(p.entries(menu).filter(b => b.getAttribute('data-ham-act') === 'copy').length, 1, 'once');
    const [, repoPath, number] = /github\.com\/(acme\/api)\/\w+\/(\d+)/.exec(url);
    assert.ok(menu.el.querySelector('.ham-menu-head').textContent.startsWith(repoPath + '#' + number), 'the header names the item that is copied');
    await p.ctx.stageTrackerDoAction(menu.items, 'copy');
    assert.deepEqual(p.log.copied, [url]);
    assert.deepEqual(p.log.toasts, [['Link copied', 'success']]);
  });
}

test('the entries the server lists still follow it, unchanged', () => {
  const p = page();
  const said = p.entries(p.dots(p.q('.ham-kebab'))).map(b => b.textContent);
  assert.deepEqual(said, ['Copy link', 'Send back with a note…', 'Close…', 'Hold']);
});

test('a number inside a chip is not the row: the menu stays on the row', () => {
  const p = page();
  assert.equal(p.rightClick(p.q('.ham-badges .ham-ref')).items[0].url, ISSUE.url);
});

test('an issue the board only links to offers the link and nothing else', () => {
  const p = page();
  assert.equal(p.entries(p.rightClick(p.q('.ham-train .ham-ref'))).length, 1);
});

test('without a clipboard, or when the browser refuses it, the link is shown to copy by hand', async () => {
  for (const clipboard of [null, { writeText: async () => { throw new Error('denied'); } }]) {
    const p = page({ clipboard });
    await p.ctx.stageTrackerDoAction([PR], 'copy');
    await settle();
    assert.equal(p.log.viewer.length, 1);
    assert.equal(p.log.viewer[0].text, PR.url);
    assert.deepEqual(p.log.toasts, [], 'it does not claim success');
  }
});
