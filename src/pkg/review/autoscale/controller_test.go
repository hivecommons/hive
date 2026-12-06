package autoscale

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

var t0 = time.Date(2026, 10, 27, 19, 0, 0, 0, time.UTC)

func testCfg() config.ReviewerAutoscaleConfig {
	return config.ReviewerAutoscaleConfig{
		Enabled:                  true,
		Min:                      1,
		Max:                      3,
		TargetBacklogPerReviewer: 2,
		ScaleUpCycles:            2,
		ScaleDownCycles:          3,
		Cooldown:                 "5m",
	}
}

func reviewers(n int) []Reviewer {
	out := make([]Reviewer, 0, n)
	for i := 1; i <= n; i++ {
		name := "reviewer"
		if i > 1 {
			name = "reviewer-" + string(rune('0'+i))
		}
		out = append(out, Reviewer{Name: name, Index: i})
	}
	return out
}

func keys(n int) []string {
	out := make([]string, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, "o/r#"+string(rune('a'+i))+"@sha")
	}
	return out
}

func obsAt(step int, rs []Reviewer, backlog int) Observation {
	return Observation{
		Now:                 t0.Add(time.Duration(step) * time.Minute),
		Reviewers:           rs,
		WaitingKeys:         keys(backlog),
		InFlight:            0,
		ProviderHeadroomPct: -1,
	}
}

// drive feeds n identical cycles and returns the last decision.
func drive(c *Controller, from, n int, rs []Reviewer, backlog int, mutate func(*Observation)) Decision {
	var d Decision
	for i := 0; i < n; i++ {
		o := obsAt(from+i, rs, backlog)
		if mutate != nil {
			mutate(&o)
		}
		d = c.Observe(o)
	}
	return d
}

func TestScaleUpDecisionTable(t *testing.T) {
	cases := []struct {
		name      string
		reviewers []Reviewer
		backlog   int
		cycles    int
		mutate    func(*Observation)
		want      Action
		reason    string
	}{
		{name: "sustained backlog scales up", reviewers: reviewers(2), backlog: 5, cycles: 2, want: ActionScaleUp},
		{name: "single behind cycle holds", reviewers: reviewers(2), backlog: 5, cycles: 1, want: ActionHold},
		{name: "backlog within target holds", reviewers: reviewers(2), backlog: 4, cycles: 3, want: ActionHold},
		{name: "never beyond max", reviewers: reviewers(3), backlog: 9, cycles: 2, want: ActionBlocked, reason: GuardAtMax},
		{name: "cpu guard blocks", reviewers: reviewers(2), backlog: 5, cycles: 2, want: ActionBlocked, reason: GuardCPU,
			mutate: func(o *Observation) { o.Resources = Resources{Known: true, CPULimit: 8, CPUUsed: 7.5} }},
		{name: "memory guard blocks", reviewers: reviewers(2), backlog: 5, cycles: 2, want: ActionBlocked, reason: GuardMemory,
			mutate: func(o *Observation) {
				o.Resources = Resources{Known: true, CPULimit: 8, MemLimitSet: true, MemLimitMB: 4096, MemUsedMB: 3000}
			}},
		{name: "unknown resources do not block", reviewers: reviewers(2), backlog: 5, cycles: 2, want: ActionScaleUp,
			mutate: func(o *Observation) { o.Resources = Resources{} }},
		{name: "saturated kicks block", reviewers: []Reviewer{{Name: "reviewer", Index: 1, Saturated: true}, {Name: "reviewer-2", Index: 2}},
			backlog: 5, cycles: 2, want: ActionBlocked, reason: GuardSaturated},
		{name: "provider budget latch blocks", reviewers: reviewers(2), backlog: 5, cycles: 2, want: ActionBlocked, reason: GuardProviderBudget,
			mutate: func(o *Observation) { o.ProviderBudgetExceeded = true }},
		{name: "low provider headroom blocks", reviewers: reviewers(2), backlog: 5, cycles: 2, want: ActionBlocked, reason: GuardProviderHeadroom,
			mutate: func(o *Observation) { o.ProviderHeadroomPct = 5 }},
		{name: "max parallel reviews blocks", reviewers: reviewers(2), backlog: 5, cycles: 2, want: ActionBlocked, reason: GuardMaxParallelReviews,
			mutate: func(o *Observation) { o.MaxParallelReviews = 2 }},
		{name: "old waiting PR scales up below ratio", reviewers: reviewers(2), backlog: 3, cycles: 13, want: ActionScaleUp,
			mutate: func(o *Observation) { o.DwellThreshold = 10 * time.Minute }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := New(testCfg(), "reviewer")
			d := drive(c, 0, tc.cycles, tc.reviewers, tc.backlog, tc.mutate)
			if d.Action != tc.want {
				t.Fatalf("action = %s (%s), want %s", d.Action, d.Reason, tc.want)
			}
			if tc.reason != "" && d.Reason != tc.reason {
				t.Fatalf("reason = %q, want %q", d.Reason, tc.reason)
			}
			if tc.want == ActionScaleUp && d.To != len(tc.reviewers)+1 {
				t.Fatalf("to = %d, want %d", d.To, len(tc.reviewers)+1)
			}
		})
	}
}

