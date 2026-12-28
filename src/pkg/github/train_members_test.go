package github

import (
	"context"
	"errors"
	"os"
	"sync/atomic"
	"testing"

	gh "github.com/google/go-github/v72/github"
)

func TestTrainHoldCarriesMembersAtTheirHead(t *testing.T) {
	c := NewClientForTest("http://127.0.0.1:0", "o", nil, prTestLogger())
	c.SetOpenTrain("o/r", "main", 9, map[int]string{5: "h5"})
	if cp, ok := c.CarriedIn("o/r", 5, "h5"); !ok || cp.Stack != 9 {
		t.Fatalf("CarriedIn = %+v, %v, want carried in #9", cp, ok)
	}
	if _, ok := c.CarriedIn("o/r", 5, "pushed"); ok {
		t.Fatal("a head the train does not carry reads as carried")
	}
	for _, n := range []int{5, 9} {
		if train, held := c.TrainHold("o/r", n); !held || train != 9 {
			t.Fatalf("TrainHold(%d) = %d, %v, want 9", n, train, held)
		}
	}
	prs := []*gh.PullRequest{{Number: gh.Ptr(5), Head: &gh.PullRequestBranch{SHA: gh.Ptr("h5")}}, {Number: gh.Ptr(6)}}
	detected := map[int]CarriedPR{6: {Stack: 8}}
	got := c.withTrainMembers("o/r", prs, detected)
	if got[5].Stack != 9 || got[6].Stack != 8 || len(detected) != 1 {
		t.Fatalf("enumeration = %+v (detector's own %+v)", got, detected)
	}
	c.SetOpenTrain("o/r", "main", 0, nil)
	if _, held := c.TrainHold("o/r", 5); held {
		t.Fatal("the member is held after the train closed")
	}
}

func TestUpdateBranchLeavesATrainMemberAlone(t *testing.T) {
	var puts atomic.Int32
	srv := branchUpdateServer(t, "oldhead", &puts)
	c := NewClientForTest(srv.URL, "o", nil, prTestLogger())
	c.SetOpenTrain("o/r", "main", 9, map[int]string{5: "oldhead"})
	err := c.UpdateBranch(context.Background(), "o/r", 5)
	var hold *TrainHoldError
	if !errors.As(err, &hold) || !IsBaseRefreshAwaitingAdmission(err) || puts.Load() != 0 {
		t.Fatalf("err = %v puts = %d, want a deferral and no write", err, puts.Load())
	}
}

// The forge and relay merges of a member are refused; a person's own merge
// from the dashboard goes through and voids the train.
func TestMergePRViaRefusesATrainMember(t *testing.T) {
	merges := 0
	srv := newLandGateMergeServer(t, &merges)
	defer srv.Close()
	c := testMergeClient(t, srv.URL)
	c.SetCreditIssueAuthors(func(string) bool { return false })
	c.SetOpenTrain("o/r", "main", 9, map[int]string{42: "abc123"})
	for _, path := range []string{PRAuditPathRelay, PRAuditPathForge} {
		_, err := c.MergePRVia(context.Background(), "o/r", 42, "squash", "", path)
		var hold *TrainHoldError
		if !errors.As(err, &hold) || merges != 0 {
			t.Fatalf("path %s: err = %v merges = %d, want a refusal", path, err, merges)
		}
	}
	if _, err := c.MergePRVia(context.Background(), "o/r", 42, "squash", "", PRAuditPathDashboard); err != nil || merges != 1 {
		t.Fatalf("a person's merge: err = %v merges = %d, want one merge", err, merges)
	}
}

// This is how a member was merged on its own five minutes after its train
// opened (hivecommons/hive#26761).
func TestMergeRequestWatcher_TrainMemberWaits(t *testing.T) {
	merges := 0
	srv := newMergeMockServer(t, 0, &merges)
	defer srv.Close()
	c := testMergeClient(t, srv.URL)
	c.SetOpenTrain("o/r", "main", 9, map[int]string{100: "abc123"})
	dir := t.TempDir()
	mergeRequestDirForTest = dir
	defer func() { mergeRequestDirForTest = "" }()
	reqPath, err := WriteMergeRequest(dir, MergeRequest{Repo: "o/r", Number: 100, Method: "squash", Agent: "scanner", ExpectSHA: "abc123", UpdateBranch: true})
	if err != nil {
		t.Fatal(err)
	}
	c.ProcessMergeRequestsOnce(context.Background())
	resp := readMergeResult(t, reqPath)
	if merges != 0 || resp.OK || resp.Attempts != 0 {
		t.Fatalf("merges = %d result = %+v, want a wait that spends no attempt", merges, resp)
	}
	if _, err := os.Stat(reqPath); err != nil {
		t.Fatalf("the request must stay queued: %v", err)
	}
}

// The merge engine's last word per base, and the open train pull request,
// read back together (hivecommons/hive#27656).
func TestTrainLiveReportsWhatTheEngineSaid(t *testing.T) {
	c := NewClient("token", "acme", []string{"widget"}, nil, "")
	if live := c.TrainLive("acme/widget", "main"); live.Reported || live.Served || live.Train != 0 {
		t.Fatalf("live before any report = %+v, want nothing", live)
	}
	c.SetTrainServing("acme/widget", "main", true, "", 2)
	c.SetTrainServing("acme/widget", "dev", false, "not in auto_merge.train_pull_request", 2)
	c.SetOpenTrain("acme/widget", "main", 90, map[int]string{8: "h8", 7: "h7"})
	live := c.TrainLive("acme/widget", "main")
	if !live.Reported || !live.Served || live.BatchSize != 2 || live.Train != 90 || len(live.Members) != 2 || live.Members[0] != 7 || live.Members[1] != 8 {
		t.Fatalf("live = %+v, want served, batch 2, train #90 carrying #7 and #8", live)
	}
	all := c.TrainLiveAll()
	if len(all) != 2 || all[0].Base != "dev" || all[0].Served || all[0].NotServedWhy == "" || all[1].Base != "main" || all[1].Train != 90 {
		t.Fatalf("all = %+v, want dev (not served, with its reason) then main (train #90)", all)
	}
	c.SetTrainServing("acme/widget", "main", false, "cooling down", 2)
	if live := c.TrainLive("acme/widget", "main"); live.Served || live.NotServedWhy != "cooling down" || live.Train != 90 {
		t.Fatalf("live after the engine stopped serving = %+v, want not served and the open train still named", live)
	}
}
