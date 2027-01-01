// Settings → Dashboard → Forager launch button (#28307): the owner's toggle
// for the alpha contributor-page section renders wired to
// toggleConfigSwitch, off unless dashboard.forager_launch is true, and
// tagged data-ux-tier="beginner" so the default-tier owner can reach it.
// The tag was first shipped as "intermediate" (#28631), which
// experience.css hides under the default beginner tier and left the row's
// label visible with no switch; this test pins the beginner tag so the S-27
// untagged-control ratchet stays satisfied without hiding the control.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

function load() {
  const context = {
    esc: s => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    yamlHint: key => `[${key}]`,
    settingHelpMark: (page, anchor, label, tip) => `(${page}#${anchor} ${tip})`,
  };
  vm.createContext(context);
  const tabs = fs.readFileSync(path.join(__dirname, 'static-src', 'js', 'config-tabs.js'), 'utf8');
  const start = tabs.indexOf('    function renderGovDashboardForagerLaunch(');
  const end = tabs.indexOf('\n    }\n', start);
  assert.ok(start >= 0 && end > start, 'renderGovDashboardForagerLaunch not found');
  vm.runInContext(tabs.slice(start, end + '\n    }\n'.length), context);
  return context;
}

const switchEl = html => html.match(/<div class="config-toggle-switch[^"]*"[^>]*>/)[0];

test('the toggle is wired to forager_launch and stays visible at the beginner tier', () => {
  const el = switchEl(load().renderGovDashboardForagerLaunch({}));
  assert.match(el, /data-action="toggleConfigSwitch"/);
  assert.match(el, /data-section="dashboard"/);
  assert.match(el, /data-key="forager_launch"/);
  assert.match(el, /data-testid="forager-launch-toggle"/);
  // beginner is the lowest tier, so no viewer tier hides the switch.
  assert.match(el, /data-ux-tier="beginner"/);
  assert.doesNotMatch(el, /data-ux-tier="(?:intermediate|advanced)"/);
});

test('the switch is off unless dashboard.forager_launch is true', () => {
  const { renderGovDashboardForagerLaunch: render } = load();
  assert.doesNotMatch(switchEl(render({})), /config-toggle-switch on/);
  assert.doesNotMatch(switchEl(render({ forager_launch: false })), /config-toggle-switch on/);
  assert.match(switchEl(render({ forager_launch: true })), /config-toggle-switch on/);
});

test('the help explains why pre-releases do not lift the launch gate', () => {
  const html = load().renderGovDashboardForagerLaunch({});
  assert.match(html, /Keep it off until a full Forager release with forager-web is published/);
  assert.match(html, /installer skips pre-releases/);
});
