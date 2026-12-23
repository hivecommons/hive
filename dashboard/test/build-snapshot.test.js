'use strict';

// #26014: dashboard/build-snapshot.mjs is production code — the v2 dashboard's
// read-only /snapshot pages are built at runtime by shelling out to it (see
// builderScript in src/pkg/dashboard/api_snapshot.go; the Dockerfile ships the
// dashboard/ tree at /opt/hive/dashboard/) — yet nothing executed the real
// script: the Go tests replace runSnapshotBuilder with a fake
// (snapshot_prod_test.go) and only cover the warn branch for a missing node or
// script. These tests run the actual builder as a child process against a stub
// dashboard API (node:http), covering argument parsing, the auth-header
// choice, fetch timeout/fallback behaviour and the HTML rewriting/inlining.
// npm test runs node --test 'test/**/*.test.js', so the server-tests job in
// dashboard-lint.yml picks this suite up with no workflow change.

const { test } = require('node:test');
const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const http = require('node:http');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const vm = require('node:vm');

const BUILDER = path.join(__dirname, '..', 'build-snapshot.mjs');

// Every endpoint the builder fetches (fetchJson calls in main()). Asserting
// the exact set catches both a dropped and a newly added endpoint.
const EXPECTED_ENDPOINTS = new Set([
  '/api/status', '/api/history', '/api/trends?range=week', '/api/timeline',
  '/api/config', '/api/version', '/api/nous/status', '/api/nous/ledger',
  '/api/nous/principles', '/api/knowledge/stats', '/api/knowledge',
  '/api/contributors', '/api/leaderboard', '/api/audit', '/api/health/deep',
]);

const STUB_STATUS = { projectName: 'SnapTest', primaryRepo: 'hivecommons/snaptest' };

function stubPayload(pathname) {
  switch (pathname) {
    case '/api/status': return STUB_STATUS;
    case '/api/history': return [{ ts: '2026-01-01T00:00:00.000Z', agents: 1 }];
    case '/api/trends': return { evals: [] };
    case '/api/config': return STUB_STATUS;
    case '/api/version': return { short: 'deadbee', dirty: false, behind: 0 };
    case '/api/leaderboard': return { leaderboard: [] };
    case '/api/knowledge': return { facts: [] };
    case '/api/audit': return { entries: [] };
    default: return {};
  }
}

// A stub dashboard API. `overrides` maps a pathname (query stripped) to
// { status, body } to simulate error payloads and non-JSON bodies.
function startStub(overrides = {}) {
  const seen = [];
  const server = http.createServer((req, res) => {
    const pathname = req.url.split('?')[0];
    seen.push({ path: req.url, headers: req.headers });
    const override = overrides[pathname];
    if (override) {
      res.writeHead(override.status || 200, { 'Content-Type': override.contentType || 'text/plain' });
      res.end(override.body);
      return;
    }
    res.writeHead(200, { 'Content-Type': 'application/json' });
    res.end(JSON.stringify(stubPayload(pathname)));
  });
  return new Promise((resolve) => {
    server.listen(0, '127.0.0.1', () => {
      resolve({ server, seen, url: `http://127.0.0.1:${server.address().port}` });
    });
  });
}

function closeStub(server) {
  server.closeAllConnections();
  server.close();
}

// Run the builder as a child process, as production does (runSnapshotBuilder in
// api_snapshot.go). Async spawn, NOT spawnSync: the stub API lives in this
// process, and a synchronous wait would block the event loop that has to
// answer the builder's fetches — the build would deadlock until every fetch
// hit its timeout.
function runBuilder(args, { env = {}, cwd } = {}) {
  return new Promise((resolve, reject) => {
    const child = spawn(process.execPath, [BUILDER, ...args], {
      cwd,
      env: { ...process.env, ...env },
      stdio: ['ignore', 'pipe', 'pipe'],
    });
    let stdout = '';
    let stderr = '';
    child.stdout.on('data', (d) => { stdout += d; });
    child.stderr.on('data', (d) => { stderr += d; });
    const timer = setTimeout(() => child.kill('SIGKILL'), 60_000);
    child.on('error', (err) => { clearTimeout(timer); reject(err); });
    child.on('close', (code, signal) => {
      clearTimeout(timer);
      resolve({ status: code, signal, stdout, stderr });
    });
  });
}

