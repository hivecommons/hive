package blocker

import (
	"testing"
	"time"
)

// hivecommons/hive#25426: a scanner on #25097 wrote that it could not push
// to another contributor's branch; that is not the App lacking contents: write.
func TestInferForeignBranchIsNotRepoWrite(t *testing.T) {
	for _, text := range []string{
		"Not starting an implementation PR: this is a review finding on #24942, which is open (changes requested) and already edits `api_knowledge.go` and `mcp_knowledge.go`. A separate fix PR would conflict with it and I cannot push to the author's branch.",
		"the hive cannot push to this fork's branch, so it will not adopt it",
		"needs-human: the App cannot push to the contributor's fork",
	} {
		if k, ok := Infer(text); ok {
			t.Errorf("Infer(%q) = %q; want none", text, k)
		}
		if b, ok := Detect(text, time.Date(2026, 12, 18, 7, 5, 25, 0, time.UTC)); ok {
			t.Errorf("Detect(%q) = %q; want none", text, b.Kind)
		}
	}
}

func TestInferRepoWriteStillMatchesRepository(t *testing.T) {
	for _, text := range []string{
		"needs-human: the App cannot push to the upstream repository",
		"The App cannot push to this repo.",
		"The App lacks the contents: write permission here.",
	} {
		if k, ok := Infer(text); !ok || k != CapabilityRepoWrite {
			t.Errorf("Infer(%q) = %q, %v; want %q", text, k, ok, CapabilityRepoWrite)
		}
	}
}
