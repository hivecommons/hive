package governor

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

var paceT0 = time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)

func near(a, b float64) bool { return math.Abs(a-b) < 1e-6 }

func TestComputeBudgetPaceHandComputed(t *testing.T) {
	in := BudgetPaceInput{
		Limit: 7_000_000, Spend: 3_000_000,
		WindowStart: paceT0, WindowEnd: paceT0.Add(7 * 24 * time.Hour),
		Now: paceT0.Add(48 * time.Hour),
	}
	p, ok := ComputeBudgetPace(in)
	if !ok || p.Source != PaceSourceTokens {
		t.Fatalf("ok=%v source=%q", ok, p.Source)
	}
	// expected = 7M × 2/7 = 2M; ratio = 3M / 2M = 1.5.
	if !near(p.Ratio, 1.5) || !near(p.ElapsedFraction, 2.0/7) {
		t.Fatalf("ratio=%v elapsed=%v, want 1.5 and 2/7", p.Ratio, p.ElapsedFraction)
	}
	// average burn 3M/48h = 62.5k/h; 4M left lasts 64h → 112h after start.
	if got := p.ProjectedExhaustion.Sub(paceT0); got < 112*time.Hour-time.Second || got > 112*time.Hour+time.Second {
		t.Fatalf("projected exhaustion %v after start, want 112h", got)
	}
	if !p.ExhaustsBeforeReset || !near(p.DaysToExhaustion, 112.0/24) || !near(p.PeriodDays, 7) {
		t.Fatalf("exhausts=%v days=%v period=%v", p.ExhaustsBeforeReset, p.DaysToExhaustion, p.PeriodDays)
	}

	// A slower recent burn (25k/h) lasts 160h → 208h after start, past
	// the 168h window end.
	in.RecentBurnPerHour = 25_000
	p, _ = ComputeBudgetPace(in)
	if got := p.ProjectedExhaustion.Sub(paceT0); got < 208*time.Hour-time.Second || got > 208*time.Hour+time.Second {
		t.Fatalf("projected exhaustion %v after start, want 208h", got)
	}
	if p.ExhaustsBeforeReset || !near(p.Ratio, 1.5) {
		t.Fatalf("exhausts=%v ratio=%v", p.ExhaustsBeforeReset, p.Ratio)
	}
}

func TestComputeBudgetPaceUsesGaugeWithoutTokenLimit(t *testing.T) {
	p, ok := ComputeBudgetPace(BudgetPaceInput{
		GaugeWindowStart: paceT0, GaugeWindowEnd: paceT0.Add(6 * 24 * time.Hour),
		Now: paceT0.Add(3 * 24 * time.Hour), GaugePct: 60, GaugeOK: true,
	})
	if !ok || p.Source != PaceSourceUsageGauge || !near(p.Ratio, 1.2) || !near(p.UsedFraction, 0.6) {
		t.Fatalf("ok=%v pace=%+v, want gauge pace 1.2", ok, p)
	}
	if _, ok := ComputeBudgetPace(BudgetPaceInput{WindowStart: paceT0, WindowEnd: paceT0.Add(time.Hour), Now: paceT0.Add(time.Minute)}); ok {
		t.Fatal("no limit and no gauge must give no pace")
	}
	if _, ok := ComputeBudgetPace(BudgetPaceInput{Limit: 1_000_000, WindowStart: paceT0, WindowEnd: paceT0.Add(time.Hour), Now: paceT0}); ok {
		t.Fatal("a window that has not started must give no pace")
	}
}

func paceContributors() []PaceContributor {
	return []PaceContributor{
		{ID: "offline", Online: false, Tier: "trusted", ModelAccepted: true},
		{ID: "newcomer", Online: true, Tier: "newcomer", ModelAccepted: true},
		{ID: "badmodel", Online: true, Tier: "trusted", ModelAccepted: false},
		{ID: "busy", Online: true, Tier: "trusted", ModelAccepted: true, BusyRoles: []string{"reviewer"}},
		{ID: "merger", Online: true, Tier: "merger", ModelAccepted: true},
		{ID: "trusted2", Online: true, Tier: "trusted", ModelAccepted: true},
	}
}

func paceInput(mode string, ratio float64) PaceOffloadInput {
	return PaceOffloadInput{
		Mode:         mode,
		Policy:       config.PaceOffloadPolicy{NeverOffload: []string{"scanner"}},
		Pace:         BudgetPace{Ratio: ratio, PeriodDays: 7},
		PaceOK:       true,
		RoleSpend:    map[string]int64{"scanner": 900, "reviewer": 500, "architect": 100},
		Contributors: paceContributors(),
		Now:          paceT0,
	}
}

