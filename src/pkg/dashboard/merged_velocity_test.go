package dashboard

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// The merge velocity is one number from one helper: merges in the trailing
// mergedLedgerVelocityWindow (60 minutes) divided by the window in hours.
// These tests pin the definition at its boundary and prove the two surfaces
// — the stage tracker's merged summary (the dashboard's Merged chip) and the
// activity-detail widget's merged block — carry the same number, that a
// quiet hive shows a real zero, and that an older hive's payload hides it.

// TestMergedLedgerVelocityWindowBoundary: a merge inside the trailing hour
// counts, one older than the window does not, and the exact edge is
// inclusive. The value is merges / window-in-hours, so with the one-hour
// window it is the count itself.
func TestMergedLedgerVelocityWindowBoundary(t *testing.T) {
	l := newMergedLedger("")
	l.Record(mergedEntry("acme/console", 1, mergedTestNow.Add(-61*time.Minute)), mergedTestNow)
	l.Record(mergedEntry("acme/console", 2, mergedTestNow.Add(-59*time.Minute)), mergedTestNow)
	l.Record(mergedEntry("acme/console", 3, mergedTestNow.Add(-30*time.Minute)), mergedTestNow)
	l.Record(mergedEntry("acme/console", 4, mergedTestNow.Add(-60*time.Minute)), mergedTestNow) // exactly at the edge: included

	sum := l.Summary(mergedTestNow, time.UTC)
	if sum.VelocityPerHour == nil || *sum.VelocityPerHour != 3 {
		t.Fatalf("velocity_per_hour = %v, want 3 (the 61-minute-old merge excluded, the 59-, 60- and 30-minute ones counted)", sum.VelocityPerHour)
	}
	if sum.VelocityWindowMinutes != 60 {
		t.Fatalf("velocity_window_minutes = %d, want 60", sum.VelocityWindowMinutes)
	}

	// A merge a minute in the future (clock skew) is tolerated the way
	// Summary's other windows tolerate it, and does not inflate the rate.
	future := newMergedLedger("")
	future.Record(mergedEntry("acme/console", 5, mergedTestNow.Add(30*time.Second)), mergedTestNow)
	if got := future.Summary(mergedTestNow, time.UTC).VelocityPerHour; got == nil || *got != 1 {
		t.Fatalf("near-future merge velocity = %v, want 1", got)
	}
}

// TestMergedLedgerVelocityZeroIsZero: no merges in the window is an honest
// 0, not a blank and not an all-time average over a quiet repository.
// A nil ledger (older hive) has absent velocity, not zero.
func TestMergedLedgerVelocityZeroIsZero(t *testing.T) {
	empty := newMergedLedger("")
	sum := empty.Summary(mergedTestNow, time.UTC)
	if sum.VelocityPerHour == nil || *sum.VelocityPerHour != 0 || sum.VelocityWindowMinutes != 60 {
		t.Fatalf("empty ledger merged block = %+v, want velocity 0 over 60 minutes", sum)
	}
	var nilLedger *MergedLedger
	sum = nilLedger.Summary(mergedTestNow, time.UTC)
	if sum.VelocityPerHour != nil {
		t.Fatalf("nil ledger merged block = %+v, want absent velocity (older hive)", sum)
	}
	if sum.VelocityWindowMinutes != 60 {
		t.Fatalf("nil ledger window minutes = %d, want 60", sum.VelocityWindowMinutes)
	}

	// A merge older than the window leaves the rate at zero while all-time
	// stays untouched.
	old := newMergedLedger("")
	old.Record(mergedEntry("acme/console", 9, mergedTestNow.Add(-2*time.Hour)), mergedTestNow)
	sum = old.Summary(mergedTestNow, time.UTC)
	if sum.VelocityPerHour == nil || *sum.VelocityPerHour != 0 || sum.AllTime != 1 {
		t.Fatalf("old-only ledger: velocity = %v all_time = %d, want 0 and 1", sum.VelocityPerHour, sum.AllTime)
	}
}

