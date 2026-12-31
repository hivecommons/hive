// The Experiment Lab (nous) entry of the left menu follows its switch,
// dashboard.experiment_lab, which is off by default, and a link to the section
// while it is off gets a line that says so (hivecommons/hive#28946). The real
// menu and notices are parsed out of the generated page.
// Run: node --test src/pkg/dashboard/experiment_lab_menu.test.js
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { createDocument } = require('./testdata/mini_dom.js');

const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');
const js = f => fs.readFileSync(path.join(__dirname, 'static-src/js', f), 'utf8');
const between = (src, from, to) => {
  const a = src.indexOf(from), b = src.indexOf(to, a);
  assert.ok(a >= 0 && b > a, from + ' not found');
  return src.slice(a, b);
};
const markup = between(html, '<div id="hive-dashboard-root"', '<!-- hive-kiosk-cta -->');
const detail = between(js('agent-detail.js'), 'function experimentLabInAddress(', 'function ocToggleAgentTree(');
const layout = js('layout.js').split('\n').filter(l => /^\s*function (dashboardFeatureEnabled|experimentLabEnabled)\(/.test(l)).join('\n');

// A page load at an address. status(on) is one status poll with the switch.
function load(hash) {
  const { document, location, history } = createDocument(markup, 'http://hive.test/' + (hash || ''));
  const window = {};
  const apply = new Function('window', 'document', 'location', 'history', `
    let _nousPollTimer = null, _nousPollStarted = false, _nousCache = null;
    function dashboardClearInterval() {} function ensureNousPolling() {}
    function dashboardApplyLayout() {} function dashboardLayoutNormalize() {} function dashboardLayoutRead() {}
    function dashboardApplyHiddenSections() {} function dashboardSortSidebar() {}
    ${layout}
    ${detail}
    return applyDashboardFeatureVisibility;`)(window, document, location, history);
  return {
    history,
    status: on => { window._lastStatus = { features: on === undefined ? {} : { experiment_lab: on } }; apply(); },
    entry: () => { const a = document.querySelector('.oc-nav-item[data-section="nous-section"]'); return !a.hidden && a.style.display !== 'none'; },
    line: () => !document.getElementById('experiment-lab-off').hidden,
    lineEl: document.getElementById('experiment-lab-off'),
  };
}

test('the left menu has no Experiment Lab entry by default', () => {
  const p = load();
  assert.equal(p.entry(), false, 'before the first status');
  p.status(undefined);
  assert.equal(p.entry(), false, 'a hive that never set the switch');
  p.status(false);
  assert.equal(p.entry(), false);
  assert.equal(p.line(), false, 'nobody asked for it, so nothing is said');
});
test('the entry is there while the switch is on, and goes with it', () => {
  const p = load();
  p.status(true);
  assert.equal(p.entry(), true);
  assert.equal(p.line(), false);
  p.status(false);
  assert.equal(p.entry(), false);
});
test('a direct link while it is off says it is switched off and where to turn it on', () => {
  for (const hash of ['#section-nous-section', '#nous-section']) {
    const p = load(hash);
    // The one-section layout rewrites the address before the status is in.
    p.history.replaceState(null, '', '/#section-overview-section');
    assert.equal(p.line(), false, 'nothing is said until the hive has answered');
    p.status(false);
    assert.equal(p.line(), true, hash);
    assert.match(p.lineEl.textContent, /Experiment Lab section is switched off\.[^]*Turn it on in Settings/);
    assert.equal(p.lineEl.querySelector('a').getAttribute('href'), '#settings/dashboard.experiment_lab');
    p.status(true);
    assert.equal(p.line(), false, 'gone once it is on');
  }
});
test('a dismissed line stays away', () => {
  const p = load('#section-nous-section');
  p.history.replaceState(null, '', '/#section-overview-section');
  p.status(false);
  p.lineEl.hidden = true;
  p.status(false);
  assert.equal(p.line(), false);
});
test('Settings names the switch in plain words', () => {
  assert.match(html, /Show Experiment Lab in the left menu ' \+ yamlHint\('dashboard\.experiment_lab'\)/);
  assert.match(js('config-state.js'), /label: 'Show Experiment Lab in the left menu', key: 'dashboard\.experiment_lab'/);
});
