// The Hub tab's auto-update schedule line (hivecommons/hive#28744): a
// hub-managed interval hive is labelled with its own relayed minimum and,
// while it is inside that minimum, when it is next eligible — never as
// "Unknown — not yet reported by the hub", which is what a mode the label
// does not know reads as. Rendered from the shipped config-hub.js with a
// tiny DOM; no browser or Go process is started.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const src = fs.readFileSync(path.join(__dirname, 'static-src/js/config-hub.js'), 'utf8');
function fn(name) {
  const found = src.match(new RegExp('(?:async )?function ' + name + '\\([^\\n]*\\) \\{[\\s\\S]*?\\n    \\}'));
  assert.ok(found, 'config-hub.js has ' + name);
  return found[0];
}

test('the label knows the interval mode, and the minimum in words', () => {
  const ctx = vm.createContext({});
  vm.runInContext(fn('autoUpdatePeriodLabel') + '\n' + fn('autoUpgradeMinimumWords'), ctx);
  assert.equal(ctx.autoUpdatePeriodLabel('interval'),
    'Interval — at most one upgrade per minimum period, whatever the clock says');
  assert.equal(ctx.autoUpdatePeriodLabel('instant'), 'Instant — as soon as a new version is available');
  assert.equal(ctx.autoUpdatePeriodLabel(''), 'Unknown — not yet reported by the hub');
  assert.equal(ctx.autoUpgradeMinimumWords(43200), '12 h');
  assert.equal(ctx.autoUpgradeMinimumWords(72 * 3600), '3 d');
  assert.equal(ctx.autoUpgradeMinimumWords(0), '', 'no relayed minimum says nothing, never a zero one');
});

test('the schedule line names the relayed minimum and when the hive is next eligible', () => {
  const sched = { textContent: '' };
  const ctx = vm.createContext({
    document: { getElementById: (id) => (id === 'hub-autoupdate-schedule' ? sched : null) },
  });
  vm.runInContext(fn('autoUpdatePeriodLabel') + '\n' + fn('autoUpgradeMinimumWords') + '\n' + fn('applyAutoUpdatePolicyToHubTab'), ctx);

  ctx.applyAutoUpdatePolicyToHubTab({ policySource: 'hub', managedBy: 'hub', period: 'interval', cooldownSeconds: 43200, nextEligibleAt: '2026-10-03T19:00:00Z' });
  assert.equal(sched.textContent,
    'Interval — at most one upgrade every 12 h, whatever the clock says — next eligible at 2026-10-03T19:00:00Z');

  // An older hub that relays no minimum leaves the plain label, and a hive
  // outside its minimum says nothing about eligibility.
  sched.textContent = '';
  ctx.applyAutoUpdatePolicyToHubTab({ policySource: 'hub', managedBy: 'hub', period: 'interval' });
  assert.equal(sched.textContent, 'Interval — at most one upgrade per minimum period, whatever the clock says');

  // An instant hive inside its cooldown keeps its own label and says when it
  // is next eligible — the same two fields carry the instant cooldown.
  sched.textContent = '';
  ctx.applyAutoUpdatePolicyToHubTab({ policySource: 'hub', managedBy: 'hub', period: 'instant', cooldownSeconds: 3600, nextEligibleAt: '2026-10-03T19:00:00Z', paused: true });
  assert.equal(sched.textContent, 'Instant — as soon as a new version is available — next eligible at 2026-10-03T19:00:00Z — paused fleet-wide by a hub admin');
});
