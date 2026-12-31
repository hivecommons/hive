package main

import (
	"context"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

type fakeStalledRerunner struct {
	asked      []int
	maxPerHead int
}

func (f *fakeStalledRerunner) RerunStalledCheck(_ context.Context, pr github.PullRequest, _ github.CIReportingObservation, maxPerHead int) string {
	f.asked = append(f.asked, pr.Number)
	f.maxPerHead = maxPerHead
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

// The escalated and held guards key the PR by its org-qualified name, the
// spelling runEscalationSweep writes (escalationObservation qualifies a bare
// repo with project.org), so a standard bare-repo-plus-org config must keep
// an escalated or held PR out of the re-run.
func TestRerunStalledChecksLeavesEscalatedAndHeldAlone(t *testing.T) {
	cfg := escalationTestConfig() // org acme, PRs on the bare name "widget"
	plain := github.PullRequest{Repo: "widget", Number: 4, HeadSHA: "cafe", AppAuthored: true}
	escalated := github.PullRequest{Repo: "widget", Number: 5, HeadSHA: "cafe", AppAuthored: true}
	held := github.PullRequest{Repo: "widget", Number: 6, HeadSHA: "cafe", AppAuthored: true}
	actionable := &github.ActionableResult{
		PRs:  github.PRResult{Items: []github.PullRequest{plain, escalated, held}},
		Hold: github.HoldResult{Items: []github.HoldItem{{Repo: "widget", Number: 6}}},
	}
	verdicts := map[string]github.MergeVerdict{}
	for _, pr := range actionable.PRs.Items {
		verdicts[github.MergeVerdictKey(pr)] = github.MergeVerdict{CIReportingStall: &github.CIReportingObservation{
			State: "stalled", Recovery: github.CIReportingRecoveryOwner}}
	}
	fake := &fakeStalledRerunner{}
	escalatedPRs := map[string]bool{"acme/widget#5": true}
	rerunStalledChecks(t.Context(), cfg, fake, actionable, verdicts, escalatedPRs, discardLogger())

	if len(fake.asked) != 1 || fake.asked[0] != 4 {
		t.Fatalf("asked for %v, want only #4", fake.asked)
	}
	for _, pr := range []github.PullRequest{escalated, held} {
		if got := verdicts[github.MergeVerdictKey(pr)].CIReportingStall.Recovery; got != github.CIReportingRecoveryOwner {
			t.Fatalf("PR #%d recovery = %q, want the recorded owner ask", pr.Number, got)
		}
	}
}

// A repo the CI-pressure gate parks for the cycle is left alone: nothing is
// asked, and the verdict keeps the ask the observation recorded, so the row
// does not claim a re-run the hive did not make.
// auto_merge.ci_rerun.enabled: false switches the stalled-check re-run off
// with the other ci_rerun re-runs: nothing is asked, and the verdict keeps the
// ask the observation recorded, so the row does not claim a re-run the hive did
// not make.
func TestRerunStalledChecksSwitchedOffAsksNothing(t *testing.T) {
	cfg := escalationTestConfig()
	off := false
	cfg.AutoMerge.CIRerun.Enabled = &off
	own := github.PullRequest{Repo: "widget", Number: 8, HeadSHA: "cafe", AppAuthored: true}
	actionable := &github.ActionableResult{PRs: github.PRResult{Items: []github.PullRequest{own}}}
	verdicts := map[string]github.MergeVerdict{github.MergeVerdictKey(own): {CIReportingStall: &github.CIReportingObservation{
		State: "stalled", Recovery: github.CIReportingRecoveryOwner}}}
	fake := &fakeStalledRerunner{}
	rerunStalledChecks(t.Context(), cfg, fake, actionable, verdicts, nil, discardLogger())

	if len(fake.asked) != 0 {
		t.Fatalf("asked for %v, want none with the re-runs switched off", fake.asked)
	}
	if got := verdicts[github.MergeVerdictKey(own)].CIReportingStall.Recovery; got != github.CIReportingRecoveryOwner {
		t.Fatalf("recovery = %q, want the recorded owner ask with the re-runs switched off", got)
	}
}

// The bound the hive side enforces is auto_merge.ci_rerun.max_per_head
// (its default where the operator set none).
func TestRerunStalledChecksUsesConfiguredMaxPerHead(t *testing.T) {
	for _, tc := range []struct {
		maxPerHead int
		want       int
	}{
		{maxPerHead: 5, want: 5},
		{maxPerHead: 0, want: config.DefaultCIRerunMaxPerHead},
	} {
		cfg := escalationTestConfig()
		cfg.AutoMerge.CIRerun.MaxPerHead = tc.maxPerHead
		own := github.PullRequest{Repo: "widget", Number: 9, HeadSHA: "cafe", AppAuthored: true}
		actionable := &github.ActionableResult{PRs: github.PRResult{Items: []github.PullRequest{own}}}
		verdicts := map[string]github.MergeVerdict{github.MergeVerdictKey(own): {CIReportingStall: &github.CIReportingObservation{
			State: "stalled", Recovery: github.CIReportingRecoveryOwner}}}
		fake := &fakeStalledRerunner{}
		rerunStalledChecks(t.Context(), cfg, fake, actionable, verdicts, nil, discardLogger())

		if len(fake.asked) != 1 || fake.maxPerHead != tc.want {
			t.Fatalf("maxPerHead = %d (config %d), want %d", fake.maxPerHead, tc.maxPerHead, tc.want)
		}
	}
}

// A repo the CI-pressure gate parks for the cycle is left alone: nothing is
// asked, and the verdict keeps the ask the observation recorded, so the row
// does not claim a re-run the hive did not make.
func TestRerunStalledChecksParkedKeepsTheRecordedAsk(t *testing.T) {
	cfg := escalationTestConfig()
	cfg.Governor.CIPressureSetting.Mode = config.CIPressureModeEnforce
	github.SetCIPressure(map[string]github.CIPressureStatus{"widget": {Level: github.CIPressureLevelBusy}})
	t.Cleanup(func() { github.SetCIPressure(nil) })
	own := github.PullRequest{Repo: "widget", Number: 7, HeadSHA: "cafe", AppAuthored: true}
	actionable := &github.ActionableResult{PRs: github.PRResult{Items: []github.PullRequest{own}}}
	verdicts := map[string]github.MergeVerdict{github.MergeVerdictKey(own): {CIReportingStall: &github.CIReportingObservation{
		State: "stalled", Recovery: github.CIReportingRecoveryOwner}}}
	fake := &fakeStalledRerunner{}
	rerunStalledChecks(t.Context(), cfg, fake, actionable, verdicts, nil, discardLogger())

	if len(fake.asked) != 0 {
		t.Fatalf("asked for %v, want none while the repo is parked", fake.asked)
	}
	if got := verdicts[github.MergeVerdictKey(own)].CIReportingStall.Recovery; got != github.CIReportingRecoveryOwner {
		t.Fatalf("recovery = %q, want the recorded owner ask while parked", got)
	}
}
