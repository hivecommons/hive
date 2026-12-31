package autobalance

import (
	"slices"
	"strings"
	"testing"
	"time"
)

var flowNow = time.Date(2026, 12, 30, 15, 0, 0, 0, time.UTC)

func intPtr(n int) *int              { return &n }
func timePtr(t time.Time) *time.Time { return &t }

// flowBase is a hive inside its targets: 80 in work against 110, 25 merged
// against 20 to 30, up for a day.
func flowBase() (FlowReadings, FlowTargets) {
	return FlowReadings{
		Now: flowNow, StartedAt: flowNow.Add(-24 * time.Hour),
		MergedLastHour: 25, InWork: 80, InWorkHourAgo: intPtr(80), PersonHourAgo: intPtr(3),
		ByProducers: 10, ByPeople: 2,
		Stages: FlowStages{Ready: 10, Working: 15, CI: 8, Review: 20, Merging: 5, Person: 3, Stuck: 1},
		Cadences: []FlowCadence{
			{Agent: "architect", Mode: "busy", Cadence: "pause"},
			{Agent: "guide", Mode: "busy", Cadence: "30m", Every: 30 * time.Minute},
			{Agent: "quality", Mode: "busy", Cadence: "3h", Every: 3 * time.Hour},
			{Agent: "sec-check", Mode: "busy", Cadence: "90m", Every: 90 * time.Minute},
			{Agent: "telemetry", Mode: "busy", Cadence: "8h", Every: 8 * time.Hour},
		},
	}, FlowTargets{MergesMin: 20, MergesMax: 30, InWorkMax: 110, PersonMax: 10}
}

// flowStarved empties the board: rule 9's every condition holds.
func flowStarved(r *FlowReadings) {
	r.InWork, r.InWorkHourAgo, r.MergedLastHour = 30, intPtr(35), 8
	r.Stages = FlowStages{Ready: 2, Working: 6, CI: 4, Review: 5, Merging: 3, Person: 2}
}

func moves(a FlowAdvice) []string {
	var out []string
	for _, c := range a.Changes {
		out = append(out, c.Agent+" "+c.From+">"+c.To)
	}
	return out
}