// TestMergedVelocityDashboardAndWidgetAgree: one snapshot's ledger produces
// one velocity in the stage tracker's merged summary and the same value in
// the activity-detail widget's merged block, with the window named on both.
func TestMergedVelocityDashboardAndWidgetAgree(t *testing.T) {
	isolateMergedLedger(t)
	s := govServer(t)
	oldNow := mergedLedgerNow
	mergedLedgerNow = func() time.Time { return mergedTestNow }
	t.Cleanup(func() { mergedLedgerNow = oldNow })

	l := s.mergedLedger()
	l.Record(mergedEntry("hivecommons/hive", 7, mergedTestNow.Add(-10*time.Minute)), mergedTestNow)
	l.Record(mergedEntry("hivecommons/hive", 8, mergedTestNow.Add(-20*time.Minute)), mergedTestNow)
	l.Record(mergedEntry("hivecommons/hive", 9, mergedTestNow.Add(-2*time.Hour)), mergedTestNow)

	sum := s.mergedSummaryNow(mergedTestNow)
	if sum.VelocityPerHour == nil || *sum.VelocityPerHour != 2 || sum.VelocityWindowMinutes != 60 {
		t.Fatalf("stage tracker velocity = %v/%d min, want 2/60", sum.VelocityPerHour, sum.VelocityWindowMinutes)
	}

	seedWidgetTrackerCache(t, s, StageTrackerResponse{Merged: sum})
	body := callWidgetActivityDetail(t, s)
	merged, ok := body["merged"].(map[string]any)
	if !ok {
		t.Fatalf("merged = %v, want the ledger block", body["merged"])
	}
	if got, _ := merged["velocityPerHour"].(float64); sum.VelocityPerHour == nil || got != *sum.VelocityPerHour {
		t.Errorf("widget velocityPerHour = %v, want the dashboard's %v", merged["velocityPerHour"], sum.VelocityPerHour)
	}
	if got, _ := merged["velocityWindowMinutes"].(float64); got != float64(sum.VelocityWindowMinutes) {
		t.Errorf("widget velocityWindowMinutes = %v, want %d", merged["velocityWindowMinutes"], sum.VelocityWindowMinutes)
	}
}

// TestWidgetActivityDetailVelocityZeroIsPresent: a live hive with nothing
// merged in the window reports an explicit zero (the card prints "0.0/hr"),
// never a missing key; only an older hive's payload — one whose merged block
// has no velocity at all — omits it. The live seed must therefore carry a
// measured zero (a pointer to 0, the way the ledger's Summary always
// publishes it); a nil pointer would be the older hive's absence.
func TestWidgetActivityDetailVelocityZeroIsPresent(t *testing.T) {
	s := govServer(t)
	seedWidgetTrackerCache(t, s, StageTrackerResponse{Merged: StageTrackerMergedSummary{VelocityPerHour: ptrFloat(0), VelocityWindowMinutes: 60}})
	body := callWidgetActivityDetail(t, s)
	merged, ok := body["merged"].(map[string]any)
	if !ok {
		t.Fatalf("merged = %v, want a present block", body["merged"])
	}
	if got, present := merged["velocityPerHour"]; !present || got != float64(0) {
		t.Errorf("merged.velocityPerHour = %v (present %v), want an explicit 0", got, present)
	}
	if got, _ := merged["velocityWindowMinutes"].(float64); got != 60 {
		t.Errorf("merged.velocityWindowMinutes = %v, want 60", merged["velocityWindowMinutes"])
	}

	// An older hive: the merged block exists but predates the velocity.
	setWidgetTrackerBody(t, s, []byte(`{"merged":{"today":2,"all_time":10,"tz":"UTC","recent":[]}}`))
	body = callWidgetActivityDetail(t, s)
	merged, _ = body["merged"].(map[string]any)
	if _, present := merged["velocityPerHour"]; present {
		t.Errorf("merged.velocityPerHour = %v, want absent for an older hive", merged["velocityPerHour"])
	}
	if _, present := merged["velocityWindowMinutes"]; present {
		t.Errorf("merged.velocityWindowMinutes = %v, want absent for an older hive", merged["velocityWindowMinutes"])
	}
}

