'use strict';

const assert = require('node:assert/strict');
const { test } = require('node:test');
const { parseDifficultyModels, rateTaskDifficulty, difficultyModelFor } = require('./task-difficulty.js');

test('parseDifficultyModels reads a level=model map, trimming entries', () => {
  assert.deepEqual(parseDifficultyModels(' simple=haiku , medium=sonnet,complex=opus '), {
    simple: 'haiku',
    medium: 'sonnet',
    complex: 'opus',
  });
});

test('parseDifficultyModels drops unknown levels, empty models and malformed entries', () => {
  assert.deepEqual(parseDifficultyModels('simple=haiku,trivial=fake,,medium=,=opus,complex'), {
    simple: 'haiku',
  });
  // A router-style model id survives intact.
  assert.deepEqual(parseDifficultyModels('medium=9router/hive-free'), { medium: '9router/hive-free' });
});

test('parseDifficultyModels returns {} for empty or missing input', () => {
  assert.deepEqual(parseDifficultyModels(''), {});
  assert.deepEqual(parseDifficultyModels(' , , '), {});
  assert.deepEqual(parseDifficultyModels(undefined), {});
  assert.deepEqual(parseDifficultyModels(null), {});
});

test('rateTaskDifficulty trusts the hub-classified tier first', () => {
  assert.equal(rateTaskDifficulty({ complexity: 'simple', title: 'Rebuild the world' }), 'simple');
  assert.equal(rateTaskDifficulty({ complexity: 'Complex' }), 'complex');
  assert.equal(rateTaskDifficulty({ task_complexity: 'medium' }), 'medium');
  assert.equal(rateTaskDifficulty({ complexity: 'unknown', labels: ['complexity/complex'] }), 'complex');
  assert.equal(rateTaskDifficulty({ complexity: '' }), '');
});

test('rateTaskDifficulty maps complexity labels and the classifier labels', () => {
  assert.equal(rateTaskDifficulty({ labels: ['complexity/simple'], title: 'x' }), 'simple');
  assert.equal(rateTaskDifficulty({ labels: ['complexity/complex'], title: 'x' }), 'complex');
  assert.equal(rateTaskDifficulty({ labels: ['auto-qa'], title: 'x' }), 'simple');
  assert.equal(rateTaskDifficulty({ labels: ['architecture'], title: 'x' }), 'complex');
  assert.equal(rateTaskDifficulty({ labels: ['epic'], title: 'x' }), 'complex');
  // A tier label outranks the classifier labels whichever order they appear in.
  assert.equal(rateTaskDifficulty({ labels: ['epic', 'complexity/simple'] }), 'simple');
});

test('rateTaskDifficulty falls back to title keywords, complex winning', () => {
  assert.equal(rateTaskDifficulty({ title: 'Refactor the scheduler across packages' }), 'complex');
  assert.equal(rateTaskDifficulty({ title: 'Migrate the token store to sqlite' }), 'complex');
  assert.equal(rateTaskDifficulty({ title: 'Fix typo in README install steps' }), 'simple');
  assert.equal(rateTaskDifficulty({ title: 'Bump stale label workflow' }), 'simple');
  // Complex beats simple when the title carries both.
  assert.equal(rateTaskDifficulty({ title: 'Refactor the docs loader' }), 'complex');
});

test('rateTaskDifficulty rates a plain titled task medium and a bare task nothing', () => {
  assert.equal(rateTaskDifficulty({ title: 'Adjust the retry backoff' }), 'medium');
  assert.equal(rateTaskDifficulty({ labels: ['bug'], title: 'Adjust the retry backoff' }), 'medium');
  assert.equal(rateTaskDifficulty({}), '');
  assert.equal(rateTaskDifficulty({ labels: [] }), '');
  assert.equal(rateTaskDifficulty(null), '');
  assert.equal(rateTaskDifficulty(undefined), '');
});

test('difficultyModelFor resolves a mapped level and falls back on gaps', () => {
  const models = { simple: 'haiku', complex: 'opus' };
  assert.deepEqual(difficultyModelFor({ complexity: 'complex' }, models), { level: 'complex', model: 'opus' });
  assert.deepEqual(difficultyModelFor({ labels: ['auto-qa'] }, models), { level: 'simple', model: 'haiku' });
  // medium is unmapped in this map: fall back to rotation.
  assert.equal(difficultyModelFor({ title: 'Adjust the retry backoff' }, models), null);
  // Nothing to rate: fall back.
  assert.equal(difficultyModelFor({}, models), null);
  assert.equal(difficultyModelFor({ complexity: 'simple' }, {}), null);
  assert.equal(difficultyModelFor({ complexity: 'simple' }, null), null);
});