func TestAdviseFlowRules(t *testing.T) {
	slower := []string{"guide 30m>1h", "quality 3h>4h", "sec-check 90m>2h"}
	faster := []string{"quality 3h>2h", "sec-check 90m>1h", "telemetry 8h>6h"}
	for name, c := range map[string]struct {
		change func(*FlowReadings, *FlowTargets)
		state  string
		moves  []string
		says   string
	}{
		"inside the targets": {func(*FlowReadings, *FlowTargets) {}, FlowSteady, nil, "Within the targets"},

		"restarted 19 minutes ago": {func(r *FlowReadings, _ *FlowTargets) { r.StartedAt = flowNow.Add(-19 * time.Minute); r.InWork = 200 }, FlowHold, nil, "restarted"},
		"restarted 20 minutes ago": {func(r *FlowReadings, _ *FlowTargets) { r.StartedAt = flowNow.Add(-FlowRestartHold) }, FlowSteady, nil, ""},
		"board from before":        {func(r *FlowReadings, _ *FlowTargets) { r.Restoring = true; r.InWork = 200 }, FlowHold, nil, "out of date"},
		"scan incomplete":          {func(r *FlowReadings, _ *FlowTargets) { r.Stale = true; r.InWork = 200 }, FlowHold, nil, "out of date"},
		"upgrade under way":        {func(r *FlowReadings, _ *FlowTargets) { r.Upgrading = true; r.InWork = 200 }, FlowHold, nil, "upgrade"},
		"drain mode":               {func(r *FlowReadings, _ *FlowTargets) { r.Drain = true; flowStarved(r) }, FlowHold, nil, "Drain mode"},
		"base branch red":          {func(r *FlowReadings, _ *FlowTargets) { r.BaseRed = true; flowStarved(r) }, FlowHold, nil, "base branch"},
		"forge budget used up": {func(r *FlowReadings, _ *FlowTargets) {
			r.Budget = &FlowBudget{Remaining: 12, Limit: 5000, ResetAt: timePtr(flowNow.Add(42 * time.Minute)), Critical: true}
			flowStarved(r)
		}, FlowHold, nil, "used up its requests to the forge"},
		"forge budget, conserve": {func(r *FlowReadings, _ *FlowTargets) {
			r.Budget = &FlowBudget{Remaining: 700, Limit: 5000, ResetAt: timePtr(flowNow.Add(time.Hour))}
			flowStarved(r)
		}, FlowFaster, faster, ""},
		"forge budget, reset passed": {func(r *FlowReadings, _ *FlowTargets) {
			r.Budget = &FlowBudget{Limit: 5000, ResetAt: timePtr(flowNow.Add(-time.Minute)), Critical: true}
			flowStarved(r)
		}, FlowFaster, faster, ""},
		"inside the cool-down": {func(r *FlowReadings, _ *FlowTargets) { r.LastChange = flowNow.Add(-59 * time.Minute); r.InWork = 200 }, FlowHold, nil, "last hour"},
		"after the cool-down":  {func(r *FlowReadings, _ *FlowTargets) { r.LastChange = flowNow.Add(-FlowCooldown); r.InWork = 200 }, FlowSlower, slower, "200 items are in work"},

		"rule off": {func(r *FlowReadings, _ *FlowTargets) { r.NoHealth, r.InWork, r.InWorkHourAgo = true, 0, nil }, FlowHold, nil, "not counted"},
		"rule off, board dry": {func(r *FlowReadings, _ *FlowTargets) {
			flowStarved(r)
			r.NoHealth, r.InWork, r.InWorkHourAgo = true, 0, nil
		}, FlowHold, nil, "not counted"},
		"rule off, over target": {func(r *FlowReadings, _ *FlowTargets) { r.NoHealth, r.InWork = true, 200 }, FlowHold, nil, "not counted"},

		"at the in-work ceiling":   {func(r *FlowReadings, _ *FlowTargets) { r.InWork = 110 }, FlowSteady, nil, ""},
		"over the in-work ceiling": {func(r *FlowReadings, _ *FlowTargets) { r.InWork = 111 }, FlowSlower, slower, "at most 110"},
		"over, never sampled":      {func(r *FlowReadings, _ *FlowTargets) { r.InWork, r.InWorkHourAgo = 111, nil }, FlowSlower, slower, ""},
		"over, but coming down":    {func(r *FlowReadings, _ *FlowTargets) { r.InWork, r.InWorkHourAgo = 130, intPtr(140) }, FlowSteady, nil, "coming down"},
		"over, people filed it":    {func(r *FlowReadings, _ *FlowTargets) { r.InWork, r.ByProducers, r.ByPeople = 130, 5, 40 }, FlowSteady, nil, "People opened 40"},
		"over, producers silent":   {func(r *FlowReadings, _ *FlowTargets) { r.InWork, r.ByProducers, r.ByPeople = 130, 0, 0 }, FlowSteady, nil, "opened nothing"},
		"too much waits on people": {func(r *FlowReadings, _ *FlowTargets) { r.Stages.Person = 11 }, FlowSlower, slower, "11 items wait for a person"},
		"waiting, but falling":     {func(r *FlowReadings, _ *FlowTargets) { r.Stages.Person, r.PersonHourAgo = 11, intPtr(14) }, FlowSteady, nil, "It was 14 an hour ago"},
		"waiting has no target":    {func(r *FlowReadings, t *FlowTargets) { r.Stages.Person, t.PersonMax = 50, 0 }, FlowSteady, nil, ""},
		"over, nothing can move": {func(r *FlowReadings, _ *FlowTargets) {
			r.InWork, r.Cadences = 130, []FlowCadence{{Agent: "guide", Cadence: "pause"}, {Agent: "quality", Cadence: "8h", Every: 8 * time.Hour}}
		}, FlowSteady, nil, "No producer can run less often"},
		"over, no one mode": {func(r *FlowReadings, _ *FlowTargets) {
			r.InWork, r.Cadences, r.NoSingleMode = 130, nil, true
		}, FlowSteady, nil, "no single governor mode"},

		"workers run dry":               {func(r *FlowReadings, _ *FlowTargets) { flowStarved(r) }, FlowFaster, faster, "Only 30 items are in work"},
		"dry, but at the floor":         {func(r *FlowReadings, _ *FlowTargets) { flowStarved(r); r.InWork, r.InWorkHourAgo = 49, nil }, FlowSteady, nil, "Under target"},
		"dry, but ready work left":      {func(r *FlowReadings, _ *FlowTargets) { flowStarved(r); r.Stages.Ready = 6 }, FlowSteady, nil, "Under target"},
		"dry, but review is full":       {func(r *FlowReadings, _ *FlowTargets) { flowStarved(r); r.Stages.Review = 14 }, FlowSteady, nil, "Under target"},
		"dry, but the work climbs":      {func(r *FlowReadings, _ *FlowTargets) { flowStarved(r); r.InWorkHourAgo = intPtr(20) }, FlowSteady, nil, "Under target"},
		"dry, but people have a queue":  {func(r *FlowReadings, _ *FlowTargets) { flowStarved(r); r.Stages.Person = 10 }, FlowSteady, nil, "Under target"},
		"dry, but merging at the range": {func(r *FlowReadings, _ *FlowTargets) { flowStarved(r); r.MergedLastHour = 20 }, FlowSteady, nil, "Within"},
		"dry, just below the range":     {func(r *FlowReadings, _ *FlowTargets) { flowStarved(r); r.MergedLastHour = 19 }, FlowFaster, faster, ""},
		"dry, room under a high max": {func(r *FlowReadings, t *FlowTargets) {
			flowStarved(r)
			r.Stages.Review, *t = 25, FlowTargets{MergesMax: 60, InWorkMax: 110}
		}, FlowFaster, faster, ""},
		"dry, only an in-work target": {func(r *FlowReadings, t *FlowTargets) { flowStarved(r); *t = FlowTargets{InWorkMax: 110} }, FlowFaster, faster, ""},
		"dry, no one mode":            {func(r *FlowReadings, _ *FlowTargets) { flowStarved(r); r.Cadences, r.NoSingleMode = nil, true }, FlowSteady, nil, "no single governor mode"},
	} {
		t.Run(name, func(t *testing.T) {
			r, targets := flowBase()
			c.change(&r, &targets)
			got := AdviseFlow(r, targets)
			if got.State != c.state || !slices.Equal(moves(got), c.moves) || !strings.Contains(got.Line, c.says) {
				t.Fatalf("got %s %v %q, want %s %v saying %q", got.State, moves(got), got.Line, c.state, c.moves, c.says)
			}
			for _, change := range got.Changes {
				if change.Reason == "" || change.Mode != "busy" {
					t.Errorf("%+v needs its reason and the mode in force", change)
				}
			}
		})
	}
}

