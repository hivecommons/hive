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
  vm.runInContext(consts + '\n' + ['stageTrackerPlanSentence', 'stageTrackerDelegatePlanView', 'stageTrackerDelegatePlanHtml', 'stageTrackerRunOwnerStep'].map(fn).join('\n'), ctx);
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

test('the click is the confirmation; only a step that needs words asks for them', async () => {
  const app = load();
  await app.stageTrackerRunOwnerStep([{}], { action: 'decide:close-wontfix' }, 'Close as stale');
  await app.stageTrackerRunOwnerStep([{}], { action: 'decide:direction' }, 'x');
  await app.stageTrackerRunOwnerStep([{}], { action: 'open:app-settings', url: 'https://example.test/app' }, 'x');
  assert.deepEqual(app.calls, [['run', 'decide:close-wontfix', 'Close as stale'], ['row', 'decide:direction'], ['open', 'https://example.test/app']]);
});
