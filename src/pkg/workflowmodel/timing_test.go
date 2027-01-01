package workflowmodel

import (
	"strings"
	"testing"
	"time"
)

func mustTiming(t *testing.T, ts *TimeSpec) *Profile {
	t.Helper()
	timing, errs := CompileTiming(ts)
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	return &Profile{Name: "t", Version: "1", Time: timing}
}

func TestCompileTimingRefusesWhatItCannotRead(t *testing.T) {
	for name, tc := range map[string]struct {
		spec TimeSpec
		want string
	}{
		"no zone":        {TimeSpec{Windows: []Window{{ID: "w", Days: []string{"tue"}}}}, "zone must name"},
		"unknown zone":   {TimeSpec{Zone: "Mars/Olympus", Windows: []Window{{ID: "w", Days: []string{"tue"}}}}, "not a known time zone"},
		"mixed":          {TimeSpec{Zone: "UTC", Windows: []Window{{ID: "w", Days: []string{"tue"}, Start: "2027-01-01"}}}, "mixes weekly"},
		"half absolute":  {TimeSpec{Zone: "UTC", Windows: []Window{{ID: "w", Start: "2027-01-01"}}}, "needs both start and end"},
		"backwards":      {TimeSpec{Zone: "UTC", Windows: []Window{{ID: "w", Start: "2027-01-02", End: "2027-01-01"}}}, "ends before it starts"},
		"bad day":        {TimeSpec{Zone: "UTC", Windows: []Window{{ID: "w", Days: []string{"tuesday"}}}}, "is not one of"},
		"bad clock":      {TimeSpec{Zone: "UTC", Windows: []Window{{ID: "w", From: "9am"}}}, "not HH:MM"},
		"empty range":    {TimeSpec{Zone: "UTC", Windows: []Window{{ID: "w", From: "17:00", To: "09:00"}}}, "is not after"},
		"empty window":   {TimeSpec{Zone: "UTC", Windows: []Window{{ID: "w"}}}, "names no days"},
		"duplicate":      {TimeSpec{Zone: "UTC", Windows: []Window{{ID: "w", Days: []string{"mon"}}, {ID: "w", Days: []string{"tue"}}}}, "declared twice"},
		"no id":          {TimeSpec{Zone: "UTC", Windows: []Window{{Days: []string{"tue"}}}}, "has no id"},
		"bad start":      {TimeSpec{Zone: "UTC", Windows: []Window{{ID: "w", Start: "soon", End: "2027-01-05"}}}, "not RFC 3339"},
		"bad end":        {TimeSpec{Zone: "UTC", Windows: []Window{{ID: "w", Start: "2027-01-01", End: "later"}}}, "not RFC 3339"},
		"unknown freeze": {TimeSpec{Zone: "UTC", Freeze: []string{"nope"}}, "undeclared window"},
	} {
		t.Run(name, func(t *testing.T) {
			_, errs := CompileTiming(&tc.spec)
			if len(errs) == 0 || !strings.Contains(strings.Join(errs, "\n"), tc.want) {
				t.Fatalf("errors %q do not say %q", errs, tc.want)
			}
		})
	}
	if timing, errs := CompileTiming(nil); timing != nil || errs != nil {
		t.Fatalf("a workflow with no spec.time compiled to %+v %v", timing, errs)
	}
}

