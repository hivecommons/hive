'use strict';

// Tests for the brokered contributor relay's manifest generator
// (bin/clanker-relay-brokered-k8s.sh, `just contribute-k8s-brokered-relay`).
//
// The property under test: with the default HIVE_K8S_READONLY_ROOT=1 the
// RELAY container must get the writable-path mounts (its status file — the
// readiness probe — its token cache and its workspace all live under HOME and
// /tmp). Without them the read-only root makes the probe fail forever, the
// broker pod is never Ready and the broker Service has no endpoints: the
// generated workload fails closed but non-functional
// (hivecommons/hive#26382 review). The broker container stays stateless — no
// writable mount widens it.

const assert = require('node:assert/strict');
const { spawnSync } = require('node:child_process');
const path = require('node:path');
const { test } = require('node:test');

const GENERATOR = path.join(__dirname, '..', 'clanker-relay-brokered-k8s.sh');
const haveBash = spawnSync('bash', ['--version']).status === 0;

function generate(extra = {}) {
  return spawnSync('bash', [GENERATOR, 'hive-clanker'], {
    encoding: 'utf8',
    env: {
      PATH: process.env.PATH,
      HOME: process.env.HOME,
      HIVE_HUB: 'wss://hive.example',
      HIVE_BROKER_MODEL_URL: 'http://model.example',
      ...extra,
    },
  });
}

// containerBlock returns the YAML fragment of one container of the broker
// pod, so assertions cannot match a mount onto the wrong container. The
// patterns are newline-anchored: an env entry like "            - name: X"
// would otherwise match the shorter indent as a substring.
function containerBlock(yaml, name) {
  const start = yaml.indexOf(`\n        - name: ${name}\n`);
  assert.ok(start >= 0, `no ${name} container in the generated manifests`);
  const next = yaml.indexOf('\n        - name: ', start + 1);
  return yaml.slice(start + 1, next < 0 ? undefined : next + 1);
}

test('with the default read-only root the relay container gets the writable mounts its probe needs', { skip: !haveBash && 'needs bash' }, () => {
  const res = generate();
  assert.strictEqual(res.status, 0, `the generator failed: ${res.stderr}`);
  const relay = containerBlock(res.stdout, 'relay');
  assert.ok(/readOnlyRootFilesystem: true/.test(relay), 'the relay container must keep its read-only root');
  assert.ok(/mountPath: \/home\/dev/.test(relay), 'the relay container must mount a writable HOME (token cache, workspace)');
  assert.ok(/mountPath: \/tmp/.test(relay), 'the relay container must mount a writable /tmp (the status file its readiness probe reads)');
  // The broker container is stateless: the scratch volumes must not widen it.
  const broker = containerBlock(res.stdout, 'broker');
  assert.ok(!/scratch-/.test(broker), 'the broker container needs no writable path');
});

test('with HIVE_K8S_READONLY_ROOT=0 the generator keeps the writable root and adds no scratch volumes', { skip: !haveBash && 'needs bash' }, () => {
  const res = generate({ HIVE_K8S_READONLY_ROOT: '0' });
  assert.strictEqual(res.status, 0, `the generator failed: ${res.stderr}`);
  assert.ok(!/readOnlyRootFilesystem/.test(res.stdout), 'readonly root was requested off');
  assert.ok(!/scratch-/.test(res.stdout), 'a writable root needs no scratch volumes');
});

test('the generated manifests parse as YAML in both root modes', { skip: !haveBash && 'needs bash' }, () => {
  // The generator interleaves shell fragments into the heredoc; a broken
  // substitution would produce YAML that only fails at kubectl apply time.
  if (spawnSync('python3', ['-c', 'import yaml'], { encoding: 'utf8' }).status !== 0) return; // no parser here; the structural tests above still ran
  for (const extra of [{}, { HIVE_K8S_READONLY_ROOT: '0' }]) {
    const res = generate(extra);
    assert.strictEqual(res.status, 0, `the generator failed: ${res.stderr}`);
    const run = spawnSync('python3', ['-c', 'import sys,yaml; list(yaml.safe_load_all(sys.stdin))'], { input: res.stdout, encoding: 'utf8' });
    assert.strictEqual(run.status, 0, `the generated YAML does not parse: ${run.stderr}`);
  }
});
