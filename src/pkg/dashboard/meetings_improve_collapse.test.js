// Betty improvement is a collapsible section inside the Meetings area, not a
// permanently expanded list. It reuses the dashboard's section-card contract
// (.dash-card-header / .section-header-toggle / .section-chevron,
// aria-expanded + aria-controls, toggleSection() for the animation), starts
// collapsed on every load with no persisted state, keeps the fetch error
// visible while folded, and bounds the candidate list behind "Show more".
// The functions are lifted out of the shipped index.html so this runs against
// the source that actually ships.
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');

function pick(re, what) {
  const m = html.match(re);
  assert.ok(m, what + ' not found in index.html');
  return m[0];
}

const block = pick(
  /const MEETINGS_IMPROVE_SECTION_ID = [\s\S]*?\n    async function loadMeetingsImprove\(\) \{[\s\S]*?\n    \}\n/,
  'Betty improvement block');

// The block keeps its state in module-local lets; export every entry point the
// page and the tests use.
const src = block + '\nmodule.exports = {' +
  ' MEETINGS_IMPROVE_PAGE, MEETINGS_IMPROVE_SECTION_ID, MEETINGS_IMPROVE_BODY_ID,' +
  ' MEETINGS_IMPROVE_HEADER_ID, MEETINGS_IMPROVE_SUMMARY_ID, MEETINGS_IMPROVE_MORE_ID,' +
  ' meetingsImproveSummaryText, meetingsImproveBodyHtml, meetingsImproveCardHtml,' +
  ' meetingsImproveEmptyLineHtml, meetingsImproveMarkup, meetingsImproveApplyOpenState,' +
  ' meetingsImproveToggle, meetingsImproveSectionKey, meetingsImproveShowMore,' +
  ' renderMeetingsImprove, loadMeetingsImprove };';

function escapeHtml(s) {
  return String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
}

// load wires the block to stubs. `fetchView` is what /api/meetings/improve
// answers, so loadMeetingsImprove() can seed the module-local state.
function load(fetchView) {
  const mod = { exports: {} };
  const calls = { toggle: [], focus: [], getById: [], writes: 0 };
  const elements = {};
  const documentStub = {
    getElementById(id) {
      calls.getById.push(id);
      return elements[id] || null;
    },
  };
  const toggleSection = (id, opts) => calls.toggle.push({ id, opts });
  // The shipped setIfChanged contract: skip and report false when the DOM
  // already holds the markup, otherwise write and report true.
  const setIfChanged = (el, out) => {
    if (el.innerHTML === out) return false;
    el.innerHTML = out;
    calls.writes++;
    return true;
  };
  const fetch = async () => ({ status: 200, ok: true, json: async () => fetchView });
  new Function('module', 'document', 'toggleSection', 'setIfChanged', 'escapeHtml',
    'meetingsFormatTime', 'meetingsIsOwner', 'fetch', src)(
    mod, documentStub, toggleSection, setIfChanged, escapeHtml,
    iso => (iso ? 'Dec 18, 2:00 PM' : ''), () => true, fetch);
  return { api: mod.exports, calls, elements };
}

function hostEl() {
  return {
    innerHTML: '',
    setAttribute() {},
    removeAttribute() {},
  };
}

// bodyFromHost mirrors what the browser hands back for the body after a
// write: the element the host's markup now contains. The stub only tracks
// the attributes the open-state pass touches.
function bodyFromHost(host) {
  const body = hostEl();
  body.attrs = {};
  body.setAttribute = (k, v) => { body.attrs[k] = v; };
  body.removeAttribute = (k) => { delete body.attrs[k]; };
  body.host = host;
  return body;
}

