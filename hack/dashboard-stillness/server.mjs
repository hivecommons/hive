// Replay server for the dashboard stillness harness (measurement only).
// Serves one index.html and answers every API call from a recorded capture:
//   /api/stage-tracker  -> next recorded snapshot per request
//   /api/events         -> replay of a recorded SSE capture, looped
//   other GET /api/*    -> the recorded body (by exact path+query, else by path)
//   non-GET             -> {} (nothing is ever forwarded anywhere)
// Faults are switched on through /__ctl?key=value:
//   down=1            every connection is dropped (server restart)
//   fail=<regex>      matching API paths answer per failMode
//   failMode=500|empty|hang
//   churn=1           list bodies shrink / empty / grow from request to request
//   delay=<ms>        every API answer is late by this much (late first load)
//   version=<hash>    /api/version reports this hash (an upgrade happened)
//   warm=init|partial a restarted server: 'init' answers {"status":"initializing"} / nothing,
//                     'partial' answers with a tenth of every list; '' is fully populated
import http from 'node:http';
import fs from 'node:fs';
import path from 'node:path';

const args = Object.fromEntries(process.argv.slice(2).map(a => { const s = a.replace(/^--/, ''); const i = s.indexOf('='); return [s.slice(0, i), s.slice(i + 1)]; }));
const PORT = Number(args.port || 8765);
const INDEX = args.index;
const REC = args.rec;
const STATIC_DIR = args.static || path.dirname(INDEX);
const SSE_SPEED = Number(args.sseSpeed || 1);
const CACHE = path.join(REC, 'cache');

const snaps = fs.readdirSync(REC).filter(f => /^st-\d+\.json$/.test(f)).sort()
  .map(f => { try { const j = JSON.parse(fs.readFileSync(path.join(REC, f), 'utf8')); return Array.isArray(j.items) ? j : null; } catch { return null; } })
  .filter(Boolean);

// Index the cache once: exact key and by-path fallback.
const byKey = new Map(), byPath = new Map();
for (const f of fs.readdirSync(CACHE)) {
  if (!f.endsWith('.meta')) continue;
  try {
    const meta = JSON.parse(fs.readFileSync(path.join(CACHE, f), 'utf8'));
    const body = path.join(CACHE, f.slice(0, -5));
    const p = (meta.path || '').split('?')[0];
    byKey.set(meta.path, { meta, body });
    if (!byPath.has(p) || meta.status === 200) byPath.set(p, { meta, body });
  } catch { /* skip */ }
}
console.log('snapshots', snaps.length, 'cached paths', byPath.size);

const ctl = { polls: 0, idx: 0, down: '0', fail: '', failMode: '500', churn: '0', delay: '0', version: '', sse: '1', hold: '0', warm: '' };
const hits = {};
let synthSeq = 0, statusSeq = 0;
const clone = o => JSON.parse(JSON.stringify(o));

// Deterministic list churn: request n of a path sees lists at full, half, empty, full...
function churn(v, n, depth) {
  if (Array.isArray(v)) {
    const phase = n % 4;
    let out = v;
    if (v.length >= 2) out = phase === 1 ? v.slice(0, Math.ceil(v.length / 2)) : phase === 2 ? [] : phase === 3 ? v.concat(v.slice(0, Math.ceil(v.length / 2))) : v;
    return depth < 4 ? out.map(x => churn(x, n, depth + 1)) : out;
  }
  if (v && typeof v === 'object') { const o = {}; for (const k in v) o[k] = depth < 4 ? churn(v[k], n, depth + 1) : v[k]; return o; }
  return v;
}

