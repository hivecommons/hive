// stage/005-excluded is ordinary open work that happens not to be on the
// ladder, so it reads through the one "Open · <reason>" helper, never as
// "Out of the pipeline" (operator directive, 2026-12-21). The qualifier is
// the item's own exclusion reason in the board's existing vocabulary.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const html = fs.readFileSync(path.join(__dirname, 'static/index.html'), 'utf8');
const pick = (re, name) => {
  const found = html.match(re);
  assert.ok(found, name);
  return found[0];
};
const fn = (name) => pick(new RegExp('function ' + name + '\\([^\\n]*\\) \\{[\\s\\S]*?\\n    \\}', 'm'), name);

function load() {
  const ctx = vm.createContext({});
  for (const name of ['stageTrackerOpenQualifier', 'stageTrackerOpenWord', 'stageTrackerHoldLabels', 'stageTrackerHeadline']) {
    vm.runInContext(fn(name), ctx);
  }
  return ctx;
}

const held = { kind: 'issue', stage: 5, reason: 'held: hold', modifiers: ['hold'] };
const blocked = { kind: 'issue', stage: 5, reason: 'blocked on acme/widgets#7', modifiers: ['blocked'] };
const tracker = { kind: 'issue', stage: 5, reason: 'standing meta issue, not work: dependency_dashboard' };
const umbrella = { kind: 'issue', stage: 5, reason: 'standing meta issue, not work: epic', umbrella: 'label:epic' };
const filtered = { kind: 'issue', stage: 5, reason: 'outside the pipeline: filtered' };
const decided = { kind: 'issue', stage: 5, reason: 'decided; remaining work held for a person: needs-human' };
const withheld = { kind: 'issue', stage: 10, reason: 'actionable', withheld: { reason: 'cooldown' }, simple: { stage: 'Open' } };
const rfc = { kind: 'issue', stage: 5, reason: 'outside the pipeline: filtered', labels: ['proposal'] };
const rfcTitle = { kind: 'issue', stage: 5, reason: 'outside the pipeline: filtered', title: '[RFC] shared cache' };
const bare = { kind: 'issue', stage: 5, reason: '' };

test('the excluded stage keeps its reason in the row word', () => {
  const w = load();
  assert.equal(w.stageTrackerOpenWord(held), 'Open · hold');
  assert.equal(w.stageTrackerOpenWord(blocked), 'Open · blocked');
  assert.equal(w.stageTrackerOpenWord(tracker), 'Open · tracker');
  assert.equal(w.stageTrackerOpenWord(umbrella), 'Open · umbrella');
  assert.equal(w.stageTrackerOpenWord(filtered), 'Open · filtered');
  assert.equal(w.stageTrackerOpenWord(decided), 'Open · held for a person');
  assert.equal(w.stageTrackerOpenWord(withheld), 'Open · withheld from agents');
  assert.equal(w.stageTrackerOpenWord(rfc), 'Open · open for discussion');
  assert.equal(w.stageTrackerOpenWord(rfcTitle), 'Open · open for discussion');
  assert.equal(w.stageTrackerOpenWord(bare), 'Open');
});

test('the headline folds excluded rows into the same Open · reason path', () => {
  const w = load();
  for (const item of [held, blocked, tracker, umbrella, filtered, decided, withheld, rfc]) {
    assert.equal(w.stageTrackerHeadline(item), w.stageTrackerOpenWord(item), JSON.stringify(item));
  }
  assert.equal(w.stageTrackerHeadline(bare), 'Open');
});

test('the generated board carries no Out of the pipeline wording', () => {
  assert.ok(!html.includes('Out of the pipeline'), 'index.html still renders Out of the pipeline');
  assert.ok(!html.includes('out of the pipeline'), 'index.html still carries the lowercase phrase');
});
