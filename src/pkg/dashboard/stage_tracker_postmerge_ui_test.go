package dashboard

import (
	"strings"
	"testing"
)

// TestStageTrackerPostMergeWiring pins the payload→row wiring of the
// post-merge follow (hivecommons/hive#28725): the merged lists' entries
// carry `post_merge`, the terminal-row synthesis carries it onto the row
// the SPA keeps for a merged pull request, and an unobserved post-merge
// column's hover names the followed pipeline.status once one exists.
func TestStageTrackerPostMergeWiring(t *testing.T) {
	html := indexHTML(t)
	for _, want := range []string{
		// The Go payload's hook: each merged list entry may carry the
		// followed facts (StageTrackerMerged.PostMerge).
		"post_merge: fact.post_merge || item.post_merge || null,",
		"post_merge: m.post_merge || prior.post_merge || null,",
		// The hover names what the follow read, not "not observed".
		"stageTrackerPostMergeTip(item)",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html missing post-merge follow wiring %q", want)
		}
	}
}

// TestStageTrackerPostMergeTerminalItemAndTip runs the terminal-row
// synthesis and the unobserved-column hover under node: a merged row kept
// by the SPA carries the follow's post_merge, and the hover says the
// followed status with its reason — or that nothing reports the column
// while no observation exists.
func TestStageTrackerPostMergeTerminalItemAndTip(t *testing.T) {
	html := indexHTML(t)
	runStageTrackerRowActionsScript(t, strings.Join([]string{
		jsConstLine(t, html, "STAGE_TRACKER_TERMINAL"),
		"var _stageTrackerTerminalFacts = {};",
		jsFunc(t, html, "stageTrackerTerminalItem"),
		jsFunc(t, html, "stageTrackerPostMergeTip"),
	}, "\n")+`
const assert = require('assert');
const key = 'o/r#1';

// No fact and none on the item: the hook is present but empty.
_stageTrackerTerminalFacts[key] = {};
let row = stageTrackerTerminalItem({ kind: 'pr', repo: 'o/r', number: 1 }, key);
assert.strictEqual(row.post_merge, null, 'no observation: null');

// The follow's fact rides the terminal row.
_stageTrackerTerminalFacts[key] = { post_merge: { status: 'green' } };
row = stageTrackerTerminalItem({ kind: 'pr', repo: 'o/r', number: 1 }, key);
assert.strictEqual(row.post_merge.status, 'green', 'the followed status rides the row');
assert.strictEqual(row.stage, STAGE_TRACKER_TERMINAL, 'still the terminal row');

// The item's own fact survives when the terminal fact has none.
_stageTrackerTerminalFacts[key] = {};
row = stageTrackerTerminalItem({ kind: 'pr', repo: 'o/r', number: 1, post_merge: { status: 'red' } }, key);
assert.strictEqual(row.post_merge.status, 'red', 'the item fact carries');

// The hover: followed says the status and why; nothing read says so.
assert.strictEqual(
  stageTrackerPostMergeTip({ post_merge: { status: 'red', reason: 'release: run 9 failed' } }),
  ' — followed: pipeline.status is red (release: run 9 failed)');
assert.strictEqual(
  stageTrackerPostMergeTip({ post_merge: { status: 'unknown' } }),
  ' — followed: pipeline.status is unknown');
assert.strictEqual(
  stageTrackerPostMergeTip({}),
  ' — not observed: nothing reports this column for a merged pull request yet (pipeline.status is unknown)');
`)
}
