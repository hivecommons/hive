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
	for _, want := range []string{"Do NOT append", SessionNotesDir + "<pr-number>.md", "out of the repository"} {
		if !strings.Contains(SessionNotesRule, want) {
			t.Errorf("SessionNotesRule missing %q: %s", want, SessionNotesRule)
		}
	}
	for _, want := range []string{"never delete another session's notes", "keep every entry from the base branch", SessionNotesDir} {
		if !strings.Contains(SessionNotesRebaseRule, want) {
			t.Errorf("SessionNotesRebaseRule missing %q: %s", want, SessionNotesRebaseRule)
		}
	}
	if !strings.HasSuffix(SessionNotesDir, "/") {
		t.Errorf("SessionNotesDir %q must be a directory", SessionNotesDir)
	}
}
