package github

import (
	"strings"
	"testing"

	gh "github.com/google/go-github/v72/github"
)

// The squash body hive builds carries no AI tool attribution
// (hivecommons/hive#20620): the #20590 shape, several scanner commits each
// ending in Co-Authored-By: Claude, must land with every Signed-off-by and
// every human co-author but no Claude, Copilot or "Generated with" line.
func TestSquashMessageDropsAICoauthorTrailers(t *testing.T) {
	commits := []*gh.RepositoryCommit{
		commitWithMessage("fix: refuse lane writes\n\nBody one.\n\n" +
			"Signed-off-by: scanner <280983584+hivecommons-hive[bot]@users.noreply.github.com>\n" +
			"Co-authored-by: clubanderson <407614+clubanderson@users.noreply.github.com>\n" +
			"Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>\n" +
			"Co-Authored-By: Claude Sonnet 5.5 <noreply@anthropic.com>"),
		commitWithMessage("test: cover the refusal\n\n" +
			"🤖 Generated with [Claude Code](https://claude.com/claude-code)\n\n" +
			"Signed-off-by: scanner <280983584+hivecommons-hive[bot]@users.noreply.github.com>\n" +
			"Co-authored-by: Copilot <175728472+Copilot@users.noreply.github.com>"),
	}
	credit := []IssueAuthorCredit{{Login: "Danathar", ID: 12345}}

	for name, msg := range map[string]string{
		"credit message": squashCreditMessage(commits, credit),
		"rebuilt default": func() string {
			got, err := squashSignoffMessage(commits, "")
			if err != nil {
				t.Fatalf("squashSignoffMessage: %v", err)
			}
			return got
		}(),
	} {
		t.Run(name, func(t *testing.T) {
			for _, banned := range []string{"Claude", "anthropic.com", "Copilot", "Generated with"} {
				if strings.Contains(msg, banned) {
					t.Fatalf("squash message still carries %q:\n%s", banned, msg)
				}
			}
			for _, kept := range []string{
				"Signed-off-by: scanner <280983584+hivecommons-hive[bot]@users.noreply.github.com>",
				"Co-authored-by: clubanderson <407614+clubanderson@users.noreply.github.com>",
				"* fix: refuse lane writes",
				"* test: cover the refusal",
			} {
				if !strings.Contains(msg, kept) {
					t.Fatalf("squash message lost %q:\n%s", kept, msg)
				}
			}
			if strings.Contains(msg, "\n\n\n") {
				t.Fatalf("stripping left an empty paragraph:\n%s", msg)
			}
		})
	}
	if got := squashCreditMessage(commits, credit); !strings.HasSuffix(got, "\n\nCo-authored-by: Danathar <12345+Danathar@users.noreply.github.com>") {
		t.Fatalf("issue-author credit must still be appended:\n%s", got)
	}
}
