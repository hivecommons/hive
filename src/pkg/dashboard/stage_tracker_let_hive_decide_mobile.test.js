// "Let hive decide" on the phone layout of the dashboard. Runs the shipped
// preview dialog (stageTrackerDelegatePlanDialog) and the decision popover
// wiring from static-src against a small stand-in DOM, at phone width and at
// desktop width:
//   - the preview opens at once with the "Asking the hive…" spinner, then
//     shows the hive's recommendation; on a phone it is the full-screen sheet
//   - a failed, empty or undrawable plan reads as an inline error with Retry,
//     never a blank panel or a spinner that never ends
//   - a tap on the "Needs human" trigger opens the popover and leaves it open
//     (the press's own focus no longer pins it so the click closes it)
//   - closing the popover to run Let hive decide does not reopen it behind
//     the preview
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const src = name => fs.readFileSync(path.join(__dirname, 'static-src', 'js', name + '.js'), 'utf8');
const actions = src('tracker-actions');
const dialogs = src('tooltips-dialogs');

// A top-level `function name(...) {...}` (optionally async) by brace matching.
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
// A one-line `const NAME = ...;`.
function constLine(source, name) {
  const m = source.match(new RegExp('^\\s*const ' + name + ' = .*;$', 'm'));
  assert.ok(m, name + ' not found');
  return m[0].trim();
}

const PLAN_CONSTS = [
  'STAGE_TRACKER_PLAN_BUTTON_DELEGATE', 'STAGE_TRACKER_PLAN_BUTTON_MERGE', 'STAGE_TRACKER_PLAN_MERGE_ACTIONS',
  'STAGE_TRACKER_PLAN_TITLE', 'STAGE_TRACKER_PLAN_EYEBROW', 'STAGE_TRACKER_PLAN_NEXT_MAX', 'STAGE_TRACKER_PLAN_TITLE_MAX',
  'STAGE_TRACKER_PLAN_ACTOR_PX', 'STAGE_TRACKER_PLAN_RAILS', 'STAGE_TRACKER_PLAN_MERGE_WHY', 'STAGE_TRACKER_PLAN_SKELETON_LINES', 'STAGE_TRACKER_PLAN_RETRY',
  'STAGE_TRACKER_PLAN_BUTTONS_OPEN', 'STAGE_TRACKER_PLAN_NO_PREVIEW_NO_DECISION', 'STAGE_TRACKER_SHEET_QUERY',
];
const PLAN_FUNCS = [
  'stageTrackerIsPhoneSheet', 'stageTrackerPlanSentence', 'stageTrackerPlanTruncate', 'stageTrackerDelegatePlanView',
  'stageTrackerPlanClankers', 'stageTrackerPlanActorFacts', 'stageTrackerPlanActorTitle', 'stageTrackerPlanActorFace',
  'stageTrackerPlanClankersHtml', 'stageTrackerDelegatePlanHtml', 'stageTrackerDelegatePlanMergeAction', 'stageTrackerDelegatePlanOffersMerge',
  'stageTrackerDelegatePlanMergeLabel', 'stageTrackerDelegatePlanMergeable', 'stageTrackerDelegatePlanMergeReason',
  'stageTrackerDelegatePlanSkeletonContent', 'stageTrackerDelegatePlanSkeletonHtml', 'stageTrackerDelegatePlanHiveLabel',
  'stageTrackerDelegatePlanFailureLines', 'stageTrackerDelegatePlanRetryable', 'stageTrackerDelegatePlanErrorContent',
  'stageTrackerDelegatePlanResult', 'stageTrackerDelegatePlanDialog',
];

// A stand-in element: classes, attributes, listeners, focus count, and an
// innerHTML string the assertions read.
function el(cls) {
  const classes = new Set(String(cls || '').split(' ').filter(Boolean));
  const e = {
    attrs: {}, listeners: {}, focused: 0, hidden: false, disabled: false, parentNode: null, innerHTML: '', textContent: '',
    classList: { add: c => classes.add(c), remove: c => classes.delete(c), contains: c => classes.has(c), toggle: (c, on) => (on ? classes.add(c) : classes.delete(c)) },
    setAttribute(k, v) { this.attrs[k] = String(v); }, removeAttribute(k) { delete this.attrs[k]; }, getAttribute(k) { return k in this.attrs ? this.attrs[k] : null; },
    addEventListener(t, h) { (this.listeners[t] = this.listeners[t] || []).push(h); },
    focus() { this.focused++; },
  };
  return e;
}

