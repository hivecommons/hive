package dashboard

import (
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
	want := "15:00 to 16:00 UTC: 14 merged, under the target of 20. Average 18.2 per hour. 84 open, 6 fewer than an hour ago. Limiting stage: review, 21 waiting."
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
	if !entry.Restarted || !strings.HasSuffix(entry.Line, " The hive restarted.") {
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
		!strings.HasSuffix(entry.Line, " The base branch was failing its checks. The forge request budget was used up.") {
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
	if want := "15:00 to 16:00 UTC: 14 merged, under the target of 20. Average 18.2 per hour."; entry.Line != want {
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