function tmpDir(t) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'hive-snapshot-test-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  return dir;
}

// The baked main <script> block, the exact bytes a browser would parse. A
// non-JSON payload interpolated raw here is a parse-time SyntaxError that
// blanks the whole page (see the comment on fetchJson in build-snapshot.mjs),
// so every test that produces a snapshot also asserts this block compiles.
function bakedScript(out) {
  const start = out.lastIndexOf('<script>');
  const end = out.lastIndexOf('</script>');
  assert.ok(start >= 0 && end > start, 'output has a baked <script> block');
  return out.slice(start + '<script>'.length, end);
}

// Minimal stand-in for the dashboard page shape the builder splits apart:
// a <style> block, a <body>, a small pre-apply script and a main script whose
// connect() body and trailing init calls must be stripped from the snapshot.
const FIXTURE_HTML = [
  '<!DOCTYPE html>',
  '<html>',
  '<head>',
  '<meta charset="utf-8">',
  '<title>Snapshot builder test fixture</title>',
  '<style>',
  '  body { font-family: sans-serif; }',
  '</style>',
  '</head>',
  '<body>',
  '  <div id="project-name"></div>',
  '  <div class="connection">live-only UI</div>',
  '  <script>',
  '    // Layout pre-apply script: must survive into the snapshot body.',
  '    window.__preapply = true;',
  '  </script>',
  '  <script>',
  '    function render(s) { window.__rendered = s; }',
  '    function renderNous() {}',
  '    function renderKnowledge() {}',
  '    function renderContributorFilters() {}',
  '    function renderContributors() {}',
  '    function renderLeaderboard() {}',
  '    function renderAuditTable() {}',
  '    function connect() {',
  '      connectBodyMustBeStripped();',
  '    }',
  '    function checkGhAuth() {}',
  '    connect();',
  '    checkGHAuth();',
  '  </script>',
  '</body>',
  '</html>',
  '',
].join('\n');

test('builds a classic snapshot from the real dashboard index.html with live data inlined', async (t) => {
  const { server, seen, url } = await startStub();
  t.after(() => closeStub(server));
  const dir = tmpDir(t);
  const outPath = path.join(dir, 'snapshot.html');

  const res = await runBuilder([url, outPath]);
  assert.equal(res.status, 0, `builder exited ${res.status}\nstdout: ${res.stdout}\nstderr: ${res.stderr}`);

  // Every endpoint the builder knows about was fetched from the stub.
  assert.deepEqual(new Set(seen.map((r) => r.path)), EXPECTED_ENDPOINTS);

  const out = fs.readFileSync(outPath, 'utf8');
  // The split must not regress into the stylesheet (a CSS comment mentioning
  // <body> once made the split land mid-stylesheet and dump CSS as page text):
  // the style block has to be closed before the body opens.
  assert.ok(out.indexOf('<body>') > out.lastIndexOf('</style>'), 'all CSS is closed before <body>');
  assert.ok(out.includes('function connect() {} // neutralized for snapshot'), 'connect() is neutralized');
  assert.ok(!out.includes('connect();'), 'the live init call is stripped');
  assert.ok(out.includes(`var _snapStatus = ${JSON.stringify(STUB_STATUS)};`), 'live status is baked in');
  assert.ok(out.includes('render(_snapStatus);'), 'baked status is rendered');
  assert.ok(out.includes('applyLayout(\'classic\');'), 'default mode is classic');
  assert.ok(out.includes('<meta http-equiv="refresh" content="300">'), 'auto-refresh meta is added');
  assert.ok(out.includes('class="snapshot-banner"'), 'read-only banner is added');
  assert.ok(out.includes('#1a1f2e'), 'classic banner palette is used');
  assert.doesNotThrow(() => new vm.Script(bakedScript(out)), 'baked script parses');
  assert.match(res.stdout, /classic snapshot written to/, 'reports the written snapshot');
});

