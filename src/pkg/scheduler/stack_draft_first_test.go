package scheduler

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// A stacked layer opened as a draft under draft-first (hivecommons/hive#22937)
// is still offered as a prerequisite: kickPRView carries the full draft-first
// row ahead of the attributed row, which lacks the head branch.
func TestStackDependent_DraftFirstPrereqIsOffered(t *testing.T) {
	draft := stackPrereqPR()
	draft.Draft = true
	attributed := github.PullRequest{Repo: "test-org/console", Number: 500, State: github.PRStateOpen, HiveAttributed: true,
		LinkedIssues: []github.PRLinkedIssue{{Number: 41}}}
	actionable := &github.ActionableResult{}
	actionable.PRs.DraftFirst = []github.PullRequest{draft}
	actionable.PRs.Attributed = []github.PullRequest{attributed}
	pol := config.StackedPRsConfig{}.PolicyFor("test-org/console")
	pol.Mode = config.StackModeDependent
	plan, reason := planDependentLayer(stackDependentIssues()[0], pol, kickPRView(actionable), true, nil)
	if reason != "" || plan.Prereq != 500 || plan.BaseRef != "hive/fix-41" {
		t.Fatalf("plan = %+v, %q; want a layer on draft #500", plan, reason)
	}
	// Without the draft-first row the attributed row alone cannot carry it.
	actionable.PRs.DraftFirst = nil
	if _, reason := planDependentLayer(stackDependentIssues()[0], pol, kickPRView(actionable), true, nil); reason == "" {
		t.Fatal("an attributed row without a head branch must not be stacked on")
	}
}

func TestRepoOpenPRsKickNotesDraftFirst(t *testing.T) {
	cfg := &config.Config{}
	cfg.Project.Org = "acme"
	if got := repoOpenPRsKickNotes(cfg, "acme", []string{"widget"}); got != "" {
		t.Fatalf("draft-first off must add nothing, got %q", got)
	}
	cfg.Project.DraftFirst = true
	got := repoOpenPRsKickNotes(cfg, "acme", []string{"widget"})
	if !strings.Contains(got, "acme/widget uses draft-first PRs") || !strings.Contains(got, "15m0s") {
		t.Fatalf("draft-first note missing: %q", got)
	}
}
