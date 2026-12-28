package dashboard

import (
	"os/exec"
	"path/filepath"
	"testing"
)

// A tool hive has no quota reader for, such as pi, takes work when there is no
// reading: nothing could ever supply one, so holding would stop it for good. A
// tool with a reader still holds (hivecommons/hive#24538).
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
  ['pi', '', true, 'Tasks are not held back'],
  ['litellm', '', true, 'tasks are not held back'],
  ['pi', 'admit', true, 'Tasks are not held back'],
  ['pi', ' HOLD ', false, 'Work is held (quota_unmeasurable)'],
  ['litellm', 'hold', false, 'work is held (quota_unmeasurable)'],
  ['claude', '', false, 'work is held (quota_unmeasurable)'],
  ['codex', 'yes', false, 'work is held (quota_unmeasurable)'],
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

func TestRelayWithoutAQuotaReaderTakesWork(t *testing.T) {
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
