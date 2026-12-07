package github

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

func labelPriorityIssues() []Issue {
	return []Issue{
		{Repo: "repo", Number: 1, Author: "alice", AuthorIsHuman: true, Labels: []string{"bug"}, AgeMinutes: 900},
		{Repo: "repo", Number: 2, Author: "bob", AuthorIsHuman: true, Labels: []string{"bug", "priority/important-soon"}, AgeMinutes: 50},
		{Repo: "repo", Number: 3, Author: "carol", AuthorIsHuman: true, Labels: []string{"Priority/Critical-Urgent"}, AgeMinutes: 5},
		{Repo: "repo", Number: 4, Author: "dave", AuthorIsHuman: true, Labels: []string{"good first issue"}, AgeMinutes: 1000},
		{Repo: "repo", Number: 5, Author: "erin", AuthorIsHuman: true, Labels: []string{"priority/important-soon"}, AgeMinutes: 60},
		{Repo: "repo", Number: 6, Author: "frank", AuthorIsHuman: true, Labels: []string{"P0"}, AgeMinutes: 3000},
		{Repo: "repo", Number: 7, Author: "kubestellar-hive[bot]", Labels: []string{"priority/critical-urgent"}, AgeMinutes: 2000},
	}
}

func rankedNumbers(issues []Issue) []int {
	RankActionableIssues(issues)
	out := make([]int, len(issues))
	for i, issue := range issues {
		out[i] = issue.Number
	}
	return out
}

func resetLabelPriorityState(t *testing.T) {
	t.Helper()
	SetLabelPriorities(nil)
	SetActionablePriorityOrder(nil)
	t.Cleanup(func() {
		SetLabelPriorities(nil)
		SetActionablePriorityOrder(nil)
	})
}

// The default mapping is exactly today's tier-0 labels and order
// (hivecommons/hive#22231).
func TestDefaultLabelPriorities_MatchToday(t *testing.T) {
	want := []config.LabelPriority{
		{Label: "priority/critical-urgent", Priority: "urgent"},
		{Label: "priority/important-soon", Priority: "high"},
		{Label: "triage/accepted", Priority: "none"},
		{Label: "ai-fix-requested", Priority: "none"},
		{Label: "approved-direction", Priority: "none"},
		{Label: "kind/bug", Priority: "none"},
		{Label: "bug", Priority: "none"},
		{Label: "help wanted", Priority: "none"},
		{Label: "good first issue", Priority: "none"},
	}
	if got := DefaultLabelPriorities(); !reflect.DeepEqual(got, want) {
		t.Fatalf("DefaultLabelPriorities() = %v, want %v", got, want)
	}
}

// Installing the defaults explicitly gives the same tier-0 membership and
// order as leaving the key absent.
func TestSetLabelPriorities_DefaultsKeepTodaysRanking(t *testing.T) {
	resetLabelPriorityState(t)
	t.Setenv(actionablePriorityLabelsEnv, "")
	legacyLabels := ActionablePriorityLabels()
	legacyOrder := ActionablePriorityOrder()
	legacyRank := rankedNumbers(labelPriorityIssues())
	if got := EffectiveLabelPriorities(); !reflect.DeepEqual(got, DefaultLabelPriorities()) {
		t.Fatalf("absent key EffectiveLabelPriorities() = %v, want defaults", got)
	}

	SetLabelPriorities(DefaultLabelPriorities())
	if got := makeLabelSet(ActionablePriorityLabels()); !reflect.DeepEqual(got, makeLabelSet(legacyLabels)) {
		t.Fatalf("tier-0 labels = %v, want %v", ActionablePriorityLabels(), legacyLabels)
	}
	if got := ActionablePriorityOrder(); !reflect.DeepEqual(got, legacyOrder) {
		t.Fatalf("ActionablePriorityOrder() = %v, want %v", got, legacyOrder)
	}
	if got := rankedNumbers(labelPriorityIssues()); !reflect.DeepEqual(got, legacyRank) {
		t.Fatalf("default mapping ranked %v, want today's %v", got, legacyRank)
	}
	if want := []int{3, 5, 2, 4, 1, 6, 7}; !reflect.DeepEqual(legacyRank, want) {
		t.Fatalf("today's ranking = %v, want %v", legacyRank, want)
	}
}