test('parses --mode/--base-path/--html without eating the positional URL and output file', async (t) => {
  const { server, seen, url } = await startStub();
  t.after(() => closeStub(server));
  const dir = tmpDir(t);
  const fixture = path.join(dir, 'fixture.html');
  const outPath = path.join(dir, 'out.html');
  fs.writeFileSync(fixture, FIXTURE_HTML, 'utf8');

  // If the flag-value filtering broke, 'light' or '/snap' would become
  // positional[0] (the dashboard URL), the stub would get no requests and the
  // fixture path would shift into the output slot.
  const res = await runBuilder(['--mode', 'light', '--base-path', '/snap', '--html', fixture, url, outPath]);
  assert.equal(res.status, 0, `builder exited ${res.status}\nstdout: ${res.stdout}\nstderr: ${res.stderr}`);
  assert.deepEqual(new Set(seen.map((r) => r.path)), EXPECTED_ENDPOINTS);

  const out = fs.readFileSync(outPath, 'utf8');
  assert.ok(out.includes('applyLayout(\'light\');'), 'light mode is applied');
  assert.ok(out.includes('#f0f4ff'), 'light banner palette is used');
  assert.ok(out.includes('href="/snap/classic"'), 'mode-switch link uses the base path');
  assert.ok(out.includes('\'/snap/leaderboard\''), 'leaderboard link rewrite uses the base path');
  assert.ok(out.includes('\'/snap/api-docs\''), 'api-docs link rewrite uses the base path');
  // HTML rewriting: the fixture page is split and reassembled correctly.
  assert.ok(out.includes('font-family: sans-serif'), 'original styles are kept');
  assert.ok(out.includes('window.__preapply = true;'), 'the pre-apply script survives in the body');
  assert.ok(out.includes('function connect() {} // neutralized for snapshot'), 'connect() is neutralized');
  assert.ok(!out.includes('connectBodyMustBeStripped'), 'the live connect() body is dropped');
  assert.ok(!out.includes('connect();'), 'the live init call is stripped');
  assert.ok(!out.includes('checkGHAuth();'), 'the live auth probe call is stripped');
  assert.ok(out.includes('.connection { display: none !important; }'), 'interactive UI is hidden');
  assert.ok(out.includes(`var _snapStatus = ${JSON.stringify(STUB_STATUS)};`), 'live status is baked in');
  assert.doesNotThrow(() => new vm.Script(bakedScript(out)), 'baked script parses');
  assert.match(res.stdout, /mode: light/, 'reports the requested mode');
});

test('uses HIVE_DASHBOARD_URL when no positional URL is given', async (t) => {
  const { server, seen, url } = await startStub();
  t.after(() => closeStub(server));
  const dir = tmpDir(t);

  // No positionals at all: the URL comes from the environment and the output
  // file defaults to snapshot.html relative to the child's cwd (a single
  // positional would be read as the dashboard URL and shadow the env var).
  const res = await runBuilder([], { env: { HIVE_DASHBOARD_URL: url }, cwd: dir });
  assert.equal(res.status, 0, `builder exited ${res.status}\nstdout: ${res.stdout}\nstderr: ${res.stderr}`);
  assert.equal(seen.length, EXPECTED_ENDPOINTS.size);

  const out = fs.readFileSync(path.join(dir, 'snapshot.html'), 'utf8');
  assert.ok(out.includes(`var _snapStatus = ${JSON.stringify(STUB_STATUS)};`), 'live status is baked in');
});

test('authenticates with X-Hive-Internal and Bearer when DASHBOARD_AUTH_TOKEN is set', async (t) => {
  const { server, seen, url } = await startStub();
  t.after(() => closeStub(server));
  const dir = tmpDir(t);
  const outPath = path.join(dir, 'snapshot.html');

  const res = await runBuilder([url, outPath], { env: { DASHBOARD_AUTH_TOKEN: 'tok-123' } });
  assert.equal(res.status, 0, `builder exited ${res.status}\nstdout: ${res.stdout}\nstderr: ${res.stderr}`);

  const statusReq = seen.find((r) => r.path === '/api/status');
  assert.ok(statusReq, '/api/status was fetched');
  // The trusted server-to-server header the dashboard auth middleware honours
  // in direct-route mode, plus the Bearer fallback for older servers.
  assert.equal(statusReq.headers['x-hive-internal'], 'tok-123');
  assert.equal(statusReq.headers['authorization'], 'Bearer tok-123');
  // The token is used only as a request header, never baked into the page.
  const out = fs.readFileSync(outPath, 'utf8');
  assert.ok(!out.includes('tok-123'), 'the auth token never reaches the snapshot HTML');
});