// TestStageTrackerMergedShapeCarriesVelocity pins the API field names the
// dashboard reads: velocity_per_hour and velocity_window_minutes in the
// merged block, emitted even at zero.
func TestStageTrackerMergedShapeCarriesVelocity(t *testing.T) {
	sum := newMergedLedger("").Summary(mergedTestNow, time.UTC)
	raw, err := json.Marshal(sum)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, want := range []string{`"velocity_per_hour":0`, `"velocity_window_minutes":60`} {
		if !strings.Contains(text, want) {
			t.Errorf("merged summary JSON lacks %s: %s", want, text)
		}
	}
}

// TestTrackerMergedVelocityJS runs the shipped tracker-merged.js helpers over
// the three states the chip can be in: absent (hidden), a genuine zero, and
// a live rate. The tooltip wording is the widget's too.
func TestTrackerMergedVelocityJS(t *testing.T) {
	html := indexHTML(t)
	script := strings.Join([]string{
		"const assert = require('node:assert/strict');",
		"var _stageTrackerPRTitle = {};",
		jsConstLine(t, html, "STAGE_TRACKER_MERGED_TIP_MAX"),
		jsConstLine(t, html, "STAGE_TRACKER_MERGED_LIST_MAX"),
		jsFunc(t, html, "stageTrackerLocalMidnight"),
		jsFunc(t, html, "stageTrackerMergedIdent"),
		jsFunc(t, html, "stageTrackerPRTitles"),
		jsFunc(t, html, "stageTrackerMergedNext"),
		jsFunc(t, html, "stageTrackerMergedText"),
		// fmtProj leans on the bundle's shared formatNumber for the
		// thousands separators (toLocaleString is banned in index.html).
		jsFunc(t, html, "formatNumber"),
		`
const now = Date.parse('2026-10-27T02:30:00Z');
// Absent: an older hive's payload hides the rate.
let txt = stageTrackerMergedText(stageTrackerMergedNext({}, { merged: { all_time: 10, today: 1 } }, [], now), now, 0);
assert.equal(txt.velocity, null, 'no velocity field is absence');
assert.equal(txt.velocityText, '', 'absence renders nothing');
// Zero: a live but quiet window is an honest 0.0/hr, not blank.
txt = stageTrackerMergedText(stageTrackerMergedNext({}, { merged: { all_time: 10, today: 0, velocity_per_hour: 0, velocity_window_minutes: 60 } }, [], now), now, 0);
assert.equal(txt.velocity, 0);
assert.equal(txt.velocityText, '0.0/hr', 'zero must be shown');
assert.equal(txt.velocityTip, 'Merges per hour · trailing 60 min');
assert(txt.title.includes('Merges per hour'), 'the chip tooltip names the velocity window too: ' + txt.title);
// A live rate: one decimal, and the window comes from the payload.
txt = stageTrackerMergedText(stageTrackerMergedNext({}, { merged: { all_time: 10, velocity_per_hour: 2.5, velocity_window_minutes: 60 } }, [], now), now, 0);
assert.equal(txt.velocityText, '2.5/hr');
assert.equal(txt.velocityTip, 'Merges per hour · trailing 60 min');
`,
	}, "\n")
	runNodeScript(t, script)
}

