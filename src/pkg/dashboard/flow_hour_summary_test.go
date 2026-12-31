package dashboard

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/autobalance"
	"github.com/hivecommons/hive/pkg/config"
)

// The Flow panel's hourly summary, and sending it (hivecommons/hive#28750).

// flowHourFixture is a hive at a quarter past 16:00 UTC, past the hour whose
// entry is written next, with what it sent.
type flowHourFixture struct {
	h    *flowHistory
	deps *Dependencies
	sent []string
	r    autobalance.FlowReadings
	want autobalance.FlowTargets
	// merges are the merge times the ledger holds.
	merges []time.Time
}

var flowHourNow = time.Date(2026, 12, 30, 16, 5, 0, 0, time.UTC)

func newFlowHourFixture(t *testing.T, path, mode string) *flowHourFixture {
	t.Helper()
	f := &flowHourFixture{h: newFlowHistory(path)}
	cfg := &config.Config{}
	cfg.Notifications.FlowSummary = mode
	f.deps = &Dependencies{Config: cfg, FlowSummaryNotify: func(title, message string) {
		if title != flowHourTitle {
			t.Errorf("title = %q, want %q", title, flowHourTitle)
		}
		f.sent = append(f.sent, message)
	}}
	ninety := 90
	f.r = autobalance.FlowReadings{Now: flowHourNow, StartedAt: flowHourNow.Add(-48 * time.Hour), Open: 84, OpenHourAgo: &ninety,
		Stages: autobalance.FlowStages{Review: 21, CI: 3}}
	f.want = autobalance.FlowTargets{MergesMin: 20, MergesMax: 30}
	for i := range 14 {
		f.merges = append(f.merges, time.Date(2026, 12, 30, 15, i*4, 0, 0, time.UTC))
	}
	// One merge on each edge: 15:00 is in the hour, 16:00 in the next.
	f.merges = append(f.merges, time.Date(2026, 12, 30, 16, 0, 0, 0, time.UTC), time.Date(2026, 12, 30, 14, 59, 59, 0, time.UTC))
	return f
}

func (f *flowHourFixture) build(budgetOut bool) []autobalance.FlowHour {
	c := &StageTrackerFlowControl{MergedAverage: 18.2}
	return flowRecordHour(f.h, f.deps, f.r, f.want, c, budgetOut, func(from, to time.Time) int {
		n := 0
		for _, at := range f.merges {
			if !at.Before(from) && at.Before(to) {
				n++
			}
		}
		return n
	})
}

func TestFlowHourEntryUnderTarget(t *testing.T) {
	f := newFlowHourFixture(t, "", config.FlowSummaryEveryHour)
	hours := f.build(false)
	if len(hours) != 1 {
		t.Fatalf("hours = %+v, want one entry", hours)
	}
	want := "15:00 to 16:00 UTC: 14 merged, under the target of 20. Average 18.2 per hour. 84 open, 6 fewer than an hour ago. Limiting stage: review, 21 waiting. Nothing changed."
	if got := hours[0]; got.Line != want || !got.Start.Equal(time.Date(2026, 12, 30, 15, 0, 0, 0, time.UTC)) || got.Restarted {
		t.Fatalf("entry = %+v,\nwant line %q for 15:00 and no restart", got, want)
	}
	if len(f.sent) != 1 || f.sent[0] != want {
		t.Fatalf("sent = %q, want the entry once", f.sent)
	}
}

func TestFlowHourEntryOnTargetAndNoTarget(t *testing.T) {
	f := newFlowHourFixture(t, "", config.FlowSummaryUnderTarget)
	for range 6 {
		f.merges = append(f.merges, time.Date(2026, 12, 30, 15, 59, 0, 0, time.UTC))
	}
	if line := f.build(false)[0].Line; !strings.HasPrefix(line, "15:00 to 16:00 UTC: 20 merged, on target.") {
		t.Fatalf("line = %q, want on target", line)
	}
	if len(f.sent) != 0 {
		t.Fatalf("under_target sent an hour on target: %q", f.sent)
	}

	f = newFlowHourFixture(t, "", config.FlowSummaryUnderTarget)
	f.want = autobalance.FlowTargets{}
	if line := f.build(false)[0].Line; !strings.HasPrefix(line, "15:00 to 16:00 UTC: 14 merged. Average") {
		t.Fatalf("line = %q, want no word about a target", line)
	}
	if len(f.sent) != 0 {
		t.Fatalf("an hour with no target set is never under it: %q", f.sent)
	}
}

