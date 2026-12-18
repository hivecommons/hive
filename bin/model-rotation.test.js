'use strict';

const assert = require('node:assert/strict');
const { test } = require('node:test');
const { parseModelRotation, createModelRotation, rotationOffset } = require('./lib/model-rotation.js');

test('parseModelRotation trims entries and drops empties', () => {
  assert.deepEqual(parseModelRotation(' oc/big-pickle, oc/deepseek-v4.1-flash-free ,, kr/qwen3-coder-next ,'), [
    'oc/big-pickle',
    'oc/deepseek-v4.1-flash-free',
    'kr/qwen3-coder-next',
  ]);
});

test('parseModelRotation returns [] for empty or missing input', () => {
  assert.deepEqual(parseModelRotation(''), []);
  assert.deepEqual(parseModelRotation(' , , '), []);
  assert.deepEqual(parseModelRotation(undefined), []);
  assert.deepEqual(parseModelRotation(null), []);
});

test('rotation starts at a seed-stable offset and advances round-robin', () => {
  const models = ['m0', 'm1', 'm2'];
  const a = createModelRotation(models, 'hive-omp-relay-3');
  const b = createModelRotation(models, 'hive-omp-relay-3');
  assert.equal(a.current(), b.current());
  const seen = [a.current(), a.advance(), a.advance(), a.advance()];
  assert.deepEqual(seen.slice(1), [models[(models.indexOf(seen[0]) + 1) % 3], models[(models.indexOf(seen[0]) + 2) % 3], seen[0]]);
});

test('different seeds spread the starting offset across a fleet', () => {
  const models = Array.from({ length: 12 }, (_, i) => `m${i}`);
  const starts = new Set();
  for (let i = 0; i < 10; i++) starts.add(createModelRotation(models, `hive-omp-relay-${i + 1}`).current());
  assert.ok(starts.size > 1, `expected varied starting models, got only ${[...starts].join(',')}`);
});

test('rotationOffset is deterministic and in range', () => {
  for (const seed of ['', 'contributor', 'hive-omp-relay-7', 'a longer seed string']) {
    const first = rotationOffset(seed, 12);
    assert.equal(first, rotationOffset(seed, 12));
    assert.ok(Number.isInteger(first) && first >= 0 && first < 12);
  }
  assert.equal(rotationOffset('anything', 0), 0);
});

test('single-model and empty rotations stay put', () => {
  const single = createModelRotation(['only-model'], 'seed');
  assert.equal(single.size, 1);
  assert.equal(single.current(), 'only-model');
  assert.equal(single.advance(), 'only-model');

  const empty = createModelRotation([], 'seed');
  assert.equal(empty.size, 0);
  assert.equal(empty.current(), '');
  assert.equal(empty.advance(), '');
});
