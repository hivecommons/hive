package dashboard

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/fixqueue"
)

// A contributor relay's gh wrapper refuses both `gh run rerun` and the re-run
// POST, so the fix-pr instruction must say a refusal is final.
func TestFixPRInstructionRefusedRerunIsFinal(t *testing.T) {
	text := fixPRInstruction([]WSFixPR{{Repo: "o/r", Number: 1, HeadSHA: "0123456789abcdef", FailingChecks: []string{"forge-live (forgejo)"}}}, fixqueue.ModeBoundary)
	for _, want := range []string{
		"If your gh refuses the re-run",
		"do not try another route",
		"unless a comment on this head already names it",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("fix-pr instruction lacks %q", want)
		}
	}
}
