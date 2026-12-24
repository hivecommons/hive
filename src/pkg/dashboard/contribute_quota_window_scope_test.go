package dashboard

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// hivecommons/hive#26660: a quota window that limits one model must not hold a
// relay that runs another model.
//
// The tests take the relay's real evaluateContributorQuota, relayQuotaStatus,
// quotaWindowAppliesToModel and probeQuotaRecovery out of
// bin/contributor-relay.js and run them under node with fixed settings
// (reserve 20%, no override, no budget, no peer).

// quotaScopeStubs are the parts of the relay those functions use.
const quotaScopeStubs = `
let BACKEND = '';
let MODEL = '';
let reading = null;
let relayQuotaStatusCache = null;
let contributorQuotaPaused = false;
const contributorQuotaStayPaused = false;
const RELAY_QUOTA_STATUS_CACHE_MS = 0;
const QUOTA_GUARD_MODE = 'ask';
const QUOTA_READING_JSON = '';
const QUOTA_READING_FILE = '';
const QUOTA_AUTO_USE_BANKED_RESET = false;
const QUOTA_WEEKLY_WINDOW_KINDS = ['weekly', 'weekly_scoped'];
const QUOTA_AUTH_MODE_API_KEY = 'api_key';
const RELAY_BUDGET = null;
const CONTRIBUTOR_CONFIG_DIR = '';
const relayBudget = { budgetCapReached: () => false };
const quotaWindowScope = require('./lib/quota-window-scope.js');
const readContributorQuotaReading = () => reading;
const readQuotaOverride = () => null;
const quotaPauseOverrideActive = () => false;
const quotaOverrideApplies = () => false;
const normalizeTaskComplexity = () => 'unknown';
const quotaWindowReserve = () => 20;
const quotaRequiredReserve = () => 20;
const hiveQuotaReserve = () => null;
const quotaWindowKindIsKnown = () => true;
const quotaWindowResetEpoch = () => null;
const quotaPoolHasPeerReservation = () => false;
const writeRelayStatus = () => {};
`

const quotaScopeCases = `
const weekly = { id: 'weekly_all', kind: 'weekly', pct_remaining: 29 };
const scoped = (scope) => ({ id: 'weekly_scoped', kind: 'weekly_scoped', pct_remaining: 0, scope });
const fable = scoped({ model: 'Fable' });
const luna = { id: 'luna', kind: 'weekly', pct_remaining: 0, scope: { model: 'gpt-5.6-luna' } };
// [name, backend, model, windows, admitted, left_percent]
const cases = [
  ['Opus beside an empty Fable window', 'claude', 'claude-opus-5-5', [weekly, fable], true, 29],
  ['Opus [1m] beside a window scoped by id', 'claude', 'claude-opus-5-5[1m]', [weekly, scoped({ model: 'claude-fable' })], true, 29],
  ['the alias opus', 'claude', 'opus', [weekly, fable], true, 29],
  ['Codex beside another model\'s window', 'codex', 'gpt-6-astra', [weekly, luna], true, 29],
  ['Fable itself', 'claude', 'claude-fable-5-2', [weekly, fable], false, 0],
  ['the alias fable', 'claude', 'fable', [weekly, fable], false, 0],
  ['no model set', 'claude', '', [weekly, fable], false, 0],
  ['an alias that runs two models', 'claude', 'opusplan', [weekly, fable], false, 0],
  ['a reading without the field', 'claude', 'claude-opus-5-5', [weekly, scoped(undefined)], false, 0],
  ['a scope that is not a known name', 'claude', 'claude-opus-5-5', [weekly, scoped({ model: 'Other' })], false, 0],
  ['a scope that is not text', 'claude', 'claude-opus-5-5', [weekly, scoped({ model: { id: 'claude-fable' } })], false, 0],
  ['only another model\'s window', 'claude', 'claude-opus-5-5', [fable], false, 0],
  ['an empty account window', 'claude', 'claude-opus-5-5', [{ ...weekly, pct_remaining: 0 }, fable], false, 0],
  ['the Codex model itself', 'codex', 'openai/GPT-5-6-luna', [weekly, luna], false, 0],
  ['a backend without a rule', 'kiro', 'claude-opus-5-5', [weekly, fable], false, 0],
];
let wrong = 0;
for (const [name, backend, model, limits, admit, left] of cases) {
  BACKEND = backend;
  MODEL = model;
  reading = { state: 'available', limits };
  relayQuotaStatusCache = null;
  const got = evaluateContributorQuota(null);
  const status = relayQuotaStatus();
  if (got.admit === admit && status.left_percent === left) continue;
  wrong++;
  console.log(name + ': admit=' + got.admit + ' left_percent=' + status.left_percent + ', want admit=' + admit + ' left_percent=' + left);
}
process.exit(wrong ? 1 : 0);
`

