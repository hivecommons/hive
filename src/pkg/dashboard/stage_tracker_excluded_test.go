package dashboard

import (
	"os/exec"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The excluded stage on the board (operator directive, 2026-12-21): an open
// issue the pipeline holds out on purpose wears stage/005-excluded and the
// tracker keeps it — the row lands in a lane with its reason, instead of the
// blank stage that made held, blocked and sidelined issues invisible. A
// held issue keeps the hold pill and its "Open · hold" reading beside the
// stage; an issue still wearing a pre-hold stage label (the reconciler's
// write pending) still blanks as before.
func TestStageTrackerExcludedStageShows(t *testing.T) {
	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	s := newTestServer()
	store := stagelabels.NewStore("", func() time.Time { return now })

	status := minimalPayload()
	status.HiveID = "hv-test"
	status.Repos = []FrontendRepo{{
		Name: "console", Full: "acme/console",
		ActionableIssues: []any{
			github.Issue{Number: 31, Title: "Held with the excluded stage", Author: "pat", AuthorIsHuman: true, Labels: []string{"hold", "stage/005-excluded"}},
			github.Issue{Number: 32, Title: "Blocked with the excluded stage", Author: "pat", AuthorIsHuman: true, Labels: []string{"blocked", "stage/005-excluded"}},
			github.Issue{Number: 33, Title: "Held wearing a stale park", Author: "pat", AuthorIsHuman: true, Labels: []string{"hold", "stage/045-needs-decision"}},
		},
	}}
	s.UpdateStatus(status)
	resp := s.buildStageTracker(s.status, store, now)

	held := trackerItem(t, resp, "issue", 31)
	if held.Stage != stagelabels.Excluded.Number() || held.StageLabel != stagelabels.Excluded.Label() {
		t.Fatalf("held issue with the excluded stage = %d (%q), want %d (%q)", held.Stage, held.StageLabel, stagelabels.Excluded.Number(), stagelabels.Excluded.Label())
	}
	if !hasMod(held, modHold) {
		t.Fatalf("held issue modifiers %v, want the hold pill beside the stage", held.Modifiers)
	}

	blocked := trackerItem(t, resp, "issue", 32)
	if blocked.Stage != stagelabels.Excluded.Number() {
		t.Fatalf("blocked issue with the excluded stage = %d, want %d", blocked.Stage, stagelabels.Excluded.Number())
	}
	if !hasMod(blocked, modBlocked) {
		t.Fatalf("blocked issue modifiers %v, want blocked", blocked.Modifiers)
	}

	// A stale park the hold caught (the reconciler's 005 write still due)
	// still blanks: the guard passes only the excluded stage through.
	stale := trackerItem(t, resp, "issue", 33)
	if stale.Stage != 0 {
		t.Fatalf("held issue wearing a stale 045 = stage %d, want blanked", stale.Stage)
	}

	// The caption leads with Open and keeps the reason; the strip's short
	// word is the Open column's. Neither says "Out of the pipeline".
	caption, actor := stageTrackerCaption(stagelabels.Excluded, "held: hold", "", "issue", false, stagelabels.Record{}, false, 0, "")
	if !strings.HasPrefix(caption, "Open") || !strings.Contains(caption, "held by hold") || actor != "maintainer" {
		t.Fatalf("excluded caption = %q actor %q", caption, actor)
	}
	if strings.Contains(caption, "Out of the pipeline") {
		t.Fatalf("excluded caption still says Out of the pipeline: %q", caption)
	}
	if got := stageTrackerShort(stagelabels.Excluded); got != "Open" {
		t.Fatalf("excluded short = %q, want Open", got)
	}
	// Presentation only: the row keeps stage 5 so it sorts among open work
	// (above a blank stage 0, below the ladder), never last.
	items := []StageTrackerItem{{Stage: 10}, {Stage: 5}, {Stage: 0}}
	sort.SliceStable(items, stageTrackerLess(items))
	if got := []int{items[0].Stage, items[1].Stage, items[2].Stage}; got[0] != 10 || got[1] != 5 || got[2] != 0 {
		t.Fatalf("excluded sort order = %v, want 10,5,0 (among open, not last past stage 0)", got)
	}

	// The payload's stage list carries the new stage, so the SPA can name it.
	found := false
	for _, st := range resp.Stages {
		if st.Number == stagelabels.Excluded.Number() {
			found = true
		}
	}
	if !found {
		t.Fatalf("the stage list does not carry %s", stagelabels.Excluded.Label())
	}
}

// The scanner band never offers an excluded issue: 005 is bookkeeping, and
// the lane's predicate resolves the stage exactly as the board does. The
// same issue at 010 is offered, so the pin is the stage, not the harness.
func TestScannerLaneDoesNotClaimExcludedStage(t *testing.T) {
	h := &ContributeWSHub{}
	now := time.Now()
	if h.scannerLaneClaimable("acme/console", map[string]any{
		"number": float64(31), "title": "Sidelined", "labels": []any{stagelabels.Excluded.Label()},
	}, now) {
		t.Fatal("an excluded issue was offered to the scanner lane")
	}
	if !h.scannerLaneClaimable("acme/console", map[string]any{
		"number": float64(32), "title": "Work", "labels": []any{stagelabels.Actionable.Label()},
	}, now) {
		t.Fatal("an actionable issue must stay scanner-claimable")
	}
}

// The board's word for a stage/005 item is the Open column's: "Open ·
// <qualifier>" through the same helper as any other open row, with the
// reason still visible and no distinct exclusion treatment (operator
// directive, 2026-12-21). The qualifier table is covered by
// stage_tracker_excluded_open.test.js; this runs the real row renderer and
// list order.
func TestStageTrackerExcludedRendersAsOpen(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH — the excluded row presentation was NOT executed by this run")
	}
	html := indexHTML(t)
	script := stageTrackerRowsPreludeJS(t, html) + stageTrackerRowsFixtureJS + `
const stagesEx = stages.concat([{ number: 5, label: 'Open', short: 'Open', description: 'Open, not on the ladder: the reason names why' }]);
const F = (over) => stageTrackerNormalizeFilter(Object.assign(stageTrackerDefaultFilter(), over));
const openWord = (h) => (strip(h).match(/<span class="ham-seg-t">([^<]*)<\/span>/) || [])[1];
const HOUR = 3600000;

// Held: the hold's existing "Open · hold" treatment, not the excluded one.
let row = stageTrackerRowHtml({ repo: 'acme/console', number: 31, kind: 'issue', title: 'Held stage/005', stage: 5, reason: 'held: hold', caption: 'Open — held by hold', labels: ['hold'], modifiers: ['hold'] }, stagesEx, ctx);
assert.strictEqual(openWord(row), 'Open · hold', row);
assert.deepStrictEqual(segStates(row), ['active ham-open-hold ham-human-gated', T, T, T, T, T, 'todo cap'], 'excluded held keeps only the hold treatment: ' + row);
assert.ok(tooltip(row).includes('Open · hold'), tooltip(row));
assert.ok(tooltip(row).includes('held by hold'), 'the reason stays in the detail: ' + tooltip(row));
assert.ok(!text(row).includes('Out of the pipeline'), text(row));

// Filtered: ordinary neutral Open styling (no ham-open-* exception class),
// with the reason still in the tooltip.
row = stageTrackerRowHtml({ repo: 'acme/console', number: 32, kind: 'issue', title: 'Sidelined proposal', stage: 5, reason: 'outside the pipeline: filtered', caption: "Open — filtered out by the project's issue filter" }, stagesEx, ctx);
assert.strictEqual(openWord(row), 'Open · filtered', row);
assert.deepStrictEqual(segStates(row), ['active', T, T, T, T, T, 'todo cap'], 'excluded filtered uses plain Open styling: ' + row);
assert.ok(!strip(row).includes('ham-open-hold') && !strip(row).includes('ham-open-blocked'), 'no distinct exclusion treatment: ' + strip(row));
assert.ok(tooltip(row).includes('filtered out by the project'), tooltip(row));
assert.ok(!tooltip(row).includes('Out of the pipeline') && !text(row).includes('Out of the pipeline'), tooltip(row));

// Tracker / umbrella / RFC qualifiers come from the same helper.
row = stageTrackerRowHtml({ repo: 'acme/console', number: 33, kind: 'issue', title: 'Dependency Dashboard', stage: 5, reason: 'standing meta issue, not work: dependency_dashboard', caption: 'Open — standing meta issue, not work: dependency_dashboard' }, stagesEx, ctx);
assert.strictEqual(openWord(row), 'Open · tracker', row);
row = stageTrackerRowHtml({ repo: 'acme/console', number: 34, kind: 'issue', title: 'Epic: cache', stage: 5, reason: 'standing meta issue, not work: epic', umbrella: 'label:epic' }, stagesEx, ctx);
assert.strictEqual(openWord(row), 'Open · umbrella', row);
row = stageTrackerRowHtml({ repo: 'acme/console', number: 35, kind: 'issue', title: '[RFC] cache design', stage: 5, reason: 'outside the pipeline: filtered', caption: "Open — filtered out by the project's issue filter", labels: ['proposal'] }, stagesEx, ctx);
assert.strictEqual(openWord(row), 'Open · open for discussion', row);

// List order: stage 5 shares the Open anchor, so it sorts among open rows by
// wait, never banished below a blank stage 0.
const openAnchor = stageTrackerSortKey({ kind: 'issue', stage: 5 }, stagesEx).anchor;
assert.strictEqual(openAnchor, stageTrackerSortKey({ kind: 'issue', stage: 0 }, stagesEx).anchor, '005 anchors on the Open column');
const high = { kind: 'issue', repo: 'a/b', number: 10, stage: 10, stage_since: new Date(now - HOUR).toISOString() };
const excluded = { kind: 'issue', repo: 'a/b', number: 5, stage: 5, stage_since: new Date(now - 3 * 24 * HOUR).toISOString() };
const blank = { kind: 'issue', repo: 'a/b', number: 0, stage: 0, stage_since: new Date(now - HOUR).toISOString() };
assert.deepStrictEqual(stageTrackerSort([blank, high, excluded], stagesEx, F({ sort: 'furthest' })).map(it => it.stage), [10, 5, 0], '005 sorts among open work, not last');
console.log('ok');
`
	// Over stdin: the lifted fixture exceeds Linux's per-argument limit,
	// the same note stage_tracker_ui_rows_test.go carries.
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "ok") {
		t.Fatalf("node output = %q", out)
	}
}