func TestPaceOffloadOneStepPerCooldownUpToCap(t *testing.T) {
	var assigned [][2]string
	o := &PaceOffloader{Assign: func(r, c string) error { assigned = append(assigned, [2]string{r, c}); return nil }}

	in := paceInput(config.PaceOffloadOn, 1.31)
	d, err := o.Step(in)
	if err != nil || d.Action != PaceActionOffload || d.Role != "reviewer" || d.Contributor != "merger" || !d.Apply {
		t.Fatalf("first step = %+v, %v; want reviewer → merger (scanner is never-offload)", d, err)
	}

	in.Now = paceT0.Add(10 * time.Minute)
	if d, _ := o.Step(in); d.Action != PaceActionNone {
		t.Fatalf("step inside the cool-down = %+v, want none", d)
	}

	in.Now = paceT0.Add(31 * time.Minute)
	d, _ = o.Step(in)
	// "busy" works reviewer, not architect, so it is eligible here.
	if d.Action != PaceActionOffload || d.Role != "architect" || d.Contributor != "busy" {
		t.Fatalf("second step = %+v, want architect → busy", d)
	}

	in.Now = paceT0.Add(2 * time.Hour)
	in.RoleSpend["builder"] = 50
	if d, _ := o.Step(in); d.Action != PaceActionNone {
		t.Fatalf("step at the cap = %+v, want none", d)
	}
	if len(assigned) != 2 || len(o.Offloaded()) != 2 {
		t.Fatalf("assigned %v, offloaded %v; want exactly two", assigned, o.Offloaded())
	}
	for _, a := range assigned {
		if a[0] == "scanner" {
			t.Fatal("a never-offload role was offloaded")
		}
	}
}

func TestPaceOffloadHysteresis(t *testing.T) {
	var handedBack []string
	o := &PaceOffloader{HandBack: func(r, c string) error { handedBack = append(handedBack, r); return nil }}
	in := paceInput(config.PaceOffloadOn, 1.5)
	if d, _ := o.Step(in); d.Action != PaceActionOffload {
		t.Fatalf("over the upper threshold = %+v", d)
	}

	in.Now = paceT0.Add(time.Hour)
	in.Pace.Ratio = 1.1
	if d, _ := o.Step(in); d.Action != PaceActionNone {
		t.Fatalf("between the thresholds = %+v, want none", d)
	}

	in.Now = paceT0.Add(2 * time.Hour)
	in.Pace.Ratio = 0.9
	d, _ := o.Step(in)
	if d.Action != PaceActionHandBack || d.Role != "reviewer" || len(handedBack) != 1 || len(o.Offloaded()) != 0 {
		t.Fatalf("under the lower threshold = %+v handed back %v", d, handedBack)
	}

	// Projected exhaustion before the window ends offloads even when the
	// ratio is between the thresholds.
	in.Now = paceT0.Add(3 * time.Hour)
	in.Pace = BudgetPace{Ratio: 1.1, ExhaustsBeforeReset: true, DaysToExhaustion: 6.5, PeriodDays: 7}
	if d, _ := o.Step(in); d.Action != PaceActionOffload {
		t.Fatalf("projected exhaustion before reset = %+v, want offload", d)
	}
}

func TestPaceOffloadHandsBackWhenContributorGoesOffline(t *testing.T) {
	o := &PaceOffloader{}
	in := paceInput(config.PaceOffloadOn, 1.5)
	o.Step(in)
	in.Now = paceT0.Add(time.Minute) // inside the cool-down
	in.Contributors[4].Online = false
	d, _ := o.Step(in)
	if d.Action != PaceActionHandBack || d.Contributor != "merger" || len(o.Offloaded()) != 0 {
		t.Fatalf("offline contributor = %+v, want its role handed back", d)
	}
}

func TestPaceOffloadModes(t *testing.T) {
	calls := 0
	assign := func(string, string) error { calls++; return nil }

	o := &PaceOffloader{Assign: assign}
	d, _ := o.Step(paceInput("", 1.5)) // unset reads as recommend
	if d.Action != PaceActionOffload || d.Apply || calls != 0 || len(o.Offloaded()) != 0 {
		t.Fatalf("recommend = %+v calls=%d; want a recommendation and no assignment", d, calls)
	}

	o = &PaceOffloader{Assign: assign}
	if d, _ := o.Step(paceInput(config.PaceOffloadOff, 1.5)); d.Action != PaceActionNone || calls != 0 {
		t.Fatalf("off = %+v", d)
	}

	in := paceInput(config.PaceOffloadOn, 1.5)
	in.Contributors = paceContributors()[:3] // nobody eligible for any role
	if d, _ := o.Step(in); d.Action != PaceActionNone || d.Role != "" || calls != 0 {
		t.Fatalf("no eligible contributor = %+v calls=%d", d, calls)
	}

	in = paceInput(config.PaceOffloadOn, 1.5)
	in.Policy.Stopped = true
	if d, _ := o.Step(in); d.Action != PaceActionNone || calls != 0 {
		t.Fatalf("kill switch = %+v calls=%d", d, calls)
	}

	in.Policy.Stopped = false
	if d, _ := o.Step(in); d.Contributor != "merger" || calls != 1 {
		t.Fatalf("on = %+v calls=%d", d, calls)
	}
}