func TestParseAge(t *testing.T) {
	for in, want := range map[string]time.Duration{"48h": 48 * time.Hour, "2d": 48 * time.Hour, "90m": 90 * time.Minute} {
		if got, err := ParseAge(in); err != nil || got != want {
			t.Errorf("ParseAge(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "0h", "-1h", "1.5d", "xd", "soon"} {
		if _, err := ParseAge(in); err == nil {
			t.Errorf("ParseAge(%q) accepted", in)
		}
	}
}

// A 48 hour soak: too early, exactly then, later, and an unknown start,
// which is "not yet".
func TestStateAgeSoak(t *testing.T) {
	p := mustTiming(t, &TimeSpec{})
	entered := time.Date(2027, 1, 4, 9, 0, 0, 0, time.UTC)
	soaked := Predicate{Fact: FactStateAge, Op: OpAtLeast, Value: "48h"}
	soaking := Predicate{Fact: FactStateAge, Op: OpUnder, Value: "48h"}
	for name, tc := range map[string]struct {
		clock   Clock
		elapsed bool
	}{
		"too early":     {Clock{Now: entered.Add(47*time.Hour + 59*time.Minute), EnteredAt: entered}, false},
		"exactly then":  {Clock{Now: entered.Add(48 * time.Hour), EnteredAt: entered}, true},
		"later":         {Clock{Now: entered.Add(72 * time.Hour), EnteredAt: entered}, true},
		"no record":     {Clock{Now: entered.Add(72 * time.Hour)}, false},
		"no now":        {Clock{EnteredAt: entered}, false},
		"entry ahead":   {Clock{Now: entered, EnteredAt: entered.Add(time.Hour)}, false},
		"push, no rule": {Clock{Now: entered.Add(48 * time.Hour), EnteredAt: entered, HeadAt: entered.Add(24 * time.Hour)}, true},
	} {
		t.Run(name, func(t *testing.T) {
			if got := p.HoldsTime(soaked, tc.clock); got != tc.elapsed {
				t.Fatalf("atLeast 48h = %v, want %v", got, tc.elapsed)
			}
			if got := p.HoldsTime(soaking, tc.clock); got == tc.elapsed {
				t.Fatalf("under 48h = %v, want %v", got, !tc.elapsed)
			}
		})
	}
}

// A new commit during the soak starts it again only if the workflow says so.
func TestStateAgeRestartOnPush(t *testing.T) {
	entered := time.Date(2027, 1, 4, 9, 0, 0, 0, time.UTC)
	clock := Clock{Now: entered.Add(48 * time.Hour), EnteredAt: entered, HeadAt: entered.Add(24 * time.Hour)}
	soaked := Predicate{Fact: FactStateAge, Op: OpAtLeast, Value: "48h"}
	if !mustTiming(t, &TimeSpec{}).HoldsTime(soaked, clock) {
		t.Fatal("a push restarted the soak of a workflow that does not ask for it")
	}
	restart := mustTiming(t, &TimeSpec{RestartOnPush: true})
	if restart.HoldsTime(soaked, clock) {
		t.Fatal("a push during the soak did not restart it")
	}
	clock.Now = clock.HeadAt.Add(48 * time.Hour)
	if !restart.HoldsTime(soaked, clock) {
		t.Fatal("the restarted soak never ended")
	}
	clock.HeadAt = entered.Add(-time.Hour) // a push before the item entered the state
	clock.Now = entered.Add(48 * time.Hour)
	if !restart.HoldsTime(soaked, clock) {
		t.Fatal("a push before the state was entered restarted its soak")
	}
}

// A weekly release day, a freeze window, and a change of clocks: windows
// are read in the workflow's zone, so a Tuesday 09:00 release in New York
// opens at 14:00 UTC in winter and 13:00 UTC in summer.
func TestWindowsReadInTheirZone(t *testing.T) {
	p := mustTiming(t, &TimeSpec{
		Zone: "America/New_York",
		Windows: []Window{
			{ID: "release-day", Days: []string{"tue"}, From: "09:00", To: "17:00"},
			{ID: "year-end", Start: "2026-12-20", End: "2027-01-05"},
			{ID: "sunday", Days: []string{"sun"}, From: "01:00", To: "04:00"},
		},
		Freeze: []string{"year-end"},
	})
	at := func(s string) time.Time {
		t.Helper()
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, tc := range []struct {
		window, at string
		open       bool
	}{
		{"release-day", "2027-01-12T13:59:00Z", false}, // Tue 08:59 EST
		{"release-day", "2027-01-12T14:00:00Z", true},  // Tue 09:00 EST
		{"release-day", "2027-01-12T22:00:00Z", false}, // Tue 17:00 EST
		{"release-day", "2027-07-13T13:00:00Z", true},  // Tue 09:00 EDT
		{"release-day", "2027-07-13T12:59:00Z", false}, // Tue 08:59 EDT
		{"release-day", "2027-01-13T14:00:00Z", false}, // Wednesday
		{"year-end", "2026-12-20T04:59:00Z", false},    // 23:59 EST the day before
		{"year-end", "2026-12-20T05:00:00Z", true},     // midnight EST
		{"year-end", "2027-01-05T04:59:00Z", true},
		{"year-end", "2027-01-05T05:00:00Z", false},
		// 14 March 2027: clocks go from 02:00 EST to 03:00 EDT.
		{"sunday", "2027-03-14T06:30:00Z", true},  // 01:30 EST
		{"sunday", "2027-03-14T07:30:00Z", true},  // 03:30 EDT, one real hour later
		{"sunday", "2027-03-14T08:00:00Z", false}, // 04:00 EDT
	} {
		open, known := p.InWindow(tc.window, at(tc.at))
		if !known || open != tc.open {
			t.Errorf("%s at %s: open=%v known=%v, want open=%v", tc.window, tc.at, open, known, tc.open)
		}
	}
	if got := p.Frozen(at("2026-12-31T12:00:00Z")); got != "year-end" {
		t.Errorf("frozen in the year-end window = %q", got)
	}
	if got := p.Frozen(at("2027-01-12T14:00:00Z")); got != "" {
		t.Errorf("frozen outside every freeze window = %q", got)
	}
	if got := p.Frozen(time.Time{}); got != "" {
		t.Errorf("an unknown time froze the item: %q", got)
	}
	if _, known := p.InWindow("release-day", time.Time{}); known {
		t.Error("an unknown time is known to be in or out of a window")
	}
	for _, op := range []Op{OpIn, OpOutside} {
		if p.HoldsTime(Predicate{Fact: FactTimeWindow, Op: op, Value: "release-day"}, Clock{}) {
			t.Errorf("time.window %s holds at an unknown time", op)
		}
	}
	// A 48 hour soak across the change of clocks is 48 real hours.
	entered := at("2027-03-13T12:00:00Z")
	if p.HoldsTime(Predicate{Fact: FactStateAge, Op: OpAtLeast, Value: "2d"}, Clock{Now: at("2027-03-15T11:59:00Z"), EnteredAt: entered}) {
		t.Error("the soak ended early across the change of clocks")
	}
}

// What CompileTiming accepts besides the day-name and date forms above: an
// absolute window in full RFC 3339, and a clock range that runs to midnight
// ("24:00", which is not a time Parse would read as 15:04).
func TestCompileTimingAcceptsRFC3339AndMidnight(t *testing.T) {
	p := mustTiming(t, &TimeSpec{
		Zone: "UTC",
		Windows: []Window{
			{ID: "abs", Start: "2027-01-01T05:00:00Z", End: "2027-01-02T05:00:00Z"},
			{ID: "allday", Days: []string{"sun"}, To: "24:00"},
		},
	})
	at := func(s string) time.Time {
		t.Helper()
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, tc := range []struct {
		window string
		at     string
		open   bool
	}{
		{"abs", "2027-01-01T05:00:00Z", true},     // the start is inclusive
		{"abs", "2027-01-01T04:59:00Z", false},    // one minute before it
		{"abs", "2027-01-02T05:00:00Z", false},    // the end is exclusive
		{"allday", "2027-01-03T23:59:00Z", true},  // Sunday, one minute to midnight
		{"allday", "2027-01-04T00:00:00Z", false}, // Monday
	} {
		if open, known := p.InWindow(tc.window, at(tc.at)); !known || open != tc.open {
			t.Errorf("%s at %s: open=%v known=%v, want open=%v", tc.window, tc.at, open, known, tc.open)
		}
	}
}

// The lookups an evaluator makes when the workflow says nothing, names a
// window it never declared, or asks about a window that is open: an absent
// profile and a profile with no spec.time are "not known", and so is an
// undeclared window id, while a declared window answers in and outside.
func TestTimeLookupOnAbsentProfiles(t *testing.T) {
	var absent *Profile
	now := time.Date(2027, 1, 12, 14, 0, 0, 0, time.UTC) // a Tuesday, 09:00 New York
	if _, known := absent.InWindow("release-day", now); known {
		t.Error("an absent profile knows a window")
	}
	if got := absent.Frozen(now); got != "" {
		t.Errorf("an absent profile froze the item: %q", got)
	}
	bare := &Profile{Name: "t", Version: "1"}
	if _, known := bare.InWindow("release-day", now); known {
		t.Error("a workflow with no spec.time knows a window")
	}
	p := mustTiming(t, &TimeSpec{
		Zone:    "America/New_York",
		Windows: []Window{{ID: "release-day", Days: []string{"tue"}, From: "09:00", To: "17:00"}},
	})
	if _, known := p.InWindow("undeclared", now); known {
		t.Error("an undeclared window is known")
	}
	for _, tc := range []struct {
		op   Op
		at   time.Time
		want bool
	}{
		{OpIn, now, true},
		{OpOutside, now, false},
		{OpIn, now.Add(-time.Minute), false}, // 08:59, before the window opens
		{OpOutside, now.Add(-time.Minute), true},
	} {
		if got := p.HoldsTime(Predicate{Fact: FactTimeWindow, Op: tc.op, Value: "release-day"}, Clock{Now: tc.at}); got != tc.want {
			t.Errorf("time.window %s at %s = %v, want %v", tc.op, tc.at, got, tc.want)
		}
	}
	// A value the compiler refuses and an operator the fact does not take
	// both evaluate to false; neither panics on the way.
	clock := Clock{Now: now, EnteredAt: now.Add(-49 * time.Hour)}
	if p.HoldsTime(Predicate{Fact: FactStateAge, Op: OpAtLeast, Value: "soon"}, clock) {
		t.Error("an unreadable age held")
	}
	if p.HoldsTime(Predicate{Fact: FactStateAge, Op: OpIs, Value: "48h"}, clock) {
		t.Error("an age compared with a foreign operator held")
	}
}

// DescribeTime renders what the evaluator saw: the age, or a window's open,
// closed and unknown, and nothing for a fact that does not read the clock.
func TestDescribeTime(t *testing.T) {
	p := mustTiming(t, &TimeSpec{
		Zone:    "America/New_York",
		Windows: []Window{{ID: "release-day", Days: []string{"tue"}, From: "09:00", To: "17:00"}},
	})
	now := time.Date(2027, 1, 12, 14, 0, 0, 0, time.UTC) // a Tuesday, 09:00 New York
	soaked := Predicate{Fact: FactStateAge, Op: OpAtLeast, Value: "48h"}
	for _, tc := range []struct {
		pred Predicate
		c    Clock
		want string
	}{
		{soaked, Clock{Now: now, EnteredAt: now.Add(-49 * time.Hour)}, "49h0m0s"},
		{soaked, Clock{}, "unknown"},
		{Predicate{Fact: FactTimeWindow, Op: OpIn, Value: "release-day"}, Clock{Now: now}, "open"},
		{Predicate{Fact: FactTimeWindow, Op: OpIn, Value: "release-day"}, Clock{Now: now.Add(-time.Minute)}, "closed"},
		{Predicate{Fact: FactTimeWindow, Op: OpIn, Value: "release-day"}, Clock{}, "unknown"},
	} {
		got, ok := p.DescribeTime(tc.pred, tc.c)
		if !ok || got != tc.want {
			t.Errorf("DescribeTime(%s) = %q, %v; want %q", tc.pred.Fact, got, ok, tc.want)
		}
	}
	if got, ok := p.DescribeTime(Predicate{Fact: "open", Op: OpTrue}, Clock{}); ok || got != "" {
		t.Errorf("DescribeTime of a fact that does not read the clock = %q, %v", got, ok)
	}
}

func timedModel(t *testing.T, ts *TimeSpec, when ...Predicate) *Model {
	t.Helper()
	m := techdocs(t)
	m.Spec.Time = ts
	rules := m.Spec.Derivation.Rules
	m.Spec.Derivation.Rules = append([]Rule{{ID: "timed", State: rules[0].State, Kind: rules[0].Kind, When: when}}, rules...)
	return m
}

func TestCompileTimePredicates(t *testing.T) {
	zone := &TimeSpec{Zone: "UTC", Windows: []Window{{ID: "release-day", Days: []string{"tue"}}}, Freeze: []string{"release-day"}}
	ok := timedModel(t, zone,
		Predicate{Fact: FactStateAge, Op: OpAtLeast, Value: "48h"},
		Predicate{Fact: FactTimeWindow, Op: OpIn, Value: "release-day"})
	p, diags, err := Compile(ok)
	if err != nil {
		t.Fatalf("%v %+v", err, diags)
	}
	if p.Time == nil || len(p.Time.Freeze) != 1 || p.Time.Zone.String() != "UTC" {
		t.Fatalf("compiled timing = %+v", p.Time)
	}
	for name, m := range map[string]*Model{
		"bad age":          timedModel(t, zone, Predicate{Fact: FactStateAge, Op: OpAtLeast, Value: "soon"}),
		"age op":           timedModel(t, zone, Predicate{Fact: FactStateAge, Op: OpIs, Value: "48h"}),
		"undeclared":       timedModel(t, zone, Predicate{Fact: FactTimeWindow, Op: OpIn, Value: "weekend"}),
		"no spec.time":     timedModel(t, nil, Predicate{Fact: FactTimeWindow, Op: OpIn, Value: "release-day"}),
		"bad window":       timedModel(t, &TimeSpec{Windows: []Window{{ID: "w", Days: []string{"tue"}}}}, Predicate{Fact: "open", Op: OpTrue}),
		"window op on age": timedModel(t, zone, Predicate{Fact: FactStateAge, Op: OpIn, Value: "release-day"}),
	} {
		t.Run(name, func(t *testing.T) {
			if _, diags, err := Compile(m); err == nil {
				t.Fatalf("compiled: %+v", diags)
			}
		})
	}
}

func TestTimeFactsAreRefusedInEvents(t *testing.T) {
	m := timedModel(t, nil, Predicate{Fact: "open", Op: OpTrue})
	m.Spec.Events = append(m.Spec.Events, Event{ID: "soaked", Fact: Predicate{Fact: FactStateAge, Op: OpAtLeast, Value: "48h"}})
	_, diags, err := Compile(m)
	if err == nil {
		t.Fatal("an event on a time fact compiled")
	}
	found := false
	for _, d := range diags {
		found = found || d.Code == CodeBadTime
	}
	if !found {
		t.Fatalf("no %s diagnostic: %+v", CodeBadTime, diags)
	}
}

// A workflow that declares no time keeps its hash: hive-default's golden
// file does not change.
func TestNoTimeKeepsTheHash(t *testing.T) {
	m := techdocs(t)
	before := m.Hash()
	m.Spec.Time = nil
	if m.Hash() != before {
		t.Fatal("a nil spec.time changed the hash")
	}
	m.Spec.Time = &TimeSpec{Zone: "UTC"}
	if m.Hash() == before {
		t.Fatal("spec.time is not part of the hash")
	}
}
