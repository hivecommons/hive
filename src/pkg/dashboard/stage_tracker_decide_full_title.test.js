// The title of the thing being decided is shown in full (operator report:
// the "Let hive decide" dialog header read "hivecommons/pluk#574 ·
// fix(watch): exit capture mode after sustained…" — cut mid-word, so the
// operator could not read what they were deciding on). This runs the shipped
// pure builders for the preview dialog, the Needs human decision popover and
// the row action menu, and checks the shipped CSS wraps rather than clips.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const actions = fs.readFileSync(path.join(__dirname, 'static-src', 'js', 'tracker-actions.js'), 'utf8');
const css = fs.readFileSync(path.join(__dirname, 'static-src', 'css', 'tracker.css'), 'utf8');
const dialogCSS = fs.readFileSync(path.join(__dirname, 'static-src', 'css', 'config-dialog.css'), 'utf8');

// The pluk#574 shape: 80+ characters, longer than the old 48-char budget.
const LONG_TITLE = 'fix(watch): exit capture mode after sustained stream disconnect and reclaim the preview pipe';
const REF = 'hivecommons/pluk#574';
const ELLIPSIS = '…';

function fn(source, name) {
  let start = source.indexOf('function ' + name + '(');
  assert.ok(start >= 0, name + ' not found');
  if (source.slice(start - 6, start) === 'async ') start -= 6;
  let i = source.indexOf('{', source.indexOf(')', start));
  let depth = 0;
  for (; i < source.length; i++) {
    if (source[i] === '{') depth++;
    else if (source[i] === '}' && --depth === 0) return source.slice(start, i + 1);
  }
  throw new Error('unbalanced ' + name);
}
function constLine(source, name) {
  const m = source.match(new RegExp('^\\s*const ' + name + ' = .*;$', 'm'));
  assert.ok(m, name + ' not found');
  return m[0].trim();
}
function cssRule(selector, sheet) {
  const source = sheet || css;
  // Match a rule that starts at the beginning of a line, so a combined
  // selector (".ham-row, .ham-decision-pop {") or a scoped media rule
  // (".ham-menu-sheet .ham-menu-head {") does not stand in for it.
  const m = new RegExp('^\\s*' + selector.replace(/[.*+?^${}()|[\]\\]/g, '\\$&') + '\\s*\\{([^}]*)\\}', 'm').exec(source);
  assert.ok(m, selector + ' rule not found');
  return m[1];
}

const src = [
  'function esc(s) { return String(s == null ? "" : s).replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;"); }',
  'const STAGE_TRACKER_SENTINEL_TIP = "Sentinel flagged security-relevant changes";',
  'const STAGE_TRACKER_HUMAN_MERGE_STAGE = 90;',
  'const STAGE_TRACKER_GITHUB_MARK = "↗";',
  'function stageTrackerActionOpensGitHub() { return false; }',
  'function agentNowAgo() { return "1m ago"; }',
  'function stageTrackerPlanClankers() { return []; }',
  'function stageTrackerDelegatePlanMergeable() { return true; }',
  'function stageTrackerDelegatePlanMergeReason() { return ""; }',
  'function stageTrackerDelegatePlanOffersMerge() { return false; }',
  'function stageTrackerDelegatePlanMergeAction() { return ""; }',
  'function stageTrackerDelegatePlanMergeLabel() { return ""; }',
  'function stageTrackerMenuHasHints() { return false; }',
  'function stageTrackerMenuItemHtml() { return ""; }',
  constLine(actions, 'STAGE_TRACKER_PLAN_TITLE'),
  constLine(actions, 'STAGE_TRACKER_PLAN_BUTTON_DELEGATE'),
  constLine(actions, 'STAGE_TRACKER_PLAN_NEXT_MAX'),
  constLine(actions, 'STAGE_TRACKER_PLAN_RAILS'),
  constLine(actions, 'STAGE_TRACKER_PLAN_MERGE_WHY'),
  fn(actions, 'stageTrackerRefOf'),
  fn(actions, 'stageTrackerActionText'),
  fn(actions, 'stageTrackerPopWhySentence'),
  fn(actions, 'stageTrackerPlanSentence'),
  fn(actions, 'stageTrackerDelegatePlanView'),
  fn(actions, 'stageTrackerDelegatePlanSubject'),
  fn(actions, 'stageTrackerDecisionPopHtml'),
  fn(actions, 'stageTrackerMenuHtml'),
  `return {
    planView: stageTrackerDelegatePlanView,
    planSubject: stageTrackerDelegatePlanSubject,
    decisionPopHtml: stageTrackerDecisionPopHtml,
    menuHtml: stageTrackerMenuHtml,
  };`,
].join('\n');
const api = new Function(src)();