function tenth(v, depth) {
  if (Array.isArray(v)) { const out = v.length >= 2 ? v.slice(0, Math.max(1, Math.ceil(v.length / 10))) : v; return depth < 4 ? out.map(x => tenth(x, depth + 1)) : out; }
  if (v && typeof v === 'object') { const o = {}; for (const k in v) o[k] = depth < 4 ? tenth(v[k], depth + 1) : v[k]; return o; }
  return v;
}
const INSTANCE = () => 'inst-' + (ctl.instance || '1');
// A status frame as a real hive serves it: while it is still catching up after a restart it
// carries restartRefresh (and here a tenth of every list); once it has, the field is gone.
function shapeStatus(j) {
  if (ctl.warm === 'partial') { j = tenth(j, 0); j.restartRefresh = { restoredAt: new Date().toISOString(), reposScanned: 1, reposTotal: 16 }; }
  else delete j.restartRefresh;
  j.statusInstance = INSTANCE(); j.statusSeq = ++statusSeq;
  return j;
}

function nextTracker() {
  ctl.polls++;
  if (ctl.hold !== '1') ctl.idx++;
  const n = snaps.length;
  let k = ctl.idx % (2 * n - 2 || 1);
  if (k >= n) k = 2 * n - 2 - k;
  const d = clone(snaps[k]);
  if (ctl.churn === '1') { const ph = ctl.polls % 4; if (ph === 1) d.items = d.items.slice(0, Math.ceil(d.items.length / 2)); else if (ph === 2) d.items = d.items.slice(0, 3); }
  if (ctl.warm === 'partial') d.items = d.items.slice(0, Math.ceil(d.items.length / 10));
  d.generated_at = new Date().toISOString();
  return d;
}

function sseFrames() {
  const raw = fs.readFileSync(path.join(REC, 'sse.raw'), 'utf8').split('\n');
  const frames = []; let cur = null;
  for (const line of raw) {
    const tab = line.indexOf('\t'); if (tab < 0) continue;
    const t = Number(line.slice(0, tab)); const body = line.slice(tab + 1);
    if (body === '') { if (cur) { frames.push(cur); cur = null; } continue; }
    if (!cur) cur = { t, lines: [] };
    cur.lines.push(body);
  }
  return frames.filter(f => f.lines.every(l => { if (!l.startsWith('data: {')) return true; try { JSON.parse(l.slice(6)); return true; } catch { return false; } }));
}
let FRAMES = []; try { FRAMES = sseFrames(); } catch { /* none */ }
const sseClients = new Set();

function serveSSE(req, res) {
  res.writeHead(200, { 'Content-Type': 'text/event-stream', 'Cache-Control': 'no-cache', Connection: 'keep-alive' });
  sseClients.add(res);
  let i = 0, closed = false, timer = null, n = 0;
  req.on('close', () => { closed = true; clearTimeout(timer); sseClients.delete(res); });
  if (!FRAMES.length) { timer = setInterval(() => res.write('event: keepalive\ndata: {}\n\n'), 15000); return; }
  const step = () => {
    if (closed) return;
    const f = FRAMES[i];
    if (ctl.warm === 'init') res.write('event: keepalive\ndata: {}\n\n');
    else if (ctl.sse === '1') {
      if (f.lines[0] === 'event: stage-tracker') res.write('event: stage-tracker\ndata: {"seq":' + (++synthSeq + 100) + '}\n\n');
      else if (f.lines.length === 1 && f.lines[0].startsWith('data: {')) { n++; let j = JSON.parse(f.lines[0].slice(6)); if (ctl.churn === '1') j = churn(j, n, 0); if (j.statusSeq != null) j = shapeStatus(j); res.write('data: ' + JSON.stringify(j) + '\n\n'); }
      else res.write(f.lines.join('\n') + '\n\n');
    } else res.write('event: keepalive\ndata: {}\n\n');
    const next = FRAMES[(i + 1) % FRAMES.length];
    let gap = (i + 1 < FRAMES.length) ? (next.t - f.t) * 1000 : 1000;
    gap = Math.max(20, Math.min(gap, 15000)) / SSE_SPEED;
    i = (i + 1) % FRAMES.length;
    timer = setTimeout(step, gap);
  };
  step();
}

const MIME = { '.html': 'text/html; charset=utf-8', '.css': 'text/css', '.js': 'text/javascript', '.png': 'image/png', '.svg': 'image/svg+xml', '.json': 'application/json', '.webmanifest': 'application/manifest+json', '.ico': 'image/x-icon', '.woff2': 'font/woff2' };
const sleep = ms => new Promise(r => setTimeout(r, ms));

