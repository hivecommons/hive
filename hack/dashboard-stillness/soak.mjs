// Memory soak: one Chromium tab left open on the dashboard with timers sped up; every interval
// the heap is collected and measured (CDP), with DOM nodes, listeners and detached-node counts.
// node soak.mjs --url=http://127.0.0.1:PORT/ --mins=8 --speed=10 --out=file.json [--churn=1]
import { chromium } from 'playwright';
import fs from 'node:fs';
const A = Object.fromEntries(process.argv.slice(2).map(a => { const s = a.replace(/^--/, ''); const i = s.indexOf('='); return [s.slice(0, i), s.slice(i + 1)]; }));
const url = A.url, mins = Number(A.mins || 8), SPEED = Number(A.speed || 10);
const browser = await chromium.launch({ headless: true });
const bye = async c => { try { await Promise.race([browser.close(), new Promise(r => setTimeout(r, 5000))]); } catch (e) {} process.exit(c); };
for (const sig of ['SIGINT', 'SIGTERM', 'SIGHUP']) process.on(sig, () => bye(130));
const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
// These runs measure the long page, not one section at a time.
await ctx.addInitScript(`try { localStorage.setItem('hive.dashboard.oneSection', JSON.stringify({ v: 1, on: false })); } catch (e) {}`);
await ctx.addInitScript(`window.__ST_SPEED=${SPEED}; try { localStorage.setItem('hive-welcome-state-v1', JSON.stringify({ dismissed: true, hidden: true, checked: {} })); } catch (e) {}`);
await ctx.addInitScript(fs.readFileSync(new URL('./probe.js', import.meta.url), 'utf8'));
const page = await ctx.newPage();
const cdp = await ctx.newCDPSession(page);
await cdp.send('Performance.enable');
await page.goto(url, { waitUntil: 'domcontentloaded' });
await page.waitForTimeout(15000);
if (A.churn === '1') await fetch(url + '__ctl?churn=1');
const samples = [];
const t0 = Date.now();
while (Date.now() - t0 < mins * 60000) {
  await cdp.send('HeapProfiler.collectGarbage');
  const m = Object.fromEntries((await cdp.send('Performance.getMetrics')).metrics.map(x => [x.name, x.value]));
  const s = { simMin: Math.round((Date.now() - t0) / 60000 * SPEED), heapMB: Math.round(m.JSHeapUsedSize / 1e5) / 10, nodes: m.Nodes, listeners: m.JSEventListeners, docs: m.Documents, layoutObjects: m.LayoutObjects || 0 };
  samples.push(s); console.log(JSON.stringify(s));
  await page.waitForTimeout(45000);
}
if (A.out) fs.writeFileSync(A.out, JSON.stringify(samples));
await bye(0);
