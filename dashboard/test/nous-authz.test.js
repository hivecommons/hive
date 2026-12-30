'use strict';

// #28150: this suite used to replicate the Nous mutation routes behind a
// stub requireLegacyOwnerRole and pin the real server.js routes with regex
// source guards. It now runs the real server against temp directories, so
// the actual route handlers and the actual owner-role gate are executed.
//
// For routes whose success path depends on runtime state we deliberately
// send values the handler itself rejects (an invalid mode/scope, an empty
// campaign): the point under test is that the request got PAST
// requireLegacyOwnerRole — a 400 from the handler, not a 403 from the gate.

const { describe, it, before, after } = require('node:test');
const assert = require('node:assert/strict');
const http = require('http');
const fs = require('fs');
const path = require('path');

const { startRealServer } = require('./real-server');

const OWNER_TOKEN = 'owner-token-for-nous-authz-tests';

let TEST_PORT;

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

const mutationCases = [
  ['POST', '/api/nous/approve', {}],
  ['POST', '/api/nous/abort', {}],
  ['PUT', '/api/nous/mode', { mode: 'suggest' }],
  ['PUT', '/api/nous/scope', { scope: 'repo' }],
  ['PUT', '/api/nous/gate-decision', { decision: 'approve', reason: 'test' }],
  ['POST', '/api/nous/gate-respond', { decision: 'approve' }],
];

describe('legacy Nous mutation authorization', () => {
  let real;

  before(async () => {
    real = await startRealServer({ HIVE_DASHBOARD_TOKEN: OWNER_TOKEN });
    TEST_PORT = real.port;
  });

  after(() => {
    real.close();
  });

  for (const [method, route, body] of mutationCases) {
    it(`rejects anonymous ${method} ${route}`, async () => {
      const res = await httpRequest(method, route, body);
      assert.equal(res.status, 403);
      assert.match(res.body.error, /owner access required/);
    });

    it(`rejects a self-asserted owner role without proxy proof for ${method} ${route}`, async () => {
      const res = await httpRequest(method, route, body, { 'X-Hive-Role': 'owner' });
      assert.equal(res.status, 403);
    });
  }

  it('accepts owner bearer on approve — the handler answers, not the gate', async () => {
    // No campaign is configured, so the real handler refuses with its own
    // 400; a 403 here would mean the gate rejected the owner bearer.
    const res = await httpRequest('POST', '/api/nous/approve', {}, { Authorization: 'Bearer ' + OWNER_TOKEN });
    assert.equal(res.status, 400);
    assert.match(res.body.error, /Approve only available in suggest mode/);
  });

  it('accepts owner bearer on abort', async () => {
    const res = await httpRequest('POST', '/api/nous/abort', {}, { Authorization: 'Bearer ' + OWNER_TOKEN });
    assert.equal(res.status, 200);
    assert.equal(res.body.ok, true);
    assert.ok('aborted' in res.body);
  });

  it('accepts owner bearer on mode — the handler answers, not the gate', async () => {
    const res = await httpRequest('PUT', '/api/nous/mode', { mode: 'warp-12' }, { Authorization: 'Bearer ' + OWNER_TOKEN });
    assert.equal(res.status, 400);
    assert.match(res.body.error, /Invalid mode: warp-12/);
  });

  it('accepts owner bearer on scope — the handler answers, not the gate', async () => {
    const res = await httpRequest('PUT', '/api/nous/scope', { scope: 'galaxy' }, { Authorization: 'Bearer ' + OWNER_TOKEN });
    assert.equal(res.status, 400);
    assert.match(res.body.error, /Invalid scope: galaxy/);
  });

  it('accepts owner bearer on gate-decision and publishes it as pending', async () => {
    const res = await httpRequest('PUT', '/api/nous/gate-decision', { decision: 'approve', reason: 'test' }, { Authorization: 'Bearer ' + OWNER_TOKEN });
    assert.equal(res.status, 200);
    assert.equal(res.body.ok, true);

    const pending = await httpRequest('GET', '/api/nous/gate-pending');
    assert.equal(pending.status, 200);
    assert.equal(pending.body.pending, true);
    assert.equal(pending.body.decision.decision, 'approve');
  });

  it('accepts owner bearer on gate-respond and clears the pending decision', async () => {
    const res = await httpRequest('POST', '/api/nous/gate-respond', { decision: 'approve' }, { Authorization: 'Bearer ' + OWNER_TOKEN });
    assert.equal(res.status, 200);
    assert.equal(res.body.ok, true);
    assert.equal(res.body.decision, 'approve');

    const pending = await httpRequest('GET', '/api/nous/gate-pending');
    assert.equal(pending.status, 404);
  });

  it('accepts proof-verified owner proxy identity', async () => {
    const res = await httpRequest('POST', '/api/nous/gate-respond', { decision: 'approve' }, {
      'X-Hive-Role': 'owner',
      'X-Hive-Proxy-Auth': OWNER_TOKEN,
    });
    assert.equal(res.status, 200);
    assert.equal(res.body.ok, true);
  });

  // Since RFC #11585 part 3 (#11696) the agent-side gate bridge never holds an
  // owner credential: it publishes <nous_dir>/gates/pending.json and waits for
  // the hive to write decision.json after the owner answers via the protected
  // PUT /api/nous/gate-decision route. Pin that it stays off the HTTP path.
  it('keeps the gate client off the protected gate-decision route', () => {
    const gateSource = fs.readFileSync(path.join(__dirname, '..', '..', 'bin', 'nous-hive-gate.py'), 'utf8');
    assert.match(gateSource, /PENDING_FILE = "pending\.json"/);
    assert.match(gateSource, /DECISION_FILE = "decision\.json"/);
    assert.doesNotMatch(gateSource, /HIVE_DASHBOARD_TOKEN/);
    assert.doesNotMatch(gateSource, /Authorization/);
  });
});