func TestFlowHourUnderTargetSendsOnlyUnder(t *testing.T) {
	f := newFlowHourFixture(t, "", config.FlowSummaryUnderTarget)
	f.build(false)
	if len(f.sent) != 1 || !strings.Contains(f.sent[0], "under the target of 20") {
		t.Fatalf("sent = %q, want the hour under the target", f.sent)
	}
}

func TestFlowHourNothingSentByDefault(t *testing.T) {
	for _, mode := range []string{"", config.FlowSummaryOff, "sometimes"} {
		f := newFlowHourFixture(t, "", mode)
		if hours := f.build(false); len(hours) != 1 {
			t.Fatalf("mode %q: the entry is kept either way, got %+v", mode, hours)
		}
		if len(f.sent) != 0 {
			t.Fatalf("mode %q sent %q", mode, f.sent)
		}
	}
	f := newFlowHourFixture(t, "", config.FlowSummaryEveryHour)
	f.deps.FlowSummaryNotify = nil
	f.build(false) // no channel wired: nothing to call, and no panic
}

func TestFlowHourRestartInsideTheHour(t *testing.T) {
	f := newFlowHourFixture(t, "", config.FlowSummaryOff)
	f.r.StartedAt = time.Date(2026, 12, 30, 15, 40, 0, 0, time.UTC)
	entry := f.build(false)[0]
	if !entry.Restarted || !strings.HasSuffix(entry.Line, " The hive restarted. Nothing changed.") {
		t.Fatalf("entry = %+v, want the restart named", entry)
	}
}

// A red base branch or a used-up budget seen during the hour is named even
// when it cleared before the hour ended.
func TestFlowHourNamesWhatTheHourSaw(t *testing.T) {
	f := newFlowHourFixture(t, "", config.FlowSummaryOff)
	f.h.SeeHour(time.Date(2026, 12, 30, 15, 20, 0, 0, time.UTC), true, false)
	f.h.SeeHour(time.Date(2026, 12, 30, 15, 30, 0, 0, time.UTC), false, true)
	entry := f.build(false)[0]
	if !entry.BaseRed || !entry.BudgetOut ||
		!strings.HasSuffix(entry.Line, " The base branch was failing its checks. The forge request budget was used up. Nothing changed.") {
		t.Fatalf("entry = %+v, want the red base and the budget named", entry)
	}
	// What the hour before saw does not carry into the next one.
	f.r.Now = flowHourNow.Add(time.Hour)
	next := f.build(false)[0]
	if next.BaseRed || next.BudgetOut {
		t.Fatalf("next entry = %+v, carried the hour before's events", next)
	}
}

// One message per hour, however often the board is built, and none again
// for the same hour after a restart.
func TestFlowHourOneMessagePerHourAcrossARestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "flow-history.json")
	f := newFlowHourFixture(t, path, config.FlowSummaryEveryHour)
	f.build(false)
	f.r.Now = flowHourNow.Add(20 * time.Minute)
	f.build(false)
	if len(f.sent) != 1 {
		t.Fatalf("sent %d messages within one hour, want 1: %q", len(f.sent), f.sent)
	}

	restarted := newFlowHourFixture(t, path, config.FlowSummaryEveryHour)
	restarted.r.StartedAt = flowHourNow.Add(30 * time.Minute)
	restarted.r.Now = flowHourNow.Add(31 * time.Minute)
	if hours := restarted.build(false); len(hours) != 1 || hours[0].Line != f.h.Hours(f.r.Now)[0].Line {
		t.Fatalf("after a restart hours = %+v, want the entry from before it", hours)
	}
	if len(restarted.sent) != 0 {
		t.Fatalf("a restart sent the same hour again: %q", restarted.sent)
	}

	restarted.r.Now = flowHourNow.Add(time.Hour)
	hours := restarted.build(false)
	if len(restarted.sent) != 1 || len(hours) != 2 || !hours[0].Start.Equal(time.Date(2026, 12, 30, 16, 0, 0, 0, time.UTC)) {
		t.Fatalf("the next hour: sent %q, hours %+v; want it sent once and listed first", restarted.sent, hours)
	}
	if !hours[0].Restarted {
		t.Fatalf("the hour the restart fell in = %+v, want it named", hours[0])
	}
}

