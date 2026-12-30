// Stillness run: one browser, one section, one depth; every scenario in turn.
// node still.mjs --engine=webkit|chromium --vp=desktop|phone --section=<id> --depth=0.5 --url=http://127.0.0.1:PORT/ --out=file.json [--phase=secs] [--only=a,b]
import { webkit, chromium } from 'playwright';
import fs from 'node:fs';
const A = Object.fromEntries(process.argv.slice(2).map(a => { const s = a.replace(/^--/, ''); const i = s.indexOf('='); return [s.slice(0, i), s.slice(i + 1)]; }));
const engine = A.engine || 'webkit', vpName = A.vp || 'desktop', section = A.section || 'pr-throughput-section', depth = Number(A.depth || 0.5);
const url = A.url || 'http://127.0.0.1:8901/', PHASE = Number(A.phase || 12) * 1000, SPEED = Number(A.speed || 10);
const only = A.only ? A.only.split(',') : null;
const vp = vpName === 'phone' ? { width: 390, height: 844 } : { width: 1440, height: 900 };
const ctl = async q => (await fetch(url + '__ctl?' + q)).json();
await ctl('down=0&fail=&churn=0&delay=0&version=&warm=&instance=1');
const browser = await (engine === 'webkit' ? webkit : chromium).launch({ headless: true });
// never leave a browser behind
const bye = async code => { try { await Promise.race([browser.close(), new Promise(r => setTimeout(r, 5000))]); } catch (e) {} process.exit(code); };
for (const sig of ['SIGINT', 'SIGTERM', 'SIGHUP']) process.on(sig, () => bye(130));
process.on('uncaughtException', e => { console.log('error', String(e).slice(0, 300)); bye(1); });
process.on('unhandledRejection', e => { console.log('error', String(e).slice(0, 300)); bye(1); });
const ctx = await browser.newContext({ viewport: vp, deviceScaleFactor: vpName === 'phone' ? 2 : 1, hasTouch: vpName === 'phone', isMobile: vpName === 'phone' && engine !== 'webkit' ? true : undefined });
// These runs measure the long page, not one section at a time.
await ctx.addInitScript(`try { localStorage.setItem('hive.dashboard.oneSection', JSON.stringify({ v: 1, on: false })); } catch (e) {}`);
await ctx.addInitScript(`window.__ST_SPEED=${SPEED}; try { if (!localStorage.getItem('hive-welcome-state-v1')) localStorage.setItem('hive-welcome-state-v1', JSON.stringify({ dismissed: true, hidden: true, checked: {} })); } catch (e) {}`);
await ctx.addInitScript(fs.readFileSync(new URL('./probe.js', import.meta.url), 'utf8'));
const page = await ctx.newPage();
const errors = []; page.on('pageerror', e => errors.push(String(e).slice(0, 160)));
const sleep = ms => new Promise(r => setTimeout(r, ms));
await page.goto(url, { waitUntil: 'domcontentloaded' });
await sleep(Number(A.settle || 12000));
// close anything modal that a fresh profile opens
await page.evaluate(() => { try { if (typeof closeWelcomeDialog === 'function') closeWelcomeDialog(); } catch (e) {} });
const R = { label: [engine, vpName, section, depth].join('/'), phases: {}, errors };
R.cls = await page.evaluate(() => ({ cls: __st.cls, top: (__st.clsEntries || []).slice().sort((a, b) => b[1] - a[1]).slice(0, 5), loadHeights: __st.heights.length, docH: document.documentElement.scrollHeight }));
// the reader goes to the section through the sidebar, then scrolls into it
const place = () => page.evaluate(async ({ section, depth }) => {
  const sleep = ms => new Promise(r => setTimeout(r, ms));
  const sec = document.getElementById(section);
  if (!sec || !sec.getClientRects().length) return { missing: true };
  __st.inputAt = performance.now();
  // the sidebar click happens once; later the reader only scrolls back if something moved them
  if (!window.__stNavigated && typeof ocNavigate === 'function') { window.__stNavigated = true; ocNavigate(section); await sleep(2500); }
  // scroll so that `depth` of the section's content is at the centre of the viewport: the page first, then an inner scroller if it has one
  for (let k = 0; k < 3; k++) {
    __st.inputAt = performance.now();
    const r = sec.getBoundingClientRect();
    const innerRoom = sec.scrollHeight - sec.clientHeight;
    // a reader scrolls with input: the page tells its own scrolling from the reader's by it
    window.dispatchEvent(new Event('wheel'));
    if (innerRoom > 1 && /auto|scroll/.test(getComputedStyle(sec).overflowY)) { sec.scrollTop = Math.round(innerRoom * depth); window.scrollBy(0, r.top + r.height / 2 - innerHeight / 2); }
    else window.scrollBy(0, r.top + r.height * depth - innerHeight / 2);
    await sleep(500);
  }
  __st.inputAt = performance.now();
  await sleep(800);
  return __st.snap();
}, { section, depth });
const placed = await place();
R.placed = placed;
if (placed.missing) { console.log(JSON.stringify({ label: R.label, missing: true })); await browser.close(); process.exit(0); }
const begin = async () => page.evaluate(() => { __st.reset(); __st.pick(); __st.rec = true; return __st.snap(); });
const end = async (name, before, extra) => {
  const o = await page.evaluate(() => { __st.rec = false; const a = __st.snap(); const moved = __st.calls.filter(c => c.y1 !== undefined && c.y1 !== c.y0); return { after: a, maxScroll: __st.maxScroll, sumScroll: __st.sumScroll, maxEl: Math.round(__st.maxEl * 10) / 10, maxSec: Math.round(__st.maxSec * 10) / 10, maxInner: __st.maxInner || 0, lost: __st.lost, frames: __st.frames, moves: __st.moves.slice(0, 40), heights: __st.heights.splice(0).filter(h => h[4]).slice(0, 30), nMoves: __st.moves.length, calls: moved.slice(0, 8).map(c => [c.what, c.y0, c.y1, c.stack.slice(0, 160)]), heap: (performance.memory || {}).usedJSHeapSize || 0, nodes: document.getElementsByTagName('*').length }; });
  const a = o.after, b = before;
  if (b.rowKey) o.rowNow = await page.evaluate(k => { const r = document.querySelector('#activity-monitor-panel .ham-row[data-ham-key="' + CSS.escape(k) + '"]:not(.ham-leaving)'); return r && r.getClientRects().length ? Math.round(r.getBoundingClientRect().top) : null; }, b.rowKey);
  // what the reader was looking at, as one number: how far it is from where it was
  // in the monitor the reader's spot is a row (rows above it come and go); elsewhere it is the content offset
  // (the same element still under the centre: how far it is from where it was; content above it may have changed length)
  o.drift = b.rowKey ? (o.rowNow == null ? 'row gone' : Math.abs(o.rowNow - b.rowTop)) : (a.sec !== b.sec) ? 99999 : (a.text === b.text && a.el === b.el) ? Math.abs(a.elTop - b.elTop) : Math.abs((a.secTop - a.secScroll) - (b.secTop - b.secScroll));
  o.sameSection = a.sec === b.sec; o.dy = a.y - b.y; o.before = b;
  R.phases[name] = Object.assign(o, extra || {});
};
// A fault is switched on for the phase, then off again; the phase ends once the page has had time
// to recover. What moved in between is in maxScroll/maxSec/maxInner; `drift` is where the reader's
// spot ended up.
const run = async (name, fn) => { if (only && !only.includes(name)) return; await place(); const b = await begin(); let extra; try { extra = await fn(b); } catch (e) { extra = { error: String(e).slice(0, 200) }; } await ctl('down=0&fail=&churn=0&delay=0&warm='); await sleep(PHASE * 0.8); await end(name, b, extra); await sleep(1000); };

