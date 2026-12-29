'use strict';

const { describe, it, before, after } = require('node:test');
const assert = require('node:assert/strict');
const http = require('http');
const fs = require('fs');
const path = require('path');
const WebSocket = require('ws');

const { startRealServer } = require('./real-server');

// #28150: this suite used to run a hand-written Express mirror of the
// contribute endpoints because server.js could not be imported (it started
// listening and spawned its collector scripts at module load). It now
// exercises the real app — REST routes and the real contributor WebSocket
// surface — against temp directories. The trust/revoke mutations additionally
// require the owner token the real server enforces (#8165).

const OWNER_TOKEN = 'owner-token-for-contribute-tests';

let real;
let TEST_PORT;
let TEST_CONTRIBUTORS_DIR;

function httpRequest(method, urlPath, body, headers = {}) {
  return new Promise((resolve, reject) => {
    const opts = { hostname: '127.0.0.1', port: TEST_PORT, path: urlPath, method, headers: { ...headers } };
    if (body) {
      const data = JSON.stringify(body);
      opts.headers['Content-Type'] = 'application/json';
      opts.headers['Content-Length'] = Buffer.byteLength(data);
    }
    const req = http.request(opts, (res) => {
      let chunks = '';
      res.on('data', (d) => { chunks += d; });
      res.on('end', () => {
        try { resolve({ status: res.statusCode, body: JSON.parse(chunks) }); }
        catch (_) { resolve({ status: res.statusCode, body: chunks }); }
      });
    });
    req.on('error', reject);
    if (body) req.write(JSON.stringify(body));
    req.end();
  });
}

function ownerHeaders() {
  return { Authorization: 'Bearer ' + OWNER_TOKEN };
}

function wsConnectAndRecvFirst(urlPath) {
  return new Promise((resolve, reject) => {
    const TIMEOUT_MS = 5000;
    const ws = new WebSocket(`ws://127.0.0.1:${TEST_PORT}${urlPath}`);
    const timer = setTimeout(() => { ws.terminate(); reject(new Error('ws timeout')); }, TIMEOUT_MS);
    ws.once('message', (data) => {
      clearTimeout(timer);
      resolve({ ws, firstMessage: JSON.parse(data.toString()) });
    });
    ws.on('error', (err) => { clearTimeout(timer); reject(err); });
  });
}

function wsRecv(ws, timeout) {
  const RECV_TIMEOUT_MS = timeout || 5000;
  return new Promise((resolve, reject) => {
    const timer = setTimeout(() => reject(new Error('ws recv timeout')), RECV_TIMEOUT_MS);
    ws.once('message', (data) => {
      clearTimeout(timer);
      resolve(JSON.parse(data.toString()));
    });
  });
}

// ── Tests ──────────────────────────────────────────────────────────────────

