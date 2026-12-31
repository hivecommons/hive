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
		"many wait":             {func(r *FlowReadings, _ *FlowTargets) { r.Stages.Person = 14 }, FlowSayPerson, "14 items wait for you."},
		"merging":               {func(r *FlowReadings, _ *FlowTargets) { r.MergedLastHour, r.Stages.Merging = 8, 30 }, FlowSayMerging, "Merging is the limit: 30 changes are ready but not merged yet."},
		"review":                {func(r *FlowReadings, _ *FlowTargets) { r.MergedLastHour = 8 }, FlowSayReview, "Review is the limit: 20 changes are in review."},
		"checks":                {func(r *FlowReadings, _ *FlowTargets) { r.MergedLastHour, r.Stages.CI = 8, 30 }, FlowSayChecks, "Checks are the limit: 30 changes wait for them."},
		"too much":              {func(r *FlowReadings, _ *FlowTargets) { r.InWork = 138 }, FlowSayTooMuch, "Too much in work: 138 items against a limit of 110. Suggest running producers less often."},
		"too much, easing":      {func(r *FlowReadings, _ *FlowTargets) { r.InWork, r.InWorkHourAgo = 138, intPtr(150) }, FlowSayTooMuch, "Too much in work: 138 items against a limit of 110. It is coming down."},
		"too much, paused":      {func(r *FlowReadings, _ *FlowTargets) { r.InWork, r.Drain = 138, true }, FlowSayTooMuch, "Too much in work: 138 items against a limit of 110. Producers are paused."},
		"too much, changed":     {func(r *FlowReadings, _ *FlowTargets) { r.InWork, r.LastChange = 138, flowNow.Add(-time.Minute) }, FlowSayTooMuch, "Too much in work: 138 items against a limit of 110. How often producers run changed less than an hour ago, so wait for the effect."},
		"too little":            {func(r *FlowReadings, _ *FlowTargets) { flowStarved(r) }, FlowSayTooLittle, "Too little in work: 30 items. Suggest running producers more often."},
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

// The sentence says the measured time of the stage it names as the limit,
// and a job's wait for a runner beside the checks, as what it is — never
// read as part of the stage's own time (hivecommons/hive#28911). Without a
// measurement the sentence reads exactly as before.
func TestSayFlowNamesTheMeasuredTime(t *testing.T) {
	median, wait := 40.0, 12.0
	r, targets := flowBase()
	r.MergedLastHour, r.Stages.CI = 8, 30
	r.StageTimes = map[string]FlowStageTime{"ci": {MedianMinutes: &median, Stays: 57, WaitMinutes: &wait}}
	got := SayFlow(r, targets, true)
	if got.Line != "Checks are the limit: 30 changes wait for them, about 40 minutes each. A job waits about 12 minutes for a runner." {
		t.Errorf("line = %q", got.Line)
	}
	if !strings.Contains(got.Source, "median of 57 stays that ended in the last 24 hours") || !strings.Contains(got.Source, "A job's wait for a runner") {
		t.Errorf("source = %q, want the measure, the sample size and the record for both", got.Source)
	}

	review, reviewTargets := flowBase()
	review.MergedLastHour = 8
	review.StageTimes = map[string]FlowStageTime{"review": {MedianMinutes: &median, Stays: 30}}
	if got := SayFlow(review, reviewTargets, true); got.Line != "Review is the limit: 20 changes are in review, about 40 minutes each." {
		t.Errorf("review line = %q", got.Line)
	}

	merging, mergingTargets := flowBase()
	merging.MergedLastHour, merging.Stages.Merging = 8, 30
	merging.StageTimes = map[string]FlowStageTime{"merging": {MedianMinutes: &median, Stays: 30}}
	if got := SayFlow(merging, mergingTargets, true); got.Line != "Merging is the limit: 30 changes are ready but not merged yet, about 40 minutes each." {
		t.Errorf("merging line = %q", got.Line)
	}

	// The wait is said as what it is, with or without the stage's own time;
	// with no measurement at all the sentence reads as before.
	waitOnly, waitTargets := flowBase()
	waitOnly.MergedLastHour, waitOnly.Stages.CI = 8, 30
	waitOnly.StageTimes = map[string]FlowStageTime{"ci": {WaitMinutes: &wait}}
	if got := SayFlow(waitOnly, waitTargets, true); got.Line != "Checks are the limit: 30 changes wait for them. A job waits about 12 minutes for a runner." {
		t.Errorf("wait-only line = %q", got.Line)
	}
	plain, plainTargets := flowBase()
	plain.MergedLastHour, plain.Stages.CI = 8, 30
	if got := SayFlow(plain, plainTargets, true); got.Line != "Checks are the limit: 30 changes wait for them." {
		t.Errorf("plain line = %q", got.Line)
	}
}