// An hour whose only build read a stale or restoring board holds the open
// count instead of writing a permanent 0 into the once-only entry: the rest
// of the flow holds its readings for the same states.
func TestFlowHourStaleBoardHoldsTheOpenCount(t *testing.T) {
	f := newFlowHourFixture(t, "", config.FlowSummaryOff)
	f.r.Stale = true
	entry := f.build(false)[0]
	if entry.Open != nil {
		t.Fatalf("entry = %+v, want no open count recorded", entry)
	}
	if want := "15:00 to 16:00 UTC: 14 merged, under the target of 20. Average 18.2 per hour. Nothing changed."; entry.Line != want {
		t.Fatalf("line = %q, want %q", entry.Line, want)
	}

	// A board still restoring what it had before a restart reads the same:
	// held, not zero.
	f.r.Stale, f.r.Restoring = false, true
	f.r.Now = flowHourNow.Add(time.Hour)
	next := f.build(false)[0]
	if next.Open != nil || strings.Contains(next.Line, " open") {
		t.Fatalf("next entry = %+v, want the open count held too", next)
	}
}

// The entries are kept for as long as the flow history.
func TestFlowHourKeptForTheRetention(t *testing.T) {
	f := newFlowHourFixture(t, "", config.FlowSummaryOff)
	f.build(false)
	f.r.Now = flowHourNow.Add(flowHistoryRetention + 2*time.Hour)
	f.build(false)
	f.h.mu.Lock()
	defer f.h.mu.Unlock()
	if len(f.h.hours) != 1 || !f.h.hours[0].Start.After(flowHourNow) {
		t.Fatalf("hours = %+v, want only the newest past the retention", f.h.hours)
	}
}

func TestFlowSummarySetting(t *testing.T) {
	cfg := &config.Config{}
	bad := "hourly"
	if err := applyNotificationsExtra(cfg, notificationsExtraBody{FlowSummary: &bad}); err == nil {
		t.Fatal("an unknown flowSummary was accepted")
	}
	for _, c := range []struct{ in, stored, mode string }{
		{config.FlowSummaryUnderTarget, config.FlowSummaryUnderTarget, config.FlowSummaryUnderTarget},
		{config.FlowSummaryEveryHour, config.FlowSummaryEveryHour, config.FlowSummaryEveryHour},
		{config.FlowSummaryOff, "", config.FlowSummaryOff},
	} {
		in := c.in
		if err := applyNotificationsExtra(cfg, notificationsExtraBody{FlowSummary: &in}); err != nil {
			t.Fatalf("flowSummary %q: %v", in, err)
		}
		out := map[string]any{}
		notificationsExtraPayload(cfg, out)
		if cfg.Notifications.FlowSummary != c.stored || out["flowSummary"] != c.mode {
			t.Fatalf("flowSummary %q stored %q, shown %v; want %q and %q", in, cfg.Notifications.FlowSummary, out["flowSummary"], c.stored, c.mode)
		}
	}
	// A save of another notification setting leaves it alone.
	cfg.Notifications.FlowSummary = config.FlowSummaryEveryHour
	channel := "123"
	if err := applyNotificationsExtra(cfg, notificationsExtraBody{DiscordChannelID: &channel}); err != nil || cfg.Notifications.FlowSummary != config.FlowSummaryEveryHour {
		t.Fatalf("an unrelated save changed flow_summary to %q (err %v)", cfg.Notifications.FlowSummary, err)
	}
}