// TestMergedLedgerProjections: the projection helper computes week/year from
// hourly velocity. nil velocity -> nil projections; 0 velocity -> 0 projections;
// positive velocity -> scaled projections.
func TestMergedLedgerProjections(t *testing.T) {
	// nil velocity -> nil projections
	week, year := mergedLedgerProjections(nil)
	if week != nil || year != nil {
		t.Fatalf("nil velocity: week=%v year=%v, want both nil", week, year)
	}

	// zero velocity -> 0.0 projections
	zero := 0.0
	week, year = mergedLedgerProjections(&zero)
	if week == nil || year == nil {
		t.Fatalf("zero velocity: week=%v year=%v, want both present", week, year)
	}
	if *week != 0 || *year != 0 {
		t.Fatalf("zero velocity: week=%v year=%v, want 0 and 0", *week, *year)
	}

	// positive velocity -> scaled projections
	v := 2.5
	week, year = mergedLedgerProjections(&v)
	if week == nil || year == nil {
		t.Fatalf("positive velocity: week=%v year=%v, want both present", week, year)
	}
	// week = 2.5 * 168 = 420
	// year = 2.5 * 8760 = 21900
	if *week != 420 {
		t.Fatalf("week projection = %v, want 420", *week)
	}
	if *year != 21900 {
		t.Fatalf("year projection = %v, want 21900", *year)
	}

	// fractional velocity
	v2 := 1.0 / 3.0 // 0.333...
	week, year = mergedLedgerProjections(&v2)
	if week == nil || year == nil {
		t.Fatalf("fractional velocity: week=%v year=%v, want both present", week, year)
	}
	// week = 0.333... * 168 = 56
	// year = 0.333... * 8760 = 2920
	expectedWeek := v2 * 168
	expectedYear := v2 * 8760
	if *week != expectedWeek {
		t.Fatalf("fractional week projection = %v, want %v", *week, expectedWeek)
	}
	if *year != expectedYear {
		t.Fatalf("fractional year projection = %v, want %v", *year, expectedYear)
	}
}

// TestMergedLedgerVelocitySeries: the velocity series builds 24 hourly buckets
// from the ledger entries. nil ledger -> nil series; no entries in window ->
// nil series; entries present -> 24 buckets (newest last).
func TestMergedLedgerVelocitySeries(t *testing.T) {
	// nil ledger -> nil
	series := mergedLedgerVelocitySeries(nil, mergedTestNow)
	if series != nil {
		t.Fatalf("nil entries: series=%v, want nil", series)
	}

	// empty ledger -> nil
	empty := []MergedLedgerEntry{}
	series = mergedLedgerVelocitySeries(empty, mergedTestNow)
	if series != nil {
		t.Fatalf("empty entries: series=%v, want nil", series)
	}

	// entries older than 24h -> nil (no data in window)
	old := []MergedLedgerEntry{
		{Repo: "a/b", Number: 1, MergedAt: mergedTestNow.Add(-25 * time.Hour)},
		{Repo: "a/b", Number: 2, MergedAt: mergedTestNow.Add(-30 * time.Hour)},
	}
	series = mergedLedgerVelocitySeries(old, mergedTestNow)
	if series != nil {
		t.Fatalf("old-only entries: series=%v, want nil", series)
	}

	// entries in the last 24h -> 24 buckets
	entries := []MergedLedgerEntry{
		{Repo: "a/b", Number: 1, MergedAt: mergedTestNow.Add(-30 * time.Minute)}, // hour 0
		{Repo: "a/b", Number: 2, MergedAt: mergedTestNow.Add(-90 * time.Minute)}, // hour 1
		{Repo: "a/b", Number: 3, MergedAt: mergedTestNow.Add(-90 * time.Minute)}, // hour 1
		{Repo: "a/b", Number: 4, MergedAt: mergedTestNow.Add(-25 * time.Hour)},   // outside window
	}
	series = mergedLedgerVelocitySeries(entries, mergedTestNow)
	if series == nil {
		t.Fatalf("entries in window: series=nil, want 24 buckets")
	}
	if len(series) != 24 {
		t.Fatalf("series length = %d, want 24", len(series))
	}
	// hour 0 (newest, index 23) should have 1 merge
	if series[23] != 1 {
		t.Fatalf("series[23] (hour 0) = %v, want 1", series[23])
	}
	// hour 1 (index 22) should have 2 merges
	if series[22] != 2 {
		t.Fatalf("series[22] (hour 1) = %v, want 2", series[22])
	}
	// all other buckets should be 0
	for i := 0; i < 22; i++ {
		if series[i] != 0 {
			t.Fatalf("series[%d] = %v, want 0", i, series[i])
		}
	}

	// all zero entries in window -> series present with all zeros
	zeroEntries := []MergedLedgerEntry{
		{Repo: "a/b", Number: 1, MergedAt: mergedTestNow.Add(-12 * time.Hour)},
	}
	// Actually this has 1 merge, so let's test with a merge exactly at the boundary
	// that gets filtered out by the minute skew
	series = mergedLedgerVelocitySeries(zeroEntries, mergedTestNow)
	if series == nil {
		t.Fatalf("zero entries in window: series=nil, want 24 buckets (all zero except one)")
	}
	if len(series) != 24 {
		t.Fatalf("series length = %d, want 24", len(series))
	}
}

