package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A non-hive bot's PR that only a person merges, whose only red check is
// one the base does not require, fell through cardBotPRBand to
// bot_no_rebase ("close it, rebase it by hand, or ask the bot"), though a
// rebase does not change that check. When the stage pass has parked it at
// 085 for this head and the label still reads 070/071, the card says a
// person decides and names the check. The card follows the stage pass's
// decision, not the raw CI facts: a trusted bot's PR the lanes merge on
// their own (070 optional-check-failing, no human-merge label) gets no
// Decide row, and a red required check and a conflict keep their rows.
func TestDecidePRCardBotOptionalRed(t *testing.T) {
	const head = "4754002b"
	parked := func(reason, seen string) *cardStash {
		return cardStageStash(5, cardStageFacts{Stage: stagelabels.NeedsDecision, Reason: reason, Head: seen, EnteredAt: cardTestNow.Add(-time.Hour)})
	}
	fixing := cardStageStash(5, cardStageFacts{Stage: stagelabels.Fixing, Reason: "optional-check-failing:e2e (utah)", Head: head, EnteredAt: cardTestNow.Add(-time.Hour)})
	optional := func(author, headRef string, labels ...string) github.PullRequest {
		pr := cardBotPR(5, author, headRef)
		pr.HeadSHA = head
		pr.Labels = labels
		pr.FailingChecks = []string{"e2e (utah)"}
		pr.Mergeable, pr.MergeableState = github.MergeableYes, "clean"
		pr.Protection = &github.ProtectionFacts{RequiredChecksKnown: true, RequiredChecksAllReported: true}
		return pr
	}
	const ours = "bot-author:optional-red:e2e (utah)"
	mergeraptor := optional("mergeraptor[bot]", "renovate/ubuntu-26.x", "stage/070-fixing", "needs-owner-merge")
	actions := optional("github-actions[bot]", "update/foo", "stage/071-needs-author")
	trusted := optional("renovate[bot]", "renovate/foo", "stage/070-fixing")
	requiredRed := optional("renovate[bot]", "renovate/foo", "stage/070-fixing")
	requiredRed.Protection = &github.ProtectionFacts{RequiredChecksKnown: true, RequiredChecksAllReported: true, FailingRequiredChecks: []string{"e2e (utah)"}}
	conflicting := optional("github-actions[bot]", "update/foo", "stage/070-fixing")
	conflicting.MergeableState = "dirty"
	// A trusted_bot_authors machine-user login: the stage pass vetted it.
	machine := optional("release-machine", "release/next", "stage/070-fixing", "needs-owner-merge")

	for _, tc := range []struct {
		name, wantBand, wantCode string
		pr                       github.PullRequest
		stash                    *cardStash
	}{
		{"parked dependency bot, label at 070", cardBandDecide, "stage:070:bot_optional_red", mergeraptor, parked(ours, head)},
		{"parked bot, label at 071", cardBandDecide, "stage:071:bot_optional_red", actions, parked(ours, head)},
		{"parked machine user, label at 070", cardBandDecide, "stage:070:bot_optional_red", machine, parked(ours, head)},
		{"the park is an older head's", cardBandTurnOther, "stage:070:bot_no_rebase", mergeraptor, parked(ours, "0ldhead")},
		{"a trusted bot's PR the lane merges on its own", cardBandTurnOther, "stage:070:bot_no_rebase", trusted, fixing},
		{"a red required check keeps its row", cardBandBotRebase, "stage:070:bot_rebase", requiredRed, parked(ours, head)},
		{"a conflict keeps its row", cardBandTurnOther, "stage:070:bot_no_rebase", conflicting, parked(ours, head)},
	} {
		got := decidePRCard(cardPRRow{repoFull: cardTestRepo, pr: tc.pr}, cardTestInputs(tc.stash))
		if got.Key != tc.wantBand || got.ReasonCode != tc.wantCode {
			t.Errorf("%s: band %q code %q, want %q %q (reason %q)", tc.name, got.Key, got.ReasonCode, tc.wantBand, tc.wantCode, got.Reason)
		}
		if tc.wantBand == cardBandDecide && (!strings.Contains(got.Reason, "`e2e (utah)`") || strings.Contains(got.Reason, "rebase") || strings.Contains(got.Reason, "merge past")) {
			t.Errorf("%s: reason %q must name the check and give no rebase advice", tc.name, got.Reason)
		}
	}
}
