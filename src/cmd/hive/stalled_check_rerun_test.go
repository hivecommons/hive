package main

import (
	"context"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

type fakeStalledRerunner struct{ asked []int }

func (f *fakeStalledRerunner) RerunStalledCheck(_ context.Context, pr github.PullRequest, _ github.CIReportingObservation) string {
	f.asked = append(f.asked, pr.Number)
	return github.CIReportingRecoveryHiveRerun
}

func TestRerunStalledChecksOnlyOwnUnheldPRs(t *testing.T) {
	own := github.PullRequest{Repo: "widget", Number: 1, HeadSHA: "cafe", AppAuthored: true}
	theirs := github.PullRequest{Repo: "widget", Number: 2, HeadSHA: "cafe"}
	draft := github.PullRequest{Repo: "widget", Number: 3, HeadSHA: "cafe", AppAuthored: true, Draft: true}
	actionable := &github.ActionableResult{PRs: github.PRResult{Items: []github.PullRequest{own, theirs, draft}}}
	verdicts := map[string]github.MergeVerdict{}
	for _, pr := range actionable.PRs.Items {
		verdicts[github.MergeVerdictKey(pr)] = github.MergeVerdict{CIReportingStall: &github.CIReportingObservation{
			State: "stalled", Recovery: github.CIReportingRecoveryOwner}}
	}
	fake := &fakeStalledRerunner{}
	rerunStalledChecks(t.Context(), &config.Config{}, fake, actionable, verdicts, nil, discardLogger())

	if len(fake.asked) != 1 || fake.asked[0] != 1 {
		t.Fatalf("asked for %v, want only #1", fake.asked)
	}
	if got := verdicts[github.MergeVerdictKey(own)].CIReportingStall.Recovery; got != github.CIReportingRecoveryHiveRerun {
		t.Fatalf("own PR recovery = %q", got)
	}
	if got := verdicts[github.MergeVerdictKey(theirs)].CIReportingStall.Recovery; got != github.CIReportingRecoveryOwner {
		t.Fatalf("another author's recovery = %q", got)
	}
}