func TestBoostToMaxRespectsGuards(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Observation)
		reason string
	}{
		{"cpu", func(o *Observation) { o.Resources = Resources{Known: true, CPULimit: 8, CPUUsed: 7.5} }, GuardCPU},
		{"memory", func(o *Observation) {
			o.Resources = Resources{Known: true, CPULimit: 8, MemLimitSet: true, MemLimitMB: 4096, MemUsedMB: 3000}
		}, GuardMemory},
		{"saturated", func(o *Observation) { o.Reviewers[0].Saturated = true }, GuardSaturated},
		{"budget", func(o *Observation) { o.ProviderBudgetExceeded = true }, GuardProviderBudget},
		{"headroom", func(o *Observation) { o.ProviderHeadroomPct = 5 }, GuardProviderHeadroom},
		{"parallel", func(o *Observation) { o.MaxParallelReviews = 1 }, GuardMaxParallelReviews},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := New(testCfg(), "reviewer")
			o := obsAt(0, reviewers(1), 0)
			o.BoostToMax = true
			tc.mutate(&o)
			if d := c.Observe(o); d.Action != ActionBlocked || d.Reason != tc.reason {
				t.Fatalf("decision = %+v, want blocked by %s", d, tc.reason)
			}
		})
	}
}

func TestBoostToMaxAndReturnToAutoscaling(t *testing.T) {
	c := New(testCfg(), "reviewer")
	boost := func(o *Observation) { o.BoostToMax = true }
	if d := drive(c, 0, 1, reviewers(1), 0, boost); d.Action != ActionScaleUp || d.To != 2 {
		t.Fatalf("first scale: %+v", d)
	}
	if d := drive(c, 1, 1, reviewers(2), 0, boost); d.Action != ActionBlocked || d.Reason != GuardCooldown {
		t.Fatalf("cooldown: %+v", d)
	}
	if d := drive(c, 5, 1, reviewers(2), 0, boost); d.Action != ActionScaleUp || d.To != 3 {
		t.Fatalf("second scale: %+v", d)
	}
	if d := drive(c, 10, 5, reviewers(3), 0, boost); d.Action != ActionHold || c.Draining("reviewer-3") {
		t.Fatalf("maximum: %+v", d)
	}
	if d := drive(c, 15, 3, reviewers(3), 0, nil); d.Action != ActionDrain || d.Agent != "reviewer-3" {
		t.Fatalf("after boost: %+v", d)
	}
	if d := drive(c, 18, 1, reviewers(3), 0, boost); d.Action != ActionUndrain || c.Draining("reviewer-3") {
		t.Fatalf("boost undrain: %+v", d)
	}
}

func TestCooldownBlocksSecondScaleUp(t *testing.T) {
	c := New(testCfg(), "reviewer")
	if d := drive(c, 0, 2, reviewers(1), 5, nil); d.Action != ActionScaleUp {
		t.Fatalf("first: %s", d.Action)
	}
	// Two more behind cycles one minute later: wanted, but inside cooldown.
	if d := drive(c, 2, 2, reviewers(2), 9, nil); d.Action != ActionBlocked || d.Reason != GuardCooldown {
		t.Fatalf("second: %s %s", d.Action, d.Reason)
	}
	// After the cooldown the streak is still live, so it scales.
	if d := drive(c, 10, 1, reviewers(2), 9, nil); d.Action != ActionScaleUp {
		t.Fatalf("third: %s %s", d.Action, d.Reason)
	}
}

