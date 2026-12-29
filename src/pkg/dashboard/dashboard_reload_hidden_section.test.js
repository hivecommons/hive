// A reload keeps a section hidden that the viewer's level or skin hides
// (hivecommons/hive#27820). The first status frame's return to a section
// (refresh.js) runs here with the real ocNavigate and the real level reveal.
// Run: node --test src/pkg/dashboard/dashboard_reload_hidden_section.test.js
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const read = f => fs.readFileSync(path.join(__dirname, 'static-src/js', f), 'utf8');
const between = (src, from, to) => {
  const a = src.indexOf(from), b = src.indexOf(to, a);
  assert.ok(a >= 0 && b > a, from + ' not found');
  return src.slice(a, b);
};
const detail = read('agent-detail.js');
const experience = read('experience.js');
const SRC = [
  between(detail, 'function _ocAgentFromHash(', 'let _ocPaneTimer'),
  between(detail, 'function ocExplainRevealedSection(', 'function applyDashboardFeatureVisibility('),
  between(experience, 'function hiveExperienceSectionHidden(', 'function hiveExperienceApplyCollapsed('),
].join('\n');
const FIRST_FRAME = between(read('refresh.js'), 'if (!_ocViewRestored) {', '} else if (_ocSelectedAgent) {') + '}';

const HIDDEN = 'audit-section', SHOWN = 'governor';

// One load of the dashboard, up to and including its first status frame.
// hiddenBy is the class of whatever hides HIDDEN; late applies it only after
// the frame was handled, before its navigation runs.
function load({ type, hash, hiddenBy = 'xp-section-hidden', late = false, placed, trackerPlace }) {
  const el = () => {
    const set = new Set();
    return { classList: { add: c => set.add(c), remove: c => set.delete(c), contains: c => set.has(c) } };
  };
  const sections = { [HIDDEN]: el(), [SHOWN]: el() };
  const page = { queue: [], toasts: [], scrolled: [], location: { hash } };
  const hide = () => sections[HIDDEN].classList.add(hiddenBy);
  if (!late) hide();
  const env = {
    location: page.location,
    window: { hiveURLWithHash: h => h },
    history: { replaceState: (s, t, url) => { page.location.hash = url === '#' ? '' : url; } },
    performance: { getEntriesByType: () => (type ? [{ type }] : []) },
    document: { getElementById: id => sections[id] || null, querySelector: () => null, querySelectorAll: () => [] },
    _experienceRevealed: {},
    _afterPaint: fn => page.queue.push(fn),
    showToast: m => page.toasts.push(m),
    hiveSkinSectionHidden: id => sections[id].classList.contains('hive-skin-hidden'),
    hiveSkinRevealSection: id => sections[id].classList.remove('hive-skin-hidden'),
    dashboardAliasSectionId: id => id,
    dashboardFeatureSectionHidden: () => false,
    dashboardSectionHidden: () => false,
    ocStopPanePoll() {}, ocUpdateFocusedState() {},
    navPeekSectionId: () => null, navPeekRestore: () => false, navPeekExpand: () => false,
    ocEnsureSectionVisibleForNav: () => [],
    ocAfterNavLayoutSettles: (ids, fn) => fn(),
    ocScrollSectionIntoView: id => page.scrolled.push(id),
    dashboardPlaceOwns: () => !!placed,
    dashboardPlaceSection: () => placed || '',
    hamReloadPlaceOwns: () => !!trackerPlace,
    hamReloadPlaceSection: () => trackerPlace || '',
  };
  const names = Object.keys(env);
  page.navigate = new Function(...names, `let _ocViewRestored = false;\n${SRC}\n${FIRST_FRAME}\nreturn ocNavigate;`)(...names.map(n => env[n]));
  if (late) hide();
  page.queue.splice(0).forEach(fn => fn());
  page.hidden = () => sections[HIDDEN].classList.contains(hiddenBy);
  return page;
}

for (const hiddenBy of ['xp-section-hidden', 'hive-skin-hidden']) {
  test('a reload does not reveal the section in the address: ' + hiddenBy, () => {
    const p = load({ type: 'reload', hash: '#section-' + HIDDEN, hiddenBy });
    assert.equal(p.hidden(), true, 'the reload revealed a section the view hides');
    assert.deepEqual(p.toasts, []);
    assert.deepEqual(p.scrolled, []);
    assert.equal(p.location.hash, '', 'the address no longer names a section that is not shown');
    p.navigate(HIDDEN);
    assert.equal(p.hidden(), false, 'a click still reveals it');
  });

  test('an opened link still reveals the section: ' + hiddenBy, () => {
    const p = load({ type: 'navigate', hash: '#section-' + HIDDEN, hiddenBy });
    assert.equal(p.hidden(), false);
    assert.equal(p.toasts.length, 1);
    assert.deepEqual(p.scrolled, [HIDDEN]);
  });
}

test('a level that arrives between the first frame and its navigation is respected', () => {
  assert.equal(load({ type: 'reload', hash: '#section-' + HIDDEN, late: true }).hidden(), true);
});

test('a reload to a stored place does not reveal the section it is in', () => {
  for (const place of [{ placed: HIDDEN }, { trackerPlace: HIDDEN }]) {
    const p = load(Object.assign({ type: 'reload', hash: '#section-' + SHOWN }, place));
    assert.equal(p.hidden(), true, JSON.stringify(place));
    assert.equal(p.location.hash, '#section-' + SHOWN, 'an address that names a shown section stays');
  }
});

test('a reload still goes back to a section the view shows', () => {
  const p = load({ type: 'reload', hash: '#section-' + SHOWN });
  assert.deepEqual(p.scrolled, [SHOWN]);
  assert.equal(p.location.hash, '#section-' + SHOWN);
});
