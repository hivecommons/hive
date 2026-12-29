// node summary.mjs <runs dir> [<runs dir to compare with>] : one line per run, worst case per phase group.
import fs from 'node:fs';
import path from 'node:path';
const load = dir => Object.fromEntries(fs.readdirSync(dir).filter(f => f.endsWith('.json')).map(f => [f.replace(/\.json$/, ''), JSON.parse(fs.readFileSync(path.join(dir, f), 'utf8'))]));
const LIVE = ['idle', 'churn', 'error', 'empty', 'down-up', 'hidden-visible', 'toast'];
const RELOAD = ['reload', 'reload-slow', 'version', 'restart'];
const num = v => (typeof v === 'number' ? v : 99999);
const row = R => {
  if (!R || !R.phases) return null;
  const P = R.phases, live = LIVE.map(n => P[n]).filter(Boolean), rel = RELOAD.map(n => P[n]).filter(Boolean);
  const max = (list, f) => list.reduce((m, p) => Math.max(m, f(p)), 0);
  return {
    box: Math.round(max(live, p => p.maxSec || 0)),          // section box, largest single-frame move
    spot: max(live, p => num(p.drift)),                        // reader's spot after each phase
    inner: Math.round(max(live, p => p.maxInner || 0)),        // scroll inside the section, largest single-frame move
    resize: P.resize ? num(P.resize.drift) : '-',
    reload: max(rel, p => num(p.drift)),                       // reader's spot after a reload
    top: max(rel, p => p.topFrames || 0),                      // frames drawn at the top of the page
    jumps: max(rel, p => p.jumps || 0),
    restart: P.restart ? num(P.restart.drift) + '/' + (P.restart.jumps || 0) + 'j' : '-',
    cls: R.cls && R.cls.cls != null ? Math.round(R.cls.cls * 100) / 100 : 'n/a',
  };
};
const A = load(process.argv[2]), B = process.argv[3] ? load(process.argv[3]) : null;
const cols = ['box', 'spot', 'inner', 'resize', 'reload', 'top', 'jumps', 'restart', 'cls'];
console.log(['run'.padEnd(52), ...cols.map(c => c.padStart(B ? 16 : 8))].join(' '));
for (const k of Object.keys(A).sort()) {
  const a = row(A[k]), b = B ? row(B[k]) : null;
  if (!a) continue;
  console.log([k.padEnd(52), ...cols.map(c => (B ? String(b ? b[c] : '?') + ' -> ' + a[c] : String(a[c])).padStart(B ? 16 : 8))].join(' '));
}
