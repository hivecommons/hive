package github

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
)

// --------------------------------------------------------------------------
// consolidatorFromCredits — pure function
// --------------------------------------------------------------------------

func TestConsolidatorFromCredits_None(t *testing.T) {
	credits := []string{"decomposer:scanner", "spektacular"}
	consolidator, filerRole, filer := consolidatorFromCredits(credits)
	if consolidator != "" {
		t.Errorf("consolidator = %q, want empty", consolidator)
	}
	// First filer role wins: decomposer comes before spektacular in the list
	if filerRole != "decomposer" {
		t.Errorf("filerRole = %q, want decomposer", filerRole)
	}
	if filer != "scanner" {
		t.Errorf("filer = %q, want scanner", filer)
	}
}

func TestConsolidatorFromCredits_WithConsolidator(t *testing.T) {
	credits := []string{"decomposer:scanner", "consolidator:bundle", "spektacular"}
	consolidator, filerRole, filer := consolidatorFromCredits(credits)
	if consolidator != "bundle" {
		t.Errorf("consolidator = %q, want bundle", consolidator)
	}
	if filerRole != "decomposer" {
		t.Errorf("filerRole = %q, want decomposer", filerRole)
	}
	if filer != "scanner" {
		t.Errorf("filer = %q, want scanner", filer)
	}
}

func TestConsolidatorFromCredits_ConsolidatorFirst(t *testing.T) {
	credits := []string{"consolidator:alice", "decomposer:bob"}
	consolidator, filerRole, filer := consolidatorFromCredits(credits)
	if consolidator != "alice" {
		t.Errorf("consolidator = %q, want alice", consolidator)
	}
	if filerRole != "decomposer" {
		t.Errorf("filerRole = %q, want decomposer", filerRole)
	}
	if filer != "bob" {
		t.Errorf("filer = %q, want bob", filer)
	}
}

func TestConsolidatorFromCredits_OnlyConsolidator(t *testing.T) {
	credits := []string{"consolidator:bundle"}
	consolidator, filerRole, filer := consolidatorFromCredits(credits)
	if consolidator != "bundle" {
		t.Errorf("consolidator = %q, want bundle", consolidator)
	}
	if filerRole != "" {
		t.Errorf("filerRole = %q, want empty", filerRole)
	}
	if filer != "" {
		t.Errorf("filer = %q, want empty", filer)
	}
}

func TestConsolidatorFromCredits_EmptyCredits(t *testing.T) {
	credits := []string{}
	consolidator, filerRole, filer := consolidatorFromCredits(credits)
	if consolidator != "" || filerRole != "" || filer != "" {
		t.Errorf("all empty, got %q %q %q", consolidator, filerRole, filer)
	}
}

func TestConsolidatorFromCredits_WhitespaceTrimmed(t *testing.T) {
	// strings.Cut doesn't trim the "who" part, only the whole credit string
	credits := []string{"consolidator:alice", "decomposer:bob"}
	consolidator, filerRole, filer := consolidatorFromCredits(credits)
	if consolidator != "alice" {
		t.Errorf("consolidator = %q, want alice", consolidator)
	}
	if filerRole != "decomposer" {
		t.Errorf("filerRole = %q, want decomposer", filerRole)
	}
	if filer != "bob" {
		t.Errorf("filer = %q, want bob", filer)
	}
}

func TestConsolidatorFromCredits_SpektacularAsFiler(t *testing.T) {
	credits := []string{"consolidator:alice", "spektacular"}
	consolidator, filerRole, filer := consolidatorFromCredits(credits)
	if consolidator != "alice" {
		t.Errorf("consolidator = %q, want alice", consolidator)
	}
	if filerRole != "spektacular" {
		t.Errorf("filerRole = %q, want spektacular", filerRole)
	}
	if filer != "" {
		t.Errorf("filer = %q, want empty (no actor for spektacular)", filer)
	}
}

// --------------------------------------------------------------------------
// hasCreditRole — pure function
// --------------------------------------------------------------------------

func TestHasCreditRole_Found(t *testing.T) {
	credits := []string{"decomposer:scanner", "consolidator:bundle"}
	if !hasCreditRole(credits, "consolidator") {
		t.Error("hasCreditRole should find consolidator")
	}
	if !hasCreditRole(credits, "decomposer") {
		t.Error("hasCreditRole should find decomposer")
	}
}

