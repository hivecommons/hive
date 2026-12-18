package dashboard

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// A failed check on a PR another bot opened (a dependency bump) logged
// "nudged contributor lane", though no contributor can push to that bot's
// branch and the hive does not fix it. The targeted re-sweep still runs; the
// reaction and the activity line now say what it is. A contributor agent
// posting as an App is not a bot here (the "*[bot]" pattern is left out),
// and a person's PR is nudged as before.
func TestGitHubWebhookCIFailure_OtherBotPRResweptNotContributorNudged(t *testing.T) {
	t.Setenv(githubWebhookSecretEnvVar, "s3cr3t")
	t.Cleanup(github.ResetCIFailureSignalsForTest(nil))
	t.Cleanup(github.ResetWebhookTrackerForTest())
	s, kicks, nudges := seedCIFailureWebhookServer(t)
	github.SeedPRDetailCacheForTest("webhookorg/webhookrepo", 43, "mergeraptor[bot]", "chore(deps): update dependency ubuntu to v26", "b0bb1e", "main")
	github.SeedPRDetailCacheForTest("webhookorg/webhookrepo", 44, "contrib-agent[bot]", "fix: a contributor agent's PR", "a9e47", "main")

	got := postCIFailure(t, s, "check_run", checkRunFailureBody("b0bb1e", "e2e"))
	if len(got) != 1 || got[0].Number != 43 || got[0].Route != "bot" || got[0].Outcome != "bot-authored: re-swept, no contributor fix" {
		t.Fatalf("bot reaction = %+v", got)
	}
	if len(*nudges) != 1 || !strings.HasSuffix((*nudges)[0], "#43") || len(*kicks) != 0 {
		t.Fatalf("the bot's PR was not re-swept, or was kicked: nudges = %v, kicks = %d", *nudges, len(*kicks))
	}
	saw := false
	for _, e := range s.audit.Recent(50) {
		if e.Action != auditActionCIFailureKick || !strings.Contains(e.Detail, "#43") {
			continue
		}
		if strings.Contains(e.Detail, "nudged contributor lane") {
			t.Fatalf("activity line still says a contributor was nudged: %q", e.Detail)
		}
		saw = saw || strings.Contains(e.Detail, "bot-authored: re-swept, no contributor fix")
	}
	if !saw {
		t.Fatalf("activity log lacks the bot re-sweep line: %+v", s.audit.Recent(50))
	}

	// A contributor agent posting as an App: still the contributor route,
	// with the review.bot_authors default ("*[bot]") in effect.
	s.deps.Config.Review = config.ReviewConfig{}
	got = postCIFailure(t, s, "check_run", checkRunFailureBody("a9e47", "e2e"))
	if len(got) != 1 || got[0].Number != 44 || got[0].Route != "contributor" || got[0].Outcome != "nudged" || len(*nudges) != 2 {
		t.Fatalf("contributor agent reaction = %+v, nudges = %v", got, *nudges)
	}

	// A person's PR on the same delivery path is nudged as before.
	got = postCIFailure(t, s, "check_run", checkRunFailureBody("c0ffee", "e2e"))
	if len(got) != 1 || got[0].Number != 42 || got[0].Route != "contributor" || got[0].Outcome != "nudged" || len(*nudges) != 3 {
		t.Fatalf("person reaction = %+v, nudges = %v", got, *nudges)
	}
}
