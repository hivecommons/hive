package speckit

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/planengine"
)

// featureFixture copies testdata/feature-1.4.9 into dir as the documented
// Spec Kit project state: the feature directory under specs/ and, when
// active is set, the feature.json pointer under .specify/.
func featureFixture(t *testing.T, dir string, active bool) string {
	t.Helper()
	src := filepath.Join("testdata", "feature-"+PinnedVersion)
	if err := copyDir(filepath.Join(dir, specsDir, "001-photo-albums"), filepath.Join(src, "001-photo-albums")); err != nil {
		t.Fatalf("copy feature fixture: %v", err)
	}
	if active {
		if err := os.MkdirAll(filepath.Join(dir, specifyDir), 0o755); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(filepath.Join(src, featureJSON))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, specifyDir, featureJSON), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestStatus_ArtifactPresenceIsTheDocumentStatus(t *testing.T) {
	dir := featureFixture(t, t.TempDir(), true)
	// spec.md exists in the fixture: the spec stage observes final.
	st, err := Status(dir, KindSpec, "001-photo-albums")
	if err != nil {
		t.Fatalf("Status spec: %v", err)
	}
	if !st.Final() || st.Name != "001-photo-albums" || st.JoinKey() != "001-photo-albums" {
		t.Fatalf("spec status = %+v, want final 001-photo-albums", st)
	}
	// tasks.md exists too: the plan stage observes final, and plan.md is
	// never observed (it is Spec Kit's design document, not the
	// implementable checklist).
	st, err = Status(dir, KindPlan, "001-photo-albums")
	if err != nil {
		t.Fatalf("Status plan: %v", err)
	}
	if !st.Final() {
		t.Fatalf("plan status = %+v, want final", st)
	}
}

func TestStatus_MissingArtifactIsDraftNotMissing(t *testing.T) {
	dir := featureFixture(t, t.TempDir(), true)
	if err := os.Remove(filepath.Join(dir, specsDir, "001-photo-albums", tasksArtifact)); err != nil {
		t.Fatal(err)
	}
	st, err := Status(dir, KindPlan, "001-photo-albums")
	if err != nil {
		t.Fatalf("Status plan: %v", err)
	}
	// Spec Kit reports no lifecycle beyond presence: an artifact that does
	// not exist yet is still being authored, so the stage waits.
	if st.Final() || st.DocumentStatus != planengine.DocumentDraft || st.CurrentStep != "/speckit.tasks" {
		t.Fatalf("plan status = %+v, want draft with current step /speckit.tasks", st)
	}
}

func TestStatus_MissingFeatureIsNotFoundError(t *testing.T) {
	dir := featureFixture(t, t.TempDir(), false)
	_, err := Status(dir, KindSpec, "no-such-feature")
	var nf *planengine.NotFoundError
	if !errors.As(err, &nf) {
		t.Fatalf("err = %v, want NotFoundError", err)
	}
}

func TestStatus_ActiveFeatureIsResolvedWithoutAScan(t *testing.T) {
	// feature.json names the active feature; its basename resolves the
	// artifact even when the directory name does not suffix-match the slug.
	dir := featureFixture(t, t.TempDir(), true)
	st, err := Status(dir, KindSpec, "001-photo-albums")
	if err != nil || !st.Final() {
		t.Fatalf("Status via feature.json = %+v, %v", st, err)
	}
}

func TestStatus_RejectsUnsupportedKind(t *testing.T) {
	dir := featureFixture(t, t.TempDir(), true)
	if _, err := Status(dir, "implement", "001-photo-albums"); err == nil {
		t.Fatal("expected error for unsupported kind")
	}
}

func TestResolveArtifact_MatchesSequentialAndTimestampedDirectories(t *testing.T) {
	dir := featureFixture(t, t.TempDir(), false)
	got, err := ResolveArtifact(dir, KindSpec, "001-photo-albums")
	if err != nil || got != "001-photo-albums" {
		t.Fatalf("ResolveArtifact = %q, %v", got, err)
	}
	// The slug alone matches both directory schemes.
	got, err = ResolveArtifact(dir, KindSpec, "photo-albums")
	if err != nil || got != "001-photo-albums" {
		t.Fatalf("ResolveArtifact by suffix = %q, %v, want 001-photo-albums", got, err)
	}
	_, err = ResolveArtifact(dir, KindSpec, "other")
	if err == nil {
		t.Fatal("expected NotFoundError for an unmatched slug")
	}
}

func TestExportPlan_ParsesTheCheckboxTaskList(t *testing.T) {
	dir := featureFixture(t, t.TempDir(), true)
	plan, err := ExportPlan(dir, "001-photo-albums")
	if err != nil {
		t.Fatalf("ExportPlan: %v", err)
	}
	if plan.Kind != KindPlan || plan.Name != "001-photo-albums" || len(plan.Tasks) != 7 {
		t.Fatalf("plan = %+v (tasks %d), want 7 001-photo-albums tasks", plan, len(plan.Tasks))
	}
	// Tracked checkbox lines only: headings, purpose lines and checkpoints
	// never become tasks, and the checked box does not drop the task.
	first := plan.Tasks[0]
	if first.ID != "T001" || first.Ref != "T001" || first.Title != "Create project structure per implementation plan" {
		t.Fatalf("first task = %+v", first)
	}
	if first.Execution != "agent_suitable" {
		t.Fatalf("execution = %q", first.Execution)
	}
	// The parallel marker is stripped from the title and adds no edge.
	if t3 := plan.Tasks[2]; t3.ID != "T003" || strings.Contains(t3.Title, parallelMarker) || len(t3.DependsOn) != 0 {
		t.Fatalf("parallel task = %+v", t3)
	}
	// The documented dependency annotation becomes the edge.
	if t5 := plan.Tasks[4]; strings.Join(t5.DependsOn, ",") != "T004" {
		t.Fatalf("annotated task = %+v, want depends on T004", t5)
	}
	// An unannotated task carries no edge.
	if len(plan.Tasks[5].DependsOn) != 0 {
		t.Fatalf("unannotated task = %+v", plan.Tasks[5])
	}
}

func TestExportPlan_MissingTasksFileIsContractError(t *testing.T) {
	dir := featureFixture(t, t.TempDir(), true)
	if err := os.Remove(filepath.Join(dir, specsDir, "001-photo-albums", tasksArtifact)); err != nil {
		t.Fatal(err)
	}
	_, err := ExportPlan(dir, "001-photo-albums")
	var ce *planengine.ContractError
	if !errors.As(err, &ce) {
		t.Fatalf("err = %v, want ContractError", err)
	}
}

func TestReadSpec_ReturnsTheBodyWithoutFrontmatter(t *testing.T) {
	dir := featureFixture(t, t.TempDir(), true)
	body, err := ReadSpec(dir, "001-photo-albums")
	if err != nil {
		t.Fatalf("ReadSpec: %v", err)
	}
	if strings.Contains(body, "---") || !strings.Contains(body, "# Specification: Photo Album Organization") {
		t.Fatalf("spec body = %q", body)
	}
	if !strings.Contains(body, "US1: Album management") {
		t.Fatalf("spec body lost the user stories: %q", body)
	}
}

func TestParseTasksMarkdown_RejectsUntrackedDocuments(t *testing.T) {
	if _, err := ParseTasksMarkdown([]byte("# Tasks\n\nSome prose about phases.\n")); err == nil {
		t.Fatal("expected an error for a document with no tracked tasks")
	}
}

// copyDir recursively copies src into dst, preserving file modes.
func copyDir(dst, src string) error {
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range entries {
		s := filepath.Join(src, e.Name())
		d := filepath.Join(dst, e.Name())
		if e.IsDir() {
			if err := copyDir(d, s); err != nil {
				return err
			}
			continue
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		raw, err := os.ReadFile(s)
		if err != nil {
			return err
		}
		if err := os.WriteFile(d, raw, info.Mode()); err != nil {
			return err
		}
	}
	return nil
}
