// One adopt offer, one word, one look (2026-12-21).
//
// The same "Adopt now — hive takes it over" affordance showed up as an inline
// row button, a ⋯ menu entry and a chip, with three different labels
// ("Adopt now — hive takes it over…", "Adopt (hive takes over)…", "adopt?"),
// two tints (danger on the buttons, warn on the chip) and no shared class.
// These tests pin the consolidation: one label constant, one presence
// predicate, one .ham-adopt class family, and every render location drawing
// its word from that one place.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const source = name => fs.readFileSync(path.join(__dirname, 'static-src/js', name + '.js'), 'utf8');
// Top-level declarations in these files close at "\n    }" / "\n    };".
const declaration = (file, header) => {
  const found = source(file).match(new RegExp(header.replace(/[.*+?^${}()|[\]\\]/g, '\\$&') + '[\\s\\S]*?\\n    \\};?'));
  assert.ok(found, file + ': ' + header);
  return found[0];
};
const fn = (file, name) => declaration(file, 'function ' + name + '(');
const constLine = (file, name) => {
  const found = source(file).match(new RegExp('const ' + name + ' = [^\\n]+'));
  assert.ok(found, file + ': const ' + name);
  return found[0];
};

const esc = value => String(value).replace(/[&<>"']/g, ch => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[ch]));

function load() {
  const ctx = vm.createContext({
    console,
    esc,
    stageTrackerPresenceInPillHtml: (item, text) => `<span class="ham-presence ham-presence-offline"></span>${esc(text)}`,
    stageTrackerPresenceTip: () => '',
    stageTrackerReworkJoinTip: (tip) => tip,
    stageTrackerReworkSuffix: (text) => text,
    stageTrackerRefOf: item => item.repo + '#' + item.number,
    stageTrackerItemKey: item => item.repo + '/' + item.kind + '/' + item.number,
    stageTrackerActionOpensGitHub: () => false,
    stageTrackerActionText: action => String(action.label),
    stageTrackerDecisionOf: () => null,
    STAGE_TRACKER_WHY_WRITE: 'sign in',
  });
  for (const text of [
    constLine('tracker-words', 'STAGE_TRACKER_ADOPT_LABEL'),
    constLine('tracker-words', 'STAGE_TRACKER_ADOPT_NOW_CONSEQUENCE'),
    constLine('tracker-words', 'STAGE_TRACKER_ADOPTION_QUEUED_CHIP'),
    declaration('tracker-actions', 'const STAGE_TRACKER_ACTION_LABELS'),
    declaration('tracker-actions', 'const STAGE_TRACKER_ACTION_CONSEQUENCES'),
  ]) vm.runInContext(text, ctx);
  for (const [file, name] of [
    ['tracker-words', 'stageTrackerAdoptionTip'],
    ['tracker-words', 'stageTrackerAdoptOffered'],
    ['tracker-words', 'stageTrackerTakeoverAdoptNowOffered'],
    ['tracker-words', 'stageTrackerAdoptNowOffered'],
    ['tracker-words', 'stageTrackerAdoptAction'],
    ['tracker-words', 'stageTrackerActionToneClass'],
    ['tracker-words', 'stageTrackerAdoptionQueued'],
    ['tracker-words', 'stageTrackerAdoptionChipText'],
    ['tracker-words', 'stageTrackerAdoptPillHtml'],
    ['tracker-words', 'stageTrackerAdoptionChipHtml'],
    ['tracker-actions', 'stageTrackerLeadPillHtml'],
    ['tracker-actions', 'stageTrackerMenuTextHtml'],
    ['tracker-actions', 'stageTrackerMenuItemHtml'],
    ['tracker-actions', 'stageTrackerAdoptNowConfirm'],
  ]) vm.runInContext(fn(file, name), ctx);
  // const bindings stay lexical in a vm context; export the two the test
  // reads directly.
  vm.runInContext('globalThis.STAGE_TRACKER_ADOPT_LABEL = STAGE_TRACKER_ADOPT_LABEL; globalThis.STAGE_TRACKER_ACTION_LABELS = STAGE_TRACKER_ACTION_LABELS;', ctx);
  return ctx;
}

const ctx = load();

// Two payload spellings of the same offer: the maintainer-policy adoption
// action and the takeover clock's forced adoption.
const byPolicy = { kind: 'pr', repo: 'o/r', number: 1, adoption: { author: 'ann', due: true, blocked_by: 'author-is-maintainer', policy: 'ask', action: 'decide:adopt', text: 'waiting on @ann (maintainer, offline 26h) — adopt?' } };
const byTakeover = { kind: 'pr', repo: 'o/r', number: 2, takeover: { author: 'bob', adopt_now: true, grace_elapsed: true } };
const waiting = { kind: 'pr', repo: 'o/r', number: 3, adoption: { author: 'cid', due: false, text: 'waiting on @cid (online, 1 nudge)' } };

test('one word: the shared adopt label and both decision ids agree', () => {
  assert.equal(ctx.STAGE_TRACKER_ADOPT_LABEL, 'Adopt now');
  assert.equal(ctx.STAGE_TRACKER_ACTION_LABELS['decide:adopt'], ctx.STAGE_TRACKER_ADOPT_LABEL);
  assert.equal(ctx.STAGE_TRACKER_ACTION_LABELS['decide:adopt-now'], ctx.STAGE_TRACKER_ADOPT_LABEL);
  assert.equal(ctx.stageTrackerAdoptAction({ id: 'decide:adopt' }), true);
  assert.equal(ctx.stageTrackerAdoptAction({ id: 'decide:adopt-now' }), true);
  assert.equal(ctx.stageTrackerAdoptAction({ id: 'decide:reroute' }), false);
});

test('one presence predicate: the chip exists for both payload spellings and neither when spent', () => {
  assert.equal(ctx.stageTrackerAdoptNowOffered(byPolicy), true);
  assert.equal(ctx.stageTrackerAdoptNowOffered(byTakeover), true);
  assert.equal(ctx.stageTrackerAdoptNowOffered(waiting), false);
  assert.equal(ctx.stageTrackerAdoptNowOffered({ kind: 'pr', takeover: { adopt_now: true, forced_by: 'owner' } }), false, 'a queued Adopt now is spent');
  assert.equal(ctx.stageTrackerAdoptNowOffered({ kind: 'pr', takeover: { adopt_now: false, adopt_now_reason: 'release the hold first' } }), false);
});

test('one chip: the badge draws the shared word and class for both spellings', () => {
  for (const [name, item] of [['policy', byPolicy], ['takeover', byTakeover]]) {
    const html = ctx.stageTrackerAdoptionChipHtml(item);
    assert.ok(html.includes('class="ham-badge ham-adopt"'), name + ': the one chip class: ' + html);
    assert.ok(html.includes('>' + ctx.STAGE_TRACKER_ADOPT_LABEL + '<'), name + ': the one word: ' + html);
    assert.ok(!html.includes('ham-badge-adoption') && !html.includes('adopt?'), name + ': no second adopt chip: ' + html);
  }
  assert.ok(!ctx.stageTrackerAdoptionChipHtml(waiting).includes('ham-adopt'), 'a waiting row keeps its status chip, not the offer');
  assert.ok(ctx.stageTrackerAdoptionChipHtml(waiting).includes('ham-badge-adoption'), 'the status chip keeps the warn tint');
  assert.equal(ctx.stageTrackerAdoptionChipHtml({ kind: 'pr', repo: 'o/r', number: 9 }), '');
  // The plain-chip aria-label reads the constant, not a second literal.
  assert.ok(ctx.stageTrackerAdoptionChipHtml(byPolicy).includes('aria-label="Adopt now — waiting on @ann'), 'the pill aria-label reads the shared word: ' + ctx.stageTrackerAdoptionChipHtml(byPolicy));
});

test('one inline button: the shared word, tone and class family', () => {
  const action = { id: 'decide:adopt-now', label: ctx.STAGE_TRACKER_ACTION_LABELS['decide:adopt-now'] + '…', danger: true };
  const html = ctx.stageTrackerLeadPillHtml(byTakeover, action);
  assert.ok(html.includes('class="ham-lead-act ham-menu-danger ham-adopt"'), 'the inline lead uses the shared family: ' + html);
  assert.ok(html.includes('>' + ctx.STAGE_TRACKER_ADOPT_LABEL + '…<'), 'the inline lead uses the shared word: ' + html);
  assert.ok(html.includes('data-ham-act="decide:adopt-now"'), 'the action id is unchanged: ' + html);
});

test('one menu entry: the shared word, tone and class family', () => {
  const action = { id: 'decide:adopt', label: ctx.STAGE_TRACKER_ACTION_LABELS['decide:adopt'] + '…', hint: 'adoption' };
  const html = ctx.stageTrackerMenuItemHtml(action);
  assert.ok(html.includes('class="ham-menu-item ham-menu-danger ham-adopt ham-menu-item-hinted"'), 'the menu item uses the shared family: ' + html);
  assert.ok(html.includes('>' + ctx.STAGE_TRACKER_ADOPT_LABEL + '…<'), 'the menu item uses the shared word: ' + html);
  assert.ok(!html.includes('adopt?') && !html.includes('hive takes it over'), 'the menu entry carries no second wording: ' + html);
  assert.ok(html.includes('data-ham-act="decide:adopt"'), 'the action id is unchanged: ' + html);
});

test('one dialog: title and primary use the shared word', () => {
  const dialog = ctx.stageTrackerAdoptNowConfirm('o/r#2', false, '');
  assert.equal(dialog.title, ctx.STAGE_TRACKER_ADOPT_LABEL);
  assert.equal(dialog.confirmLabel, ctx.STAGE_TRACKER_ADOPT_LABEL);
  assert.equal(dialog.danger, true);
  assert.ok(dialog.message.includes('The hive takes the PR over, not you'), 'the takeover sentence stays in the body: ' + dialog.message);
});

test('one code path: the label is defined once and the old variants are gone', () => {
  const words = source('tracker-words');
  const actions = source('tracker-actions');
  const strip = source('tracker-row-strip');
  assert.equal((words.match(/const STAGE_TRACKER_ADOPT_LABEL = /g) || []).length, 1, 'one definition');
  for (const stale of ['Adopt now — hive takes it over', 'Adopt (hive takes over)', "return 'adopt?'", 'ham-badge-adoption-ask']) {
    assert.ok(!words.includes(stale) && !actions.includes(stale), 'no stale variant ' + JSON.stringify(stale));
  }
  assert.ok(actions.includes("'decide:adopt': STAGE_TRACKER_ADOPT_LABEL"), 'the menu label reads the constant');
  assert.ok(actions.includes("'decide:adopt-now': STAGE_TRACKER_ADOPT_LABEL"), 'the button label reads the constant');
  assert.ok(strip.includes("adopt: STAGE_TRACKER_ADOPT_LABEL, 'adopt-now': STAGE_TRACKER_ADOPT_LABEL"), 'the acted badge reads the constant');
  // The two payload spellings never draw two menu entries.
  assert.ok(actions.includes('adoptsNow') && actions.includes('!adoptsNow'), 'the row action dedupes the two adopt ids');
  // ...on the server-option path too: stageTrackerLeadActions skips the
  // policy decide:adopt when the takeover offer is live, and a server
  // decide:adopt-now on a row that renders the hand-built takeover entry.
  assert.ok(actions.includes("o.action === 'decide:adopt' && adoptTakenOver"), 'the policy server option is skipped when the takeover offer is live');
  assert.ok(actions.includes("o.action === 'decide:adopt-now' && rowHasTakeover"), 'the takeover server option is skipped on a row that renders the hand-built entry');
  // ...and on the hand-built takeover path when the offer is NOT live: the
  // policy ask rendered above is the one entry, so the takeover's disabled
  // duplicate yields to it instead of drawing a second "Adopt now".
  assert.ok(actions.includes("a.id === 'decide:adopt-now' && out.some(x => x.id === 'decide:adopt')"), 'the hand-built takeover entry yields to the policy ask when the takeover offer is not live');
});
