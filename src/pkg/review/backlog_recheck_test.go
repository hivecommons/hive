package review

import (
	"strings"
	"testing"
)

// hivecommons/hive#23071: a review of a PR with backlog items blocked on it
// lists each item by fingerprint and asks for backlog_rechecks, in every
// prompt that can produce the accepted report; a PR with none says nothing.
func TestBacklogRecheckSectionInReviewPrompts(t *testing.T) {
	pr := groundedPR()
	pr.BlockedBacklog = []BacklogItem{
		{Number: 460, Fingerprint: "8de99468abc", File: "src/tpm_bridge.rs", Title: "Failed staging leaves a state file that names already-wiped slots"},
		{Key: "ENG-7", Fingerprint: "77aa", Title: "Linear-tracked nit"},
	}
	all := []Perspective{PerspectiveCorrectness, PerspectiveSecurity}
	prompts := map[string]string{
		"perspective": BuildPerspectivePromptWith(PerspectiveCorrectness, pr, PromptOptions{}),
		"combined":    BuildCombinedPrompt(pr, all, PromptOptions{}),
		"decision":    BuildDecisionPrompt(pr, all, Aggregate{}, PromptOptions{}),
	}
	for name, got := range prompts {
		for _, want := range []string{
			"BACKLOG ITEMS BLOCKED ON THIS PR",
			"#460 fingerprint 8de99468abc (src/tpm_bridge.rs): Failed staging leaves a state file that names already-wiped slots",
			"ENG-7 fingerprint 77aa (no file recorded): Linear-tracked nit",
			`"backlog_rechecks"`,
			`"status": "fixed|still_present"`,
		} {
			if !strings.Contains(got, want) {
				t.Errorf("%s prompt lacks %q", name, want)
			}
		}
	}

	pr.BlockedBacklog = nil
	for name, got := range map[string]string{
		"perspective": BuildPerspectivePromptWith(PerspectiveCorrectness, pr, PromptOptions{}),
		"combined":    BuildCombinedPrompt(pr, all, PromptOptions{}),
		"decision":    BuildDecisionPrompt(pr, all, Aggregate{}, PromptOptions{}),
	} {
		if strings.Contains(got, "backlog_rechecks") {
			t.Errorf("%s prompt mentions backlog_rechecks with no blocked items", name)
		}
	}
}

func TestValidateReportKeepsBacklogRechecks(t *testing.T) {
	raw := `{"lane":"review-swarm","kind":"review","perspective":"correctness","verdict":"approve","repo":"o/r","number":5,"summary":"ok","findings":[],"prs_opened":[],"beads_filed":[],"backlog_rechecks":[{"fingerprint":"fp","item":460,"status":"fixed","note":"rewritten"}]}`
	r, err := ValidateReport([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if len(r.BacklogRechecks) != 1 || r.BacklogRechecks[0] != (BacklogRecheck{Fingerprint: "fp", Item: 460, Status: BacklogRecheckFixed, Note: "rewritten"}) {
		t.Fatalf("rechecks = %+v", r.BacklogRechecks)
	}
}
