package main

import (
	"reflect"
	"testing"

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
