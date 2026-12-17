package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
)

// A PR that wears the human-merge label (needs-owner-merge, which the
// human-merge-path rule adds) or a breaking-change title is skipped by every
// Hive merge lane with human-merge-required on every pass. The relay's lane
// gate lets a trusted bot's PR through without asking that rule, so the
// classifier called a green trusted-bot dependency bump at stage 090
// "eligible: the sweep would merge this now" and the dashboard filed it
// under "Will merge on its own", out of the person's inbox. It is now an
// outstanding hand merge, kept out of merge-eligible.json.

func TestClassifyMergeEligibility_HumanMergeRuleIsHandMerge(t *testing.T) {
	green := func(title string, labels ...string) github.PullRequest {
		return github.PullRequest{Number: 1, Title: title, Labels: labels, Author: "dep-bot[bot]", BaseRef: "main", Mergeable: github.MergeableYes, MergeableState: "clean", CIStatus: "success"}
	}
	labelled := green("chore(deps): update dependency base to v26", github.HumanMergePathLabel)
	red := labelled
	red.CIStatus, red.FailingChecks, red.MergeableState = "failure", []string{"build"}, "unstable"
	conflicting := labelled
	conflicting.Mergeable, conflicting.MergeableState = github.MergeableNo, "dirty"
	customRule := prstage.HumanMergeRule{Labels: []string{"owner-only"}}
	ruleOff := prstage.HumanMergeRule{TitlePrefixes: []string{}, Labels: []string{}}

	cases := []struct {
		name       string
		pr         github.PullRequest
		held       bool
		gates      mergeGates
		wantBucket mergeBucket
		wantState  github.MergeVerdictState
		wantHand   bool
		wantReason string
		notReason  string
	}{
		{"human-merge label is a hand merge", labelled, false, mergeGates{}, mergeBucketSkip, github.MergeVerdictOutstanding, true, "human-merge-required: the needs-owner-merge label", "breaking"},
		{"label matches case-insensitively", green("chore(deps): bump", "Needs-Owner-Merge"), false, mergeGates{}, mergeBucketSkip, github.MergeVerdictOutstanding, true, "the needs-owner-merge label", "breaking"},
		{"breaking-change title is a hand merge", green("⚠️ chore(deps): update dependency base to v26"), false, mergeGates{}, mergeBucketSkip, github.MergeVerdictOutstanding, true, "human-merge-required: the title marks a breaking change", ""},
		{"configured label is a hand merge", green("chore(deps): bump", "owner-only"), false, mergeGates{humanMergeRule: customRule}, mergeBucketSkip, github.MergeVerdictOutstanding, true, "the owner-only label", "breaking"},
		{"path label counts when the rule leaves it out", labelled, false, mergeGates{humanMergeRule: customRule}, mergeBucketSkip, github.MergeVerdictOutstanding, true, "the needs-owner-merge label", "breaking"},
		{"title rule switched off", green("⚠️ chore(deps): bump"), false, mergeGates{humanMergeRule: ruleOff}, mergeBucketEligible, github.MergeVerdictEligible, false, "the sweep would merge this now", ""},
		{"same PR without the rule is eligible", green("chore(deps): update dependency base to v26"), false, mergeGates{}, mergeBucketEligible, github.MergeVerdictEligible, false, "the sweep would merge this now", ""},
		{"auto-merge off repo still leaves the eligible bucket", labelled, false, mergeGates{repoAutoMergeOff: true}, mergeBucketSkip, github.MergeVerdictOutstanding, true, "human-merge-required", ""},
		{"held PR stays held", labelled, true, mergeGates{}, mergeBucketSkip, github.MergeVerdictOutstanding, false, "label:hold", ""},
		{"red PR is still CI work", red, false, mergeGates{}, mergeBucketFailing, github.MergeVerdictOutstanding, false, "CI failing", ""},
		{"conflicting PR still goes to its rebase", conflicting, false, mergeGates{}, mergeBucketConflict, github.MergeVerdictBlocked, false, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bucket, verdict := mergeVerdictOf(t, tc.pr, tc.held, tc.gates)
			if bucket != tc.wantBucket {
				t.Errorf("bucket = %v, want %v", bucket, tc.wantBucket)
			}
			if verdict.State != tc.wantState || verdict.HandMerge != tc.wantHand {
				t.Errorf("verdict = %+v, want state %q HandMerge=%v", verdict, tc.wantState, tc.wantHand)
			}
			if !strings.Contains(verdict.Reason, tc.wantReason) {
				t.Errorf("reason %q does not contain %q", verdict.Reason, tc.wantReason)
			}
			if tc.notReason != "" && strings.Contains(verdict.Reason, tc.notReason) {
				t.Errorf("reason %q contains %q", verdict.Reason, tc.notReason)
			}
		})
	}
}

