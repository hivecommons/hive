package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#24141: the stuck row says why, offers "Let <filer> work on
// this" as its lead, and names the filer from the marker.
func scannerFiledForHelpIssue() github.Issue {
	return github.Issue{
		Repo:   "Danathar/sensi",
		Number: 788,
		Title:  "[scanner] Sync the shared command-refusal list",
		Body:   "Sync the list.\n\n" + github.FiledForHelpMarker("scanner"),
		Labels: []string{"help wanted", "stage/010-actionable"},
		Lane:   "scanner",
	}
}

func TestStageTrackerFiledForHelpOffersReleaseToFiler(t *testing.T) {
	_, it := filedForHelpTestBuild(scannerOnlyHiveConfig(""), &StatusPayload{ContributorPool: &ContributorPoolStatus{}}, scannerFiledForHelpIssue())
	d := it.DecisionNeeded
	if d == nil || !strings.Contains(d.Question, "Let scanner work on it?") || d.AskedBy != decisionAskedByFiledForHelp {
		t.Fatalf("decision_needed = %+v, want the release question", d)
	}
	if len(d.Options) == 0 || d.Options[0].Action != decisionActionReleaseFiledForHelp || !d.Options[0].Lead || !d.Options[0].Enabled || d.Options[0].Label != "Let scanner work on this" {
		t.Fatalf("lead option = %+v, want enabled lead release named for scanner", d.Options)
	}
	if !strings.Contains(d.Detail, "Settings → Labels") {
		t.Fatalf("detail %q must name the hive-wide setting", d.Detail)
	}
	if it.StageActor == nil || it.StageActor.HumanReason != "let scanner work on it?" {
		t.Fatalf("stage_actor = %+v, want the release ask on the chevron", it.StageActor)
	}
}

// A filer whose lane does not claim issues here gets no release: handing it
// back would change nothing.
func TestStageTrackerFiledForHelpNoReleaseWhenFilerCannotClaim(t *testing.T) {
	cfg := &config.Config{
		Project: config.ProjectConfig{Org: "Danathar", Repos: []string{"sensi"}},
		AgentRuntimeConfig: config.AgentRuntimeConfig{Agents: map[string]config.AgentConfig{
			"outreach": {Enabled: true, Role: "outreach", Mode: "ISSUES_AND_PRS"},
			"reviewer": {Enabled: true, Role: "reviewer", Mode: "ADVISORY"},
		}},
	}
	issue := scannerFiledForHelpIssue()
	issue.Title = "[outreach] Answer the forum thread"
	issue.Body = "Answer it.\n\n" + github.FiledForHelpMarker("outreach")
	issue.Lane = "outreach"

	_, it := filedForHelpTestBuild(cfg, &StatusPayload{ContributorPool: &ContributorPoolStatus{}}, issue)
	if !it.NeedsHuman || it.NeedsHumanWhy == nil || it.NeedsHumanWhy.Source != needsHumanSourceFiledForHelp {
		t.Fatalf("needs_human = %v why = %+v; want the filed-for-help wait", it.NeedsHuman, it.NeedsHumanWhy)
	}
	d := it.DecisionNeeded
	if d == nil {
		t.Fatal("no decision_needed on the stuck row")
	}
	for _, o := range d.Options {
		if o.Action == decisionActionReleaseFiledForHelp {
			t.Fatalf("release offered to a filer that cannot claim it: %+v", d.Options)
		}
	}
	if it.StageActor == nil || it.StageActor.HumanReason != "no agent here takes it" {
		t.Fatalf("stage_actor = %+v", it.StageActor)
	}
}

// With a release wait set the row no longer says the filer "will not be
// handed it back": it says when it will be.
func TestStageTrackerFiledForHelpReleaseWaitSaysWhen(t *testing.T) {
	issue := scannerFiledForHelpIssue()
	issue.CreatedAt = time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	_, it := filedForHelpTestBuild(scannerOnlyHiveConfig("24h"), &StatusPayload{ContributorPool: &ContributorPoolStatus{}}, issue)
	if it.NeedsHuman || it.StageActor == nil {
		t.Fatalf("a release wait is not a human wait: %+v", it)
	}
	if why := it.StageActor.Why; strings.Contains(why, "will not be handed it back") || !strings.Contains(why, "scanner may too from 2026-12-14 09:00 UTC") {
		t.Fatalf("why = %q, want the release time", why)
	}

	later := it
	later.filedForHelpReleaseAt = filedForHelpTestNow.Add(-time.Minute)
	if why := stageTrackerFiledForHelpWaitWhy(later, filedForHelpTestNow); !strings.Contains(why, "has passed, so scanner may claim it") {
		t.Fatalf("after the wait: %q", why)
	}
}