const view = {
  open_candidates: [
    { question: 'Why did the build fail?', theme: 'build', intent: 'question', score: 7.4,
      counts: { repeated: 3, unsourced: 1 }, recommendation: 'cite-the-build-log' },
    { question: 'Who owns this repo?', theme: 'ownership', intent: 'question', score: 6.1,
      counts: { gap: 2 }, recommendation: 'add-repo-owners' },
    { question: 'When is the release?', theme: 'release', intent: 'question', score: 5.5,
      counts: { repeated: 2 }, recommendation: 'pin-the-release-date' },
  ],
  filed: [
    { ref: { url: 'https://github.com/hivecommons/hive/issues/1' }, title: 'Betty: cite the build log',
      status: 'open', recommendation: 'cite-the-build-log',
      measurement: { rate_before: 0.5, rate_after: 0.8, delta_pts: 30, after_asks: 5 } },
  ],
  measurements: [{ rate_before: 0.5, rate_after: 0.8, delta_pts: 30, after_asks: 5 }],
  signal_count: 12,
  last_run: '2026-12-18T14:00:00Z',
};

function manyCandidates(n) {
  const out = [];
  for (let i = 0; i < n; i++) {
    out.push({ question: 'Candidate ' + (i + 1), theme: 't' + i, intent: 'question', score: 9 - i,
      counts: { repeated: i + 1 }, recommendation: 'fix-' + i });
  }
  return out;
}

