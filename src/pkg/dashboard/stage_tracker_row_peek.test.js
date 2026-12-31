// The card a linked number opens in a row's waiting-for text: the linked
// item's own row (js/tracker-row-peek.js, hivecommons/hive#29213). Runs the
// shipped code in testdata/mini_dom.js; placement by a real layout and
// painting need a browser.
// Run: node --test src/pkg/dashboard/stage_tracker_row_peek.test.js
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const { createDocument } = require('./testdata/mini_dom.js');

const src = name => fs.readFileSync(path.join(__dirname, 'static-src/js', name + '.js'), 'utf8');
const fn = (file, name) => { const m = new RegExp('    function ' + name + '\\([\\s\\S]*?\\n    \\}').exec(src(file)); assert.ok(m, name); return m[0]; };
const esc = v => String(v == null ? '' : v).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
const NOW = Date.parse('2026-12-31T12:00:00Z');
const gh = 'https://github.com/acme/api/issues/';
const issue = (number, title, extra) => Object.assign({ repo: 'acme/api', kind: 'issue', number, title, url: gh + number }, extra);
const ITEMS = () => [
  issue(1, 'waits', { why: 'Waiting for #2, then #7, then #9.' }), issue(2, 'the blocker'),
  issue(3, 'the host', { linked_prs: [{ number: 7, title: 'nested change' }] }),
];

function page(simple = true) {
  const { document, windowListeners } = createDocument('<div id="activity-monitor-panel"></div>', 'http://hive.test/');
  const timers = [], drawn = [], hovered = new Set();
  const window = { innerWidth: 1000, innerHeight: 600, addEventListener: (t, f) => { (windowListeners[t] = windowListeners[t] || []).push(f); } };
  class FixedDate extends Date { static now() { return NOW; } }
  const row = view => (item, stages, ctx) => {
    drawn.push({ view, number: item.number, ctx });
    return '<div class="ham-row" tabindex="0" data-ham-prs="x"><span class="ham-row-tools"><button>x</button></span><a class="ham-ref" href="' + item.url + '">#' + item.number + '</a> ' + esc(item.title)
      + ' <button class="ham-word" data-action="go">Review</button><a class="ham-ref" data-ham-peek="acme/api#1">#1</a></div>';
  };
  const ctx = vm.createContext({
    esc, console, document, window, Date: FixedDate, _stageTracker: { stages: [], items: ITEMS() }, _stageTrackerFilterCtx: { moves: { a: 1 } },
    setTimeout: f => { timers.push(f); return timers.length; }, clearTimeout: id => { if (id) timers[id - 1] = null; },
    fetch: () => { throw new Error('the card asks for nothing'); },
    stageTrackerTerminalView: d => d, stageTrackerIsStandingMeta: () => false, stageTrackerIsReviewNote: () => false,
    stageTrackerShortAgo: ms => Math.round(ms / 60000) + 'm', stageTrackerSimpleOn: () => simple,
    stageTrackerSimpleRowHtml: row('simple'), stageTrackerRowHtml: row('detailed'),
  });
  vm.runInContext([fn('tracker-filter', 'stageTrackerRowSet'), fn('tracker-row-simple', 'stageTrackerSimpleRefsHtml'), src('tracker-row-peek')].join('\n'), ctx);
  const draw = () => {
    const panel = document.getElementById('activity-monitor-panel');
    panel.children.forEach(n => n.remove());
    panel.innerHTML = ctx._stageTracker.items.map(it => `<div class="ham-row" data-ham-key="acme/api/issue#${it.number}">${ctx.stageTrackerSimpleRefsHtml(it.why || '', it)}<i class="else"></i></div>`).join('');
    document.querySelectorAll('[data-ham-peek]').forEach(adopt);
    ctx.stageTrackerPeekSync();
  };
  const adopt = el => { const real = el.matches.bind(el); el.matches = s => (s === ':hover' || s === ':focus-visible' ? hovered.has(el.id || el.getAttribute('data-ham-peek')) : real(s)); el.rect = { left: 900, right: 930, top: 560, bottom: 580 }; };
  const create = document.createElement;
  document.createElement = tag => { const el = create(tag); adopt(el); return el; };
  draw();
  const on = (type, target, extra) => { const ev = Object.assign({ type, target, stopped: 0, prevented: 0, preventDefault() { this.prevented++; }, stopPropagation() { this.stopped++; } }, extra); document.dispatchEvent(ev); return ev; };
  const tick = () => { const all = timers.splice(0, timers.length); all.forEach(f => f && f()); };
  return { ctx, document, windowListeners, drawn, hovered, draw, on, tick,
    link: n => document.querySelector(`[data-ham-peek="acme/api#${n}"]`), other: () => document.querySelector('.else'), card: () => document.getElementById('ham-peek-pop') };
}

