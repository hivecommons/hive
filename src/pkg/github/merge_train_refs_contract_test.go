package github

import (
	"os"
	"path"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The merge train proves a stacked batch by reading this repository's checks
// on throwaway hive-train/** refs (#26340, the throwaway-refs option of
// #26315). That only works when a push to such a ref starts the workflows
// that report the required checks: a check whose run never starts is absent,
// not green, and the train would wait on it forever. The same contract the
// pull_request triggers already follow — unfiltered trigger, in-job scope
// skip — has to hold for the push triggers of these workflows.
var mergeTrainRefWorkflowPaths = []string{
	"../../../.github/workflows/v2-ci.yml",
	"../../../.github/workflows/v2-tests.yml",
	"../../../.github/workflows/go-security-analysis.yml",
}

type mergeTrainWorkflowTriggers struct {
	On struct {
		Push struct {
			Branches []string `yaml:"branches"`
			Paths    []string `yaml:"paths"`
		} `yaml:"push"`
		PullRequest struct {
			Branches []string `yaml:"branches"`
		} `yaml:"pull_request"`
	} `yaml:"on"`
}

func branchListHas(branches []string, want string) bool {
	for _, branch := range branches {
		if strings.TrimSpace(branch) == want {
			return true
		}
	}
	return false
}

// TestMergeTrainRefsGetThePullRequestChecks asserts the half of the #26340
// contract a ref cannot recover from: the trigger. A `paths:` filter on the
// push trigger silently drops a ref whose stacked diff falls outside it — no
// run, no check runs, no proof — so the filter has to be absent and the
// out-of-scope skip has to happen inside required-context-scope instead.
func TestMergeTrainRefsGetThePullRequestChecks(t *testing.T) {
	for _, workflowPath := range mergeTrainRefWorkflowPaths {
		t.Run(path.Base(workflowPath), func(t *testing.T) {
			raw, err := os.ReadFile(workflowPath)
			if err != nil {
				t.Fatalf("read %s: %v", workflowPath, err)
			}
			var workflow mergeTrainWorkflowTriggers
			if err := yaml.Unmarshal(raw, &workflow); err != nil {
				t.Fatalf("parse %s: %v", workflowPath, err)
			}
			if !branchListHas(workflow.On.Push.Branches, "hive-train/**") {
				t.Errorf("push trigger branches %v do not list hive-train/**; a merge-train stack ref push starts no run and its required checks never report (#26340)", workflow.On.Push.Branches)
			}
			if len(workflow.On.Push.Paths) != 0 {
				t.Errorf("push trigger carries a paths filter (%v); a stacked diff outside it gets no run at all, so its required checks are missing rather than skipped. The out-of-scope skip belongs in required-context-scope, as for pull_request (#26340)", workflow.On.Push.Paths)
			}
			// The release-lines guard (src/scripts/check-release-lines.sh)
			// asserts every branches list in a pinned workflow equals the
			// manifest set, so the pull_request filter has to carry the extra
			// too or that guard goes red.
			if !branchListHas(workflow.On.PullRequest.Branches, "hive-train/**") {
				t.Errorf("pull_request trigger branches %v do not list hive-train/**; the release-lines guard requires every branches list in the file to match the manifest entry (#26340)", workflow.On.PullRequest.Branches)
			}
		})
	}
}

type mergeTrainCoverageJob struct {
	Jobs struct {
		Coverage struct {
			If string `yaml:"if"`
		} `yaml:"coverage"`
	} `yaml:"jobs"`
}

// TestCoverageReportsOnMergeTrainRefs asserts the other half of #26340: the
// coverage job of v2-tests.yml must actually run on a hive-train/** push. It
// used to gate itself on pull_request and merge_group only, so on a ref it
// was skipped — and a skipped check is not a pass the train can read.
func TestCoverageReportsOnMergeTrainRefs(t *testing.T) {
	raw, err := os.ReadFile(v2TestsWorkflowPath)
	if err != nil {
		t.Fatalf("read %s: %v", v2TestsWorkflowPath, err)
	}
	var workflow mergeTrainCoverageJob
	if err := yaml.Unmarshal(raw, &workflow); err != nil {
		t.Fatalf("parse %s: %v", v2TestsWorkflowPath, err)
	}
	coverageIf := workflow.Jobs.Coverage.If
	if !strings.Contains(coverageIf, "hive-train/") {
		t.Errorf("v2-tests.yml coverage job if %q does not mention hive-train/; on a merge-train stack ref the required coverage context is skipped, and a skipped check is not a pass (#26340)", coverageIf)
	}
	if !strings.Contains(coverageIf, "push") {
		t.Errorf("v2-tests.yml coverage job if %q never matches a push event; a hive-train/** ref is a push, so the coverage context cannot report on it (#26340)", coverageIf)
	}
}

type releaseLinesManifest struct {
	Pinned map[string][]string `yaml:"pinned"`
}

// TestReleaseLinesManifestDeclaresMergeTrainRefs keeps the manifest side of
// the contract in sync: check-release-lines.sh fails when a pinned workflow
// grows a branch the manifest does not declare, so the hive-train/** extra
// has to be written down for every workflow that push-triggers on it.
func TestReleaseLinesManifestDeclaresMergeTrainRefs(t *testing.T) {
	raw, err := os.ReadFile("../../../.github/release-lines.yml")
	if err != nil {
		t.Fatalf("read .github/release-lines.yml: %v", err)
	}
	var manifest releaseLinesManifest
	if err := yaml.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("parse .github/release-lines.yml: %v", err)
	}
	for _, workflowPath := range mergeTrainRefWorkflowPaths {
		base := path.Base(workflowPath)
		extras := manifest.Pinned[base]
		if !branchListHas(extras, "hive-train/**") {
			t.Errorf(".github/release-lines.yml pinned entry for %s does not declare the hive-train/** extra (%v); the release-lines guard fails on the branch list the workflow now carries (#26340)", base, extras)
		}
	}
}