func TestPaceOffloadManualOverride(t *testing.T) {
	var audited []PaceOffloadDecision
	o := &PaceOffloader{Audit: func(d PaceOffloadDecision) { audited = append(audited, d) }}

	in := paceInput(config.PaceOffloadRecommend, 0.5)
	in.Policy.Stopped = true
	in.Force = PaceActionOffload
	d, _ := o.Step(in)
	if d.Action != PaceActionOffload || !d.Apply || !d.Manual || len(o.Offloaded()) != 1 {
		t.Fatalf("Offload now = %+v", d)
	}

	in.Now = paceT0.Add(time.Minute)
	in.Pace.Ratio = 3
	in.Force = PaceActionHandBack
	d, _ = o.Step(in)
	if d.Action != PaceActionHandBack || !d.Apply || !d.Manual || len(o.Offloaded()) != 0 {
		t.Fatalf("Hand back now = %+v", d)
	}
	if len(audited) != 2 || audited[0].Reason == "" || audited[1].Reason == "" {
		t.Fatalf("audited %+v, want both manual steps with a reason", audited)
	}
}

func TestPaceOffloadReasonLine(t *testing.T) {
	in := paceInput(config.PaceOffloadOn, 1.31)
	in.Pace = BudgetPace{Ratio: 1.31, ExhaustsBeforeReset: true, DaysToExhaustion: 2.1, PeriodDays: 7}
	d := DecidePaceOffload(in)
	want := "on track to run out on day 2.1 of 7 (pace 1.31×); offloaded reviewer to merger"
	if d.Reason != want {
		t.Fatalf("reason = %q, want %q", d.Reason, want)
	}
}

// A tiny burn against a large limit projects past what time.Duration holds;
// it must read as "lasts past the window", not wrap to the far past (#24947).
func TestComputeBudgetPaceTinyBurnDoesNotOverflow(t *testing.T) {
	in := BudgetPaceInput{
		Limit: 1_000_000_000, Spend: 200,
		WindowStart: paceT0, WindowEnd: paceT0.Add(7 * 24 * time.Hour),
		Now: paceT0.Add(24 * time.Hour),
	}
	p, ok := ComputeBudgetPace(in)
	if !ok {
		t.Fatal("want a pace")
	}
	if p.ExhaustsBeforeReset || !p.ProjectedExhaustion.After(in.WindowEnd) {
		t.Fatalf("tiny burn: exhausts=%v projected=%v, want after the window end", p.ExhaustsBeforeReset, p.ProjectedExhaustion)
	}
	in.RecentBurnPerHour = 1e-9
	if p, _ := ComputeBudgetPace(in); p.ExhaustsBeforeReset || p.ProjectedExhaustion.Before(in.Now) {
		t.Fatalf("tiny recent burn: %+v", p)
	}
	d := DecidePaceOffload(PaceOffloadInput{Mode: config.PaceOffloadOn, Pace: p, PaceOK: true,
		RoleSpend: map[string]int64{"reviewer": 1}, Contributors: paceContributors(), Now: in.Now})
	if d.Action != PaceActionNone {
		t.Fatalf("tiny early spend = %+v, want none", d)
	}
}

