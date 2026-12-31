package main

import (
	"reflect"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/scheduler"
)

func TestCountOpenHivePRs(t *testing.T) {
	res := &github.ActionableResult{PRs: github.PRResult{Items: []github.PullRequest{
		{Number: 1, AppAuthored: true},
		{Number: 2, HiveAttributed: true},
		{Number: 3},
	}}}
	if got := countOpenHivePRs(res); got != 2 {
		t.Fatalf("countOpenHivePRs = %d, want 2", got)
	}
	if got := countOpenHivePRs(nil); got != 0 {
		t.Fatalf("countOpenHivePRs(nil) = %d, want 0", got)
	}
}

func TestGateKickMessagesForOpenPRBackpressure(t *testing.T) {
	msgs := []scheduler.KickMessage{{Agent: "fixer"}, {Agent: "reviewer"}, {Agent: "scanner"}}
	exempt := func(a string) bool { return a == "reviewer" }

	kept, withheld := gateKickMessagesForOpenPRBackpressure(msgs, 5, 5, exempt)
	if !reflect.DeepEqual(kept, []scheduler.KickMessage{{Agent: "reviewer"}}) {
		t.Fatalf("at limit kept = %v", kept)
	}
	if !reflect.DeepEqual(withheld, []string{"fixer", "scanner"}) {
		t.Fatalf("at limit withheld = %v", withheld)
	}

	for name, c := range map[string][2]int{"under": {4, 5}, "off": {99, 0}, "negative": {99, -1}} {
		kept, withheld := gateKickMessagesForOpenPRBackpressure(msgs, c[0], c[1], exempt)
		if len(kept) != len(msgs) || len(withheld) != 0 {
			t.Fatalf("%s: kept=%v withheld=%v, want all kept", name, kept, withheld)
		}
	}
}

// hivecommons/hive#28781: the adjudication lane drains the queue like a
// reviewer, so the open-PR and CI-pressure gates must not withhold its kicks
// while the PRs waiting on its rulings hold the open count at the limit.
func TestOpenPRBackpressureExempt(t *testing.T) {
	cfg := &config.Config{
		AgentRuntimeConfig: config.AgentRuntimeConfig{
			Agents: map[string]config.AgentConfig{
				"adjudicator": {Enabled: true, Role: "reviewer"},
				"judge":       {Enabled: true, Role: "reviewer", QueueEffect: "resolves"},
				"reviewer":    {Enabled: true, Role: "reviewer"},
				"scanner":     {Enabled: true},
			},
		},
	}
	exempt := openPRBackpressureExempt(cfg)
	for _, agent := range []string{"adjudicator", "judge", "reviewer"} {
		if !exempt(agent) {
			t.Errorf("%s should be exempt from open-PR backpressure", agent)
		}
	}
	if exempt("scanner") {
		t.Error("scanner must not be exempt from open-PR backpressure")
	}
	if exempt("unknown-agent") {
		t.Error("an unconfigured agent must not be exempt from open-PR backpressure")
	}

	// Naming the adjudicator in reviewer_agents makes it a reviewer; it must
	// stay exempt either way.
	named := openPRBackpressureExempt(&config.Config{
		AgentRuntimeConfig: config.AgentRuntimeConfig{
			Agents: map[string]config.AgentConfig{
				"adjudicator": {Enabled: true, Role: "reviewer"},
			},
		},
		Review: config.ReviewConfig{ReviewerAgents: []string{"adjudicator"}},
	})
	if !named("adjudicator") {
		t.Error("adjudicator named in reviewer_agents must stay exempt")
	}
}

func TestGateKickMessagesForCIPressure(t *testing.T) {
	msgs := []scheduler.KickMessage{
		{Agent: "scanner", Repo: "o/hot"},
		{Agent: "reviewer", Repo: "o/hot"},
		{Agent: "scanner", Repo: "o/cool"},
		{Agent: "outreach"},
	}
	exempt := func(a string) bool { return a == "reviewer" }
	saturated := func(repo string) bool { return repo == "o/hot" || repo == "" }

	kept, withheld := gateKickMessagesForCIPressure(msgs, saturated, exempt)
	if want := []scheduler.KickMessage{msgs[1], msgs[2]}; !reflect.DeepEqual(kept, want) {
		t.Fatalf("kept = %v, want %v", kept, want)
	}
	if want := []string{"scanner", "outreach"}; !reflect.DeepEqual(withheld, want) {
		t.Fatalf("withheld = %v, want %v", withheld, want)
	}

	// Level dropped (or no gate): every kick goes out again.
	for name, sat := range map[string]func(string) bool{"normal": func(string) bool { return false }, "nil": nil} {
		kept, withheld := gateKickMessagesForCIPressure(msgs, sat, exempt)
		if !reflect.DeepEqual(kept, msgs) || len(withheld) != 0 {
			t.Fatalf("%s: kept=%v withheld=%v, want all kept", name, kept, withheld)
		}
	}
}
