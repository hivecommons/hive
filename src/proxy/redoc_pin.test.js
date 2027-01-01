import { strict as assert } from 'assert';
import { readFileSync, readdirSync, statSync } from 'fs';
import { fileURLToPath } from 'url';
import path from 'path';

// Regression guard for the Redoc supply-chain hardening: every page that loads
// the Redoc bundle from the CDN must pin a specific version and carry a
// Subresource Integrity hash, never the mutable 'latest' tag without SRI. The
// pin is one contract: src/proxy/server.js is the canonical copy, and every
// other copy must carry the same version and hash, so a pin bump that misses a
// copy fails here instead of shipping a stale or unpinned page.
const __dirname = path.dirname(fileURLToPath(import.meta.url));
const repoRoot = path.join(__dirname, '..', '..');

const CANONICAL = 'src/proxy/server.js';
const PINNED_FILES = [
  CANONICAL,
  'dashboard/publish-snapshot.sh',
  'dashboard/publish-snapshot-v2.sh',
  'src/pkg/hub/static/api-docs.html',
];
// dashboard/server.js is the documented-legacy Node dashboard and is
// intentionally out of scope for this gate; it is listed here so the exclusion
// is explicit rather than a silent omission.
const EXCLUDED_FILES = ['dashboard/server.js'];

function redocScripts(rel) {
  const src = readFileSync(path.join(repoRoot, rel), 'utf8');
  assert.ok(
    !/cdn\.redoc\.ly\/redoc\/latest\//.test(src),
    `${rel} must not load Redoc from the mutable 'latest' tag`,
  );
  const scripts = src.match(/<script[^>]*cdn\.redoc\.ly\/redoc\/[^>]*>/g) || [];
  assert.ok(scripts.length > 0, `${rel}: expected a Redoc <script> tag referencing cdn.redoc.ly`);
  return scripts.map((tag) => {
    const version = tag.match(/cdn\.redoc\.ly\/redoc\/(v\d+\.\d+\.\d+)\//);
    assert.ok(version, `${rel}: Redoc script must be pinned to a specific vMAJOR.MINOR.PATCH version`);
    const sri = tag.match(/integrity="(sha(?:256|384|512)-[A-Za-z0-9+/=]+)"/);
    assert.ok(sri, `${rel}: Redoc script must carry a Subresource Integrity hash`);
    assert.ok(/crossorigin=/.test(tag), `${rel}: Redoc script must set crossorigin for SRI to be enforced`);
    return { version: version[1], integrity: sri[1] };
  });
}

const [canonical] = redocScripts(CANONICAL);
for (const rel of PINNED_FILES) {
  for (const pin of redocScripts(rel)) {
    assert.equal(pin.version, canonical.version,
      `${rel}: Redoc version ${pin.version} does not match ${CANONICAL} (${canonical.version})`);
    assert.equal(pin.integrity, canonical.integrity,
      `${rel}: Redoc SRI hash does not match ${CANONICAL}`);
  }
}

// Every tracked file that loads the Redoc bundle must be either gated above or
// explicitly excluded, so a new copy cannot appear outside the contract.
const known = new Set([...PINNED_FILES, ...EXCLUDED_FILES]);
const candidates = ['src/proxy', 'src/pkg/hub/static', 'dashboard'];
function walk(rel, out) {
  for (const name of readdirSync(path.join(repoRoot, rel))) {
    if (name === 'node_modules' || name.startsWith('.')) continue;
    const child = path.posix.join(rel, name);
    const st = statSync(path.join(repoRoot, child));
    if (st.isDirectory()) walk(child, out);
    else if (/\.(js|html|sh)$/.test(name) && !name.endsWith('.test.js')) out.push(child);
  }
  return out;
}
for (const dir of candidates) {
  for (const rel of walk(dir, [])) {
    const src = readFileSync(path.join(repoRoot, rel), 'utf8');
    if (/cdn\.redoc\.ly\/redoc\/[^"']*redoc\.standalone\.js/.test(src)) {
      assert.ok(known.has(rel),
        `${rel} loads the Redoc bundle but is not in PINNED_FILES or EXCLUDED_FILES in redoc_pin.test.js`);
    }
  }
}
console.log('redoc_pin.test.js: OK');
