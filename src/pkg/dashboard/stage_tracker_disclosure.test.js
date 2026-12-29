// An expander stays as the reader left it while the dashboard redraws
// (disclosure.js, hivecommons/hive#27841): the PR overlap report closed again
// the moment it was opened, because the region was painted anew on every poll.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const JS = path.join(__dirname, 'static-src/js');
const file = name => fs.readFileSync(path.join(JS, name + '.js'), 'utf8');
const esc = v => String(v == null ? '' : v).replace(/[&<>"']/g, ch => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[ch]));

// A region just large enough for the test: its <details> are elements with an
// open state, and innerHTML writes them back as a browser does (open="").
function region() {
  const el = { writes: 0, parts: [], all: [] };
  Object.defineProperty(el, 'innerHTML', {
    get: () => el.parts.map(p => typeof p === 'string' ? p : '<details' + Object.entries(p.attrs).map(([k, v]) => ` ${k}="${v}"`).join('') + (p.open ? ' open=""' : '') + '>').join(''),
    set(html) {
      el.writes++;
      el.parts = String(html).split(/(<details\b[^>]*>)/).map(p => {
        if (!p.startsWith('<details')) return p;
        const attrs = {};
        for (const m of p.slice(8, -1).matchAll(/([\w-]+)="([^"]*)"/g)) attrs[m[1]] = m[2];
        return { attrs, open: / open(?=[ >])/.test(p), getAttribute: k => (k in attrs ? attrs[k] : null), hasAttribute: k => k in attrs, setAttribute(k, v) { attrs[k] = v; } };
      });
      el.all = el.parts.filter(p => typeof p !== 'string');
    },
  });
  el.querySelectorAll = () => el.all.filter(d => 'data-keep' in d.attrs);
  return el;
}
function page(saved) {
  const storage = saved || new Map();
  const listeners = {};
  const root = region();
  const ctx = { console, Map, Set, WeakMap, Date, Math, JSON, Number, String, Array, Object, esc, storage,
    localStorage: { getItem: k => (storage.has(k) ? storage.get(k) : null), setItem: (k, v) => storage.set(k, v), removeItem: k => storage.delete(k) },
    document: { addEventListener: (type, fn) => { listeners[type] = fn; }, getElementById: id => (id === 'activity-monitor-head-trains' ? root : null) } };
  ctx.window = ctx;
  ctx.sessionStorage = ctx.localStorage;
  vm.createContext(ctx);
  vm.runInContext(file('dashboard-prefs'), ctx);
  vm.runInContext(file('disclosure'), ctx);
  vm.runInContext(file('approvals').match(/ {4}var _painted;\n {4}function setIfChanged[\s\S]*?\n {4}}\n/)[0], ctx);
  vm.runInContext(file('tracker-native-queue'), ctx);
  // The reader's click: the browser sets open and then delivers toggle.
  const click = (d, deliver = true) => { d.open = !d.open; if (deliver) listeners.toggle({ target: Object.assign(d, { matches: () => 'data-keep' in d.attrs }) }); };
  return { ctx, root, storage, click, draw: data => ctx.stageTrackerHeadTrainsSync(data, Date.parse('2026-12-28T12:00:00Z'), '') };
}

// The report's data: one train of three on v6 and one of two on v5.
const row = (number, base, pairs) => ({ kind: 'pr', repo: 'hive', number, base_ref: base, url: 'https://github.com/acme/hive/pull/' + number,
  head_overlap: { with: pairs.map(([n, files, total]) => ({ number: n, level: 'same-file', files, files_total: total || files.length })) } });
const FILES = { tracker: 'src/pkg/dashboard/stage_tracker.go', css: 'src/pkg/dashboard/static-src/css/tracker.css', docs: 'docs/runs.md' };
function report(front) {
  const members = [27789, 27801, 27825].filter(n => n >= front);
  return { items: [row(27789, 'v6', [[27801, [FILES.tracker, FILES.css]], [27825, [FILES.tracker]]]), row(27801, 'v6', [[27789, [FILES.tracker, FILES.css]], [27825, [FILES.tracker], 3]]),
    row(27825, 'v6', [[27789, [FILES.tracker]], [27801, [FILES.tracker], 3]]), row(5, 'v5', [[6, [FILES.docs]]]), row(6, 'v5', [[5, [FILES.docs]]])],
  head_overlap: { repos: [{ repo: 'acme/hive', trains: [
    { id: 'v6#' + front, base: 'v6', members: members.map(number => ({ number, heads: 1 })) },
    { id: 'v5#5', base: 'v5', members: [{ number: 5, heads: 1 }, { number: 6, heads: 2 }] }] }] } };
}
const summaries = root => root.innerHTML.match(/<summary>[^<]*/g).map(s => s.slice(9));
const openOnes = root => root.all.map((d, i) => (d.open ? summaries(root)[i] : null)).filter(Boolean);

test('an opened report stays open: same data, changed data, a changed front, and a reload', () => {
  const p = page();
  p.draw(report(27789));
  assert.deepEqual(summaries(p.root), ['v6#27789', 'v5#5']);
  assert.deepEqual(openOnes(p.root), []);
  const writes = p.root.writes, first = p.root.all[0];
  p.click(first);
  assert.equal(p.root.writes, writes, 'opening it draws nothing');
  p.draw(report(27789));
  assert.equal(p.root.writes, writes, 'identical data does not replace the element');
  assert.equal(p.root.all[0], first);
  assert.deepEqual(openOnes(p.root), ['v6#27789']);
  // The front merged: the train has another id and one member less.
  p.draw(report(27801));
  assert.equal(p.root.writes, writes + 1);
  assert.deepEqual(openOnes(p.root), ['v6#27801']);
  // A reload: a new page over the same browser storage.
  const again = page(p.storage);
  again.draw(report(27801));
  assert.deepEqual(openOnes(again.root), ['v6#27801']);
  // Closing it is kept the same way.
  again.click(again.root.all[0]);
  again.draw(report(27789));
  assert.deepEqual(openOnes(again.root), []);
});

test('a redraw between the click and its toggle event keeps the click', () => {
  const p = page();
  p.draw(report(27789));
  p.click(p.root.all[1], false);
  p.draw(report(27801));
  assert.deepEqual(openOnes(p.root), ['v5#5']);
});

test('an expander drawn open by default stays closed once the reader closed it', () => {
  const p = page();
  const html = n => '<details open data-keep="advice:bands"><summary>Bands ' + n + '</summary></details>';
  p.ctx.setIfChanged(p.root, html(1));
  assert.equal(p.root.all[0].open, true);
  p.click(p.root.all[0]);
  p.ctx.setIfChanged(p.root, html(2));
  assert.equal(p.root.all[0].open, false);
});

test('denied storage never throws and keeps the state for the visit', () => {
  const p = page();
  p.ctx.localStorage.setItem = () => { throw new Error('quota'); };
  p.draw(report(27789));
  p.click(p.root.all[0]);
  p.draw(report(27801));
  assert.deepEqual(openOnes(p.root), ['v6#27801']);
});

test('the expanded report says which pull requests overlap on which files', () => {
  const p = page();
  p.draw(report(27789));
  const v6 = p.root.innerHTML.split('<summary>')[1].replace(/<\/li>/g, '\n').replace(/<[^>]+>/g, ' ').replace(/[ ]+/g, ' ').split('\n').map(s => s.trim()).filter(Boolean);
  assert.deepEqual(v6.slice(0, 5), [
    'v6#27789 #27789 1 head',
    '#27801 1 head',
    '#27825 1 head',
    'Files they share ' + FILES.tracker + ' #27789 #27801 #27825',
    FILES.css + ' #27789 #27801',
  ]);
  assert.match(p.root.innerHTML, /at least 2 more in one pair/);
  assert.match(p.root.innerHTML, /docs\/runs\.md<\/code><span class="ham-train-pop-prs">#5 #6</);
});

// Why an expander needs no name: its file draws it once, for a dialog, a form
// or a settings tab the page does not redraw under the reader, or keeps the
// open state itself. Everything else is in a region some poll paints again.
const NOT_REDRAWN = {
  'config-agent': 'settings dialog', 'config-dialog': 'settings dialog', 'config-features': 'settings dialog', 'config-sandbox-source': 'settings dialog',
  'config-sentinel': 'settings dialog', 'config-tabs': 'settings dialog', 'config-watchdog-security': 'settings dialog', 'plan-agent-controls': 'settings dialog',
  'config-workflows-editor': 'keeps its own state', 'config-workflows-ingest-sources': 'keeps its own state', 'config-workflows-library': 'keeps its own state', 'config-task-workflows': 'keeps its own state',
  'customers': 'keeps its own state (data-ui-key)', 'evidence': 'keeps its own state', 'inbox-mail-log': 'keeps its own state', 'backends-tokens': 'keeps its own state',
  'sessions': 'a region holding an open one is not redrawn', 'chat': 'a sent message is not redrawn', 'feedback': 'dialog', 'inbox': 'settings form',
  'knowledge': 'drawn on the reader\'s action', 'meeting-attendee-model': 'settings form',
};
test('every <details> in a region that polling redraws names itself (data-keep)', () => {
  const unnamed = [], used = new Set();
  for (const name of fs.readdirSync(JS).filter(f => f.endsWith('.js')).map(f => f.slice(0, -3))) {
    file(name).split('\n').forEach((line, i) => {
      if (/^\s*(\/\/|\*|\/\*)/.test(line) || line.includes('.replace(/<details')) return;
      for (const m of line.matchAll(/<details\b(?:[^>$'"`]|\$\{[^}]*\}|"[^"]*"|'[^']*'|`[^`]*`)*/g)) {
        if (m[0].includes('data-keep')) continue;
        if (NOT_REDRAWN[name]) used.add(name); else unnamed.push(name + '.js:' + (i + 1));
      }
    });
  }
  assert.deepEqual(unnamed, [], 'a poll closes these under the reader: give each a data-keep key (disclosure.js)');
  assert.deepEqual(Object.keys(NOT_REDRAWN).filter(n => !used.has(n)), [], 'these files draw no unnamed <details>; drop them from the list');
});
