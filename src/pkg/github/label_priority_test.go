package github

import (
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// resetLabelPriority restores the uninstalled mapping (legacy seeding from
// HIVE_ACTIONABLE_PRIORITY_LABELS and priority_order) after a test.
func resetLabelPriority(t *testing.T) {
	t.Helper()
	SetLabelPriorityMapping(nil)
	SetActionablePriorityOrder(nil)
	t.Setenv(actionablePriorityLabelsEnv, "")
	t.Cleanup(func() {
		SetLabelPriorityMapping(nil)
		SetActionablePriorityOrder(nil)
	})
}

// The default mapping reproduces today's behaviour exactly: tier-0
// membership is the default HIVE_ACTIONABLE_PRIORITY_LABELS list and the
// ranking inside tier 0 is the default priority_order, so with no config
// change the ranked order is identical to the legacy ranking
// (hivecommons/hive#22215, acceptance criterion 1).
func TestLabelPriority_DefaultMappingReproducesLegacyRanking(t *testing.T) {
	resetLabelPriority(t)
	issues := []Issue{
		{Repo: "repo", Number: 1, Author: "alice", AuthorIsHuman: true, Labels: []string{"kind/bug"}, AgeMinutes: 900},
		{Repo: "repo", Number: 2, Author: "bob", AuthorIsHuman: true, Labels: []string{"bug", "priority/important-soon"}, AgeMinutes: 50},
		{Repo: "repo", Number: 3, Author: "carol", AuthorIsHuman: true, Labels: []string{"Priority/Critical-Urgent"}, AgeMinutes: 5},
		{Repo: "repo", Number: 4, Author: "dave", AuthorIsHuman: true, Labels: []string{"good first issue"}, AgeMinutes: 1000},
		{Repo: "repo", Number: 5, Author: "erin", AuthorIsHuman: true, Labels: []string{"priority/important-soon"}, AgeMinutes: 60},
		{Repo: "repo", Number: 6, Author: "kubestellar-hive[bot]", Labels: []string{"priority/critical-urgent"}, AgeMinutes: 2000},
		{Repo: "repo", Number: 7, Author: "grace", AuthorIsHuman: true, Labels: []string{"help wanted"}, AgeMinutes: 30},
		{Repo: "repo", Number: 8, Author: "heidi", AuthorIsHuman: true, Labels: []string{"triage/accepted"}, AgeMinutes: 20},
		{Repo: "repo", Number: 9, Author: "ivan", AuthorIsHuman: true, Labels: []string{"unmapped-label"}, AgeMinutes: 10},
	}

	RankActionableIssues(issues)

	got := make([]int, len(issues))
	for i, issue := range issues {
		got[i] = issue.Number
	}
	// critical-urgent (urgent) first, then important-soon (high), then the
	// unranked tier-0 labels oldest first, then the unlabelled human issue,
	// then the hive-filed issue.
	want := []int{3, 5, 2, 4, 1, 7, 8, 9, 6}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("ranked issue numbers = %v, want %v", got, want)
		}
	}
}

// The default mapping covers every default tier-0 label: the two
// priority_order labels carry their scale, the rest are unranked (none).
func TestLabelPriority_DefaultMappingEntries(t *testing.T) {
	resetLabelPriority(t)
	want := map[string]string{
		"triage/accepted":          PriorityNone,
		"ai-fix-requested":         PriorityNone,
		"approved-direction":       PriorityNone,
		"kind/bug":                 PriorityNone,
		"bug":                      PriorityNone,
		"priority/critical-urgent": PriorityUrgent,
		"priority/important-soon":  PriorityHigh,
		"help wanted":              PriorityNone,
		"good first issue":         PriorityNone,
	}
	got := LabelPriorityMapping()
	if len(got) != len(want) {
		t.Fatalf("default mapping has %d entries, want %d: %v", len(got), len(want), got)
	}
	for _, entry := range got {
		if entry.Priority != want[entry.Label] {
			t.Fatalf("default mapping entry %q = %q, want %q", entry.Label, entry.Priority, want[entry.Label])
		}
	}
}

