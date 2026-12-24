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
// The test takes the relay's real evaluateContributorQuota, relayQuotaStatus
// and quotaWindowAppliesToModel out of bin/contributor-relay.js and runs them
// under node with fixed settings (reserve 20%, no override, no budget, no peer).

// quotaScopeStubs are the parts of the relay those three functions use.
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

func quotaScopeRelayFunction(t *testing.T, src, name string) string {
	t.Helper()
	start := strings.Index(src, "\nfunction "+name+"(")
	if start < 0 {
		t.Fatalf("bin/contributor-relay.js has no function %s", name)
	}
	end := strings.Index(src[start:], "\n}\n")
	if end < 0 {
		t.Fatalf("could not find the end of %s", name)
	}
	return src[start : start+end+len("\n}\n")]
}

func TestRelayQuotaGuardSkipsAnotherModelsWindow(t *testing.T) {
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
	script := "(function (require) {\n" + quotaScopeStubs
	for _, name := range []string{"quotaWindowAppliesToModel", "evaluateContributorQuota", "relayQuotaStatus"} {
		script += quotaScopeRelayFunction(t, string(raw), name)
	}
	// require must resolve ./lib/ from bin/, as it does in the relay.
	script += quotaScopeCases + "})(require('module').createRequire(process.argv[1]));\n"
	out, err := exec.Command(node, "-e", script, relay).CombinedOutput()
	if err != nil {
		t.Fatalf("the quota guard counted the wrong windows (%v): %s", err, strings.ReplaceAll(strings.TrimSpace(string(out)), "\n", "; "))
	}
}

// quotaRecoveryStubs are the parts of the relay probeQuotaRecovery uses. The
// probe is the only release path for a recovery-required hold (the one a Codex
// usage-limit banner sets), so it gets the same #26660 rule pinned as the
// guard: a window scoped to another model must not keep the hold parked.
const quotaRecoveryStubs = `
let BACKEND = '';
let MODEL = '';
let reading = null;
let quotaRecoveryRequired = true;
let quotaExhaustedAt = 1000;
let currentTask = null;
let released = false;
let rearmed = false;
const quotaWindowScope = require('./lib/quota-window-scope.js');
const readContributorQuotaReading = () => reading;
const contributorReadingCapturedAtMs = () => 5000;
const quotaWindowReserve = () => 20;
const paneQuotaExhaustion = () => null;
const capturePaneText = () => '';
const quitLiveCLI = () => {};
const relaunchCLI = () => {};
const releaseQuotaHold = () => { released = true; };
const armQuotaRecoveryProbe = () => { rearmed = true; };
`

const quotaRecoveryCases = `
const weekly = { id: 'weekly_all', kind: 'weekly', pct_remaining: 50 };
const scoped = (scope) => ({ id: 'weekly_scoped', kind: 'weekly_scoped', pct_remaining: 0, scope });
// [name, backend, model, windows, released]
const cases = [
  ['Codex hold beside another model\'s spent window', 'codex', 'gpt-6-astra', [weekly, scoped({ model: 'gpt-5.6-luna' })], true],
  ['Claude hold beside an empty Fable window', 'claude', 'claude-opus-5-5', [weekly, scoped({ model: 'Fable' })], true],
  ['the spent window of the model itself', 'codex', 'openai/GPT-5.6-luna', [weekly, scoped({ model: 'gpt-5.6-luna' })], false],
  ['only another model\'s window', 'codex', 'gpt-6-astra', [scoped({ model: 'gpt-5.6-luna' })], false],
  ['no model set', 'codex', '', [weekly, scoped({ model: 'gpt-5.6-luna' })], false],
  ['an empty account window', 'codex', 'gpt-6-astra', [{ ...weekly, pct_remaining: 0 }, scoped({ model: 'gpt-5.6-luna' })], false],
];
let wrong = 0;
for (const [name, backend, model, limits, want] of cases) {
  BACKEND = backend;
  MODEL = model;
  reading = { state: 'available', limits };
  released = false;
  rearmed = false;
  probeQuotaRecovery();
  if (released === want && rearmed === !want) continue;
  wrong++;
  console.log(name + ': released=' + released + ' rearmed=' + rearmed + ', want released=' + want);
}
process.exit(wrong ? 1 : 0);
`

func TestRelayQuotaRecoveryProbeSkipsAnotherModelsWindow(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable: the relay's quota recovery probe was not executed")
	}
	relay, err := filepath.Abs("../../../bin/contributor-relay.js")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(relay)
	if err != nil {
		t.Fatal(err)
	}
	script := "(function (require) {\n" + quotaRecoveryStubs
	script += quotaScopeRelayFunction(t, string(raw), "probeQuotaRecovery")
	// require must resolve ./lib/ from bin/, as it does in the relay.
	script += quotaRecoveryCases + "})(require('module').createRequire(process.argv[1]));\n"
	out, err := exec.Command(node, "-e", script, relay).CombinedOutput()
	if err != nil {
		t.Fatalf("the quota recovery probe counted the wrong windows (%v): %s", err, strings.ReplaceAll(strings.TrimSpace(string(out)), "\n", "; "))
	}
}
