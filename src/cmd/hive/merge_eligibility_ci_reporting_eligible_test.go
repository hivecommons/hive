package main

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/hivecommons/hive/pkg/github"
)

// The hive's own PR takes no relay refusal, so its verdict stays eligible
// while the merge step waits on a check GitHub left unfinished
// (hivecommons/hive#27105). The verdict carries the recorded stall, for the
// PR's exact head and only while its CI reads pending.
func TestEligibleVerdictCarriesTheRecordedCIReportingStall(t *testing.T) {
	origMerge, origFail, origStall := mergeEligiblePath, ciFailingPath, ciReportingStallFor
	dir := t.TempDir()
	mergeEligiblePath = filepath.Join(dir, "merge-eligible.json")
	ciFailingPath = filepath.Join(dir, "ci-failing.json")
	setMergeEligibleLaneGate(nil)
	t.Cleanup(func() {
		mergeEligiblePath, ciFailingPath, ciReportingStallFor = origMerge, origFail, origStall
	})
	ciReportingStallFor = func(repo string, number int, sha string) (github.CIReportingObservation, bool) {
		if repo != "acme/widget" || sha != "cafe" {
			return github.CIReportingObservation{}, false
		}
		return github.CIReportingObservation{Repo: repo, PRNumber: number, State: "stalled", HeadSHA: sha, Check: "build",
			CheckStatus: "in_progress", RunID: 22, Attempt: 1, JobID: 33, Recovery: "owner-action-required"}, true
	}
	pr := func(number int, sha, ci string) github.PullRequest {
		return github.PullRequest{Repo: "widget", Number: number, Author: "hive[bot]", AppAuthored: true, HeadSHA: sha,
			CIStatus: ci, Mergeable: github.MergeableYes, MergeableState: "unstable"}
	}
	stalled, moved, green := pr(1, "cafe", "pending"), pr(2, "beef", "pending"), pr(3, "cafe", "success")
	actionable := &github.ActionableResult{PRs: github.PRResult{Items: []github.PullRequest{stalled, moved, green}}}
	verdicts := writeMergeEligible(t.Context(), actionable, github.HoldResult{}, "acme", nil, false, nil, false, nil, nil, nil, discardLogger())

	for _, item := range actionable.PRs.Items {
		if v := verdicts[github.MergeVerdictKey(item)]; v.State != github.MergeVerdictEligible {
			t.Fatalf("PR #%d verdict = %+v, want it still eligible", item.Number, v)
		}
	}
	if got := verdicts[github.MergeVerdictKey(stalled)].CIReportingStall; got == nil || got.JobID != 33 {
		t.Fatalf("eligible verdict has no CI reporting stall: %+v", got)
	}
	if got := verdicts[github.MergeVerdictKey(moved)].CIReportingStall; got != nil {
		t.Fatalf("a head with no recorded stall got one: %+v", got)
	}
	if got := verdicts[github.MergeVerdictKey(green)].CIReportingStall; got != nil {
		t.Fatalf("a head whose CI is green got a stall: %+v", got)
	}
}

// A PR refused by the merge relay for being behind its base (or classified as
// CI pending while blocked with no required checks) still carries the recorded
// stall for its exact head so the dashboard names the stuck check instead of
// hiding it behind an unrelated non-eligible verdict (hivecommons/hive#29015).
func TestPendingNonEligibleVerdictsCarryTheRecordedCIReportingStall(t *testing.T) {
	origMerge, origFail, origStall := mergeEligiblePath, ciFailingPath, ciReportingStallFor
	dir := t.TempDir()
	mergeEligiblePath = filepath.Join(dir, "merge-eligible.json")
	ciFailingPath = filepath.Join(dir, "ci-failing.json")
	setMergeEligibleLaneGate(func(context.Context, string, int, string) (string, error) {
		return "behind", nil
	})
	t.Cleanup(func() {
		setMergeEligibleLaneGate(nil)
		mergeEligiblePath, ciFailingPath, ciReportingStallFor = origMerge, origFail, origStall
	})
	ciReportingStallFor = func(repo string, number int, sha string) (github.CIReportingObservation, bool) {
		if repo != "acme/widget" || sha != "cafe" {
			return github.CIReportingObservation{}, false
		}
		return github.CIReportingObservation{Repo: repo, PRNumber: number, State: "stalled", HeadSHA: sha, Check: "build",
			CheckStatus: "in_progress", RunID: 22, Attempt: 1, JobID: 33, Recovery: "owner-action-required"}, true
	}
	behind := github.PullRequest{Repo: "widget", Number: 11, Author: "hive[bot]", AppAuthored: true, HeadSHA: "cafe",
		CIStatus: "pending", Mergeable: github.MergeableYes, MergeableState: "behind"}
	blocked := github.PullRequest{Repo: "widget", Number: 12, Author: "hive[bot]", AppAuthored: true, HeadSHA: "cafe",
		CIStatus: "pending", Mergeable: github.MergeableNo, MergeableState: "blocked"}
	actionable := &github.ActionableResult{PRs: github.PRResult{Items: []github.PullRequest{behind, blocked}}}
	verdicts := writeMergeEligible(t.Context(), actionable, github.HoldResult{}, "acme", nil, false, nil, false, nil, nil, nil, discardLogger())

	behindVerdict := verdicts[github.MergeVerdictKey(behind)]
	if behindVerdict.State != github.MergeVerdictOutstanding || behindVerdict.Reason != "behind" {
		t.Fatalf("behind PR verdict = %+v, want outstanding with reason behind", behindVerdict)
	}
	if behindVerdict.CIReportingStall == nil || behindVerdict.CIReportingStall.JobID != 33 {
		t.Fatalf("behind PR verdict lost its CI reporting stall: %+v", behindVerdict.CIReportingStall)
	}

	blockedVerdict := verdicts[github.MergeVerdictKey(blocked)]
	if blockedVerdict.State != github.MergeVerdictBlocked {
		t.Fatalf("blocked PR verdict = %+v, want blocked", blockedVerdict)
	}
	if blockedVerdict.CIReportingStall == nil || blockedVerdict.CIReportingStall.JobID != 33 {
		t.Fatalf("blocked PR verdict lost its CI reporting stall: %+v", blockedVerdict.CIReportingStall)
	}
}