// Every default label resolves to its mapped priority, an issue carrying
// only unranked labels resolves to none, and an unmapped label resolves to
// nothing (hivecommons/hive#22215, acceptance criterion 5).
func TestIssueLabelPriority_EachDefaultLabelAndUnmapped(t *testing.T) {
	resetLabelPriority(t)
	cases := []struct {
		label string
		want  string
	}{
		{"triage/accepted", PriorityNone},
		{"ai-fix-requested", PriorityNone},
		{"approved-direction", PriorityNone},
		{"kind/bug", PriorityNone},
		{"bug", PriorityNone},
		{"priority/critical-urgent", PriorityUrgent},
		{"priority/important-soon", PriorityHigh},
		{"help wanted", PriorityNone},
		{"good first issue", PriorityNone},
		{"P0", ""},
	}
	for _, tc := range cases {
		issue := Issue{Repo: "repo", Number: 1, Author: "alice", AuthorIsHuman: true, Labels: []string{tc.label}}
		if got := IssueLabelPriority(issue); got != tc.want {
			t.Fatalf("IssueLabelPriority(%q) = %q, want %q", tc.label, got, tc.want)
		}
	}
}

// The resolved bead priority is the mapped scale as a number: urgent=0
// through none=4 (bd create --priority, 0 highest).
func TestBeadPriority(t *testing.T) {
	cases := []struct {
		priority string
		want     int
	}{
		{PriorityUrgent, 0},
		{PriorityHigh, 1},
		{PriorityMedium, 2},
		{PriorityLow, 3},
		{PriorityNone, 4},
		{"", 4},
	}
	for _, tc := range cases {
		if got := BeadPriority(tc.priority); got != tc.want {
			t.Fatalf("BeadPriority(%q) = %d, want %d", tc.priority, got, tc.want)
		}
	}
}

// ActionableIssuePriority mirrors ActionableIssuePriorityLabel: the
// ranking label's scale for ranked tier-0 issues, "" otherwise.
func TestActionableIssuePriority(t *testing.T) {
	resetLabelPriority(t)
	cases := []struct {
		name   string
		issue  Issue
		want   string
		labels bool
	}{
		{"ranked urgent", Issue{Author: "a", AuthorIsHuman: true, Labels: []string{"bug", "priority/critical-urgent"}}, PriorityUrgent, true},
		{"ranked high", Issue{Author: "a", AuthorIsHuman: true, Labels: []string{"priority/important-soon"}}, PriorityHigh, true},
		{"unranked tier 0", Issue{Author: "a", AuthorIsHuman: true, Labels: []string{"kind/bug"}}, "", false},
		{"unlabelled human", Issue{Author: "a", AuthorIsHuman: true}, "", false},
		{"hive-filed", Issue{Author: "hive[bot]", Labels: []string{"priority/critical-urgent"}}, "", false},
	}
	for _, tc := range cases {
		if got := ActionableIssuePriority(tc.issue); got != tc.want {
			t.Fatalf("ActionableIssuePriority(%s) = %q, want %q", tc.name, got, tc.want)
		}
		if gotLabel := ActionableIssuePriorityLabel(tc.issue); (gotLabel != "") != tc.labels {
			t.Fatalf("ActionableIssuePriorityLabel(%s) = %q, want ranked=%v", tc.name, gotLabel, tc.labels)
		}
	}
}

// An installed mapping replaces both tier-0 membership and the ranking:
// mapped labels order by scale (urgent first) then config order, labels
// mapped to none stay in tier 0 unranked, and unmapped labels no longer
// admit an issue to tier 0.
func TestSetLabelPriorityMapping_MembershipAndOrder(t *testing.T) {
	resetLabelPriority(t)
	SetLabelPriorityMapping([]config.LabelPriorityConfig{
		{Label: "sev1", Priority: PriorityUrgent},
		{Label: "sev2", Priority: PriorityUrgent},
		{Label: "P1", Priority: PriorityHigh},
		{Label: "kind/bug", Priority: PriorityNone},
	})
	issues := []Issue{
		{Repo: "repo", Number: 1, Author: "alice", AuthorIsHuman: true, Labels: []string{"triage/accepted"}, AgeMinutes: 1},
		{Repo: "repo", Number: 2, Author: "bob", AuthorIsHuman: true, Labels: []string{"P1"}, AgeMinutes: 50},
		{Repo: "repo", Number: 3, Author: "carol", AuthorIsHuman: true, Labels: []string{"sev2"}, AgeMinutes: 5},
		{Repo: "repo", Number: 4, Author: "dave", AuthorIsHuman: true, Labels: []string{"kind/bug"}, AgeMinutes: 100},
		{Repo: "repo", Number: 5, Author: "erin", AuthorIsHuman: true, Labels: []string{"sev1"}, AgeMinutes: 60},
	}

	RankActionableIssues(issues)

	got := make([]int, len(issues))
	for i, issue := range issues {
		got[i] = issue.Number
	}
	// sev1 before sev2 (config order within the same scale), then P1, then
	// the unranked kind/bug; triage/accepted is no longer tier 0.
	want := []int{5, 3, 2, 4, 1}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("ranked issue numbers = %v, want %v", got, want)
		}
	}
	if label := ActionableIssuePriorityLabel(issues[0]); label != "sev1" {
		t.Fatalf("ActionableIssuePriorityLabel(#5) = %q, want sev1", label)
	}
	if priority := ActionableIssuePriority(issues[0]); priority != PriorityUrgent {
		t.Fatalf("ActionableIssuePriority(#5) = %q, want %q", priority, PriorityUrgent)
	}
}