func TestScaleDownDrainsThenRetiresOnlyWhenIdle(t *testing.T) {
	c := New(testCfg(), "reviewer")
	rs := reviewers(3)
	// Idle for fewer cycles than required: hold.
	if d := drive(c, 10, 2, rs, 0, nil); d.Action != ActionHold {
		t.Fatalf("early: %s", d.Action)
	}
	d := drive(c, 12, 1, rs, 0, nil)
	if d.Action != ActionDrain || d.Agent != "reviewer-3" || d.To != 2 {
		t.Fatalf("drain: %+v", d)
	}
	if !c.Draining("reviewer-3") {
		t.Fatal("reviewer-3 should be draining")
	}
	// Mid-turn: never retired.
	busy := []Reviewer{rs[0], rs[1], {Name: "reviewer-3", Index: 3, Busy: true}}
	for i := 0; i < 4; i++ {
		if d := drive(c, 13+i, 1, busy, 0, nil); d.Action != ActionHold {
			t.Fatalf("busy cycle %d: %s", i, d.Action)
		}
	}
	// Turn ended: retire.
	d = drive(c, 20, 1, rs, 0, nil)
	if d.Action != ActionRetire || d.Agent != "reviewer-3" || d.To != 2 {
		t.Fatalf("retire: %+v", d)
	}
	if c.Draining("reviewer-3") {
		t.Fatal("retired reviewer still draining")
	}
}

func TestNeverDrainsBelowMin(t *testing.T) {
	cfg := testCfg()
	cfg.Min = 2
	c := New(cfg, "reviewer")
	if d := drive(c, 0, 10, reviewers(2), 0, nil); d.Action != ActionHold {
		t.Fatalf("got %s", d.Action)
	}
	if st := c.Status(); st.Target != 2 || st.Current != 2 {
		t.Fatalf("status %+v", st)
	}
}

func TestInFlightWorkIsNotIdle(t *testing.T) {
	c := New(testCfg(), "reviewer")
	d := drive(c, 0, 10, reviewers(2), 0, func(o *Observation) { o.InFlight = 2 })
	if d.Action != ActionHold {
		t.Fatalf("got %s", d.Action)
	}
}

func TestDemandDuringDrainUndrains(t *testing.T) {
	c := New(testCfg(), "reviewer")
	rs := reviewers(2)
	if d := drive(c, 0, 3, rs, 0, nil); d.Action != ActionDrain {
		t.Fatalf("drain: %s", d.Action)
	}
	busy := []Reviewer{rs[0], {Name: "reviewer-2", Index: 2, Busy: true}}
	d := drive(c, 3, 2, busy, 5, nil)
	if d.Action != ActionUndrain || d.Agent != "reviewer-2" {
		t.Fatalf("undrain: %+v", d)
	}
	if c.Draining("reviewer-2") {
		t.Fatal("still draining")
	}
}

func TestOldestWaitAgesAcrossCycles(t *testing.T) {
	c := New(testCfg(), "reviewer")
	drive(c, 0, 5, reviewers(2), 1, nil)
	st := c.Status()
	if st.Backlog != 1 || st.OldestWait != "4m0s" {
		t.Fatalf("status %+v", st)
	}
	// Key leaves the backlog: age resets.
	drive(c, 5, 1, reviewers(2), 0, nil)
	if st := c.Status(); st.OldestWait != "" || st.Backlog != 0 {
		t.Fatalf("status after clear %+v", st)
	}
}

func TestDecisionString(t *testing.T) {
	d := Decision{Action: ActionScaleUp, From: 2, To: 3, Reason: "backlog=7 oldest=41m0s"}
	if got := d.String(); got != "reviewer autoscale: 2→3 reason=backlog=7 oldest=41m0s" {
		t.Fatalf("got %q", got)
	}
}

func TestProberReadsCgroupV2(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(cpuMaxFile, "800000 100000\n")
	write(cpuStatFile, "usage_usec 1000000\nuser_usec 1\n")
	write(memMaxFile, "4294967296\n")
	write(memCurrentFile, "1073741824\n")
	p := NewProberAt(dir)
	r := p.Probe(t0)
	if !r.Known || r.CPULimit != 8 || r.MemLimitMB != 4096 || r.MemUsedMB != 1024 || r.CPUUsed != 0 {
		t.Fatalf("first %+v", r)
	}
	write(cpuStatFile, "usage_usec 61000000\n")
	r = p.Probe(t0.Add(time.Minute))
	if r.CPUUsed != 1 {
		t.Fatalf("cpu used = %v, want 1", r.CPUUsed)
	}
	write(memMaxFile, "max\n")
	r = p.Probe(t0.Add(2 * time.Minute))
	if r.MemLimitSet || r.FreeMemMB() < 1<<40 {
		t.Fatalf("unlimited mem %+v", r)
	}
	if r := NewProberAt(filepath.Join(dir, "missing")).Probe(t0); r.Known {
		t.Fatalf("missing cgroup should be unknown: %+v", r)
	}
}

