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
	if sum.VelocityPerHour != 3 {
		t.Fatalf("velocity_per_hour = %v, want 3 (the 61-minute-old merge excluded, the 59-, 60- and 30-minute ones counted)", sum.VelocityPerHour)
	}
	if sum.VelocityWindowMinutes != 60 {
		t.Fatalf("velocity_window_minutes = %d, want 60", sum.VelocityWindowMinutes)
	}

	// A merge a minute in the future (clock skew) is tolerated the way
	// Summary's other windows tolerate it, and does not inflate the rate.
	future := newMergedLedger("")
	future.Record(mergedEntry("acme/console", 5, mergedTestNow.Add(30*time.Second)), mergedTestNow)
	if got := future.Summary(mergedTestNow, time.UTC).VelocityPerHour; got != 1 {
		t.Fatalf("near-future merge velocity = %v, want 1", got)
	}
}

// TestMergedLedgerVelocityZeroIsZero: no merges in the window is an honest
// 0, not a blank and not an all-time average over a quiet repository.
func TestMergedLedgerVelocityZeroIsZero(t *testing.T) {
	empty := newMergedLedger("")
	sum := empty.Summary(mergedTestNow, time.UTC)
	if sum.VelocityPerHour != 0 || sum.VelocityWindowMinutes != 60 {
		t.Fatalf("empty ledger merged block = %+v, want velocity 0 over 60 minutes", sum)
	}
	var nilLedger *MergedLedger
	sum = nilLedger.Summary(mergedTestNow, time.UTC)
	if sum.VelocityPerHour != 0 || sum.VelocityWindowMinutes != 60 {
		t.Fatalf("nil ledger merged block = %+v, want velocity 0 over 60 minutes", sum)
	}

	// A merge older than the window leaves the rate at zero while all-time
	// stays untouched.
	old := newMergedLedger("")
	old.Record(mergedEntry("acme/console", 9, mergedTestNow.Add(-2*time.Hour)), mergedTestNow)
	sum = old.Summary(mergedTestNow, time.UTC)
	if sum.VelocityPerHour != 0 || sum.AllTime != 1 {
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
	if sum.VelocityPerHour != 2 || sum.VelocityWindowMinutes != 60 {
		t.Fatalf("stage tracker velocity = %v/%d min, want 2/60", sum.VelocityPerHour, sum.VelocityWindowMinutes)
	}

	seedWidgetTrackerCache(t, s, StageTrackerResponse{Merged: sum})
	body := callWidgetActivityDetail(t, s)
	merged, ok := body["merged"].(map[string]any)
	if !ok {
		t.Fatalf("merged = %v, want the ledger block", body["merged"])
	}
	if got, _ := merged["velocityPerHour"].(float64); got != sum.VelocityPerHour {
		t.Errorf("widget velocityPerHour = %v, want the dashboard's %v", merged["velocityPerHour"], sum.VelocityPerHour)
	}
	if got, _ := merged["velocityWindowMinutes"].(float64); got != float64(sum.VelocityWindowMinutes) {
		t.Errorf("widget velocityWindowMinutes = %v, want %d", merged["velocityWindowMinutes"], sum.VelocityWindowMinutes)
	}
}

// TestWidgetActivityDetailVelocityZeroIsPresent: a live hive with nothing
// merged in the window reports an explicit zero (the card prints "0.0/hr"),
// never a missing key; only an older hive's payload — one whose merged block
// has no velocity at all — omits it.
func TestWidgetActivityDetailVelocityZeroIsPresent(t *testing.T) {
	s := govServer(t)
	seedWidgetTrackerCache(t, s, StageTrackerResponse{Merged: StageTrackerMergedSummary{VelocityWindowMinutes: 60}})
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
