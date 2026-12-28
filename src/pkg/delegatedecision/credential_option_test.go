package delegatedecision

import (
	"strings"
	"testing"
)

// hivecommons/hotshot#456: the recommended option was to create a token and set
// it as a secret. The delegate approved it for agents, and the relay that took
// it could only report that the step is the owner's.
func TestRecommendedOptionThatNeedsACredentialStaysTheOwners(t *testing.T) {
	in := Input{Kind: KindIssue, Number: 456, Repo: "hivecommons/hotshot",
		Title:  "[strategist] HOMEBREW_TAP_TOKEN is unset, so releases do not reach Homebrew",
		Labels: []string{LabelIssueNeedsDecision},
		Body: "## Strategic Finding\n\n**Type**: adoption-blocker\n\n**Question for the owner:** should the tap bump be automatic?\n\n" +
			"Option A: add a fine-grained token limited to `hivecommons/homebrew-hive` (Contents: read and write, Pull requests: read and write) as the secret.\n\n" +
			"Option B: keep bumps manual, relying on the tap's weekly drift check.\n\nRecommended (owner confirms): A, because the automation is already written.\n",
		Options: []Option{
			{Label: "A", Summary: "add a fine-grained token limited to `hivecommons/homebrew-hive` (Contents: read and write, Pull requests: read and write) as the secret."},
			{Label: "B", Summary: "keep bumps manual, relying on the tap's weekly drift check."},
		}, RecommendedOption: "A"}
	d := Decide(in)
	if d.Rule != "owner-only" || d.Verdict != VerdictOwnerOnly || !d.KeepsPark {
		t.Fatalf("rule = %q verdict = %q keeps park = %v, want owner-only that keeps the park", d.Rule, d.Verdict, d.KeepsPark)
	}
	if !strings.Contains(d.Text, "option A: add a fine-grained token") {
		t.Errorf("text %q does not name the step the owner has to do", d.Text)
	}
	for _, a := range d.Actions {
		if a.Kind == ActionCommentDecision {
			t.Errorf("an owner's step was recorded as an approval for agents: %+v", a)
		}
	}
	// The other option asks for no credential, so recommending it is approved.
	in.RecommendedOption = "B"
	if d := Decide(in); d.Rule != RuleRecommendedOption {
		t.Errorf("option B: rule = %q, want %s", d.Rule, RuleRecommendedOption)
	}
}

// Options agents carried out after the delegate approved them, and options that
// only mention a token, are still approved.
func TestRecommendedOptionAnAgentCanDoIsStillApproved(t *testing.T) {
	for _, summary := range []string{
		"gate new and materially edited ideas as designed, but migrate existing ideas to `approved`",
		"pause the daily sync and stay on the current line now, then port only the patches Quorum needs",
		"The maintainer allows the details to be posted on this issue. The weakness sits in a public workflow file.",
		"Execute as announced. Owner locks `v4` on 2026-12-21; an agent PR updates the docs the same day.",
		"keep the token in the system keychain instead of the settings file",
	} {
		in := Input{Kind: KindIssue, Number: 7, Title: "Choose how this works", RecommendedOption: "A",
			Options: []Option{{Label: "A", Summary: summary}, {Label: "B", Summary: "leave it as it is"}}}
		if d := Decide(in); d.Rule != RuleRecommendedOption || d.Verdict != VerdictApprove {
			t.Errorf("%q: rule = %q, want %s", summary, d.Rule, RuleRecommendedOption)
		}
	}
}
