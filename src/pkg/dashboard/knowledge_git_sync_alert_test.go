package dashboard

import (
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/knowledge"
)

func TestKnowledgeGitSyncAlerts_RaiseAndClear(t *testing.T) {
	s := NewServer(0, slog.New(slog.NewTextHandler(io.Discard, nil)))
	since := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	failing := knowledge.GitSourceSyncFailure{ID: "sha256:abc", Name: "team-docs", URL: "https://example.com/org/docs.git", FailingSince: since}
	id := knowledgeGitSyncAlertPrefix + failing.ID
	s.AddSystemAlert("unrelated", "error", "keep me")

	// No source past the threshold: no warning.
	s.applyKnowledgeGitSyncAlerts(nil)
	if a, ok := findSystemAlert(s, id); ok {
		t.Fatalf("no failing source must not warn, got %+v", a)
	}

	s.applyKnowledgeGitSyncAlerts([]knowledge.GitSourceSyncFailure{failing})
	a, ok := findSystemAlert(s, id)
	if !ok || a.Severity != "warning" || !strings.Contains(a.Message, "team-docs") || !strings.Contains(a.Message, "2026-11-29T10:00:00Z") {
		t.Fatalf("alert = %+v (present %v), want a warning naming team-docs and its failing-since time", a, ok)
	}

	// Recovery or disconnect both drop the source from the failure set.
	s.applyKnowledgeGitSyncAlerts(nil)
	if a, ok := findSystemAlert(s, id); ok {
		t.Fatalf("warning must clear once the source is no longer failing, got %+v", a)
	}
	if _, ok := findSystemAlert(s, "unrelated"); !ok {
		t.Fatalf("clearing git sync warnings must leave other alerts alone")
	}
}

// With knowledge disabled the reconcile pass must still clear a stale warning.
func TestKnowledgeGitSyncAlerts_ClearedWithoutKnowledge(t *testing.T) {
	s := NewServer(0, slog.New(slog.NewTextHandler(io.Discard, nil)))
	id := knowledgeGitSyncAlertPrefix + "sha256:abc"
	s.AddSystemAlert(id, "warning", "stale")

	s.reconcileKnowledgeGitSyncAlerts()
	if a, ok := findSystemAlert(s, id); ok {
		t.Fatalf("warning must clear when no knowledge API is wired, got %+v", a)
	}
}
