package dashboard

import (
	"strings"
	"testing"
)

// The 085 question for a skip no pass cures names what a person does,
// not the generic "A person must decide (…)".
func TestDecisionForPRNamesStackedAndEmptyPRSkips(t *testing.T) {
	it := StageTrackerItem{Repo: "acme/widgets", Number: 2110, Kind: "pr", Stage: trackerNumberNeedsDecision, Head: "0123456789ab", Reason: "person-pr-base"}
	d := decisionForPR(it, nil, "", false)
	if d == nil {
		t.Fatal("no decision for person-pr-base at 085")
	}
	if strings.HasPrefix(d.Question, "A person must decide (") || !strings.Contains(d.Question, "head branch of another pull request") || !strings.Contains(d.Question, "merge-method/merge") {
		t.Fatalf("person-pr-base question = %q", d.Question)
	}
	if !strings.Contains(d.Blocker, "refuses this PR on every pass") {
		t.Fatalf("person-pr-base blocker = %q", d.Blocker)
	}
	if d.BlockerReason != "person-pr-base" {
		t.Fatalf("person-pr-base blocker reason = %q", d.BlockerReason)
	}

	it.Reason = "empty-diff"
	d = decisionForPR(it, nil, "", false)
	if d == nil {
		t.Fatal("no decision for empty-diff at 085")
	}
	if strings.HasPrefix(d.Question, "A person must decide (") || !strings.Contains(d.Question, "changes no files") || !strings.Contains(d.Question, "Close it") {
		t.Fatalf("empty-diff question = %q", d.Question)
	}
	if !strings.Contains(d.Blocker, "lists no files") {
		t.Fatalf("empty-diff blocker = %q", d.Blocker)
	}
}
