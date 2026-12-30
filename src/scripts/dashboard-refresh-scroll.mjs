#!/usr/bin/env node
// A background refresh never moves the reader (hivecommons/hive#28434).
//
// Usage:
//   node src/scripts/dashboard-refresh-scroll.mjs [--static <dir>] [--only <text>]
//
// Loads the shipped dashboard page in headless Chrome (CHROME_BIN or a system
// chrome/chromium) against a small server whose Activity monitor data is
// invented and different on every refresh. The reader scrolls with the wheel to
// the top, the middle and the very end of the monitor, and to the end of its
// second page; then the hive refreshes in each way it can, and after every
// refresh:
//   - a reader at the top is at the top;
//   - anywhere else the rows on screen have not moved: the first one, or, when
//     the refresh dealt them anew, at least one of them (hivecommons/hive#28759);
//   - one at the end is still at the end, to within a row or two on screen that
//     came, left or changed height;
//   - the page of the list, the window and the left menu are where they were.
// Runs by itself, and as part of dashboard-mobile-shots.mjs, whose CI job has a
// browser. Chrome missing is a local SKIP but a canonical CI failure.
import { spawn } from 'node:child_process';
import fs from 'node:fs';
import http from 'node:http';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { refreshBoard, statusFrame } from './fixtures/dashboard-refresh-scroll.mjs';

const VIEWPORTS = [[1440, 900], [1280, 720]];
const SPOTS = ['top', 'middle', 'end', 'end of page 2'];
const STARTUP_MS = 20000;
const LOADED_MS = 30000;
const POLL_MS = 100;
// A row that leaves is held 600ms, then collapses for 300ms, and the page
// follows for up to 1200ms after the last change.
const SETTLE_MS = 1500;
// The page takes a wheel turn for the reader's for this long
// (SECTION_INPUT_SCROLL_MS): what is measured comes after it.
const READER_IDLE_MS = 1700;
const WHEEL_STEP_PX = 400;
const WHEEL_FRAME_MS = 16;
const TOLERANCE_PX = 2;
const END_DRIFT_PX = 240;
const WHILE_SCROLLING = 'a refresh while scrolling to the end';
const MIME = { '.html': 'text/html', '.css': 'text/css', '.js': 'text/javascript', '.png': 'image/png' };
const sleep = ms => new Promise(resolve => setTimeout(resolve, ms));

function startServer(root, board) {
  const streams = new Set();
  let seq = 0;
  const reads = [];
  const send = (event, data) => { for (const res of streams) res.write((event ? 'event: ' + event + '\n' : '') + 'data: ' + JSON.stringify(data) + '\n\n'); };
  const server = http.createServer((req, res) => {
    const name = new URL(req.url, 'http://localhost').pathname;
    const json = (body, code = 200) => { res.writeHead(code, { 'Content-Type': 'application/json', 'Cache-Control': 'no-store' }); res.end(JSON.stringify(body)); };
    if (req.method !== 'GET') { req.resume(); return json({}); }
    if (name === '/api/events') {
      if (board.down) return json({}, 503);
      res.writeHead(200, { 'Content-Type': 'text/event-stream' });
      streams.add(res);
      req.on('close', () => streams.delete(res));
      return undefined;
    }
    if (name === '/api/stage-tracker') {
      if (board.down) return json({}, 503);
      json(board.payload());
      reads.splice(0).forEach(done => done());
      return undefined;
    }
    if (name.startsWith('/api/')) return json({}, 404);
    const file = path.join(root, name === '/' ? 'index.html' : path.normalize(name));
    if (!file.startsWith(root) || !fs.existsSync(file) || !fs.statSync(file).isFile()) { res.writeHead(404); return res.end(); }
    res.writeHead(200, { 'Content-Type': MIME[path.extname(file)] || 'application/octet-stream' });
    return res.end(fs.readFileSync(file));
  });
  return new Promise(resolve => server.listen(0, '127.0.0.1', () => resolve({
    port: server.address().port,
    // Done when the page has asked for the new list: it reads at most once in a
    // while, so an event can be answered well over a second later.
    refresh() {
      const read = new Promise((resolve, reject) => {
        const late = setTimeout(() => reject(new Error('the page did not read the list after a refresh')), LOADED_MS);
        reads.push(() => { clearTimeout(late); resolve(); });
      });
      send('stage-tracker', { seq: ++seq });
      return read;
    },
    status(agents) { send('', statusFrame(++seq, agents)); },
    drop() { for (const res of streams) res.destroy(); },
    close() { server.closeAllConnections(); server.close(); },
  })));
}