// A configured mapping admits its labels to tier 0 and ranks by priority,
// list order breaking ties; it wins over priority_order and the env var.
func TestSetLabelPriorities_WinsOverLegacy(t *testing.T) {
	resetLabelPriorityState(t)
	t.Setenv(actionablePriorityLabelsEnv, "bug,good first issue")
	SetActionablePriorityOrder([]string{"bug"})

	SetLabelPriorities([]config.LabelPriority{
		{Label: " good first issue ", Priority: "LOW"},
		{Label: "P0", Priority: "urgent"},
		{Label: "bug", Priority: "none"},
		{Label: "priority/important-soon", Priority: "low"},
	})
	if got, want := ActionablePriorityOrder(), []string{"P0", "good first issue", "priority/important-soon"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ActionablePriorityOrder() = %v, want %v", got, want)
	}
	if got, want := ActionablePriorityLabels(), []string{"good first issue", "P0", "bug", "priority/important-soon"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ActionablePriorityLabels() = %v, want %v", got, want)
	}
	// #3 carries no mapped label any more, so it drops out of tier 0.
	if got, want := rankedNumbers(labelPriorityIssues()), []int{6, 4, 5, 2, 1, 3, 7}; !reflect.DeepEqual(got, want) {
		t.Fatalf("mapping ranked %v, want %v", got, want)
	}
}

// An explicit empty mapping turns ordering off and leaves tier-0 membership
// to HIVE_ACTIONABLE_PRIORITY_LABELS, as `priority_order: []` does.
func TestSetLabelPriorities_EmptyListTurnsOrderingOff(t *testing.T) {
	resetLabelPriorityState(t)
	t.Setenv(actionablePriorityLabelsEnv, "")
	SetLabelPriorities([]config.LabelPriority{})
	if got := ActionablePriorityOrder(); len(got) != 0 {
		t.Fatalf("ActionablePriorityOrder() = %v, want empty", got)
	}
	if got := ActionablePriorityLabels(); !reflect.DeepEqual(got, defaultActionablePriorityLabels) {
		t.Fatalf("ActionablePriorityLabels() = %v, want legacy defaults", got)
	}
	if got, want := rankedNumbers(labelPriorityIssues()), []int{4, 1, 5, 2, 3, 6, 7}; !reflect.DeepEqual(got, want) {
		t.Fatalf("empty mapping ranked %v, want oldest first %v", got, want)
	}
}

// Without the new key, HIVE_ACTIONABLE_PRIORITY_LABELS and priority_order
// seed the effective mapping.
func TestEffectiveLabelPriorities_SeededFromLegacy(t *testing.T) {
	resetLabelPriorityState(t)
	t.Setenv(actionablePriorityLabelsEnv, "bug, sev1, sev2, sev3, sev4, Bug")
	SetActionablePriorityOrder([]string{"sev1", "not-tier0", "sev2", "sev3", "sev4"})
	want := []config.LabelPriority{
		{Label: "sev1", Priority: "urgent"},
		{Label: "sev2", Priority: "high"},
		{Label: "sev3", Priority: "medium"},
		{Label: "sev4", Priority: "low"},
		{Label: "bug", Priority: "none"},
	}
	if got := EffectiveLabelPriorities(); !reflect.DeepEqual(got, want) {
		t.Fatalf("EffectiveLabelPriorities() = %v, want %v", got, want)
	}
	// The seeded mapping ranks the same way the legacy settings do.
	issues := []Issue{
		{Number: 1, AuthorIsHuman: true, Labels: []string{"bug"}, AgeMinutes: 100},
		{Number: 2, AuthorIsHuman: true, Labels: []string{"sev4"}, AgeMinutes: 1},
		{Number: 3, AuthorIsHuman: true, Labels: []string{"sev2", "sev3"}, AgeMinutes: 2},
		{Number: 4, AuthorIsHuman: true, Labels: []string{"sev1"}, AgeMinutes: 3},
	}
	legacy := fmt.Sprint(rankedNumbers(append([]Issue(nil), issues...)))
	SetLabelPriorities(want)
	if got := fmt.Sprint(rankedNumbers(append([]Issue(nil), issues...))); got != legacy {
		t.Fatalf("seeded mapping ranked %s, want legacy %s", got, legacy)
	}
}
