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

test('the component labels are distinct from the reviewer split\'s, so a shared namespace cannot cross the policies', { skip: !haveBash && 'needs bash' }, () => {
  // The reviewer split's generator (bin/clanker-brokered-k8s.sh) labels its
  // pods component: broker / task. If this generator emitted the same values,
  // a reviewer task pod in a shared namespace would match the relay broker's
  // ingress selector, and model-written code whose own broker is read-only
  // could use THIS relay's write routes (hivecommons/hive#26382 review). The
  // scanner split keeps the same distinctness (scanner-broker / scanner-task).
  const res = generate();
  assert.strictEqual(res.status, 0, `the generator failed: ${res.stderr}`);
  assert.ok(/app\.kubernetes\.io\/component: relay-broker\n/.test(res.stdout),
    'the broker pod and its objects must be labelled relay-broker');
  assert.ok(/app\.kubernetes\.io\/component: relay-task\n/.test(res.stdout),
    'the task pod and its objects must be labelled relay-task');
  assert.ok(!/app\.kubernetes\.io\/component: broker\n/.test(res.stdout),
    'the reviewer split\'s bare component: broker must not appear');
  assert.ok(!/app\.kubernetes\.io\/component: task\n/.test(res.stdout),
    'the reviewer split\'s bare component: task must not appear');
});

test('the task pod ConfigMap retires the workspace checkouts once they hold nothing unpushed', { skip: !haveBash && 'needs bash' }, () => {
  // The task pods are a long-lived Deployment whose workspace keeps one
  // checkout per repository it ever served, so without the setting the
  // node's disk fills (hivecommons/hive#29083 step 3). In this deployment
  // the task pods own EVERY checkout — the relay container runs
  // remote-task mode, spawns no CLI and never clones — so the retirement
  // runs in the task pods (bin/clanker-relay-task.js), and the setting
  // belongs on their ConfigMap. It must not sit on the relay's: the relay
  // container's sweep would be inert there, and the relay's own retirement
  // stays opt-in for the deployments that run tasks locally.
  const res = generate();
  assert.strictEqual(res.status, 0, `the generator failed: ${res.stderr}`);
  const relayConfigAt = res.stdout.indexOf('name: clanker-relay-config');
  assert.ok(relayConfigAt >= 0, 'no relay ConfigMap in the generated manifests');
  const relayConfig = res.stdout.slice(relayConfigAt, res.stdout.indexOf('---', relayConfigAt));
  assert.ok(!relayConfig.includes('HIVE_RELAY_RETIRE_CHECKOUTS'),
    'the relay ConfigMap must not set HIVE_RELAY_RETIRE_CHECKOUTS: its container runs remote-task mode and holds no checkout');
  const taskConfigAt = res.stdout.indexOf('name: clanker-relay-task-config');
  assert.ok(taskConfigAt > relayConfigAt, 'no task ConfigMap after the relay ConfigMap');
  const taskConfig = res.stdout.slice(taskConfigAt, res.stdout.indexOf('---', taskConfigAt));
  assert.ok(/HIVE_RELAY_RETIRE_CHECKOUTS: "1"/.test(taskConfig),
    'the task pod ConfigMap must set HIVE_RELAY_RETIRE_CHECKOUTS=1');
});
