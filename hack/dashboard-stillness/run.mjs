// Runs the stillness harness over a matrix, a few browsers at a time.
//   node run.mjs --tag=<name> --index=<index.html> --rec=<recording dir> [--engines=webkit,chromium] [--vps=desktop,phone]
//                [--sections=a,b] [--depths=0.2,0.7] [still.mjs args, e.g. --phase=6 --only=idle,churn]
// HARNESS_CONCURRENCY (default 2) is how many browsers run at once: each one is a full browser
// with a 30,000-node page, and more than a few starve everything else on the machine.
// Every child (replay server, still.mjs and its browser) is killed when a job ends, times out,
// or this process is interrupted.
import { spawn } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';
const HARNESS_CONCURRENCY = Math.max(1, Number(process.env.HARNESS_CONCURRENCY || 2));
const JOB_TIMEOUT_MS = Number(process.env.HARNESS_JOB_TIMEOUT_MS || 480000);
const here = path.dirname(new URL(import.meta.url).pathname), repo = path.resolve(here, '../..');
const A = {}, pass = [];
for (const a of process.argv.slice(2)) { const s = a.replace(/^--/, ''); const i = s.indexOf('='); const k = s.slice(0, i), v = s.slice(i + 1); if (['tag', 'index', 'engines', 'vps', 'sections', 'depths', 'portbase', 'static', 'rec'].includes(k)) A[k] = v; else pass.push(a); }
const list = (v, d) => (v || d).split(',').filter(Boolean);
const jobs = [];
for (const engine of list(A.engines, 'webkit,chromium')) for (const vp of list(A.vps, 'desktop,phone')) for (const section of list(A.sections, 'overview-section,governor,pr-throughput-section,repos-section,activity-monitor-section,review-queue-section,advisory-section,cost-panel,sessions-section,agent-activity-section,faq-section')) for (const depth of list(A.depths, '0.2,0.7')) jobs.push({ engine, vp, section, depth });
if (!A.index || !A.rec) { console.error('usage: node run.mjs --tag=<name> --index=<index.html> --rec=<recording dir> [...]'); process.exit(2); }
const outDir = path.join(here, 'runs', A.tag || 'run'); fs.mkdirSync(outDir, { recursive: true });
const env = { ...process.env };
const live = new Set();
const kill = c => { try { process.kill(-c.pid, 'SIGKILL'); } catch (e) { /* gone */ } };
const stopAll = () => { for (const c of live) kill(c); };
for (const sig of ['SIGINT', 'SIGTERM', 'SIGHUP']) process.on(sig, () => { stopAll(); process.exit(130); });
process.on('exit', stopAll);
const start = (cmd, args, out) => { const c = spawn(cmd, args, { env, detached: true, stdio: ['ignore', out || 'ignore', out || 'ignore'] }); live.add(c); c.on('exit', () => live.delete(c)); return c; };
let port = Number(A.portbase || 9100), next = 0, done = 0;
async function worker() {
  while (next < jobs.length) {
    const j = jobs[next++], p = ++port, name = [j.engine, j.vp, j.section, j.depth].join('-');
    const server = start('node', [path.join(here, 'server.mjs'), '--port=' + p, '--index=' + A.index, '--rec=' + A.rec, '--static=' + (A.static || path.join(repo, 'src/pkg/dashboard/static')), '--sseSpeed=10']);
    await new Promise(r => setTimeout(r, 1200));
    const out = fs.openSync(path.join(outDir, name + '.txt'), 'w');
    const still = start('node', [path.join(here, 'still.mjs'), '--engine=' + j.engine, '--vp=' + j.vp, '--section=' + j.section, '--depth=' + j.depth, '--url=http://127.0.0.1:' + p + '/', '--out=' + path.join(outDir, name + '.json'), ...pass], out);
    await new Promise(r => { const t = setTimeout(() => { kill(still); r(); }, JOB_TIMEOUT_MS); still.on('exit', () => { clearTimeout(t); r(); }); });
    kill(still); kill(server); fs.closeSync(out);
    console.log(++done + '/' + jobs.length, name);
  }
}
await Promise.all(Array.from({ length: Math.min(HARNESS_CONCURRENCY, jobs.length) }, worker));
stopAll();
console.log('run-done', A.tag);
