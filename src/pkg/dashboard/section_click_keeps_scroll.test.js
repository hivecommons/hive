// A click inside a dashboard section never moves its scroll position
// (hivecommons/hive#27798).
//
// Selecting an item in a scrolled Inbox re-rendered the panel with innerHTML.
// Every row became a new element, and a new row that uses content-visibility
// stands at its placeholder height until it is drawn. Measured in Chrome: rows
// of 153 to 197px at 80px shortened the section from 2177 to 1555px, and the
// browser pulled its scroll position from 1418 back to 995. The code is lifted
// out of the generated index.html and run against a small DOM with just enough
// layout: boxes that scroll and clamp, and rows that are at placeholder height
// until they have been painted once. That layout is a model: the real clamp
// needs a browser.
// Run: node --test src/pkg/dashboard/section_click_keeps_scroll.test.js
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');
const has = name => html.includes('function ' + name + '(');
const fnSrc = name => {
  let start = html.indexOf('function ' + name + '(');
  assert.ok(start >= 0, name + ' not found in index.html');
  if (html.slice(start - 6, start) === 'async ') start -= 6;
  let depth = 0;
  for (let i = html.indexOf('{', start); i < html.length; i++) {
    if (html[i] === '{') depth++;
    else if (html[i] === '}' && --depth === 0) return html.slice(start, i + 1);
  }
  throw new Error(name + ' has no end');
};
const between = (head, tail) => {
  const begin = html.indexOf(head), end = html.indexOf(tail, begin);
  assert.ok(begin >= 0 && end > begin, head + ' not found in index.html');
  return html.slice(begin, end);
};
const escapeHtml = s => String(s == null ? '' : s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');

// ---- a small DOM -----------------------------------------------------------
const LIST_H = 500, PLACEHOLDER_H = 80, ROW_H = 170, EXPANDED_H = 250, SECTION_H = 640, SECTION_TOP = 100, HEAD_H = 60;
const VOID = ['INPUT', 'IMG', 'BR'];
const layout = { phone: false };
class Node {
  constructor(type, tag, text) { this.nodeType = type; this.tagName = tag; this.nodeValue = text; this.childNodes = []; this.parentElement = null; this.attrs = {}; this._top = 0; this.scrollLeft = 0; }
  get attributes() { return Object.entries(this.attrs).map(([name, value]) => ({ name, value })); }
  getAttribute(k) { return k in this.attrs ? this.attrs[k] : null; }
  setAttribute(k, v) { this.attrs[k] = String(v); }
  hasAttribute(k) { return k in this.attrs; }
  removeAttribute(k) { delete this.attrs[k]; }
  get id() { return this.attrs.id || ''; }
  get className() { return this.attrs.class || ''; }
  get classList() { const has = c => this.className.split(/\s+/).includes(c); return { contains: has }; }
  get dataset() { const d = {}; for (const k in this.attrs) if (k.startsWith('data-')) d[k.slice(5).replace(/-(.)/g, (m, c) => c.toUpperCase())] = this.attrs[k]; return d; }
  get children() { return this.childNodes.filter(n => n.nodeType === 1); }
  get isConnected() { let n = this; while (n.parentElement) n = n.parentElement; return n === root; }
  contains(o) { for (; o; o = o.parentElement) if (o === this) return true; return false; }
  adopt(n) { if (n.parentElement) n.remove(); n.parentElement = this; return n; }
  appendChild(n) { this.adopt(n); this.childNodes.push(n); return n; }
  insertBefore(n, ref) { this.adopt(n); this.childNodes.splice(this.childNodes.indexOf(ref), 0, n); return n; }
  remove() { const p = this.parentElement; if (p) { p.childNodes.splice(p.childNodes.indexOf(this), 1); this.parentElement = null; } }
  replaceWith(n) { const p = this.parentElement; p.insertBefore(n, this); this.remove(); }
  cloneNode() { if (this.nodeType === 3) return new Node(3, undefined, this.nodeValue); const c = new Node(1, this.tagName); Object.assign(c.attrs, this.attrs); return c; }
  get textContent() { return this.nodeType === 3 ? this.nodeValue : this.childNodes.map(n => n.textContent).join(''); }
  get innerHTML() { return this.childNodes.map(n => n.outerHTML).join(''); }
  get outerHTML() {
    if (this.nodeType === 3) return this.nodeValue;
    const t = this.tagName.toLowerCase(), a = this.attributes.map(x => ` ${x.name}="${x.value}"`).join('');
    return VOID.includes(this.tagName) ? `<${t}${a}>` : `<${t}${a}>${this.innerHTML}</${t}>`;
  }
  set innerHTML(src) {
    this.childNodes.forEach(n => { n.parentElement = null; });
    this.childNodes = [];
    let at = this;
    for (const m of src.matchAll(/<\/([a-z0-9]+)>|<([a-z0-9]+)((?:\s+[a-z-]+(?:="[^"]*")?)*)\s*>|([^<]+)/gi)) {
      if (m[1]) at = at.parentElement;
      else if (m[4]) at.appendChild(new Node(3, undefined, m[4]));
      else {
        const el = new Node(1, m[2].toUpperCase());
        for (const a of m[3].matchAll(/([a-z-]+)(?:="([^"]*)")?/gi)) el.attrs[a[1]] = a[2] || '';
        at.appendChild(el);
        if (!VOID.includes(el.tagName)) at = el;
      }
    }
    assert.strictEqual(at, this, 'balanced markup');
  }
  matches(sel) {
    return sel.split(',').some(one => {
      const rest = one.trim().replace(/\[([a-z-]+)(?:="((?:\\.|[^"])*)")?\]|([.#]?)((?:\\.|[\w-])+)/gi, (m, attr, val, kind, name) => {
        const un = s => s.replace(/\\(.)/g, '$1');
        const ok = attr ? this.hasAttribute(attr) && (val === undefined || this.attrs[attr] === un(val))
          : kind === '.' ? this.classList.contains(un(name)) : kind === '#' ? this.id === un(name) : this.tagName === name.toUpperCase();
        return ok ? '' : '!';
      });
      return rest === '';
    });
  }
  closest(sel) { for (let n = this; n; n = n.parentElement) if (n.matches(sel)) return n; return null; }
  querySelectorAll(sel) {
    const out = [];
    const direct = sel.startsWith(':scope > ');
    const s = direct ? sel.slice(9) : sel;
    const walk = n => n.children.forEach(c => { if (c.matches(s)) out.push(c); if (!direct) walk(c); });
    walk(this);
    return out;
  }
  querySelector(sel) { return this.querySelectorAll(sel)[0] || null; }
  focus() {}
  // layout
  get shown() { return this.isConnected && !(layout.phone && this.closest('.inbox-mail-main') && this.closest('.has-reading')); }
  get clientHeight() { return this.classList.contains('kb-fact-list') && !this.classList.contains('inbox-list') ? LIST_H : this.id === 'inbox-section' ? SECTION_H : this.height; }
  get height() {
    if (!this.shown) return 0;
    if (this.classList.contains('kb-fact-item')) return !this._painted ? PLACEHOLDER_H : this.hasAttribute('data-open') ? EXPANDED_H : ROW_H;
    if (this.id === 'inbox-reading') return 300;
    return this.children.reduce((n, c) => n + c.height, 0);
  }
  get scrollHeight() {
    if (this.id === 'inbox-section') return HEAD_H + (this.querySelectorAll('.inbox-list').filter(l => l.shown).map(l => l.height)[0] || SECTION_H);
    return this.children.reduce((n, c) => n + c.height, 0);
  }
  get scrollTop() { this._top = Math.max(0, Math.min(this._top, this.scrollHeight - this.clientHeight)); return this._top; }
  set scrollTop(v) { this._top = v; this._top = this.scrollTop; }
  getClientRects() { return this.shown ? [1] : []; }
  getBoundingClientRect() {
    const list = this.classList.contains('kb-fact-item') ? this.closest('.kb-fact-list') : null;
    let top;
    if (list) {
      top = list.getBoundingClientRect().top - list.scrollTop;
      for (const c of list.children) { if (c === this) break; top += c.height; }
    } else if (this.id === 'inbox-section') top = SECTION_TOP;
    else top = SECTION_TOP + HEAD_H - (this.closest('#inbox-section') || { scrollTop: 0 }).scrollTop;
    // position: sticky, beside the list
    if (this.id === 'inbox-reading' && !layout.phone) top = Math.max(top, SECTION_TOP);
    const h = (this.classList.contains('kb-fact-list') && !this.classList.contains('inbox-list')) || this.id === 'inbox-section' ? this.clientHeight : this.height;
    return { top, bottom: top + h, height: h, left: 0, width: 800 };
  }
}
const root = new Node(1, 'BODY');

// ---- the section scroll code, on that DOM ----------------------------------
const PREFS_SRC = between('// ── Per-viewer dashboard preferences', '// ── View level before the first paint');
const BOOT_SRC = between('// ── Fixed-size dashboard sections: boot', '(function() {\n  // One section full screen');
const SIZE_SRC = between('// ── Fixed-size dashboard sections ─', "if (typeof document !== 'undefined') {");
const SIZE_NAMES = ['sectionScrollBy', 'sectionScrollerOf', 'sectionInputNote', 'sectionScrolled', 'sectionAnchorOf', 'sectionPaintKeep', 'sectionInnerNote', 'sectionReveal', 'sectionRevealDelta', 'sectionKeyKind'].filter(has);
const CSSStub = { escape: s => String(s).replace(/[^\w-]/g, '\\$&') };

// ---- the Inbox, with its real render, list and reading pane ----------------
const INBOX_FNS = ['renderInbox', 'inboxPreserveAudio', 'inboxToggleSelect', 'inboxToggleSummary', 'inboxShownItems', 'inboxPruneSelection', 'inboxItemKey', 'inboxKeyRef', 'inboxFind',
  'inboxOpenReading', 'inboxCloseReading', 'inboxMailShellHtml', 'inboxApplyFocus', 'morphDomNode', 'morphDomAttributes', 'morphInnerHtml', 'morphKey', 'morphAlignKeys',
  'inboxPlaceView', 'inboxPlaceList', 'inboxKeepPlace'].filter(has);
function inbox({ phone = false } = {}) {
  layout.phone = phone;
  root.innerHTML = '<div id="hive-dashboard-root"><div id="inbox-section" data-dashboard-section="1"><div id="inbox-panel"></div></div></div>';
  const now = { t: 10000 };
  const document = {
    documentElement: { classList: { contains: () => true, add() {}, remove() {} } }, activeElement: null,
    getElementById: id => root.querySelector('#' + id), querySelector: s => root.querySelector(s), querySelectorAll: s => root.querySelectorAll(s),
  };
  const window = { CSS: CSSStub, innerHeight: 900, scrollX: 0, scrollY: 0, _hiveRole: 'owner', scrollBy() { throw new Error('the page scrolled'); }, scrollTo() { throw new Error('the page scrolled'); } };
  const cache = { items: Array.from({ length: 40 }, (x, i) => ({ source: 'plaud', id: 'n' + i, title: 'Note ' + i })) };
  const content = {};
  const api = new Function('document', 'window', 'performance', 'setTimeout', 'CSS', 'escapeHtml', '_inboxCache', '_inboxContent', 'inboxLoadContent',
    `${PREFS_SRC}\n${BOOT_SRC}\n${SIZE_SRC}
    let _inboxSelected = new Set(), _inboxExpanded = new Set(), _inboxReadingKey = '', _inboxFolderDrawerOpen = false, _inboxShowProcessed = false, _inboxFocusKey = '', _inboxShareMenu = null, _inboxAddOpen = false;
    let _inboxPlace = null, _inboxPlaceView = '', _inboxFolderSel = '';
    const yes = () => true, no = () => false, none = () => '';
    const refreshSectionCardShell = none, setSectionSummary = none, inboxRoleKnown = yes, inboxRoleAllowed = yes, viewerIsOwner = no, inboxCanAdd = no, inboxFoldersEnabled = no, inboxCanShare = yes, inboxSourcesHtml = none;
    const inboxListHtml = shown => '<div class="inbox-list-header">Items</div><div class="kb-fact-list inbox-list">' + shown.map(it => { const k = inboxItemKey(it);
      return '<div class="kb-fact-item inbox-item" data-inbox-key="' + k + '"' + (_inboxExpanded.has(k) ? ' data-open="1"' : '') + '><input type="checkbox"' + (_inboxSelected.has(k) ? ' checked=""' : '') + '>' + it.title + '</div>'; }).join('') + '</div>';
    const inboxReadingPaneHtml = () => '<aside class="inbox-reading" id="inbox-reading">' + _inboxReadingKey + '</aside>';
    ${INBOX_FNS.map(fnSrc).join('\n')}
    return { ${INBOX_FNS.concat(SIZE_NAMES).join(', ')}, folder: v => { _inboxFolderSel = v; } };`)(
    document, window, { now: () => now.t }, () => 1, CSSStub, escapeHtml, cache, content, () => {});
  api.renderInbox();
  const paint = () => { root.querySelectorAll('.kb-fact-item').forEach(r => { r._painted = true; }); };
  paint();
  const sec = root.querySelector('#inbox-section');
  return { api, cache, sec, now, paint, rows: () => root.querySelectorAll('[data-inbox-key]'), list: () => root.querySelector('.inbox-list'),
    offset: key => root.querySelector('[data-inbox-key="' + key + '"]').getBoundingClientRect().top };
}

for (const [what, act] of [
  ['ticking', h => h.api.inboxToggleSelect('plaud', 'n38')],
  ['expanding', h => h.api.inboxToggleSummary('plaud', 'n38')],
  ['opening', h => h.api.inboxOpenReading('plaud', 'n38')],
]) {
  test(what + ' an item in a scrolled Inbox leaves the section and the item where they are', () => {
    const h = inbox();
    h.sec.scrollTop = 6000; // the end of the list, where a shorter list takes the position away
    const at = h.sec.scrollTop, before = h.offset('plaud/n38'), rows = h.rows();
    act(h);
    assert.strictEqual(h.sec.scrollTop, at, 'the section went elsewhere');
    assert.strictEqual(h.offset('plaud/n38'), before, 'the selected item moved on screen');
    assert.deepStrictEqual(h.rows().map((r, i) => r === rows[i]), rows.map(() => true), 'no row is replaced: a new one is at placeholder height');
    h.paint();
    act(h); // once more: undoing it, or opening it again
    assert.strictEqual(h.sec.scrollTop, at);
    assert.strictEqual(h.offset('plaud/n38'), before);
  });
}

test('one click draws the Inbox once, and a refresh that changes nothing not at all', () => {
  const h = inbox();
  let marked = 0, drawn = 0;
  const open = new Function('renderInbox', 'inboxMailMarkRead', '_inboxContent', 'inboxLoadContent', "let _inboxReadingKey = '';\n" + fnSrc('inboxOpenReading') + '\nreturn inboxOpenReading;');
  open(() => { drawn++; }, () => { marked++; return true; }, { 'plaud/a': {} }, () => {})('plaud', 'a');
  assert.deepStrictEqual([marked, drawn], [1, 0], 'marking an unread item draws it');
  open(() => { drawn++; }, () => false, { 'plaud/a': {} }, () => {})('plaud', 'a');
  assert.strictEqual(drawn, 1, 'an item already read is drawn here');
  const first = h.rows()[0], attrs = first.attrs;
  let writes = 0;
  first.setAttribute = (k, v) => { writes++; attrs[k] = v; };
  first.replaceWith = () => { writes++; };
  h.api.renderInbox();
  assert.strictEqual(writes, 0);
});

test('items that arrive or leave above the reader do not move the item they are on; a section at its top shows them', () => {
  const h = inbox();
  h.sec.scrollTop = 2500;
  const key = 'plaud/n20', before = h.offset(key), node = h.rows()[20];
  h.cache.items.unshift({ source: 'plaud', id: 'new', title: 'New' });
  h.api.renderInbox();
  assert.strictEqual(h.offset(key), before);
  assert.strictEqual(h.rows()[21], node, 'its row is the same element');
  h.cache.items.splice(3, 2);
  h.api.renderInbox();
  assert.strictEqual(h.offset(key), before);
  assert.strictEqual(h.rows()[19], node);
  h.sec.scrollTop = 0;
  h.cache.items.unshift({ source: 'plaud', id: 'newer', title: 'Newer' });
  h.api.renderInbox();
  assert.strictEqual(h.sec.scrollTop, 0);
});

test('on a phone the open item covers the list; closing it returns to the same place', () => {
  const h = inbox({ phone: true });
  h.sec.scrollTop = 2500;
  const before = h.offset('plaud/n14');
  h.api.inboxOpenReading('plaud', 'n14');
  assert.deepStrictEqual(h.list().getClientRects(), [], 'the list is covered');
  h.api.renderInbox(); // the item's text arrived
  h.api.inboxCloseReading();
  assert.strictEqual(h.sec.scrollTop, 2500);
  assert.strictEqual(h.offset('plaud/n14'), before);
});

test('rows that skip drawing off screen keep their height through a re-render', () => {
  const css = (html.match(/<style[^>]*>[\s\S]*?<\/style>/g) || []).join('\n').replace(/\/\*[\s\S]*?\*\//g, '');
  const rules = Array.from(css.matchAll(/([^{}]+)\{([^{}]*)\}/g), m => [m[1].trim(), m[2]]);
  const auto = rules.filter(r => /content-visibility:\s*auto/.test(r[1]));
  assert.deepStrictEqual(auto.map(r => r[0]), ['.kb-fact-item'], 'another list that uses content-visibility: auto must be patched by key (morphKey) and listed here');
  // "auto" is what makes the browser use a drawn row's own height
  const sizes = rules.filter(r => /contain-intrinsic-(size|height|block-size)/.test(r[1]));
  assert.ok(sizes.length >= 2);
  for (const [sel, body] of sizes) assert.match(body, /contain-intrinsic-(size|height|block-size):\s*auto \d+px/, sel);
  // both lists that use the class are patched row by row
  assert.match(fnSrc('renderInbox'), /morphInnerHtml\(panel, html\)/);
  assert.match(fnSrc('renderKnowledgeFacts'), /morphInnerHtml\(el, html\)/);
  const key = new Function(fnSrc('morphKey') + '\nreturn morphKey;')();
  const row = a => Object.assign(new Node(1, 'DIV'), { attrs: a });
  assert.ok(key(row({ class: 'kb-fact-item inbox-item', 'data-inbox-key': 'plaud/a' })));
  assert.ok(key(row({ class: 'kb-fact-item', 'data-arg0': 'slug' })));
  // the reading pane stays beside the rows, so opening one far down needs no scroll
  assert.match(css, /\.inbox-reading \{ position: sticky;/);
  assert.match(css, /#inbox-section \.dash-card-body:not\(\.collapsed\) \{ overflow: clip; \}/);
});

test('a click is not scrolling: a position the browser resets for the click\'s own redraw is undone', () => {
  const h = inbox(), { api, sec, now } = h;
  const click = (touch) => {
    if (touch) { api.sectionInputNote({ type: 'touchstart' }); api.sectionInputNote({ type: 'touchend' }); } else { api.sectionInputNote({ type: 'pointerdown' }); api.sectionInputNote({ type: 'pointerup' }); }
    api.sectionInputNote({ type: 'click' });
  };
  const scrollTo = y => { sec.scrollTop = y; api.sectionScrolled(sec); };
  for (const press of [() => click(false), () => click(true), () => api.sectionInputNote({ type: 'keydown', key: 'Enter' })]) {
    api.sectionInputNote({ type: 'wheel' });
    scrollTo(300);
    now.t += 200; // selecting straight after scrolling
    press();
    scrollTo(0); // the redraw reset it
    assert.strictEqual(sec.scrollTop, 300, 'back where the reader was');
  }
  // the reader's own scrolling is still followed: a flick, the scrollbar, a key
  api.sectionInputNote({ type: 'touchstart' }); api.sectionInputNote({ type: 'touchmove' }); api.sectionInputNote({ type: 'touchend' });
  now.t += 1000;
  scrollTo(250);
  assert.strictEqual(sec.scrollTop, 250);
  api.sectionInputNote({ type: 'pointerdown' });
  scrollTo(120);
  assert.strictEqual(sec.scrollTop, 120);
  api.sectionInputNote({ type: 'pointerup' });
  api.sectionInputNote({ type: 'keydown', key: 'PageDown' });
  scrollTo(400);
  assert.strictEqual(sec.scrollTop, 400);
  // and so is a move the page makes on purpose after a click
  click(false);
  api.sectionScrollBy(sec, -100);
  api.sectionScrolled(sec);
  assert.strictEqual(sec.scrollTop, 300);
});

test('keys: only the ones that scroll count as scrolling', () => {
  const { sectionKeyKind: kind } = inbox().api;
  const el = (tagName, type) => ({ tagName, type, closest: () => (tagName === 'BUTTON' ? {} : null) });
  assert.strictEqual(kind('PageDown', el('DIV')), 'scroll');
  assert.strictEqual(kind(' ', el('DIV')), 'scroll');
  assert.strictEqual(kind(' ', el('BUTTON')), 'press');
  assert.strictEqual(kind(' ', el('INPUT', 'checkbox')), 'press');
  assert.strictEqual(kind('Enter', el('DIV')), 'press');
  assert.strictEqual(kind('x', el('TEXTAREA')), 'scroll');
  assert.strictEqual(kind('Shift', el('DIV')), '');
});

test('opened detail is brought into view only when it is off screen, by the least that shows it', () => {
  const { sectionRevealDelta: d } = inbox().api;
  assert.strictEqual(d(200, 500, 100, 700), 0, 'fully in view');
  assert.strictEqual(d(-300, 400, 100, 700), 0, 'enough of it shows');
  assert.strictEqual(d(710, 910, 100, 700), 210, 'below: just far enough to show its end');
  assert.strictEqual(d(710, 3000, 100, 700), 610, 'taller than the view: its start');
  assert.strictEqual(d(-300, 50, 100, 700), -400, 'above: its start');
  assert.strictEqual(d(710, 740, 700, 720), 10);
  assert.strictEqual(d(0, 0, 100, 700), 0, 'nothing was opened');
});

test('lists that scroll inside a section keep their position when the section is redrawn', () => {
  const { api } = inbox();
  const rows = '<div class="kb-fact-item">x</div>'.repeat(20);
  const card = repo => '<div class="card" data-repo="' + repo + '"><div class="kb-fact-list">' + rows + '</div><div class="kb-fact-list">' + rows + '</div></div>';
  const host = root.querySelector('#inbox-panel');
  host.innerHTML = card('o/a') + card('o/b');
  const box = host.querySelectorAll('.kb-fact-list')[3];
  box.scrollTop = 700;
  api.sectionInnerNote(box);
  const setIfChanged = new Function('sectionPaintKeep', fnSrc('setIfChanged') + '\nreturn setIfChanged;')(api.sectionPaintKeep);
  setIfChanged(host, card('o/new') + card('o/b') + card('o/a')); // the cards were re-ordered
  assert.deepStrictEqual(host.querySelectorAll('.kb-fact-list').map(b => b.scrollTop), [0, 0, 0, 700, 0, 0], 'the box of the same repository');
});

test('the select and expand paths of every section go through the code that keeps the place', () => {
  for (const [name, re] of [
    ['renderInbox', /morphInnerHtml\(panel, html\)/], ['renderInbox', /inboxKeepPlace\(panel, redraw\)/],
    ['setIfChanged', /sectionPaintKeep\(el, paint\)/], // Projects: its inbox and the repository cards
    ['renderKnowledge', /sectionPaintKeep\(panel, paint\)/], ['renderCustomers', /sectionPaintKeep\(host, paint\)/],
    ['toggleLifecycleJourney', /lcCaptureScroll\(\)/], ['renderReviewPipelineBoard', /el\.scrollTop = scrolls\[i\]/],
  ]) assert.match(fnSrc(name), re, name);
  assert.match(html, /const paint = \(\) => \{ el\.innerHTML = sectionCardShell\(\{ id: 'governor'/);
  // Putting the focus back after a redraw does not scroll to it.
  for (const name of ['sessionsKeepFocus', 'sessionsSelect', 'renderMeetings', 'setGovernorPRModelsColumnSort', 'renderCustomers']) {
    assert.match(fnSrc(name), /\.focus\(\{ preventScroll: true \}\)/, name);
  }
  // Nothing a click in these lists runs jumps to a place of its own.
  for (const name of ['inboxToggleSelect', 'inboxSelectAll', 'inboxToggleSummary', 'inboxToggleTranscript', 'inboxOpenReading', 'renderReviewQueue', 'kbReadFact', 'sessionsSelect', 'toggleAdvisorySection', 'toggleLifecycleJourney', 'toggleYourTurnCollapsed', 'hamNotesToggle']) {
    if (has(name)) assert.doesNotMatch(fnSrc(name), /scrollIntoView|scrollTo\(|scrollTop = 0/, name);
  }
});

// ---- the Activity Monitor: the left menu, and data updates -----------------
// The monitor's section code and its row pin together, on a list in the
// section's own box. `update` runs like a page task: the change, then what the
// browser calls for it before the paint.
const PIN_SRC = between('// ── Activity Monitor view pin', "if (typeof document !== 'undefined') {");
const BOX_TOP = 80, BOX_H = 700, LIST_TOP = 150, NAV_H = 60;
function monitor({ n = 40, scroll = 1000 } = {}) {
  const page = { rows: Array.from({ length: n }, (_, i) => ({ key: 'o/r/issue#' + (i + 1), h: 80 })), box: scroll, winY: 2000, docTop: 2000 + BOX_TOP, hover: '', now: 100000, saved: 0, rafs: [], winMoves: 0 };
  const rect = (top, h) => ({ top, bottom: top + h, height: h, left: 0, width: 800 });
  const contentH = () => LIST_TOP + page.rows.reduce((a, r) => a + r.h, 0);
  const secTop = () => page.docTop - page.winY;
  const rowTop = i => secTop() + LIST_TOP + page.rows.slice(0, i).reduce((a, r) => a + r.h, 0) - page.box;
  const node = i => { const r = page.rows[i]; return { getAttribute: () => r.key, classList: { contains: c => c === 'ham-leaving' && !!r.leaving }, getBoundingClientRect: () => rect(rowTop(i), r.h) }; };
  const cls = () => ({ contains: () => false, add() {}, remove() {}, toggle() {} });
  const sec = {
    id: 'activity-monitor-section', isConnected: true, parentElement: { id: 'hive-dashboard-root' }, classList: cls(), offsetWidth: 0, clientHeight: BOX_H,
    get scrollTop() { return page.box; }, set scrollTop(v) { page.box = Math.max(0, Math.min(contentH() - BOX_H, v)); },
    getClientRects: () => [1], getBoundingClientRect: () => rect(secTop(), BOX_H), querySelector: () => null, querySelectorAll: () => [], contains: () => false,
    closest: () => sec,
    // the page, up to the scroll margin under the navbar; never the box itself
    scrollIntoView() { page.winY = page.docTop - NAV_H; },
  };
  const panel = {
    closest: () => sec, contains: () => false, getClientRects: () => [1], getBoundingClientRect: () => rect(rowTop(0), contentH() - LIST_TOP),
    querySelectorAll: () => page.rows.map((r, i) => node(i)),
    querySelector: sel => {
      const key = sel.includes(':hover') ? page.hover : ((/data-ham-key="([^"]*)"/.exec(sel) || [])[1] || '').replace(/\\(.)/g, '$1');
      const i = page.rows.findIndex(r => r.key === key && !r.leaving);
      return i >= 0 ? node(i) : null;
    },
  };
  const document = {
    documentElement: { classList: { contains: () => true, add() {}, remove() {}, toggle() {} }, scrollHeight: 9000 }, body: { scrollHeight: 9000 }, activeElement: null, hidden: false,
    getElementById: id => (id === 'activity-monitor-section' ? sec : id === 'activity-monitor-panel' ? panel : null), querySelector: () => null, querySelectorAll: () => [],
  };
  const window = { innerHeight: 900, get scrollY() { return page.winY; }, scrollBy() { page.winMoves++; }, scrollTo() { page.winMoves++; }, addEventListener() {}, removeEventListener() {}, CSS: CSSStub, location: {} };
  const noop = () => {};
  const NAV = ['ocNavigate', 'ocScrollSectionIntoView', 'ocMaxScrollY', 'ocSettleScroll', 'ocScrollSettleActive', 'ocAfterNavLayoutSettles'];
  const PINS = ['hamViewPinCapture', 'hamViewPinApply', 'hamViewPinMutated', 'hamViewPinTurn', 'hamViewPinScrolled', 'hamViewPinKick', 'hamViewPinCurrent'].filter(has);
  const env = {
    document, window, performance: { now: () => page.now }, setTimeout: () => 1, clearTimeout: noop, CSS: CSSStub, requestAnimationFrame: fn => { page.rafs.push(fn); }, getComputedStyle: () => ({ position: 'static' }), history: { replaceState: noop },
    dashboardPlaceEnd: noop, dashboardPlaceQueueSave: () => { page.saved++; }, dashboardAliasSectionId: s => s, dashboardFeatureSectionHidden: () => false, dashboardSectionHidden: () => false,
    ocStopPanePoll: noop, ocUpdateFocusedState: noop, navPeekSectionId: () => null, navPeekRestore: () => false, navPeekExpand: () => false, ocEnsureSectionVisibleForNav: () => [], ocSectionBody: () => null,
  };
  const names = Object.keys(env);
  page.api = new Function(...names, `var _hashScrollPending = false, _stageTrackerMenu = null, _ocSelectedAgent = null, _ocScrollSettleCancel = null, _ocNavAnchorEl = null;
    const OC_NAV_SETTLE_MS = 2500, OC_SCROLL_TOLERANCE_PX = 4, OC_SCROLL_CANCEL_EVENTS = [];
    ${PREFS_SRC}\n${BOOT_SRC}\n${SIZE_SRC}\n${PIN_SRC}\n${NAV.map(fnSrc).join('\n')}
    return { ${NAV.concat(PINS, ['sectionAnchorApply', 'sectionInputNote', 'sectionScrolled']).join(', ')} };`)(...names.map(k => env[k]));
  page.frames = k => { for (let i = 0; i < k; i++) { page.now += 16; const q = page.rafs; page.rafs = []; q.forEach(f => f()); } };
  page.boxScrolled = () => { page.api.sectionScrolled(sec); page.api.hamViewPinScrolled(true); };
  page.update = change => { change(); page.api.hamViewPinMutated([{ target: { nodeType: 1, closest: () => null } }]); page.boxScrolled(); page.frames(3); };
  page.off = key => { const i = page.rows.findIndex(r => r.key === key); return i < 0 ? null : rowTop(i) - secTop(); };
  page.at = key => page.rows.findIndex(r => r.key === key);
  page.secTop = secTop;
  page.sec = sec;
  page.api.hamViewPinCapture();
  return page;
}

test('one click in the left menu shows the monitor from its top, and it stays there', () => {
  const p = monitor({ scroll: 1000 });
  p.hover = 'o/r/issue#15'; // a row was pinned
  p.api.hamViewPinCapture();
  p.hover = '';
  p.api.sectionInputNote({ type: 'pointerdown' }); p.api.sectionInputNote({ type: 'pointerup' }); p.api.sectionInputNote({ type: 'click' });
  p.api.ocNavigate('activity-monitor-section');
  p.boxScrolled();
  p.frames(3);
  const top = why => { assert.strictEqual(p.box, 0, 'the list is not at its top ' + why); assert.strictEqual(p.secTop(), NAV_H, 'the section is not at the top of the page ' + why); };
  top('after the click');
  assert.ok(p.saved > 0, 'the new place is stored');
  p.update(() => { p.rows.unshift({ key: 'o/r/pr#900', h: 80 }); });
  top('after the next re-render');
  p.now += 60000; p.frames(3); // long after the navigation settled
  p.update(() => { p.rows.unshift({ key: 'o/r/pr#901', h: 80 }); p.rows[5].h = 120; });
  top('after the next poll');
  // the reader scrolls: their rows are held again
  p.api.sectionInputNote({ type: 'wheel' });
  p.box = 500; p.boxScrolled();
  p.now += 60000;
  const lead = p.api.hamViewPinCurrent().cands[0];
  p.update(() => { p.rows.unshift({ key: 'o/r/pr#902', h: 80 }); });
  assert.strictEqual(p.off(lead.key), lead.top);
});

test('every entry of the left menu uses the one navigation', () => {
  const items = html.match(/<a class="oc-nav-item[^>]*data-section="[^>]*>/g) || [];
  assert.ok(items.length > 20, items.length + ' entries found');
  for (const a of items) assert.match(a, /data-action="ocNavigate" data-arg0="/, a);
  assert.match(fnSrc('ocNavigate'), /sectionToTop\(document\.getElementById\(section\)\)/);
  assert.match(fnSrc('openAgentsUpNextPanel'), /sectionToTop\(/);
});

// Scrolled to 1000 the rows at 1000-150=850px into the list are cut; #12 (880) is the first shown whole.
const LEAD = 'o/r/issue#12';
for (const [what, change, held] of [
  ['a row is inserted above', p => { p.rows.splice(2, 0, { key: 'o/r/pr#900', h: 95 }); }],
  ['a row above is removed', p => { p.rows.splice(2, 1); }],
  ['a row above grows', p => { p.rows[4].h = 132; }],
  ['a row above shrinks', p => { p.rows[4].h = 48; }],
  ['a row on screen below it shrinks', p => { p.rows[13].h = 48; }],
  ['rows above are re-sorted', p => { p.rows[1].h = 200; p.rows.splice(6, 0, p.rows.splice(1, 1)[0]); }],
  ['rows below are re-sorted', p => { p.rows.splice(13, 0, p.rows.splice(30, 1)[0]); }],
  ['it leaves the list: the row under it is held', p => { p.rows.splice(p.at(LEAD), 1); }, 'o/r/issue#13'],
  ['it is sorted far down: the row under it is held', p => { p.rows.push(p.rows.splice(p.at(LEAD), 1)[0]); }, 'o/r/issue#13'],
]) {
  test('a data update does not move the row under the reader\'s eye: ' + what, () => {
    const p = monitor();
    assert.strictEqual(p.api.hamViewPinCurrent().cands[0].key, LEAD);
    const key = held || LEAD, before = p.off(key);
    p.update(() => change(p));
    assert.strictEqual(p.off(key), before);
    p.now += 60000;
    p.update(() => {});
    assert.strictEqual(p.off(key), before, 'and it stays there');
    assert.strictEqual(p.winMoves, 0, 'the page is never scrolled for it');
  });
}

test('the pointer resting on a row does not make a change above it move the rows at the head of the list', () => {
  // After a wheel turn the pointer is always on some row (hivecommons/hive#28759).
  const p = monitor();
  const lead = p.api.hamViewPinCapture().cands[0].key, before = p.off(lead);
  p.hover = 'o/r/issue#16';
  p.api.hamViewPinTurn(true);
  p.update(() => { p.rows[12].h = 140; });
  assert.strictEqual(p.off(lead), before);
});

test('a reader scrolling right after a correction is not scrolled back by the next update', () => {
  const p = monitor();
  p.update(() => { p.rows.unshift({ key: 'o/r/pr#900', h: 80 }); });
  p.api.sectionInputNote({ type: 'wheel' });
  p.box += 400; p.boxScrolled(); // within the time the pin takes a scroll for its own
  const at = p.box;
  p.now += 60000;
  p.update(() => {});
  assert.strictEqual(p.box, at);
});

for (const [route, tell] of [
  ['a render or a patched row (nodes)', p => p.api.hamViewPinMutated([{ type: 'childList', target: { nodeType: 1, closest: () => null } }])],
  ['a class or style change', p => p.api.hamViewPinMutated([{ type: 'attributes', target: { nodeType: 1, closest: () => null } }])],
  ['a label rewritten in place', p => p.api.hamViewPinMutated([{ type: 'characterData', target: { nodeType: 3, parentElement: { closest: () => null } } }])],
  ['a run timer tick', p => p.api.hamViewPinMutated([{ type: 'characterData', target: { nodeType: 3, parentElement: { closest: () => ({}) } } }])],
  ['a late image, a font, an animation, a window resize', p => p.api.hamViewPinKick()],
  ['a size change with no DOM write (the section\'s ResizeObserver)', p => p.api.sectionAnchorApply(p.sec)],
  ['a render that moves the focus before any observer runs', p => p.api.hamViewPinTurn(false)],
]) {
  test('update path: ' + route, () => {
    const p = monitor(), before = p.off(LEAD);
    p.rows[4].h = 132;
    tell(p);
    assert.strictEqual(p.off(LEAD), before);
  });
}

test('the observers that lead to the one correction are in place', () => {
  const init = fnSrc('initHamViewPin');
  assert.match(init, /new MutationObserver\(hamViewPinMutated\)/);
  assert.match(init, /childList: true, subtree: true, characterData: true, attributes: true/);
  for (const ev of ['animationstart', 'transitionrun', 'load', 'resize']) assert.match(init, new RegExp("addEventListener\\('" + ev + "', hamViewPinKick"), ev);
  assert.match(fnSrc('initSectionSize'), /new ResizeObserver\([\s\S]*?seen\.forEach\(sectionAnchorApply\)/);
  assert.match(fnSrc('restoreScrollAnchor'), /hamViewPinApply\(\)/);
});

// ---- toasts, and everything else the page does by itself -------------------
// The window as the reader left it, 3,000px down, with the scroll stabilizer
// as shipped. `redraw` is a part of the page being drawn again; the browser
// may drop the window to 0 for it (WebKit) or pull it to the end of a page
// that is short for a moment.
const STAB_SRC = between('const SCROLL_STABILIZER_MIN_DELTA_PX', 'function initScrollStabilizer()');
function windowPage() {
  const p = { y: 3000, h: 9000, view: 900, now: 100000, rafs: [], docTop: 2900, reader: false, far: false };
  const clamp = v => Math.max(0, Math.min(p.h - p.view, v));
  const sec = { isConnected: true, getClientRects: () => [1], getBoundingClientRect: () => ({ top: p.docTop - p.y }) };
  const env = {
    window: { get scrollY() { return p.y; }, scrollX: 0, innerHeight: p.view, scrollBy: (x, d) => { p.y = clamp(p.y + d); }, scrollTo: o => { p.y = clamp(o.top); } },
    document: { documentElement: { get scrollHeight() { return p.h; } }, querySelectorAll: () => [] },
    performance: { now: () => p.now }, requestAnimationFrame: fn => { p.rafs.push(fn); }, sectionSizeOn: () => true,
    captureScrollAnchor: () => ({ el: sec, top: p.docTop - p.y }),
    sectionReaderReached: px => p.reader && (p.far || px <= p.view),
  };
  const names = Object.keys(env);
  const listener = /window\.addEventListener\('scroll', function\(\) \{([\s\S]*?)\n      \}, \{ passive: true \}\);/.exec(fnSrc('initScrollStabilizer'));
  const api = new Function(...names, `var _hashScrollPending = false;\n${STAB_SRC}\nreturn { capture: _ssCapture, correct: _ssCorrect, scrolled: () => {${listener[1]}}, redrawn: () => { _ssRedrawnAt = performance.now(); } };`)(...names.map(n => env[n]));
  p.frame = () => { p.now += 16; const q = p.rafs; p.rafs = []; q.forEach(f => f()); };
  p.scrolled = () => { api.scrolled(); p.frame(); };
  p.redraw = change => { api.redrawn(); change(); api.correct(); };
  p.clamp = () => { p.y = clamp(p.y); };
  p.api = api;
  api.capture();
  p.now += 60000;
  return p;
}
// The toast functions as shipped, on the small DOM.
function toasts(onFocus) {
  const make = tag => {
    const el = new Node(1, tag.toUpperCase());
    el.style = { setProperty() {} };
    Object.defineProperties(el, {
      className: { get() { return this.attrs.class || ''; }, set(v) { this.attrs.class = v; } },
      textContent: { get() { return this.childNodes.map(n => n.textContent).join(''); }, set(v) { this.childNodes = []; if (v) this.appendChild(new Node(3, undefined, v)); } },
      classList: { get() { return { add: c => { this.className += ' ' + c; }, contains: c => this.className.split(' ').includes(c) }; } },
      parentNode: { get() { return this.parentElement; } },
      matches: { value: () => false }, addEventListener: { value() {} }, focus: { value(o) { onFocus(o); } },
      prepend: { value(n) { this.insertBefore(n, this.childNodes[0]); } }, scrollIntoView: { value() { onFocus('scrollIntoView'); } },
    });
    return el;
  };
  const container = make('div');
  const document = { createElement: make, getElementById: id => (id === 'toast-container' ? container : null), activeElement: null };
  const FNS = ['showToast', 'dismissToast', 'makeToastSticky', 'toastCountdownBar', 'toastCountdownCancel', 'stageTrackerResultToast', 'stageTrackerResultToastTimed'];
  const env = { document, window: {}, setTimeout: () => 1, clearTimeout() {}, _stageTracker: { items: [] }, _stageTrackerResultToasts: [],
    stageTrackerResultText: r => ({ type: r.type, head: r.head, outcome: r.outcome, options: r.options || [], url: 'https://example.com/pr/1', linkText: 'PR #1' }),
    stageTrackerToastMs: () => 1000, stageTrackerTargetKey: () => 'o/r/pr#1', stageTrackerItemKey: () => 'o/r/pr#1', stageTrackerItemByKey: () => null, stageTrackerItemState: () => '' };
  const names = Object.keys(env);
  const api = new Function(...names, `const TOAST_DURATION_MS = 3000, TOAST_PROGRESS_MAX_MS = 60000;\n${FNS.map(fnSrc).join('\n')}\nreturn { ${FNS.join(', ')} };`)(...names.map(n => env[n]));
  return { api, container, document };
}

for (const [kind, fire] of [
  ['info', t => t.showToast('Saved', 'info')],
  ['success with an action', t => t.showToast('Done', 'success', { actionLabel: 'Undo', onAction() {}, dismissible: true })],
  ['error', t => t.showToast('Failed', 'error')],
  ['in progress, then its result', t => t.dismissToast(t.showToast('Working', 'info', true), 'Done', 'success')],
  ['a row action\'s result: the review swarm', t => t.stageTrackerResultToast({ type: 'info', head: 'PR #1', outcome: 'Review swarm requested; waiting for a verdict on the current head' }, {}, {})],
  ['a row action\'s result with next steps', t => t.stageTrackerResultToast({ type: 'info', head: 'PR #1', options: [{ action: 'decide:merge' }] }, {}, {})],
]) {
  test('a toast and the update that comes with it leave the page where it is: ' + kind, () => {
    const moved = [], t = toasts(o => moved.push(o)), p = windowPage(), m = monitor();
    fire(t.api);
    assert.strictEqual(t.container.children.length, 1, 'the toast is shown');
    assert.deepStrictEqual(moved, [], 'it neither takes the focus nor scrolls');
    assert.strictEqual(t.document.activeElement, null);
    // the tracker update behind it: rows change, and the browser drops the window to its top
    const row = m.off(LEAD);
    m.update(() => { m.rows.splice(3, 1); m.rows.unshift({ key: 'o/r/pr#950', h: 80 }, { key: 'o/r/pr#951', h: 96 }); });
    p.redraw(() => { p.y = 0; });
    assert.strictEqual(p.y, 3000, 'put back before the frame is painted');
    p.scrolled();
    assert.strictEqual(p.y, 3000);
    assert.strictEqual(m.off(LEAD), row);
    assert.strictEqual(m.winMoves, 0);
  });
}

test('the toast stack is out of the flow of the page', () => {
  assert.match(html, /#toast-container \{ position: fixed;/);
});

test('a page that is short for a moment gives the reader their place back when it has its height again', () => {
  const p = windowPage();
  p.redraw(() => { p.h = 1500; p.clamp(); });
  assert.strictEqual(p.y, 600, 'as far as the short page goes');
  p.scrolled(); p.frame();
  p.now += 5000;
  p.redraw(() => { p.h = 9000; });
  assert.strictEqual(p.y, 3000);
});

test('the reset is undone while the reader is scrolling too, and right after', () => {
  const p = windowPage();
  p.reader = true;
  p.y = 3080; p.scrolled();
  p.now += 30;
  p.redraw(() => { p.y = 0; });
  assert.strictEqual(p.y, 3080, 'a wheel does not move 3,000px in one step');
});

test('the reader is never fought: their own way to the top stays', () => {
  let p = windowPage();
  p.reader = true; p.far = true; // the Home key, a scrollbar
  p.redraw(() => {}); p.y = 0; p.scrolled();
  assert.strictEqual(p.y, 0);
  p = windowPage();
  p.y = 1200; p.scrolled(); // the browser's find in page: no input reaches the page
  assert.strictEqual(p.y, 1200);
  p.now += 60000;
  p.y = 0; p.scrolled(); // and nothing was being redrawn
  assert.strictEqual(p.y, 0);
  p = windowPage();
  for (const y of [2400, 1500, 700, 0]) { p.now += 16; p.redraw(() => {}); p.y = y; p.scrolled(); } // a scrollbar dragged up while the page updates
  assert.strictEqual(p.y, 0);
});

test('a section that loses its position in the middle of the reader\'s scrolling gets it back', () => {
  const p = monitor({ scroll: 0 });
  p.sec.id = 'repos-section';
  p.api.sectionInputNote({ type: 'wheel' });
  p.box = 1500; p.api.sectionScrolled(p.sec);
  p.api.sectionInputNote({ type: 'wheel' });
  p.box = 0; p.api.sectionScrolled(p.sec);
  assert.strictEqual(p.box, 1500);
});

// ---- guards on the source --------------------------------------------------
test('no script moves the focus or the scroll in a way that can carry the reader off', () => {
  const dir = path.join(__dirname, 'static-src/js');
  const bad = [];
  // Where scrolling to the top is the point: the left menu, and the pin that keeps the list there.
  // One section at a time: an agent the reader opened, and a section they have not scrolled yet.
  const TOP_OK = { 'one-section.js': ['oneSectionShow', 'oneSectionPlaceRestore'], 'section-size.js': ['sectionToTop'], 'tracker-view-pin.js': ['hamViewPinToTop', 'hamViewPinHoldTop', 'hamViewPinApply'] };
  const strip = s => s.replace(/^\s*\/\/.*$/gm, '');
  const markup = fs.readdirSync(path.join(__dirname, 'static-src/html')).map(f => ['html/' + f, fs.readFileSync(path.join(__dirname, 'static-src/html', f), 'utf8')]);
  for (const f of fs.readdirSync(dir).filter(x => x.endsWith('.js'))) {
    let src = strip(fs.readFileSync(path.join(dir, f), 'utf8'));
    markup.push([f, src]);
    for (const name of TOP_OK[f] || []) src = src.replace(strip(fnSrc(name)), '');
    // another window's focus() scrolls nothing
    const focus = src.replace(/\b(win|window\.opener)\.focus\(\)/g, '');
    for (const m of focus.matchAll(/\.focus\(([^)]*)\)/g)) if (!m[1].includes('preventScroll: true')) bad.push(f + ': ' + m[0]);
    for (const m of src.matchAll(/scrollTo\(\s*0\s*,\s*0|scrollTo\(\{[^}]*top:\s*0\b|\.scrollTop\s*=\s*0\s*[;,)}]/g)) bad.push(f + ': ' + m[0]);
    if (/\bautofocus\b/.test(src)) bad.push(f + ': autofocus');
  }
  for (const [f, src] of markup) {
    // data-prevent makes the click handler call preventDefault; a link that opens another tab has its address set before it is shown
    for (const m of src.matchAll(/<a\b[^<]*?href="#"[^<]*?>/g)) if (!/data-prevent="1"|target="_blank"|\+ attrs|' \+/.test(m[0])) bad.push(f + ': ' + m[0].slice(0, 120));
  }
  assert.deepStrictEqual(bad, []);
});

test('the focus is brought into view only for what the reader just did, and only when it is hidden', () => {
  const src = fnSrc('focusReveal');
  const run = (since, hidden, keep, scrolled = 60000) => {
    let n = 0;
    new Function('performance', '_focusActedAt', 'FOCUS_REVEAL_ACTED_MS', 'focusHidden', '_focusScrolledAt', 'SECTION_INPUT_SCROLL_MS', src + '\nreturn focusReveal;')({ now: () => 5000 }, 5000 - since, 1000, () => hidden, 5000 - scrolled, 1500)({ target: { _focusKeep: keep, scrollIntoView() { n++; } } });
    return n;
  };
  assert.strictEqual(run(100, true, false), 1);
  assert.strictEqual(run(100, false, false), 0);
  assert.strictEqual(run(5000, true, false), 0, 'a poll or a toast');
  assert.strictEqual(run(100, true, true), 0, 'a dialog that closes');
  assert.strictEqual(run(100, true, false, 0), 0, 'a script that has just scrolled to a row');
});
