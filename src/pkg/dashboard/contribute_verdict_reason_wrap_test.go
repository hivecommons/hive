package dashboard

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A CLI in a relay's pane wraps a long HIVE_VERDICT line itself, so the end of
// the reason is on the next pane line. The relay read only the first line, and
// an issue covered by an open pull request was parked on its owner because the
// pull request's number was on the second.

const relayVerdictReasonScript = `
const assert = require('node:assert/strict');
const { joinWrappedReason } = require(process.argv[1]);
const reason = "v5's end-of-life execution date (2027-02-05) has not arrived; the only present-day item (operator notice pointing at src/docs/migration-v5-v6.md) is already covered by open";
const line = '● HIVE_VERDICT: blocked — ' + reason;
const join = (...below) => joinWrappedReason(['some output', line, ...below], 1, reason);
assert.equal(join('  PR #26402', '', '❯ '), reason + ' PR #26402', 'the wrapped line is part of the reason');
for (const below of ['', '● next message', '╭──────', '❯ ', ' ⓘ Advisor 1 note', '✻ Worked for 3m', 'tokens used', 'HIVE_VERDICT: complete — done']) {
  assert.equal(join(below, 'more'), reason, 'not part of the reason: ' + JSON.stringify(below));
}
const short = 'waiting on a release';
assert.equal(joinWrappedReason(['HIVE_VERDICT: blocked — ' + short, 'status text'], 0, short), short,
  'a line that had room for the next word was not wrapped');
`

func TestRelayVerdictReasonKeepsWrappedLines(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}
	lib, err := filepath.Abs("../../../bin/lib/verdict-reason.js")
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("node", "-e", relayVerdictReasonScript, lib).CombinedOutput(); err != nil {
		t.Fatalf("joinWrappedReason: %v\n%s", err, out)
	}
}

func TestRelayVerdictParserJoinsWrappedReason(t *testing.T) {
	raw, err := os.ReadFile("../../../bin/contributor-relay.js")
	if err != nil {
		t.Fatal(err)
	}
	_, body, ok := strings.Cut(string(raw), "\nfunction detectHiveVerdicts(lines, wanted) {\n")
	if !ok {
		t.Fatal("detectHiveVerdicts not found in contributor-relay.js")
	}
	body, _, _ = strings.Cut(body, "\n}\n")
	if n := strings.Count(body, "require('./lib/verdict-reason.js').joinWrappedReason(lines, i, "); n != 1 {
		t.Fatalf("detectHiveVerdicts joins the wrapped reason %d times, want 1", n)
	}
}
