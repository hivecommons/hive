package dashboard

import (
	"os/exec"
	"strings"
	"testing"
)

// stageTrackerColumnSortFixture drives the column-header sort under node:
// the clicked column's rows lead (attention-first, then longest on step,
// the arrow flipping only that age key), every other row follows in
// furthest-along order, CI and Review split the 050 lanes, a bound
// workflow model's columns match only its own rows, and a header click /
// Sort menu entry / am.col URL all land on the same filter.
const stageTrackerColumnSortFixture = `
const assert = require('assert');
const now = Date.parse('2026-01-01T12:00:00Z');
const H = 3600000, D = 24 * H;
const ago = (ms) => new Date(now - ms).toISOString();
const stages = [{ number: 10, short: 'Actionable' }, { number: 20, short: 'Claimed' }, { number: 30, short: 'PR in progress' }, { number: 50, short: 'CI / Review' }, { number: 80, short: 'Merge queue' }, { number: 110, label: 'Merged' }];
const row = (number, over) => Object.assign({ kind: 'pr', repo: 'a/b', number, stage: 50, modifiers: [] }, over);
const items = [
  row(1, { stage: 80, stage_since: ago(D) }),
  row(2, { stage: 80, stage_since: ago(5 * D) }),
  row(3, { stage_since: ago(2 * D), head: 'h3', ci_activity: { head: 'h3', state: 'failing' } }),
  row(4, { stage_since: ago(3 * D), head: 'h4', ci_activity: { head: 'h4', state: 'passing' }, review_activity: { head: 'h4', state: 'running' } }),
  row(5, { stage: 30, stage_since: ago(4 * D) }),
  row(6, { stage: 80, stage_since: ago(2 * H), modifiers: ['stalled'] }),
];
const nums = (rows) => rows.map(it => it.number);
const F = (over) => stageTrackerNormalizeFilter(Object.assign(stageTrackerDefaultFilter(), over));

// The clicked column first (attention, then longest on step), the rest furthest along.
assert.deepStrictEqual(nums(stageTrackerSort(items, stages, F({ sort: 'column', col: '80' }))), [6, 2, 1, 4, 3, 5]);
// The arrow flips the age key inside the column only.
assert.deepStrictEqual(nums(stageTrackerSort(items, stages, F({ sort: 'column', col: '80', dir: 'asc' }))), [6, 1, 2, 4, 3, 5]);
assert.deepStrictEqual(nums(stageTrackerSort(items, stages, F({ sort: 'column', col: '30' }))), [5, 6, 2, 1, 4, 3]);
// CI and Review are separate lanes of column 050.
assert.deepStrictEqual(nums(stageTrackerSort(items, stages, F({ sort: 'column', col: 'ci' }))), [3, 6, 2, 1, 4, 5]);
assert.deepStrictEqual(nums(stageTrackerSort(items, stages, F({ sort: 'column', col: 'review' }))), [4, 6, 2, 1, 3, 5]);
const settled = row(7, { head: 'h7', ci_activity: { head: 'h7', state: 'passing' }, review_activity: { head: 'h7', state: 'approved' } });
assert.ok(stageTrackerInSortColumn(settled, 'ci', stages, null) && stageTrackerInSortColumn(settled, 'review', stages, null), 'a 050 row with neither lane leading counts under both');
assert.deepStrictEqual(nums(items), [1, 2, 3, 4, 5, 6], 'sorting does not mutate the payload');

// A bound model's column matches only that model's rows.
const workflows = { repos: { 'x/wf': { name: 'techdocs', version: '1', columns: [{ label: 'Asked', numbers: [10] }, { label: 'Doing', numbers: [30] }, { label: 'Done', terminal: true }] } } };
const wfRow = row(8, { repo: 'x/wf', kind: 'issue', stage: 30, stage_since: ago(H) });
assert.ok(stageTrackerInSortColumn(wfRow, 'wf:techdocs@1:1', stages, workflows));
assert.ok(!stageTrackerInSortColumn(wfRow, '30', stages, workflows), 'a model row never matches a hive-default column');
assert.ok(!stageTrackerInSortColumn(items[4], 'wf:techdocs@1:1', stages, workflows), 'a hive-default row never matches a model column');
assert.deepStrictEqual(nums(stageTrackerSort(items.concat([wfRow]), stages, F({ sort: 'column', col: 'wf:techdocs@1:1' }), { workflows }))[0], 8);

// The Sort menu lists every header column, the model's after hive-default's.
assert.deepStrictEqual(stageTrackerSortColumnOptions(stages, workflows).map(o => o.value + '=' + o.label), [
  'column:0=Open', 'column:10=Actionable', 'column:20=Claimed', 'column:30=PR in progress', 'column:ci=CI', 'column:review=Review', 'column:80=Merge queue',
  'column:wf:techdocs@1:0=Asked (techdocs@1)', 'column:wf:techdocs@1:1=Doing (techdocs@1)', 'column:wf:techdocs@1:2=Done (techdocs@1)',
]);

// A column sort needs a known column; other sorts carry none.
assert.strictEqual(F({ sort: 'column' }).sort, 'furthest');
assert.strictEqual(F({ sort: 'column', col: '80"><x' }).sort, 'furthest');
assert.strictEqual(F({ sort: 'waiting', col: '80' }).col, '');

// Header clicks: a new column sorts descending, the same column flips; since is Longest waiting.
const click = (key, value) => { hamFilter(key, value); return _stageTrackerFilter.sort + ':' + _stageTrackerFilter.col + ':' + _stageTrackerFilter.dir; };
assert.strictEqual(click('column', '80'), 'column:80:desc');
assert.strictEqual(click('column', '80'), 'column:80:asc');
assert.strictEqual(click('column', 'ci'), 'column:ci:desc');
assert.strictEqual(click('column', 'since'), 'waiting::desc');
assert.strictEqual(click('column', 'since'), 'waiting::asc');
// The Sort menu sets the same filter.
assert.strictEqual(click('sort', 'column:review'), 'column:review:asc');
assert.strictEqual(click('sort', 'newest'), 'newest::asc');

// am.col rides the URL view and reads back.
const link = stageTrackerViewUrl('https://hive.example/', F({ sort: 'column', col: 'review', dir: 'asc' }), STAGE_TRACKER_GROUP_DEFAULT);
assert.strictEqual(new URL(link).searchParams.get('am.col'), 'review');
const back = stageTrackerFilterFromUrl(link).filter;
assert.deepStrictEqual([back.sort, back.col, back.dir], ['column', 'review', 'asc']);
assert.ok(!stageTrackerViewUrl('https://hive.example/', F({}), STAGE_TRACKER_GROUP_DEFAULT).includes('am.col'), 'the default view carries no am.col');

// Header cells carry the column each one sorts by.
const head = stageTrackerHeaderHtml(stages);
for (const col of ['0', '10', '20', '30', 'ci', 'review', '80']) assert.ok(head.includes('data-ham-sort-col="' + col + '"'), col + ': ' + head);
console.log('ok');
`

