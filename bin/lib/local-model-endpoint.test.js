'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const { containerEndpoint, hostAliasFor, BASE_URL_VARIABLE } = require('./local-model-endpoint');

test('loopback hosts are rewritten to the host alias and private hosts are kept', () => {
  const alias = hostAliasFor('docker');
  assert.equal(alias, 'host.docker.internal');
  assert.equal(hostAliasFor('podman'), 'host.containers.internal');
  const cases = [
    ['http://127.0.0.1:11434/v1', 'http://host.docker.internal:11434/v1'],
    ['http://localhost:8080/v1', 'http://host.docker.internal:8080/v1'],
    ['http://[::1]:8080/', 'http://host.docker.internal:8080/'],
    ['http://192.168.1.20:8000/v1', 'http://192.168.1.20:8000/v1'],
    ['http://10.0.0.5/v1', 'http://10.0.0.5/v1'],
  ];
  for (const [raw, want] of cases) assert.equal(containerEndpoint(raw, alias), want, raw);
});

test('public hosts, credentials and other schemes are refused', () => {
  const cases = [
    ['http://8.8.8.8/v1', [], /private network/],
    ['https://api.example.com/v1', ['93.184.216.34'], /private network/],
    ['https://api.example.com/v1', [], /did not resolve/],
    ['http://user:pw@127.0.0.1/', [], /credentials/],
    ['ftp://127.0.0.1/', [], /http or https/],
  ];
  for (const [raw, addrs, re] of cases) {
    assert.throws(() => containerEndpoint(raw, 'host.docker.internal', addrs), re, raw);
  }
});

test('the forwarder port override replaces the URL port after the alias rewrite', () => {
  const alias = hostAliasFor('docker');
  // The launcher passes the Linux gateway forwarder's random port (#25178)
  // only for a loopback model server; the URL's own port names where the
  // server listens on the host, not where the forwarder listens.
  assert.equal(containerEndpoint('http://127.0.0.1:11434/v1', alias, [], 54321),
    'http://host.docker.internal:54321/v1');
  assert.equal(containerEndpoint('http://localhost:8080', alias, [], 40000),
    'http://host.docker.internal:40000/');
  assert.equal(containerEndpoint('http://[::1]:8080/', alias, [], 40001),
    'http://host.docker.internal:40001/');
  // The override belongs to the alias rewrite: a URL that already names a
  // reachable (non-loopback) host keeps its own port even when a port is
  // passed — the gateway forwarder does not exist for it.
  assert.equal(containerEndpoint('http://192.168.1.20:8000/v1', alias, [], 40002),
    'http://192.168.1.20:8000/v1');
});

test('each backend maps to its base-URL variable', () => {
  assert.deepEqual(BASE_URL_VARIABLE, {
    claude: 'ANTHROPIC_BASE_URL', codex: 'OPENAI_BASE_URL', opencode: 'OPENAI_BASE_URL',
  });
});
