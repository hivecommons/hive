package contributorusage

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	ccleft "github.com/tuna-os/ccleft"

	"github.com/hivecommons/hive/pkg/issueclaim"
)

var t0 = time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

// testLedger pins the ledger clock far past every report time the tests use,
// so the future-report guard never fires by accident.
func testLedger(staleAfter time.Duration) *Ledger {
	l := NewLedger(staleAfter)
	l.now = func() time.Time { return t0.Add(365 * 24 * time.Hour) }
	return l
}

func liveClaim(now time.Time) issueclaim.Claim {
	return issueclaim.Claim{Identity: "octo/muse", StartedAt: now.Add(-time.Hour), ExpiresAt: now.Add(4 * time.Hour), Source: issueclaim.SourceMarker, Kind: "contributor"}
}

func TestFrozenReportMakesClaimTakeoverEligible(t *testing.T) {
	l := testLedger(0)
	resets := t0.Add(7 * 24 * time.Hour)
	if _, err := l.Record(Report{Identity: "octo/muse", State: StateFrozen, ResetsAt: resets, ReportedAt: t0}); err != nil {
		t.Fatal(err)
	}
	now := t0.Add(FrozenMultipleDays + time.Minute)
	st := l.Status("octo/muse", now)
	if st.State != StateFrozen || !st.FrozenSince.Equal(t0) {
		t.Fatalf("status = %+v, want frozen since %s", st, t0)
	}
	task := Task{HighPriority: true}
	if ok, why := TakeoverEligible(st, task, now); !ok || why == "" {
		t.Fatalf("high priority task held by an agent frozen for days must be takeover-eligible, got %v %q", ok, why)
	}
	claim, why := EffectiveClaim(liveClaim(now), st, task, now)
	if claim.Live(now) || why == "" {
		t.Fatalf("frozen holder's claim must expire early, got expiry %s", claim.ExpiresAt)
	}
}

func TestFrozenOneDayHighPriorityNotYetEligible(t *testing.T) {
	l := testLedger(0)
	_, _ = l.Record(Report{Identity: "a", State: StateFrozen, ResetsAt: t0.Add(5 * 24 * time.Hour), ReportedAt: t0})
	now := t0.Add(24 * time.Hour)
	if ok, _ := TakeoverEligible(l.Status("a", now), Task{HighPriority: true}, now); ok {
		t.Fatal("one day frozen is not multiple days")
	}
	if ok, _ := TakeoverEligible(l.Status("a", now.Add(25*time.Hour)), Task{}, now.Add(25*time.Hour)); ok {
		t.Fatal("a normal-priority task with no due date is never takeover-eligible")
	}
}

func TestDueBeforeResetIsTakeoverEligible(t *testing.T) {
	l := testLedger(0)
	st, err := l.Record(Report{Identity: "a", State: StateFrozen, ResetsAt: t0.Add(3 * 24 * time.Hour), ReportedAt: t0})
	if err != nil {
		t.Fatal(err)
	}
	if ok, _ := TakeoverEligible(st, Task{DueAt: t0.Add(24 * time.Hour)}, t0); !ok {
		t.Fatal("due before resets_at must be takeover-eligible")
	}
	if ok, _ := TakeoverEligible(st, Task{DueAt: t0.Add(4 * 24 * time.Hour)}, t0); ok {
		t.Fatal("due after resets_at must not be takeover-eligible")
	}
	noReset, _ := l.Record(Report{Identity: "b", State: StateFrozen, ReportedAt: t0})
	if ok, _ := TakeoverEligible(noReset, Task{DueAt: t0.Add(30 * 24 * time.Hour)}, t0); !ok {
		t.Fatal("a holder frozen with no reset (top-up only) cannot meet any due date")
	}
}

func TestOKReportRestoresClaim(t *testing.T) {
	l := testLedger(0)
	_, _ = l.Record(Report{Identity: "a", State: StateFrozen, ResetsAt: t0.Add(7 * 24 * time.Hour), ReportedAt: t0})
	now := t0.Add(FrozenMultipleDays + time.Hour)
	task := Task{HighPriority: true}
	if c, _ := EffectiveClaim(liveClaim(now), l.Status("a", now), task, now); c.Live(now) {
		t.Fatal("precondition: frozen claim must be reapable")
	}
	if _, err := l.Record(Report{Identity: "a", State: StateOK, ReportedAt: now}); err != nil {
		t.Fatal(err)
	}
	st := l.Status("a", now)
	if st.State != StateOK || !st.FrozenSince.IsZero() || !st.ResetsAt.IsZero() {
		t.Fatalf("ok report must clear frozen state, got %+v", st)
	}
	if c, _ := EffectiveClaim(liveClaim(now), st, task, now); !c.Live(now) {
		t.Fatal("ok report must restore the claim")
	}
	// A later freeze starts a new run instead of inheriting the old one.
	st, _ = l.Record(Report{Identity: "a", State: StateFrozen, ResetsAt: now.Add(7 * 24 * time.Hour), ReportedAt: now.Add(time.Minute)})
	if !st.FrozenSince.Equal(now.Add(time.Minute)) {
		t.Fatalf("new freeze must restart FrozenSince, got %s", st.FrozenSince)
	}
}