func TestStageTrackerColumnSortJS(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH — tracker column sort was NOT executed by this run")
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
		jsConstLine(t, html, "STAGE_TRACKER_GROUPS"),
		jsConstLine(t, html, "STAGE_TRACKER_GROUP_DEFAULT"),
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
		jsFunc(t, html, "stageTrackerSortColumnOptions"),
		jsFunc(t, html, "stageTrackerSort"),
		jsFunc(t, html, "hamFilter"),
		jsFunc(t, html, "stageTrackerFilterFromUrl"),
		jsConstLine(t, html, "STAGE_TRACKER_URL_PREFIX"),
		jsConstLine(t, html, "STAGE_TRACKER_URL_KEYS"),
		jsConstLine(t, html, "STAGE_TRACKER_URL_BOOLS"),
		jsConstLine(t, html, "STAGE_TRACKER_URL_LISTS"),
		jsConstLine(t, html, "STAGE_TRACKER_URL_CREDENTIAL_PARAMS"),
		jsFunc(t, html, "stageTrackerViewUrl"),
		jsFunc(t, html, "stageTrackerHeaderHtml"),
	}, "\n") + stageTrackerColumnSortFixture
	cmd := exec.Command(node, "-e", script)
	if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "ok") {
		t.Fatalf("node tracker column sort fixture failed: %v\n%s", err, out)
	}
}
