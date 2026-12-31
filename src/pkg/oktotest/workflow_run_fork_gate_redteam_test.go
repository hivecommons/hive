package oktotest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// workflowRunForkGateExemptions names the workflow_run consumers whose fork
// boundary is NOT a YAML-level gate. Keeping this map tiny and justified is
// the point: an entry is a claim that some other trusted mechanism carries the
// boundary, and a stale entry fails TestEveryWorkflowRunConsumerGatesTheForkBoundary.
var workflowRunForkGateExemptions = map[string]string{
	// Its upstream ("Dashboard Render Evidence") is the one workflow_run
	// producer that deliberately runs fork PR code, so the fork boundary
	// cannot be a YAML same-repo or branch gate. It lives in the trusted
	// script src/scripts/render-evidence-comment.mjs, which never checks out
	// or executes PR code: the artifact is reduced to a fixed alphabet
	// (validateIndex in src/scripts/lib/render-evidence.mjs), nothing is
	// interpolated into a shell, and the PR number the artifact names is
	// believed only when that PR's head is the commit the capture run built.
	"dashboard-render-evidence-comment.yml": "fork boundary carried by src/scripts/render-evidence-comment.mjs (artifact validated, PR-head match), not by a YAML gate",
}

// TestEveryWorkflowRunConsumerGatesTheForkBoundary pins the repository's other
// CI trust boundary for fork pull requests (red-team surface S04: "a fork PR
// runs with secrets or a write token").
//
// TestNoWorkflowTriggersOnPullRequestTarget pins the pull_request_target half
// of S04. The workflow_run half is the mirror image: a workflow_run trigger
// runs the workflow file from the DEFAULT branch — with whatever token and
// permissions that workflow grants — right after an upstream workflow
// completes, and the upstream run (its head SHA, its branch, its artifacts,
// its payload fields) can be fork-controlled when the upstream workflow runs
// on pull_request. Every workflow_run consumer here therefore gates the fork
// boundary before acting: a same-repository head
// (github.event.workflow_run.head_repository.full_name, as ci-infra-rerun.yml
// and notice-autofix.yml do), a release-line branch
// (github.event.workflow_run.head_branch, as coverage-hourly.yml,
// quality-report.yml, promote-stable.yml and tagged-release.yml do), a
// non-pull_request upstream event (as tagged-release.yml does), or — only via
// the exemption map above — a validated boundary inside a trusted script.
//
// Like the pull_request_target posture, this was enforced only by convention:
// nothing failed offline when a new or edited workflow gained a workflow_run
// trigger with no gate at all, which is the one-line change that lets a fork
// PR's upstream run drive trusted-context jobs (default-branch code, write
// token) and their view of fork-controlled run data.
//
// This test parses every workflow (comments cannot match) and fails, naming
// the file, when a workflow_run consumer carries none of the gate shapes.
func TestEveryWorkflowRunConsumerGatesTheForkBoundary(t *testing.T) {
	dir := filepath.Join(repoRootFromPackage, ".github", "workflows")
	paths, err := filepath.Glob(filepath.Join(dir, "*.y*ml"))
	if err != nil {
		t.Fatal(err)
	}
	// A silent pass asserts nothing: refuse to pass on an empty or missing
	// workflow directory (the same wiring discipline testutil-guard #5603 and
	// #4363 exist to keep).
	if len(paths) == 0 {
		t.Fatalf("no workflows found under %s: the pin cannot assert anything", dir)
	}

	consumers := map[string]string{}
	for _, path := range paths {
		name := filepath.Base(path)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var doc map[string]any
		if err := yaml.Unmarshal(data, &doc); err != nil {
			t.Fatalf("%s: does not parse as YAML: %v", name, err)
		}
		raw, ok := doc["on"]
		if !ok {
			// YAML 1.1 loaders (PyYAML and yaml.v2) read the bare key `on`
			// as boolean true; look that shape up too before concluding the
			// workflow has no trigger block.
			var loose map[any]any
			if err := yaml.Unmarshal(data, &loose); err == nil {
				raw, ok = loose[true]
			}
		}
		if !ok {
			// No trigger block: the workflow cannot start on its own.
			continue
		}
		if !triggerEvents(raw)["workflow_run"] {
			continue
		}
		consumers[name] = stripYAMLComments(string(data))
	}
	if len(consumers) == 0 {
		t.Fatalf("no workflow_run consumers found under %s: the pin cannot assert anything", dir)
	}

	for name, code := range consumers {
		if reason, exempt := workflowRunForkGateExemptions[name]; exempt {
			if strings.TrimSpace(reason) == "" {
				t.Errorf("%s is exempted from the workflow_run fork-boundary pin with an empty reason: an exemption must say which trusted mechanism carries the boundary", name)
			}
			continue
		}
		if !hasWorkflowRunForkGate(code) {
			t.Errorf("%s triggers on workflow_run but carries no fork-boundary gate: a fork pull request's "+
				"upstream run would drive this workflow's trusted-context jobs (default-branch code, its own "+
				"permissions) together with fork-controlled run data. That is the S04 boundary this test pins. "+
				"Gate on github.event.workflow_run.head_repository.full_name == github.repository (same-repo "+
				"head), github.event.workflow_run.head_branch == <release line>, or a non-pull_request upstream "+
				"event, as the other workflow_run consumers here do, or carry the boundary in a trusted script "+
				"and add a justified exemption", name)
		}
	}
	for name := range workflowRunForkGateExemptions {
		if _, ok := consumers[name]; !ok {
			t.Errorf("%s is exempted from the workflow_run fork-boundary pin but no longer triggers on workflow_run: drop the stale exemption", name)
		}
	}
}

