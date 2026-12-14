'use strict';

// Concrete-model rotation for gateway/combo backends (9Router, OmniRouter,
// OpenRouter, FreeLLMAPI, …): the operator lists concrete models and each
// relay launch/dispatch uses the next one, so the model Hive reports is the
// model that actually ran instead of a static gateway alias. Pure and
// coordination-free: the starting offset is a stable hash of the relay's
// seed (session/container name), so a fleet spreads across the list with no
// shared state.

function parseModelRotation(value) {
  if (!value || typeof value !== 'string') return [];
  return value.split(',').map((entry) => entry.trim()).filter(Boolean);
}

function rotationOffset(seed, count) {
  if (!count || count < 1) return 0;
  let hash = 0x811c9dc5;
  const text = String(seed || '');
  for (let i = 0; i < text.length; i++) {
    hash ^= text.charCodeAt(i);
    hash = Math.imul(hash, 0x01000193);
  }
  return (hash >>> 0) % count;
}

function createModelRotation(models, seed) {
  const list = Array.isArray(models) ? models.filter(Boolean) : [];
  let index = list.length ? rotationOffset(seed, list.length) : 0;
  return {
    size: list.length,
    current() {
      return list.length ? list[index] : '';
    },
    advance() {
      if (!list.length) return '';
      index = (index + 1) % list.length;
      return list[index];
    },
  };
}

module.exports = { parseModelRotation, createModelRotation, rotationOffset };