test('it starts collapsed, with the counts and the last pass on one line', () => {
  const { api } = load();
  const out = api.meetingsImproveMarkup(view, '', false, api.MEETINGS_IMPROVE_PAGE);
  assert.match(out, /class="meetings-improve dash-card collapsed"/);
  assert.match(out, /role="button" tabindex="0" aria-expanded="false"/);
  assert.match(out, new RegExp('aria-controls="' + api.MEETINGS_IMPROVE_BODY_ID + '"'));
  assert.match(out, /class="dash-card-header section-header-toggle"[^>]*data-ux-tier="beginner"[^>]*data-action="meetingsImproveToggle"/);
  // The delegated keydown dispatcher only passes the event when the element
  // declares data-arg-types="e"; without it the key handler is called with
  // no argument and Enter/Space/Escape silently do nothing.
  assert.match(out, /data-keydown-action="meetingsImproveSectionKey" data-arg-types="e" data-keys="\*"/);
  assert.match(out, /class="section-chevron collapsed"/);
  assert.match(out, /id="meetings-improve-summary"/);
  assert.match(out, /3 open · 12 signals · 1 filed · 1 measured · last pass Dec 18, 2:00 PM/);
  // The folded body is out of the tab order, not merely max-height: 0. The
  // attribute is written as inert="" because that is how innerHTML serialises
  // it back; a bare `inert` would never compare equal on a no-op poll.
  assert.match(out, new RegExp('class="dash-card-body section-body collapsed" id="' + api.MEETINGS_IMPROVE_BODY_ID + '" inert="">'));
  assert.doesNotMatch(out, /style="/);
});

test('expanded markup ships open, with the body focusable again', () => {
  const { api } = load();
  const out = api.meetingsImproveMarkup(view, '', true, api.MEETINGS_IMPROVE_PAGE);
  assert.doesNotMatch(out, /dash-card collapsed/);
  assert.match(out, /aria-expanded="true"/);
  assert.doesNotMatch(out, /inert/);
  // The inline max-height toggleSection() leaves on an expanded body is
  // cleared after the transition, so the markup ships no style attribute
  // and a later poll compares equal (and the style ratchet stays flat).
  assert.match(out, new RegExp('id="' + api.MEETINGS_IMPROVE_BODY_ID + '">'));
  assert.doesNotMatch(out, /style="/);
  assert.doesNotMatch(out, /section-chevron collapsed/);
  assert.match(out, /Open candidates/);
  assert.match(out, /Why did the build fail\?/);
});

test('the candidate list is bounded and grows a page at a time', () => {
  const { api } = load();
  const page = api.MEETINGS_IMPROVE_PAGE;
  const listOf = n => ({ ...view, open_candidates: manyCandidates(n) });
  const count = out => (out.match(/class="meetings-improve-candidate"/g) || []).length;

  const first = api.meetingsImproveMarkup(listOf(12), '', true, page);
  assert.strictEqual(count(first), page);
  assert.match(first, /data-ux-tier="beginner" data-action="meetingsImproveShowMore"/);
  assert.match(first, /Show more \(7 more\)/);
  assert.doesNotMatch(first, /Candidate 6/);

  const second = api.meetingsImproveMarkup(listOf(12), '', true, page * 2);
  assert.strictEqual(count(second), page * 2);
  assert.match(second, /Show more \(2 more\)/);

  const all = api.meetingsImproveMarkup(listOf(12), '', true, page * 3);
  assert.strictEqual(count(all), 12);
  assert.doesNotMatch(all, /data-action="meetingsImproveShowMore"/);
  assert.match(all, /Showing all 12/);
});

test('a short list offers no show-more control', () => {
  const { api } = load();
  const out = api.meetingsImproveMarkup(view, '', true, api.MEETINGS_IMPROVE_PAGE);
  assert.doesNotMatch(out, /meetingsImproveShowMore/);
});

test('no candidates, nothing filed and nothing measured is a compact line, not an empty region', () => {
  const { api } = load();
  const empty = { open_candidates: [], filed: [], measurements: [], signal_count: 4, last_run: '2026-12-18T14:00:00Z' };
  const out = api.meetingsImproveMarkup(empty, '', false, api.MEETINGS_IMPROVE_PAGE);
  assert.match(out, /class="muted-xs meetings-improve-empty"/);
  assert.match(out, /no candidate above the evidence threshold yet/);
  assert.match(out, /0 open · 4 signals · 0 filed · 0 measured · last pass Dec 18, 2:00 PM/);
  assert.doesNotMatch(out, /dash-card/);
  assert.doesNotMatch(out, /<ul/);
  assert.doesNotMatch(out, /aria-expanded/);
});

test('a failed last pass stays visible and escaped in the compact empty state', () => {
  const { api } = load();
  const empty = { open_candidates: [], filed: [], measurements: [], last_error: 'github: <rate limited>' };
  const out = api.meetingsImproveMarkup(empty, '', false, api.MEETINGS_IMPROVE_PAGE);
  assert.match(out, /class="kc-error muted-xs" role="status">Betty improvement last pass failed: github: &lt;rate limited&gt;/);
  assert.match(out, /class="muted-xs meetings-improve-empty"/);
  assert.doesNotMatch(out, /dash-card|aria-expanded/);
});

test('a fetch error stays visible and is never inside the collapsible', () => {
  const { api } = load();
  const out = api.meetingsImproveMarkup(view, 'HTTP 502', false, api.MEETINGS_IMPROVE_PAGE);
  assert.match(out, /class="kc-error muted-xs" role="alert"/);
  assert.match(out, /Betty improvement: HTTP 502/);
  assert.doesNotMatch(out, /dash-card/);
});

test('a failed last pass stays visible while the section is collapsed', () => {
  const { api } = load();
  const failed = { ...view, last_error: 'github: rate limited' };
  const out = api.meetingsImproveMarkup(failed, '', false, api.MEETINGS_IMPROVE_PAGE);
  assert.match(out, /Betty improvement last pass failed: github: rate limited/);
  // Outside the body, so folding the section cannot hide it.
  assert.ok(out.indexOf('last pass failed') < out.indexOf('class="dash-card-body'));
});

test('the initial state is collapsed and toggling never persists a key', () => {
  const { api, calls, elements } = load();
  elements[api.MEETINGS_IMPROVE_BODY_ID] = hostEl();

  api.meetingsImproveApplyOpenState(false);
  assert.deepStrictEqual(calls.toggle[0], {
    id: api.MEETINGS_IMPROVE_SECTION_ID,
    opts: { collapsed: true, persist: false, animate: false },
  });

  api.meetingsImproveToggle();
  assert.strictEqual(calls.toggle[1].opts.collapsed, false);
  assert.strictEqual(calls.toggle[1].opts.persist, false);

  api.meetingsImproveToggle();
  assert.strictEqual(calls.toggle[2].opts.collapsed, true);
  assert.strictEqual(calls.toggle[2].opts.persist, false);

  // No storage scheme at all: the fold is memory only.
  assert.doesNotMatch(block, /localStorage\.(get|set|remove)Item/);
  assert.doesNotMatch(block, /SECTION_LS_PREFIX/);
});

test('the collapsed body carries inert, the expanded body does not', () => {
  const { api, elements } = load();
  const body = hostEl();
  let inert = false;
  body.setAttribute = (name) => { if (name === 'inert') inert = true; };
  body.removeAttribute = (name) => { if (name === 'inert') inert = false; };
  elements[api.MEETINGS_IMPROVE_BODY_ID] = body;

  api.meetingsImproveApplyOpenState(false);
  assert.strictEqual(inert, true);
  api.meetingsImproveToggle();
  assert.strictEqual(inert, false);
});

test('Enter and Space toggle, Escape folds an open section only', () => {
  const { api, calls, elements } = load();
  elements[api.MEETINGS_IMPROVE_BODY_ID] = hostEl();
  const header = { nodeType: 1 };
  const press = key => {
    let prevented = false;
    const ev = { key, target: header, preventDefault() { prevented = true; } };
    api.meetingsImproveSectionKey.call(header, ev);
    return prevented;
  };

  // Enter opens; the state is the module's, so the toggle call says so.
  assert.strictEqual(press('Enter'), true);
  assert.strictEqual(calls.toggle[calls.toggle.length - 1].opts.collapsed, false);

  // Space folds it again.
  assert.strictEqual(press(' '), true);
  assert.strictEqual(calls.toggle[calls.toggle.length - 1].opts.collapsed, true);

  // Escape on an already folded section does nothing (and does not open it).
  const before = calls.toggle.length;
  assert.strictEqual(press('Escape'), true);
  assert.strictEqual(calls.toggle.length, before);

  // Escape on an open one folds it.
  press('Enter');
  assert.strictEqual(calls.toggle[calls.toggle.length - 1].opts.collapsed, false);
  press('Escape');
  assert.strictEqual(calls.toggle[calls.toggle.length - 1].opts.collapsed, true);
});

test('a key typed on a nested control does not toggle the section', () => {
  const { api, calls } = load();
  const header = { nodeType: 1 };
  const nested = { closest: () => ({}) };
  const before = calls.toggle.length;
  api.meetingsImproveSectionKey.call(header, { key: 'Enter', target: nested, preventDefault() {} });
  assert.strictEqual(calls.toggle.length, before);
});

test('show more keeps the section open and restores focus', async () => {
  const { api, calls, elements } = load({ ...view, open_candidates: manyCandidates(12) });
  elements[api.MEETINGS_IMPROVE_SECTION_ID] = hostEl();
  elements[api.MEETINGS_IMPROVE_BODY_ID] = hostEl();
  const more = hostEl();
  let focused = 0;
  more.focus = () => { focused++; };
  elements[api.MEETINGS_IMPROVE_MORE_ID] = more;

  await api.loadMeetingsImprove();
  api.meetingsImproveToggle(); // open
  const openCalls = calls.toggle.length;
  api.meetingsImproveShowMore();

  // The re-render re-applies the still-open state, never a folded one.
  const applied = calls.toggle[calls.toggle.length - 1];
  assert.ok(calls.toggle.length > openCalls);
  assert.strictEqual(applied.opts.collapsed, false);
  assert.strictEqual(focused, 1);
});

test('a poll that changes nothing neither rewrites the card nor re-applies the fold', async () => {
  const { api, calls, elements } = load(view);
  const host = hostEl();
  elements[api.MEETINGS_IMPROVE_SECTION_ID] = host;
  elements[api.MEETINGS_IMPROVE_BODY_ID] = bodyFromHost(host);

  await api.loadMeetingsImprove();
  assert.strictEqual(calls.writes, 1);
  const togglesAfterFirst = calls.toggle.length;
  assert.ok(togglesAfterFirst > 0);
  const firstHtml = host.innerHTML;

  // Same payload again: the markup matches what is in the DOM, so nothing
  // is written and the open-state pass (which would touch the body) is
  // skipped. Focus inside the card survives.
  await api.loadMeetingsImprove();
  assert.strictEqual(calls.writes, 1);
  assert.strictEqual(calls.toggle.length, togglesAfterFirst);
  assert.strictEqual(host.innerHTML, firstHtml);
  assert.strictEqual(api.renderMeetingsImprove(), false);

  // The same holds for the expanded card.
  api.meetingsImproveToggle();
  api.renderMeetingsImprove();
  const openWrites = calls.writes;
  const openToggles = calls.toggle.length;
  await api.loadMeetingsImprove();
  assert.strictEqual(calls.writes, openWrites);
  assert.strictEqual(calls.toggle.length, openToggles);
  assert.strictEqual(api.renderMeetingsImprove(), false);
});

test('folding clears the inline max-height the animation leaves, so the next poll is a no-op', async () => {
  const { api, elements } = load(view);
  const host = hostEl();
  const body = bodyFromHost(host);
  elements[api.MEETINGS_IMPROVE_SECTION_ID] = host;
  elements[api.MEETINGS_IMPROVE_BODY_ID] = body;
  await api.loadMeetingsImprove();

  api.meetingsImproveToggle(); // open
  body.attrs.style = 'max-height: 240px;'; // what an animated fold leaves behind
  api.meetingsImproveToggle(); // fold, animated
  assert.strictEqual(body.attrs.inert, '');
  await new Promise(r => setTimeout(r, 250));
  assert.strictEqual(body.attrs.style, undefined);
});

test('unfolding clears the inline max-height the animation leaves, so the next poll is a no-op', async () => {
  const { api, elements } = load(view);
  const host = hostEl();
  const body = bodyFromHost(host);
  elements[api.MEETINGS_IMPROVE_SECTION_ID] = host;
  elements[api.MEETINGS_IMPROVE_BODY_ID] = body;
  await api.loadMeetingsImprove();

  api.meetingsImproveToggle(); // open, animated
  body.attrs.style = 'max-height: none;'; // what an animated unfold leaves behind
  assert.strictEqual(body.attrs.inert, undefined);
  await new Promise(r => setTimeout(r, 250));
  assert.strictEqual(body.attrs.style, undefined);
});

test('re-opening redraws the first page at once rather than waiting for the next poll', async () => {
  const page = 5;
  const big = { ...view, open_candidates: manyCandidates(12) };
  const { api, calls, elements } = load(big);
  const host = hostEl();
  elements[api.MEETINGS_IMPROVE_SECTION_ID] = host;
  elements[api.MEETINGS_IMPROVE_BODY_ID] = bodyFromHost(host);
  const header = hostEl();
  let focused = 0;
  header.focus = () => { focused++; };
  elements[api.MEETINGS_IMPROVE_HEADER_ID] = header;
  // Show-more focuses its own button, never the header.
  elements[api.MEETINGS_IMPROVE_MORE_ID] = { focus() {} };
  const count = out => (out.match(/class="meetings-improve-candidate"/g) || []).length;

  await api.loadMeetingsImprove();
  api.meetingsImproveToggle(); // open
  api.meetingsImproveShowMore();
  api.meetingsImproveShowMore();
  assert.strictEqual(count(host.innerHTML), 12);

  api.meetingsImproveToggle(); // fold: the DOM still holds the long slice
  assert.strictEqual(count(host.innerHTML), 12);

  api.meetingsImproveToggle(); // re-open
  assert.strictEqual(count(host.innerHTML), page);
  assert.match(host.innerHTML, /Show more \(7 more\)/);
  // The redraw replaced the header the operator activated; focus comes back
  // to the new one, and the fold still animates open from the folded card.
  assert.strictEqual(focused, 1);
  const last = calls.toggle[calls.toggle.length - 1];
  assert.deepStrictEqual(last.opts, { collapsed: false, persist: false, animate: true });

  // Re-opening when the first page was already shown touches nothing.
  api.meetingsImproveToggle();
  api.meetingsImproveToggle();
  assert.strictEqual(focused, 1);
});
