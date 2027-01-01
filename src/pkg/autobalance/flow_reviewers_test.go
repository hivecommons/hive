package autobalance

import (
	"testing"
	"time"
)

// Reviewer capacity under Auto (hivecommons/hive#28692, plan step 3): one
// more reviewer while review is the limit and the lane runs all it may with
// changes waiting, one of Auto's back when none wait, nothing otherwise.
func TestAdviseFlowReviewers(t *testing.T) {
	// flowBase holds the most in Review: review is the limit.
	full := FlowReviewers{Lane: "reviewer", Max: 4, Cap: 5, Running: 4, Waiting: 6}
	for name, c := range map[string]struct {
		readings func(*FlowReadings)
		rv       func(*FlowReviewers)
		want     string // "" for nothing, else From>To
	}{
		"review is the limit and the lane is full":    {nil, nil, "4>5"},
		"the lane still has room":                     {nil, func(rv *FlowReviewers) { rv.Running = 3 }, ""},
		"nothing waits for a reviewer, none added":    {nil, func(rv *FlowReviewers) { rv.Waiting = 0 }, ""},
		"at the replica cap":                          {nil, func(rv *FlowReviewers) { rv.Max, rv.Running = 5, 5 }, ""},
		"another stage is the limit":                  {func(r *FlowReadings) { r.Stages.CI = 40 }, nil, ""},
		"the reviewer autoscaler is off":              {nil, func(rv *FlowReviewers) { rv.Lane = "" }, ""},
		"nothing waits, Auto added one":               {nil, func(rv *FlowReviewers) { rv.Waiting, rv.Added, rv.Max, rv.Running = 0, 1, 5, 2 }, "5>4"},
		"changes wait, Auto added one, not the limit": {func(r *FlowReadings) { r.Stages.CI = 40 }, func(rv *FlowReviewers) { rv.Added, rv.Max = 1, 5 }, ""},
		"the hive restarted":                          {func(r *FlowReadings) { r.StartedAt = flowNow.Add(-5 * time.Minute) }, nil, ""},
		"Drain mode":                                  {func(r *FlowReadings) { r.Drain = true }, nil, ""},
		// A producer's cadence change holds the producers, not the reviewers.
		"a cadence changed ten minutes ago": {func(r *FlowReadings) { r.LastChange = flowNow.Add(-10 * time.Minute) }, nil, "4>5"},
		// Its own last move holds it for the wait.
		"reviewers moved ten minutes ago": {nil, func(rv *FlowReviewers) { rv.LastChange = flowNow.Add(-10 * time.Minute) }, ""},
		"reviewers moved an hour ago":     {nil, func(rv *FlowReviewers) { rv.LastChange = flowNow.Add(-FlowCooldown) }, "4>5"},
		"a longer wait set in the bounds": {func(r *FlowReadings) { r.Cooldown = 2 * time.Hour }, func(rv *FlowReviewers) { rv.LastChange = flowNow.Add(-FlowCooldown) }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			r, tg := flowBase()
			if c.readings != nil {
				c.readings(&r)
			}
			rv := full
			if c.rv != nil {
				c.rv(&rv)
			}
			got := AdviseFlowReviewers(r, tg, rv)
			switch {
			case c.want == "" && got != nil:
				t.Fatalf("moved %s>%s, want nothing", got.From, got.To)
			case c.want != "" && got == nil:
				t.Fatalf("moved nothing, want %s", c.want)
			case got != nil && (got.From+">"+got.To != c.want || got.Mode != FlowReviewersMode || got.Agent != "reviewer" || got.Reason == ""):
				t.Fatalf("change = %+v, want %s on the reviewer lane with a reason", got, c.want)
			}
		})
	}
}
