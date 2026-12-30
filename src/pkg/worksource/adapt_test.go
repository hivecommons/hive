package worksource

import (
	"reflect"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

// TestToGitHubIssues verifies the normalized worksource Issue fields map onto
// the github.Issue shape the scheduler consumes.
func TestToGitHubIssues(t *testing.T) {
	created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	updated := created.Add(time.Hour)
	in := []Issue{
		{
			SourceType: "linear",
			Repo:       "my-org/my-repo",
			ExternalID: "ENG-123",
			Number:     0,
			Title:      "Fix the flux capacitor",
			Author:     "doc",
			Labels:     []string{"bug", "urgent"},
			Assignees:  []string{"marty"},
			IsTracker:  true,
			Stage:      "spec",
			Priority:   "high",
			State:      "Todo",
			CreatedAt:  created,
			UpdatedAt:  updated,
			URL:        "https://linear.app/eng/issue/ENG-123",
			DependsOn: []Dependency{
				{Ref: Ref{SourceType: "linear", Repo: "my-org/my-repo", ExternalID: "ENG-100"}},
				{Ref: Ref{SourceType: "linear", Repo: "my-org/my-repo", ExternalID: "ENG-101"}, Resolved: true},
			},
		},
	}
	out := ToGitHubIssues(in)
	if len(out) != 1 {
		t.Fatalf("len = %d, want 1", len(out))
	}
	g := out[0]
	if g.Repo != "my-org/my-repo" || g.Number != 0 || g.Title != "Fix the flux capacitor" ||
		g.Author != "doc" || g.URL != "https://linear.app/eng/issue/ENG-123" {
		t.Errorf("scalar fields not mapped: %+v", g)
	}
	if len(g.Labels) != 2 || g.Labels[0] != "bug" {
		t.Errorf("labels not mapped: %v", g.Labels)
	}
	if len(g.Assignees) != 1 || g.Assignees[0] != "marty" {
		t.Errorf("assignees not mapped: %v", g.Assignees)
	}
	if !g.CreatedAt.Equal(created) || !g.UpdatedAt.Equal(updated) {
		t.Errorf("timestamps not mapped: created=%v updated=%v", g.CreatedAt, g.UpdatedAt)
	}
	if !g.IsTracker || g.Stage != "spec" || g.Priority != "high" || g.State != "Todo" {
		t.Errorf("worksource fields not mapped: %+v", g)
	}
	if len(g.DependsOn) != 2 || g.DependsOn[0].Key != "my-org/my-repo!ENG-100" || g.DependsOn[0].Resolved || !g.DependsOn[1].Resolved {
		t.Errorf("dependency edges not mapped through compatibility envelope: %+v", g.DependsOn)
	}
	wantAge := int(time.Since(created).Minutes())
	if g.AgeMinutes < wantAge-1 || g.AgeMinutes > wantAge+1 {
		t.Errorf("AgeMinutes = %d, want approximately %d", g.AgeMinutes, wantAge)
	}
	// Classification fields must stay zero — populated downstream by classify.
	if g.ComplexityTier != "" || g.ModelRec != "" || g.Lane != "" {
		t.Errorf("classification fields must be zero: %+v", g)
	}
}

func TestToGitHubIssuesUnknownOrFutureAge(t *testing.T) {
	out := ToGitHubIssues([]Issue{
		{CreatedAt: time.Time{}},
		{CreatedAt: time.Now().Add(time.Hour)},
	})
	for i, issue := range out {
		if issue.AgeMinutes != 0 {
			t.Errorf("issue %d AgeMinutes = %d, want 0", i, issue.AgeMinutes)
		}
	}
}

// TestToGitHubIssues_Empty pins that an empty input gives an empty (non-nil)
// slice so IssueResult.Items is never nil after an overlay.
func TestToGitHubIssues_Empty(t *testing.T) {
	out := ToGitHubIssues(nil)
	if out == nil || len(out) != 0 {
		t.Errorf("want empty non-nil slice, got %v", out)
	}
}

func TestToGitHubIssuesSkipsRunStages(t *testing.T) {
	out := ToGitHubIssues([]Issue{
		{SourceType: SourceTypeRun, Repo: "acme/repo", ExternalID: "run-1:spec", Title: "spec: one"},
		{SourceType: "linear", Repo: "acme/repo", ExternalID: "ENG-1", Title: "linear"},
	})
	if len(out) != 1 || out[0].ExternalID != "ENG-1" {
		t.Fatalf("run stage went through GitHub bridge: %+v", out)
	}
}

func TestListRunStages(t *testing.T) {
	in := []Issue{
		{SourceType: SourceTypeRun, Repo: "acme/repo", ExternalID: "run-1:spec", Title: "spec: one"},
		{SourceType: "linear", Repo: "acme/repo", ExternalID: "ENG-1", Title: "linear"},
	}
	got := ListRunStages(in)
	if len(got) != 1 || got[0].ExternalID != "run-1:spec" {
		t.Fatalf("ListRunStages = %+v", got)
	}
}

func TestRunStagesToGitHubIssues(t *testing.T) {
	created := time.Now().Add(-time.Hour)
	out := RunStagesToGitHubIssues([]Issue{{
		SourceType: SourceTypeRun,
		Repo:       "acme/repo",
		ExternalID: "run-1:plan",
		Title:      "plan: one",
		Labels:     []string{"hive-run", "stage/plan"},
		CreatedAt:  created,
		DependsOn: []Dependency{{
			Ref: Ref{SourceType: SourceTypeRun, Repo: "acme/repo", ExternalID: "run-1:spec"},
		}},
	}})
	if len(out) != 1 {
		t.Fatalf("len = %d, want 1", len(out))
	}
	if out[0].SourceType != SourceTypeRun || out[0].Number != 0 || out[0].DependsOn[0].Key != "acme/repo!run-1:spec" {
		t.Fatalf("projected run stage = %+v", out[0])
	}
	if out[0].AgeMinutes <= 0 {
		t.Fatalf("AgeMinutes = %d, want positive", out[0].AgeMinutes)
	}
}

// TestProjectionParityAcrossEntryPoints pins that ToGitHubIssues and
// RunStagesToGitHubIssues project a fully populated item identically
// (hivecommons/hive#28797). The fixture must set every worksource.Issue field,
// and every field the envelope shares by name must come out non-zero, so a
// field added to worksource.Issue cannot be carried on one path and silently
// zero-valued on the other or on both.
func TestProjectionParityAcrossEntryPoints(t *testing.T) {
	created := time.Now().Add(-90 * time.Minute)
	full := Issue{
		SourceType: "linear",
		Repo:       "acme/repo",
		ExternalID: "run-1:plan",
		Title:      "plan: one",
		Body:       "the body",
		Author:     "doc",
		Labels:     []string{"hive-run", "stage/plan"},
		Assignees:  []string{"marty"},
		IsTracker:  true,
		Stage:      "plan",
		Priority:   "high",
		State:      "open",
		CreatedAt:  created,
		UpdatedAt:  created.Add(time.Minute),
		URL:        "https://example.test/acme/repo/run-1",
		DependsOn: []Dependency{{
			Ref:      Ref{SourceType: SourceTypeRun, Repo: "acme/repo", ExternalID: "run-1:spec"},
			Resolved: true,
		}},
	}
	// Number is the one field a run stage cannot carry (IsRunStage requires
	// zero); TestToGitHubIssuesCarriesNumber pins it on the plain path.
	zeroOK := map[string]bool{"Number": true}
	fv := reflect.ValueOf(full)
	for i := 0; i < fv.NumField(); i++ {
		name := fv.Type().Field(i).Name
		if fv.Field(i).IsZero() && !zeroOK[name] {
			t.Fatalf("fixture leaves worksource.Issue.%s zero; populate it so the parity check covers it", name)
		}
	}

	run := full
	run.SourceType = SourceTypeRun
	plainOut := ToGitHubIssues([]Issue{full})
	runOut := RunStagesToGitHubIssues([]Issue{run})
	if len(plainOut) != 1 || len(runOut) != 1 {
		t.Fatalf("plain=%d run=%d, want 1 each", len(plainOut), len(runOut))
	}
	p, r := plainOut[0], runOut[0]
	if p.SourceType != "linear" || r.SourceType != SourceTypeRun {
		t.Fatalf("SourceType not carried: plain=%q run=%q", p.SourceType, r.SourceType)
	}
	for _, g := range []*github.Issue{&p, &r} {
		if g.AgeMinutes < 89 || g.AgeMinutes > 91 {
			t.Errorf("AgeMinutes = %d, want about 90", g.AgeMinutes)
		}
		g.AgeMinutes = 0
	}
	r.SourceType = p.SourceType
	if !reflect.DeepEqual(p, r) {
		t.Fatalf("entry points project differently:\nplain=%+v\nrun  =%+v", p, r)
	}

	gv := reflect.ValueOf(p)
	for i := 0; i < fv.NumField(); i++ {
		name := fv.Type().Field(i).Name
		if zeroOK[name] {
			continue
		}
		out := gv.FieldByName(name)
		if !out.IsValid() {
			continue // no same-named envelope field to carry it into
		}
		if out.IsZero() {
			t.Errorf("worksource.Issue.%s is set but github.Issue.%s projects as zero", name, name)
		}
	}
}

func TestToGitHubIssuesCarriesNumber(t *testing.T) {
	out := ToGitHubIssues([]Issue{{SourceType: "github", Repo: "acme/repo", ExternalID: "42", Number: 42}})
	if len(out) != 1 || out[0].Number != 42 {
		t.Fatalf("Number not carried: %+v", out)
	}
}
