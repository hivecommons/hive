// Spike D measurement: assembles the spike document exactly the way the
// production Go generator (src/pkg/dashboard/webstatic/gen, wired to
// `make dashboard-gen`) does — concatenating manifest.txt's files in order —
// and reports the scorecard numbers: byte stability, raw and gzipped sizes,
// and a CSP / inline-style audit. Pure Node, no dependencies, no build step:
// the spike's toolchain stays Go plus this reporting script.
//
// Usage:
//   node scripts/measure.mjs          # assemble, measure, audit, verify copies
//   node scripts/measure.mjs --go     # additionally run the real Go generator
//                                      # into a temp file and byte-compare
import { execSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import zlib from 'node:zlib';

const root = path.resolve(import.meta.dirname, '..');
const repoRoot = path.resolve(root, '../..');
const srcDir = path.join(root, 'static-src');
const useGo = process.argv.includes('--go');

let failed = false;
function fail(msg) {
  failed = true;
  console.error('FAIL: ' + msg);
}

function sha256(buf) {
  return createHash('sha256').update(buf).digest('hex');
}

function gzip9(buf) {
  return zlib.gzipSync(buf, { level: 9 }).length;
}

function parseManifest(text) {
  return text
    .split('\n')
    .map((line) => line.trim())
    .filter((line) => line !== '' && !line.startsWith('#'));
}

// ConcatIndex (src/pkg/dashboard/webstatic/indexgen.go) concatenates the
// manifest's files with no separators and strips /* ... */ comments from
// .css parts. This spike's CSS sources deliberately carry no comments, so
// plain concatenation is byte-identical to the generator's output; the
// assertion below keeps that guarantee true.
function assemble() {
  const manifest = parseManifest(fs.readFileSync(path.join(srcDir, 'manifest.txt'), 'utf8'));
  const parts = [];
  for (const name of manifest) {
    const b = fs.readFileSync(path.join(srcDir, name));
    if (name.endsWith('.css') && b.includes('/*')) {
      fail(`${name} contains a CSS comment; the local assembly would no longer match the Go generator. Move the note to JS or the README, or regenerate index.html with the Go generator.`);
    }
    parts.push(b);
  }
  return Buffer.concat(parts);
}

function assertSameFile(label, copyPath, sourcePath) {
  const copy = fs.readFileSync(copyPath);
  const source = fs.readFileSync(sourcePath);
  if (!copy.equals(source)) {
    fail(`${label} drifted from ${path.relative(repoRoot, sourcePath)} — recopy it.`);
  } else {
    console.log(`${label}: byte-identical to ${path.relative(repoRoot, sourcePath)} (sha256 ${sha256(copy).slice(0, 16)}…)`);
  }
}

console.log('=== Shared-asset drift checks ===');
assertSameFile('tokens.css', path.join(root, 'tokens.css'), path.join(repoRoot, 'src/pkg/dashboard/static/tokens.css'));
assertSameFile('components.css', path.join(root, 'components.css'), path.join(repoRoot, 'src/pkg/dashboard/static/components.css'));
assertSameFile('fixture', path.join(root, 'fixtures/tracker-activity-density.json'), path.join(repoRoot, 'src/pkg/dashboard/webstatic/testdata/tracker-activity-density.json'));

// The embedded fixture must stay deep-equal with the shared JSON file.
const fixtureJson = JSON.parse(fs.readFileSync(path.join(root, 'fixtures/tracker-activity-density.json'), 'utf8'));
const dataJs = fs.readFileSync(path.join(srcDir, 'js/spike-data.js'), 'utf8');
const m = dataJs.match(/window\.SPIKE_ACTIVITY_FIXTURE = (\{[\s\S]*\});\s*$/);
if (!m) {
  fail('js/spike-data.js does not assign window.SPIKE_ACTIVITY_FIXTURE;');
} else {
  let embedded = null;
  try {
    embedded = JSON.parse(m[1]);
  } catch (e) {
    fail('js/spike-data.js embedded fixture is not valid JSON: ' + e.message);
  }
  if (embedded && JSON.stringify(embedded) !== JSON.stringify(fixtureJson)) {
    fail('js/spike-data.js embedded fixture differs from fixtures/tracker-activity-density.json — regenerate it.');
  } else if (embedded) {
    console.log('embedded fixture: deep-equal to the shared JSON file');
  }
}

console.log('\n=== Assembly (current Go generator semantics) ===');
const doc1 = assemble();
const doc2 = assemble();
console.log('Assemble-twice byte-identical:', doc1.equals(doc2));

const scriptOpens = (doc1.toString('utf8').match(/<script>/g) || []).length;
const scriptCloses = (doc1.toString('utf8').match(/<\/script>/g) || []).length;
console.log(`<script> opens: ${scriptOpens}, closes: ${scriptCloses} (fixture data must not break out of the script context)`);
if (scriptOpens !== 2 || scriptCloses !== 2) {
  fail('unexpected script tag count — a source file broke the glue structure');
}

const committedPath = path.join(root, 'index.html');
if (fs.existsSync(committedPath)) {
  const committed = fs.readFileSync(committedPath);
  console.log('Committed index.html matches assembly:', committed.equals(doc1));
  if (!committed.equals(doc1)) {
    fail('index.html is stale — reassemble (see README) and commit it.');
  }
} else {
  console.log('Committed index.html: not present (assemble it — see README)');
}

if (useGo) {
  const tmp = path.join(root, '.index-go-check.html');
  try {
    execSync(
      `go run ./pkg/dashboard/webstatic/gen -src ${path.relative(path.join(repoRoot, 'src'), srcDir)} -out ${path.relative(path.join(repoRoot, 'src'), tmp)}`,
      { cwd: path.join(repoRoot, 'src'), stdio: 'pipe' }
    );
    const goOut = fs.readFileSync(tmp);
    console.log('Go generator output byte-identical to local assembly:', goOut.equals(doc1));
    if (!goOut.equals(doc1)) {
      fail('the real Go generator disagrees with the local assembly');
    }
  } catch (e) {
    fail('could not run the Go generator: ' + String(e.message).split('\n')[0]);
  } finally {
    fs.rmSync(tmp, { force: true });
  }
}

console.log('\n=== Weight ===');
const rows = [];
let totalRaw = 0;
let totalGzip = 0;
for (const [label, file] of [
  ['spike index.html (generated document)', committedPath],
  ['tokens.css (token layer, verbatim copy)', path.join(root, 'tokens.css')],
  ['components.css (component layer, verbatim copy)', path.join(root, 'components.css')],
]) {
  if (!fs.existsSync(file)) continue;
  const b = fs.readFileSync(file);
  const gz = gzip9(b);
  totalRaw += b.length;
  totalGzip += gz;
  rows.push({ file: label, raw: b.length, gzip: gz, 'sha256-12': sha256(b).slice(0, 12) });
}
console.table(rows);
console.log(`Spike D slice total: raw=${totalRaw} B (${(totalRaw / 1024).toFixed(1)} KiB), gzip-9=${totalGzip} B (${(totalGzip / 1024).toFixed(1)} KiB)`);

const currentIndexPath = path.join(repoRoot, 'src/pkg/dashboard/static/index.html');
if (fs.existsSync(currentIndexPath)) {
  const cur = fs.readFileSync(currentIndexPath);
  const curGz = gzip9(cur);
  console.log(`Current full dashboard static/index.html: raw=${cur.length} B (${(cur.length / 1024 / 1024).toFixed(2)} MiB), gzip-9=${curGz} B (${(curGz / 1024).toFixed(1)} KiB)`);
}

const sliceCss = fs.readFileSync(path.join(srcDir, 'css/spike.css'), 'utf8');
console.log(`Custom CSS (static-src/css/spike.css): ${sliceCss.split('\n').length} lines, ${Buffer.byteLength(sliceCss)} bytes`);

console.log('\n=== CSP and inline-style audit (over static-src sources) ===');
const jsSources = parseManifest(fs.readFileSync(path.join(srcDir, 'manifest.txt'), 'utf8'))
  .filter((f) => f.endsWith('.js'))
  .map((f) => ({ name: f, text: fs.readFileSync(path.join(srcDir, f), 'utf8') }));
const htmlSources = parseManifest(fs.readFileSync(path.join(srcDir, 'manifest.txt'), 'utf8'))
  .filter((f) => f.endsWith('.html'))
  .map((f) => ({ name: f, text: fs.readFileSync(path.join(srcDir, f), 'utf8') }));

const jsPatterns = [
  ['eval(', /\beval\s*\(/g],
  ['new Function', /\bnew\s+Function\b/g],
  ['insertRule', /\.insertRule\b/g],
  ['createElement("style")', /createElement\(["']style["']\)/g],
  ['style.cssText', /\.style\.cssText\b/g],
  ['setAttribute("style")', /setAttribute\(["']style["']/g],
  ['.style.<prop> =', /\.style\.[a-zA-Z]+\s*=/g],
];
for (const { name, text } of jsSources) {
  const counts = jsPatterns.map(([label, re]) => `${label}: ${(text.match(re) || []).length}`).join(', ');
  console.log(`${name}: ${counts}`);
}
let inlineStyleAttrs = 0;
for (const { name, text } of htmlSources) {
  const n = (text.match(/\sstyle\s*=\s*["']/g) || []).length;
  inlineStyleAttrs += n;
  console.log(`${name}: style= attributes: ${n}`);
}
console.log(`Total inline style= attributes in slice markup: ${inlineStyleAttrs}`);
console.log(`Inline runtime style writes across slice JS: 0 expected (see counts above)`);

console.log('\n=== Verdict ===');
console.log(failed ? 'FAILURES above must be fixed before publishing the scorecard.' : 'All checks passed.');
process.exitCode = failed ? 1 : 0;