test('sends no auth headers without a token', async (t) => {
  const { server, seen, url } = await startStub();
  t.after(() => closeStub(server));
  const dir = tmpDir(t);

  const res = await runBuilder([url, path.join(dir, 'snapshot.html')], { env: { DASHBOARD_AUTH_TOKEN: '' } });
  assert.equal(res.status, 0, `builder exited ${res.status}\nstdout: ${res.stdout}\nstderr: ${res.stderr}`);

  const statusReq = seen.find((r) => r.path === '/api/status');
  assert.ok(statusReq, '/api/status was fetched');
  assert.equal(statusReq.headers['x-hive-internal'], undefined);
  assert.equal(statusReq.headers['authorization'], undefined);
});

test('falls back to a safe JSON literal when an endpoint answers non-JSON', async (t) => {
  // /api/audit answers a privilege-gated 403 with a plaintext body; baked raw
  // it would be a parse-time SyntaxError that blanks the entire page.
  const { server, url } = await startStub({
    '/api/audit': { status: 403, body: 'insufficient access' },
  });
  t.after(() => closeStub(server));
  const dir = tmpDir(t);
  const outPath = path.join(dir, 'snapshot.html');

  const res = await runBuilder([url, outPath]);
  assert.equal(res.status, 0, `builder exited ${res.status}\nstdout: ${res.stdout}\nstderr: ${res.stderr}`);

  const out = fs.readFileSync(outPath, 'utf8');
  assert.ok(out.includes('var _snapAudit = {"entries":[]};'), 'the audit fallback literal is baked in');
  assert.ok(!out.includes('insufficient access'), 'the non-JSON body never reaches the snapshot');
  assert.doesNotThrow(() => new vm.Script(bakedScript(out)), 'baked script parses');
  assert.match(res.stderr, /\/api\/audit returned non-JSON \(status 403\)/, 'warns about the non-JSON body');
});

test('bakes the public file_locks wording, never the raw lock error text (#26437)', async (t) => {
  const rawError = 'b.lock could not be replaced: rename /data/hive/state/b.lock.takeover /data/hive/state/b.lock: permission denied';
  const status = {
    projectName: 'SnapTest',
    note: '</script><b>',
    deepHealth: {
      status: 'warning',
      checks: [
        { name: 'ready', status: 'pass' },
        { name: 'file_locks', status: 'warn', detail: rawError },
      ],
    },
  };
  const publicHealth = { checks: { file_locks: { status: 'warn', detail: 'b.lock could not be replaced: replace_failed', locks: [] } } };
  const { server, url } = await startStub({
    '/api/status': { body: JSON.stringify(status), contentType: 'application/json' },
    '/api/health/deep': { body: JSON.stringify(publicHealth), contentType: 'application/json' },
  });
  t.after(() => closeStub(server));
  const dir = tmpDir(t);
  const outPath = path.join(dir, 'snapshot.html');

  const res = await runBuilder([url, outPath]);
  assert.equal(res.status, 0, `builder exited ${res.status}\nstdout: ${res.stdout}\nstderr: ${res.stderr}`);

  const out = fs.readFileSync(outPath, 'utf8');
  assert.ok(!out.includes('/data/hive'), 'no lock path reaches the snapshot');
  assert.ok(!out.includes('permission denied'), 'no raw lock error text reaches the snapshot');
  assert.ok(out.includes('b.lock could not be replaced: replace_failed'), 'the public wording is baked in');
  assert.ok(!out.includes('</script><b>'), 'a re-encoded status cannot close the inline script');
  assert.doesNotThrow(() => new vm.Script(bakedScript(out)), 'baked script parses');
});