// An explicitly empty mapping turns the ranking off while tier-0
// membership keeps its legacy source, exactly as priority_order: [] does
// today (hivecommons/hive#22215).
func TestSetLabelPriorityMapping_EmptyTurnsOrderingOff(t *testing.T) {
	resetLabelPriority(t)
	SetLabelPriorityMapping([]config.LabelPriorityConfig{})
	issues := []Issue{
		{Repo: "repo", Number: 1, Author: "alice", AuthorIsHuman: true, Labels: []string{"priority/critical-urgent"}, AgeMinutes: 100},
		{Repo: "repo", Number: 2, Author: "bob", AuthorIsHuman: true, Labels: []string{"bug", "p0"}, AgeMinutes: 10},
		{Repo: "repo", Number: 3, Author: "carol", AuthorIsHuman: true, Labels: []string{"bug"}, AgeMinutes: 500},
	}

	RankActionableIssues(issues)

	got := make([]int, len(issues))
	for i, issue := range issues {
		got[i] = issue.Number
	}
	want := []int{3, 1, 2}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("ranked issue numbers = %v, want %v (oldest first, ordering off)", got, want)
		}
	}
}

// When governor.labels.priority is absent the mapping is seeded from the
// legacy surfaces: membership from HIVE_ACTIONABLE_PRIORITY_LABELS,
// ranking from governor.labels.priority_order.
func TestLabelPriority_SeededFromLegacySurfaces(t *testing.T) {
	resetLabelPriority(t)
	t.Setenv(actionablePriorityLabelsEnv, "customer/escalated, sev1")
	SetActionablePriorityOrder([]string{"sev1", "customer/escalated"})

	entries := LabelPriorityMapping()
	want := map[string]string{
		"customer/escalated": PriorityHigh,
		"sev1":               PriorityUrgent,
	}
	if len(entries) != len(want) {
		t.Fatalf("seeded mapping has %d entries, want %d: %v", len(entries), len(want), entries)
	}
	for _, entry := range entries {
		if entry.Priority != want[entry.Label] {
			t.Fatalf("seeded mapping entry %q = %q, want %q", entry.Label, entry.Priority, want[entry.Label])
		}
	}

	issues := []Issue{
		{Repo: "repo", Number: 1, Author: "alice", AuthorIsHuman: true, Labels: []string{"customer/escalated"}, AgeMinutes: 5},
		{Repo: "repo", Number: 2, Author: "bob", AuthorIsHuman: true, Labels: []string{"sev1"}, AgeMinutes: 60},
	}
	RankActionableIssues(issues)
	if issues[0].Number != 2 || issues[1].Number != 1 {
		t.Fatalf("seeded ranking = [%d %d], want [2 1] (sev1 first)", issues[0].Number, issues[1].Number)
	}
}

// A priority_order longer than the scale clamps further entries to low so
// relative order is preserved when seeded.
func TestLabelPriority_SeededOrderLongerThanScale(t *testing.T) {
	resetLabelPriority(t)
	t.Setenv(actionablePriorityLabelsEnv, "a, b, c, d, e")
	SetActionablePriorityOrder([]string{"a", "b", "c", "d", "e"})
	entries := LabelPriorityMapping()
	want := []string{PriorityUrgent, PriorityHigh, PriorityMedium, PriorityLow, PriorityLow}
	for i, entry := range entries {
		if entry.Priority != want[i] {
			t.Fatalf("seeded entry %d (%q) = %q, want %q", i, entry.Label, entry.Priority, want[i])
		}
	}
}