func TestUnknownDoesNotReapEarly(t *testing.T) {
	l := testLedger(time.Hour)
	now := t0.Add(10 * 24 * time.Hour)
	task := Task{HighPriority: true, DueAt: t0}
	cases := map[string]Status{
		"never reported": l.Status("nobody", now),
	}
	_, _ = l.Record(Report{Identity: "u", State: StateUnknown, ReportedAt: now})
	cases["reported unknown"] = l.Status("u", now)
	_, _ = l.Record(Report{Identity: "s", State: StateOK, ReportedAt: t0})
	cases["stale ok"] = l.Status("s", now)
	_, _ = l.Record(Report{Identity: "r", State: StateFrozen, ResetsAt: t0.Add(time.Hour), ReportedAt: t0})
	cases["frozen past its reset"] = l.Status("r", now)
	for name, st := range cases {
		if st.State != StateUnknown {
			t.Errorf("%s: state = %s, want unknown", name, st.State)
		}
		c := liveClaim(now)
		if got, _ := EffectiveClaim(c, st, task, now); !got.ExpiresAt.Equal(c.ExpiresAt) {
			t.Errorf("%s: unknown usage must not move the claim expiry", name)
		}
	}
}

func TestCCLeftOutranksSelfReport(t *testing.T) {
	l := testLedger(0)
	_, _ = l.Record(Report{Identity: "a", State: StateOK, Source: SourceSelf, ReportedAt: t0})
	resets := t0.Add(48 * time.Hour)
	zero := 0.0
	reading := ccleft.Reading{State: ccleft.StateLimited, FetchedAt: t0, Windows: []ccleft.Window{{Binding: true, RemainingPct: &zero, ResetsAt: &resets}}}
	st, err := l.Record(FromCCLeft("a", reading, t0))
	if err != nil {
		t.Fatal(err)
	}
	if st.State != StateFrozen || st.Source != SourceCCLeft || !st.ResetsAt.Equal(resets) {
		t.Fatalf("ccleft reading must win, got %+v", st)
	}
	// A stale ccleft reading falls back to the self-report.
	_, _ = l.Record(FromCCLeft("a", ccleft.Reading{State: ccleft.StateOK, Stale: true, FetchedAt: t0.Add(time.Minute)}, t0))
	_, _ = l.Record(Report{Identity: "a", State: StateLimited, ResetsAt: t0.Add(time.Hour), ReportedAt: t0.Add(2 * time.Minute)})
	if st := l.Status("a", t0.Add(3*time.Minute)); st.Source != SourceSelf || st.State != StateLimited {
		t.Fatalf("without a current ccleft reading the self-report stands, got %+v", st)
	}
}

func TestFromCCLeftMapping(t *testing.T) {
	low, plenty := 10.0, 80.0
	resets := t0.Add(5 * time.Hour)
	cases := []struct {
		name string
		r    ccleft.Reading
		want State
	}{
		{"ok", ccleft.Reading{State: ccleft.StateOK, Windows: []ccleft.Window{{Binding: true, RemainingPct: &plenty}}}, StateOK},
		{"ok but low", ccleft.Reading{State: ccleft.StateOK, Windows: []ccleft.Window{{Binding: true, RemainingPct: &low, ResetsAt: &resets}}}, StateLimited},
		{"limited window", ccleft.Reading{State: ccleft.StateLimited, Windows: []ccleft.Window{{Binding: true, RemainingPct: new(float64), ResetsAt: &resets}}}, StateFrozen},
		{"limited with no reset", ccleft.Reading{State: ccleft.StateLimited}, StateUnknown},
		{"exhausted pool", ccleft.Reading{State: ccleft.StateExhausted}, StateFrozen},
		{"endpoint 429", ccleft.Reading{State: ccleft.StateRateLimited}, StateUnknown},
		{"auth required", ccleft.Reading{State: ccleft.StateAuthRequired}, StateUnknown},
		{"error", ccleft.Reading{State: ccleft.StateError}, StateUnknown},
		{"stale", ccleft.Reading{State: ccleft.StateExhausted, Stale: true}, StateUnknown},
	}
	for _, tc := range cases {
		if got := FromCCLeft("a", tc.r, t0); got.State != tc.want || got.Source != SourceCCLeft {
			t.Errorf("%s: got %s/%s, want %s/ccleft", tc.name, got.State, got.Source, tc.want)
		}
	}
}

