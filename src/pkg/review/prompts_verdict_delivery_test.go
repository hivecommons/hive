package review

import (
	"strings"
	"testing"
)

// The kick is the only place the reviewer learns how to deliver its verdict.
// For 24h it demanded a JSON object and never said where to put it, so every
// verdict was printed to a terminal and discarded. These assertions exist so
// that cannot silently regress.
func TestKickTellsReviewerHowToDeliverTheVerdict(t *testing.T) {
	pr := PullRequest{Repo: "projectbluefin/common", Number: 1121, HeadSHA: "abc123"}

	t.Run("posting comments", func(t *testing.T) {
		got := BuildPerspectivePromptWith(PerspectiveCorrectness, pr, PromptOptions{PostComments: true, AcknowledgeNoFindings: true})
		if !strings.Contains(got, "--verdict-file") {
			t.Fatalf("kick never tells the agent to hand over the verdict:\n%s", got)
		}
		if !strings.Contains(got, "hive-review 1121 --repo projectbluefin/common --comment --body-file") {
			t.Fatalf("kick lost the comment command:\n%s", got)
		}
	})

	t.Run("skipping comments still records", func(t *testing.T) {
		got := BuildPerspectivePromptWith(PerspectiveCorrectness, pr, PromptOptions{PostComments: true, AcknowledgeNoFindings: false})
		if !strings.Contains(got, "--record-verdict") {
			t.Fatalf("a perspective that skips the comment is never told to record its verdict:\n%s", got)
		}
	})

	t.Run("comments disabled entirely", func(t *testing.T) {
		got := BuildPerspectivePromptWith(PerspectiveCorrectness, pr, PromptOptions{PostComments: false})
		if !strings.Contains(got, "hive-review 1121 --repo projectbluefin/common --record-verdict --verdict-file") {
			t.Fatalf("comments-off prompt must record the verdict:\n%s", got)
		}
		if strings.Contains(got, "--comment --body-file") {
			t.Fatalf("comments-off prompt must not request a comment:\n%s", got)
		}
	})
	t.Run("comments disabled with review bots", func(t *testing.T) {
		got := BuildPerspectivePromptWith(PerspectiveCorrectness, pr, PromptOptions{ReviewBotLogins: []string{"example-bot"}})
		if !strings.Contains(got, "in your verdict summary") || strings.Contains(got, "Your review comment is the only place") {
			t.Fatalf("record-only review must direct bot-thread answers to the verdict:\n%s", got)
		}
	})


	t.Run("combined comments disabled", func(t *testing.T) {
		got := BuildCombinedPrompt(pr, []Perspective{PerspectiveCorrectness, PerspectiveSecurity}, PromptOptions{})
		if !strings.Contains(got, "hive-review 1121 --repo projectbluefin/common --record-verdict --verdict-file") ||
			!strings.Contains(got, "ONE JSON array") || strings.Contains(got, "--comment --body-file") {
			t.Fatalf("combined comments-off prompt must record the array without a comment:\n%s", got)
		}
	})
}
