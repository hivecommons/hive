package scheduler

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#23238: an issue carrying a standing accepted un-park
// decision passes that decision into the issue kick under the issue's row; an
// issue without one gets no such line.
func TestFormatIssueList_UnparkDecisionHint(t *testing.T) {
	s := newSchedulerWithIoscan(false)
	issues := []github.Issue{
		{
			Repo:           "projectbluefin/media-writer",
			Number:         487,
			Title:          "Upstream watch scope",
			AgeMinutes:     15,
			Labels:         []string{"approved-direction"},
			UnparkDecision: "B: Leave the watch as it is. Close this issue as complete.",
		},
		{
			Repo:       "projectbluefin/media-writer",
			Number:     488,
			Title:      "Unrelated follow-up",
			AgeMinutes: 10,
			Labels:     []string{"bug"},
		},
	}
	out, _ := s.formatIssueListWithPolicy(issues)
	want := "↳ A maintainer decided this issue: option B: Leave the watch as it is. Close this issue as complete. " +
		"Carry out exactly that. If it says to close the issue, close it with `hive-open-issue close` and cite the decision. " +
		"Do not re-park it or block it for the question it already answered."
	if strings.Count(out, want) != 1 {
		t.Fatalf("unpark decision hint missing or repeated:\n%s", out)
	}
	if idx := strings.Index(out, want); idx < strings.Index(out, "#487") || idx > strings.Index(out, "#488") {
		t.Fatalf("hint not under issue #487:\n%s", out)
	}
}
