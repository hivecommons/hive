package dashboard

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
)

func claimedIssueRow(claim *StageTrackerClaimProgress) StageTrackerItem {
	return StageTrackerItem{Kind: "issue", Repo: "acme/repo", Number: 3,
		Simple: &StageTrackerSimple{Stage: simpleStageClaimed},
		Work:   &StageTrackerWork{Claim: claim}}
}

// What a claim's own progress (work.claim) makes the rule answer: a claim
// handed out with no worker on it yet waits for its worker, a claim past its
// no-evidence window is released, and only live work leaves the item moving
// as a normal claim (hivecommons/hive#27807).
func TestClaimProgressFeedsTheRule(t *testing.T) {
	report := time.Now().Add(-time.Minute)
	for _, tc := range []struct {
		name  string
		claim *StageTrackerClaimProgress
		step  askpolicy.StepKind
		line  string
	}{
		{"handed to a relay, no session and no activity", &StageTrackerClaimProgress{State: claimProgressStarting}, askpolicy.StepWait, "its holder has not started working it"},
		{"a reporting session", &StageTrackerClaimProgress{State: claimProgressStarting, LastReportAt: &report}, askpolicy.StepDispatch, ""},
		{"a sign of work inside the window", &StageTrackerClaimProgress{State: claimProgressWorking}, askpolicy.StepDispatch, ""},
		{"past the no-evidence window", &StageTrackerClaimProgress{State: claimProgressQuiet}, askpolicy.StepReleaseClaim, "releasing the claim"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := askpolicy.Resolve(stageTrackerAskFacts(claimedIssueRow(tc.claim)), nil)
			if o.State != askpolicy.StateMoving {
				t.Fatalf("state = %q (%s), want moving", o.State, o.Line())
			}
			if o.Step == nil || o.Step.Kind != tc.step {
				t.Fatalf("step = %+v, want %q", o.Step, tc.step)
			}
			if tc.line != "" && !strings.Contains(o.Line(), tc.line) {
				t.Fatalf("line = %q, want it to say %q", o.Line(), tc.line)
			}
		})
	}
	// A worker that reported it cannot proceed, with the hive's steps spent,
	// is stuck: a stuck item never reads as a normal claim.
	stuck := claimedIssueRow(nil)
	stuck.workerFinding, stuck.Labels = "could not move it", []string{askpolicy.LabelStuck}
	if o := askpolicy.Resolve(stageTrackerAskFacts(stuck), stageTrackerAskTried(stuck)); o.State != askpolicy.StateStuck {
		t.Fatalf("state = %q (%s), want stuck", o.State, o.Line())
	}
}

// The lit chevron on a claimed row reads plain "Claimed" only with live work
// on the claim: handed to a relay with no worker session, past its window, or
// stuck, it carries a word instead (hivecommons/hive#27807).
func TestStageTrackerClaimedChevronWaitsForItsWorker(t *testing.T) {
	health, err := os.ReadFile("static-src/js/tracker-health.js")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := os.ReadFile("static-src/js/tracker-row-simple.js")
	if err != nil {
		t.Fatal(err)
	}
	runNodeScript(t, `
const assert = require('assert');
`+string(health)+`
`+string(rows)+`
// The row's flag, read from the payload's work.claim.
const claim = c => stageTrackerClaimWantsWorker({ work: { claim: c } });
assert.strictEqual(stageTrackerClaimWantsWorker({}), false, 'no work field: nothing to say');
assert.strictEqual(claim({ state: 'starting' }), true, 'handed out, no session and no activity');
assert.strictEqual(claim({ state: 'starting', last_report_at: '2026-12-29T00:00:00Z' }), false, 'a reporting session');
assert.strictEqual(claim({ state: 'working' }), false, 'a sign of work inside the window');
assert.strictEqual(claim({ state: 'quiet' }), true, 'past the no-evidence window');

// The chevron: plain "Claimed" stands only on live work.
const awaiting = { state: 'moving', line: 'Waiting: its holder has not started working it' };
const quiet = (outcome, opts) => stageTrackerQuietLabel({ stage: 'Claimed', outcome }, 0, opts).words;
assert.strictEqual(quiet(awaiting, { claimQuiet: true }), 'Claimed · waiting', 'handed to a relay, no session and no activity: not plain "Claimed"');
assert.strictEqual(quiet(awaiting, { claimQuiet: false }), 'Claimed', 'a reporting session, or a sign of work: "Claimed"');
assert.strictEqual(quiet({ state: 'moving', line: 'The hive is releasing the claim: its claim lapsed' }, { claimQuiet: true }), 'Claimed · waiting', 'past the window: not plain "Claimed"');
assert.strictEqual(quiet({ state: 'stuck', line: 'Stuck: a worker could not move it' }, { claimQuiet: true }), 'Claimed · stuck', 'stuck: never "Claimed"');
assert.strictEqual(quiet(awaiting, {}), 'Claimed', 'a payload without work.claim keeps the stage word');

// The hover says what the row waits for, from the rule's line.
assert.deepStrictEqual(stageTrackerQuietLabel({ stage: 'Claimed', outcome: awaiting }, 0, { claimQuiet: true }).reasons,
  ['Waiting: its holder has not started working it']);
// The row passes the flag through to the quiet chevron.
assert.strictEqual(stageTrackerSimpleLabel({ stage: 'Claimed', outcome: awaiting }, {}, 0, { claimQuiet: true }).words, 'Claimed · waiting');
`)
}