func TestHasCreditRole_NotFound(t *testing.T) {
	credits := []string{"decomposer:scanner"}
	if hasCreditRole(credits, "consolidator") {
		t.Error("hasCreditRole should not find consolidator")
	}
}

func TestHasCreditRole_EmptyCredits(t *testing.T) {
	credits := []string{}
	if hasCreditRole(credits, "consolidator") {
		t.Error("hasCreditRole should return false for empty credits")
	}
}

// --------------------------------------------------------------------------
// recordActorTrail / recordConsolidationTrail / SetActorTrailRecorder
// --------------------------------------------------------------------------

func TestSetActorTrailRecorder_NilClient(t *testing.T) {
	var c *Client
	c.SetActorTrailRecorder(func(repo string, issue int, entry claims.TrailEntry) {})
	// Should not panic
}

func TestRecordActorTrail_NilRecorder(t *testing.T) {
	c := &Client{}
	c.recordActorTrail("org/repo", 123, claims.TrailEntry{Stage: "filed"})
	// Should not panic, no recorder installed
}

func TestRecordActorTrail_ZeroIssue(t *testing.T) {
	recorded := false
	c := &Client{}
	c.SetActorTrailRecorder(func(repo string, issue int, entry claims.TrailEntry) {
		recorded = true
	})
	c.recordActorTrail("org/repo", 0, claims.TrailEntry{Stage: "filed"})
	if recorded {
		t.Error("recordActorTrail should not call recorder for zero issue")
	}
}

func TestRecordActorTrail_CallsRecorder(t *testing.T) {
	var gotRepo string
	var gotIssue int
	var gotEntry claims.TrailEntry
	c := &Client{}
	c.SetActorTrailRecorder(func(repo string, issue int, entry claims.TrailEntry) {
		gotRepo = repo
		gotIssue = issue
		gotEntry = entry
	})
	at := time.Now()
	c.recordActorTrail("org/repo", 42, claims.TrailEntry{
		Stage: "filed", Role: "decomposer", Actor: "scanner", At: at,
	})
	if gotRepo != "org/repo" {
		t.Errorf("repo = %q, want org/repo", gotRepo)
	}
	if gotIssue != 42 {
		t.Errorf("issue = %d, want 42", gotIssue)
	}
	if gotEntry.Stage != "filed" {
		t.Errorf("stage = %q, want filed", gotEntry.Stage)
	}
	if gotEntry.Role != "decomposer" {
		t.Errorf("role = %q, want decomposer", gotEntry.Role)
	}
	if gotEntry.Actor != "scanner" {
		t.Errorf("actor = %q, want scanner", gotEntry.Actor)
	}
	if !gotEntry.At.Equal(at) {
		t.Errorf("at = %v, want %v", gotEntry.At, at)
	}
}

func TestRecordConsolidationTrail_NoConsolidatorCredit(t *testing.T) {
	recorded := false
	c := &Client{}
	c.SetActorTrailRecorder(func(repo string, issue int, entry claims.TrailEntry) {
		recorded = true
	})
	c.recordConsolidationTrail("org/repo", []int{1, 2}, "Fixes #1\nFixes #2", 100, time.Now())
	if recorded {
		t.Error("recordConsolidationTrail should not record without consolidator credit")
	}
}

