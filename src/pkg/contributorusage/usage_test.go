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

func testLedger(staleAfter time.Duration) *Ledger {
	return NewLedger(staleAfter)
}

// rec records r as identity's self-report, as if the ledger received it at
// its own ReportedAt.
func rec(l *Ledger, identity string, r Report) (Status, error) {
	l.now = func() time.Time { return r.ReportedAt }
	return l.RecordSelf(identity, r)
}

// recCC records a ccleft reading for identity, as if the ledger received it
// at its FetchedAt, or at now when it has none.
func recCC(l *Ledger, identity string, r ccleft.Reading, now time.Time) (Status, error) {
	if !r.FetchedAt.IsZero() {
		now = r.FetchedAt
	}
	l.now = func() time.Time { return now }
	return l.RecordCCLeft(identity, r)
}

func liveClaim(identity string, now time.Time) issueclaim.Claim {
	return issueclaim.Claim{Identity: identity, StartedAt: now.Add(-time.Hour), ExpiresAt: now.Add(4 * time.Hour), Source: issueclaim.SourceMarker, Kind: "contributor"}
}

func TestFrozenReportMakesClaimTakeoverEligible(t *testing.T) {
	l := testLedger(0)
	resets := t0.Add(7 * 24 * time.Hour)
	if _, err := rec(l, "octo/muse", Report{State: StateFrozen, ResetsAt: resets, ReportedAt: t0}); err != nil {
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
	claim, why := EffectiveClaim(liveClaim("octo/muse", now), st, task, now)
	if claim.Live(now) || why == "" {
		t.Fatalf("frozen holder's claim must expire early, got expiry %s", claim.ExpiresAt)
	}
}

func TestFrozenOneDayHighPriorityNotYetEligible(t *testing.T) {
	l := testLedger(0)
	_, _ = rec(l, "a", Report{State: StateFrozen, ResetsAt: t0.Add(5 * 24 * time.Hour), ReportedAt: t0})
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
	st, err := rec(l, "a", Report{State: StateFrozen, ResetsAt: t0.Add(3 * 24 * time.Hour), ReportedAt: t0})
	if err != nil {
		t.Fatal(err)
	}
	if ok, _ := TakeoverEligible(st, Task{DueAt: t0.Add(24 * time.Hour)}, t0); !ok {
		t.Fatal("due before resets_at must be takeover-eligible")
	}
	if ok, _ := TakeoverEligible(st, Task{DueAt: t0.Add(4 * 24 * time.Hour)}, t0); ok {
		t.Fatal("due after resets_at must not be takeover-eligible")
	}
	noReset, _ := rec(l, "b", Report{State: StateFrozen, ReportedAt: t0})
	if ok, _ := TakeoverEligible(noReset, Task{DueAt: t0.Add(30 * 24 * time.Hour)}, t0); !ok {
		t.Fatal("a holder frozen with no reset (top-up only) must make any due-dated task takeover-eligible")
	}
}

func TestOKReportRestoresClaim(t *testing.T) {
	l := testLedger(0)
	_, _ = rec(l, "a", Report{State: StateFrozen, ResetsAt: t0.Add(7 * 24 * time.Hour), ReportedAt: t0})
	now := t0.Add(FrozenMultipleDays + time.Hour)
	task := Task{HighPriority: true}
	if c, _ := EffectiveClaim(liveClaim("a", now), l.Status("a", now), task, now); c.Live(now) {
		t.Fatal("precondition: frozen claim must be reapable")
	}
	if _, err := rec(l, "a", Report{State: StateOK, ReportedAt: now}); err != nil {
		t.Fatal(err)
	}
	st := l.Status("a", now)
	if st.State != StateOK || !st.FrozenSince.IsZero() || !st.ResetsAt.IsZero() {
		t.Fatalf("ok report must clear frozen state, got %+v", st)
	}
	if c, _ := EffectiveClaim(liveClaim("a", now), st, task, now); !c.Live(now) {
		t.Fatal("ok report must restore the claim")
	}
	// A later freeze starts a new run instead of inheriting the old one.
	st, _ = rec(l, "a", Report{State: StateFrozen, ResetsAt: now.Add(7 * 24 * time.Hour), ReportedAt: now.Add(time.Minute)})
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
	_, _ = rec(l, "u", Report{State: StateUnknown, ReportedAt: now})
	cases["reported unknown"] = l.Status("u", now)
	_, _ = rec(l, "s", Report{State: StateOK, ReportedAt: t0})
	cases["stale ok"] = l.Status("s", now)
	_, _ = rec(l, "r", Report{State: StateFrozen, ResetsAt: t0.Add(time.Hour), ReportedAt: t0})
	cases["frozen past its reset"] = l.Status("r", now)
	for name, st := range cases {
		if st.State != StateUnknown {
			t.Errorf("%s: state = %s, want unknown", name, st.State)
		}
		c := liveClaim(st.Identity, now)
		if got, _ := EffectiveClaim(c, st, task, now); !got.ExpiresAt.Equal(c.ExpiresAt) {
			t.Errorf("%s: unknown usage must not move the claim expiry", name)
		}
	}
}

func TestCCLeftOutranksSelfReport(t *testing.T) {
	l := testLedger(0)
	_, _ = rec(l, "a", Report{State: StateOK, ReportedAt: t0})
	resets := t0.Add(48 * time.Hour)
	zero := 0.0
	reading := ccleft.Reading{State: ccleft.StateLimited, FetchedAt: t0, Windows: []ccleft.Window{{Binding: true, RemainingPct: &zero, ResetsAt: &resets}}}
	st, err := recCC(l, "a", reading, t0)
	if err != nil {
		t.Fatal(err)
	}
	if st.State != StateFrozen || st.Source != SourceCCLeft || !st.ResetsAt.Equal(resets) {
		t.Fatalf("ccleft reading must win, got %+v", st)
	}
	// A failed ccleft probe does not hand the verdict to the self-report:
	// the last ccleft freeze still stands.
	for _, failed := range []ccleft.Reading{
		{State: ccleft.StateOK, Stale: true, FetchedAt: t0.Add(time.Minute)},
		{State: ccleft.StateAuthRequired, FetchedAt: t0.Add(2 * time.Minute)},
	} {
		_, _ = recCC(l, "a", failed, t0)
	}
	_, _ = rec(l, "a", Report{State: StateOK, ReportedAt: t0.Add(3 * time.Minute)})
	if st := l.Status("a", t0.Add(4*time.Minute)); st.Source != SourceCCLeft || st.State != StateFrozen || !st.FrozenSince.Equal(t0) {
		t.Fatalf("a failed probe must leave the last ccleft verdict standing, got %+v", st)
	}
	// Once the ccleft verdict has lapsed, the self-report stands.
	after := resets.Add(time.Minute)
	_, _ = rec(l, "a", Report{State: StateLimited, ResetsAt: after.Add(time.Hour), ReportedAt: after})
	if st := l.Status("a", after); st.Source != SourceSelf || st.State != StateLimited {
		t.Fatalf("without a current ccleft verdict the self-report stands, got %+v", st)
	}
}

func TestOnlyRecordCCLeftRecordsCCLeft(t *testing.T) {
	l := testLedger(0)
	plenty := 80.0
	if _, err := recCC(l, "a", ccleft.Reading{State: ccleft.StateOK, FetchedAt: t0, Windows: []ccleft.Window{{Binding: true, RemainingPct: &plenty}}}, t0); err != nil {
		t.Fatal(err)
	}
	// A Report that came out of FromCCLeft, then had its state rewritten,
	// is still a self-report when recorded: it cannot outrank the measured
	// ok reading or start a ccleft freeze.
	forged := FromCCLeft(ccleft.Reading{State: ccleft.StateExhausted, FetchedAt: t0.Add(time.Minute)}, t0)
	forged.State = StateFrozen
	st, err := rec(l, "a", forged)
	if err != nil {
		t.Fatal(err)
	}
	if st.Source != SourceCCLeft || st.State != StateOK {
		t.Fatalf("a recorded Report must not displace the ccleft reading, got %+v", st)
	}
	l.mu.Lock()
	self := l.entries["a"][SourceSelf]
	l.mu.Unlock()
	if self == nil || self.latest.State != StateFrozen {
		t.Fatalf("the Report must be filed as a self-report, got %+v", self)
	}
}

func TestFrozenWithoutResetLapsesAndEvicts(t *testing.T) {
	l := testLedger(0)
	_, _ = rec(l, "a", Report{State: StateFrozen, ReportedAt: t0})
	if st := l.Status("a", t0.Add(MaxFrozenAge)); st.State != StateFrozen {
		t.Fatalf("a no-reset freeze stands for MaxFrozenAge, got %s", st.State)
	}
	lapsed := t0.Add(MaxFrozenAge + time.Second)
	if st := l.Status("a", lapsed); st.State != StateUnknown {
		t.Fatalf("a no-reset freeze past MaxFrozenAge must read unknown, got %s", st.State)
	}
	l.mu.Lock()
	l.evictLocked(lapsed)
	n := len(l.entries)
	l.mu.Unlock()
	if n != 0 {
		t.Fatalf("a lapsed no-reset freeze must be evictable, ledger holds %d", n)
	}
	// Repeating the freeze keeps the run going.
	_, _ = rec(l, "b", Report{State: StateFrozen, ReportedAt: t0})
	st, _ := rec(l, "b", Report{State: StateFrozen, ReportedAt: t0.Add(5 * 24 * time.Hour)})
	if !st.FrozenSince.Equal(t0) {
		t.Fatalf("a repeated no-reset freeze must continue its run, FrozenSince = %s", st.FrozenSince)
	}
}

func TestBackdatedFreezeStartsAtReceipt(t *testing.T) {
	l := testLedger(0)
	now := t0.Add(3 * 24 * time.Hour)
	l.now = func() time.Time { return now }
	st, err := l.RecordSelf("a", Report{State: StateFrozen, ResetsAt: now.Add(7 * 24 * time.Hour), ReportedAt: t0})
	if err != nil {
		t.Fatal(err)
	}
	if !st.FrozenSince.Equal(now) {
		t.Fatalf("a backdated freeze must start its run at receipt, FrozenSince = %s", st.FrozenSince)
	}
	if ok, _ := TakeoverEligible(l.Status("a", now), Task{HighPriority: true}, now); ok {
		t.Fatal("a backdated report must not satisfy FrozenMultipleDays on its first write")
	}
}

func TestEffectiveClaimIgnoresOtherHoldersUsage(t *testing.T) {
	now := t0
	st := Status{Identity: "someone-else", State: StateFrozen, FrozenSince: now.Add(-FrozenMultipleDays)}
	c := liveClaim("octo/muse", now)
	if got, why := EffectiveClaim(c, st, Task{HighPriority: true}, now); !got.ExpiresAt.Equal(c.ExpiresAt) || why != "" {
		t.Fatal("another identity's usage must not release the claim")
	}
	st.Identity = " Octo/Muse "
	if got, _ := EffectiveClaim(c, st, Task{HighPriority: true}, now); got.Live(now) {
		t.Fatal("the holder's own usage, matched ignoring case, must release the claim")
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
		if got := FromCCLeft(tc.r, t0); got.State != tc.want {
			t.Errorf("%s: got %s, want %s", tc.name, got.State, tc.want)
		}
	}
}

func TestSummaryShowsResetsAt(t *testing.T) {
	l := testLedger(0)
	resets := t0.Add(36 * time.Hour)
	st, _ := rec(l, "a", Report{State: StateFrozen, ResetsAt: resets, ReportedAt: t0})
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
	if _, err := rec(l, "", Report{State: StateOK, ReportedAt: t0}); err == nil {
		t.Error("report without identity must be refused")
	}
	if _, err := rec(l, "a", Report{State: "melting", ReportedAt: t0}); err == nil {
		t.Error("unknown state must be refused")
	}
	if _, err := ParseState(" Frozen "); err != nil {
		t.Errorf("ParseState must ignore case and space: %v", err)
	}
	// An older reading never overwrites a newer one.
	_, _ = rec(l, "a", Report{State: StateOK, ReportedAt: t0.Add(time.Hour)})
	_, _ = rec(l, "a", Report{State: StateFrozen, ReportedAt: t0})
	if st := l.Status("a", t0.Add(time.Hour)); st.State != StateOK {
		t.Fatalf("out-of-order report overwrote a newer one: %+v", st)
	}
}

func TestRecordStoresNormalisedState(t *testing.T) {
	l := testLedger(0)
	st, err := rec(l, "a", Report{State: " Frozen ", ResetsAt: t0.Add(time.Hour), ReportedAt: t0})
	if err != nil {
		t.Fatal(err)
	}
	if st.State != StateFrozen || !st.FrozenSince.Equal(t0) || !st.ResetsAt.Equal(t0.Add(time.Hour)) {
		t.Fatalf("a non-canonical state must be stored parsed, got %+v", st)
	}
}

func TestFrozenRunRestartsAfterItsReset(t *testing.T) {
	l := testLedger(0)
	_, _ = rec(l, "a", Report{State: StateFrozen, ResetsAt: t0.Add(time.Hour), ReportedAt: t0})
	// The first freeze ended at its reset; a later freeze starts its own run.
	later := t0.Add(3 * 24 * time.Hour)
	st, _ := rec(l, "a", Report{State: StateFrozen, ResetsAt: later.Add(7 * 24 * time.Hour), ReportedAt: later})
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
	_, _ = recCC(l, "a", frozen(t0), t0)
	// A failed probe is stamped now and reads unknown: it leaves the last
	// ccleft freeze standing ...
	blip := t0.Add(24 * time.Hour)
	if st, _ := recCC(l, "a", ccleft.Reading{State: ccleft.StateError}, blip); st.State != StateFrozen || !st.FrozenSince.Equal(t0) {
		t.Fatalf("a failed probe must leave the last freeze standing, got %+v", st)
	}
	// ... nor restart the freeze clock once a good reading comes back.
	back := t0.Add(FrozenMultipleDays + time.Hour)
	st, _ := recCC(l, "a", frozen(back), back)
	if !st.FrozenSince.Equal(t0) {
		t.Fatalf("an unknown gap must not break the freeze run, FrozenSince = %s", st.FrozenSince)
	}
	// An ok reading in between does end the run.
	_, _ = recCC(l, "a", ccleft.Reading{State: ccleft.StateOK, FetchedAt: back.Add(time.Minute)}, back)
	again := back.Add(time.Hour)
	if st, _ := recCC(l, "a", frozen(again), again); !st.FrozenSince.Equal(again) {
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
	rep := FromCCLeft(r, t0)
	if rep.State != StateFrozen || !rep.ResetsAt.Equal(soon) {
		t.Fatalf("limited with headroom must freeze until the earliest binding reset, got %+v", rep)
	}
	if ok, _ := TakeoverEligible(Status{State: rep.State, ResetsAt: rep.ResetsAt, FrozenSince: t0}, Task{DueAt: t0.Add(24 * time.Hour)}, t0); ok {
		t.Fatal("a due date after the reset must not be takeover-eligible")
	}
}

func TestCCLeftDepletedWindowWithoutResetIsUnknown(t *testing.T) {
	zero, plenty := 0.0, 60.0
	soon := t0.Add(2 * time.Hour)
	r := ccleft.Reading{State: ccleft.StateLimited, Windows: []ccleft.Window{
		{Binding: true, RemainingPct: &zero},
		{Binding: true, RemainingPct: &plenty, ResetsAt: &soon},
	}}
	if rep := FromCCLeft(r, t0); rep.State != StateUnknown || !rep.ResetsAt.IsZero() {
		t.Fatalf("a depleted window with no reset must not borrow another window's reset, got %+v", rep)
	}
}

func TestRecordRefusesFutureAndMalformedReports(t *testing.T) {
	l := testLedger(0)
	now := t0
	l.now = func() time.Time { return now }
	if _, err := l.RecordSelf("a", Report{State: StateOK, ReportedAt: now.Add(MaxClockSkew + time.Second)}); err == nil {
		t.Error("a report from the future must be refused")
	}
	if _, err := l.RecordSelf("a", Report{State: StateOK, ReportedAt: now.Add(MaxClockSkew)}); err != nil {
		t.Errorf("a report within the clock skew must be accepted: %v", err)
	}
	for _, id := range []string{strings.Repeat("x", MaxIdentityLen+1), "octo muse", "octo\x00muse", "octo\xffmuse"} {
		if _, err := l.RecordSelf(id, Report{State: StateOK, ReportedAt: now}); err == nil {
			t.Errorf("identity %q must be refused", id)
		}
	}
}

func TestLedgerEvictsIdentitiesWithNothingCurrent(t *testing.T) {
	l := testLedger(time.Hour)
	now := t0
	l.now = func() time.Time { return now }
	for i := 0; i < MaxIdentities; i++ {
		if _, err := l.RecordSelf(fmt.Sprintf("id%d", i), Report{State: StateOK, ReportedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := l.RecordSelf("new", Report{State: StateOK, ReportedAt: now}); err == nil {
		t.Fatal("a full ledger of current readings must refuse a new identity")
	}
	now = now.Add(2 * time.Hour)
	if _, err := l.RecordSelf("new", Report{State: StateOK, ReportedAt: now}); err != nil {
		t.Fatalf("stale identities must be evicted to make room: %v", err)
	}
	if got := len(l.entries); got != 1 {
		t.Fatalf("after eviction the ledger holds %d identities, want 1", got)
	}
}

func TestBoundaries(t *testing.T) {
	at, above := float64(LimitedRemainingPct), float64(LimitedRemainingPct)+0.5
	if got := FromCCLeft(ccleft.Reading{State: ccleft.StateOK, Windows: []ccleft.Window{{Binding: true, RemainingPct: &at}}}, t0); got.State != StateLimited {
		t.Errorf("remaining exactly at the limited threshold must read limited, got %s", got.State)
	}
	if got := FromCCLeft(ccleft.Reading{State: ccleft.StateOK, Windows: []ccleft.Window{{Binding: true, RemainingPct: &above}}}, t0); got.State != StateOK {
		t.Errorf("remaining above the threshold must read ok, got %s", got.State)
	}
	l := testLedger(time.Hour)
	_, _ = rec(l, "a", Report{State: StateOK, ReportedAt: t0})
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

func TestFrozenWithFarResetLapsesAndEvicts(t *testing.T) {
	l := testLedger(0)
	far := t0.Add(100 * 365 * 24 * time.Hour)
	if _, err := rec(l, "a", Report{State: StateFrozen, ResetsAt: far, ReportedAt: t0}); err != nil {
		t.Fatal(err)
	}
	if st := l.Status("a", t0.Add(MaxFrozenAge)); st.State != StateFrozen {
		t.Fatalf("a freeze stands for MaxFrozenAge, got %s", st.State)
	}
	lapsed := t0.Add(MaxFrozenAge + time.Second)
	if st := l.Status("a", lapsed); st.State != StateUnknown {
		t.Fatalf("a freeze with a far-off reset must lapse after MaxFrozenAge, got %s", st.State)
	}
	l.mu.Lock()
	l.evictLocked(lapsed)
	n := len(l.entries)
	l.mu.Unlock()
	if n != 0 {
		t.Fatalf("a lapsed freeze with a far-off reset must be evictable, ledger holds %d", n)
	}
}

func TestRecordReturnsStatusAtReceipt(t *testing.T) {
	l := testLedger(0)
	now := t0.Add(2 * time.Hour)
	l.now = func() time.Time { return now }
	if _, err := l.RecordSelf("a", Report{State: StateFrozen, ResetsAt: t0.Add(24 * time.Hour), ReportedAt: t0.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	// An out-of-order report is ignored, and the status returned is the one
	// in force at receipt, not at the stale report's own time.
	st, err := l.RecordSelf("a", Report{State: StateOK, ReportedAt: t0})
	if err != nil {
		t.Fatal(err)
	}
	if st.State != StateFrozen || !st.FrozenSince.Equal(now) {
		t.Fatalf("status at receipt = %+v, want frozen since %s", st, now)
	}
	// A report a little in the future starts its run at receipt too, so
	// FrozenSince never post-dates the instant the status was evaluated for.
	st, err = l.RecordSelf("b", Report{State: StateFrozen, ResetsAt: t0.Add(24 * time.Hour), ReportedAt: now.Add(MaxClockSkew)})
	if err != nil {
		t.Fatal(err)
	}
	if !st.FrozenSince.Equal(now) {
		t.Fatalf("a future-dated freeze must start at receipt, FrozenSince = %s", st.FrozenSince)
	}
}
