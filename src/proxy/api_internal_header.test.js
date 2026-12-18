// Issue #7695 — X-Hive-Internal must be injected ONLY for requests that
// actually authenticated with the shared dashboard token, for EVERY method.
//
// The Go API grants a request carrying X-Hive-Internal == HIVE_DASHBOARD_TOKEN
// verified-OWNER trust (pkg/dashboard/server.go authenticate()), on the stated
// assumption that "the local gateway authenticates the browser with the same
// token, strips client identity headers, then injects X-Hive-Internal". This
// proxy used to hold up that assumption only for mutating methods: the auth
// gate skipped GET/HEAD, while the proxyReq hook injected the header on every
// request. Every anonymous GET to /api/* therefore executed on the Go side as
// a verified owner — including GET /api/config/download, which returns the raw
// hive.yaml (secrets) verbatim.
//
// These checks pin the fixed contract:
//   1. anonymous GET  → forwarded WITHOUT X-Hive-Internal (Go fails closed)
//   2. bearer GET     → forwarded WITH X-Hive-Internal
//   3. bearer POST    → forwarded WITH X-Hive-Internal (unchanged)
//   4. anonymous POST → 401 at the proxy (unchanged)
//   5. a client-forged X-Hive-Internal never reaches the Go API
//   6. hosted mode (no token): header absent, reads still pass through
//   7. the task MCP and the public knowledge MCP, whose callers the Go API
//      authenticates itself, are forwarded WITHOUT X-Hive-Internal instead of
//      being answered 401 here; their sibling paths are still refused

import { createServer, request as httpRequest } from 'http';
import { strict as assert } from 'assert';
import { spawn } from 'child_process';
import { fileURLToPath } from 'url';
import path from 'path';

const __dirname = path.dirname(fileURLToPath(import.meta.url));

const PROXY_PORT = 19071;
const GO_PORT = 19072;
const TTYD_PORT = 19073;
const TOKEN = 'internal-header-test-token';

let goServer = null;
const children = [];

// Echoes back the trust-material headers the Go API would have seen.
function startMockGoApi() {
  const server = createServer((req, res) => {
    res.writeHead(200, { 'Content-Type': 'application/json' });
    res.end(JSON.stringify({
      url: req.url,
      authorization: req.headers['authorization'] ?? null,
      internal: req.headers['x-hive-internal'] ?? null,
      user: req.headers['x-hive-user'] ?? null,
      role: req.headers['x-hive-role'] ?? null,
    }));
  });
  return new Promise(resolve => server.listen(GO_PORT, () => resolve(server)));
}

function startProxy(extraEnv = {}) {
  return new Promise((resolve, reject) => {
    const proc = spawn('node', ['server.js'], {
      cwd: __dirname,
      env: {
        ...process.env,
        HIVE_PROXY_PORT: String(PROXY_PORT),
        HIVE_API_PORT: String(GO_PORT),
        HIVE_TTYD_PORT: String(TTYD_PORT),
        HIVE_DASHBOARD_TOKEN: '',
        HIVE_STATIC_DIR: __dirname,
        NODE_ENV: 'test',
        ...extraEnv,
      },
      stdio: ['ignore', 'pipe', 'pipe'],
    });
    children.push(proc);
    let started = false;
    proc.stdout.on('data', (d) => {
      if (!started && d.toString().includes('hive-proxy')) {
        started = true;
        resolve(proc);
      }
    });
    proc.stderr.on('data', (d) => { if (!started) console.error('proxy stderr:', d.toString()); });
    proc.on('error', reject);
    setTimeout(() => { if (!started) reject(new Error('proxy start timeout')); }, 10000);
  });
}

function stopProxy(proc) {
  return new Promise((resolve) => {
    if (!proc || proc.exitCode !== null) return resolve();
    proc.on('exit', () => resolve());
    proc.kill('SIGKILL');
  });
}