func TestWriteMergeEligible_TrustedBotHumanMergeIsHandMerge(t *testing.T) {
	dir := t.TempDir()
	origMerge, origFail := mergeEligiblePath, ciFailingPath
	mergeEligiblePath = filepath.Join(dir, "merge-eligible.json")
	ciFailingPath = filepath.Join(dir, "ci-failing.json")
	t.Cleanup(func() {
		mergeEligiblePath = origMerge
		ciFailingPath = origFail
		setMergeEligibleLaneGate(nil)
	})
	// The relay's lane gate lets a trusted bot's PR through, as
	// automerge.Engine.RelayMergeRefusal does for the trusted-bot lane.
	setMergeEligibleLaneGate(func(context.Context, string, int, string) (string, error) { return "", nil })

	l6 := config.SelfMergeMinACMMLevel
	cfg := &config.Config{ACMMLevel: &l6, Project: config.ProjectConfig{Org: "org"}}
	cfg.AutoMerge.TrustedBotAuthors = []string{"dep-bot[bot]"}
	pr := func(n int, title string, labels ...string) github.PullRequest {
		return github.PullRequest{Repo: "demo", Number: n, Title: title, Labels: labels, Author: "dep-bot[bot]", BaseRef: "main", Mergeable: github.MergeableYes, MergeableState: "clean", CIStatus: "success", HeadSHA: "abc"}
	}
	labelled := pr(41, "chore(deps): update dependency base to v26", "stage/090-ready-for-human-merge", github.HumanMergePathLabel)
	breaking := pr(42, "⚠️ chore(deps): update dependency base to v26")
	plain := pr(43, "chore(deps): update dependency base to v25.1")
	actionable := &github.ActionableResult{PRs: github.PRResult{Items: []github.PullRequest{labelled, breaking, plain}}}
	got := writeMergeEligible(t.Context(), actionable, github.HoldResult{}, "org", nil, false, nil, false, nil, nil, cfg, discardLogger())

	for _, p := range []github.PullRequest{labelled, breaking} {
		v := got[github.MergeVerdictKey(p)]
		if !v.HandMerge || v.State != github.MergeVerdictOutstanding || !strings.HasPrefix(v.Reason, prstage.AutoMergeReasonHumanMergeRequired+": ") {
			t.Errorf("#%d verdict = %+v, want an outstanding hand merge naming human-merge-required", p.Number, v)
		}
		if mergeTargetEligible("org/demo", p.Number, "abc") {
			t.Errorf("#%d is in merge-eligible.json; no Hive lane merges it", p.Number)
		}
	}
	if v := got[github.MergeVerdictKey(plain)]; v.HandMerge || v.State != github.MergeVerdictEligible {
		t.Errorf("plain bump verdict = %+v, want eligible", v)
	}
	if !mergeTargetEligible("org/demo", plain.Number, "abc") {
		t.Errorf("plain bump #%d missing from merge-eligible.json", plain.Number)
	}

	data, err := os.ReadFile(mergeEligiblePath)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		NeedsMaintainer []struct {
			Number int `json:"number"`
		} `json:"needs_maintainer_merge"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	if len(out.NeedsMaintainer) != 0 {
		t.Errorf("needs_maintainer_merge = %+v, want none (it lists trust refusals only)", out.NeedsMaintainer)
	}
}