test('hovering a linked number draws that item with the row renderer of the view', () => {
  for (const [simple, view] of [[true, 'simple'], [false, 'detailed']]) {
    const p = page(simple);
    p.on('pointerover', p.link(2));
    assert.equal(p.card(), null, 'not while the pointer only passes');
    p.tick();
    assert.equal(p.drawn.length, 1);
    assert.equal(p.drawn[0].view, view);
    assert.equal(p.drawn[0].number, 2);
    assert.match(p.card().textContent, /#2 the blocker Review/);
    assert.equal(p.link(2).getAttribute('aria-expanded'), 'true');
  }
});

test('the card is a look: no controls, no nested previews, the words stay', () => {
  const p = page();
  p.on('pointerover', p.link(2)); p.tick();
  assert.equal(p.card().querySelectorAll('button, .ham-row-tools, [tabindex], [data-action], [data-ham-peek], [data-ham-prs]').length, 0);
  assert.match(p.card().textContent, /Review/);
});

test('an item drawn inside another row shows that row and links the item', () => {
  const p = page();
  p.on('pointerover', p.link(7)); p.tick();
  assert.match(p.card().textContent, /^#7 is part of this row:.*#3 the host/);
  assert.equal(p.card().querySelector('a').getAttribute('href'), gh + '7');
  // The pull request as an item of its own, nested under its issue.
  const items = [issue(3, 'host'), issue(7, 'change', { kind: 'pr', nested_under: 3 })];
  const row = p.ctx.stageTrackerPeekRow(items, 'acme/api', 7);
  assert.equal(row.item.number, 3);
  assert.equal(row.nested, true);
  assert.equal(p.ctx.stageTrackerPeekRow(items, 'acme/other', 7), null, 'the same number elsewhere is another item');
  assert.equal(p.ctx.stageTrackerPeekRow(items, 'API', 3).item.number, 3, 'the owner may be left out');
});

test('an item with no row says its title and state, as far as the board knows', () => {
  const p = page();
  p.on('pointerover', p.link(9)); p.tick();
  assert.match(p.card().textContent, /^#9It has no row on this board/);
  p.ctx._stageTracker = { stages: [], items: ITEMS().filter(it => it.number !== 2), recently_closed: [{ repo: 'acme/api', number: 2, closed_at: new Date(NOW - 5 * 60e3).toISOString() }] };
  p.draw();
  p.on('pointerover', p.link(2)); p.tick();
  assert.equal(p.card().textContent, '#2 the blockerClosed 5m ago.', 'the title it had while it was listed');
});

test('a refresh keeps the card, and paints it again only when its row changed', () => {
  const p = page();
  p.on('pointerover', p.link(2)); p.tick();
  const card = p.card(), inside = card.firstElementChild;
  p.draw();
  assert.equal(p.card(), card);
  assert.equal(card.firstElementChild, inside, 'nothing painted');
  assert.equal(p.link(2).getAttribute('aria-expanded'), 'true', 'the new link is marked');
  p.ctx._stageTracker.items[1].title = 'renamed';
  p.draw();
  assert.equal(p.card(), card);
  assert.match(card.textContent, /renamed/);
  p.ctx._stageTracker.items[0].why = '';
  p.draw();
  assert.equal(p.card(), null, 'its link left the page');
});

test('moving away closes it, the card itself does not count as away', () => {
  const p = page();
  p.on('pointerover', p.link(2)); p.tick();
  p.hovered.add('acme/api#2');
  p.on('pointerover', p.other()); p.tick();
  assert.ok(p.card(), 'back over the link in time');
  p.hovered.clear();
  p.on('pointerover', p.other()); p.on('pointerover', p.card().firstElementChild); p.tick();
  assert.ok(p.card());
  p.on('pointerover', p.other()); p.tick();
  assert.equal(p.card(), null);
});

test('keyboard focus opens it, Escape closes it and it stays closed', () => {
  const p = page();
  p.on('focusin', p.link(2));
  assert.equal(p.card(), null, 'focus by a click does not open it');
  p.hovered.add('acme/api#2');
  p.on('focusin', p.link(2));
  assert.ok(p.card());
  const ev = p.on('keydown', p.link(2), { key: 'Escape' });
  assert.equal(p.card(), null);
  assert.equal(ev.stopped, 1);
  p.draw();
  p.on('focusin', p.link(2));
  assert.equal(p.card(), null, 'a refresh that focuses the link again does not bring it back');
  p.on('focusin', p.other());
  p.on('focusin', p.link(2));
  p.on('focusout', p.link(2), { relatedTarget: p.other() });
  assert.equal(p.card(), null, 'focus moved on');
});

test('a tap opens the card in place of the link; a mouse click follows the link', () => {
  const p = page();
  const tap = () => { p.on('pointerdown', p.link(2), { pointerType: 'touch' }); p.on('pointerover', p.link(2), { pointerType: 'touch' }); return p.on('click', p.link(2)); };
  assert.equal(tap().prevented, 1);
  assert.equal(p.card().querySelector('a').getAttribute('href'), gh + '2');
  tap();
  assert.equal(p.card(), null, 'a second tap closes it');
  tap();
  p.on('pointerdown', p.other(), { pointerType: 'touch' });
  assert.equal(p.card(), null, 'a tap elsewhere closes it');
  p.on('pointerdown', p.link(2), { pointerType: 'mouse' });
  assert.equal(p.on('click', p.link(2)).prevented, 0);
});

test('it stays inside the window and leaves with its link', () => {
  const p = page();
  p.on('pointerover', p.link(2)); p.tick();
  // The card is 100 x 40 in this DOM; the link is at the bottom right.
  assert.equal(p.card().style.left, '892px');
  assert.equal(p.card().style.top, '516px');
  p.link(2).rect = { left: 10, right: 40, top: 100, bottom: 120 };
  p.windowListeners.scroll.forEach(f => f({ target: p.document }));
  assert.equal(p.card().style.top, '124px', 'follows its link');
  p.link(2).rect = { left: 10, right: 40, top: -60, bottom: -40 };
  p.windowListeners.scroll.forEach(f => f({ target: p.document }));
  assert.equal(p.card(), null);
});