async function startChrome(bin) {
  const profile = fs.mkdtempSync(path.join(os.tmpdir(), 'dashboard-refresh-scroll-'));
  // No network but this machine: every other host fails to resolve.
  const child = spawn(bin, ['--headless=new', '--disable-gpu', '--no-sandbox', '--no-first-run', '--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1', '--remote-debugging-port=0', `--user-data-dir=${profile}`, 'about:blank'], { stdio: ['ignore', 'ignore', 'pipe'] });
  const endpoint = await new Promise((resolve, reject) => {
    let log = '';
    const timer = setTimeout(() => reject(new Error('Chrome did not start: ' + log.slice(-400))), STARTUP_MS);
    child.on('error', reject);
    child.on('exit', () => reject(new Error('Chrome exited: ' + log.slice(-400))));
    child.stderr.on('data', chunk => {
      log += chunk;
      const m = /ws:\/\/\S+/.exec(log);
      if (m) { clearTimeout(timer); resolve(new URL(m[0])); }
    });
  });
  const connect = async url => {
    const ws = new WebSocket(url);
    await new Promise((resolve, reject) => { ws.onopen = resolve; ws.onerror = reject; });
    const waiting = new Map();
    let id = 0;
    ws.onmessage = e => { const m = JSON.parse(e.data); const done = waiting.get(m.id); if (done) { waiting.delete(m.id); done(m); } };
    const send = (method, params = {}) => new Promise((resolve, reject) => {
      waiting.set(++id, m => (m.error ? reject(new Error(method + ': ' + m.error.message)) : resolve(m.result)));
      ws.send(JSON.stringify({ id, method, params }));
    });
    return { send, close: () => ws.close() };
  };
  const browser = await connect(endpoint.href);
  return {
    // A window of its own: a tab behind another one is hidden, and a hidden
    // page neither polls nor animates.
    async page() {
      const { targetId } = await browser.send('Target.createTarget', { url: 'about:blank', newWindow: true });
      const { send, close } = await connect(`ws://127.0.0.1:${endpoint.port}/devtools/page/${targetId}`);
      const evaluate = async expression => {
        const r = await send('Runtime.evaluate', { expression, returnByValue: true, awaitPromise: true });
        if (r.exceptionDetails) throw new Error(r.exceptionDetails.exception?.description || 'evaluate failed');
        return r.result.value;
      };
      await send('Page.enable');
      return { send, evaluate, async close() { close(); await browser.send('Target.closeTarget', { targetId }); } };
    },
    async close() {
      browser.close();
      child.removeAllListeners('exit');
      const gone = new Promise(resolve => child.once('exit', resolve));
      child.kill('SIGTERM');
      await gone;
      try { fs.rmSync(profile, { recursive: true, force: true, maxRetries: 20, retryDelay: 250 }); } catch (err) { console.warn(`WARN: could not remove ${profile}: ${err.message}`); }
    },
  };
}

// Where the reader is. rows are those on screen under the stuck bars.
const PLACE = `(() => {
  const box = document.getElementById('activity-monitor-section');
  const head = box.querySelector('.ham-cols');
  const from = Math.max(box.getBoundingClientRect().top, head ? head.getBoundingClientRect().bottom : 0);
  const menu = [...document.querySelectorAll('#oc-sidebar, #oc-sidebar *')].find(e => e.scrollHeight > e.clientHeight + 20 && /auto|scroll/.test(getComputedStyle(e).overflowY));
  return {
    top: box.scrollTop, end: box.scrollHeight - box.clientHeight - box.scrollTop, room: box.scrollHeight - box.clientHeight,
    window: scrollY, menu: menu ? menu.scrollTop : 0, page: _stageTrackerFilter.page,
    rows: [...box.querySelectorAll('.ham-row[data-ham-key]:not(.ham-leaving)')].map(r => ({ key: r.dataset.hamKey, top: r.getBoundingClientRect().top, bottom: r.getBoundingClientRect().bottom })).filter(r => r.top >= from - 1 && r.top < innerHeight),
  };
})()`;

