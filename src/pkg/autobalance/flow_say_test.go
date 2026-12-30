package autobalance

import (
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
		"restart":               {func(r *FlowReadings, _ *FlowTargets) { r.StartedAt = flowNow }, FlowSaySettling, ""},
		"not read yet":          {func(r *FlowReadings, _ *FlowTargets) { r.Stale = true }, FlowSaySettling, ""},
		"upgrade under way":     {func(r *FlowReadings, _ *FlowTargets) { r.Upgrading = true }, FlowSayUpgrade, "An upgrade of the hive is being applied. It restarts when it lands, and the numbers settle within 20 minutes."},
		"many wait":             {func(r *FlowReadings, _ *FlowTargets) { r.Stages.Person = 14 }, FlowSayPerson, "14 items wait for you."},
		"merging":               {func(r *FlowReadings, _ *FlowTargets) { r.MergedLastHour, r.Stages.Merging = 8, 30 }, FlowSayMerging, "Merging is the limit: 30 changes are ready but not merged yet."},
		"review":                {func(r *FlowReadings, _ *FlowTargets) { r.MergedLastHour = 8 }, FlowSayReview, "Review is the limit: 20 changes are in review."},
		"checks":                {func(r *FlowReadings, _ *FlowTargets) { r.MergedLastHour, r.Stages.CI = 8, 30 }, FlowSayChecks, "Checks are the limit: 30 changes wait for them."},
		"too much":              {func(r *FlowReadings, _ *FlowTargets) { r.Open = 138 }, FlowSayTooMuch, "Too much open work: 138 items against a limit of 110. Suggest running producers less often."},
		"too much, easing":      {func(r *FlowReadings, _ *FlowTargets) { r.Open, r.OpenHourAgo = 138, intPtr(150) }, FlowSayTooMuch, "Too much open work: 138 items against a limit of 110. It is coming down."},
		"too much, paused":      {func(r *FlowReadings, _ *FlowTargets) { r.Open, r.Drain = 138, true }, FlowSayTooMuch, "Too much open work: 138 items against a limit of 110. Producers are paused."},
		"too much, changed":     {func(r *FlowReadings, _ *FlowTargets) { r.Open, r.LastChange = 138, flowNow.Add(-time.Minute) }, FlowSayTooMuch, "Too much open work: 138 items against a limit of 110. How often producers run changed less than an hour ago, so wait for the effect."},
		"too little":            {func(r *FlowReadings, _ *FlowTargets) { flowStarved(r) }, FlowSayTooLittle, "Too little open work: 30 items. Suggest running producers more often."},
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
	r.BaseRed, r.StartedAt, r.Stages.Person, r.Open, r.MergedLastHour = true, flowNow, 40, 200, 8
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
		{FlowSayTooMuch, func() { r.Open = 80 }},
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
