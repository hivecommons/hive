package dashboard

import (
	"os/exec"
	"path/filepath"
	"testing"
)

// A worker that asks for a decision often says what is already merged. The
// relay read "already merged" as "the issue is done" and put
// hive/already-done next to the needs-decision label, so the dashboard offered
// "Close as completed" on an issue that waits for an answer.

const relayDecisionDoneLabelScript = `
const assert = require('node:assert/strict');
const src = require('node:fs').readFileSync(process.argv[1], 'utf8');
const line = (name) => {
  const at = src.indexOf('\nconst ' + name + ' = ');
  assert.notEqual(at, -1, 'not found in the relay: const ' + name);
  return src.slice(at + 1, src.indexOf('\n', at + 1));
};
const fn = (name) => {
  const at = src.indexOf('\nfunction ' + name + '(');
  assert.notEqual(at, -1, 'not found in the relay: function ' + name);
  return src.slice(at + 1, src.indexOf('\n}\n', at) + 2);
};
const isDone = new Function([
  line('HIVE_VERDICT_NO_WORK'), line('ALREADY_DONE_REASON_KIND'), line('ALREADY_DONE_MERGED_PR_RE'),
  line('ALREADY_DONE_TEXT_RE'), line('COMMIT_SHA_RE'), fn('alreadyDoneVerdictFields'), fn('isAlreadyDoneNoWork'),
  'return isAlreadyDoneNoWork;',
].join('\n'))();
const reason = "PR #2414 (commit 92012377) already merged the workflow change, but the screenshot uploads fail with denied";
assert.equal(isDone({ verdict: 'no_work_needed', reason }), true, 'a plain already-done verdict still counts as done');
assert.equal(isDone({ verdict: 'no_work_needed', reason: 'nothing to change here' }), false, 'no done wording');
assert.equal(isDone({ verdict: 'no_work_needed', needsDecision: true, reason }), false, 'an issue that waits for a decision was marked already done');
`

func TestRelayDecisionVerdictIsNotAlreadyDone(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}
	relay, err := filepath.Abs("../../../bin/contributor-relay.js")
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("node", "-e", relayDecisionDoneLabelScript, relay).CombinedOutput(); err != nil {
		t.Fatalf("isAlreadyDoneNoWork: %v\n%s", err, out)
	}
}
