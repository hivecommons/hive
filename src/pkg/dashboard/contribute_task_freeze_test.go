package dashboard

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/worksource"
)

// Regression coverage for hivecommons/hive#26399: while a release line is
// feature-frozen it takes security and critical fixes only, so a dispatched
// task that resolved to the frozen line and carries no exempt label must be
// steered off it BEFORE the prompt names a base — the prompt is the only
// instruction an agent reliably follows (#5729), and the PR relay's refusal
// (pkg/github pr_request_freeze.go) arrives only after the work is done.

func freezeHints(frozen []string, exempt bool) taskPromptRepoHints {
	return taskPromptRepoHints{FrozenBranches: frozen, FreezeExempt: exempt}
}

func TestTaskBaseBranchForIssueFreeze(t *testing.T) {
	const v5Title = "[v5] reviewer lane follow-ups from the adjudication run"
	cases := []struct {
		name   string
		title  string
		freeze taskBranchFreeze
		hub    string
		repo   string
		want   string
	}{
		{
			name:  "frozen line with no exemption steers to the hive's open branch",
			title: v5Title, freeze: freezeFromHints(freezeHints([]string{"v5"}, false)), hub: "v6", repo: "hivecommons/hive", want: "v6",
		},
		{
			name:  "exempt issue keeps the frozen line",
			title: v5Title, freeze: freezeFromHints(freezeHints([]string{"v5"}, true)), hub: "v6", repo: "hivecommons/hive", want: "v5",
		},
		{
			name:  "open line is untouched",
			title: v5Title, freeze: freezeFromHints(freezeHints([]string{"v4"}, false)), hub: "v6", repo: "hivecommons/hive", want: "v5",
		},
		{
			name:  "no freeze at all is untouched",
			title: v5Title, freeze: taskBranchFreeze{}, hub: "v6", repo: "hivecommons/hive", want: "v5",
		},
		{
			name:  "a hive built from the frozen line itself resolves no base",
			title: v5Title, freeze: freezeFromHints(freezeHints([]string{"v5"}, false)), hub: "v5", repo: "hivecommons/hive", want: "",
		},
		{
			name:  "another repository resolves no base rather than guessing one",
			title: "[v5] fix the sync timer", freeze: freezeFromHints(freezeHints([]string{"v5"}, false)), hub: "v6", repo: "other/repo", want: "",
		},
		{
			name:  "untagged work inheriting a frozen hub branch is steered to the open one",
			title: "contributor task lease is not released on restart", freeze: freezeFromHints(freezeHints([]string{"v5"}, false)), hub: "v6", repo: "hivecommons/hive", want: "v6",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := taskBaseBranchForIssueFreeze(tc.title, "", "", tc.repo, tc.hub, tc.freeze)
			if got != tc.want {
				t.Errorf("base = %q, want %q", got, tc.want)
			}
		})
	}
}

// The body declaration and a validated wrong_base override take the same
// redirect: neither an issue's stale text nor an agent's earlier verdict may
// land non-exempt work on a frozen line.
func TestTaskBaseBranchForIssueFreeze_BodyAndOverride(t *testing.T) {
	freeze := freezeFromHints(freezeHints([]string{"v5"}, false))
	if got := taskBaseBranchForIssueFreeze("plain title", "Depends on #1. Target: v5", "", "hivecommons/hive", "v6", freeze); got != "v6" {
		t.Errorf("body-declared v5 redirected to %q, want v6", got)
	}
	if got := taskBaseBranchForIssueFreeze("plain title", "", "v5", "hivecommons/hive", "v6", freeze); got != "v6" {
		t.Errorf("wrong_base override v5 redirected to %q, want v6", got)
	}
}

// The rendered prompt must carry the redirected base: naming the branch in
// the resolved structure is not enough, the agent follows the prompt.
func TestBuildTaskPrompt_FrozenBaseRedirected(t *testing.T) {
	withGitBranch(t, "v6")
	cfg := &config.Config{
		Project: config.ProjectConfig{
			Org:   "hivecommons",
			Repos: []string{"hive"},
			RepoPolicies: []config.RepoPolicy{
				{Repo: "hivecommons/hive", FrozenBranches: []string{"v5"}},
			},
		},
	}
	hints := taskPromptRepoHints{FrozenBranches: cfg.FrozenBranchesFor("hivecommons/hive"), FreezeExempt: cfg.LabelsFreezeExempt("hivecommons/hive", []string{"kind/bug"})}
	if hints.FreezeExempt {
		t.Fatal("a kind/bug issue must not be freeze-exempt")
	}
	prompt := buildTaskPromptForContributorWithIssue(
		worksource.Ref{Repo: "hivecommons/hive", Number: 101},
		"[v5] reviewer lane follow-ups from the adjudication run", "", "", false, "", hints)
	if !strings.Contains(prompt, "gh pr create --base v6") {
		t.Errorf("prompt does not base the redirected work on the open line; got: %q", prompt)
	}
	if strings.Contains(prompt, "--base v5") {
		t.Errorf("prompt still names the frozen line as the PR base; got: %q", prompt)
	}
}
