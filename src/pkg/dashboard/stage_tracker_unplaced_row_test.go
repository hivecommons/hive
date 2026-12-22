package dashboard

import (
	"os/exec"
	"strings"
	"testing"
)

// hivecommons/hive#25848: the operator could not find a newly opened pull
// request on the HAM board, and the browser's own in-page find could not
// find it either, because the row was not in the DOM. A stage-less (000-new)
// row took the anchor of its Open column (0) as its SORT key, and the
// default sort is 'furthest' descending — so the newest row on the board
// sorted below every row that was already moving, several pages in.
//
// The row must never sort last: it leads the 'furthest' order in both
// directions, and it is still recognisable as unplaced (its column anchor is
// still the Open column), so every stage-0 predicate is unchanged. Only the
// genuinely New row leads: the payload `new` block gates the flag, so a
// stage-0 row that is held (or blocked, a draft, filtered) keeps sinking by
// tier instead of flooding the first page.
const stageTrackerUnplacedRowFixture = `
const assert = require('assert');
const now = Date.parse('2026-01-01T12:00:00Z');
const H = 3600000, D = 24 * H;
const ago = (ms) => new Date(now - ms).toISOString();
const stages = [{ number: 10, short: 'Actionable' }, { number: 50, short: 'CI / Review' }, { number: 80, short: 'Merge queue' }, { number: 110, label: 'Merged' }];
const row = (number, over) => Object.assign({ kind: 'pr', repo: 'a/b', number, stage: 50, modifiers: [] }, over);
const items = [
  row(1, { stage: 80, stage_since: ago(3 * D), head: 'h1', ci_activity: { head: 'h1', state: 'passing' }, review_activity: { head: 'h1', state: 'approved' } }),
  row(2, { stage: 50, stage_since: ago(2 * D) }),
  row(3, { stage: 0, created_at: ago(H), labels: [], new: { since: ago(H), next_mover: 'hive', text: 'New · waiting for the stage-label pass (→ 050 review pending)' } }), // the new PR
  row(4, { stage: 10, stage_since: ago(D) }),
  row(5, { stage: 0, created_at: ago(2 * H), labels: ['hold'], modifiers: ['hold'] }), // held: parked, not New
];
const nums = (rows) => rows.map(it => it.number);
const F = (over) => stageTrackerNormalizeFilter(Object.assign(stageTrackerDefaultFilter(), over));

// The unplaced row is marked for the ordering, not renumbered: its COLUMN is
// still the Open one, and its order key is the Open anchor.
assert.strictEqual(stageTrackerSortKey(items[2], stages).anchor, 0, 'the order key is the Open column');
assert.ok(!stageTrackerSortKey(items[0], stages).unplaced, 'a placed row is not unplaced');
assert.ok(!stageTrackerSortKey(items[4], stages).unplaced, 'a held stage-0 row is not unplaced: only the payload new block leads');

// It leads the default (furthest) order in both directions, so neither the
// default view nor the arrow can bury it.
assert.strictEqual(nums(stageTrackerSort(items, stages, F({ sort: 'furthest' })))[0], 3, 'furthest desc leads with the unplaced row');
assert.strictEqual(nums(stageTrackerSort(items, stages, F({ sort: 'furthest', dir: 'asc' })))[0], 3, 'the arrow never sinks the unplaced row');
assert.deepStrictEqual(nums(stageTrackerSort(items, stages, F({ sort: 'furthest' }))), [3, 1, 2, 4, 5], 'then furthest along, as before, with the held stage-0 row sunk last');

// Still recognisable as unplaced: the COLUMN anchor is the Open column, so
// the strip lights Open, the pager can offer the Open column, and every
// stage-0 predicate still reads it as unstaged.
assert.strictEqual(stageTrackerAnchor(0, stages, 'pr', items[2], false), 0, 'an unplaced row lights Open');
assert.ok(stageTrackerInSortColumn(items[2], '0', stages, null), 'an unplaced row belongs to the Open column');
assert.ok(stageTrackerUnplacedStage(items[2].stage) && !stageTrackerUnplacedStage(items[1].stage), 'the unplaced predicate reads stage 0 only');
assert.deepStrictEqual([stageTrackerSortKey(items[2], stages).unplaced, stageTrackerSortKey(items[1], stages).unplaced], [true, false]);

// 'waiting' keeps its own meaning (longest wait first): the unplaced row is
// the youngest, and a maintainer who asks for that order gets it.
assert.strictEqual(nums(stageTrackerSort(items, stages, F({ sort: 'waiting' })))[0], 1, 'longest wait first');

// The pager reports the whole set and page 1 opens on the unplaced row, so
// the board's rows and its "showing X–Y of N" line agree on what exists.
const paged = stageTrackerPage(stageTrackerSort(items, stages, F({ sort: 'furthest' })), F({ sort: 'furthest' }));
assert.strictEqual(paged.total, 5, 'the pager counts every row, not just the page');
assert.strictEqual(paged.rows[0].number, 3, 'page 1 opens on the unplaced row');
console.log('ok');
`