// After a dashboard release the row drops the marker at once, while the
// cached issue body still carries it; a body read after the release wins.
func TestStageTrackerFiledForHelpReleasedRowDropsMarker(t *testing.T) {
	s := newTestServer()
	issue := scannerFiledForHelpIssue()
	issue.UpdatedAt = filedForHelpTestNow.Add(-time.Hour)
	s.noteFiledForHelpReleased("Danathar/sensi", 788, filedForHelpTestNow.Add(-time.Minute))

	_, it := filedForHelpTestBuildOn(s, scannerOnlyHiveConfig(""), &StatusPayload{ContributorPool: &ContributorPoolStatus{}}, issue)
	if it.FiledForHelp != "" || it.NeedsHuman || it.DecisionNeeded != nil {
		t.Fatalf("released row still waits: filed_for_help=%q needs_human=%v decision=%+v", it.FiledForHelp, it.NeedsHuman, it.DecisionNeeded)
	}

	issue.UpdatedAt = filedForHelpTestNow
	_, it = filedForHelpTestBuildOn(s, scannerOnlyHiveConfig(""), &StatusPayload{ContributorPool: &ContributorPoolStatus{}}, issue)
	if it.FiledForHelp != "scanner" {
		t.Fatalf("a body read after the release must be trusted; filed_for_help = %q", it.FiledForHelp)
	}
}

func TestStageTrackerFiledForHelpPRPark(t *testing.T) {
	for _, tc := range []struct {
		reason, repo, filer string
		issue               int
	}{
		{reason: "filed-for-help:Danathar/sensi#788:scanner", repo: "Danathar/sensi", issue: 788, filer: "scanner"},
		{reason: "filed-for-help:Danathar/sensi#x:scanner"},
		{reason: "filed-for-help:sensi#788:scanner"},
		{reason: "filed-for-help:Danathar/sensi#788"},
		{reason: "linked-issue:hold:788:hold"},
	} {
		repo, issue, filer, ok := stageTrackerFiledForHelpPRPark(tc.reason)
		if ok != (tc.issue > 0) || repo != tc.repo || issue != tc.issue || filer != tc.filer {
			t.Errorf("%q → (%q, %d, %q, %v)", tc.reason, repo, issue, filer, ok)
		}
	}
}

// The PR side: a PR parked at 085 on its filer's own issue leads with the
// release of that issue, never "Let hive decide"; an issue in another
// repository is left to that issue's row.
func TestStageTrackerFiledForHelpPRDecision(t *testing.T) {
	it := StageTrackerItem{Repo: "Danathar/sensi", Kind: "pr", Number: 790, Stage: stagelabels.NeedsDecision.Number(), Reason: "filed-for-help:Danathar/sensi#788:scanner"}
	stageTrackerApplyFiledForHelpPR(&it, "Danathar/sensi", nil)
	if it.FiledForHelpIssue != 788 || it.FiledForHelp != "scanner" {
		t.Fatalf("park not read: %+v", it)
	}
	d := stageTrackerDecisionNeeded(it, nil, "")
	if d == nil || d.Options[0].Action != decisionActionReleaseFiledForHelp || !d.Options[0].Lead || !strings.Contains(d.Question, "#788") {
		t.Fatalf("decision = %+v", d)
	}
	for _, o := range d.Options {
		if o.Action == decisionActionDelegate && o.Enabled {
			t.Fatalf("Let hive decide must be off: %+v", o)
		}
	}

	released := it
	stageTrackerApplyFiledForHelpPR(&released, "Danathar/sensi", func(repo string, issue int) bool { return repo == "Danathar/sensi" && issue == 788 })
	if d := stageTrackerDecisionNeeded(released, nil, ""); d == nil || len(d.Options) != 1 || !strings.Contains(d.Question, "You released #788") {
		t.Fatalf("released decision = %+v", d)
	}

	other := StageTrackerItem{Repo: "Danathar/sensi", Kind: "pr", Number: 790, Stage: stagelabels.NeedsDecision.Number(), Reason: "filed-for-help:Danathar/other#788:scanner"}
	stageTrackerApplyFiledForHelpPR(&other, "Danathar/sensi", nil)
	if other.FiledForHelpIssue != 0 {
		t.Fatalf("cross-repository park must not be released here: %+v", other)
	}
}
