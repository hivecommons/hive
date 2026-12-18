package github

import (
	"strings"
	"testing"
)

// A consolidation PR carries the trail visibly, from the same credit marker
// and Fixes lines its body already holds, so a reviewer sees the middle
// stages without opening the child issues.
func TestWithPipelineNoteRendersConsolidatorTrail(t *testing.T) {
	body := "Consolidated family.\n\nFixes #101\nFixes #102\n\n" + CreditMarker([]string{"spektacular", "decomposer:scanner", "consolidator:bundle"})
	got := WithPipelineNote(body)
	if !strings.Contains(got, "### Pipeline") {
		t.Fatalf("pipeline section missing:\n%s", got)
	}
	if !strings.Contains(got, "consolidated by consolidator: bundle") {
		t.Fatalf("consolidator line missing:\n%s", got)
	}
	if !strings.Contains(got, "filed by decomposer scanner") {
		t.Fatalf("decomposer line missing:\n%s", got)
	}
	if !strings.Contains(got, "#101, #102") {
		t.Fatalf("child issue line missing:\n%s", got)
	}
	// Idempotent: the note is written once.
	if again := WithPipelineNote(got); again != got {
		t.Fatalf("second call changed the body:\n%s", again)
	}
}

// An ordinary PR body is returned unchanged.
func TestWithPipelineNoteLeavesOrdinaryPRAlone(t *testing.T) {
	body := "Fix the widget.\n\nFixes #8\n"
	if got := WithPipelineNote(body); got != body {
		t.Fatalf("ordinary body changed to:\n%s", got)
	}
}