func TestSummaryShowsResetsAt(t *testing.T) {
	l := testLedger(0)
	resets := t0.Add(36 * time.Hour)
	st, _ := l.Record(Report{Identity: "a", State: StateFrozen, ResetsAt: resets, ReportedAt: t0})
	raw, err := json.Marshal(st.Summary())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"state":"frozen"`) || !strings.Contains(string(raw), `"resets_at":"2026-12-20T00:00:00Z"`) {
		t.Fatalf("summary must carry state and resets_at, got %s", raw)
	}
	raw, _ = json.Marshal(l.Status("nobody", t0).Summary())
	if string(raw) != `{"state":"unknown"}` {
		t.Fatalf("unknown summary = %s", raw)
	}
}

func TestRecordRejectsBadReports(t *testing.T) {
	l := testLedger(0)
	if _, err := l.Record(Report{State: StateOK, ReportedAt: t0}); err == nil {
		t.Error("report without identity must be refused")
	}
	if _, err := l.Record(Report{Identity: "a", State: "melting", ReportedAt: t0}); err == nil {
		t.Error("unknown state must be refused")
	}
	if _, err := ParseState(" Frozen "); err != nil {
		t.Errorf("ParseState must ignore case and space: %v", err)
	}
	// An older reading never overwrites a newer one.
	_, _ = l.Record(Report{Identity: "a", State: StateOK, ReportedAt: t0.Add(time.Hour)})
	_, _ = l.Record(Report{Identity: "a", State: StateFrozen, ReportedAt: t0})
	if st := l.Status("a", t0.Add(time.Hour)); st.State != StateOK {
		t.Fatalf("out-of-order report overwrote a newer one: %+v", st)
	}
}

func TestRecordStoresNormalisedState(t *testing.T) {
	l := testLedger(0)
	st, err := l.Record(Report{Identity: "a", State: " Frozen ", ResetsAt: t0.Add(time.Hour), ReportedAt: t0})
	if err != nil {
		t.Fatal(err)
	}
	if st.State != StateFrozen || !st.FrozenSince.Equal(t0) || !st.ResetsAt.Equal(t0.Add(time.Hour)) {
		t.Fatalf("a non-canonical state must be stored parsed, got %+v", st)
	}
}

func TestFrozenRunRestartsAfterItsReset(t *testing.T) {
	l := testLedger(0)
	_, _ = l.Record(Report{Identity: "a", State: StateFrozen, ResetsAt: t0.Add(time.Hour), ReportedAt: t0})
	// The first freeze ended at its reset; a later freeze starts its own run.
	later := t0.Add(3 * 24 * time.Hour)
	st, _ := l.Record(Report{Identity: "a", State: StateFrozen, ResetsAt: later.Add(7 * 24 * time.Hour), ReportedAt: later})
	if !st.FrozenSince.Equal(later) {
		t.Fatalf("a freeze re-entered after its reset must restart FrozenSince, got %s", st.FrozenSince)
	}
	if ok, _ := TakeoverEligible(st, Task{HighPriority: true}, later.Add(time.Hour)); ok {
		t.Fatal("the 48h rule must count from the current freeze, not the first")
	}
}

func TestFrozenRunSurvivesUnknownBlip(t *testing.T) {
	l := testLedger(0)
	resets := t0.Add(7 * 24 * time.Hour)
	zero := 0.0
	frozen := func(at time.Time) ccleft.Reading {
		return ccleft.Reading{State: ccleft.StateLimited, FetchedAt: at, Windows: []ccleft.Window{{Binding: true, RemainingPct: &zero, ResetsAt: &resets}}}
	}
	_, _ = l.Record(FromCCLeft("a", frozen(t0), t0))
	// A failed probe is stamped now and reads unknown: it must not reap ...
	blip := t0.Add(24 * time.Hour)
	if st, _ := l.Record(FromCCLeft("a", ccleft.Reading{State: ccleft.StateError}, blip)); st.State != StateUnknown {
		t.Fatalf("a failed probe must read unknown, got %+v", st)
	}
	// ... nor restart the freeze clock once a good reading comes back.
	back := t0.Add(FrozenMultipleDays + time.Hour)
	st, _ := l.Record(FromCCLeft("a", frozen(back), back))
	if !st.FrozenSince.Equal(t0) {
		t.Fatalf("an unknown gap must not break the freeze run, FrozenSince = %s", st.FrozenSince)
	}
	// An ok reading in between does end the run.
	_, _ = l.Record(Report{Identity: "a", State: StateOK, Source: SourceCCLeft, ReportedAt: back.Add(time.Minute)})
	again := back.Add(time.Hour)
	if st, _ := l.Record(FromCCLeft("a", frozen(again), again)); !st.FrozenSince.Equal(again) {
		t.Fatalf("an ok reading must end the run, FrozenSince = %s", st.FrozenSince)
	}
}

func TestCCLeftLimitedWithoutDepletedWindowUsesEarliestReset(t *testing.T) {
	plenty := 60.0
	soon, later := t0.Add(2*time.Hour), t0.Add(5*24*time.Hour)
	r := ccleft.Reading{State: ccleft.StateLimited, Windows: []ccleft.Window{
		{Binding: true, RemainingPct: &plenty, ResetsAt: &later},
		{Binding: true, RemainingPct: &plenty, ResetsAt: &soon},
		{Binding: false, RemainingPct: &plenty, ResetsAt: &t0},
	}}
	rep := FromCCLeft("a", r, t0)
	if rep.State != StateFrozen || !rep.ResetsAt.Equal(soon) {
		t.Fatalf("limited with headroom must freeze until the earliest binding reset, got %+v", rep)
	}
	if ok, _ := TakeoverEligible(Status{State: rep.State, ResetsAt: rep.ResetsAt, FrozenSince: t0}, Task{DueAt: t0.Add(24 * time.Hour)}, t0); ok {
		t.Fatal("a due date after the reset must not be takeover-eligible")
	}
}

func TestRecordRefusesFutureAndMalformedReports(t *testing.T) {
	l := testLedger(0)
	now := t0
	l.now = func() time.Time { return now }
	if _, err := l.Record(Report{Identity: "a", State: StateOK, ReportedAt: now.Add(MaxClockSkew + time.Second)}); err == nil {
		t.Error("a report from the future must be refused")
	}
	if _, err := l.Record(Report{Identity: "a", State: StateOK, ReportedAt: now.Add(MaxClockSkew)}); err != nil {
		t.Errorf("a report within the clock skew must be accepted: %v", err)
	}
	for _, id := range []string{strings.Repeat("x", MaxIdentityLen+1), "octo muse", "octo\x00muse"} {
		if _, err := l.Record(Report{Identity: id, State: StateOK, ReportedAt: now}); err == nil {
			t.Errorf("identity %q must be refused", id)
		}
	}
}

func TestLedgerEvictsIdentitiesWithNothingCurrent(t *testing.T) {
	l := testLedger(time.Hour)
	now := t0
	l.now = func() time.Time { return now }
	for i := 0; i < MaxIdentities; i++ {
		if _, err := l.Record(Report{Identity: fmt.Sprintf("id%d", i), State: StateOK, ReportedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := l.Record(Report{Identity: "new", State: StateOK, ReportedAt: now}); err == nil {
		t.Fatal("a full ledger of current readings must refuse a new identity")
	}
	now = now.Add(2 * time.Hour)
	if _, err := l.Record(Report{Identity: "new", State: StateOK, ReportedAt: now}); err != nil {
		t.Fatalf("stale identities must be evicted to make room: %v", err)
	}
	if got := len(l.entries); got != 1 {
		t.Fatalf("after eviction the ledger holds %d identities, want 1", got)
	}
}

func TestBoundaries(t *testing.T) {
	at, above := float64(LimitedRemainingPct), float64(LimitedRemainingPct)+0.5
	if got := FromCCLeft("a", ccleft.Reading{State: ccleft.StateOK, Windows: []ccleft.Window{{Binding: true, RemainingPct: &at}}}, t0); got.State != StateLimited {
		t.Errorf("remaining exactly at the limited threshold must read limited, got %s", got.State)
	}
	if got := FromCCLeft("a", ccleft.Reading{State: ccleft.StateOK, Windows: []ccleft.Window{{Binding: true, RemainingPct: &above}}}, t0); got.State != StateOK {
		t.Errorf("remaining above the threshold must read ok, got %s", got.State)
	}
	l := testLedger(time.Hour)
	_, _ = l.Record(Report{Identity: "a", State: StateOK, ReportedAt: t0})
	if st := l.Status("a", t0.Add(time.Hour)); st.State != StateOK {
		t.Errorf("a reading exactly staleAfter old still stands, got %s", st.State)
	}
	if st := l.Status("a", t0.Add(time.Hour+time.Nanosecond)); st.State != StateUnknown {
		t.Errorf("a reading past staleAfter reads unknown, got %s", st.State)
	}
	st := Status{State: StateFrozen, FrozenSince: t0, ResetsAt: t0.Add(30 * 24 * time.Hour)}
	if ok, _ := TakeoverEligible(st, Task{HighPriority: true}, t0.Add(FrozenMultipleDays)); !ok {
		t.Error("frozen for exactly FrozenMultipleDays is eligible")
	}
	if ok, _ := TakeoverEligible(st, Task{DueAt: st.ResetsAt}, t0); ok {
		t.Error("due exactly at the reset is not before it")
	}
}
