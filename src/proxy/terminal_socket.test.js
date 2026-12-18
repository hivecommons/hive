// GHSA-4gvf-ww8h-xwq9: in socket mode the proxy must reach ttyd over its
// Unix socket (HIVE_TTYD_TRANSPORT=socket from the entrypoint), strip the
// /terminal prefix, and present no basic-auth credential — the socket's
// 0700 directory is the gate, so the dashboard token no longer travels to
// ttyd at all.
import { createServer, request as httpRequest } from 'http';
import { strict as assert } from 'assert';
import { spawn } from 'child_process';
import { mkdtempSync, rmSync } from 'fs';
import { tmpdir } from 'os';
import { fileURLToPath } from 'url';
import path from 'path';
import crypto from 'crypto';

const __dirname = path.dirname(fileURLToPath(import.meta.url));

const PROXY_PORT = 19091;
const GO_PORT = 19092;
const SOCK_DIR = mkdtempSync(path.join(tmpdir(), 'hive-ttyd-sock-'));
const SOCK_PATH = path.join(SOCK_DIR, 'ttyd.sock');

const children = [];
let seen = null;

// mintAssertion mirrors Go terminalassert.Mint: raw-base64url JSON
// {v,u,r,h,iat,exp}, then '.' then base64url HMAC-SHA256 over that body.
const TERMINAL_KEY = crypto.randomBytes(32).toString('hex');
const HIVE_ID = 'hive-socket-test';
function mintAssertion(username, role) {
  const iat = Math.floor(Date.now() / 1000);
  const body = Buffer.from(JSON.stringify({
    v: 'hive-terminal-v1',
    u: username,
    r: role,
    h: HIVE_ID,
    iat,
    exp: iat + 15 * 60,
  })).toString('base64url');
  const sig = crypto.createHmac('sha256', TERMINAL_KEY).update(body).digest('base64url');
  return `${body}.${sig}`;
}

function startFakeTtydSocket() {
  const server = createServer((req, res) => {
    seen = { url: req.url, authorization: req.headers['authorization'] ?? null };
    res.writeHead(200, { 'Content-Type': 'text/plain' });
    res.end('ttyd-ok');
  });
  return new Promise((resolve) => server.listen(SOCK_PATH, () => resolve(server)));
}

function startProxy(extraEnv = {}) {
  return new Promise((resolve, reject) => {
    const proc = spawn('node', ['server.js'], {
      cwd: __dirname,
      env: {
        ...process.env,
        HIVE_PROXY_PORT: String(PROXY_PORT),
        HIVE_API_PORT: String(GO_PORT),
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

function req(method, reqPath, headers = {}) {
  return new Promise((resolve, reject) => {
    const r = httpRequest(
      { host: '127.0.0.1', port: PROXY_PORT, path: reqPath, method, headers },
      (res) => {
        let body = '';
        res.on('data', (c) => { body += c; });
        res.on('end', () => resolve({ status: res.statusCode, body }));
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
  const ttyd = await startFakeTtydSocket();

  // No dashboard token: the /terminal gate stays off (the Go dashboard's own
  // auth is what a real deployment layers on top), so the request exercises
  // the ttyd proxy path itself.
  let proxy = await startProxy({
    HIVE_TTYD_TRANSPORT: 'socket',
    HIVE_TTYD_SOCKET: SOCK_PATH,
    HIVE_DASHBOARD_TOKEN: '',
  });

  await check('socket mode: GET /terminal/?arg=hive-quality reaches ttyd over the Unix socket with the prefix stripped', async () => {
    const res = await req('GET', '/terminal/?arg=hive-quality');
    assert.equal(res.status, 200, `status ${res.status}`);
    assert.equal(res.body, 'ttyd-ok');
    assert.ok(seen, 'the socket backend saw no request');
    assert.equal(seen.url, '/?arg=hive-quality', `backend saw ${seen.url}`);
  });

  await stopProxy(proxy);

  // A dashboard token must not earn a basic-auth credential in socket mode.
  // The terminal gate is on (DASHBOARD_TOKEN set), so the request carries a
  // minted terminal assertion cookie — the authorized shape a real browser
  // presents.
  proxy = await startProxy({
    HIVE_TTYD_TRANSPORT: 'socket',
    HIVE_TTYD_SOCKET: SOCK_PATH,
    HIVE_DASHBOARD_TOKEN: 'dash-token-not-for-ttyd',
    HIVE_TERMINAL_KEY: TERMINAL_KEY,
    HIVE_ID,
  });

  await check('socket mode: no Authorization is presented to ttyd even with a dashboard token set', async () => {
    const res = await req('GET', '/terminal/token', {
      Cookie: `hive_terminal_assertion=${mintAssertion('owner', 'owner')}`,
    });
    assert.equal(res.status, 200, `status ${res.status}`);
    assert.ok(seen, 'the socket backend saw no request');
    assert.equal(seen.authorization, null, `backend saw Authorization ${seen.authorization}`);
  });

  await stopProxy(proxy);
  ttyd.close();
  rmSync(SOCK_DIR, { recursive: true, force: true });

  const failed = results.filter(([ok]) => !ok).length;
  console.log(`\n=== terminal socket mode: ${results.length - failed} passed, ${failed} failed ===`);
  process.exit(failed ? 1 : 0);
}

main().catch((err) => {
  console.error(err);
  process.exit(1);
});
