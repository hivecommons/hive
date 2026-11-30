package policies

import (
	"strings"
	"testing"
)

// TestDefaultPoliciesNameForgeCloneRelay (#20231): on a Forgejo-only hive the
// kick text (governorWorkSourceRuleForgejo in pkg/scheduler) tells the agent
// to get a checkout with hive-clone, push with hive-push-branch, comment with
// hive-open-issue comment and read through the hive-gh read relay (#20233),
// because `gh` cannot read a Forgejo repo. The default policies that
// follow that kick told the agent to use `gh` and never named either relay, so
// the policy contradicted the kick and the agent read a `gh` failure as a token
// fault. Each of these templates must carry the forge note, in both the
// embedded copy and the src/policies mirror.
func TestDefaultPoliciesNameForgeCloneRelay(t *testing.T) {
	for _, name := range []string{
		"reviewer-queue.md",
		"quality-advisory.md",
		"scanner-advisory.md",
		"guide-advisory.md",
	} {
		source, embedded, ok := readPolicyPair(t, name)
		if !ok {
			continue
		}
		for variant, text := range map[string]string{"source": source, "embedded": embedded} {
			for _, want := range []string{
				"Forgejo",
				"hive-clone --repo <owner/repo> [--pr <N>]",
				"hive-clone --repo <owner/repo> --fetch",
				"hive-push-branch --repo <owner/repo>",
				"not a token fault",
				"`gh` has no Forgejo equivalent",
				"Only the `hive-gh` reads named in the Forgejo kick text work there",
				"`hive-gh pr view`",
				"`hive-gh issue view`",
				"`hive-gh pr checks`",
				"`hive-gh pr reviews`",
				"`hive-gh pr comments`",
				"`hive-gh issue comments`",
				"`hive-gh run view --log`",
				"hive-open-issue comment <N> --repo <owner/repo>",
			} {
				if !strings.Contains(text, want) {
					t.Errorf("%s %s has no non-GitHub forge note naming %q; on a Forgejo-only hive it contradicts the kick text", variant, name, want)
				}
			}
			// #20233 made the hive-gh reads work on Forgejo; the note must
			// not tell the agent to avoid hive-gh outright.
			if strings.Contains(text, "`hive-gh` have no equivalent") {
				t.Errorf("%s %s still says hive-gh has no Forgejo equivalent; it contradicts the kick text's hive-gh reads", variant, name)
			}
		}
	}
}
