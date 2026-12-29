package dashboard

import (
	"os/exec"
	"path/filepath"
	"testing"
)

// With no quota reading a relay holds, on every tool: work that may spend paid
// credits is opted into, never the default (hivecommons/hive#24538,
// hivecommons/hive#28257). That includes a tool hive has no quota reader for,
// such as pi. HIVE_CONTRIBUTOR_QUOTA_UNPROVISIONED=admit is the opt-in, and the
// held warning must name it and the budget kind, or the owner of such a relay
// cannot tell how to release it (hivecommons/hive#27409).
//
// The script takes the relay's real settings and functions out of
// bin/contributor-relay.js and runs them for one tool and setting at a time.
const quotaNoReaderScript = `
const fs = require('fs');
const src = fs.readFileSync(process.argv[1], 'utf8');
const consts = src.match(/^const (?:QUOTA_UNPROVISIONED_\w+|QUOTA_GUARD_SUPPORTED_BACKENDS|QUOTA_UNMEASURABLE_REASON) =[^;]*;/gm).join('\n');
const fn = (name) => src.match(new RegExp('^function ' + name + '\\([^]*?\\n}\\n', 'm'))[0];
const run = (backend, setting) => {
  const lines = [];
  const settings = { env: setting ? { HIVE_CONTRIBUTOR_QUOTA_UNPROVISIONED: setting } : {} };
  const out = new Function('process', 'BACKEND', 'console', [
    "const PI_SELECTION = { valid: true, provider: 'openrouter' };",
    "const QUOTA_GUARD_MODE = 'ask', RELAY_BUDGET = null, CONTRIBUTOR_CONFIG_DIR = '';",
    'const contributorQuotaStayPaused = false;',
    'let warnedQuotaGuardUnprovisioned = false;',
    'const relayBudget = { budgetCapReached: () => false, budgetAdmitsUnprovisioned: () => false };',
    'const readQuotaOverride = () => null, quotaPauseOverrideActive = () => false;',
    consts, fn('warnQuotaGuardUnprovisionedOnce'), fn('evaluateContributorQuota'),
    "return evaluateContributorQuota(null, { state: 'unprovisioned', limits: [] });",
  ].join('\n'))(settings, backend, { warn: (...a) => lines.push(a.join(' ')) });
  return { takes: out.admit, reason: out.reason, warning: lines.join(' ') };
};
// [tool, setting, takes work, a phrase of the warning]
const cases = [
  ['pi', '', false, 'Work is held (quota_unmeasurable)'],
  ['litellm', '', false, 'work is held (quota_unmeasurable)'],
  ['opencode', '', false, 'work is held (quota_unmeasurable)'],
  ['pi', '', false, 'HIVE_CONTRIBUTOR_QUOTA_UNPROVISIONED=admit'],
  ['pi', '', false, '--budget-kind pay_per_use'],
  ['litellm', '', false, '--budget-kind pay_per_use'],
  ['pi', 'yes', false, 'Work is held (quota_unmeasurable)'],
  ['pi', ' HOLD ', false, 'Work is held (quota_unmeasurable)'],
  ['pi', ' Admit ', true, 'may consume paid credits'],
  ['litellm', 'admit', true, 'may consume paid credits'],
  ['claude', '', false, 'work is held (quota_unmeasurable)'],
  ['claude', 'admit', true, 'tasks are not held back'],
  ['copilot', '', false, 'work is held (quota_unmeasurable)'],
];
let wrong = 0;
for (const [tool, setting, takes, phrase] of cases) {
  const got = run(tool, setting);
  const reason = takes ? 'unprovisioned' : 'quota_unmeasurable';
  if (got.takes === takes && got.reason === reason && got.warning.includes(phrase)) continue;
  wrong++;
  console.log(tool + ' with setting "' + setting + '": takes work = ' + got.takes + ', want ' + takes + ' (' + got.reason + '; ' + got.warning + ')');
}
process.exit(wrong ? 1 : 0);
`

func TestRelayWithoutAQuotaReadingHoldsByDefault(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable: the relay's quota guard was not executed")
	}
	relay, err := filepath.Abs("../../../bin/contributor-relay.js")
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(node, "-e", quotaNoReaderScript, relay).CombinedOutput(); err != nil {
		t.Fatalf("no quota reading: %v\n%s", err, out)
	}
}
