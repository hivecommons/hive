package scheduler

import (
	"strings"
	"testing"
)

// hivecommons/hive#21713: policy templates and operator overrides name in-pod
// commands outside ${GH_AUTH}; a contributor render must not send the agent to
// hive-open-pr, and must say the other relays are absent.
func TestForContributorRewritesPolicyTemplateText(t *testing.T) {
	s := &Scheduler{}
	kick := "6. Request the PR with `hive-open-pr` (never merge it):\n" +
		"```bash\n" +
		"hive-open-pr --repo \"$HIVE_REPO\" \\\n" +
		"  --head scanner/fix-1 \\\n" +
		"  --title \"fix\"\n" +
		"```\n" +
		"Run `hive-open-pr --repo o/r --head b`. hive-open-pr is the only way.\n" +
		"See src/docs/hive-open-pr.md.\n" +
		"File findings with `hive-open-issue`.\n"

	got := s.ForContributor(kick)
	if strings.Contains(strings.ReplaceAll(got, "hive-open-pr.md", ""), "hive-open-pr") {
		t.Errorf("contributor kick still names hive-open-pr: %q", got)
	}
	if strings.Contains(got, "--head") {
		t.Errorf("contributor kick keeps in-pod command arguments: %q", got)
	}
	for _, want := range []string{
		contributorRelayNote,
		"Request the PR with " + contributorPRPath + " (never merge it):",
		"```bash\n<open the PR with " + contributorPRPath + ">\n```",
		"src/docs/hive-open-pr.md",
		"File findings with `hive-open-issue`.",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("contributor kick is missing %q: %q", want, got)
		}
	}

	const plain = "Fix the bug and reply with a summary.\n"
	if got := s.ForContributor(plain); got != plain {
		t.Errorf("kick without in-pod commands changed: %q", got)
	}
}
