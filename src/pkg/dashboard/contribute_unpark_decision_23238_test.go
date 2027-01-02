package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/worksource"
)

// hivecommons/hive#23238: an issue with a standing accepted un-park decision
// tells the next contributor agent the chosen option and to carry it out
// (including closing with `hive-open-issue close` when the option says so).
// An issue without a standing decision (none, or superseded by a later
// maintainer comment) gets no such line.

func TestContributorTaskPromptIncludesStandingUnparkDecision(t *testing.T) {
	const decision = "B: Leave the watch as it is. Close this issue as complete."
	const wantLine = "A maintainer decided this issue: option B: Leave the watch as it is. Close this issue as complete. " +
		"Carry out exactly that. If it says to close the issue, close it with `hive-open-issue close` and cite the decision. " +
		"Do not re-park it or block it for the question it already answered."

	t.Run("prompt builder", func(t *testing.T) {
		ref := worksource.Ref{Repo: "projectbluefin/media-writer", Number: 487, SourceType: "github"}
		plain := buildTaskPromptForContributorWithHints(ref, "Upstream watch scope", nil, false, "", taskPromptRepoHints{})
		if strings.Contains(plain, "A maintainer decided this issue:") {
			t.Fatalf("plain prompt must not include a maintainer decision:\n%s", plain)
		}
		withDecision := buildTaskPromptForContributorWithHints(ref, "Upstream watch scope", nil, false, "", taskPromptRepoHints{UnparkDecision: decision})
		if !strings.Contains(withDecision, wantLine) {
			t.Fatalf("prompt missing maintainer decision line %q:\n%s", wantLine, withDecision)
		}
	})

	t.Run("selectTask threads unpark_decision into assigned prompt", func(t *testing.T) {
		hub, server := covK2Hub(t)
		hub.closeCapabilities = map[string]closeCapabilityObservation{
			closeCapabilityKey("myorg/repo1", "alice"): {allowed: true, verified: time.Now()},
		}
		decided := intgIssue(487, "Upstream watch scope", "hive[bot]", nil)
		decided["labels"] = []any{"approved-direction"}
		decided["unpark_decision"] = decision
		setStatusIssues(server, decided)

		task := hub.selectTask(&ContributorConnection{
			profile: &ContributorProfile{
				GitHubUsername: "alice",
				ContributorID:  "c-alice",
				TrustTier:      "contributor",
			},
			lastPong: time.Now(),
		})
		if task == nil || task.Type != "task_assign" || task.Number != 487 {
			t.Fatalf("expected task_assign for #487, got %+v", task)
		}
		if !strings.Contains(task.Prompt, wantLine) {
			t.Fatalf("assigned prompt missing maintainer decision line:\n%s", task.Prompt)
		}
	})

	t.Run("selectTask omits decision line when cleared by later maintainer comment", func(t *testing.T) {
		hub, server := covK2Hub(t)
		cleared := intgIssue(488, "Upstream watch scope", "hive[bot]", nil)
		cleared["labels"] = []any{"approved-direction"}
		setStatusIssues(server, cleared)

		task := hub.selectTask(&ContributorConnection{
			profile: &ContributorProfile{
				GitHubUsername: "bob",
				ContributorID:  "c-bob",
				TrustTier:      "contributor",
			},
			lastPong: time.Now(),
		})
		if task == nil || task.Type != "task_assign" || task.Number != 488 {
			t.Fatalf("expected task_assign for #488, got %+v", task)
		}
		if strings.Contains(task.Prompt, "A maintainer decided this issue:") {
			t.Fatalf("prompt must omit decision line when unpark_decision is empty:\n%s", task.Prompt)
		}
	})
}
