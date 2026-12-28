package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/github"
)

// One issue, one worker: an agent must not claim an issue a lane worker holds.
func TestLaneGuardedClaimCommitRefusesAHeldIssue(t *testing.T) {
	l := testClaimsLedger(t)
	holder := "lane claim held by alice#farm-1 (scanner lane)"
	commit := laneGuardedClaimCommit(issueClaimCommit(func() *claims.Ledger { return l }, "acme"), "acme",
		func(repo string, number int) (string, bool) {
			return holder, repo == "acme/widgets" && number == 575
		})

	won, _, err := commit(context.Background(), "widgets", 575, "scanner")
	var refusal *github.IssueClaimRefusalError
	if won || !errors.As(err, &refusal) {
		t.Fatalf("claim on a lane-held issue: won=%v err=%v, want refused", won, err)
	}
	if want := "issue is already being worked: " + holder; refusal.Error() != want {
		t.Fatalf("refusal = %q, want %q", refusal.Error(), want)
	}
	if c, ok := l.Lookup("acme/widgets", 575); ok {
		t.Fatalf("a refused claim was recorded: %+v", c)
	}
	if won, _, err := commit(context.Background(), "widgets", 576, "scanner"); !won || err != nil {
		t.Fatalf("claim on an issue nobody holds: won=%v err=%v, want accepted", won, err)
	}
}

// The guard protects nothing unless the client's claim gate is wrapped in it.
func TestGitHubClientInstallsTheLaneGuard(t *testing.T) {
	src, err := os.ReadFile("github_client_config.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), "SetIssueClaimCommit(laneGuardedClaimCommit(") {
		t.Fatal("github_client_config.go installs the agent claim gate without the lane guard")
	}
	if !strings.Contains(string(src), "b.dashSrv.LaneIssueHolder(") {
		t.Fatal("github_client_config.go does not read the lane claims for the agent claim gate")
	}
}