test('bakes the file_locks check without a detail when the public check is absent', async (t) => {
  const status = {
    projectName: 'SnapTest',
    deepHealth: { checks: [{ name: 'file_locks', status: 'warn', detail: 'x.lock could not be replaced: open /data/hive/x.lock: denied' }] },
  };
  const { server, url } = await startStub({
    '/api/status': { body: JSON.stringify(status), contentType: 'application/json' },
  });
  t.after(() => closeStub(server));
  const dir = tmpDir(t);
  const outPath = path.join(dir, 'snapshot.html');

  const res = await runBuilder([url, outPath]);
  assert.equal(res.status, 0, `builder exited ${res.status}\nstdout: ${res.stdout}\nstderr: ${res.stderr}`);

  const out = fs.readFileSync(outPath, 'utf8');
  assert.ok(!out.includes('/data/hive'), 'no lock path reaches the snapshot');
  assert.ok(out.includes('{"name":"file_locks","status":"warn"}'), 'the check is kept without its detail');
});

test('warns when /api/status answers an error payload', async (t) => {
  const { server, url } = await startStub({
    '/api/status': { status: 401, body: '{"error":"unauthorized"}', contentType: 'application/json' },
  });
  t.after(() => closeStub(server));
  const dir = tmpDir(t);
  const outPath = path.join(dir, 'snapshot.html');

  const res = await runBuilder([url, outPath]);
  assert.equal(res.status, 0, `builder exited ${res.status}\nstdout: ${res.stdout}\nstderr: ${res.stderr}`);

  const out = fs.readFileSync(outPath, 'utf8');
  assert.ok(out.includes('var _snapStatus = {"error":"unauthorized"};'), 'the error payload is baked in');
  assert.ok(out.includes('render(_snapStatus);'), 'baked status is rendered');
  assert.match(res.stderr, /error payload \(unauthorized\)/, 'warns about the error payload');
  assert.doesNotThrow(() => new vm.Script(bakedScript(out)), 'baked script parses');
});

test('still produces a snapshot when the dashboard API is unreachable', async (t) => {
  const dir = tmpDir(t);
  const outPath = path.join(dir, 'snapshot.html');

  // An ephemeral port whose listener has just been closed: nothing can be
  // listening there, so the builder's fetches are refused outright.
  const gone = http.createServer(() => {});
  await new Promise((resolve) => gone.listen(0, '127.0.0.1', resolve));
  const goneUrl = `http://127.0.0.1:${gone.address().port}`;
  await new Promise((resolve) => gone.close(resolve));

  const res = await runBuilder([goneUrl, outPath]);
  assert.equal(res.status, 0, `builder exited ${res.status}\nstdout: ${res.stdout}\nstderr: ${res.stderr}`);

  const out = fs.readFileSync(outPath, 'utf8');
  assert.ok(out.includes('var _snapStatus = {};'), 'the status fallback is baked in');
  assert.ok(out.includes('historyData = [];'), 'the history fallback is baked in');
  assert.ok(out.includes('render(_snapStatus);'), 'baked status is rendered');
  assert.doesNotThrow(() => new vm.Script(bakedScript(out)), 'baked script parses');
});

test('aborts a hung fetch at the timeout and falls back', async (t) => {
  // The builder's fetch timeout is 10s in production; the
  // HIVE_SNAPSHOT_FETCH_TIMEOUT_MS seam shrinks it so the abort path is
  // testable without a 10s wall-clock wait.
  const server = http.createServer(() => { /* accept and never respond */ });
  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve));
  t.after(() => closeStub(server));
  const dir = tmpDir(t);
  const outPath = path.join(dir, 'snapshot.html');
  const url = `http://127.0.0.1:${server.address().port}`;

  const started = Date.now();
  const res = await runBuilder([url, outPath], { env: { HIVE_SNAPSHOT_FETCH_TIMEOUT_MS: '200' } });
  const elapsed = Date.now() - started;
  assert.equal(res.status, 0, `builder exited ${res.status}\nstdout: ${res.stdout}\nstderr: ${res.stderr}`);
  assert.ok(elapsed < 5_000, `build finished in ${elapsed}ms, not the 10s production timeout`);

  const out = fs.readFileSync(outPath, 'utf8');
  assert.ok(out.includes('var _snapStatus = {};'), 'the aborted fetch fell back to a safe literal');
  assert.ok(out.includes('render(_snapStatus);'), 'baked status is rendered');
  assert.doesNotThrow(() => new vm.Script(bakedScript(out)), 'baked script parses');
});
