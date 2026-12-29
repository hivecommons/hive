// A small DOM for node tests: it parses the generated page's own markup, so a
// test works on the sections and the left menu the page really has. It knows
// the part of the DOM the dashboard's layout code uses: attributes, classes,
// `hidden`, inline display, a selector engine for the selectors that code
// writes, attribute and child mutation records, events and a history. There
// is no layout: an element has a box when it and its parents are shown.
'use strict';
const VOID = new Set(['area', 'base', 'br', 'col', 'embed', 'hr', 'img', 'input', 'link', 'meta', 'source', 'track', 'wbr']);

function splitTop(text, sep) {
  const out = []; let depth = 0, cur = '';
  for (const c of text) {
    if (c === '(' || c === '[') depth++;
    if (c === ')' || c === ']') depth--;
    if (c === sep && !depth) { out.push(cur); cur = ''; } else cur += c;
  }
  return out.concat(cur).map(s => s.trim()).filter(Boolean);
}
function compound(text) {
  const tests = []; let rest = text;
  while (rest) {
    let m;
    if ((m = /^\*/.exec(rest))) { /* anything */ }
    else if ((m = /^#([\w-]+)/.exec(rest))) { const v = m[1]; tests.push(el => el.id === v); }
    else if ((m = /^\.([\w-]+)/.exec(rest))) { const v = m[1]; tests.push(el => el.classList.contains(v)); }
    else if ((m = /^\[([\w-]+)(?:=["']?([^"'\]]*)["']?)?\]/.exec(rest))) { const [, a, v] = m; tests.push(el => el.hasAttribute(a) && (v === undefined || el.getAttribute(a) === v)); }
    else if ((m = /^:scope/.exec(rest))) tests.push((el, scope) => el === scope);
    else if ((m = /^:(not|is)\(/.exec(rest))) {
      let depth = 1, i = m[0].length;
      for (; depth; i++) { if (rest[i] === '(') depth++; if (rest[i] === ')') depth--; }
      const inner = parse(rest.slice(m[0].length, i - 1)), not = m[1] === 'not';
      tests.push((el, scope) => inner.some(s => match(el, s, scope)) !== not);
      rest = rest.slice(i);
      continue;
    } else if ((m = /^[a-zA-Z][\w-]*/.exec(rest))) { const v = m[0].toUpperCase(); tests.push(el => el.tagName === v); }
    else throw new Error('mini DOM: selector ' + text);
    rest = rest.slice(m[0].length);
  }
  return (el, scope) => tests.every(t => t(el, scope));
}
const parsed = new Map();
function parse(selector) {
  if (!parsed.has(selector)) parsed.set(selector, splitTop(selector, ',').map(s => {
    const parts = [];
    splitTop(s.replace(/\s*>\s*/g, ' > ').trim(), ' ').forEach(p => { if (p === '>') parts.push('>'); else parts.push(compound(p)); });
    return parts;
  }));
  return parsed.get(selector);
}
function match(el, parts, scope, i = parts.length - 1) {
  if (!parts[i](el, scope)) return false;
  if (i === 0) return true;
  if (parts[i - 1] === '>') return !!el.parentElement && match(el.parentElement, parts, scope, i - 2);
  for (let p = el.parentElement; p; p = p.parentElement) if (match(p, parts, scope, i - 1)) return true;
  return false;
}

function createDocument(html, url) {
  const observers = [];
  const record = (target, r) => observers.forEach(o => o.see(target, r));
  class Node { constructor() { this.parentNode = null; this.childNodes = []; } }
  class Text extends Node { constructor(t) { super(); this.nodeType = 3; this.textContent = t; } }
  class Element extends Node {
    constructor(tag) {
      super();
      this.nodeType = 1; this.tagName = tag.toUpperCase(); this.attrs = {}; this.listeners = {}; this.scrollTop = 0; this.scrollLeft = 0; this.scrollHeight = 1e6; this.clientHeight = 500; this.offsetWidth = 100; this.offsetHeight = 40;
      const el = this, list = () => (el.attrs.class || '').split(/\s+/).filter(Boolean);
      const put = l => el.setAttribute('class', l.join(' '));
      this.classList = {
        contains: c => list().includes(c), add: (...c) => { const l = list(), n = c.filter(x => !l.includes(x)); if (n.length) put(l.concat(n)); },
        remove: (...c) => { const l = list(), n = l.filter(x => !c.includes(x)); if (n.length !== l.length) put(n); },
        toggle(c, on) { const has = this.contains(c), want = on === undefined ? !has : !!on; if (want && !has) this.add(c); if (!want && has) this.remove(c); return want; },
        [Symbol.iterator]: () => list()[Symbol.iterator](),
      };
      this.style = new Proxy({ setProperty(k, v) { this[k] = v; }, removeProperty(k) { delete this[k]; } }, { set(t, k, v) { t[k] = v; record(el, { type: 'attributes', attributeName: 'style', target: el }); return true; }, get: (t, k) => (k in t ? t[k] : '') });
      this.dataset = new Proxy({}, { get: (_, k) => (typeof k === 'string' ? el.attrs['data-' + k.replace(/[A-Z]/g, c => '-' + c.toLowerCase())] : undefined), set(_, k, v) { el.setAttribute('data-' + k.replace(/[A-Z]/g, c => '-' + c.toLowerCase()), v); return true; } });
    }
    get id() { return this.attrs.id || ''; } set id(v) { this.setAttribute('id', v); }
    get className() { return this.attrs.class || ''; } set className(v) { this.setAttribute('class', v); }
    get hidden() { return 'hidden' in this.attrs; } set hidden(v) { if (v) this.setAttribute('hidden', ''); else this.removeAttribute('hidden'); }
    get title() { return this.attrs.title || ''; } set title(v) { this.setAttribute('title', v); }
    getAttribute(n) { return n in this.attrs ? this.attrs[n] : null; }
    hasAttribute(n) { return n in this.attrs; }
    setAttribute(n, v) { this.attrs[n] = String(v); record(this, { type: 'attributes', attributeName: n, target: this }); }
    removeAttribute(n) { if (n in this.attrs) { delete this.attrs[n]; record(this, { type: 'attributes', attributeName: n, target: this }); } }
    get children() { return this.childNodes.filter(c => c.nodeType === 1); }
    get firstElementChild() { return this.children[0] || null; }
    get lastElementChild() { return this.children[this.children.length - 1] || null; }
    get parentElement() { return this.parentNode && this.parentNode.nodeType === 1 ? this.parentNode : null; }
    get isConnected() { let p = this; while (p.parentNode) p = p.parentNode; return p === document.documentElement; }
    get textContent() { return this.childNodes.map(c => c.textContent).join(''); }
    set textContent(v) { this.childNodes = []; if (String(v)) { const t = new Text(String(v)); t.parentNode = this; this.childNodes.push(t); } }
    get innerHTML() { return this._html || ''; }
    set innerHTML(v) { this._html = String(v); this.childNodes = []; fill(this, this._html); }
    appendChild(c) { return this.insertBefore(c, null); }
    insertBefore(c, ref) {
      if (c.parentNode) c.parentNode.removeChild(c);
      const at = ref ? this.childNodes.indexOf(ref) : this.childNodes.length;
      this.childNodes.splice(at, 0, c); c.parentNode = this;
      record(this, { type: 'childList', target: this });
      return c;
    }
    removeChild(c) { this.childNodes = this.childNodes.filter(x => x !== c); c.parentNode = null; record(this, { type: 'childList', target: this }); return c; }
    cloneNode() { const c = new Element(this.tagName); Object.assign(c.attrs, this.attrs); this.childNodes.forEach(n => { const k = n.nodeType === 3 ? new Text(n.textContent) : n.cloneNode(true); k.parentNode = c; c.childNodes.push(k); }); return c; }
    remove() { if (this.parentNode) this.parentNode.removeChild(this); }
    contains(o) { for (let p = o; p; p = p.parentNode) if (p === this) return true; return false; }
    matches(s) { return parse(s).some(p => match(this, p, this)); }
    closest(s) { for (let p = this; p; p = p.parentElement) if (p.matches(s)) return p; return null; }
    querySelectorAll(s) { const out = [], ps = parse(s), walk = el => el.children.forEach(c => { if (ps.some(p => match(c, p, this))) out.push(c); walk(c); }); walk(this); return out; }
    querySelector(s) { return this.querySelectorAll(s)[0] || null; }
    shown() { for (let p = this; p; p = p.parentElement) if (p.hidden || p.style.display === 'none') return false; return this.isConnected; }
    getClientRects() { return this.shown() ? [this.getBoundingClientRect()] : []; }
    getBoundingClientRect() { return this.rect && this.shown() ? this.rect : { top: 0, left: 0, right: this.shown() ? 100 : 0, bottom: this.shown() ? 100 : 0, width: this.shown() ? 100 : 0, height: this.shown() ? 100 : 0 }; }
    addEventListener(t, f) { (this.listeners[t] = this.listeners[t] || []).push(f); }
    removeEventListener(t, f) { this.listeners[t] = (this.listeners[t] || []).filter(x => x !== f); }
    dispatchEvent(ev) { if (!ev.target) ev.target = this; for (let p = this; p; p = p.parentNode) (p.listeners && p.listeners[ev.type] || []).slice().forEach(f => f(ev)); (document.listeners[ev.type] || []).slice().forEach(f => f(ev)); return true; }
    focus(opts) { document.activeElement = this; this.focusedWith = opts; }
    click() { this.dispatchEvent({ type: 'click', preventDefault() {}, stopPropagation() {} }); }
    scrollIntoView() {}
  }
  function fill(parent, text) {
    const stack = [parent];
    const re = /<!--[\s\S]*?-->|<(\/?)([a-zA-Z][\w-]*)((?:\s+[^\s=>/]+(?:\s*=\s*(?:"[^"]*"|'[^']*'|[^\s>]+))?)*)\s*(\/?)>|[^<]+|</g;
    let m;
    while ((m = re.exec(text))) {
      const top = stack[stack.length - 1];
      if (!m[2]) { if (!m[0].startsWith('<!--')) { const t = new Text(m[0].replace(/&amp;/g, '&').replace(/&lt;/g, '<').replace(/&gt;/g, '>').replace(/&quot;/g, '"')); t.parentNode = top; top.childNodes.push(t); } continue; }
      const tag = m[2].toLowerCase();
      if (m[1]) { for (let i = stack.length - 1; i > 0; i--) if (stack[i].tagName === tag.toUpperCase()) { stack.length = i; break; } continue; }
      const el = new Element(tag);
      for (const a of m[3].matchAll(/([^\s=>/]+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s>]+)))?/g)) el.attrs[a[1]] = a[2] ?? a[3] ?? a[4] ?? '';
      const display = /display:\s*([\w-]+)/.exec(el.attrs.style || '');
      if (display) el.style.display = display[1];
      el.parentNode = top; top.childNodes.push(el);
      if (tag === 'script' || tag === 'style') { const end = text.indexOf('</' + tag, re.lastIndex); re.lastIndex = text.indexOf('>', end) + 1; continue; }
      if (!VOID.has(tag) && !m[4]) stack.push(el);
    }
  }
  const byId = new Map();
  const document = {
    listeners: {}, hidden: false, visibilityState: 'visible', readyState: 'complete', activeElement: null,
    addEventListener(t, f) { (this.listeners[t] = this.listeners[t] || []).push(f); },
    removeEventListener(t, f) { this.listeners[t] = (this.listeners[t] || []).filter(x => x !== f); },
    dispatchEvent(ev) { (this.listeners[ev.type] || []).slice().forEach(f => f(ev)); return true; },
    createElement: t => new Element(t),
    getElementById(id) {
      const known = byId.get(id);
      if (known && known.attrs.id === id && known.isConnected) return known;
      let hit = null;
      const walk = el => { for (const c of el.childNodes) { if (hit) return; if (c.nodeType !== 1) continue; if (c.attrs.id === id) hit = c; else walk(c); } };
      walk(document.documentElement);
      if (hit) byId.set(id, hit);
      return hit;
    },
    querySelectorAll: s => document.documentElement.querySelectorAll(s),
    querySelector: s => document.documentElement.querySelectorAll(s)[0] || null,
  };
  document.documentElement = new Element('html');
  document.head = document.documentElement.appendChild(new Element('head'));
  document.body = document.documentElement.appendChild(new Element('body'));
  document.contains = el => document.documentElement.contains(el);
  fill(document.body, html);

  class MutationObserver {
    constructor(fn) { this.fn = fn; this.on = []; this.queue = []; observers.push(this); }
    observe(target, opts) { this.on.push({ target, opts }); }
    disconnect() { this.on = []; }
    takeRecords() { return this.queue.splice(0); }
    see(target, r) {
      const wants = this.on.some(o => o.target === target && (r.type === 'childList' ? o.opts.childList : (o.opts.attributes && (!o.opts.attributeFilter || o.opts.attributeFilter.includes(r.attributeName)))));
      if (!wants) return;
      this.queue.push(r);
      if (this.queue.length === 1) queueMicrotask(() => { const q = this.takeRecords(); if (q.length) this.fn(q, this); });
    }
  }
  // One tab's history: entries with a state and an address.
  const location = new URL(url);
  const where = { get href() { return location.href; }, get hash() { return location.hash; }, get search() { return location.search; }, get pathname() { return location.pathname; }, get origin() { return location.origin; }, reloads: 0, reload() { this.reloads++; } };
  const entries = [{ state: null, href: location.href }]; let at = 0;
  const windowListeners = {};
  // Moving to another entry: popstate, then hashchange when the hash differs.
  const go = i => {
    const from = location.hash;
    at = i; location.href = entries[at].href;
    (windowListeners.popstate || []).slice().forEach(f => f({ type: 'popstate', state: entries[at].state }));
    if (location.hash !== from) (windowListeners.hashchange || []).slice().forEach(f => f({ type: 'hashchange', newURL: location.href }));
  };
  const history = {
    get state() { return entries[at].state; }, get length() { return entries.length; },
    pushState(state, _, href) { entries.splice(at + 1); entries.push({ state, href: new URL(href, location.href).href }); at++; location.href = entries[at].href; },
    replaceState(state, _, href) { entries[at] = { state, href: new URL(href, location.href).href }; location.href = entries[at].href; },
    back() { if (at > 0) go(at - 1); }, forward() { if (at < entries.length - 1) go(at + 1); },
    // A link to an address on this page: a new entry with no state.
    follow(href) { entries.splice(at + 1); entries.push({ state: null, href: new URL(href, location.href).href }); go(at + 1); },
  };
  return { document, MutationObserver, location: where, history, windowListeners, Element };
}
module.exports = { createDocument };
