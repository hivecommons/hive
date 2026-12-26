package dashboard

import (
	"context"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/worksource"
)

// Regression coverage for the v5 feature freeze on the dispatch lanes
// (hivecommons/hive#26399, policy #26018 Option A). The PR-side gate
// (v5-freeze-gate.yml) stops non-critical PRs from MERGING into v5; these
// tests hold the lane-side half — the hive stops DISPATCHING non-critical
// work against v5 in the first place, so the gate is not left to fail a PR
// per issue at the cadence the v4 freeze measured (six non-critical agent
// PRs in 48h, #7693).

// TestApplyV5FeatureFreeze pins the adjustment itself: what moves, what
// stays, and where moved work lands.
func TestApplyV5FeatureFreeze(t *testing.T) {
	cases := []struct {
		name      string
		repo      string
		base      string
		hubBranch string
		labels    []string
		want      string
		wantMoved bool
	}{
		{"non-exempt v5 work moves to the hub branch", "hivecommons/hive", "v5", "v6", nil, "v6", true},
		{"security keeps v5", "hivecommons/hive", "v5", "v6", []string{"security"}, "v5", false},
		{"agent/security keeps v5", "hivecommons/hive", "v5", "v6", []string{"agent/security"}, "v5", false},
		{"critical-urgent keeps v5", "hivecommons/hive", "v5", "v6", []string{"priority/critical-urgent"}, "v5", false},
		{"the maintainer override label keeps v5", "hivecommons/hive", "v5", "v6", []string{"v5-freeze-exempt"}, "v5", false},
		{"label matching folds case and space", "hivecommons/hive", "v5", "v6", []string{" Security "}, "v5", false},
		{"an unrelated label does not exempt", "hivecommons/hive", "v5", "v6", []string{"kind/bug", "area/ci"}, "v6", true},
		{"a foreign repo's v5 is not this hive's frozen line", "Danathar/arch-bootc", "v5", "v6", nil, "v5", false},
		{"the pre-transfer org is still the hive's own repo", "kubestellar/hive", "v5", "v6", nil, "v6", true},
		{"an unfrozen line is untouched", "hivecommons/hive", "v6", "v6", nil, "v6", false},
		{"a frozen hub branch resolves to the unresolved wording", "hivecommons/hive", "v5", "v5", nil, "", true},
		{"a non-release hub branch resolves to the unresolved wording", "hivecommons/hive", "v5", "main", nil, "", true},
		{"an empty base is untouched", "hivecommons/hive", "", "v6", nil, "", false},
		{"base matching folds case", "hivecommons/hive", "V5", "v6", nil, "v6", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, moved := applyV5FeatureFreeze(tc.repo, tc.base, tc.hubBranch, tc.labels)
			if got != tc.want || moved != tc.wantMoved {
				t.Errorf("applyV5FeatureFreeze(%q, %q, %q, %v) = (%q, %v), want (%q, %v)",
					tc.repo, tc.base, tc.hubBranch, tc.labels, got, moved, tc.want, tc.wantMoved)
			}
		})
	}
}

// TestV5FreezeExempt pins the exempt set against the PR-side gate's: the lane
// must not admit a label the gate would then refuse (or refuse one it admits).
func TestV5FreezeExempt(t *testing.T) {
	for _, label := range v5FreezeExemptLabels {
		if !v5FreezeExempt([]string{label}) {
			t.Errorf("v5FreezeExempt([%q]) = false, want true", label)
		}
	}
	for _, labels := range [][]string{
		nil,
		{},
		{""},
		{"kind/bug"},
		{"priority/high"},
		{"v4-freeze-exempt"},
		{"security-advisory"},
	} {
		if v5FreezeExempt(labels) {
			t.Errorf("v5FreezeExempt(%v) = true, want false", labels)
		}
	}
}

// TestTaskBaseBranchForIssue_V5Freeze runs the freeze through the whole
// resolution: every routing source (title tag, body declaration, wrong-base
// override, hub-branch inheritance) is adjusted as one, so none slips past.
func TestTaskBaseBranchForIssue_V5Freeze(t *testing.T) {
	cases := []struct {
		name           string
		repo           string
		title          string
		body           string
		branchOverride string
		labels         []string
		want           string
	}{
		{"title tag moves to the hub branch", "hivecommons/hive", "[v5] fix the freeze gate", "", "", nil, "v6"},
		{"body declaration moves to the hub branch", "hivecommons/hive", "plain title", "Target: v5", "", nil, "v6"},
		{"wrong-base override moves to the hub branch", "hivecommons/hive", "plain title", "", "v5", nil, "v6"},
		{"exempt title tag keeps v5", "hivecommons/hive", "[v5] fix the freeze gate", "", "", []string{"security"}, "v5"},
		{"exempt body declaration keeps v5", "hivecommons/hive", "plain title", "Target: v5", "", []string{"priority/critical-urgent"}, "v5"},
		{"exempt wrong-base override keeps v5", "hivecommons/hive", "plain title", "", "v5", []string{"v5-freeze-exempt"}, "v5"},
		{"a foreign repo's title tag keeps v5", "Danathar/arch-bootc", "[v5] backport the guard", "", "", nil, "v5"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := taskBaseBranchForIssue(tc.title, tc.body, tc.branchOverride, tc.repo, "v6", tc.labels); got != tc.want {
				t.Errorf("taskBaseBranchForIssue(...) = %q, want %q", got, tc.want)
			}
		})
	}
	// A hive built from the frozen line itself inherits it for every own-repo
	// task; the freeze must not let that stand either — the base resolves to
	// the unresolved wording, which asks the repository (its default branch).
	if got := taskBaseBranchForIssue("plain title", "", "", "hivecommons/hive", "v5", nil); got != "" {
		t.Errorf("frozen hub branch resolved %q, want the unresolved empty base", got)
	}
}