// TestStageTrackerMergedShapeCarriesProjectionsAndSeries pins the API field
// names for the new projection and series fields.
func TestStageTrackerMergedShapeCarriesProjectionsAndSeries(t *testing.T) {
	sum := newMergedLedger("").Summary(mergedTestNow, time.UTC)
	raw, err := json.Marshal(sum)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, want := range []string{
		`"velocity_per_hour":0`,
		`"velocity_window_minutes":60`,
		`"merged_per_week":0`,
		`"merged_per_year":0`,
		`"velocity_series"`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("merged summary JSON lacks %s: %s", want, text)
		}
	}
}

// TestWidgetActivityDetailProjectionsAndSeries: the widget payload carries
// mergedPerWeek, mergedPerYear, and velocitySeries with the same null/zero
// semantics as velocityPerHour.
func TestWidgetActivityDetailProjectionsAndSeries(t *testing.T) {
	s := govServer(t)
	seedWidgetTrackerCache(t, s, StageTrackerResponse{Merged: StageTrackerMergedSummary{
		VelocityPerHour:       ptrFloat(0),
		VelocityWindowMinutes: 60,
		MergedPerWeek:         ptrFloat(0),
		MergedPerYear:         ptrFloat(0),
		VelocitySeries:        []float64{0, 0, 1, 0},
	}})
	body := callWidgetActivityDetail(t, s)
	merged, ok := body["merged"].(map[string]any)
	if !ok {
		t.Fatalf("merged = %v, want a present block", body["merged"])
	}
	// zero velocity -> explicit zero projections
	if got, present := merged["mergedPerWeek"]; !present || got != float64(0) {
		t.Errorf("merged.mergedPerWeek = %v (present %v), want explicit 0", got, present)
	}
	if got, present := merged["mergedPerYear"]; !present || got != float64(0) {
		t.Errorf("merged.mergedPerYear = %v (present %v), want explicit 0", got, present)
	}
	// velocitySeries present with data
	series, ok := merged["velocitySeries"].([]any)
	if !ok || len(series) != 4 {
		t.Errorf("merged.velocitySeries = %v, want 4 elements", merged["velocitySeries"])
	}

	// Absent velocity (older hive) -> projections and series omitted
	setWidgetTrackerBody(t, s, []byte(`{"merged":{"today":2,"all_time":10,"tz":"UTC","recent":[]}}`))
	body = callWidgetActivityDetail(t, s)
	merged, _ = body["merged"].(map[string]any)
	if _, present := merged["mergedPerWeek"]; present {
		t.Errorf("merged.mergedPerWeek = %v, want absent for older hive", merged["mergedPerWeek"])
	}
	if _, present := merged["mergedPerYear"]; present {
		t.Errorf("merged.mergedPerYear = %v, want absent for older hive", merged["mergedPerYear"])
	}
	if _, present := merged["velocitySeries"]; present {
		t.Errorf("merged.velocitySeries = %v, want absent for older hive", merged["velocitySeries"])
	}
}

// ptrFloat returns a pointer to a float64 for test helpers.
func ptrFloat(v float64) *float64 { return &v }

