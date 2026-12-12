package dashboard

import (
	"context"
	"slices"
	"testing"
	"time"
)

// hivecommons/hive#22785: a `ready` with fix_only is answered with queued
// rework or task_unavailable, never with new work.
func TestSelectFixOnlyTaskServesQueuedFixesAndNeverAnIssue(t *testing.T) {
	if !slices.Contains(serverCapabilities(), capFixOnlyReadyV1) {
		t.Fatalf("serverCapabilities() = %v, missing %q", serverCapabilities(), capFixOnlyReadyV1)
	}
	hub, _ := covK2Hub(t)
	if err := saveContributorProfile(&ContributorProfile{GitHubUsername: "carol", TrustTier: "contributor"}); err != nil {
		t.Fatal(err)
	}
	// Queued while the relay was offline: only a `ready` can collect it.
	n := fixNudge("r", 7, "test")
	n.Author = "carol"
	if out := hub.Nudge(context.Background(), n); out.Online || out.Mode != "queued" {
		t.Fatalf("offline relay contributor should queue: %+v", out)
	}
	c := fixConn(hub, "carol", fixCaps(capFixPRInterrupt), time.Now())
	msg := hub.selectFixOnlyTask(c)
	if msg == nil || msg.Kind != taskKindFixPR {
		t.Fatalf("fix-only ready should get the queued fix: %+v", msg)
	}
	// Nothing left to serve: an explicit no, where selectTask would go on
	// to pick an issue.
	msg = hub.selectFixOnlyTask(c)
	if msg == nil || msg.Type != "task_unavailable" || msg.Reason != taskUnavailableFixOnlyNoFix {
		t.Fatalf("fix-only ready with no fix must be task_unavailable %q: %+v", taskUnavailableFixOnlyNoFix, msg)
	}
	// A relay without fix-pr support never gets a fix, and still no issue.
	d := fixConn(hub, "dave", nil, time.Now())
	msg = hub.selectFixOnlyTask(d)
	if msg == nil || msg.Type != "task_unavailable" || msg.Reason != taskUnavailableFixOnlyNoFix {
		t.Fatalf("fix-only ready without fix support: %+v", msg)
	}
}
