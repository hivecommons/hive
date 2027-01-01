package autobalance

import (
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestSayFlow(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*FlowReadings, *FlowTargets)
		about  string
		line   string
	}{
		"nothing to do": {func(r *FlowReadings, _ *FlowTargets) { r.Stages.Person = 0 }, FlowSayOnTarget, "On target. Nothing needs you."},
		"a few wait":    {func(*FlowReadings, *FlowTargets) {}, FlowSayOnTarget, "On target. 3 items wait for you."},
		"over target":   {func(r *FlowReadings, _ *FlowTargets) { r.MergedLastHour = 31 }, FlowSayOver, "More than the target: 31 merged in the last hour. Nothing needs doing."},
		"base branch":   {func(r *FlowReadings, _ *FlowTargets) { r.BaseRed = true }, FlowSayBase, ""},
		// The likely cause is named when the hive knows it, and left out
		// where it does not (hivecommons/hive#28743).
		"base branch, cause known": {func(r *FlowReadings, _ *FlowTargets) {
			r.BaseRed = true
			r.BaseRedDetail = &FlowBaseRed{Repo: "acme/console", Checks: []string{"build"}, Suspect: "#123", SuspectURL: "https://github.test/acme/console/pull/123"}
		}, FlowSayBase, "The base branch is failing its checks, so nothing can merge until that is fixed. Probably #123."},
		"budget used up": {func(r *FlowReadings, _ *FlowTargets) {
			r.Budget = &FlowBudget{Remaining: 12, Limit: 5000, ResetAt: timePtr(flowNow.Add(42 * time.Minute)), Critical: true}
		}, FlowSayBudget, "The hive has used up its requests to the forge. It goes on at 15:42Z."},
		"budget, no reset known": {func(r *FlowReadings, _ *FlowTargets) { r.Budget = &FlowBudget{Critical: true} }, FlowSayBudget, "The hive has used up its requests to the forge."},
		"budget, nothing left": {func(r *FlowReadings, _ *FlowTargets) {
			r.Budget = &FlowBudget{Limit: 5000, ResetAt: timePtr(flowNow.Add(time.Hour))}
		}, FlowSayBudget, "The hive has used up its requests to the forge. It goes on at 16:00Z."},
		"budget, conserve": {func(r *FlowReadings, _ *FlowTargets) {
			r.Budget = &FlowBudget{Remaining: 700, Limit: 5000, ResetAt: timePtr(flowNow.Add(time.Hour))}
		}, FlowSayOnTarget, ""},
		"budget, normal": {func(r *FlowReadings, _ *FlowTargets) {
			r.Budget = &FlowBudget{Remaining: 4900, Limit: 5000, ResetAt: timePtr(flowNow.Add(time.Hour))}
		}, FlowSayOnTarget, ""},
		"budget, reset passed": {func(r *FlowReadings, _ *FlowTargets) {
			r.Budget = &FlowBudget{Limit: 5000, ResetAt: timePtr(flowNow.Add(-time.Minute)), Critical: true}
		}, FlowSayOnTarget, ""},
		"restart":           {func(r *FlowReadings, _ *FlowTargets) { r.StartedAt = flowNow }, FlowSaySettling, ""},
		"not read yet":      {func(r *FlowReadings, _ *FlowTargets) { r.Stale = true }, FlowSaySettling, ""},
		"upgrade under way": {func(r *FlowReadings, _ *FlowTargets) { r.Upgrading = true }, FlowSayUpgrade, "An upgrade of the hive is being applied. It restarts when it lands, and the numbers settle within 20 minutes."},
		"rule off":          {func(r *FlowReadings, _ *FlowTargets) { r.NoHealth, r.InWork, r.InWorkHourAgo = true, 0, nil }, FlowSayUncounted, "The one rule is off, so what is in work is not counted."},
		"rule off, board dry": {func(r *FlowReadings, _ *FlowTargets) {
			flowStarved(r)
			r.NoHealth, r.InWork, r.InWorkHourAgo = true, 0, nil
		}, FlowSayUncounted, "The one rule is off, so what is in work is not counted."},
		"many wait":         {func(r *FlowReadings, _ *FlowTargets) { r.Stages.Person = 14 }, FlowSayPerson, "14 items wait for you."},
		"merging":           {func(r *FlowReadings, _ *FlowTargets) { r.MergedLastHour, r.Stages.Merging = 8, 30 }, FlowSayMerging, "Merging is the limit: 30 changes are ready but not merged yet."},
		"review":            {func(r *FlowReadings, _ *FlowTargets) { r.MergedLastHour = 8 }, FlowSayReview, "Review is the limit: 20 changes are in review."},
		"checks":            {func(r *FlowReadings, _ *FlowTargets) { r.MergedLastHour, r.Stages.CI = 8, 30 }, FlowSayChecks, "Checks are the limit: 30 changes wait for them."},
		"too much":          {func(r *FlowReadings, _ *FlowTargets) { r.InWork = 138 }, FlowSayTooMuch, "Too much in work: 138 items against a limit of 110."},
		"too much, easing":  {func(r *FlowReadings, _ *FlowTargets) { r.InWork, r.InWorkHourAgo = 138, intPtr(150) }, FlowSayTooMuch, "Too much in work: 138 items against a limit of 110. It is coming down."},
		"too much, paused":  {func(r *FlowReadings, _ *FlowTargets) { r.InWork, r.Drain = 138, true }, FlowSayTooMuch, "Too much in work: 138 items against a limit of 110. Producers are paused."},
		"too much, changed": {func(r *FlowReadings, _ *FlowTargets) { r.InWork, r.LastChange = 138, flowNow.Add(-time.Minute) }, FlowSayTooMuch, "Too much in work: 138 items against a limit of 110. How often producers run changed in the last hour, so wait for the effect."},
		"too much, changed, long wait": {func(r *FlowReadings, _ *FlowTargets) {
			r.InWork, r.LastChange, r.Cooldown = 138, flowNow.Add(-90*time.Minute), 2*time.Hour
		}, FlowSayTooMuch, "Too much in work: 138 items against a limit of 110. How often producers run changed in the last 2 hours, so wait for the effect."},
		"too little":            {func(r *FlowReadings, _ *FlowTargets) { flowStarved(r) }, FlowSayTooLittle, "Too little in work: 30 items."},
		"under, workers busy":   {func(r *FlowReadings, _ *FlowTargets) { r.MergedLastHour, r.Stages.Working = 8, 40 }, FlowSayUnder, "Under target: 8 merged in the last hour, the target is at least 20."},
		"no targets whatsoever": {func(r *FlowReadings, t *FlowTargets) { *t, r.Stages.Person = FlowTargets{}, 0 }, FlowSayOnTarget, ""},
	} {
		r, targets := flowBase()
		c.change(&r, &targets)
		if got := SayFlow(r, targets, true); got.About != c.about || c.line != "" && got.Line != c.line {
			t.Errorf("%s: %+v, want %s %q", name, got, c.about, c.line)
		}
		off := SayFlow(r, targets, false)
		if off.About != c.about || strings.Contains(off.Line, "Suggest") {
			t.Errorf("%s, off: %+v, want the same subject and no suggestion", name, off)
		}
	}
}