// The hourly record (hivecommons/hive#28750): a change to a producer's cadence
// or to a flow target is kept with the flow history, in the same file, and
// kept only as long as the rest of it.
func TestFlowChangeLogKeptWithTheHistory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "flow-history.json")
	h := newFlowHistory(path)
	h.NoteChange(autobalance.FlowChange{What: "quality", From: "3h", To: "4h", By: autobalance.FlowChangeByOwner}, flowHourNow.Add(-90*time.Minute))
	h.NoteChange(autobalance.FlowChange{What: "scanner", From: "15m", To: "1h", By: autobalance.FlowChangeByHive}, flowHourNow.Add(-30*time.Minute))
	got := h.ChangesBetween(time.Time{}, flowHourNow)
	if len(got) != 2 || got[0].What != "quality" || got[1].What != "scanner" {
		t.Fatalf("changes = %+v, want oldest first", got)
	}
	if got[1].Line != "scanner from 15m to 1h, by the hive" || !got[1].At.Equal(flowHourNow.Add(-30*time.Minute).UTC()) {
		t.Fatalf("change = %+v, want the line written and the time kept", got[1])
	}
	// A restart reads them back.
	if got = newFlowHistory(path).ChangesBetween(time.Time{}, flowHourNow); len(got) != 2 || got[1].What != "scanner" {
		t.Fatalf("after a restart changes = %+v, want the same two", got)
	}
	// Kept for as long as the flow history. The window is [from, to), so the
	// query ends after the change, not on it.
	future := flowHourNow.Add(flowHistoryRetention + time.Hour)
	h.NoteChange(autobalance.FlowChange{What: "reviewer", From: "2h", To: "1h", By: autobalance.FlowChangeByDrain}, future)
	if got = h.ChangesBetween(time.Time{}, future.Add(time.Minute)); len(got) != 1 || got[0].What != "reviewer" {
		t.Fatalf("past the retention changes = %+v, want only the newest", got)
	}
}

// The hour's entry says the changes saved inside it, and only those; an hour
// without one says so.
func TestFlowHourEntrySaysTheChanges(t *testing.T) {
	f := newFlowHourFixture(t, "", config.FlowSummaryOff)
	f.h.NoteChange(autobalance.FlowChange{What: "quality", From: "3h", To: "4h", By: autobalance.FlowChangeByOwner}, time.Date(2026, 12, 30, 15, 20, 0, 0, time.UTC))
	// 16:01 falls in the hour after the one whose entry is written next.
	f.h.NoteChange(autobalance.FlowChange{What: "scanner", From: "15m", To: "1h", By: autobalance.FlowChangeByHive}, time.Date(2026, 12, 30, 16, 1, 0, 0, time.UTC))
	entry := f.build(false)[0]
	if len(entry.Changes) != 1 || entry.Changes[0].What != "quality" {
		t.Fatalf("entry changes = %+v, want the one inside the hour", entry.Changes)
	}
	if want := " Changed: quality from 3h to 4h, by the owner."; !strings.HasSuffix(entry.Line, want) {
		t.Fatalf("line = %q, want it to end with %q", entry.Line, want)
	}
	// The next hour takes the other change, not this one.
	f.r.Now = flowHourNow.Add(time.Hour)
	next := f.build(false)[0]
	if len(next.Changes) != 1 || next.Changes[0].What != "scanner" || !strings.HasSuffix(next.Line, " Changed: scanner from 15m to 1h, by the hive.") {
		t.Fatalf("next entry = %+v, want the change that fell in it", next)
	}
}

