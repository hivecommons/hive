import { execSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import zlib from 'node:zlib';

const root = path.resolve(import.meta.dirname, '..');
const repoRoot = path.resolve(root, '../..');

function walk(dir) {
  const out = [];
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) out.push(...walk(full));
    else out.push(full);
  }
  return out.sort();
}

function sha256(buf) {
  return createHash('sha256').update(buf).digest('hex');
}

function buildTo(outDir) {
  fs.rmSync(outDir, { recursive: true, force: true });
  execSync(`npx vite build --outDir ${outDir}`, { cwd: root, stdio: 'pipe' });
}

const d1 = path.join(root, 'dist-check-1');
const d2 = path.join(root, 'dist-check-2');
buildTo(d1);
buildTo(d2);

const files1 = walk(d1);
const files2 = walk(d2);

let identical = files1.length === files2.length;
const rows = [];
let totalRaw = 0;
let totalGzip = 0;

for (let i = 0; i < files1.length; i++) {
  const rel1 = path.relative(d1, files1[i]);
  const rel2 = path.relative(d2, files2[i]);
  const b1 = fs.readFileSync(files1[i]);
  const b2 = fs.readFileSync(files2[i]);
  const h1 = sha256(b1);
  const h2 = sha256(b2);
  if (rel1 !== rel2 || h1 !== h2) identical = false;
  const gz = zlib.gzipSync(b1, { level: 9 }).length;
  totalRaw += b1.length;
  totalGzip += gz;
  rows.push({ file: rel1, raw: b1.length, gzip: gz, sha256: h1.slice(0, 12) });
}

console.log('=== Build-twice byte stability ===');
console.log('Byte-identical across 2 clean builds:', identical);
console.table(rows);
console.log(`Total raw: ${totalRaw} B (${(totalRaw / 1024).toFixed(1)} KiB)`);
console.log(`Total gzip -9: ${totalGzip} B (${(totalGzip / 1024).toFixed(1)} KiB)`);

const currentIndex = path.join(repoRoot, 'src/pkg/dashboard/static/index.html');
if (fs.existsSync(currentIndex)) {
  const curBuf = fs.readFileSync(currentIndex);
  const curGz = zlib.gzipSync(curBuf, { level: 9 }).length;
  console.log(`\nCurrent dashboard static/index.html: raw=${curBuf.length} B (${(curBuf.length / 1024 / 1024).toFixed(2)} MiB), gzip=${curGz} B (${(curGz / 1024).toFixed(1)} KiB)`);
}

console.log('\n=== CSP & runtime style audit on built bundle ===');
const jsFiles = files1.filter((f) => f.endsWith('.js'));
const patterns = [
  ['eval(', /\beval\s*\(/g],
  ['new Function', /\bnew\s+Function\b/g],
  ['insertRule', /\.insertRule\b/g],
  ['createElement("style")', /createElement\(["']style["']\)/g],
  ['style.cssText', /\.style\.cssText\b/g],
  ['setAttribute("style")', /setAttribute\(["']style["']/g],
  ['.style.<prop> =', /\.style\.[a-zA-Z]+\s*=/g],
];
for (const jf of jsFiles) {
  const text = fs.readFileSync(jf, 'utf8');
  console.log(`File: ${path.relative(d1, jf)}`);
  for (const [label, re] of patterns) {
    const matches = text.match(re);
    console.log(`  ${label}: ${matches ? matches.length : 0}`);
  }
}

const customCss = fs.readFileSync(path.join(root, 'src/style.css'), 'utf8');
console.log(`\nCustom CSS (src/style.css): ${customCss.split('\n').length} lines, ${Buffer.byteLength(customCss)} bytes`);

fs.rmSync(d1, { recursive: true, force: true });
fs.rmSync(d2, { recursive: true, force: true });