http.createServer(async (req, res) => {
  const url = new URL(req.url, 'http://x');
  const p = url.pathname;
  if (p === '/__ctl') {
    for (const [k, v] of url.searchParams) ctl[k] = v;
    if (ctl.down === '1') for (const c of sseClients) c.destroy();
    res.writeHead(200, { 'Content-Type': 'application/json' }); return res.end(JSON.stringify({ ctl, hits }));
  }
  if (ctl.down === '1') { req.socket.destroy(); return; }
  if (req.method !== 'GET' && req.method !== 'HEAD') { req.resume(); res.writeHead(200, { 'Content-Type': 'application/json' }); return res.end('{}'); }
  if (p === '/' || p === '/index.html') { res.writeHead(200, { 'Content-Type': MIME['.html'], 'Cache-Control': 'no-store' }); return res.end(fs.readFileSync(INDEX)); }
  if (p === '/api/events') return serveSSE(req, res);
  if (p.startsWith('/api/')) {
    hits[p] = (hits[p] || 0) + 1;
    if (Number(ctl.delay) > 0) await sleep(Number(ctl.delay));
    if (ctl.fail && new RegExp(ctl.fail).test(p)) {
      if (ctl.failMode === 'hang') return;
      if (ctl.failMode === 'empty') { res.writeHead(200, { 'Content-Type': 'application/json' }); return res.end('{}'); }
      res.writeHead(500, { 'Content-Type': 'application/json' }); return res.end('{"error":"injected"}');
    }
    if (ctl.warm === 'init' && !/\/api\/(config|role|skins|experience|version|gh-auth|stars|onboarding|theme)/.test(p)) { res.writeHead(200, { 'Content-Type': 'application/json' }); return res.end(p === '/api/status' || p === '/api/stage-tracker' ? '{"status":"initializing"}' : '{}'); }
    if (p === '/api/stage-tracker') { res.writeHead(200, { 'Content-Type': 'application/json', 'Cache-Control': 'no-store' }); return res.end(JSON.stringify(nextTracker())); }
    const hit = byKey.get(p + url.search) || byPath.get(p);
    if (!hit) { res.writeHead(404, { 'Content-Type': 'application/json' }); return res.end('{}'); }
    let buf = fs.readFileSync(hit.body);
    const type = hit.meta.type || 'application/json';
    if (p === '/api/version' && ctl.version) { try { const j = JSON.parse(buf); j.hash = ctl.version; j.short = ctl.version.slice(0, 7); buf = Buffer.from(JSON.stringify(j)); } catch { /* keep */ } }
    else if (ctl.warm === 'partial' && /json/.test(type) && !/\/api\/(config|role|skins|experience|version|gh-auth|stars|onboarding)/.test(p)) { try { let j = JSON.parse(buf); j = p === '/api/status' ? shapeStatus(j) : tenth(j, 0); buf = Buffer.from(JSON.stringify(j)); } catch { /* keep */ } }
    else if (p === '/api/status') { try { buf = Buffer.from(JSON.stringify(shapeStatus(JSON.parse(buf)))); } catch { /* keep */ } }
    else if (ctl.churn === '1' && /json/.test(type) && !/\/api\/(config|role|skins|experience|version|gh-auth|stars|onboarding)/.test(p)) { try { buf = Buffer.from(JSON.stringify(churn(JSON.parse(buf), hits[p], 0))); } catch { /* keep */ } }
    res.writeHead(hit.meta.status, { 'Content-Type': type, 'Cache-Control': 'no-store' });
    return res.end(buf);
  }
  const f = path.join(STATIC_DIR, path.normalize(p).replace(/^(\.\.[/\\])+/, ''));
  if (f.startsWith(STATIC_DIR) && fs.existsSync(f) && fs.statSync(f).isFile()) { res.writeHead(200, { 'Content-Type': MIME[path.extname(f)] || 'application/octet-stream' }); return res.end(fs.readFileSync(f)); }
  res.writeHead(404); res.end();
}).listen(PORT, '127.0.0.1', () => console.log('harness on', PORT));