// A cadence the owner saves is in the hourly record, with what it was before:
// one entry per save that moved it, oldest first. Both saves here move the
// value — the fixture starts idle at 15m, the first save takes it to 10m and
// the second to 30m — because a save that changes nothing records nothing.
func TestFlowChangeLogCadenceSave(t *testing.T) {
	flowTestPath(t)
	s, deps := apiServer(t)
	writableConfig(t, deps.Config)
	if rec := doPut(s, "/api/config/agent/scanner/cadences", map[string]int64{"idle": 600}); rec.Code != http.StatusOK {
		t.Fatalf("first save: status %d body %s", rec.Code, rec.Body.String())
	}
	if rec := doPut(s, "/api/config/agent/scanner/cadences", map[string]int64{"idle": 1800}); rec.Code != http.StatusOK {
		t.Fatalf("second save: status %d body %s", rec.Code, rec.Body.String())
	}
	changes := s.flowHistory().ChangesBetween(time.Time{}, time.Now())
	if len(changes) < 2 {
		t.Fatalf("changes = %+v, want one per save, oldest first", changes)
	}
	first := changes[0]
	if first.What != "scanner" || first.From != "15m" || first.To != "10m" || first.By != autobalance.FlowChangeByOwner {
		t.Fatalf("changes = %+v, want the first save scanner from 15m to 10m by the owner", changes)
	}
	last := changes[len(changes)-1]
	if last.What != "scanner" || last.From != "10m" || last.To != "30m" || last.By != autobalance.FlowChangeByOwner {
		t.Fatalf("changes = %+v, want the last save scanner from 10m to 30m by the owner", changes)
	}
	if last.Line != "scanner from 10m to 30m, by the owner" {
		t.Fatalf("line = %q", last.Line)
	}
	// A save that changes nothing records nothing.
	before := len(s.flowHistory().ChangesBetween(time.Time{}, time.Now()))
	if rec := doPut(s, "/api/config/agent/scanner/cadences", map[string]int64{"idle": 1800}); rec.Code != http.StatusOK {
		t.Fatalf("same save: status %d body %s", rec.Code, rec.Body.String())
	}
	if after := len(s.flowHistory().ChangesBetween(time.Time{}, time.Now())); after != before {
		t.Fatalf("an unchanged save recorded %d changes", after-before)
	}
}

// The flow targets the owner saves are in the hourly record, one per target
// moved, "none" for one not set.
func TestFlowChangeLogFlowTargetSave(t *testing.T) {
	flowTestPath(t)
	s, deps := apiServer(t)
	writableConfig(t, deps.Config)
	body := map[string]any{"targets": map[string]any{"merges_per_hour_min": 20, "merges_per_hour_max": 30}}
	if rec := doPut(s, "/api/config/governor/flow-balance", body); rec.Code != http.StatusOK {
		t.Fatalf("save: status %d body %s", rec.Code, rec.Body.String())
	}
	changes := s.flowHistory().ChangesBetween(time.Time{}, time.Now())
	if len(changes) != 2 {
		t.Fatalf("changes = %+v, want the two targets moved", changes)
	}
	want := map[string]string{"minimum merges per hour": "20", "maximum merges per hour": "30"}
	for _, c := range changes {
		if want[c.What] != c.To || c.By != autobalance.FlowChangeByOwner {
			t.Fatalf("change = %+v, want target %q moved to %q by the owner", c, c.What, want[c.What])
		}
	}
	// A save of another setting records nothing.
	before := len(s.flowHistory().ChangesBetween(time.Time{}, time.Now()))
	if rec := doPut(s, "/api/config/governor/flow-balance", map[string]any{"enabled": true}); rec.Code != http.StatusOK {
		t.Fatalf("enabled save: status %d body %s", rec.Code, rec.Body.String())
	}
	if after := len(s.flowHistory().ChangesBetween(time.Time{}, time.Now())); after != before {
		t.Fatalf("an unchanged targets save recorded %d changes", after-before)
	}
}