// Pure: what moved between two places, [] when the reader was left alone.
export function movedReader(spot, before, after, scrolled = false) {
  const wrong = [];
  const near = (a, b) => Math.abs(a - b) <= TOLERANCE_PX;
  if (after.page !== before.page) wrong.push(`page ${before.page} became ${after.page}`);
  if (!near(after.window, before.window)) wrong.push(`the window scrolled ${before.window} to ${after.window}`);
  if (!near(after.menu, before.menu)) wrong.push(`the left menu scrolled ${before.menu} to ${after.menu}`);
  if (spot === 'top') {
    if (after.top > TOLERANCE_PX) wrong.push(`the top scrolled away to ${after.top}`);
  } else {
    if (spot.startsWith('end') && after.end - before.end > END_DRIFT_PX) wrong.push(`the end is ${Math.round(after.end - before.end)}px further down`);
    const moved = before.rows.map(r => ({ from: r.top, now: after.rows.find(a => a.key === r.key) })).filter(r => r.now).map(r => r.now.top - r.from);
    if (!scrolled && before.rows.length && !moved.some(px => near(px, 0)) && (moved.length || !near(after.top, before.top))) wrong.push(`the list scrolled ${Math.round(before.top)} to ${Math.round(after.top)} and the rows on screen moved ${moved.length ? moved.map(Math.round).join(', ') : 'away'}`);
  }
  return wrong;
}

async function readSpot(chrome, root, [width, height], spot, report) {
  const board = refreshBoard();
  const server = await startServer(root, board);
  const page = await chrome.page();
  const name = `${width}x${height}, at the ${spot}`;
  try {
    await page.send('Emulation.setDeviceMetricsOverride', { width, height, deviceScaleFactor: 1, mobile: false });
    await page.send('Page.navigate', { url: `http://127.0.0.1:${server.port}/#section-activity-monitor-section` });
    for (let waited = 0; !(await page.evaluate(`document.querySelectorAll('#activity-monitor-panel .ham-row[data-ham-key]').length`)); waited += POLL_MS) {
      if (waited > LOADED_MS) throw new Error(name + ': the monitor drew no rows');
      await sleep(POLL_MS);
    }
    await sleep(SETTLE_MS);
    // The first-visit dialog of an empty hive covers the page.
    await page.evaluate(`document.querySelectorAll('body *').forEach(e => { const s = getComputedStyle(e); if (s.position === 'fixed' && e.offsetWidth > innerWidth * 0.8 && e.offsetHeight > innerHeight * 0.8) e.style.display = 'none'; })`);
    await page.evaluate(`hamFilter('sort', 'progress')`);
    if (spot.includes('page 2')) await page.evaluate(`hamFilter('page', 'next')`);
    const wheel = async (x, turns, dy) => { for (let i = 0; i < turns; i++) { await page.send('Input.dispatchMouseEvent', { type: 'mouseWheel', x, y: Math.round(height * 0.6), deltaX: 0, deltaY: dy }); await sleep(WHEEL_FRAME_MS); } };
    server.status(30);
    await sleep(SETTLE_MS);
    await wheel(100, 2, 150);
    const scroll = () => (spot === 'top' ? Promise.resolve() : wheel(Math.round(width * 0.6), spot === 'middle' ? 4 : 40, WHEEL_STEP_PX));
    await scroll();
    await sleep(READER_IDLE_MS);
    if (await page.evaluate('document.hidden')) throw new Error(name + ': the page is not visible');
    const start = await page.evaluate(PLACE);
    if (spot.startsWith('end') && start.end > TOLERANCE_PX) throw new Error(name + ': the wheel did not reach the end');
    if (spot === 'middle' && !(start.top > 0 && start.end > 0)) throw new Error(name + ': the wheel did not reach the middle');

    const check = async (what, change, undo) => {
      const before = await page.evaluate(PLACE);
      await change();
      await sleep(SETTLE_MS);
      if (undo) { await undo(); await sleep(SETTLE_MS); }
      const after = await page.evaluate(PLACE);
      const wrong = movedReader(spot, before, after, what === WHILE_SCROLLING);
      report.push({ name, what, wrong, before: { top: before.top, end: before.end, page: before.page }, after: { top: after.top, end: after.end, page: after.page } });
    };
    const data = fn => () => { fn(); return server.refresh(); };
    await check('rows leave', data(() => board.remove(3)));
    await check('rows arrive', data(() => board.add(3)));
    await check('rows change places', data(() => board.move(8)));
    await check('rows get taller and shorter', data(() => board.resize()));
    await check('the health line grows', data(() => { board.long = true; }));
    await check('ten rows leave', data(() => board.remove(10)));
    await check('a toast', () => page.evaluate(`showToast('Merged acme/api#1', 'success')`));
    await check('the left menu grows and shrinks', () => server.status(40), () => server.status(12));
    await check('a notice appears above', () => page.evaluate(`(() => { const n = document.createElement('div'); n.id = 'refresh-scroll-notice'; n.style.height = '64px'; n.textContent = 'Synthetic notice'; document.getElementById('dash-notices').append(n); })()`));
    await check('rows leave under the notice', data(() => board.remove(3)));
    await check('the notice goes', () => page.evaluate(`document.getElementById('refresh-scroll-notice').remove()`));
    await check('one short answer, then the whole list', data(() => { board.only = 20; }), data(() => { board.only = 0; }));
    await check('one empty answer, then the whole list', data(() => { board.only = -1; }), data(() => { board.only = 0; }));
    await check('the hive restarts', data(() => { board.starting = true; }), data(() => { board.starting = false; }));
    await check('the connection drops and comes back', () => { board.down = true; server.drop(); }, data(() => { board.down = false; }));
    await check('everything at once', () => { board.add(3); board.remove(5); board.move(8); board.resize(); board.long = !board.long; server.status(25); return server.refresh(); });
    if (spot.startsWith('end')) {
      // The list changes while the reader is still scrolling down it.
      await check(WHILE_SCROLLING, async () => {
        await wheel(Math.round(width * 0.6), 6, -WHEEL_STEP_PX);
        const down = scroll();
        let last;
        for (let i = 0; i < 3; i++) { board.remove(2); board.move(4); last = server.refresh(); await sleep(200); }
        await down;
        await last;
        await wheel(Math.round(width * 0.6), 6, WHEEL_STEP_PX);
      });
    }
  } finally {
    await page.close();
    server.close();
  }
}