// writeCgroupFixture writes the named cgroup files into a temp root.
func writeCgroupFixture(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

const (
	fixtureGiB = 1 << 30
	fixtureMiB = 1 << 20
)

// TestProberMemoryIgnoresReclaimablePageCache reproduces the hosted hive's
// shape: memory.current pinned at ~99.5% of memory.max by /data page cache
// while anon (real application memory) is a sixth of the budget. The probe
// must report the non-reclaimable resident set and the autoscale guard must
// let the lane scale up.
func TestProberMemoryIgnoresReclaimablePageCache(t *testing.T) {
	const limit = 40 * fixtureGiB
	dir := writeCgroupFixture(t, map[string]string{
		cpuMaxFile:     "800000 100000\n",
		memMaxFile:     fmt.Sprintf("%d\n", limit),
		memCurrentFile: fmt.Sprintf("%d\n", uint64(limit)-200*fixtureMiB),
		// anon 6.1 GiB; 30 GiB of file cache, nearly all inactive.
		memStatFile: fmt.Sprintf(
			"anon %d\nfile %d\ninactive_file %d\nactive_file %d\nkernel_stack %d\nslab %d\n",
			uint64(6*fixtureGiB+100*fixtureMiB), uint64(30*fixtureGiB),
			uint64(20*fixtureGiB), uint64(9*fixtureGiB),
			uint64(16*fixtureMiB), uint64(200*fixtureMiB),
		),
	})
	res := NewProberAt(dir).Probe(t0)
	if !res.Known || !res.MemLimitSet || res.MemLimitMB != 40*1024 {
		t.Fatalf("budget = %+v", res)
	}
	wantUsed := int((6*fixtureGiB + 100*fixtureMiB + 16*fixtureMiB + 200*fixtureMiB) / fixtureMiB)
	if res.MemUsedMB != wantUsed {
		t.Fatalf("MemUsedMB = %d, want %d (page cache excluded)", res.MemUsedMB, wantUsed)
	}
	if res.FreeMemMB() < 2048 {
		t.Fatalf("free memory = %d MiB, want room for a replica", res.FreeMemMB())
	}
	c := New(testCfg(), "reviewer")
	d := drive(c, 0, 2, reviewers(1), 5, func(o *Observation) { o.Resources = res })
	if d.Action != ActionScaleUp {
		t.Fatalf("page cache must not block scale-up: %+v", d)
	}
}

// TestProberMemoryGuardBlocksOnHighAnon is the mirror case: when the
// non-reclaimable resident set really is near the budget, the guard still
// refuses the scale-up.
func TestProberMemoryGuardBlocksOnHighAnon(t *testing.T) {
	const limit = 40 * fixtureGiB
	dir := writeCgroupFixture(t, map[string]string{
		cpuMaxFile:     "800000 100000\n",
		memMaxFile:     fmt.Sprintf("%d\n", limit),
		memCurrentFile: fmt.Sprintf("%d\n", uint64(39*fixtureGiB)),
		memStatFile:    fmt.Sprintf("anon %d\nfile %d\ninactive_file %d\n", uint64(39*fixtureGiB), uint64(fixtureGiB), 0),
	})
	res := NewProberAt(dir).Probe(t0)
	if res.MemUsedMB != 39*1024 || res.FreeMemMB() >= 2048 {
		t.Fatalf("budget = %+v, want high anon to leave under a replica's worth", res)
	}
	c := New(testCfg(), "reviewer")
	d := drive(c, 0, 2, reviewers(1), 5, func(o *Observation) { o.Resources = res })
	if d.Action != ActionBlocked || d.Reason != GuardMemory {
		t.Fatalf("decision = %+v, want blocked by %s", d, GuardMemory)
	}
}

// TestProberMemoryFallsBackToCurrentWithoutMemoryStat keeps the old reading
// when memory.stat is unavailable.
func TestProberMemoryFallsBackToCurrentWithoutMemoryStat(t *testing.T) {
	dir := writeCgroupFixture(t, map[string]string{
		memMaxFile:     "4294967296\n",
		memCurrentFile: "1073741824\n",
	})
	if res := NewProberAt(dir).Probe(t0); res.MemUsedMB != 1024 {
		t.Fatalf("MemUsedMB = %d, want 1024 from memory.current", res.MemUsedMB)
	}
	// An unparsable anon line is the same as a missing file: fall back.
	dir = writeCgroupFixture(t, map[string]string{
		memMaxFile:     "4294967296\n",
		memCurrentFile: "1073741824\n",
		memStatFile:    "anon notanumber\nslab 2048\n",
	})
	if res := NewProberAt(dir).Probe(t0); res.MemUsedMB != 1024 {
		t.Fatalf("MemUsedMB = %d, want fallback to memory.current", res.MemUsedMB)
	}
}

func TestNilControllerAndProberAreInert(t *testing.T) {
	var c *Controller
	if c.Draining("reviewer") || c.DrainingNames() != nil || c.Status().Enabled {
		t.Fatal("nil controller must report nothing")
	}
	var p *Prober
	if r := p.Probe(t0); r.Known {
		t.Fatalf("nil prober must be unknown: %+v", r)
	}
	if NewProber().root != defaultCgroupRoot {
		t.Fatal("NewProber must read the default cgroup root")
	}
}

func TestReconfigureAndDrainingNamesAndPrune(t *testing.T) {
	c := New(testCfg(), "reviewer")
	rs := reviewers(3)
	if d := drive(c, 0, 3, rs, 0, nil); d.Action != ActionDrain || d.Agent != "reviewer-3" {
		t.Fatalf("drain: %+v", d)
	}
	if got := c.DrainingNames(); len(got) != 1 || got[0] != "reviewer-3" {
		t.Fatalf("draining names = %v", got)
	}
	st := c.Status()
	if st.Draining == nil || st.LastDecision == nil || st.LastDecision.Action != ActionDrain {
		t.Fatalf("status = %+v", st)
	}
	if s := st.LastDecision.String(); s != "reviewer autoscale: 3→2 drain reviewer-3 reason=idle for 3 cycles" {
		t.Fatalf("drain string = %q", s)
	}

	// A new band for the same agent keeps the lane's state, draining set
	// included.
	cfg := testCfg()
	cfg.Max = 2
	if c.Reconfigure(cfg, "reviewer") {
		t.Fatal("the same agent must not be reported as a lane change")
	}
	if st := c.Status(); st.Max != 2 || st.Agent != "reviewer" || len(st.Draining) != 1 || st.LastDecision == nil {
		t.Fatalf("reconfigure not reflected: %+v", st)
	}

	// The draining replica disappears from the roster (an operator removed
	// it); the controller forgets it rather than retiring a ghost.
	if d := drive(c, 3, 1, reviewers(2), 0, nil); d.Action == ActionRetire {
		t.Fatalf("retired a reviewer that is not present: %+v", d)
	}
	if c.Draining("reviewer-3") {
		t.Fatal("absent reviewer should be pruned from draining")
	}
}

func TestDecisionStringVariants(t *testing.T) {
	cases := map[Decision]string{
		{Action: ActionHold, From: 2, Reason: "idle"}:                               "reviewer autoscale: hold at 2 reason=idle",
		{Action: ActionBlocked, From: 2, To: 3, Reason: GuardCPU}:                   "reviewer autoscale: 2→3 blocked by cpu",
		{Action: ActionRetire, From: 3, To: 2, Agent: "reviewer-3", Reason: "idle"}: "reviewer autoscale: 3→2 retire reviewer-3 reason=idle",
		{Action: ActionScaleUp, From: 2, To: 3, Reason: "backlog=7"}:                "reviewer autoscale: 2→3 reason=backlog=7",
	}
	for d, want := range cases {
		if got := d.String(); got != want {
			t.Errorf("%+v => %q, want %q", d, got, want)
		}
	}
}

func TestProberToleratesMalformedCgroupFiles(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// "max" quota, unparsable stat, bad memory values: nothing known, nothing crashes.
	write(cpuMaxFile, "max 100000\n")
	write(cpuStatFile, "usage_usec notanumber\n")
	write(memMaxFile, "lots\n")
	write(memCurrentFile, "many\n")
	if r := NewProberAt(dir).Probe(t0); r.Known || r.CPUUsed != 0 || r.MemUsedMB != 0 {
		t.Fatalf("malformed cgroup should be unknown: %+v", r)
	}
	write(cpuMaxFile, "abc 100000\n")
	write(cpuStatFile, "nr_periods 5\n")
	if r := NewProberAt(dir).Probe(t0); r.Known {
		t.Fatalf("unparsable quota should be unknown: %+v", r)
	}
	write(cpuMaxFile, "100000 0\n")
	if r := NewProberAt(dir).Probe(t0); r.Known {
		t.Fatalf("zero period should be unknown: %+v", r)
	}
	write(cpuMaxFile, "400000\n")
	if r := NewProberAt(dir).Probe(t0); r.Known {
		t.Fatalf("single field should be unknown: %+v", r)
	}
	// A usage counter that goes backwards clamps to zero rather than going negative.
	write(cpuMaxFile, "400000 100000\n")
	write(cpuStatFile, "usage_usec 5000000\n")
	p := NewProberAt(dir)
	p.Probe(t0)
	write(cpuStatFile, "usage_usec 1000000\n")
	if r := p.Probe(t0.Add(time.Second)); r.CPUUsed != 0 || r.CPULimit != 4 {
		t.Fatalf("backwards counter: %+v", r)
	}
	if r := p.Probe(t0.Add(time.Second)); r.CPUUsed != 0 {
		t.Fatalf("zero wall time must not divide: %+v", r)
	}
}

// A different agent is a different lane: nothing the controller remembered
// about the old lane's reviewers may steer the new one.
func TestReconfigureToAnotherAgentStartsTheLaneClean(t *testing.T) {
	c := New(testCfg(), "adjudicator")
	one := []Reviewer{{Name: "adjudicator", Index: 1}}
	two := []Reviewer{{Name: "adjudicator", Index: 1}, {Name: "adjudicator-2", Index: 2}}
	if d := drive(c, 0, 2, one, 5, nil); d.Action != ActionScaleUp || d.To != 2 {
		t.Fatalf("old lane scale-up: %+v", d)
	}
	// One more cycle behind: a streak of 1, with the cooldown running.
	if d := drive(c, 2, 1, two, 5, nil); d.Action != ActionHold {
		t.Fatalf("old lane third cycle: %+v", d)
	}
	if st := c.Status(); st.UpStreak != 1 || st.LastDecision == nil || st.Current != 2 {
		t.Fatalf("old lane status: %+v", st)
	}
	if c.Agent() != "adjudicator" {
		t.Fatalf("agent = %q", c.Agent())
	}

	if !c.Reconfigure(testCfg(), "reviewer") {
		t.Fatal("a different agent must be reported as a lane change")
	}
	st := c.Status()
	if st.Agent != "reviewer" || st.UpStreak != 0 || st.DownStreak != 0 || st.LastDecision != nil || st.Current != 0 || st.Target != 0 || st.Draining != nil {
		t.Fatalf("new lane did not start clean: %+v", st)
	}
	// The waits are the PRs', not the lane's: they keep their age.
	if st.Backlog != 5 || st.OldestWait == "" {
		t.Fatalf("backlog ages lost: %+v", st)
	}
	// The old lane acted two minutes ago and the cooldown is five. The new
	// lane owes it nothing: behind for scale_up_cycles, it scales.
	newLane := []Reviewer{{Name: "reviewer", Index: 1}}
	if d := drive(c, 3, 2, newLane, 5, nil); d.Action != ActionScaleUp || d.From != 1 || d.To != 2 {
		t.Fatalf("new lane scale-up: %+v", d)
	}

	// A replica the old lane was draining is not carried over either.
	c = New(testCfg(), "adjudicator")
	if d := drive(c, 0, 3, two, 0, nil); d.Action != ActionDrain || d.Agent != "adjudicator-2" {
		t.Fatalf("old lane drain: %+v", d)
	}
	c.Reconfigure(testCfg(), "reviewer")
	if c.Draining("adjudicator-2") || c.DrainingNames() != nil {
		t.Fatalf("old lane's draining replica carried over: %v", c.DrainingNames())
	}
	var nilCtrl *Controller
	if nilCtrl.Agent() != "" {
		t.Fatal("nil controller has no agent")
	}
}

func scannerBand() config.ScannerAutoscaleConfig {
	return config.ScannerAutoscaleConfig{
		Enabled:                 true,
		Min:                     1,
		Max:                     3,
		TargetBacklogPerScanner: 2,
		ScaleUpCycles:           2,
		ScaleDownCycles:         3,
		Cooldown:                "5m",
	}
}

func scanReplicas(n int) []Reviewer {
	out := make([]Reviewer, 0, n)
	for i := 1; i <= n; i++ {
		name := "scanner"
		if i > 1 {
			name = "scanner-" + string(rune('0'+i))
		}
		out = append(out, Reviewer{Name: name, Index: i})
	}
	return out
}

func TestScannerLaneScaleUpOnBacklog(t *testing.T) {
	c := NewLane(scannerBand(), Lane{Name: "scanner"}, "scanner")
	d := drive(c, 0, 2, scanReplicas(1), 5, nil)
	if d.Action != ActionScaleUp || d.To != 2 || d.Lane != "scanner" {
		t.Fatalf("decision = %+v", d)
	}
	if got := d.String(); got != "scanner autoscale: 1→2 reason=backlog=5 oldest=1m0s" {
		t.Fatalf("string = %q", got)
	}
}

func TestScannerLaneScaleDownDrainsOnIdle(t *testing.T) {
	c := NewLane(scannerBand(), Lane{Name: "scanner"}, "scanner")
	d := drive(c, 0, 3, scanReplicas(2), 0, nil)
	if d.Action != ActionDrain || d.Agent != "scanner-2" || d.To != 1 {
		t.Fatalf("drain = %+v", d)
	}
	st := c.Status()
	if !st.Enabled || st.Agent != "scanner" || st.Current != 2 || st.Target != 1 {
		t.Fatalf("status = %+v", st)
	}
}

func TestScannerLaneGuards(t *testing.T) {
	cases := []struct {
		name   string
		obs    Observation
		cycles int
		rs     []Reviewer
		want   string
	}{
		{name: "at max", rs: scanReplicas(3), cycles: 2, want: GuardAtMax},
		{name: "cpu", rs: scanReplicas(1), cycles: 2, want: GuardCPU,
			obs: Observation{Resources: Resources{Known: true, CPULimit: 2, CPUUsed: 1.5}}},
		{name: "memory", rs: scanReplicas(1), cycles: 2, want: GuardMemory,
			obs: Observation{Resources: Resources{Known: true, CPULimit: 8, MemLimitSet: true, MemLimitMB: 2048, MemUsedMB: 1500}}},
		{name: "saturated", rs: []Reviewer{{Name: "scanner", Index: 1, Saturated: true}}, cycles: 2, want: GuardSaturated},
		{name: "provider budget", rs: scanReplicas(1), cycles: 2, want: GuardProviderBudget,
			obs: Observation{ProviderBudgetExceeded: true}},
		{name: "provider headroom", rs: scanReplicas(1), cycles: 2, want: GuardProviderHeadroom,
			obs: Observation{ProviderHeadroomPct: 5}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := NewLane(scannerBand(), Lane{Name: "scanner"}, "scanner")
			var d Decision
			for i := 0; i < tc.cycles; i++ {
				o := Observation{Now: t0.Add(time.Duration(i) * time.Minute), Reviewers: tc.rs, WaitingKeys: keys(9), ProviderHeadroomPct: -1}
				if tc.obs.Resources != (Resources{}) {
					o.Resources = tc.obs.Resources
				}
				o.ProviderBudgetExceeded = tc.obs.ProviderBudgetExceeded
				if tc.obs.ProviderHeadroomPct != 0 {
					o.ProviderHeadroomPct = tc.obs.ProviderHeadroomPct
				}
				d = c.Observe(o)
			}
			if d.Action != ActionBlocked || d.Reason != tc.want {
				t.Fatalf("decision = %+v, want blocked by %s", d, tc.want)
			}
			if got, want := d.String(), fmt.Sprintf("scanner autoscale: %d→%d blocked by %s", len(tc.rs), len(tc.rs)+1, tc.want); got != want {
				t.Fatalf("string = %q, want %q", got, want)
			}
		})
	}
}

