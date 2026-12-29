'use strict';

// Task-difficulty rating and level→model mapping (hivecommons/hive#27901).
//
// Model rotation (model-rotation.js) spreads load across a list but never
// looks at the work: a one-line label fix and a cross-package refactor run
// on the same entry. This module rates a dispatched task simple / medium /
// complex and maps the level to a model the operator chose, so a relay can
// run each task on a model that fits it.
//
// Pure and deterministic on purpose: the rating is a label/keyword pass over
// fields the task_assign already carries (the hub's complexity tier, the
// issue's labels, its title). No model call, no timeout, no state — the
// caller falls back to rotation whenever this returns nothing.

const LEVELS = Object.freeze(['simple', 'medium', 'complex']);

// parseDifficultyModels reads AGENT_MODEL_DIFFICULTY, a comma-separated
// level=model map in the same spirit as AGENT_MODEL_ROTATION's list:
//   simple=haiku,medium=sonnet,complex=opus
// Unknown levels, empty models and malformed entries are dropped rather than
// rejected, so one typo cannot disable the whole map; a level with no entry
// simply stays unmapped and its tasks fall back to rotation.
function parseDifficultyModels(value) {
  const out = {};
  if (!value || typeof value !== 'string') return out;
  for (const entry of value.split(',')) {
    const trimmed = entry.trim();
    if (!trimmed) continue;
    const eq = trimmed.indexOf('=');
    if (eq < 1) continue;
    const level = trimmed.slice(0, eq).trim().toLowerCase();
    const model = trimmed.slice(eq + 1).trim();
    if (!LEVELS.includes(level) || !model) continue;
    out[level] = model;
  }
  return out;
}

// The labels the rating reads. complexity/* (and their bare forms) are what
// the hub's taskComplexityFromLabels maps onto the wire's complexity field;
// auto-qa / architecture / epic are issue-classifier.sh's default simple and
// complex label sets. Keeping these in sync with the classifier is what makes
// the rating "the labels already used by issue-classifier.sh".
const TIER_LABELS = {
  simple: ['complexity/simple', 'simple'],
  medium: ['complexity/medium', 'medium'],
  complex: ['complexity/complex', 'complex'],
};
const SIMPLE_LABELS = new Set(['auto-qa']);
const COMPLEX_LABELS = new Set(['architecture', 'epic']);

// Title keywords, checked only when no label or tier decided the level.
// Complex is tested first: over-powering a simple task costs a little
// budget, under-powering a complex one costs the task.
const COMPLEX_TITLE_RE = /\b(architecture|architectural|refactor|redesign|migrate|migration|rewrite|overhaul|epic)\b/i;
const SIMPLE_TITLE_RE = /\b(typo|spelling|rename|label|readme|docs?|documentation|stale|bump)\b/i;

function normalizedLabels(task) {
  if (!Array.isArray(task.labels)) return [];
  return task.labels.map((l) => String(l || '').toLowerCase().trim()).filter(Boolean);
}

// rateTaskDifficulty rates a task_assign 'simple' | 'medium' | 'complex', or
// '' when there is nothing to rate from (the caller then falls back to
// rotation). Precedence: the hub's classified tier, then complexity/* labels,
// then the classifier's own labels, then title keywords, then medium for any
// titled task — the classifier's default tier.
function rateTaskDifficulty(task) {
  if (!task || typeof task !== 'object') return '';
  const raw = String(task.complexity || task.task_complexity || task.complexity_tier || '').trim().toLowerCase();
  if (LEVELS.includes(raw)) return raw;
  const labels = normalizedLabels(task);
  for (const level of LEVELS) {
    if (labels.some((l) => TIER_LABELS[level].includes(l))) return level;
  }
  if (labels.some((l) => SIMPLE_LABELS.has(l))) return 'simple';
  if (labels.some((l) => COMPLEX_LABELS.has(l))) return 'complex';
  const title = String(task.title || '');
  if (COMPLEX_TITLE_RE.test(title)) return 'complex';
  if (SIMPLE_TITLE_RE.test(title)) return 'simple';
  if (title.trim()) return 'medium';
  return '';
}

// difficultyModelFor resolves the model a task should run on under a parsed
// difficulty map: { level, model } when the task rates and its level is
// mapped, else null (rating failed or no entry — fall back to rotation).
function difficultyModelFor(task, models) {
  if (!models) return null;
  const level = rateTaskDifficulty(task);
  if (!level) return null;
  const model = models[level];
  if (!model) return null;
  return { level, model };
}

module.exports = { LEVELS, parseDifficultyModels, rateTaskDifficulty, difficultyModelFor };
