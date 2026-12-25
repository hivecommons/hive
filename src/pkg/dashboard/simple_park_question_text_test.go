package dashboard

import (
	"strings"
	"testing"
)

// The un-park sweep (pkg/github, simpleParkAskedAt) finds the loop guard's
// question by these first words, also on comments that are already posted.
func TestSimpleParkQuestionKeepsItsFirstWords(t *testing.T) {
	const want = "Needs decision: workers could not move this. Close it?\n\n"
	if got := simpleUnmovedComment("Close it?"); !strings.HasPrefix(got, want) {
		t.Fatalf("question = %q, want it to start with %q", got, want)
	}
}
