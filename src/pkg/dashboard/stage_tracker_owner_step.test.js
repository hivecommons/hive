// The Let hive decide preview for a step the hive cannot take
// (hivecommons/hive#26177): it names the step, and its button takes it.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const source = fs.readFileSync(path.join(__dirname, 'static-src/js/tracker-actions.js'), 'utf8');
function fn(name) {
  let start = source.indexOf('function ' + name + '(');
  assert.ok(start >= 0, name + ' not found');
  if (source.slice(start - 6, start) === 'async ') start -= 6;
  let depth = 0;
  for (let i = source.indexOf('{', source.indexOf(')', start)); i < source.length; i++) {
    if (source[i] === '{') depth++;
    else if (source[i] === '}' && --depth === 0) return source.slice(start, i + 1);
  }
  throw new Error('unbalanced ' + name);
}
const consts = [...source.matchAll(/^    const STAGE_TRACKER_PLAN_\w+ = .*;$/gm)].map(m => m[0].replace(/^\s*const /, 'var ')).join('\n');

function load() {
  const calls = [];
  const ctx = {
    console, calls,
    hiveDialogEscape: s => String(s == null ? '' : s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/"/g, '&quot;'),
    stageTrackerPlanClankers: () => [], stageTrackerPlanClankersHtml: () => '', stageTrackerDelegatePlanMergeable: () => false,
    stageTrackerDelegatePlanMergeReason: () => '', stageTrackerDelegatePlanOffersMerge: () => false, stageTrackerDelegatePlanMergeAction: () => '', stageTrackerDelegatePlanMergeLabel: () => '',
    stageTrackerRunActions: async (items, id, payload) => { calls.push(['run', id, payload.chosen]); },
    runRowAction: async id => { calls.push(['row', id]); },
    window: { open: url => calls.push(['open', url]) },
  };
  vm.createContext(ctx);
  vm.runInContext(consts + '\n' + ['stageTrackerPlanSentence', 'stageTrackerPlanWithAdjudicator', 'stageTrackerDelegatePlanView', 'stageTrackerPlanChoicesHtml', 'stageTrackerOwnerStepButtonHtml', 'stageTrackerDelegatePlanHtml', 'stageTrackerRunOwnerStep'].map(fn).join('\n'), ctx);
  return ctx;
}

test('a step the hive cannot take is named, and its button takes it', () => {
  const app = load();
  const view = app.stageTrackerDelegatePlanView([{ ref: 'acme/api#8', summary: 'close #8 as stale', cannot: true, owner_action: { action: 'decide:close-wontfix', label: 'Close as stale' } }], '');
  const html = app.stageTrackerDelegatePlanHtml(view);
  assert.ok(html.includes('Hive cannot do this; you need to') && html.includes('Close #8 as stale.'));
  assert.ok(html.includes('>Close as stale</button>'));
  assert.ok(!html.includes('Let hive do that') && !html.includes('Hive would'));
});

test('a step the hive takes keeps its own button', () => {
  const app = load();
  const html = app.stageTrackerDelegatePlanHtml(app.stageTrackerDelegatePlanView([{ ref: 'acme/api#8', summary: 'Close #8 as superseded by #41.' }], ''));
  assert.ok(html.includes('Hive would') && html.includes('>Let hive do that</button>'));
});

// hivecommons/hive#28783: the adjudicator informs, it changes no choice.
test('the preview shows what the adjudicator recorded as one line, and is the same without it', () => {
  const app = load();
  const plan = { ref: 'acme/api#8', summary: 'Close #8 as superseded by #41.', why: 'It is covered.' };
  const draw = item => app.stageTrackerDelegatePlanHtml(app.stageTrackerDelegatePlanView([app.stageTrackerPlanWithAdjudicator(plan, item)], ''));
  const line = '<p class="ham-plan-why">The adjudicator would recommend: hold it. &lt;Wait.</p>';
  const said = draw({ adjudicator_says: 'The adjudicator would recommend: hold it. <Wait.' });
  assert.ok(said.includes(line));
  assert.equal(said.replace(line, ''), draw({}));
  assert.equal(app.stageTrackerPlanWithAdjudicator(null, { adjudicator_says: 'x' }), null);
});

// hivecommons/hive#27810, with #27251 as the fixture: something only a
// person can do states the item's own question, whole and uncut, and offers
// the four ways out — no guessed secret-rotation step.
test('something only a person can do offers the four ways out', () => {
  const app = load();
  const question = 'A worker says this issue is blocked: slice 6, a Quorum pod validation run on a real Kubernetes cluster with real Discord credentials. Say what to do next, or close it?';
  const view = app.stageTrackerDelegatePlanView([{
    ref: 'hivecommons/hive#251',
    summary: 'Do what it asks, yourself: ' + question,
    cannot: true,
    owner_action: { action: 'decide:owner-will-do', label: 'I will do it' },
    alternatives: [
      { action: 'decide:give-back-to-agents', label: 'Hand it to an agent with access' },
      { action: 'hold', label: 'Hold it' },
      { action: 'decide:close-wontfix', label: 'Close without it' },
    ],
  }], '');
  const html = app.stageTrackerDelegatePlanHtml(view);
  assert.ok(html.includes('Hive cannot do this; you need to'));
  // The item's own question is stated, whole; a question is not cut.
  assert.ok(html.includes(question));
  assert.ok(!html.includes('secret named in the title or question'));
  // The four offerings.
  assert.ok(html.includes('>I will do it</button>'));
  assert.ok(html.includes('>Hand it to an agent with access</button>'));
  assert.ok(html.includes('>Hold it</button>'));
  assert.ok(html.includes('>Close without it</button>'));
  // No "Let hive do that" on a step the hive cannot take.
  assert.ok(!html.includes('>Let hive do that</button>'));
});

test('the click is the confirmation; only a step that needs words asks for them', async () => {
  const app = load();
  await app.stageTrackerRunOwnerStep([{}], { action: 'decide:close-wontfix' }, 'Close as stale');
  await app.stageTrackerRunOwnerStep([{}], { action: 'decide:direction' }, 'x');
  await app.stageTrackerRunOwnerStep([{}], { action: 'open:app-settings', url: 'https://example.test/app' }, 'x');
  assert.deepEqual(app.calls, [['run', 'decide:close-wontfix', 'Close as stale'], ['row', 'decide:direction'], ['open', 'https://example.test/app']]);
});

// Both owner steps run as pressed. The row's own card never offers them, and
// the row-action path drops an action the card does not offer, so going
// through it did nothing at all.
test('I will do it and the hand-over run from the dialog', async () => {
  const app = load();
  await app.stageTrackerRunOwnerStep([{}], { action: 'decide:owner-will-do' }, 'I will do it');
  await app.stageTrackerRunOwnerStep([{}], { action: 'decide:give-back-to-agents' }, 'Hand it over');
  assert.deepEqual(JSON.parse(JSON.stringify(app.calls)), [['run', 'decide:owner-will-do', 'I will do it'], ['run', 'decide:give-back-to-agents', 'Hand it over']]);
});

// The owner-step button is one template: the static dialog build and the
// preview's re-wire must not drift apart (review of hivecommons/hive#27826).
test('the owner-step button markup is written once', () => {
  const app = load();
  const builds = source.match(/ham-plan-owner-step" data-owner-step="/g) || [];
  assert.equal(builds.length, 1, 'the button markup must exist only in stageTrackerOwnerStepButtonHtml');
  assert.ok(source.includes('stageTrackerOwnerStepButtonHtml(s, esc)'), 'the static build uses the shared template');
  assert.ok(source.includes('stageTrackerOwnerStepButtonHtml(s, hiveDialogEscape)'), 'the re-wire uses the shared template');
  const step = { action: 'decide:give-back-to-agents', label: 'Hand it to an agent with access' };
  const html = app.stageTrackerDelegatePlanHtml(app.stageTrackerDelegatePlanView([{
    ref: 'hivecommons/hive#251',
    summary: 'Do what it asks, yourself: x',
    cannot: true,
    owner_action: { action: 'decide:owner-will-do', label: 'I will do it' },
    alternatives: [step],
  }], ''));
  assert.ok(html.includes(app.stageTrackerOwnerStepButtonHtml(step, app.hiveDialogEscape)));
});

// hivecommons/hive#27736: the question, its options, the recommended one with
// its evidence.
test('an ask is shown as a choice', () => {
  const app = load();
  const html = app.stageTrackerDelegatePlanHtml(app.stageTrackerDelegatePlanView([{ ref: 'acme/api#7', summary: 'Go with option B.', question: 'Which <store>?',
    choices: [{ text: 'Option A: keep SQLite' }, { text: 'Option B: move to Postgres', recommended: true, evidence: 'the issue recommends it' }] }], ''));
  assert.ok(html.includes('Which &lt;store>?'));
  assert.ok(html.includes('<li>Option A: keep SQLite</li>'));
  assert.ok(html.includes('<li data-recommended="true">Option B: move to Postgres <strong>(recommended)</strong><br><span class="muted-xs">the issue recommends it</span></li>'));
  assert.ok(!app.stageTrackerDelegatePlanHtml(app.stageTrackerDelegatePlanView([{ ref: 'acme/api#7', summary: 'Close it.' }], '')).includes('Your options'));
});