await run('idle', async () => { await sleep(PHASE); });
await run('churn', async () => { await ctl('churn=1'); await sleep(PHASE * 1.5); });
await run('error', async () => { await ctl('fail=.&failMode=500'); await sleep(PHASE); });
await run('empty', async () => { await ctl('fail=.&failMode=empty'); await sleep(PHASE); });
await run('down-up', async () => { await ctl('down=1'); await sleep(PHASE * 0.6); await ctl('down=0'); await sleep(PHASE); });
await run('hidden-visible', async () => { await page.evaluate(async () => { const set = v => { Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => v }); Object.defineProperty(document, 'hidden', { configurable: true, get: () => v === 'hidden' }); document.dispatchEvent(new Event('visibilitychange')); }; set('hidden'); await new Promise(r => setTimeout(r, 3000)); set('visible'); }); await sleep(PHASE * 0.6); });
await run('toast', async () => { await page.evaluate(() => { for (let i = 0; i < 3; i++) showToast('Harness toast ' + i, i ? 'info' : 'error'); }); await sleep(6000); });

// A reload must come back to the same place. kind: 'reload' (the browser reloads the tab),
// 'version' (the page reloads itself for a new build), 'restart' (acceptance case one).
const reloadPhase = async (name, drive) => {
  if (only && !only.includes(name)) return;
  await ctl('hold=1'); // the same list before and after, so the same row can be looked for
  await place(); await sleep(6500); // the place is written to storage on a timer, as it is for a reader who then sits still
  const before = await page.evaluate(() => { __st.inputAt = performance.now(); return __st.snap(); });
  const t0 = Date.now();
  await drive();
  await sleep(Number(A.reloadSettle || 12000));
  const rowNow = before.rowKey ? await page.evaluate(k => { const r = document.querySelector('#activity-monitor-panel .ham-row[data-ham-key="' + CSS.escape(k) + '"]:not(.ham-leaving)'); return r && r.getClientRects().length ? Math.round(r.getBoundingClientRect().top) : null; }, before.rowKey) : null;
  const after = await page.evaluate(() => ({ snap: __st.snap(), load: __st.load, why: sessionStorage.getItem('__st_reload') || '', calls: __st.calls.filter(c => c.y1 !== undefined && c.y1 !== c.y0).slice(0, 12).map(c => [c.t, c.what, c.y0, c.y1, c.stack.slice(0, 140)]) }));
  const a = after.snap;
  const load = after.load;
  // frames painted near the top of the page although the reader was far down it
  const far = before.y > 200;
  // only frames in which the sections were drawn count: before that the main area is blank
  const atTop = far ? load.filter(f => f[3] && f[1] < 50) : [];
  let topMs = 0; for (let i = 0; i < load.length; i++) if (far && load[i][3] && load[i][1] < 50) topMs += (load[i + 1] ? load[i + 1][0] : load[i][0] + 16) - load[i][0];
  const ys = load.filter(f => f[3]).map(f => f[1]);
  let jumps = 0; for (let i = 1; i < ys.length; i++) if (Math.abs(ys[i] - ys[i - 1]) > 2) jumps++;
  R.phases[name] = { before, after: a, sameSection: a.sec === before.sec, drift: before.rowKey ? (rowNow == null ? 'row gone' : Math.abs(rowNow - before.rowTop)) : a.sec !== before.sec ? 99999 : (a.text === before.text && a.el === before.el) ? Math.abs(a.elTop - before.elTop) : Math.abs((a.secTop - a.secScroll) - (before.secTop - before.secScroll)), dy: a.y - before.y, sameRow: before.rowKey ? a.rowKey === before.rowKey : null, sameText: a.text === before.text, topFrames: atTop.length, topMs, jumps, minY: Math.min(...ys), trace: load.filter((f, i) => i < 6 || i % Math.ceil(load.length / 24) === 0 || i === load.length - 1), calls: after.calls, why: after.why.slice(0, 200), secs: Math.round((Date.now() - t0) / 1000) };
  await ctl('down=0&fail=&churn=0&delay=0&warm=&hold=0');
};
await reloadPhase('reload', async () => { await page.reload({ waitUntil: 'domcontentloaded' }); });
await reloadPhase('reload-slow', async () => { await ctl('delay=2500'); await page.reload({ waitUntil: 'domcontentloaded' }); });
await reloadPhase('version', async () => { const nav = page.waitForNavigation({ timeout: 60000 }).catch(() => null); await ctl('version=' + Date.now().toString(16) + 'abcdef0123456789'); await nav; });
// Acceptance case one: the hive restarts. Down, then up but still initializing, a reload in the
// middle, then a tenth of the data, then all of it; polls run throughout.
await reloadPhase('restart', async () => {
  await ctl('down=1'); await sleep(6000);
  await ctl('down=0&warm=init&instance=' + Date.now()); await sleep(4000);
  await page.reload({ waitUntil: 'domcontentloaded' }).catch(() => {});
  await sleep(6000);
  await ctl('warm=partial'); await sleep(8000);
  await ctl('warm=');
  await sleep(10000); // every section has polled again and holds all its data
});
// last: at some widths the page shows other sections, which would change what the reload phases come back to
await run('resize', async () => { await page.setViewportSize({ width: vp.width - (vpName === 'phone' ? 30 : 240), height: vp.height - 60 }); await sleep(2500); await page.setViewportSize(vp); await sleep(3500); });
R.end = await page.evaluate(() => ({ heap: (performance.memory || {}).usedJSHeapSize || 0, nodes: document.getElementsByTagName('*').length }));
await browser.close();
if (A.out) fs.writeFileSync(A.out, JSON.stringify(R));
const row = n => { const p = R.phases[n]; if (!p) return null; return n + ': drift ' + p.drift + (p.maxScroll !== undefined ? ' maxScrollStep ' + p.maxScroll + ' net ' + p.sumScroll + ' maxSecStep ' + p.maxSec + ' maxElStep ' + p.maxEl + ' inner ' + p.maxInner + ' lost ' + p.lost : ' dy ' + p.dy + ' sameSec ' + p.sameSection + ' sameRow ' + p.sameRow + ' topFrames ' + p.topFrames + ' topMs ' + p.topMs + ' jumps ' + p.jumps + ' minY ' + p.minY); };
console.log(R.label, 'placed', JSON.stringify({ y: placed.y, sec: placed.sec, secTop: placed.secTop, docH: placed.docH }), 'cls', R.cls.cls);
for (const n of Object.keys(R.phases)) console.log('  ' + row(n));
if (errors.length) console.log('  errors', errors.slice(0, 3));
process.exit(0);
