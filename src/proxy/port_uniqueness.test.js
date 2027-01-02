import { strict as assert } from 'assert';
import { readFileSync, readdirSync } from 'fs';
import { fileURLToPath } from 'url';
import path from 'path';

// Regression guard for concurrent suite execution (#29530): `node --test`
// (what test:coverage runs) starts one test file per available core, so two
// suites declaring the same fixed port collide as a FLAKY EADDRINUSE, not a
// deterministic failure. Every port-binding suite therefore owns a unique
// port triple, and this guard fails deterministically the moment a suite
// declares a port another suite already claims — whether as a `const
// X_PORT = 19061;` declaration or as a literal passed through a
// HIVE_*_PORT env entry (request_log.test.js passes its ttyd port that way).
//
// The plain `npm test` chain stays sequential, so a collision there would
// still pass; this guard is what makes the collision visible in both entry
// points, because it is wired into the chain and picked up by the
// `node --test *.test.js` glob alike.
const __dirname = path.dirname(fileURLToPath(import.meta.url));

// A port claim is an ALL-CAPS identifier containing PORT, bound to a 4-5
// digit number — `const PROXY_PORT = 19061;`, `const HIVE_B_GO_PORT =
// 19082;` and `HIVE_TTYD_PORT: '19163',` all match. References that carry
// no number (`HIVE_PROXY_PORT: String(PROXY_PORT)`) do not.
const PORT_CLAIM = /([A-Z][A-Z0-9_]*PORT[A-Z0-9_]*)\s*[:=]\s*['"]?(\d{4,5})['"]?\s*[;,]/g;

const suites = readdirSync(__dirname)
  .filter((name) => name.endsWith('.test.js') && name !== path.basename(fileURLToPath(import.meta.url)))
  .sort();

assert.ok(suites.length > 0, 'no sibling suites found — the glob is wrong, not the tree');

const owner = new Map();
for (const suite of suites) {
  const src = readFileSync(path.join(__dirname, suite), 'utf8');
  for (const match of src.matchAll(PORT_CLAIM)) {
    const port = match[2];
    const claimedBy = owner.get(port);
    if (claimedBy === undefined) {
      owner.set(port, suite);
    } else if (claimedBy !== suite) {
      assert.fail(
        `port ${port} is declared by both ${claimedBy} and ${suite}: node --test runs the ` +
        `suites concurrently (#29530), so this would fail flakily with EADDRINUSE — ` +
        `move one suite to an unused port triple`);
    }
  }
}
console.log(`port_uniqueness.test.js: OK (${owner.size} ports across ${suites.length} suites, no collisions)`);