// quotaRecoveryStubs are the parts of the relay probeQuotaRecovery uses. The
// hold is armed (quotaRecoveryRequired) with the refusal in the past
// (quotaExhaustedAt 0) and a pane that shows no exhaustion banner, so the only
// thing that can keep it armed is a window the filter should have left out.
const quotaRecoveryStubs = `
let BACKEND = '';
let MODEL = '';
let reading = null;
let quotaExhaustedAt = 0;
let currentTask = null;
let released = 0;
let rearmed = 0;
const quotaRecoveryRequired = true;
const quotaWindowScope = require('./lib/quota-window-scope.js');
const readContributorQuotaReading = () => reading;
const quotaWindowReserve = () => 20;
const paneQuotaExhaustion = () => null;
const capturePaneText = () => '';
const quitLiveCLI = () => {};
const relaunchCLI = () => {};
const releaseQuotaHold = () => { released++; };
const armQuotaRecoveryProbe = () => { rearmed++; };
`

const quotaRecoveryCases = `
const healthy = { id: 'weekly_all', kind: 'weekly', pct_remaining: 50 };
const scoped = (model) => ({ id: 'scoped', kind: 'weekly_scoped', pct_remaining: 0, scope: { model } });
// [name, backend, model, windows, releases]
const cases = [
  ['Codex beside another model\'s empty window', 'codex', 'gpt-6-astra', [healthy, scoped('gpt-5.6-luna')], true],
  ['Opus beside an empty Fable window', 'claude', 'claude-opus-5-5', [healthy, scoped('Fable')], true],
  ['the running model\'s own empty window', 'codex', 'gpt-6-astra', [healthy, scoped('gpt-6-astra')], false],
  ['only another model\'s window', 'codex', 'gpt-6-astra', [scoped('gpt-5.6-luna')], false],
];
let wrong = 0;
for (const [name, backend, model, limits, releases] of cases) {
  BACKEND = backend;
  MODEL = model;
  reading = { state: 'available', captured_at: new Date().toISOString(), limits };
  released = 0;
  rearmed = 0;
  probeQuotaRecovery();
  if (releases ? released === 1 : rearmed === 1) continue;
  wrong++;
  console.log(name + ': released=' + released + ' rearmed=' + rearmed + ', want release=' + releases);
}
process.exit(wrong ? 1 : 0);
`

// quotaScopeRunRelayJS runs the named relay functions between `stubs` and
// `cases` under node, resolving ./lib/ from bin/ as the relay itself does.
func quotaScopeRunRelayJS(t *testing.T, names []string, stubs, cases, failMessage string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable: the relay's quota guard was not executed")
	}
	relay, err := filepath.Abs("../../../bin/contributor-relay.js")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(relay)
	if err != nil {
		t.Fatal(err)
	}
	script := "(function (require) {\n" + stubs
	for _, name := range names {
		script += funcSourceJS(t, string(raw), name)
	}
	script += cases + "})(require('module').createRequire(process.argv[1]));\n"
	out, err := exec.Command(node, "-e", script, relay).CombinedOutput()
	if err != nil {
		t.Fatalf("%s (%v): %s", failMessage, err, strings.ReplaceAll(strings.TrimSpace(string(out)), "\n", "; "))
	}
}

func TestRelayQuotaGuardSkipsAnotherModelsWindow(t *testing.T) {
	quotaScopeRunRelayJS(t,
		[]string{"quotaWindowAppliesToModel", "evaluateContributorQuota", "relayQuotaStatus"},
		quotaScopeStubs, quotaScopeCases,
		"the quota guard counted the wrong windows")
}

func TestRelayQuotaRecoveryProbeSkipsAnotherModelsWindow(t *testing.T) {
	quotaScopeRunRelayJS(t,
		[]string{"contributorReadingCapturedAtMs", "probeQuotaRecovery"},
		quotaRecoveryStubs, quotaRecoveryCases,
		"the quota recovery probe counted the wrong windows")
}