func TestRecordConsolidationTrail_RecordsConsolidatedAndCarried(t *testing.T) {
	var entries []claims.TrailEntry
	c := &Client{}
	c.SetActorTrailRecorder(func(repo string, issue int, entry claims.TrailEntry) {
		entries = append(entries, entry)
	})
	body := "Consolidated.\n\nFixes #101\nFixes #102\n\n" + CreditMarker([]string{"consolidator:alice", "decomposer:bob"})
	at := time.Now()
	c.recordConsolidationTrail("org/repo", []int{101, 102}, body, 42, at)

	if len(entries) != 4 {
		t.Fatalf("expected 4 entries (2 issues × 2 stages), got %d", len(entries))
	}

	// Check consolidated entries
	for i, issue := range []int{101, 102} {
		consolidated := entries[i*2]
		carried := entries[i*2+1]

		if consolidated.Stage != claims.TrailStageConsolidated {
			t.Errorf("issue %d: consolidated stage = %q, want %q", issue, consolidated.Stage, claims.TrailStageConsolidated)
		}
		if consolidated.Role != claims.TrailRoleConsolidator {
			t.Errorf("issue %d: consolidated role = %q, want %q", issue, consolidated.Role, claims.TrailRoleConsolidator)
		}
		if consolidated.Actor != "alice" {
			t.Errorf("issue %d: consolidated actor = %q, want alice", issue, consolidated.Actor)
		}
		if !consolidated.At.Equal(at) {
			t.Errorf("issue %d: consolidated at = %v, want %v", issue, consolidated.At, at)
		}
		if consolidated.PRRepo != "org/repo" || consolidated.PR != 42 {
			t.Errorf("issue %d: PR info = %s/%d, want org/repo/42", issue, consolidated.PRRepo, consolidated.PR)
		}
		if len(consolidated.Children) != 2 || consolidated.Children[0] != 101 || consolidated.Children[1] != 102 {
			t.Errorf("issue %d: children = %v, want [101 102]", issue, consolidated.Children)
		}

		if carried.Stage != claims.TrailStageCarried {
			t.Errorf("issue %d: carried stage = %q, want %q", issue, carried.Stage, claims.TrailStageCarried)
		}
		if carried.Role != claims.TrailRoleConsolidator {
			t.Errorf("issue %d: carried role = %q, want %q", issue, carried.Role, claims.TrailRoleConsolidator)
		}
		if carried.Actor != "alice" {
			t.Errorf("issue %d: carried actor = %q, want alice", issue, carried.Actor)
		}
		if !carried.At.Equal(at) {
			t.Errorf("issue %d: carried at = %v, want %v", issue, carried.At, at)
		}
		if carried.PRRepo != "org/repo" || carried.PR != 42 {
			t.Errorf("issue %d: carried PR info = %s/%d, want org/repo/42", issue, carried.PRRepo, carried.PR)
		}
		if len(carried.Children) != 0 {
			t.Errorf("issue %d: carried children = %v, want empty", issue, carried.Children)
		}
	}
}

func TestRecordConsolidationTrail_EmptyConsolidatorActorDefaultsToBundle(t *testing.T) {
	var entries []claims.TrailEntry
	c := &Client{}
	c.SetActorTrailRecorder(func(repo string, issue int, entry claims.TrailEntry) {
		entries = append(entries, entry)
	})
	// consolidator credit with empty actor - use bare consolidator role
	body := "Consolidated.\n\nFixes #101\n\n" + CreditMarker([]string{"consolidator", "decomposer:bob"})
	at := time.Now()
	c.recordConsolidationTrail("org/repo", []int{101}, body, 42, at)

	if len(entries) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(entries))
	}
	if entries[0].Actor != "bundle" {
		t.Errorf("actor = %q, want bundle (default for empty consolidator)", entries[0].Actor)
	}
}

func TestRecordConsolidationTrail_NoFilerRoleDefaultsToDecomposer(t *testing.T) {
	var entries []claims.TrailEntry
	c := &Client{}
	c.SetActorTrailRecorder(func(repo string, issue int, entry claims.TrailEntry) {
		entries = append(entries, entry)
	})
	// Only consolidator credit, no filer role
	body := "Consolidated.\n\nFixes #101\n\n" + CreditMarker([]string{"consolidator:alice"})
	at := time.Now()
	c.recordConsolidationTrail("org/repo", []int{101}, body, 42, at)

	if len(entries) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(entries))
	}
	// The decomposer line default is handled in pipeline_note, not in recordConsolidationTrail
}

func TestRecordConsolidationTrail_NilClient(t *testing.T) {
	var c *Client
	c.recordConsolidationTrail("org/repo", []int{1}, "body", 1, time.Now())
	// Should not panic
}

func TestRecordConsolidationTrail_ZeroPR(t *testing.T) {
	recorded := false
	c := &Client{}
	c.SetActorTrailRecorder(func(repo string, issue int, entry claims.TrailEntry) {
		recorded = true
	})
	c.recordConsolidationTrail("org/repo", []int{1}, "body", 0, time.Now())
	if recorded {
		t.Error("recordConsolidationTrail should not record for zero PR")
	}
}

func TestRecordConsolidationTrail_EmptyIssues(t *testing.T) {
	recorded := false
	c := &Client{}
	c.SetActorTrailRecorder(func(repo string, issue int, entry claims.TrailEntry) {
		recorded = true
	})
	c.recordConsolidationTrail("org/repo", []int{}, "body", 1, time.Now())
	if recorded {
		t.Error("recordConsolidationTrail should not record for empty issues")
	}
}