func TestStageTrackerUnplacedRowLeadsTheBoard(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH — the unplaced-row ordering was NOT executed by this run")
	}
	html := indexHTML(t)
	script := strings.Join([]string{
		"const window = {};",
		"const esc = s => String(s);",
		"function stageTrackerIcon() { return ''; }",
		"function stageTrackerSaveFilter() {}",
		"function renderStageTracker() {}",
		jsConstLine(t, html, "STAGE_TRACKER_PAGE_SIZES"),
		jsConstLine(t, html, "STAGE_TRACKER_DEFAULT_PAGE_SIZE"),
		jsConstLine(t, html, "STAGE_TRACKER_MS_PER_HOUR"),
		jsConstLine(t, html, "STAGE_TRACKER_AGE_MS"),
		jsConstLine(t, html, "STAGE_TRACKER_ATTENTION_STAGES"),
		jsConstLine(t, html, "STAGE_TRACKER_SORTS"),
		jsConstLine(t, html, "STAGE_TRACKER_TERMINAL"),
		jsConstLine(t, html, "STAGE_TRACKER_PATH"),
		jsConstLine(t, html, "STAGE_TRACKER_PR_COLUMN"),
		jsConstLine(t, html, "STAGE_TRACKER_MERGE_COLUMN"),
		jsConstLine(t, html, "STAGE_TRACKER_NEEDS_DECISION"),
		jsConstLine(t, html, "STAGE_TRACKER_ISSUE_NEEDS_DECISION"),
		jsConstLine(t, html, "STAGE_TRACKER_ISSUE_DECISION_COLUMN"),
		jsConstLine(t, html, "STAGE_TRACKER_TRIAGE_NEEDED"),
		jsConstLine(t, html, "STAGE_TRACKER_POSSIBLY_EXISTS"),
		jsConstLine(t, html, "STAGE_TRACKER_OPEN_FOR_DISCUSSION"),
		jsConstLine(t, html, "STAGE_TRACKER_PRE_MERGE_SOAK"),
		jsConstLine(t, html, "STAGE_TRACKER_HUMAN_MODS"),
		stageTrackerTierJS(t, html),
		jsFunc(t, html, "stageTrackerDefaultFilter"),
		"var _stageTrackerFilter = stageTrackerDefaultFilter();",
		jsFunc(t, html, "stageTrackerAnchor"),
		jsFunc(t, html, "stageTrackerLinkedDrawnHere"),
		jsFunc(t, html, "stageTrackerLinkedSuperseder"),
		jsFunc(t, html, "stageTrackerLinkedSupersededGone"),
		jsFunc(t, html, "stageTrackerLinkedSupersededTip"),
		jsFunc(t, html, "stageTrackerLinkedSorted"),
		jsConstLine(t, html, "STAGE_TRACKER_COVERED_BY_PR"),
		jsFunc(t, html, "stageTrackerLeadStage"),
		jsFunc(t, html, "stageTrackerLead"),
		jsFunc(t, html, "stageTrackerSortKey"),
		jsFunc(t, html, "stageTrackerUnplacedStage"),
		jsFunc(t, html, "stageTrackerRegressionHandled"),
		jsFunc(t, html, "stageTrackerNeedsAttention"),
		jsFunc(t, html, "stageTrackerWaitSince"),
		jsConstBlock(t, html, "STAGE_TRACKER_ICONS"),
		stageTrackerActedJS(t, html),
		jsFunc(t, html, "stageTrackerNormalizeFilter"),
		jsFunc(t, html, "stageTrackerTrackLead"),
		jsFunc(t, html, "stageTrackerWorkflowOf"),
		jsFunc(t, html, "stageTrackerWorkflowColumnIndex"),
		jsFunc(t, html, "stageTrackerInSortColumn"),
		jsFunc(t, html, "stageTrackerSort"),
		jsFunc(t, html, "stageTrackerPage"),
	}, "\n") + stageTrackerUnplacedRowFixture
	cmd := exec.Command(node, "-e", script)
	if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "ok") {
		t.Fatalf("node unplaced-row fixture failed: %v\n%s", err, out)
	}
}
