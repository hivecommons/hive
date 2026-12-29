'use strict';

// #8165: the legacy contributor-management REST surface must (1) never serve
// the stored plaintext registration token and (2) require owner authorization
// on the trust/revoke mutations — parity with the Go dashboard, which blanks
// TokenPlain before every response and fail-closes requireContributorWrite.
//
// #28150: this suite used to replicate that logic against a stub app and pin
// the real server.js routes with regex source guards. It now runs the real
// server against temp directories, so the actual publicContributorView
// sanitizer and the actual requireLegacyOwnerRole gate are executed.

const { describe, it, before, after } = require('node:test');
const assert = require('node:assert/strict');
const http = require('http');
const crypto = require('crypto');
const fs = require('fs');
const path = require('path');

const { startRealServer } = require('./real-server');

const OWNER_TOKEN = 'owner-token-for-contributor-authz-tests';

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

const PROFILES = [
  {
    contributor_id: 'contrib-1',
    github_username: 'alice',
    trust_tier: 'contributor',
    registration_token: crypto.createHash('sha256').update('alice-plain-token').digest('hex'),
    registration_token_plain: 'alice-plain-token',
  },
  {
    contributor_id: 'contrib-2',
    github_username: 'bob',
    trust_tier: 'trusted',
    registration_token: crypto.createHash('sha256').update('bob-plain-token').digest('hex'),
    registration_token_plain: 'bob-plain-token',
  },
];

describe('legacy contributor management authorization and token hygiene', () => {
  let real;

  before(async () => {
    real = await startRealServer({ HIVE_DASHBOARD_TOKEN: OWNER_TOKEN });
    TEST_PORT = real.port;
    // Seed the contributor store the way the registration flow writes it,
    // plaintext token included — the sanitizer must keep it server-side.
    for (const profile of PROFILES) {
      fs.writeFileSync(
        path.join(real.dirs.contributors, `${profile.github_username}.json`),
        JSON.stringify(profile, null, 2)
      );
    }
  });

  after(() => {
    real.close();
  });

  it('never serves registration_token_plain from the contributor list', async () => {
    const res = await httpRequest('GET', '/api/contributors');
    assert.equal(res.status, 200);
    assert.equal(res.body.contributors.length, 2);
    for (const c of res.body.contributors) {
      assert.equal('registration_token_plain' in c, false, `${c.github_username} leaked plaintext token`);
    }
    assert.doesNotMatch(JSON.stringify(res.body), /-plain-token/);
  });

  it('never serves registration_token_plain from a single contributor record', async () => {
    const res = await httpRequest('GET', '/api/contributors/alice');
    assert.equal(res.status, 200);
    assert.equal(res.body.github_username, 'alice');
    assert.equal('registration_token_plain' in res.body, false);
    assert.doesNotMatch(JSON.stringify(res.body), /alice-plain-token/);
  });

  it('serves the stored hash, not the plaintext, so the view stays authenticatable', async () => {
    const res = await httpRequest('GET', '/api/contributors/alice');
    assert.equal(res.body.registration_token, PROFILES[0].registration_token);
  });

  const mutationCases = [
    ['PUT', '/api/contributors/contrib-1/trust', { tier: 'advisor' }],
    ['POST', '/api/contributors/contrib-1/revoke', {}],
  ];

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

    it(`accepts owner bearer for ${method} ${route}`, async () => {
      const res = await httpRequest(method, route, body, { Authorization: 'Bearer ' + OWNER_TOKEN });
      assert.equal(res.status, 200);
      assert.equal(res.body.ok, true);
    });
  }

  it('persists the owner-gated mutations to the contributor store', async () => {
    const res = await httpRequest('GET', '/api/contributors/contrib-1');
    assert.equal(res.body.trust_tier, 'revoked', 'the revoke mutation above must have been applied');
  });
});