// The first minutes of a window are all noise: a small early spend reads as
// a large ratio, so there is no pace, and no offload right after a rollover
// (#24947 review).
func TestComputeBudgetPaceTooEarlyInWindow(t *testing.T) {
	in := BudgetPaceInput{
		Limit: 1_000_000, Spend: 1_000, // 0.1% spent
		WindowStart: paceT0, WindowEnd: paceT0.Add(7 * 24 * time.Hour),
		Now: paceT0.Add(5 * time.Minute), // 0.05% elapsed → ratio ≈ 2
	}
	if p, ok := ComputeBudgetPace(in); ok {
		t.Fatalf("5 minutes into the window = pace %+v, want no pace yet", p)
	}
	d := DecidePaceOffload(PaceOffloadInput{Mode: config.PaceOffloadOn,
		Pace: BudgetPace{Ratio: 2}, RoleSpend: map[string]int64{"reviewer": 1},
		Contributors: paceContributors(), Now: in.Now})
	if d.Action != PaceActionNone {
		t.Fatalf("too early in on mode = %+v, want none", d)
	}
	in.Now = paceT0.Add(7 * 24 * time.Hour / 10) // 10% of the window
	p, ok := ComputeBudgetPace(in)
	if !ok || !near(p.Ratio, 0.01) {
		t.Fatalf("10%% into the window = ok=%v pace %+v, want a pace with ratio 0.01", ok, p)
	}
}

// The kill switch stops the offline hand-back too: it is an automatic step.
// "Hand back now" still works (#24947 review).
func TestPaceOffloadKillSwitchStopsOfflineHandBack(t *testing.T) {
	o := &PaceOffloader{}
	in := paceInput(config.PaceOffloadOn, 1.5)
	if d, _ := o.Step(in); d.Action != PaceActionOffload {
		t.Fatalf("first step = %+v", d)
	}
	in.Now = paceT0.Add(time.Minute) // inside the cool-down
	in.Contributors[4].Online = false
	in.Policy.Stopped = true
	if d, _ := o.Step(in); d.Action != PaceActionNone || len(o.Offloaded()) != 1 {
		t.Fatalf("kill switch with an offline contributor = %+v, want none", d)
	}
	in.Force = PaceActionHandBack
	if d, _ := o.Step(in); d.Action != PaceActionHandBack || len(o.Offloaded()) != 0 {
		t.Fatalf("Hand back now under the kill switch = %+v, want the role back", d)
	}
}

// A top-spend role nobody can take must not hold up cheaper roles (#24947).
func TestPaceOffloadSkipsRoleWithNoTaker(t *testing.T) {
	in := paceInput(config.PaceOffloadOn, 1.5)
	in.Contributors = paceContributors()[:4] // only "busy", who already works reviewer
	d := DecidePaceOffload(in)
	if d.Action != PaceActionOffload || d.Role != "architect" || d.Contributor != "busy" {
		t.Fatalf("decision = %+v, want architect → busy", d)
	}
}

// A role just handed back is not re-offloaded on the next over-pace step
// (#24947); Offload now still may.
func TestPaceOffloadRoleCooldownAfterHandBack(t *testing.T) {
	o := &PaceOffloader{}
	in := paceInput(config.PaceOffloadOn, 1.5)
	if d, _ := o.Step(in); d.Role != "reviewer" {
		t.Fatalf("first step = %+v", d)
	}
	in.Now = paceT0.Add(time.Hour)
	in.Pace.Ratio = 0.5
	if d, _ := o.Step(in); d.Action != PaceActionHandBack || d.Role != "reviewer" {
		t.Fatalf("hand back = %+v", d)
	}

	in.Now = paceT0.Add(time.Hour + 31*time.Minute)
	in.Pace.Ratio = 1.5
	d, _ := o.Step(in)
	if d.Action != PaceActionOffload || d.Role != "architect" {
		t.Fatalf("re-offload inside the role cool-down = %+v, want architect, not reviewer", d)
	}

	in.Now = in.Now.Add(time.Minute)
	in.Force = PaceActionOffload
	if d, _ := o.Step(in); d.Action != PaceActionOffload || d.Role != "reviewer" || !d.Manual {
		t.Fatalf("Offload now inside the role cool-down = %+v, want reviewer", d)
	}

	// Past the role cool-down, reviewer is eligible again automatically.
	in2 := paceInput(config.PaceOffloadOn, 1.5)
	in2.HandedBack = map[string]time.Time{"reviewer": paceT0}
	in2.Now = paceT0.Add(PaceRoleCooldown(in2.Policy) + time.Second)
	if d := DecidePaceOffload(in2); d.Role != "reviewer" {
		t.Fatalf("after the role cool-down = %+v, want reviewer", d)
	}
}