test('the pluk#574 title is longer than the old 48-character budget', () => {
  assert.ok(LONG_TITLE.length >= 80, 'fixture is 80+ characters, got ' + LONG_TITLE.length);
});

test('the Let hive decide preview shows the full title, with no ellipsis', () => {
  const item = { repo: 'hivecommons/pluk', number: 574, kind: 'pr', title: LONG_TITLE };
  // Before the plan lands: the skeleton's subject.
  const skeletonSubject = api.planSubject([item]);
  assert.equal(skeletonSubject, REF + ' · ' + LONG_TITLE);
  assert.ok(!skeletonSubject.includes(ELLIPSIS), 'the skeleton subject carries no ellipsis: ' + skeletonSubject);
  // Once the plan lands: the filled dialog's subject.
  const view = api.planView([{ ref: REF, number: 574, title: LONG_TITLE, summary: 'Approve it', consequences: [] }], '', {});
  assert.equal(view.subject, REF + ' · ' + LONG_TITLE);
  assert.ok(!view.subject.includes(ELLIPSIS), 'the dialog subject carries no ellipsis: ' + view.subject);
  assert.ok(view.subject.includes(LONG_TITLE), 'the whole title renders');
});

test('the Needs human decision popover shows the full title, with no ellipsis', () => {
  const item = {
    repo: 'hivecommons/pluk', number: 574, kind: 'pr', title: LONG_TITLE,
    decision_needed: { question: 'Approve or send back?' }, modifiers: ['needs-human'],
  };
  const html = api.decisionPopHtml(item, [{ id: 'decide:delegate', label: 'Let hive decide', enabled: true }], Date.now(), '');
  assert.ok(html.includes(REF + ' · ' + LONG_TITLE), 'the header carries the full title: ' + html);
  assert.ok(!html.includes(ELLIPSIS), 'the popover renders no ellipsis: ' + html);
  assert.ok(html.includes('title="' + REF + ' · ' + LONG_TITLE + '"'), 'the full text stays in the title attribute');
});

test('the row action menu head shows the full title, with no ellipsis', () => {
  const head = REF + ' · ' + LONG_TITLE;
  const html = api.menuHtml([], head);
  assert.ok(html.includes('>' + head + '</div>'), 'the menu head carries the full title: ' + html);
  assert.ok(!html.includes(ELLIPSIS), 'the menu head renders no ellipsis: ' + html);
  assert.ok(html.includes('title="' + head + '"'), 'the full text stays in the title attribute');
});

test('the title surfaces wrap at any width instead of clipping', () => {
  // Phone-width fixture: the decision popover and plan subject must wrap,
  // never clip with nowrap/text-overflow, and the popover scrolls if the
  // wrapped title would leave the viewport.
  for (const selector of ['.ham-decision-head', '.ham-menu-head']) {
    const rule = cssRule(selector);
    assert.ok(!/text-overflow\s*:\s*ellipsis/.test(rule), selector + ' must not clip with an ellipsis: ' + rule);
    assert.ok(!/white-space\s*:\s*nowrap/.test(rule), selector + ' must not force one line: ' + rule);
    assert.ok(/white-space\s*:\s*normal/.test(rule) || /overflow-wrap\s*:\s*anywhere/.test(rule), selector + ' must wrap: ' + rule);
  }
  const pop = cssRule('.ham-decision-pop');
  assert.ok(/max-height\s*:/.test(pop) && /overflow-y\s*:\s*auto/.test(pop), 'the popover scrolls rather than overflowing the viewport: ' + pop);
  const subject = cssRule('.ham-plan-subject');
  assert.ok(/flex-wrap\s*:\s*wrap/.test(subject) && /overflow-wrap\s*:\s*anywhere/.test(subject), 'the dialog subject wraps: ' + subject);
  // The shared dialog heading (request-changes, hold, approve-as-is) has no clamp.
  const heading = cssRule('.hive-dialog-title', dialogCSS);
  assert.ok(!/text-overflow|white-space\s*:\s*nowrap/.test(heading), 'the sibling dialogs do not clip their heading: ' + heading);
});