describe('contribute-hive', () => {
  before(async () => {
    real = await startRealServer({ HIVE_DASHBOARD_TOKEN: OWNER_TOKEN });
    TEST_PORT = real.port;
    TEST_CONTRIBUTORS_DIR = real.dirs.contributors;
  });

  after(() => {
    real.close();
  });

  describe('registration', () => {
    it('registers a new contributor', async () => {
      const res = await httpRequest('POST', '/api/contribute/register', { github_username: 'testuser1' });
      assert.equal(res.status, 200);
      assert.equal(res.body.message, 'Registered successfully');
      assert.ok(res.body.contributor_id.startsWith('c-'));
      assert.ok(res.body.registration_token.length > 0);
    });

    it('returns existing profile on re-registration without reissuing the token', async () => {
      const res1 = await httpRequest('POST', '/api/contribute/register', { github_username: 'testuser-dupe' });
      const res2 = await httpRequest('POST', '/api/contribute/register', { github_username: 'testuser-dupe' });
      assert.equal(res2.status, 200);
      assert.match(res2.body.message, /^Already registered/);
      assert.equal(res2.body.contributor_id, res1.body.contributor_id);
      assert.equal(res2.body.registration_token, undefined);
    });

    it('rejects re-registration of a revoked contributor', async () => {
      const res1 = await httpRequest('POST', '/api/contribute/register', { github_username: 'testuser-revoked-reg' });
      assert.equal(res1.status, 200);
      const file = path.join(TEST_CONTRIBUTORS_DIR, 'testuser-revoked-reg.json');
      const profile = JSON.parse(fs.readFileSync(file, 'utf8'));
      profile.trust_tier = 'revoked';
      fs.writeFileSync(file, JSON.stringify(profile));
      const res2 = await httpRequest('POST', '/api/contribute/register', { github_username: 'testuser-revoked-reg' });
      assert.equal(res2.status, 403);
      assert.equal(res2.body.registration_token, undefined);
    });

    it('rejects invalid username', async () => {
      const res = await httpRequest('POST', '/api/contribute/register', { github_username: 'bad user!' });
      assert.equal(res.status, 400);
    });

    it('rejects empty username', async () => {
      const res = await httpRequest('POST', '/api/contribute/register', { github_username: '' });
      assert.equal(res.status, 400);
    });
  });

  describe('contributor management', () => {
    let contributorId;

    before(async () => {
      const res = await httpRequest('POST', '/api/contribute/register', { github_username: 'managed-user' });
      contributorId = res.body.contributor_id;
    });

    it('lists contributors', async () => {
      const res = await httpRequest('GET', '/api/contributors');
      assert.equal(res.status, 200);
      assert.ok(Array.isArray(res.body.contributors));
      assert.ok(res.body.contributors.some(c => c.github_username === 'managed-user'));
    });

    it('gets a single contributor by ID', async () => {
      const res = await httpRequest('GET', `/api/contributors/${contributorId}`);
      assert.equal(res.status, 200);
      assert.equal(res.body.github_username, 'managed-user');
      assert.equal(res.body.trust_tier, 'newcomer');
    });

    it('gets a contributor by username', async () => {
      const res = await httpRequest('GET', '/api/contributors/managed-user');
      assert.equal(res.status, 200);
      assert.equal(res.body.contributor_id, contributorId);
    });

    it('returns 404 for unknown contributor', async () => {
      const res = await httpRequest('GET', '/api/contributors/nonexistent');
      assert.equal(res.status, 404);
    });

    it('rejects a trust change without the owner token', async () => {
      const res = await httpRequest('PUT', `/api/contributors/${contributorId}/trust`, { tier: 'contributor' });
      assert.equal(res.status, 403);
      assert.match(res.body.error, /owner access required/);
    });

    it('changes trust tier with the owner token', async () => {
      const res = await httpRequest('PUT', `/api/contributors/${contributorId}/trust`, { tier: 'contributor' }, ownerHeaders());
      assert.equal(res.status, 200);
      assert.equal(res.body.trust_tier, 'contributor');

      const check = await httpRequest('GET', `/api/contributors/${contributorId}`);
      assert.equal(check.body.trust_tier, 'contributor');
    });

    it('rejects invalid trust tier', async () => {
      const res = await httpRequest('PUT', `/api/contributors/${contributorId}/trust`, { tier: 'superadmin' }, ownerHeaders());
      assert.equal(res.status, 400);
    });

    it('rejects a revoke without the owner token', async () => {
      const regRes = await httpRequest('POST', '/api/contribute/register', { github_username: 'revoke-target' });
      const res = await httpRequest('POST', `/api/contributors/${regRes.body.contributor_id}/revoke`, {});
      assert.equal(res.status, 403);
      assert.match(res.body.error, /owner access required/);
    });

    it('revokes a contributor with the owner token', async () => {
      const regRes = await httpRequest('POST', '/api/contribute/register', { github_username: 'revoke-target' });
      const res = await httpRequest('POST', `/api/contributors/${regRes.body.contributor_id}/revoke`, {}, ownerHeaders());
      assert.equal(res.status, 200);

      const check = await httpRequest('GET', `/api/contributors/${regRes.body.contributor_id}`);
      assert.equal(check.body.trust_tier, 'revoked');
    });
  });

  describe('hub status', () => {
    it('returns hub status', async () => {
      const res = await httpRequest('GET', '/api/contribute/status');
      assert.equal(res.status, 200);
      assert.equal(res.body.hub, 'online');
      assert.equal(typeof res.body.active_contributors, 'number');
      assert.equal(typeof res.body.total_registered, 'number');
    });
  });

  describe('WebSocket authentication', () => {
    let regToken;

    before(async () => {
      const res = await httpRequest('POST', '/api/contribute/register', { github_username: 'ws-test-user' });
      regToken = res.body.registration_token;
    });

    it('sends auth_challenge on connect', async () => {
      const { ws, firstMessage } = await wsConnectAndRecvFirst('/contribute');
      assert.equal(firstMessage.type, 'auth_challenge');
      assert.ok(firstMessage.nonce);
      ws.close();
    });

    it('authenticates with valid token', async () => {
      const { ws, firstMessage } = await wsConnectAndRecvFirst('/contribute');
      assert.equal(firstMessage.type, 'auth_challenge');

      ws.send(JSON.stringify({ type: 'auth_response', registration_token: regToken, cli_backend: 'claude', model: 'opus-4-6' }));
      const authOk = await wsRecv(ws);
      assert.equal(authOk.type, 'auth_ok');
      assert.ok(authOk.contributor_id);
      assert.equal(authOk.trust_tier, 'newcomer');
      ws.close();
    });

    it('rejects invalid token', async () => {
      const { ws } = await wsConnectAndRecvFirst('/contribute');
      ws.send(JSON.stringify({ type: 'auth_response', registration_token: 'bogus-token' }));
      const msg = await wsRecv(ws);
      assert.equal(msg.type, 'auth_failed');
      assert.match(msg.reason, /Invalid/i);
    });

    it('rejects revoked contributor', async () => {
      const reg = await httpRequest('POST', '/api/contribute/register', { github_username: 'revoked-ws-user2' });
      await httpRequest('POST', `/api/contributors/${reg.body.contributor_id}/revoke`, {}, ownerHeaders());

      const { ws } = await wsConnectAndRecvFirst('/contribute');
      ws.send(JSON.stringify({ type: 'auth_response', registration_token: reg.body.registration_token }));
      const msg = await wsRecv(ws);
      assert.equal(msg.type, 'auth_failed');
      assert.match(msg.reason, /[Rr]evok/);
    });

    it('responds to ping with pong', async () => {
      const { ws } = await wsConnectAndRecvFirst('/contribute');
      ws.send(JSON.stringify({ type: 'auth_response', registration_token: regToken, cli_backend: 'claude' }));
      await wsRecv(ws);

      ws.send(JSON.stringify({ type: 'ping', seq: 42 }));
      const pong = await wsRecv(ws);
      assert.equal(pong.type, 'pong');
      assert.equal(pong.seq, 42);
      ws.close();
    });
  });

  describe('federation registry', () => {
    it('lists only this hive before anything is registered', async () => {
      const res = await httpRequest('GET', '/api/hives');
      assert.equal(res.status, 200);
      assert.ok(Array.isArray(res.body.hives));
      // The real server always includes this hive's own entry first; an
      // empty registry means nothing else is listed.
      assert.equal(res.body.hives.length, 1);
      assert.ok(res.body.hives[0].hub_url.endsWith('/contribute'));
      assert.ok(!res.body.hives.some(h => h.project_name === 'test-project'));
    });

    it('registers a hive', async () => {
      const res = await httpRequest('POST', '/api/hives/register', {
        project_name: 'test-project', org: 'test-org', hub_url: 'wss://test:3001/contribute',
      });
      assert.equal(res.status, 200);
      assert.equal(res.body.ok, true);
    });

    it('lists registered hives', async () => {
      const res = await httpRequest('GET', '/api/hives');
      assert.ok(res.body.hives.some(h => h.project_name === 'test-project'));
    });

    it('rejects registration with missing fields', async () => {
      const res = await httpRequest('POST', '/api/hives/register', { project_name: 'x' });
      assert.equal(res.status, 400);
    });

    it('receives heartbeat', async () => {
      const list = await httpRequest('GET', '/api/hives');
      const hive = list.body.hives.find(h => h.project_name === 'test-project');
      assert.ok(hive);

      const res = await httpRequest('POST', `/api/hives/${hive.id}/heartbeat`, { active_contributors: 5 });
      assert.equal(res.status, 200);

      const updated = await httpRequest('GET', '/api/hives');
      const refreshed = updated.body.hives.find(h => h.id === hive.id);
      assert.equal(refreshed.active_contributors, 5);
      assert.ok(refreshed.last_heartbeat);
    });

    it('returns 404 for heartbeat to unknown hive', async () => {
      const res = await httpRequest('POST', '/api/hives/hive-nonexistent/heartbeat', { active_contributors: 1 });
      assert.equal(res.status, 404);
    });

    it('deletes a hive', async () => {
      const list = await httpRequest('GET', '/api/hives');
      const hive = list.body.hives.find(h => h.project_name === 'test-project');
      const res = await httpRequest('DELETE', `/api/hives/${hive.id}`);
      assert.equal(res.status, 200);

      const after = await httpRequest('GET', '/api/hives');
      assert.ok(!after.body.hives.some(h => h.project_name === 'test-project'));
    });
  });
});