// The gauge measures a provider limit that resets on its own clock, so it is
// paced against that window, never the governor's budget window (#24947
// review, finding 1).
func TestComputeBudgetPaceGaugeUsesProviderWindow(t *testing.T) {
	// Provider week half spent and half elapsed: on pace, even though the
	// governor's 7-day budget window is only 6% elapsed.
	in := BudgetPaceInput{
		WindowStart: paceT0, WindowEnd: paceT0.Add(7 * 24 * time.Hour),
		GaugeWindowStart: paceT0.Add(-3*24*time.Hour - 12*time.Hour), GaugeWindowEnd: paceT0.Add(3*24*time.Hour + 12*time.Hour),
		Now: paceT0.Add(10 * time.Hour), GaugePct: 50, GaugeOK: true,
	}
	p, ok := ComputeBudgetPace(in)
	if !ok || p.Source != PaceSourceUsageGauge {
		t.Fatalf("ok=%v pace=%+v", ok, p)
	}
	if !near(p.ElapsedFraction, (3.5*24+10)/(7*24)) || p.Ratio > 1 || p.ExhaustsBeforeReset {
		t.Fatalf("gauge pace = %+v, want the provider window's elapsed fraction and no overrun", p)
	}
	// Five-hour window, 80% used 2.5h in: run out at 3.125h, before the reset.
	in = BudgetPaceInput{
		GaugeWindowStart: paceT0, GaugeWindowEnd: paceT0.Add(5 * time.Hour),
		Now: paceT0.Add(150 * time.Minute), GaugePct: 80, GaugeOK: true,
	}
	if p, ok = ComputeBudgetPace(in); !ok || !near(p.Ratio, 1.6) || !p.ExhaustsBeforeReset || !near(p.PeriodDays, 5.0/24) {
		t.Fatalf("five-hour gauge pace = %+v", p)
	}
	// Without its own window the gauge gives no pace, not one measured
	// against the budget window.
	in = BudgetPaceInput{
		WindowStart: paceT0, WindowEnd: paceT0.Add(7 * 24 * time.Hour),
		Now: paceT0.Add(24 * time.Hour), GaugePct: 50, GaugeOK: true,
	}
	if p, ok := ComputeBudgetPace(in); ok {
		t.Fatalf("gauge without a provider window = %+v, want no pace", p)
	}
}

// A window overdue for its roll is fully elapsed: the days are counted on
// the clamped elapsed time, not the raw time since the start (finding 3).
func TestComputeBudgetPaceOverdueWindowClampsDays(t *testing.T) {
	p, ok := ComputeBudgetPace(BudgetPaceInput{
		Limit: 1_000_000, Spend: 500_000,
		WindowStart: paceT0, WindowEnd: paceT0.Add(30 * 24 * time.Hour),
		Now: paceT0.Add(70 * 24 * time.Hour),
	})
	if !ok || p.DaysToExhaustion > 2*p.PeriodDays || !near(p.ElapsedFraction, 1) {
		t.Fatalf("overdue window = %+v, want days within the period", p)
	}
}

func TestComputeBudgetPaceMinElapsedConfigurable(t *testing.T) {
	in := BudgetPaceInput{
		Limit: 1_000_000, Spend: 100_000,
		WindowStart: paceT0, WindowEnd: paceT0.Add(100 * time.Hour),
		Now: paceT0.Add(3 * time.Hour),
	}
	if _, ok := ComputeBudgetPace(in); ok {
		t.Fatal("3% elapsed is under the default 5% floor")
	}
	in.MinElapsedFraction = config.PaceOffloadPolicy{MinElapsedPct: 2}.MinElapsedFraction()
	if _, ok := ComputeBudgetPace(in); !ok {
		t.Fatal("3% elapsed is past a 2% floor")
	}
}

// An offloaded contributor missing from the roster is handed back, with a
// reason that does not claim they went offline (finding 4).
func TestPaceOffloadAbsentContributorReadsDistinctly(t *testing.T) {
	o := &PaceOffloader{}
	in := paceInput(config.PaceOffloadOn, 1.5)
	if d, _ := o.Step(in); d.Contributor != "merger" {
		t.Fatalf("first step = %+v", d)
	}
	in.Now = paceT0.Add(time.Minute)
	in.Contributors = append(in.Contributors[:4:4], in.Contributors[5:]...)
	d, _ := o.Step(in)
	if d.Action != PaceActionHandBack || d.Contributor != "merger" || strings.Contains(d.Reason, "offline") || !strings.Contains(d.Reason, "roster") {
		t.Fatalf("absent contributor = %+v, want a roster hand-back", d)
	}
}

func TestPaceRoleCooldownConfigurable(t *testing.T) {
	if got := PaceRoleCooldown(config.PaceOffloadPolicy{}); got != 4*config.DefaultPaceOffloadMinStep {
		t.Fatalf("default role cool-down = %v", got)
	}
	if got := PaceRoleCooldown(config.PaceOffloadPolicy{RoleCooldownSteps: 2, MinStepMinutes: 10}); got != 20*time.Minute {
		t.Fatalf("configured role cool-down = %v, want 20m", got)
	}
}