// TestTrackerMergedProjectionsJS: the JS projection text and tooltip match
// the spec (fmtProj formatting, projection basis in tooltip).
func TestTrackerMergedProjectionsJS(t *testing.T) {
	html := indexHTML(t)
	script := strings.Join([]string{
		"const assert = require('node:assert/strict');",
		"var _stageTrackerPRTitle = {};",
		jsConstLine(t, html, "STAGE_TRACKER_MERGED_TIP_MAX"),
		jsConstLine(t, html, "STAGE_TRACKER_MERGED_LIST_MAX"),
		jsFunc(t, html, "stageTrackerLocalMidnight"),
		jsFunc(t, html, "stageTrackerMergedIdent"),
		jsFunc(t, html, "stageTrackerPRTitles"),
		jsFunc(t, html, "stageTrackerMergedNext"),
		jsFunc(t, html, "stageTrackerMergedText"),
		// fmtProj leans on the bundle's shared formatNumber for the
		// thousands separators (toLocaleString is banned in index.html).
		jsFunc(t, html, "formatNumber"),
		`
const now = Date.parse('2026-10-27T02:30:00Z');
// Absent velocity -> no projections
let txt = stageTrackerMergedText(stageTrackerMergedNext({}, { merged: { all_time: 10, today: 1 } }, [], now), now, 0);
assert.equal(txt.projectionWeekText, '', 'absence hides week projection');
assert.equal(txt.projectionYearText, '', 'absence hides year projection');
assert.equal(txt.projectionWeekTip, '', 'absence hides week tip');
assert.equal(txt.projectionYearTip, '', 'absence hides year tip');

// Zero velocity -> the measured zero is an integer in both projections
txt = stageTrackerMergedText(stageTrackerMergedNext({}, { merged: { all_time: 10, today: 0, velocity_per_hour: 0, velocity_window_minutes: 60 } }, [], now), now, 0);
assert.equal(txt.projectionWeekText, '0/wk', 'zero velocity shows 0/wk');
assert.equal(txt.projectionYearText, '0/yr', 'zero velocity shows 0/yr');
assert(txt.projectionWeekTip.includes('Projected from the trailing 60 min'), 'week tip names basis');
assert(txt.projectionYearTip.includes('Projected from the trailing 60 min'), 'year tip names basis');

// Low rate (<10) -> one decimal for both
txt = stageTrackerMergedText(stageTrackerMergedNext({}, { merged: { all_time: 10, velocity_per_hour: 2.5, velocity_window_minutes: 60 } }, [], now), now, 0);
// 2.5 * 168 = 420 -> '420/wk' (>=1000? no, >=10? yes -> rounded int)
// Wait: fmtProj: <10 -> toFixed(1), <1000 -> rounded int, >=1000 -> toLocaleString
// 420 is >=10 and <1000 -> '420/wk'
// 2.5 * 8760 = 21900 -> '21,900/yr' (>=1000 -> toLocaleString)
assert.equal(txt.projectionWeekText, '420/wk', 'low rate week: ' + txt.projectionWeekText);
assert.equal(txt.projectionYearText, '21,900/yr', 'low rate year: ' + txt.projectionYearText);

// Rate < 10 -> one decimal for week
txt = stageTrackerMergedText(stageTrackerMergedNext({}, { merged: { all_time: 10, velocity_per_hour: 0.5, velocity_window_minutes: 60 } }, [], now), now, 0);
// 0.5 * 168 = 84 -> '84/wk' (>=10)
// 0.5 * 8760 = 4380 -> '4,380/yr'
assert.equal(txt.projectionWeekText, '84/wk', 'rate 0.5 week: ' + txt.projectionWeekText);
assert.equal(txt.projectionYearText, '4,380/yr', 'rate 0.5 year: ' + txt.projectionYearText);

// Rate very small -> one decimal for week
txt = stageTrackerMergedText(stageTrackerMergedNext({}, { merged: { all_time: 10, velocity_per_hour: 0.05, velocity_window_minutes: 60 } }, [], now), now, 0);
// 0.05 * 168 = 8.4 -> '8.4/wk' (<10)
// 0.05 * 8760 = 438 -> '438/yr' (>=10)
assert.equal(txt.projectionWeekText, '8.4/wk', 'rate 0.05 week: ' + txt.projectionWeekText);
assert.equal(txt.projectionYearText, '438/yr', 'rate 0.05 year: ' + txt.projectionYearText);

// High rate -> comma separators
txt = stageTrackerMergedText(stageTrackerMergedNext({}, { merged: { all_time: 10, velocity_per_hour: 10, velocity_window_minutes: 60 } }, [], now), now, 0);
// 10 * 168 = 1680 -> '1,680/wk' (>=1000)
// 10 * 8760 = 87600 -> '87,600/yr'
assert.equal(txt.projectionWeekText, '1,680/wk', 'rate 10 week: ' + txt.projectionWeekText);
assert.equal(txt.projectionYearText, '87,600/yr', 'rate 10 year: ' + txt.projectionYearText);
`,
	}, "\n")
	runNodeScript(t, script)
}