// With every problem at once the sentence names the first, and as each is
// solved, the next.
func TestSayFlowOrder(t *testing.T) {
	r, targets := flowBase()
	r.BaseRed, r.StartedAt, r.Stages.Person, r.InWork, r.MergedLastHour = true, flowNow, 40, 200, 8
	r.Upgrading = true
	r.Stages.Merging, r.Stages.Review, r.Stages.CI = 39, 38, 37
	r.Budget = &FlowBudget{Remaining: 0, Limit: 5000, ResetAt: timePtr(flowNow.Add(30 * time.Minute)), Critical: true}
	for _, step := range []struct {
		about string
		solve func()
	}{
		{FlowSayBase, func() { r.BaseRed = false }},
		{FlowSayBudget, func() { r.Budget = nil }},
		{FlowSaySettling, func() { r.StartedAt = flowNow.Add(-time.Hour) }},
		{FlowSayUpgrade, func() { r.Upgrading = false }},
		{FlowSayPerson, func() { r.Stages.Person = 0 }},
		{FlowSayMerging, func() { r.Stages.Merging = 0 }},
		{FlowSayReview, func() { r.Stages.Review = 0 }},
		{FlowSayChecks, func() { r.Stages.CI, r.MergedLastHour = 0, 25 }},
		{FlowSayTooMuch, func() { r.InWork = 80 }},
		{FlowSayOnTarget, func() {}},
	} {
		got := SayFlow(r, targets, true)
		if got.About != step.about {
			t.Fatalf("sentence is about %s (%q), want %s", got.About, got.Line, step.about)
		}
		for _, word := range []string{"cadence", "lane", "ACMM", "governor", "bucket", "GitHub", "pull request"} {
			if strings.Contains(got.Line, word) {
				t.Errorf("%q uses the word %s", got.Line, word)
			}
		}
		step.solve()
	}
}