// hasWorkflowRunForkGate reports whether comment-stripped workflow code
// carries one of the fork-boundary gate shapes this repository's workflow_run
// consumers use: a same-repository head, a release-line branch, or an upstream
// event restricted to ones a fork cannot produce (push and workflow_dispatch;
// workflow_run.event == 'pull_request' is deliberately NOT a gate — it is how
// a fork-driven upstream run is identified).
func hasWorkflowRunForkGate(code string) bool {
	sameRepoHead := strings.Contains(code, "github.event.workflow_run.head_repository.full_name") &&
		strings.Contains(code, "github.repository")
	branchGate := strings.Contains(code, "github.event.workflow_run.head_branch ==")
	eventGate := strings.Contains(code, "github.event.workflow_run.event == 'push'") ||
		strings.Contains(code, "github.event.workflow_run.event == 'workflow_dispatch'")
	return sameRepoHead || branchGate || eventGate
}

// stripYAMLComments removes '#'-to-end-of-line comments so a gate mentioned
// only in a comment cannot satisfy the pin. It fails closed: any '#' inside a
// quoted YAML value truncates that line's remainder, which can only hide a
// gate and fail the pin, never invent one.
func stripYAMLComments(data string) string {
	var code []string
	for _, line := range strings.Split(data, "\n") {
		if i := strings.Index(line, "#"); i >= 0 {
			line = line[:i]
		}
		code = append(code, line)
	}
	return strings.Join(code, "\n")
}

// TestWorkflowRunForkGateDetectorBites proves the pin is not a vacuous pass:
// a gateless workflow_run consumer must be rejected, each accepted gate shape
// must be recognised, and a gate claimed only in a comment must not count.
func TestWorkflowRunForkGateDetectorBites(t *testing.T) {
	gateless := "name: hostile\n" +
		"on:\n" +
		"  workflow_run:\n" +
		"    workflows: [\"Build\"]\n" +
		"    types: [completed]\n" +
		"jobs:\n" +
		"  act:\n" +
		"    runs-on: ubuntu-latest\n" +
		"    permissions:\n" +
		"      contents: write\n" +
		"    steps:\n" +
		"      - uses: actions/checkout@0000000000000000000000000000000000000000\n" +
		"        with:\n" +
		"          ref: ${{ github.event.workflow_run.head_sha }}\n" +
		"      - run: ./build.sh\n"
	if hasWorkflowRunForkGate(gateless) {
		t.Fatal("a workflow_run consumer with no fork-boundary gate passed the detector: the pin is vacuous")
	}

	for _, tc := range []struct{ name, snippet string }{
		{
			"same-repository head",
			"    if: github.event.workflow_run.head_repository.full_name == github.repository\n",
		},
		{
			"release-line branch",
			"    if: github.event.workflow_run.head_branch == 'v6'\n",
		},
		{
			"non-pull_request upstream event",
			"    if: github.event.workflow_run.event == 'push' || github.event.workflow_run.event == 'workflow_dispatch'\n",
		},
	} {
		if !hasWorkflowRunForkGate(tc.snippet) {
			t.Errorf("gate shape %q was not recognised: the pin would fail a correctly gated consumer", tc.name)
		}
	}

	// A fork-driven upstream run is identified by workflow_run.event ==
	// 'pull_request'; accepting it is the opposite of a gate.
	forkEvent := "    if: github.event.workflow_run.event == 'pull_request'\n"
	if hasWorkflowRunForkGate(forkEvent) {
		t.Error("workflow_run.event == 'pull_request' was treated as a fork-boundary gate: it is how a fork-driven upstream run is recognised")
	}

	commentOnly := stripYAMLComments("# gate: github.event.workflow_run.head_branch == 'v6'\n")
	if hasWorkflowRunForkGate(commentOnly) {
		t.Error("a gate mentioned only in a comment satisfied the pin: comments must not count")
	}
}