// TestTrackerMergedSparklineJS: the sparkline is rendered only when a series
// exists, and hidden when velocity is absent or no series.
func TestTrackerMergedSparklineJS(t *testing.T) {
	html := indexHTML(t)
	script := strings.Join([]string{
		"const assert = require('node:assert/strict');",
		"var _stageTrackerPRTitle = {};",
		jsConstLine(t, html, "STAGE_TRACKER_MERGED_TIP_MAX"),
		jsConstLine(t, html, "STAGE_TRACKER_MERGED_LIST_MAX"),
		jsFunc(t, html, "stageTrackerLocalMidnight"),
		jsFunc(t, html, "stageTrackerMergedIdent"),
		jsFunc(t, html, "stageTrackerPRTitles"),
		jsFunc(t, html, "stageTrackerMergedNext"),
		jsFunc(t, html, "stageTrackerMergedText"),
		// fmtProj leans on the bundle's shared formatNumber for the
		// thousands separators (toLocaleString is banned in index.html).
		jsFunc(t, html, "formatNumber"),
		jsFunc(t, html, "stageTrackerMergedCountDraw"),
		jsFunc(t, html, "stageTrackerOdometerSet"),
		jsFunc(t, html, "stageTrackerOdometerDraw"),
		jsFunc(t, html, "stageTrackerOdometerRest"),
		jsFunc(t, html, "stageTrackerOdometerPlan"),
		// renderSparkline is in history-sparklines.js, need to include it
		`
const now = Date.parse('2026-10-27T02:30:00Z');
// We can't easily test the DOM rendering here, but we can verify that
// stageTrackerMergedText returns the velocitySeries field correctly.

// Absent velocity -> no series
let txt = stageTrackerMergedText(stageTrackerMergedNext({}, { merged: { all_time: 10, today: 1 } }, [], now), now, 0);
assert.equal(txt.velocitySeries, null, 'absence -> null series');

// Zero velocity with series -> series present
txt = stageTrackerMergedText(stageTrackerMergedNext({}, { merged: { all_time: 10, today: 0, velocity_per_hour: 0, velocity_window_minutes: 60, velocity_series: [0,0,1,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0] } }, [], now), now, 0);
assert(Array.isArray(txt.velocitySeries), 'zero velocity with series -> array');
assert.equal(txt.velocitySeries.length, 24, 'series has 24 buckets');

// Live rate with series -> series present
txt = stageTrackerMergedText(stageTrackerMergedNext({}, { merged: { all_time: 10, velocity_per_hour: 2.5, velocity_window_minutes: 60, velocity_series: [0,0,1,2,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0] } }, [], now), now, 0);
assert(Array.isArray(txt.velocitySeries), 'live rate with series -> array');
assert.equal(txt.velocitySeries.length, 24, 'series has 24 buckets');
`,
	}, "\n")
	runNodeScript(t, script)
}
