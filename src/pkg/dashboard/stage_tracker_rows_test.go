package dashboard

import (
	"encoding/json"
	"slices"
	"strconv"
	"testing"
)

// stageTrackerRowsTestItems covers every way an item is or is not an
// Activity Monitor row: a PR nested under a listed issue (not a row), under an
// unlisted issue or a standing meta issue (still a row), or under an issue
// number only another repo lists (still a row); the standing meta issues
// themselves (never rows; a PR in their bucket still is); review notes whose
// source PR is drawn (folded away) and whose PR is not (the lowest-numbered
// note of the group stands for it, per repo).
func stageTrackerRowsTestItems() []StageTrackerItem {
	issue := func(repo string, n int) StageTrackerItem {
		return StageTrackerItem{Repo: repo, Number: n, Kind: "issue", Title: "issue " + strconv.Itoa(n)}
	}
	pr := func(repo string, n, under int) StageTrackerItem {
		return StageTrackerItem{Repo: repo, Number: n, Kind: "pr", Title: "pr " + strconv.Itoa(n), NestedUnder: under}
	}
	meta := func(repo string, n int, bucket string) StageTrackerItem {
		it := issue(repo, n)
		it.Bucket = bucket
		return it
	}
	note := func(repo string, n, of int) StageTrackerItem {
		it := issue(repo, n)
		it.ReviewNoteOf = of
		return it
	}
	metaPR := pr("org/a", 60, 0)
	metaPR.Bucket = repoWorkBucketDependencyDashboard
	return []StageTrackerItem{
		issue("org/a", 1),
		pr("org/a", 10, 1),
		pr("org/a", 11, 99),
		meta("org/a", 2, repoWorkBucketDependencyDashboard),
		pr("org/a", 12, 2),
		meta("org/a", 3, repoWorkBucketHiveAdvisory),
		pr("org/a", 20, 0),
		note("org/a", 30, 20),
		note("org/a", 31, 20),
		note("org/a", 41, 50),
		note("org/a", 40, 50),
		issue("org/a", 7),
		issue("org/b", 1),
		pr("org/b", 10, 1),
		pr("org/b", 13, 7),
		note("org/b", 32, 20),
		metaPR,
	}
}

func stageTrackerRowKeys(items []StageTrackerItem) []string {
	keys := []string{}
	for _, i := range stageTrackerRowIndices(items) {
		keys = append(keys, items[i].Kind+" "+items[i].Repo+"#"+strconv.Itoa(items[i].Number))
	}
	return keys
}

// TestStageTrackerRowIndices pins the Go mirror of the monitor's row rule
// (hivecommons/hive#23622): the payload's rows and the activity-detail widget
// count exactly these.
func TestStageTrackerRowIndices(t *testing.T) {
	got := stageTrackerRowKeys(stageTrackerRowsTestItems())
	want := []string{
		"issue org/a#1", "pr org/a#11", "pr org/a#12", "pr org/a#20", "issue org/a#40",
		"issue org/a#7", "issue org/b#1", "pr org/b#13", "issue org/b#32", "pr org/a#60",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("rows = %v\nwant   %v", got, want)
	}
	if got := stageTrackerRowKeys(nil); len(got) != 0 {
		t.Fatalf("no items: rows = %v", got)
	}
}

// TestStageTrackerRowIndicesMatchTheMonitorJS runs the SPA's own
// stageTrackerVisible / stageTrackerRowCount over the same items, so the
// payload's rows and the monitor's header pill cannot drift apart
// (hivecommons/hive#23622).
func TestStageTrackerRowIndicesMatchTheMonitorJS(t *testing.T) {
	items := stageTrackerRowsTestItems()
	itemsJSON, err := json.Marshal(items)
	if err != nil {
		t.Fatal(err)
	}
	keysJSON, err := json.Marshal(stageTrackerRowKeys(items))
	if err != nil {
		t.Fatal(err)
	}
	html := indexHTML(t)
	runStageTrackerRowActionsScript(t, stageTrackerRowsPreludeJS(t, html)+"\n"+jsFunc(t, html, "stageTrackerRowCount")+"\n"+stageTrackerRowsFixtureJS+`
const items = `+string(itemsJSON)+`;
const goKeys = `+string(keysJSON)+`;
const keys = rows => rows.map(r => r.kind + ' ' + r.repo + '#' + r.number);
assert.deepStrictEqual(keys(stageTrackerVisible(items, stageTrackerDefaultFilter(), ctx)), goKeys, 'the monitor draws the rows the payload counts');
assert.strictEqual(stageTrackerRowCount(items, ctx), goKeys.length, 'the header pill is the payload rows');
`)
}
