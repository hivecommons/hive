package stagelabels

import (
	"strings"
	"testing"
)

// hivecommons/hive#20678: per-PR notes stay out of shared files, and a
// rework never deletes another session's notes.
func TestSessionNotesRules(t *testing.T) {
	for _, f := range SharedSessionNotesFiles {
		if !strings.Contains(SessionNotesRule, f) {
			t.Errorf("SessionNotesRule does not name the shared file %q: %s", f, SessionNotesRule)
		}
	}
	for _, want := range []string{"Do NOT append", SessionNotesFile, "out of the repository", "even where the repository's own AGENTS.md or CLAUDE.md"} {
		if !strings.Contains(SessionNotesRule, want) {
			t.Errorf("SessionNotesRule missing %q: %s", want, SessionNotesRule)
		}
	}
	for _, want := range []string{"never delete another session's notes", "keep every entry from the base branch", SessionNotesFile, "leave notes a person or another agent wrote exactly as they are"} {
		if !strings.Contains(SessionNotesRebaseRule, want) {
			t.Errorf("SessionNotesRebaseRule missing %q: %s", want, SessionNotesRebaseRule)
		}
	}
	// The per-PR file is keyed by something known before the push: a new
	// PR has no number until hive-open-pr has opened it.
	if strings.Contains(SessionNotesFile, "pr-number") || !strings.HasPrefix(SessionNotesFile, SessionNotesDir) {
		t.Errorf("SessionNotesFile %q must be keyed by the branch, under %q", SessionNotesFile, SessionNotesDir)
	}
	if !strings.HasSuffix(SessionNotesDir, "/") {
		t.Errorf("SessionNotesDir %q must be a directory", SessionNotesDir)
	}
}
