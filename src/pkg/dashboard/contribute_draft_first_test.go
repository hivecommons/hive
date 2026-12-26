package dashboard

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/worksource"
)

// Off draft-first the prompt keeps the long-standing "open it ready" rule
// word for word (hivecommons/hive#22937: off is byte-identical).
func TestTaskPromptDraftFirstOffIsUnchanged(t *testing.T) {
	const legacy = "Open it ready for review, not as a draft (do not pass --draft): a draft " +
		"is auto-labelled do-not-merge/work-in-progress and cannot merge. If a PR " +
		"is already open as a draft, mark it ready for review. "
	if got := taskPromptReadyHint(false); got != legacy {
		t.Fatalf("off hint changed:\n got %q\nwant %q", got, legacy)
	}
	ref := worksource.Ref{Repo: "acme/widget", Number: 1, SourceType: "github"}
	off := buildTaskPromptForContributorWithHints(ref, "t", nil, true, "", taskPromptRepoHints{})
	if !strings.Contains(off, legacy) || strings.Contains(off, "draft-first") {
		t.Fatalf("off prompt lost the ready rule or mentions draft-first:\n%s", off)
	}
	on := buildTaskPromptForContributorWithHints(ref, "t", nil, true, "", taskPromptRepoHints{DraftFirst: true})
	if strings.Contains(on, legacy) || !strings.Contains(on, "gh pr create --draft") {
		t.Fatalf("draft-first prompt must ask for a draft and drop the ready rule:\n%s", on)
	}
}