// Runs every case in one browser, each in its own window, side by side: a
// case is mostly waiting for the page to settle. Returns the report.
export async function refreshScrollCheck({ bin, root, only = '' }) {
  const chrome = await startChrome(bin);
  const report = [];
  try {
    const cases = VIEWPORTS.flatMap(viewport => SPOTS.map(spot => [viewport, spot])).filter(([viewport, spot]) => `${viewport.join('x')} ${spot}`.includes(only));
    const done = await Promise.allSettled(cases.map(([viewport, spot]) => readSpot(chrome, root, viewport, spot, report)));
    const broken = done.find(d => d.status === 'rejected');
    if (broken) throw broken.reason;
  } finally {
    await chrome.close();
  }
  return report;
}

export function refreshScrollFailures(report) {
  return report.filter(r => r.wrong.length).map(r => `${r.name}: ${r.what}: ${r.wrong.join('; ')}`);
}

function findChrome() {
  const names = [process.env.CHROME_BIN, '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome', '/Applications/Chromium.app/Contents/MacOS/Chromium', 'google-chrome', 'chromium'].filter(Boolean);
  for (const name of names) {
    const at = name.includes(path.sep) ? [name] : (process.env.PATH || '').split(path.delimiter).filter(Boolean).map(dir => path.join(dir, name));
    const found = at.find(file => fs.existsSync(file));
    if (found) return found;
  }
  return '';
}

async function main() {
  const arg = name => { const i = process.argv.indexOf(name); return i > 0 ? process.argv[i + 1] : ''; };
  const bin = findChrome();
  if (!bin) {
    if (process.env.CI) throw new Error('Canonical browser proof requires Chrome/Chromium; none found');
    console.log('SKIP: Chrome/Chromium not found (set CHROME_BIN or install google-chrome/chromium)');
    return;
  }
  const report = await refreshScrollCheck({ bin, root: path.resolve(arg('--static') || path.join(process.cwd(), 'src/pkg/dashboard/static')), only: arg('--only') });
  const failures = refreshScrollFailures(report);
  for (const line of failures) console.error('FAIL ' + line);
  console.log(`${report.length - failures.length} of ${report.length} refreshes left the reader where they were`);
  if (failures.length) process.exitCode = 1;
}

if (process.argv[1] && fileURLToPath(import.meta.url) === path.resolve(process.argv[1])) await main();