func TestAdviseFlowHoldSaysWhenItEnds(t *testing.T) {
	r, targets := flowBase()
	r.LastChange = flowNow.Add(-10 * time.Minute)
	if got := AdviseFlow(r, targets); got.Until == nil || !got.Until.Equal(flowNow.Add(50*time.Minute)) {
		t.Fatalf("until = %v, want 50 minutes from now", got.Until)
	}
	r.LastChange, r.Drain = time.Time{}, true
	if got := AdviseFlow(r, targets); got.Until != nil {
		t.Fatalf("Drain mode has no known end, got %v", got.Until)
	}
	r.Drain, r.Budget = false, &FlowBudget{Remaining: 0, Limit: 5000, ResetAt: timePtr(flowNow.Add(42 * time.Minute)), Critical: true}
	if got := AdviseFlow(r, targets); got.Until == nil || !got.Until.Equal(flowNow.Add(42*time.Minute)) {
		t.Fatalf("until = %v, want the forge budget's reset", got.Until)
	}
	r.Budget = &FlowBudget{Critical: true}
	if got := AdviseFlow(r, targets); got.Until != nil {
		t.Fatalf("a used-up budget with no known reset has no end either, got %v", got.Until)
	}
}

// One step slower and one step faster undo each other on the ladder, and a
// slower step never lands in the range that asks for a faster one.
func TestFlowLadder(t *testing.T) {
	for i := 0; i+1 < len(flowLadder); i++ {
		up, ok := flowRung(flowLadder[i], true)
		if !ok || up != flowLadder[i+1] {
			t.Fatalf("slower than %s = %s, %v", flowLadder[i], up, ok)
		}
		if down, ok := flowRung(up, false); !ok || down != flowLadder[i] {
			t.Fatalf("faster than %s = %s, %v", up, down, ok)
		}
	}
	for _, c := range []struct {
		every  time.Duration
		slower bool
	}{{0, true}, {0, false}, {30 * time.Minute, false}, {8 * time.Hour, true}, {24 * time.Hour, true}} {
		if to, ok := flowRung(c.every, c.slower); ok {
			t.Errorf("rung from %s (slower %v) = %s, want none", c.every, c.slower, to)
		}
	}
}

func TestFlowLimit(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*FlowReadings)
		stage  string
		line   string
	}{
		"review":           {func(*FlowReadings) {}, FlowLimitReview, "Review: 20 changes are in review."},
		"checks":           {func(r *FlowReadings) { r.Stages.CI = 30 }, FlowLimitCI, "Checks: 30 changes wait for checks."},
		"picking up":       {func(r *FlowReadings) { r.Stages.Ready = 40 }, FlowLimitClaims, "Picking up work: 40 issues wait for a free worker."},
		"workers":          {func(r *FlowReadings) { r.Stages.Working = 40 }, FlowLimitWork, "Workers: 40 items are being worked on."},
		"merging":          {func(r *FlowReadings) { r.Stages.Merging = 40 }, FlowLimitMerge, "Merging: 40 changes wait to merge."},
		"person":           {func(r *FlowReadings) { r.Stages.Person = 40 }, FlowLimitPerson, "A person's answer: 40 items wait for a person."},
		"stuck, alone":     {func(r *FlowReadings) { r.Stages = FlowStages{Stuck: 1} }, FlowLimitStuck, "Stuck work: 1 item is stuck."},
		"a tie goes later": {func(r *FlowReadings) { r.Stages = FlowStages{CI: 7, Review: 7, Merging: 7} }, FlowLimitMerge, ""},
		"production":       {flowStarved, FlowLimitProduction, "Production: 2 issues are ready for a worker."},
		"nothing at all":   {func(r *FlowReadings) { r.Stages, r.InWork = FlowStages{}, 0 }, FlowLimitProduction, ""},
	} {
		r, targets := flowBase()
		c.change(&r)
		if got := AdviseFlow(r, targets).Limit; got == nil || got.Stage != c.stage || c.line != "" && got.Line != c.line {
			t.Errorf("%s: limit = %+v, want %s %q", name, got, c.stage, c.line)
		}
	}
	r, targets := flowBase()
	r.Restoring = true
	if got := AdviseFlow(r, targets).Limit; got != nil {
		t.Errorf("a board not read yet named a limit: %+v", got)
	}
}