// TestBuildTaskPrompt_V5FreezeMovesBaseAndExplains: the prompt for a
// non-exempt v5-routed task names the development line AND says why the
// issue's own routing was superseded. #5729 measured that an agent follows
// the plan it has already formed — the issue's `[v5]` title is part of that
// plan — so moving the base without explaining it just invites the agent to
// put the PR back on v5, where the gate fails it and parks it needs-human.
func TestBuildTaskPrompt_V5FreezeMovesBaseAndExplains(t *testing.T) {
	withGitBranch(t, "v6")
	ref := worksource.Ref{Repo: "hivecommons/hive", Number: 26399}
	prompt := buildTaskPromptForContributorWithIssue(ref, "[v5] reviewer lane follow-ups", "", "", nil, true, "", taskPromptRepoHints{})

	for _, want := range []string{
		"Base this work on the 'v6' branch",
		"gh pr create --base v6",
		"feature-frozen since " + v5FeatureFreezeSince,
		"Do not report wrong_base proposing 'v5'",
		"maintainer decision form",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("freeze-adjusted prompt missing %q:\n%s", want, prompt)
		}
	}
	if strings.Contains(prompt, "gh pr create --base v5") {
		t.Errorf("freeze-adjusted prompt still opens the PR against v5:\n%s", prompt)
	}
	if strings.Contains(prompt, "Base this work on the 'v5' branch") {
		t.Errorf("freeze-adjusted prompt still names v5 as the base:\n%s", prompt)
	}
}

// TestBuildTaskPrompt_V5FreezeExemptLabelKeepsV5: a security or critical fix
// keeps its v5 routing byte-for-byte — the freeze stops feature work, not the
// fixes the frozen line exists to take.
func TestBuildTaskPrompt_V5FreezeExemptLabelKeepsV5(t *testing.T) {
	withGitBranch(t, "v6")
	ref := worksource.Ref{Repo: "hivecommons/hive", Number: 26399}
	prompt := buildTaskPromptForContributorWithIssue(ref, "[v5] backport the token-scope fix", "", "",
		[]string{"security"}, true, "", taskPromptRepoHints{})

	if !strings.Contains(prompt, "gh pr create --base v5") {
		t.Errorf("an exempt [v5] task must keep its v5 base:\n%s", prompt)
	}
	if strings.Contains(prompt, "feature-frozen") {
		t.Errorf("an exempt task must not carry the supersede hint:\n%s", prompt)
	}
}

// TestWrongBaseVerdict_FrozenLineProposalParks: a wrong_base verdict
// proposing the frozen line for a non-exempt task parks for a maintainer
// instead of writing routing memory that would re-dispatch the next
// assignment straight back onto the line the freeze just moved it off.
func TestWrongBaseVerdict_FrozenLineProposalParks(t *testing.T) {
	hub, _ := covK2Hub(t)
	task := &WSTaskAssign{Kind: "issue", Repo: "hivecommons/hive", Number: 26399}

	verdict, target, reason, park := hub.resolveWrongBaseVerdict(task, completionVerdictWrongBase, "v5")
	if verdict != completionVerdictNeedsDecision || target != "v5" || !park || reason != wrongBaseFrozenLineReason {
		t.Fatalf("frozen-line proposal resolved = (%q, %q, %q, %v), want needs_decision park with %q",
			verdict, target, reason, park, wrongBaseFrozenLineReason)
	}

	// The exempt task takes the ordinary path: the proposal validates and
	// requeues against v5 exactly as before the freeze.
	hub.wrongBaseBranchChecker = func(_ context.Context, repo, branch string) (bool, error) {
		if repo != "hivecommons/hive" || branch != "v5" {
			t.Fatalf("unexpected validation: repo=%q branch=%q", repo, branch)
		}
		return true, nil
	}
	exempt := &WSTaskAssign{Kind: "issue", Repo: "hivecommons/hive", Number: 26399, Labels: []string{"security"}}
	verdict, target, reason, park = hub.resolveWrongBaseVerdict(exempt, completionVerdictWrongBase, "v5")
	if verdict != completionVerdictWrongBase || target != "v5" || reason != "v5" || park {
		t.Fatalf("exempt proposal resolved = (%q, %q, %q, %v), want the ordinary wrong_base requeue", verdict, target, reason, park)
	}
}