// TestReviewerLaneUnchangedWithScannerLaneConfigured pins that generalising
// the controller left the reviewer lane byte-identical: an independent
// scanner controller in the same process changes neither the reviewer
// decision nor its log text.
func TestReviewerLaneUnchangedWithScannerLaneConfigured(t *testing.T) {
	reviewer := New(testCfg(), "reviewer")
	scanner := NewLane(scannerBand(), Lane{Name: "scanner"}, "scanner")
	d := drive(reviewer, 0, 2, reviewers(1), 5, nil)
	_ = scanner.Observe(Observation{Now: t0, Reviewers: scanReplicas(1), WaitingKeys: keys(5), ProviderHeadroomPct: -1})
	if d.Action != ActionScaleUp || d.Lane != "reviewer" {
		t.Fatalf("reviewer decision = %+v", d)
	}
	if got := d.String(); got != "reviewer autoscale: 1→2 reason=backlog=5 oldest=1m0s" {
		t.Fatalf("reviewer string = %q", got)
	}
	if st := reviewer.Status(); st.Agent != "reviewer" || st.Current != 1 {
		t.Fatalf("reviewer status = %+v", st)
	}
}

func TestLoweredMaxDrainsSurplusDespiteBacklog(t *testing.T) {
	c := New(testCfg(), "reviewer")
	rs := reviewers(3)
	drive(c, 0, 1, rs, 1, nil)
	lowered := testCfg()
	lowered.Max = 1
	c.Reconfigure(lowered, "reviewer")
	d := drive(c, 10, 1, rs, 1, nil)
	if d.Action != ActionDrain || d.Agent != "reviewer-3" || d.Reason != "above max 1" {
		t.Fatalf("first drain: %+v", d)
	}
	d = drive(c, 11, 1, rs, 1, nil)
	if d.Action != ActionRetire || d.Agent != "reviewer-3" {
		t.Fatalf("retire: %+v", d)
	}
	// Cooldown holds the next drain until it elapses.
	d = drive(c, 12, 1, rs[:2], 1, nil)
	if d.Action != ActionHold {
		t.Fatalf("cooldown: %+v", d)
	}
	d = drive(c, 20, 1, rs[:2], 1, nil)
	if d.Action != ActionDrain || d.Agent != "reviewer-2" {
		t.Fatalf("second drain: %+v", d)
	}
}

