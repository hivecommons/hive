package main

import (
	"context"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/github/automerge"
)

// hivecommons/hive#20604: the late sink must expose the head face, or the
// engine's type assertion fails and no rework is ever counted. Before the
// dashboard boots (nil hub) the calls are no-ops.
func TestLateContributorNudgeSinkForwardsHeads(t *testing.T) {
	var sink automerge.ContributorNudgeSink = lateContributorNudgeSink{hub: func() *dashboard.ContributeWSHub { return nil }}
	heads, ok := sink.(automerge.ContributorHeadSink)
	if !ok {
		t.Fatal("lateContributorNudgeSink does not implement ContributorHeadSink")
	}
	heads.ContributorHead(context.Background(), automerge.ContributorHead{Repo: "acme/widget", Number: 7, HeadSHA: "aaa", Author: "mallory"})
	heads.HiveBranchUpdated(context.Background(), "acme/widget", 7, "aaa", time.Now())
}