// Every sentence says where it is from, with its numbers.
func TestSayFlowHasASource(t *testing.T) {
	code, err := os.ReadFile("flow_say.go")
	if err != nil {
		t.Fatal(err)
	}
	r, targets := flowBase()
	subjects := regexp.MustCompile(`(?m)^\tFlowSay\w+\s+= "([^"]+)"`).FindAllStringSubmatch(string(code), -1)
	if len(subjects) < 11 {
		t.Fatalf("read %d subjects of the sentence", len(subjects))
	}
	for _, m := range subjects {
		if flowSource(m[1], r, targets) == "" {
			t.Errorf("a sentence about %q has no source", m[1])
		}
	}
	r.InWork, r.InWorkHourAgo = 138, intPtr(120)
	got := SayFlow(r, targets, true)
	for _, want := range []string{"138 rows", "from the activity monitor", "The limit is 110", "An hour ago it was 120"} {
		if !strings.Contains(got.Source, want) {
			t.Errorf("source of %q = %q, want it to say %q", got.Line, got.Source, want)
		}
	}
}

// A base-red sentence with a named cause says where the cause came from
// (hivecommons/hive#28743); the plain one says only where the red is from.
func TestSayFlowBaseRedSource(t *testing.T) {
	r, targets := flowBase()
	r.BaseRed = true
	got := SayFlow(r, targets, true)
	if got.Line != "The base branch is failing its checks, so nothing can merge until that is fixed." {
		t.Fatalf("without a cause: %q", got.Line)
	}
	if strings.Contains(got.Source, "likely cause") {
		t.Errorf("no cause known, but the source says where it is from: %q", got.Source)
	}
	r.BaseRedDetail = &FlowBaseRed{Repo: "acme/console", Suspect: "#123"}
	got = SayFlow(r, targets, true)
	if !strings.Contains(got.Source, "likely cause") || !strings.Contains(got.Source, "the forge's own record of the commit") {
		t.Errorf("source of %q = %q, want it to say where the likely cause is from", got.Line, got.Source)
	}
	// A fix under way is the panel's Details to say, not the sentence's.
	r.BaseRedDetail.Fix = &FlowBaseRedFix{Issue: 77, PR: 124}
	if got = SayFlow(r, targets, true); strings.Contains(got.Line, "#77") || strings.Contains(got.Line, "#124") {
		t.Errorf("the sentence names the fix under way: %q", got.Line)
	}
}

// UnderWay is the panel's rule for hiding the Start a fix button
// (hivecommons/hive#28743): a fix is under way when either half of it
// stands, the tracker the hive filed or the pull request that fixes main.
func TestFlowBaseRedFixUnderWay(t *testing.T) {
	var none *FlowBaseRedFix
	for name, c := range map[string]struct {
		fix  *FlowBaseRedFix
		want bool
	}{
		"nothing known": {none, false},
		"nothing filed": {&FlowBaseRedFix{}, false},
		"tracker filed": {&FlowBaseRedFix{Issue: 77}, true},
		"fix pr opened": {&FlowBaseRedFix{PR: 124}, true},
		"both halves":   {&FlowBaseRedFix{Issue: 77, PR: 124}, true},
	} {
		if got := c.fix.UnderWay(); got != c.want {
			t.Errorf("%s: UnderWay() = %v, want %v", name, got, c.want)
		}
	}
}

