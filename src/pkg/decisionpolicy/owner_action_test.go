package decisionpolicy

import "testing"

func TestIsOwnerAction(t *testing.T) {
	yes := []string{
		"owner-action: add the GitHub topics to the repository",
		"Owner action needed to enable discussions",
		"requires an admin to change the repository settings",
		"only the owner can edit the org configuration",
	}
	no := []string{
		"",
		"should we adopt approach A or B for the cache layer?",
		"waiting on spec-workflow decision per AGENTS.md",
		"the township action plan needs review",
	}
	for _, s := range yes {
		if !IsOwnerAction(s) {
			t.Errorf("IsOwnerAction(%q) = false, want true", s)
		}
	}
	for _, s := range no {
		if IsOwnerAction(s) {
			t.Errorf("IsOwnerAction(%q) = true, want false", s)
		}
	}
}
