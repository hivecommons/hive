package review

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#20678: the review-fix rework prompt keeps per-PR notes out
// of shared files and never deletes another session's notes.
func TestBuildFixPromptCarriesSessionNotesRules(t *testing.T) {
	pr := dispatchPR("sha1")
	msg := BuildFixPrompt(pr, changesRequestedFor(pr), 1, 3)
	for _, want := range []string{stagelabels.SessionNotesRule, stagelabels.SessionNotesRebaseRule} {
		if !strings.Contains(msg, want) {
			t.Errorf("fix prompt missing %q:\n%s", want, msg)
		}
	}
}
