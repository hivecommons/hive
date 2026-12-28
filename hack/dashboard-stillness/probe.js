// Installed before the page's own scripts. Records, without changing anything:
//  - every programmatic scroll / focus call that moved the window, with its stack
//  - per animation frame: window.scrollY and the viewport top of what is under the
//    centre of the viewport (the deepest element, and its dashboard section)
//  - every change of a dashboard section's height or visibility
(() => {
  if (window.__st) return;
  const T = window.__st = { rec: false, calls: [], moves: [], heights: [], lost: 0, frames: 0, inputAt: -1e9, maxScroll: 0, maxEl: 0, maxSec: 0, sumScroll: 0, y0: 0, cls: 0, clsEntries: [] };
  const INPUT_GRACE_MS = 400;
  // Simulated time: long timers run SPEED times faster (polls, version checks, watchdogs).
  const SPEED = Number(window.__ST_SPEED || 1), SLOW_MS = 2000;
  if (SPEED > 1) { for (const n of ['setInterval', 'setTimeout']) { const o = window[n]; window[n] = function (fn, ms, ...rest) { return o.call(window, fn, ms >= SLOW_MS ? ms / SPEED : ms, ...rest); }; } }
  // every painted frame since load: [t, scrollY, docHeight, sections drawn], on change
  T.load = []; let ly = -1, lh = -1, lv = -1;
  const loadFrame = () => { const y = Math.round(scrollY), h = document.documentElement ? document.documentElement.scrollHeight : 0; const c = document.documentElement.classList, vis = !c.contains('hive-sec-sized') || c.contains('hive-sec-ready') ? 1 : 0; if ((y !== ly || h !== lh || vis !== lv) && T.load.length < 3000) { T.load.push([Math.round(performance.now()), y, h, vis]); ly = y; lh = h; lv = vis; } };
  const stack = () => (new Error().stack || '').split('\n').filter(s => !/__stnote|^Error/.test(s)).slice(1, 7).map(s => s.trim().replace(/https?:\/\/[^/]+/, '').slice(0, 80)).join(' < ');
  function __stnote(what, extra) { const e = { t: Math.round(performance.now()), what, y0: scrollY, extra: extra || '', stack: stack(), rec: T.rec }; if (T.calls.length < 5000) T.calls.push(e); return e; }
  const desc = el => el && el.tagName ? el.tagName.toLowerCase() + (el.id ? '#' + el.id : '') + '.' + String(el.className && el.className.baseVal !== undefined ? el.className.baseVal : el.className || '').split(/\s+/).slice(0, 2).join('.') : String(el);
  for (const n of ['scrollTo', 'scrollBy', 'scroll']) { const o = window[n]; window[n] = function () { const e = __stnote('window.' + n, JSON.stringify([...arguments])); const r = o.apply(this, arguments); e.y1 = scrollY; return r; }; }
  for (const n of ['scrollIntoView', 'scrollIntoViewIfNeeded']) { const o = Element.prototype[n]; if (!o) continue; Element.prototype[n] = function () { const e = __stnote('el.' + n, desc(this)); const r = o.apply(this, arguments); e.y1 = scrollY; return r; }; }
  const of = HTMLElement.prototype.focus; HTMLElement.prototype.focus = function (o) { const e = __stnote('focus', desc(this) + (o && o.preventScroll ? ' preventScroll' : ' SCROLLS')); const r = of.apply(this, arguments); e.y1 = scrollY; return r; };
  const d = Object.getOwnPropertyDescriptor(Element.prototype, 'scrollTop'); Object.defineProperty(Element.prototype, 'scrollTop', { get() { return d.get.call(this); }, set(v) { let e = null; if (this === document.documentElement || this === document.body) e = __stnote('scrollTop=', desc(this) + ' ' + v); d.set.call(this, v); if (e) e.y1 = scrollY; }, configurable: true });
  const or = Location.prototype.reload; try { Location.prototype.reload = function () { try { sessionStorage.setItem('__st_reload', stack()); } catch (e) {} return or.apply(this, arguments); }; } catch (e) {}

  try { new PerformanceObserver(list => { for (const e of list.getEntries()) { if (e.hadRecentInput) continue; T.cls += e.value; if (T.clsEntries.length < 40) T.clsEntries.push([Math.round(e.startTime), Math.round(e.value * 10000) / 10000, (e.sources || []).slice(0, 2).map(s => desc(s.node)).join('|')]); } }).observe({ type: 'layout-shift', buffered: true }); } catch (e) { T.cls = null; }

  let el = null, elTop = 0, sec = null, secTop = 0, lastY = 0, inner = null, innerTop = 0;
  const pick = () => {
    const main = document.getElementById('hive-dashboard-root');
    const r = main ? main.getBoundingClientRect() : { left: 0, width: innerWidth };
    const x = Math.min(innerWidth - 2, Math.max(1, r.left + r.width / 2)), y = innerHeight / 2;
    el = document.elementFromPoint(x, y);
    sec = el && el.closest ? el.closest('[data-dashboard-section]') : null;
    elTop = el ? el.getBoundingClientRect().top : 0;
    secTop = sec ? sec.getBoundingClientRect().top : 0;
    // nearest scrollable ancestor inside the section (an inner scroller)
    inner = null;
    for (let n = el; n && n !== document.body; n = n.parentElement) { if (n.scrollHeight > n.clientHeight + 1 && /auto|scroll/.test(getComputedStyle(n).overflowY)) { inner = n; break; } }
    innerTop = inner ? d.get.call(inner) : 0;
  };
  T.pick = pick;
  T.snap = () => { pick(); const row = el && el.closest ? el.closest('.ham-row[data-ham-key]') : null; const blank = t => String(t || '').replace(/\s+/g, ' ').trim().replace(/\d+/g, '#').slice(0, 40);
    return { y: Math.round(scrollY), sec: sec ? sec.id : null, secTop: sec ? Math.round(secTop) : null, secScroll: sec ? Math.round(d.get.call(sec)) : 0, inner: inner ? desc(inner) : null, innerTop: Math.round(innerTop), rowKey: row ? row.getAttribute('data-ham-key') : null, rowTop: row ? Math.round(row.getBoundingClientRect().top) : null, el: desc(el), elTop: el ? Math.round(el.getBoundingClientRect().top) : null, text: blank(el && el.textContent), docH: document.documentElement.scrollHeight }; };
  T.reset = () => { T.moves = []; T.lost = 0; T.frames = 0; T.maxScroll = 0; T.maxEl = 0; T.maxSec = 0; T.maxInner = 0; T.sumScroll = 0; T.calls.length = 0; el = null; };
  T.where = () => ({ el: desc(el), sec: sec && sec.id, y: scrollY, inner: inner ? desc(inner) : null });
  const note = (kind, delta, extra) => { if (T.moves.length < 3000) T.moves.push([Math.round(performance.now()), kind, Math.round(delta * 10) / 10, extra || '']); };
  // Measured right AFTER each frame is painted (a task posted from the frame callback), so what is
  // recorded is what was drawn: a shift that the page corrects before the paint (in a ResizeObserver
  // or MutationObserver callback of the same frame) is never on screen and is not counted.
  const mc = new MessageChannel();
  const tick = () => { requestAnimationFrame(() => mc.port2.postMessage(0)); };
  mc.port1.onmessage = () => { frame(); loadFrame(); tick(); };
  const frame = () => {
    const y = scrollY, now = performance.now();
    if (!T.rec) { lastY = y; el = null; return; }
    T.frames++;
    const excused = now - T.inputAt < INPUT_GRACE_MS;
    if (!el || !el.isConnected) { if (el) T.lost++; pick(); lastY = y; return; }
    const dy = y - lastY; lastY = y;
    const t1 = el.getBoundingClientRect().top, dEl = t1 - elTop; elTop = t1;
    let dSec = 0; if (sec && sec.isConnected) { const s1 = sec.getBoundingClientRect().top; dSec = s1 - secTop; secTop = s1; }
    let dIn = 0; if (inner && inner.isConnected) { const i1 = d.get.call(inner); dIn = i1 - innerTop; innerTop = i1; }
    if (excused) { if (Math.abs(dEl) > 200 || el.getClientRects().length === 0) pick(); return; }
    if (dy) { T.maxScroll = Math.max(T.maxScroll, Math.abs(dy)); T.sumScroll += dy; note('scrollY', dy, y); }
    if (Math.abs(dEl) >= 0.5) { T.maxEl = Math.max(T.maxEl, Math.abs(dEl)); note('el', dEl, desc(el)); }
    if (Math.abs(dSec) >= 0.5) { T.maxSec = Math.max(T.maxSec, Math.abs(dSec)); note('sec', dSec, sec.id); }
    if (dIn) { T.maxInner = Math.max(T.maxInner || 0, Math.abs(dIn)); note('inner', dIn, desc(inner)); }
    if (el.getClientRects().length === 0) { T.lost++; pick(); }
  };
  tick();

  // section heights, sampled; each change is one entry
  const H = {};
  setInterval(() => {
    const now = Math.round(performance.now());
    for (const s of document.querySelectorAll('[data-dashboard-section]')) {
      const h = Math.round(s.getBoundingClientRect().height);
      if (H[s.id] !== h) { if (H[s.id] !== undefined && T.heights.length < 4000) T.heights.push([now, s.id, H[s.id], h, T.rec ? 1 : 0]); H[s.id] = h; }
    }
    const nt = document.getElementById('dash-notices'); if (nt) { const nh = Math.round(nt.getBoundingClientRect().height); if (H.__notices !== nh) { if (H.__notices !== undefined && T.heights.length < 4000) T.heights.push([now, '__notices', H.__notices, nh, T.rec ? 1 : 0]); H.__notices = nh; } }
    const dh = document.documentElement.scrollHeight; if (H.__doc !== dh) { if (H.__doc !== undefined && T.heights.length < 4000) T.heights.push([now, '__doc', H.__doc, dh, T.rec ? 1 : 0]); H.__doc = dh; }
  }, 100);
  T.sections = () => [...document.querySelectorAll('[data-dashboard-section]')].map(s => { const b = s.getBoundingClientRect(); return [s.id, Math.round(b.top + scrollY), Math.round(b.height), getComputedStyle(s).display === 'none' ? 0 : 1]; });
})();