// The sentence says how long the stage it names takes, and where that is from
// (hivecommons/hive#28911). Without a measurement it says nothing about it.
func TestSayFlowTimesTheLimit(t *testing.T) {
	times := map[string]FlowTime{}
	for limit, minutes := range map[string]float64{FlowLimitCI: 40, FlowLimitReview: 90, FlowLimitMerge: 5} {
		times[limit] = FlowTime{Minutes: minutes, Samples: 36, WindowHours: 24, Record: flowStageRecord}
	}
	wait := &FlowWait{Repo: "acme/console", Minutes: 12, Jobs: 840, WindowHours: 168, Record: "Buzzsaw"}
	for name, c := range map[string]struct {
		busy   func(*FlowStages)
		line   string
		source string
	}{
		"checks":  {func(s *FlowStages) { s.CI = 32 }, "Checks are the limit: 32 changes wait for them, about 40 minutes each. A job in acme/console waits about 12 minutes for a runner.", "40 minutes in checks, median of 36 stays in the last 24 hours, from the hive's flow record. A job's wait: median of 840 jobs in acme/console over 7 days, from Buzzsaw."},
		"review":  {func(s *FlowStages) { s.Review = 21 }, "Review is the limit: 21 changes are in review, about 2 hours each.", "2 hours in review, median of 36 stays"},
		"merging": {func(s *FlowStages) { s.Merging = 34 }, "Merging is the limit: 34 changes are ready but not merged yet, about 5 minutes each.", "5 minutes in merging, median"},
	} {
		r, want := flowBase()
		r.MergedLastHour, r.Times, r.RunnerWait = 8, times, wait
		c.busy(&r.Stages)
		if got := SayFlow(r, want, true); got.Line != c.line || !strings.Contains(got.Source, c.source) {
			t.Errorf("%s: %q from %q", name, got.Line, got.Source)
		}
		r.Times, r.RunnerWait = nil, nil
		if got := SayFlow(r, want, true); strings.Contains(got.Line, "each") || strings.Contains(got.Line, "runner") || strings.Contains(got.Source, "median") {
			t.Errorf("%s, not measured: %q from %q", name, got.Line, got.Source)
		}
	}
}

// Where Buzzsaw reports the split of a change's time in checks, the sentence
// says it in place of a job's wait, both numbers off the same changes; and
// never says a change's time is waiting without the field for it
// (hivecommons/hive#28911, hivecommons/buzzsaw#561).
func TestSayFlowChecksSplit(t *testing.T) {
	r, want := flowBase()
	r.MergedLastHour, r.Stages.CI = 8, 32
	r.Times = map[string]FlowTime{FlowLimitCI: {Minutes: 40, Samples: 36, WindowHours: 24, Record: flowStageRecord}}
	r.RunnerWait = &FlowWait{Repo: "acme/console", Minutes: 12, Jobs: 840, WindowHours: 168, Record: "Buzzsaw"}
	r.CISplit = &FlowCISplit{Repo: "acme/console", WallMinutes: 34, WaitingMinutes: 25, RunningMinutes: 9, Changes: 212, WindowHours: 168, Record: "Buzzsaw"}
	said := SayFlow(r, want, true)
	if want := "Checks are the limit: 32 changes wait for them, about 40 minutes each. In acme/console a change spends about 34 minutes in checks, about 25 minutes of it waiting for a runner."; said.Line != want {
		t.Errorf("line %q", said.Line)
	}
	if want := " The split of checks: 25 minutes waiting for a runner and 9 minutes running, of 34 in checks, medians of 212 changes in acme/console over 7 days, from Buzzsaw. Waiting and running need not sum to the whole."; !strings.Contains(said.Source, want) {
		t.Errorf("source %q", said.Source)
	}
	// Without the split the sentence keeps to a job's wait, and says nothing
	// about how a change's time divides.
	r.CISplit = nil
	if said := SayFlow(r, want, true); !strings.Contains(said.Line, "A job in acme/console waits about 12 minutes for a runner.") || strings.Contains(said.Line, "of it waiting") || strings.Contains(said.Source, "The split of checks") {
		t.Errorf("no split: %q from %q", said.Line, said.Source)
	}
}
