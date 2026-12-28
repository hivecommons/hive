package dashboard

import (
	"os"
	"testing"

	stageengineprstage "github.com/hivecommons/hive/pkg/stageengine/prstage"
)

// "passed" means the review approved or left the decision to a person: the
// pill says who is asked, the chevron what the review did (hivecommons/hive#27631),
// and a check the hive is re-running is CI, not a fix somebody owes.
func TestStageTrackerChevronSaysWhoIsNext(t *testing.T) {
	const question = "@owner should confirm that the site declines analytics?"
	ask := func(stage int, ci, review, blocker string) StageTrackerItem {
		it := consistencyPR(stage, ci, review)
		it.ReviewActivity.Blocker, it.NeedsHuman = blocker, true
		return it
	}
	answered := ask(50, "passing", reviewStateHumanDecision, question)
	answered.reviewAnswered, answered.NeedsHuman = true, false
	approved := ask(85, "passing", reviewStateApproved, "")
	rerun := func(ci, review string) StageTrackerItem {
		it := consistencyPR(50, ci, review)
		it.Reason = stageengineprstage.StageReasonCIRerunRunning
		return it
	}
	otherHead := rerun("failing", reviewStateApproved)
	otherHead.reasonOnOtherHead = true
	conflicts := rerun("running", reviewStateApproved)
	conflicts.baseConflict = true
	worked := rerun("failing", reviewStateApproved)
	worked.CodeActivity = consistencyActivity("fixing")
	for _, tc := range []struct {
		name        string
		item        StageTrackerItem
		stage, fact string
		asks        bool
	}{
		{"the verdict asks a person", ask(85, "passing", reviewStateHumanDecision, question), simpleStageReview, simpleFactPassed, true},
		{"the verdict asks and recorded no question", ask(85, "passing", reviewStateHumanDecision, ""), simpleStageReview, simpleFactPassed, true},
		{"a person answered that verdict", answered, simpleStageReview, simpleFactPassed, false},
		{"approved, and a person is needed for something else", approved, simpleStageReview, simpleFactPassed, true},
		{"the hive re-runs a check that still reads red", rerun("failing", reviewStateApproved), simpleStageCI, simpleFactRerunning, false},
		{"the hive re-runs a check that already runs", rerun("running", reviewStateApproved), simpleStageCI, simpleFactRerunning, false},
		{"that re-run was recorded for an older head", otherHead, simpleStagePR, simpleFactRed, false},
		{"a conflict comes first", conflicts, simpleStagePR, simpleFactConflicts, false},
		{"a worker is on it", worked, simpleStagePR, simpleFactRed, false},
		{"the review asked for changes", rerun("failing", reviewStateChangesRequested), simpleStagePR, simpleFactRed, false},
	} {
		s := consistencyApply(tc.item).Items[0].Simple
		if s.Stage != tc.stage || s.Fact != tc.fact || s.NeedsDecision != tc.asks {
			t.Errorf("%s: %q %q asks=%v, want %q %q asks=%v", tc.name, s.Stage, s.Fact, s.NeedsDecision, tc.stage, tc.fact, tc.asks)
		}
	}
}

// The Simple row's lit chevron draws both facts.
func TestStageTrackerChevronDrawsWhoIsNext(t *testing.T) {
	src, err := os.ReadFile("static-src/js/tracker-row-simple.js")
	if err != nil {
		t.Fatal(err)
	}
	runNodeScript(t, string(src)+`
const assert = require('assert');
const say = (stage, fact, opts) => stageTrackerSimpleLabel({ stage, fact }, {}, 0, opts).words;
assert.deepStrictEqual([
  say('Review', 'changes requested'), say('Review', 'not started', { work: 'waiting' }), say('Review', 'passed'), say('Review', 'filed for help'), say('Review', '2/5'),
  say('Review', '', { work: 'waiting' }), say('Review', '2/5', { work: 'waiting' }), say('Review', 'asks a person'),
  say('PR in progress', 'changes requested'), say('PR in progress', 'changes requested', { work: 'waiting' }), say('PR in progress', 'fix owed', { work: 'waiting' }),
  say('CI', 're-running a check'), say('CI', '13/30'), say('CI', ''), say('CI', 'passed'),
], ['Review · changes requested', 'Review · not started', 'Review · passed', 'Review · filed for help', 'Review · 2/5',
  'Review', 'Review · 2/5', 'Review',
  'PR in progress · changes requested', 'PR in progress · changes requested', 'PR waiting',
  'CI · re-running a check', 'CI · 13/30', 'CI', 'CI']);
`)
}
