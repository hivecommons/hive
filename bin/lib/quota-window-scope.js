'use strict';

// Which quota windows count for the model a relay runs (hivecommons/hive#26660).
//
// A provider can report a limit for one model beside the account-wide limits:
// Claude's `weekly_scoped` window is the weekly limit of the Fable model alone.
// The Go publisher names that model in the window's `scope.model`. A window that
// names another model must not hold this relay's work or set its status figure.
//
// Everything unclear counts: a window with no scope (an all-models window, or a
// reading from an older publisher), a scope this file cannot read, a relay with
// no model set, and a backend without a rule below.

// The names Claude models go by. The usage endpoint sends a display name
// ("Fable") or an id ("claude-fable"); the relay has an id
// ("claude-opus-5-5[1m]") or an alias ("opus").
const CLAUDE_FAMILIES = ['fable', 'haiku', 'opus', 'sonnet'];

// claudeFamily returns the one family `name` contains as a whole word, and ''
// when it contains none or more than one. "opusplan" is '' on purpose: that
// alias runs two models.
function claudeFamily(name) {
  const words = name.toLowerCase().split(/[^a-z]+/);
  const found = CLAUDE_FAMILIES.filter((family) => words.includes(family));
  return found.length === 1 ? found[0] : '';
}

// codexModel is normalizeCodexModel in src/pkg/rotation/rotation.go. Keep the
// two the same.
function codexModel(name) {
  const m = name.trim().toLowerCase();
  return m.slice(m.lastIndexOf('/') + 1).replace(/[._ ]/g, '-').replace(/^-+|-+$/g, '');
}

const MODEL_KEY = { claude: claudeFamily, codex: codexModel };

// scopeMatchesModel reports whether `window`'s scope (when this file can read
// it) names `model`. Not named after the relay's agy id-prefix rule
// (`quotaWindowAppliesToModel` in bin/contributor-relay.js): the two filters
// run back-to-back in the same loops and answer different questions.
function scopeMatchesModel(window, backend, model) {
  const scope = window && window.scope && window.scope.model;
  const key = MODEL_KEY[backend];
  if (typeof scope !== 'string' || !key) return true;
  const limited = key(scope);
  const running = key(String(model || ''));
  return limited === '' || running === '' || limited === running;
}

// windowsForModel returns the windows of a reading that count for `model`. When
// none does, it returns all of them: a reading with nothing about this model is
// not proof of headroom.
function windowsForModel(limits, backend, model) {
  if (!Array.isArray(limits)) return limits || [];
  const applicable = limits.filter((window) => scopeMatchesModel(window, backend, model));
  return applicable.length > 0 ? applicable : limits;
}

module.exports = { windowsForModel };