func TestNoUndrainWhileServingAtOrAboveMax(t *testing.T) {
	c := New(testCfg(), "reviewer")
	rs := reviewers(3)
	drive(c, 0, 1, rs, 1, nil)
	lowered := testCfg()
	lowered.Max = 1
	c.Reconfigure(lowered, "reviewer")
	if d := drive(c, 10, 1, rs, 1, nil); d.Action != ActionDrain {
		t.Fatalf("drain: %+v", d)
	}
	// Boost must not revive the drained replica while serving (2) > max (1).
	d := drive(c, 11, 1, rs, 1, func(o *Observation) { o.BoostToMax = true })
	if d.Action == ActionUndrain {
		t.Fatalf("boost undrained above max: %+v", d)
	}
	// Behind must not either.
	d = drive(c, 12, 5, rs, 50, nil)
	if d.Action == ActionUndrain {
		t.Fatalf("behind undrained above max: %+v", d)
	}
}

func TestScaleDownWithSmallBacklogWhenNotBehind(t *testing.T) {
	c := New(testCfg(), "reviewer")
	// backlog 2 <= target 2 * (3-1): the other replicas can hold it.
	d := drive(c, 0, 3, reviewers(3), 2, nil)
	if d.Action != ActionDrain || d.Agent != "reviewer-3" {
		t.Fatalf("drain: %+v", d)
	}
}

func TestNoScaleDownWhenBacklogExceedsRemainingCapacity(t *testing.T) {
	c := New(testCfg(), "reviewer")
	// backlog 5 > 2 * (3-1) but not behind (<= 2*3): hold.
	if d := drive(c, 0, 10, reviewers(3), 5, nil); d.Action != ActionHold {
		t.Fatalf("got %+v", d)
	}
}

func TestScaleDownWhileWaitingPRUnderDwell(t *testing.T) {
	c := New(testCfg(), "reviewer")
	set := func(o *Observation) { o.DwellThreshold = 10 * time.Minute }
	// backlog 1 fits one fewer replica and has waited well under the dwell:
	// the lane is not behind, so a steady trickle must still drain.
	d := drive(c, 0, 3, reviewers(2), 1, set)
	if d.Action != ActionDrain || d.Agent != "reviewer-2" {
		t.Fatalf("drain: %+v", d)
	}
}
