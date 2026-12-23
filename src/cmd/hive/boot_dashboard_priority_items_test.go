package main

import (
	"testing"

	"github.com/hivecommons/hive/pkg/github"
)

// Boot installs the source the hive's own issue order reads priority items
// from. A dashboard server that has no dependencies yet has no classifier,
// and the ranking then keeps its order.
func TestBootDashboardWithInstallsThePriorityItemSource(t *testing.T) {
	github.SetPriorityItemSource(nil)
	t.Cleanup(func() { github.SetPriorityItemSource(nil) })
	b := newBootDashboardBoot(t, bootDashboardConfig())

	b.bootDashboardWith(newBootDashboardFake().deps)

	if !github.PriorityItemSourceInstalledForTest() {
		t.Fatal("bootDashboard must install the priority item source, or the hive's own issue order cannot see stars")
	}
	issues := []github.Issue{
		{Repo: "acme/widgets", Number: 1, Author: "alice", AuthorIsHuman: true, AgeMinutes: 10},
		{Repo: "acme/widgets", Number: 2, Author: "bob", AuthorIsHuman: true, AgeMinutes: 20},
	}
	github.RankActionableIssues(issues)
	if issues[0].Number != 2 {
		t.Fatalf("a server with no dependencies has no classifier, so the older issue must still lead, got #%d", issues[0].Number)
	}
}