// A plan the owner applies is the hive's change in the hourly record, and
// undoing it is the owner's.
func TestFlowChangeLogFlowBalanceApply(t *testing.T) {
	flowTestPath(t)
	s, deps := apiServer(t)
	writableConfig(t, deps.Config)
	s.flowBalance.remember(&autobalance.Suggestion{ID: "s1", Fingerprint: "f1", At: time.Now().UTC(),
		Changes: []autobalance.Change{{Agent: "scanner", Mode: "idle", To: "2h"}}})
	rec := doPost(s, "/api/flow-balance/apply", map[string]string{"id": "s1"})
	if rec.Code != http.StatusOK {
		t.Fatalf("apply: status %d body %s", rec.Code, rec.Body.String())
	}
	changes := s.flowHistory().ChangesBetween(time.Time{}, time.Now())
	if len(changes) != 1 || changes[0].What != "scanner" || changes[0].To != "2h" || changes[0].By != autobalance.FlowChangeByHive {
		t.Fatalf("changes = %+v, want scanner to 2h by the hive", changes)
	}
	if line := changes[0].Line; !strings.HasPrefix(line, "scanner from ") || !strings.HasSuffix(line, " to 2h, by the hive") {
		t.Fatalf("line = %q", line)
	}
	// Undoing it puts the value back, and the undo is the owner's change.
	var answer struct {
		Change struct {
			ID string `json:"id"`
		} `json:"change"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil || answer.Change.ID == "" {
		t.Fatalf("apply answer = %s (err %v), want the change's id", rec.Body.String(), err)
	}
	if rec := doPost(s, "/api/flow-balance/undo", map[string]string{"id": answer.Change.ID}); rec.Code != http.StatusOK {
		t.Fatalf("undo: status %d body %s", rec.Code, rec.Body.String())
	}
	changes = s.flowHistory().ChangesBetween(time.Time{}, time.Now())
	if len(changes) != 2 || changes[1].What != "scanner" || changes[1].From != "2h" || changes[1].To != changes[0].From || changes[1].By != autobalance.FlowChangeByOwner {
		t.Fatalf("changes = %+v, want the undo to put back what the apply moved, by the owner", changes)
	}
}

// Drain mode's pauses and restores are in the hourly record as drain mode's.
func TestFlowChangeLogDrainMode(t *testing.T) {
	flowTestPath(t)
	s, _ := drainTestServer(t)
	engageDrain(t, s, map[string]any{"action": "hold", "for_s": 7200})
	changes := s.flowHistory().ChangesBetween(time.Time{}, time.Now())
	if len(changes) != 4 { // one per mode: strategist 8h, 4h, 1h and 15m to pause
		t.Fatalf("engage changes = %+v, want one per mode", changes)
	}
	for _, c := range changes {
		if c.What != "strategist" || c.To != "pause" || c.By != autobalance.FlowChangeByDrain || c.From == "" || c.From == "pause" {
			t.Fatalf("engage change = %+v, want strategist to pause by drain mode", c)
		}
	}
	// An engaged hold extended records nothing: no cadence moved.
	before := len(s.flowHistory().ChangesBetween(time.Time{}, time.Now()))
	engageDrain(t, s, map[string]any{"action": "hold", "for_s": 7200, "extend": true})
	if after := len(s.flowHistory().ChangesBetween(time.Time{}, time.Now())); after != before {
		t.Fatalf("an extend recorded %d changes", after-before)
	}
	if rec := doPost(s, "/api/producers/hold", map[string]any{"action": "release"}); rec.Code != http.StatusOK {
		t.Fatalf("release: status %d body %s", rec.Code, rec.Body.String())
	}
	changes = s.flowHistory().ChangesBetween(time.Time{}, time.Now())
	if len(changes) != 8 {
		t.Fatalf("after release changes = %+v, want the four restores too", changes)
	}
	for _, c := range changes[4:] {
		if c.What != "strategist" || c.From != "pause" || c.To == "pause" || c.By != autobalance.FlowChangeByDrain {
			t.Fatalf("release change = %+v, want strategist restored from pause by drain mode", c)
		}
	}
}
