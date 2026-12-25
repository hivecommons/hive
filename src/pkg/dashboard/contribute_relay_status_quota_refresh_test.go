package dashboard

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// hivecommons/hive#26667: relay-status.json follows the quota reading on a
// relay that has nothing else to report (drained, held or idle).
//
// The test takes the relay's real readContributorQuotaReading and
// relayQuotaStatus and its real control timer out of bin/contributor-relay.js
// and runs them under node with a clock and a reading file it controls. Nothing
// but the timer runs after the first status, as on a drained relay.

// quotaRefreshStubs are the parts of the relay that code uses.
const quotaRefreshStubs = `
let clock = 0;
let file = null;
let warnings = 0;
let tick = null;
const written = [];
const Date = { now: () => clock };
const console = { warn: () => { warnings++; }, error: (...args) => { throw new Error(args.join(' ')); }, log: (...args) => process.stdout.write(args.join(' ') + '\n') };
const fs = { existsSync: () => file !== null, readFileSync: () => file };
const setInterval = (fn, ms) => { tick = () => { clock += ms; fn(); }; return {}; };
const checkRelayControl = () => {};
const RELAY_CONTROL_POLL_MS = 2000;
const RELAY_QUOTA_STATUS_CACHE_MS = 5000;
let relayQuotaStatusCache = null;
const BACKEND = 'claude';
const MODEL = 'claude-opus-5-5';
const QUOTA_GUARD_MODE = 'ask';
const QUOTA_READING_JSON = '';
const QUOTA_READING_FILE = '';
const QUOTA_POOL_DIR = '';
const quotaBackendSupported = true;
const quotaDefaultPublishedReadingFile = () => 'reading.json';
const quotaDefaultPublisherMarkerFile = () => 'publisher.json';
const quotaPublisherMarkerFresh = () => true;
const warnQuotaGuardAwaitingPublisherOnce = () => {};
const contributorQuotaReadingWithFreshness = (reading) => reading;
// The relay requires the quota-window-scope lib at the top of its file, outside
// every function sliced below, so the sliced relayQuotaStatus reaches it through
// this binding. Resolved against the relay's own path, it loads the real lib.
const quotaWindowScope = require('./lib/quota-window-scope.js');
const quotaWindowAppliesToModel = () => true;
const quotaWindowReserve = () => 20;
const writeRelayStatus = () => { const q = relayQuotaStatus(); written.push(q.source + ' ' + q.left_percent); };
`

const quotaRefreshCases = `
const publish = (left) => { file = JSON.stringify({ state: 'available', limits: [{ id: 'weekly_all', kind: 'weekly', pct_remaining: left }] }); };
const wrong = [];
// after lets 10 s pass and checks what the status file was given meanwhile.
const after = (name, want) => {
  written.length = 0;
  for (let i = 0; i < 5; i++) tick();
  if (written.join(',') !== want) wrong.push(name + ': wrote [' + written.join(',') + '], want [' + want + ']');
};
after('before the first status', '');
writeRelayStatus();
after('no reading yet', '');
publish(0);
after('the first reading', 'automatic 0');
after('nothing changed', '');
publish(100);
after('the limit reset', 'automatic 100');
publish(99);
after('the percent changed', 'automatic 99');
warnings = 0;
file = '{';
after('an unreadable reading', 'automatic null');
after('still unreadable', '');
if (warnings !== 0) wrong.push('the status refresh logged ' + warnings + ' warnings about one unreadable reading, want 0');
warnings = 0;
readContributorQuotaReading();
if (warnings !== 1) wrong.push('the quota guard logged ' + warnings + ' warnings about an unreadable reading, want 1');
for (const line of wrong) console.log(line);
process.exit(wrong.length ? 1 : 0);
`

// quotaRefreshSlice returns the relay source from start up to and including the
// first end after it, or "" when start is not there.
func quotaRefreshSlice(src, start, end string) string {
	i := strings.Index(src, start)
	if i < 0 {
		return ""
	}
	n := strings.Index(src[i:], end)
	if n < 0 {
		return ""
	}
	return src[i : i+n+len(end)]
}

func TestRelayStatusFollowsQuotaReading(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable: the relay's status refresh was not executed")
	}
	relay, err := filepath.Abs("../../../bin/contributor-relay.js")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(relay)
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	script := "(function (require) {\n" + quotaRefreshStubs
	for _, part := range [][2]string{
		{"\nfunction readContributorQuotaReading(", "\n}\n"},
		{"\nfunction relayQuotaStatus(", "\n}\n"},
		{"\nlet relayControlTimer = setInterval", "\n}, RELAY_CONTROL_POLL_MS);\n"},
	} {
		code := quotaRefreshSlice(src, part[0], part[1])
		if code == "" {
			t.Fatalf("bin/contributor-relay.js has no %q", strings.TrimSpace(part[0]))
		}
		script += code
	}
	// Absent until the fix adds it.
	script += quotaRefreshSlice(src, "\nfunction refreshRelayQuotaStatus(", "\n}\n")
	// require must resolve ./lib/ from bin/, as it does in the relay.
	script += quotaRefreshCases + "})(require('module').createRequire(process.argv[1]));\n"
	out, err := exec.Command(node, "-e", script, relay).CombinedOutput()
	if err != nil {
		t.Fatalf("relay-status.json does not follow the quota reading (%v): %s", err, strings.ReplaceAll(strings.TrimSpace(string(out)), "\n", "; "))
	}
}