// Load the dialog into a fresh context at phone or desktop width.
function page(phone) {
  const parts = {};
  const overlay = el('hive-dialog-overlay');
  const body = { appendChild(node) { node.parentNode = body; } };
  let currentOverlay = null;
  const wired = [];
  const ctx = vm.createContext({
    Array, Promise, String, JSON, Object, Error,
    window: { matchMedia: q => ({ matches: phone && q === '(max-width: 640px), ((pointer: coarse) and (max-width: 820px))' }) },
    document: {
      body,
      activeElement: null,
      createElement() {
        // The overlay answers querySelector from the markup it was given.
        const o = overlay;
        o.querySelector = sel => {
          if (!parts[sel]) {
            const cls = { '.ham-plan-dialog': 'hive-dialog ham-plan-dialog', '.ham-plan-content': 'ham-plan-content', '.primary': 'primary', '.ham-plan-merge': 'ham-plan-merge', '.cancel': 'cancel' }[sel];
            if (!cls) return null;
            parts[sel] = el(cls);
            if (sel === '.primary') { parts[sel].disabled = true; }
            if (sel === '.ham-plan-content') {
              const c = parts[sel];
              c.querySelector = s => (s === '.ham-plan-retry' && c.innerHTML.includes('ham-plan-retry') ? (c.retry = c.retry || el('ham-plan-retry')) : null);
            }
          }
          return parts[sel];
        };
        currentOverlay = o;
        return o;
      },
    },
    hiveDialogEscape: new Function('return ' + fn(dialogs, 'hiveDialogEscape'))(),
    hiveRememberModalOpen: o => o,
    hiveWireDialog: (o, resolve, cancelValue, okSel, cancelSel, submit) => {
      const close = v => { o.parentNode = null; resolve(v); };
      wired.push({ overlay: o, submit, close });
      return close;
    },
    stageTrackerSentinelAlertChipHtml: f => '<span class="ham-plan-chip" title="' + f + '">⚠ Sentinel</span>',
    STAGE_TRACKER_SENTINEL_TIP: 'Sentinel flagged security-relevant changes',
    STAGE_TRACKER_ACTION_LABELS: { 'decide:queue-merge': 'Approve and let hive merge', 'decide:merge-now': 'Merge PR…' },
    location: { host: 'hive.example' },
  });
  vm.runInContext(PLAN_CONSTS.map(n => constLine(actions, n)).join('\n') + '\n' + PLAN_FUNCS.map(n => fn(actions, n)).join('\n') +
    '\nthis.api = { stageTrackerDelegatePlanDialog, stageTrackerDelegatePlanResult, stageTrackerDelegatePlanSkeletonHtml };', ctx);
  return { api: ctx.api, parts, overlay: () => currentOverlay, wired };
}

const tick = () => new Promise(r => setImmediate(r));
const plan = { ref: 'o/r#7', number: 7, would: 'approve', summary: 'Approve o/r#7 as it is.', why: 'CI is green and the reviewer found nothing blocking.', consequences: ['The merge queue merges it'], alternatives: [] };
const subject = 'o/r#7 · Raise retries';

function deferred() {
  let resolve, reject;
  const promise = new Promise((a, b) => { resolve = a; reject = b; });
  return { promise, resolve, reject };
}