// SetLabelPriorityMapping drops blank labels and normalises priority
// values onto the scale.
func TestSetLabelPriorityMapping_CleansEntries(t *testing.T) {
	resetLabelPriority(t)
	SetLabelPriorityMapping([]config.LabelPriorityConfig{
		{Label: "  sev1  ", Priority: "P0"},
		{Label: "", Priority: PriorityUrgent},
		{Label: "cleanup", Priority: "unknown-value"},
	})
	entries := LabelPriorityMapping()
	if len(entries) != 2 {
		t.Fatalf("cleaned mapping has %d entries, want 2: %v", len(entries), entries)
	}
	if entries[0].Label != "sev1" || entries[0].Priority != PriorityUrgent {
		t.Fatalf("entry 0 = %+v, want {sev1 urgent}", entries[0])
	}
	if entries[1].Priority != PriorityNone {
		t.Fatalf("unknown priority normalised to %q, want %q", entries[1].Priority, PriorityNone)
	}
}

// NormalizePriority accepts the same aliases as the Jira and Projects
// adapters; anything unrecognised is none.
func TestNormalizePriority(t *testing.T) {
	cases := map[string]string{
		"urgent":   PriorityUrgent,
		"Critical": PriorityUrgent,
		"p0":       PriorityUrgent,
		"high":     PriorityHigh,
		"P1":       PriorityHigh,
		"medium":   PriorityMedium,
		"p2":       PriorityMedium,
		"low":      PriorityLow,
		"p3":       PriorityLow,
		"":         PriorityNone,
		"weird":    PriorityNone,
	}
	for in, want := range cases {
		if got := NormalizePriority(in); got != want {
			t.Fatalf("NormalizePriority(%q) = %q, want %q", in, got, want)
		}
	}
}

// EffectivePriorityLabels is the exported view of the tier-0 membership set:
// the installed mapping when set and non-empty, the legacy env source
// otherwise. It exists so a caller can answer "does this carry a priority
// label?" against the SAME set ActionableIssueRankOf uses.
func TestIssueHasPriorityLabel(t *testing.T) {
	resetLabelPriority(t)
	SetLabelPriorityMapping([]config.LabelPriorityConfig{
		{Label: "sev1", Priority: PriorityUrgent},
		{Label: " kind/bug ", Priority: PriorityNone},
	})
	cases := []struct {
		name   string
		labels []string
		want   bool
	}{
		{"mapped label", []string{"sev1"}, true},
		{"unranked member", []string{"kind/bug"}, true},
		{"case and space insensitive", []string{" SEV1 "}, true},
		{"non-member", []string{"bug"}, false},
		{"no labels", nil, false},
	}
	for _, tc := range cases {
		if got := IssueHasPriorityLabel(tc.labels); got != tc.want {
			t.Errorf("%s: IssueHasPriorityLabel(%v) = %v, want %v", tc.name, tc.labels, got, tc.want)
		}
	}

	// The predicate answers exactly the tier's membership question: an issue
	// whose labels answer true ranks in tier 0, one that answers false does
	// not, whatever the author kind (the invariant the role-work lane's
	// priority_label key relies on).
	for _, tc := range []struct {
		labels []string
		want   bool
	}{
		{[]string{"sev1"}, true},
		{[]string{"documentation"}, false},
	} {
		issue := Issue{AuthorIsHuman: true, Labels: tc.labels}
		if tier := ActionableIssueRankOf(issue).Tier; (tier == 0) != tc.want {
			t.Errorf("IssueHasPriorityLabel(%v) disagrees with ActionableIssueRankOf tier %d", tc.labels, tier)
		}
	}
}

func TestEffectivePriorityLabels(t *testing.T) {
	resetLabelPriority(t)
	SetLabelPriorityMapping([]config.LabelPriorityConfig{
		{Label: "sev1", Priority: PriorityUrgent},
		{Label: " kind/bug ", Priority: PriorityNone},
	})
	if got := EffectivePriorityLabels(); len(got) != 2 || got[0] != "sev1" || got[1] != "kind/bug" {
		t.Fatalf("EffectivePriorityLabels with a mapping = %v, want [sev1 kind/bug] (cleaned, in config order)", got)
	}

	// An explicitly empty mapping is "nothing ranked" for the order, and
	// membership falls back to the legacy source exactly as
	// effectivePriorityLabels does.
	SetLabelPriorityMapping([]config.LabelPriorityConfig{})
	want := ActionablePriorityLabels()
	got := EffectivePriorityLabels()
	if len(got) != len(want) {
		t.Fatalf("empty mapping: EffectivePriorityLabels = %v, want the legacy set %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("empty mapping: EffectivePriorityLabels = %v, want the legacy set %v", got, want)
		}
	}
}