function req(method, path, headers = {}) {
  return new Promise((resolve, reject) => {
    const r = httpRequest(
      { host: '127.0.0.1', port: PROXY_PORT, path, method, headers },
      (res) => {
        let body = '';
        res.on('data', (c) => { body += c; });
        res.on('end', () => resolve({ status: res.statusCode, headers: res.headers, body }));
      },
    );
    r.on('error', reject);
    r.end();
  });
}

const results = [];
async function check(name, fn) {
  try {
    await fn();
    results.push([true, name]);
    console.log(`  PASS  ${name}`);
  } catch (err) {
    results.push([false, name]);
    console.error(`  FAIL  ${name}: ${err.message}`);
  }
}

async function main() {
  goServer = await startMockGoApi();

  // ── token-secured self-hosted mode ──────────────────────────────────────
  let proxy = await startProxy({ HIVE_DASHBOARD_TOKEN: TOKEN });

  await check('anonymous GET /api/* is forwarded WITHOUT X-Hive-Internal (#7695)', async () => {
    const res = await req('GET', '/api/config/download');
    assert.equal(res.status, 200); // the mock Go API always answers; trust is in the headers
    const seen = JSON.parse(res.body);
    assert.equal(seen.internal, null,
      'unauthenticated read must carry no owner-equivalent trust material');
  });

  await check('client-forged X-Hive-Internal / identity headers never reach the Go API', async () => {
    const res = await req('GET', '/api/status', {
      'X-Hive-Internal': TOKEN,
      'X-Hive-User': 'attacker',
      'X-Hive-Role': 'owner',
    });
    const seen = JSON.parse(res.body);
    assert.equal(seen.internal, null);
    assert.equal(seen.user, null);
    assert.equal(seen.role, null);
  });

  await check('bearer-authenticated GET is forwarded WITH X-Hive-Internal', async () => {
    const res = await req('GET', '/api/config/download', { Authorization: `Bearer ${TOKEN}` });
    const seen = JSON.parse(res.body);
    assert.equal(seen.internal, TOKEN);
  });

  await check('wrong bearer on GET is forwarded WITHOUT X-Hive-Internal', async () => {
    const res = await req('GET', '/api/status', { Authorization: 'Bearer wrong-token' });
    const seen = JSON.parse(res.body);
    assert.equal(seen.internal, null);
  });

  await check('bearer-authenticated POST is forwarded WITH X-Hive-Internal (unchanged)', async () => {
    const res = await req('POST', '/api/pause', { Authorization: `Bearer ${TOKEN}` });
    assert.equal(res.status, 200);
    const seen = JSON.parse(res.body);
    assert.equal(seen.internal, TOKEN);
  });

  await check('anonymous POST is still 401 at the proxy (unchanged)', async () => {
    const res = await req('POST', '/api/pause');
    assert.equal(res.status, 401);
  });

  await check('public POST /api/contribute/register still bypasses the token gate', async () => {
    const res = await req('POST', '/api/contribute/register');
    assert.equal(res.status, 200);
    const seen = JSON.parse(res.body);
    // It is admitted without a credential, so it must carry no trust material.
    assert.equal(seen.internal, null);
  });

  await check('public POST /api/contribute/reissue-token bypasses the token gate (#10007)', async () => {
    // reissueContributorToken authenticates with the caller's GitHub token
    // (Authorization: token <pat>), not the shared dashboard token, so the
    // proxy must let it through to the Go handler rather than 401ing first.
    const res = await req('POST', '/api/contribute/reissue-token', { Authorization: 'token ghp_example' });
    assert.equal(res.status, 200);
    const seen = JSON.parse(res.body);
    // It bypasses the dashboard-token gate, so it must carry no X-Hive-Internal
    // trust material — the Go API still verifies the GitHub token itself.
    assert.equal(seen.internal, null);
  });

  for (const p of ['/api/gh-user-auth/start', '/api/gh-user-auth/poll']) {
    await check(`unauthenticated POST ${p} is forwarded WITHOUT X-Hive-Internal`, async () => {
      const res = await req('POST', p);
      assert.equal(res.status, 200);
      assert.equal(JSON.parse(res.body).internal, null);
    });
  }

  await check('POST /api/gh-user-auth/startx is still 401 (exact match, not prefix)', async () => {
    const res = await req('POST', '/api/gh-user-auth/startx');
    assert.equal(res.status, 401);
  });

  await check('POST to another unauthenticated route is still 401', async () => {
    const res = await req('POST', '/api/gh-user-auth/other');
    assert.equal(res.status, 401);
  });

  await check('POST with a hive_session cookie is forwarded WITHOUT X-Hive-Internal', async () => {
    const res = await req('POST', '/api/pause', { Cookie: 'hive_session=abc123' });
    assert.equal(res.status, 200);
    assert.equal(JSON.parse(res.body).internal, null);
  });

  // ── MCP endpoints the Go API authenticates itself ───────────────────────
  // Their callers do not hold the dashboard token: the task MCP verifies a
  // per-launch token (?token=) or a lease bearer, and the public knowledge MCP
  // is anonymous while the owner's switch is on. The mock Go API answers 200
  // to whatever reaches it, so a 401 or 405 below was produced by the proxy.
  const LEASE_TOKEN = 'hive_mcp_v1.test-payload.test-signature';

  await check('task MCP POST with a ?token= launch token is forwarded WITHOUT X-Hive-Internal', async () => {
    const res = await req('POST', `/api/contribute/mcp?task_id=t&repo=o%2Fr&number=7&token=${LEASE_TOKEN}`);
    assert.equal(res.status, 200);
    const seen = JSON.parse(res.body);
    assert.equal(seen.internal, null);
    // The Go handler reads the token and the task scope from the query string.
    const forwarded = new URL(seen.url, 'http://go.test');
    assert.equal(forwarded.pathname, '/api/contribute/mcp');
    assert.equal(forwarded.searchParams.get('token'), LEASE_TOKEN);
    assert.equal(forwarded.searchParams.get('repo'), 'o/r');
  });

  await check('task MCP POST with a lease bearer is forwarded WITHOUT X-Hive-Internal', async () => {
    const res = await req('POST', '/api/contribute/mcp', { Authorization: `Bearer ${LEASE_TOKEN}` });
    assert.equal(res.status, 200);
    const seen = JSON.parse(res.body);
    assert.equal(seen.internal, null);
    // The Go handler verifies the bearer, so it must arrive untouched.
    assert.equal(seen.authorization, `Bearer ${LEASE_TOKEN}`);
  });

  await check('the dashboard token in a task MCP ?token= never earns X-Hive-Internal', async () => {
    // Only the Authorization header can mark a request as gateway-authenticated;
    // the Go handler refuses a dashboard token sent in the query string itself.
    const res = await req('POST', `/api/contribute/mcp?token=${TOKEN}`);
    assert.equal(res.status, 200);
    assert.equal(JSON.parse(res.body).internal, null);
  });

  for (const p of ['/api/contribute/mcpx', '/api/contribute/mcp/', '/api/contribute/mcp/extra']) {
    await check(`anonymous POST ${p} is still 401 (exact match, not prefix)`, async () => {
      const res = await req('POST', p);
      assert.equal(res.status, 401);
    });
  }

  await check('signed GitHub webhook POST is forwarded with no trust headers', async () => {
    // The Go handler verifies X-Hub-Signature-256 itself.
    const res = await req('POST', '/api/webhook/github', { 'X-Hub-Signature-256': 'sha256=00' });
    assert.equal(res.status, 200);
    const seen = JSON.parse(res.body);
    assert.equal(seen.url, '/api/webhook/github');
    assert.equal(seen.internal, null);
    assert.equal(seen.user, null);
    assert.equal(seen.role, null);
  });

  await check('anonymous POST /api/webhook/github/extra is still 401 (exact match)', async () => {
    const res = await req('POST', '/api/webhook/github/extra');
    assert.equal(res.status, 401);
  });

  await check('signed GitHub mention webhook POST is forwarded with no trust headers', async () => {
    // pkg/mention verifies X-Hub-Signature-256 itself (hivecommons/hive#21458).
    const res = await req('POST', '/api/github/mentions/webhook', {
      'X-Hub-Signature-256': 'sha256=00',
      'X-Hive-Internal': TOKEN,
      'X-Hive-User': 'attacker',
      'X-Hive-Role': 'owner',
    });
    assert.equal(res.status, 200);
    const seen = JSON.parse(res.body);
    assert.equal(seen.url, '/api/github/mentions/webhook');
    assert.equal(seen.internal, null);
    assert.equal(seen.user, null);
    assert.equal(seen.role, null);
  });

  await check('anonymous POST /api/github/mentions/webhook/extra is still 401 (exact match)', async () => {
    const res = await req('POST', '/api/github/mentions/webhook/extra');
    assert.equal(res.status, 401);
  });

  await check('anonymous POST /mcp/knowledge is forwarded with no trust headers', async () => {
    const res = await req('POST', '/mcp/knowledge');
    assert.equal(res.status, 200);
    const seen = JSON.parse(res.body);
    assert.equal(seen.url, '/mcp/knowledge');
    assert.equal(seen.internal, null);
    assert.equal(seen.user, null);
    assert.equal(seen.role, null);
  });

  await check('client-forged trust headers on POST /mcp/knowledge never reach the Go API', async () => {
    const res = await req('POST', '/mcp/knowledge', {
      'X-Hive-Internal': TOKEN,
      'X-Hive-User': 'attacker',
      'X-Hive-Role': 'owner',
    });
    assert.equal(res.status, 200);
    const seen = JSON.parse(res.body);
    assert.equal(seen.internal, null);
    assert.equal(seen.user, null);
    assert.equal(seen.role, null);
  });

  await check('POST /mcp/knowledge with the dashboard token still gets no X-Hive-Internal', async () => {
    // The endpoint is public: the proxy vouches for nobody on it.
    const res = await req('POST', '/mcp/knowledge', { Authorization: `Bearer ${TOKEN}` });
    assert.equal(res.status, 200);
    assert.equal(JSON.parse(res.body).internal, null);
  });

  for (const method of ['GET', 'PUT', 'DELETE']) {
    await check(`${method} /mcp/knowledge is answered 405 with Allow: POST, not forwarded`, async () => {
      const res = await req(method, '/mcp/knowledge');
      assert.equal(res.status, 405);
      assert.equal(res.headers.allow, 'POST');
    });
  }

  for (const p of ['/mcp/knowledgex', '/mcp/knowledge/', '/mcp/knowledge/extra', '/mcp/other']) {
    await check(`anonymous POST ${p} is still 401 (exact match, not prefix)`, async () => {
      const res = await req('POST', p);
      assert.equal(res.status, 401);
    });
  }

  await stopProxy(proxy);

  // ── hosted mode: no shared token exists at all ──────────────────────────
  proxy = await startProxy({ HIVE_SESSION_KEY: 'hosted-session-key' });

  await check('hosted mode: GET passes through with no X-Hive-Internal', async () => {
    const res = await req('GET', '/api/status');
    assert.equal(res.status, 200);
    const seen = JSON.parse(res.body);
    assert.equal(seen.internal, null);
  });

  await stopProxy(proxy);

  const failed = results.filter(([ok]) => !ok).length;
  console.log(`\n${results.length - failed}/${results.length} checks passed`);
  process.exit(failed ? 1 : 0);
}

main().catch((err) => {
  console.error(err);
  process.exit(1);
}).finally(() => {
  for (const c of children) { try { c.kill('SIGKILL'); } catch { /* ignore */ } }
  if (goServer) goServer.close();
});