for (const phone of [true, false]) {
  const layout = phone ? 'phone' : 'desktop';

  test(layout + ': the preview shows the spinner at once, then the recommendation', async () => {
    const p = page(phone);
    const d = deferred();
    const picked = p.api.stageTrackerDelegatePlanDialog(() => d.promise, '', { subject, caption: 'Asking the hive…' });
    const html = p.overlay().innerHTML;
    // Phone: the content is the .modal-scroll body, so hiveWireDialog makes
    // it the full-screen sheet. Desktop keeps the centred dialog.
    assert.equal(html.includes('class="ham-plan-content modal-scroll"'), phone, html);
    assert.equal(html.includes('class="ham-plan-content"'), !phone, html);
    const content = p.parts['.ham-plan-content'];
    const dlg = p.parts['.ham-plan-dialog'];
    const primary = p.parts['.primary'];
    // While the request runs: the dashboard's spinner, the caption, a live region.
    assert.ok(content.innerHTML.includes('<span class="toast-spinner cue-acting-spin" aria-hidden="true"></span> Asking the hive…'), content.innerHTML);
    assert.ok(content.innerHTML.includes('role="status" aria-live="polite"'), content.innerHTML);
    assert.ok(content.innerHTML.includes(subject), 'the subject is there before the plan lands');
    assert.equal(dlg.getAttribute('aria-busy'), 'true');
    assert.equal(primary.disabled, true, 'Let hive do that waits for the plan');
    d.resolve([plan]);
    await tick();
    assert.ok(content.innerHTML.includes('Approve o/r#7 as it is.'), content.innerHTML);
    assert.ok(content.innerHTML.includes('CI is green and the reviewer found nothing blocking.'), content.innerHTML);
    assert.ok(content.innerHTML.includes('The merge queue merges it'), content.innerHTML);
    assert.ok(!content.innerHTML.includes('toast-spinner'), 'the spinner is gone once the plan is in');
    assert.equal(dlg.getAttribute('aria-busy'), null);
    assert.equal(primary.disabled, false, 'Let hive do that is live');
    assert.ok(primary.focused > 0, 'focus moves to Let hive do that');
    p.wired[0].submit(p.wired[0].close);
    assert.deepEqual(JSON.parse(JSON.stringify(await picked)), { chosen: 'Let hive do that · previewed approve' });
  });

  test(layout + ': a failed request shows the error with Retry, and Retry fills the preview', async () => {
    const p = page(phone);
    let call = 0;
    const second = deferred();
    p.api.stageTrackerDelegatePlanDialog(() => (++call === 1 ? Promise.reject(new Error('Load failed')) : second.promise), '', { subject });
    await tick();
    const content = p.parts['.ham-plan-content'];
    assert.ok(content.innerHTML.includes('role="alert"') && content.innerHTML.includes('Load failed'), content.innerHTML);
    assert.ok(content.innerHTML.includes('ham-plan-retry'), 'Retry is offered: ' + content.innerHTML);
    assert.ok(!content.innerHTML.includes('toast-spinner'), 'no spinner left behind');
    assert.ok(content.retry && content.retry.focused > 0, 'Retry takes focus');
    assert.equal(p.parts['.primary'].disabled, true, 'nothing is decided without a preview');
    // Retry: the spinner comes back while the second request runs.
    content.listeners.click[0]({ target: { closest: s => (s === '.ham-plan-retry' ? content.retry : null) }, preventDefault() {} });
    assert.ok(content.innerHTML.includes('Asking the hive…'), content.innerHTML);
    second.resolve([plan]);
    await tick();
    assert.ok(content.innerHTML.includes('Approve o/r#7 as it is.'), content.innerHTML);
  });

  test(layout + ': an empty or undrawable plan reads as an error, never a blank panel', async () => {
    for (const reply of [[], null, [{ ref: 'o/r#7', error: 'HTTP 500', status: 500, reason: 'http' }], [Object.assign({}, plan, { consequences: 5 })]]) {
      const p = page(phone);
      p.api.stageTrackerDelegatePlanDialog(() => Promise.resolve(reply), '', { subject });
      await tick();
      const content = p.parts['.ham-plan-content'];
      assert.ok(content.innerHTML.includes('class="ham-plan-error" role="alert"'), JSON.stringify(reply) + ' → ' + content.innerHTML);
      assert.ok(content.innerHTML.includes('Could not preview'), content.innerHTML);
      assert.ok(!content.innerHTML.includes('toast-spinner'), 'the spinner never sticks');
      assert.equal(p.parts['.ham-plan-dialog'].getAttribute('aria-busy'), null);
    }
  });
}

