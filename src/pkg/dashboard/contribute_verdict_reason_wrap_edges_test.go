package dashboard

import (
	"os/exec"
	"path/filepath"
	"testing"
)

// Lines below a verdict that was not wrapped must stay out of the reason, and a
// bordered pane's chrome and padding must not count as text (#27306).

const relayVerdictReasonEdgesScript = `
const assert = require('node:assert/strict');
const { joinWrappedReason } = require(process.argv[1]);
const join = (reason, ...below) => joinWrappedReason(['● HIVE_VERDICT: blocked — ' + reason, ...below], 0, reason);

const longest = 'waiting for the v6 release, which is scheduled for next month by the maintainers';
assert.equal(join(longest, '  Ran the triage for PR #12 and stopped here.'), longest,
  'the longest line in the capture was not wrapped');

const unwrapped = 'x'.repeat(200);
assert.equal(join(unwrapped, 'Total cost: $0.42 (see run #88)'), unwrapped,
  'a line wider than the pane was never wrapped by it');

const boxed = (text) => text.padEnd(199) + '┃';
const short = 'HIVE_VERDICT: wrong_base — v6';
assert.equal(joinWrappedReason([boxed(short), boxed('  gpt-5 ready')], 0, 'v6'), 'v6',
  'padding and border do not make a line full');
const full = 'HIVE_VERDICT: blocked — ' + 'y'.repeat(165) + ' covered by';
assert.equal(joinWrappedReason([boxed(full), boxed('  PR #26402')], 0, 'covered by'), 'covered by PR #26402',
  'the border is not part of the joined reason');
`

func TestRelayVerdictReasonIgnoresUnwrappedLinesAndChrome(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}
	lib, err := filepath.Abs("../../../bin/lib/verdict-reason.js")
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("node", "-e", relayVerdictReasonEdgesScript, lib).CombinedOutput(); err != nil {
		t.Fatalf("joinWrappedReason: %v\n%s", err, out)
	}
}
