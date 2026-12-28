// A click inside a dashboard section never moves its scroll position
// (hivecommons/hive#27798).
//
// Selecting an item in a scrolled Inbox re-rendered the panel with innerHTML:
// the message list, a scroll box of its own, was replaced by a new one that
// starts at its top. The code is lifted out of the generated index.html and
// run against a small DOM with just enough layout: boxes that scroll and clamp,
// and rows of a known height.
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
const LIST_H = 500, ROW_H = 100, EXPANDED_H = 180, SECTION_H = 640, SECTION_TOP = 100, HEAD_H = 60;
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
  cloneNode() { const c = new Node(1, this.tagName); Object.assign(c.attrs, this.attrs); return c; }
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
  get clientHeight() { return this.classList.contains('kb-fact-list') ? LIST_H : this.id === 'inbox-section' ? SECTION_H : this.height; }
  get height() {
    if (!this.shown) return 0;
    if (this.classList.contains('kb-fact-item')) return this.hasAttribute('data-open') ? EXPANDED_H : ROW_H;
    if (this.id === 'inbox-reading') return 300;
    return this.children.reduce((n, c) => n + c.height, 0);
  }
  get scrollHeight() {
    if (this.id === 'inbox-section') return HEAD_H + (this.querySelectorAll('.inbox-list').some(l => l.shown) ? 1200 : SECTION_H);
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
    const h = this.classList.contains('kb-fact-list') || this.id === 'inbox-section' ? this.clientHeight : this.height;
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
  'inboxOpenReading', 'inboxCloseReading', 'inboxMailShellHtml', 'inboxApplyFocus', 'morphDomNode', 'morphDomAttributes', 'morphInnerHtml',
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
  const sec = root.querySelector('#inbox-section');
  return { api, cache, sec, now, list: () => root.querySelector('.inbox-list'),
    offset: key => root.querySelector('[data-inbox-key="' + key + '"]').getBoundingClientRect().top };
}

for (const [what, act] of [
  ['ticking', h => h.api.inboxToggleSelect('plaud', 'n14')],
  ['expanding', h => h.api.inboxToggleSummary('plaud', 'n14')],
  ['opening', h => h.api.inboxOpenReading('plaud', 'n14')],
]) {
  test(what + ' an item in a scrolled Inbox leaves the list and the item where they are', () => {
    const h = inbox();
    h.list().scrollTop = 1230;
    h.sec.scrollTop = 40;
    const before = h.offset('plaud/n14');
    act(h);
    assert.strictEqual(h.list().scrollTop, 1230, 'the list went elsewhere');
    assert.strictEqual(h.offset('plaud/n14'), before, 'the selected item moved on screen');
    assert.strictEqual(h.sec.scrollTop, 40, 'the section went elsewhere');
    // and once more: the second selection, and undoing the first
    act(h);
    assert.strictEqual(h.list().scrollTop, 1230);
    assert.strictEqual(h.offset('plaud/n14'), before);
  });
}

test('items that arrive above the reader do not move the item they are on; a list at its top shows them', () => {
  const h = inbox();
  h.list().scrollTop = 1230;
  const before = h.offset('plaud/n14');
  h.cache.items.unshift({ source: 'plaud', id: 'new', title: 'New' });
  h.api.renderInbox();
  assert.strictEqual(h.offset('plaud/n14'), before);
  assert.strictEqual(h.list().scrollTop, 1330);
  h.list().scrollTop = 0;
  h.cache.items.unshift({ source: 'plaud', id: 'newer', title: 'Newer' });
  h.api.renderInbox();
  assert.strictEqual(h.list().scrollTop, 0);
});

test('another folder is another list: it starts at its top', () => {
  const h = inbox();
  h.list().scrollTop = 1230;
  h.api.folder('specs');
  h.api.renderInbox();
  assert.strictEqual(h.list().scrollTop, 0);
});

test('on a phone the open item covers the list; closing it returns to the same place', () => {
  const h = inbox({ phone: true });
  h.list().scrollTop = 1230;
  h.sec.scrollTop = 200;
  const before = h.offset('plaud/n14');
  h.api.inboxOpenReading('plaud', 'n14');
  assert.deepStrictEqual(h.list().getClientRects(), [], 'the list is covered');
  h.list()._top = 0; // a box that is not drawn may lose its position
  h.api.renderInbox(); // the item's text arrived
  h.api.inboxCloseReading();
  assert.strictEqual(h.list().scrollTop, 1230);
  assert.strictEqual(h.offset('plaud/n14'), before);
});

test('a click is not scrolling: a position the browser resets for the click\'s own redraw is undone', () => {
  const h = inbox(), { api, sec, now } = h;
  const click = (touch) => {
    if (touch) { api.sectionInputNote({ type: 'touchstart' }); api.sectionInputNote({ type: 'touchend' }); } else { api.sectionInputNote({ type: 'pointerdown' }); api.sectionInputNote({ type: 'pointerup' }); }
    if (touch) api.sectionInputNote({ type: 'focusin' }); // the tap's own focus change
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