test('stageTrackerDelegatePlanResult never throws and keeps the buttons out of the content', () => {
  const p = page(true);
  const ok = p.api.stageTrackerDelegatePlanResult(subject, '', [plan]);
  assert.ok(ok.view && ok.would === 'approve');
  assert.ok(!ok.html.includes('hive-dialog-buttons'), ok.html);
  const bad = p.api.stageTrackerDelegatePlanResult(subject, '', [Object.assign({}, plan, { consequences: 5 })]);
  assert.equal(bad.view, undefined);
  assert.ok(bad.html.includes('the preview could not be drawn'), bad.html);
});

// ---- the decision popover on a touch screen ----

function wirePop() {
  const opened = [];
  const wire = new Function('stageTrackerOpenDecisionPop', 'stageTrackerDecisionPopLeave', 'stageTrackerCloseDecisionPop',
    'const _stageTrackerDecisionPop = null;\n' + constLine(actions, 'STAGE_TRACKER_DECISION_PRESS_FOCUS_MS') + '\n' + fn(actions, 'stageTrackerWireDecisionPop') + ';return stageTrackerWireDecisionPop;')(
    (b, pin) => opened.push(pin), () => {}, () => {});
  const listeners = {};
  const button = { dataset: { hamDecision: 'o/r/pr#7' }, closest: s => (s === '.ham-decision-trigger' ? button : null) };
  wire({ addEventListener: (t, h) => { listeners[t] = h; }, contains: t => t === button });
  const ev = extra => Object.assign({ target: button, pointerType: 'touch', preventDefault() {}, stopPropagation() {} }, extra);
  return { opened, listeners, button, ev };
}

test('phone: a tap on the Needs human trigger opens the popover through the click, not its own focus', () => {
  const { opened, listeners, ev } = wirePop();
  // A tap: pointerdown, then the focus it causes, then the click.
  listeners.pointerdown(ev());
  listeners.focusin(ev());
  assert.deepEqual(opened, [], 'the press focus does not pin the popover (the click would then toggle it shut)');
  listeners.click(ev());
  assert.deepEqual(opened, [{ focus: true }], 'the click opens it with focus on Let hive decide');
});

test('desktop: keyboard focus still pins the popover; a refocus after closing does not reopen it', () => {
  const { opened, listeners, button, ev } = wirePop();
  listeners.focusin(ev({ pointerType: undefined }));
  assert.deepEqual(opened, [true], 'Tab onto the trigger opens and pins it');
  opened.length = 0;
  listeners.pointerover(ev({ pointerType: 'mouse' }));
  assert.deepEqual(opened, [false], 'mouse hover still opens it unpinned');
  opened.length = 0;
  button._hamDecisionRefocus = true;
  listeners.focusin(ev({ pointerType: undefined }));
  assert.deepEqual(opened, [], 'focus handed back by the popover itself does not reopen it');
});

test('closing the popover hands focus back to the trigger marked as a refocus', () => {
  const trig = { attrs: {}, setAttribute(k, v) { this.attrs[k] = v; }, focus() { this.duringFocus = this._hamDecisionRefocus; } };
  const noop = () => {};
  const close = new Function('document', 'window', 'stageTrackerDecisionTrigger',
    'let _stageTrackerDecisionPop = { key: "o/r/pr#7", timer: 0, el: { parentNode: null }, onAway() {}, onKey() {} };\n' + fn(actions, 'stageTrackerCloseDecisionPop') + ';return stageTrackerCloseDecisionPop;')(
    { removeEventListener: noop }, { removeEventListener: noop }, () => trig);
  close(true);
  assert.equal(trig.duringFocus, true, 'the trigger knows the focus is a refocus while it lands');
  assert.equal(trig._hamDecisionRefocus, false, 'and forgets it right after');
  assert.equal(trig.attrs['aria-expanded'], 'false');
});
