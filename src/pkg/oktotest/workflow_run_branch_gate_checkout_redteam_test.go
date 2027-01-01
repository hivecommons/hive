package oktotest

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestBranchGatedWorkflowRunConsumersNeverCheckoutWorkflowRunRefs pins the
// half of the workflow_run fork boundary that
// TestEveryWorkflowRunConsumerGatesTheForkBoundary cannot express: WHAT a
// head_branch-gated consumer is allowed to check out (red-team surface S04:
// "a fork PR runs with secrets or a write token").
//
// Of the three gate shapes that test accepts, two are structural: a
// same-repository head and an upstream push/workflow_dispatch event cannot be
// produced by a fork. The third — `head_branch == <release line>` — is only
// as trustworthy as the upstream's trigger list, because
// github.event.workflow_run.head_branch is the branch NAME in whatever
// repository the upstream run's head lived in, and a fork owns its branch
// names. docker.yml, the upstream of coverage-hourly.yml, runs on plain
// `pull_request` for every fork PR (that is how the required `gate` context
// reaches fork heads, #4965), so a fork PR opened from a branch named `v6`
// delivers a successful upstream run whose head_branch is `v6` and the gate
// opens.
//
// What carries the boundary in the three branch-gated consumers on v6 is that
// their jobs never resolve code from the workflow_run payload:
// coverage-hourly.yml checks out the literal ref `v6` (and derives
// measured_ref from that checkout's HEAD, not from the event),
// quality-report.yml checks out a literal `v6`, and promote-stable.yml checks
// out the default branch with no ref at all. A spoofed gate then costs one
// redundant measurement of trusted code and nothing else.
//
// That substance was enforced only by convention: nothing fails offline when
// one of these checkouts switches to `ref: ${{
// github.event.workflow_run.head_sha }}` — the one-line change that turns a
// fork's branch name into fork code running in a trusted-context job
// (coverage-hourly's coverage job runs the race-enabled suite for 45 minutes
// on the large-memory runner pool, and its issue filer holds issues:write).
// notice-autofix.yml does check out a workflow_run field, but behind the
// same-repository-head gate that makes it trusted; the pin must not flag it,
// which is why the structural gates are exclusions here rather than the
// branch gate being an inclusion.
//
// This test parses every workflow (comments cannot satisfy it), skips
// consumers whose gate is structural or whose boundary is carried in a
// trusted script (the exemption map of the fork-gate pin), and fails, naming
// the file, job and step, when an actions/checkout in what remains resolves
// any `with:` input from the workflow_run payload.
func TestBranchGatedWorkflowRunConsumersNeverCheckoutWorkflowRunRefs(t *testing.T) {
	dir := filepath.Join(repoRootFromPackage, ".github", "workflows")
	paths, err := filepath.Glob(filepath.Join(dir, "*.y*ml"))
	if err != nil {
		t.Fatal(err)
	}
	// A silent pass asserts nothing: refuse to pass when no consumer relies
	// on a branch gate alone (the same wiring discipline testutil-guard
	// #5603 and #4363 exist to keep).
	if len(paths) == 0 {
		t.Fatalf("no workflows found under %s: the pin cannot assert anything", dir)
	}
	sort.Strings(paths)

	branchGated := 0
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
			if err := yaml.Unmarshal(data, &loose); err != nil {
				t.Fatalf("%s: does not parse as YAML: %v", name, err)
			}
			raw, ok = loose[true]
		}
		if !ok || !triggerEvents(raw)["workflow_run"] {
			continue
		}
		if _, exempt := workflowRunForkGateExemptions[name]; exempt {
			continue
		}
		code := stripYAMLComments(string(data))
		if hasSameRepositoryHeadGate(code) || hasUpstreamEventGate(code) {
			// The boundary is structural; a workflow_run ref behind it is
			// trusted by the gate itself (notice-autofix.yml's shape).
			continue
		}
		if !hasBranchNameGate(code) {
			// Gateless consumers are the fork-gate pin's failure, not this
			// one's; nothing is added by reporting their checkouts too.
			continue
		}
		branchGated++
		for _, violation := range branchGateCheckoutViolations(name, string(data), doc) {
			t.Errorf("%s: %s (a head_branch comparison is this consumer's only fork boundary, and a fork PR from a branch named after the release line satisfies it; see TestEveryWorkflowRunConsumerGatesTheForkBoundary for the gate shapes)", name, violation)
		}
	}
	if branchGated == 0 {
		t.Fatalf("no workflow_run consumer relies on a head_branch gate alone: the pin cannot assert anything")
	}
}

// TestBranchGateCheckoutDetectorBites proves the pin is not a vacuous pass:
// the spoofable-gate combination must be rejected, the structurally gated
// shapes must be recognised as exclusions, and a checkout `with:` value that
// never mentions the workflow_run payload must not be flagged.
func TestBranchGateCheckoutDetectorBites(t *testing.T) {
	const hostile = "name: hostile\n" +
		"on:\n" +
		"  workflow_run:\n" +
		"    workflows: [\"Build and Push Docker Image\"]\n" +
		"    types: [completed]\n" +
		"jobs:\n" +
		"  act:\n" +
		"    if: github.event.workflow_run.head_branch == 'v6'\n" +
		"    runs-on: ubuntu-latest\n" +
		"    steps:\n" +
		"      - uses: actions/checkout@0000000000000000000000000000000000000000\n" +
		"        with:\n" +
		"          ref: ${{ github.event.workflow_run.head_sha }}\n" +
		"      - run: ./build.sh\n"
	if got := branchGateCheckoutViolations("hostile", hostile, mustParseWorkflow(t, hostile)); len(got) != 1 {
		t.Fatalf("a checkout of workflow_run.head_sha behind a branch-name gate produced %d violations (want 1): the pin is vacuous", len(got))
	}

	// The same checkout behind the same-repository-head gate is notice-autofix's
	// shape: the gate vouches for the head, so the checkout is trusted.
	const sameRepoHead = "name: trusted-head\n" +
		"on:\n" +
		"  workflow_run:\n" +
		"    workflows: [\"Upstream\"]\n" +
		"    types: [completed]\n" +
		"jobs:\n" +
		"  act:\n" +
		"    if: >-\n" +
		"      github.event.workflow_run.head_repository.full_name == github.repository &&\n" +
		"      startsWith(github.event.workflow_run.head_branch, 'dependabot/')\n" +
		"    runs-on: ubuntu-latest\n" +
		"    steps:\n" +
		"      - uses: actions/checkout@0000000000000000000000000000000000000000\n" +
		"        with:\n" +
		"          ref: ${{ github.event.workflow_run.head_branch }}\n"
	if got := branchGateCheckoutViolations("trusted-head", sameRepoHead, mustParseWorkflow(t, sameRepoHead)); len(got) != 0 {
		t.Fatalf("a checkout behind the same-repository-head gate was flagged (%v): the pin would fail a correctly gated consumer", got)
	}

	// A branch-gated consumer whose checkout resolves nothing from the
	// workflow_run payload is the pinned posture of coverage-hourly.yml.
	const pinned = "name: pinned-ref\n" +
		"on:\n" +
		"  workflow_run:\n" +
		"    workflows: [\"Build and Push Docker Image\"]\n" +
		"    types: [completed]\n" +
		"jobs:\n" +
		"  act:\n" +
		"    if: github.event.workflow_run.head_branch == 'v6'\n" +
		"    runs-on: ubuntu-latest\n" +
		"    steps:\n" +
		"      - uses: actions/checkout@0000000000000000000000000000000000000000\n" +
		"        with:\n" +
		"          ref: v6\n"
	if got := branchGateCheckoutViolations("pinned-ref", pinned, mustParseWorkflow(t, pinned)); len(got) != 0 {
		t.Fatalf("a literal checkout ref behind a branch-name gate was flagged (%v): the pin would fail the posture it exists to protect", got)
	}

	// Checking out a workflow_run-named repository is the same class with the
	// ref supplied by a different field: the fork owns that repository.
	const hostileRepo = "name: hostile-repo\n" +
		"on:\n" +
		"  workflow_run:\n" +
		"    workflows: [\"Build and Push Docker Image\"]\n" +
		"    types: [completed]\n" +
		"jobs:\n" +
		"  act:\n" +
		"    if: github.event.workflow_run.head_branch == 'v6'\n" +
		"    runs-on: ubuntu-latest\n" +
		"    steps:\n" +
		"      - uses: actions/checkout@0000000000000000000000000000000000000000\n" +
		"        with:\n" +
		"          repository: ${{ github.event.workflow_run.head_repository.full_name }}\n"
	if got := branchGateCheckoutViolations("hostile-repo", hostileRepo, mustParseWorkflow(t, hostileRepo)); len(got) != 1 {
		t.Fatalf("a checkout of a workflow_run-named repository behind a branch-name gate produced %d violations (want 1)", len(got))
	}
}

// hasBranchNameGate reports whether comment-stripped workflow code gates on a
// workflow_run branch-name comparison — the one fork-boundary gate shape a
// fork can satisfy itself, by naming one of its own branches after the
// release line.
func hasBranchNameGate(code string) bool {
	return strings.Contains(code, "github.event.workflow_run.head_branch ==")
}

// hasSameRepositoryHeadGate mirrors the same-repository-head half of
// hasWorkflowRunForkGate in workflow_run_fork_gate_redteam_test.go: the head
// a fork cannot produce.
func hasSameRepositoryHeadGate(code string) bool {
	return strings.Contains(code, "github.event.workflow_run.head_repository.full_name") &&
		strings.Contains(code, "github.repository")
}

// hasUpstreamEventGate mirrors the upstream-event half of
// hasWorkflowRunForkGate: an upstream event a fork cannot produce.
func hasUpstreamEventGate(code string) bool {
	return strings.Contains(code, "github.event.workflow_run.event == 'push'") ||
		strings.Contains(code, "github.event.workflow_run.event == 'workflow_dispatch'")
}

// branchGateCheckoutViolations reports the checkout steps of a parsed
// workflow that resolve an actions/checkout `with:` input from the
// workflow_run payload, as human-readable step descriptions. Callers are
// expected to have already established that the workflow's only fork
// boundary is a branch-name gate (no structural gate, no exemption): behind
// a structural gate those inputs are trusted, which is why the gate check
// lives with the callers.
func branchGateCheckoutViolations(name, data string, doc map[string]any) []string {
	code := stripYAMLComments(data)
	if hasSameRepositoryHeadGate(code) || hasUpstreamEventGate(code) {
		return nil
	}
	var violations []string
	jobs := stringMap(doc["jobs"])
	for _, job := range sortedKeys(jobs) {
		steps, _ := stringMap(jobs[job])["steps"].([]any)
		for i, stepAny := range steps {
			step := stringMap(stepAny)
			uses, _ := step["uses"].(string)
			if !strings.HasPrefix(uses, "actions/checkout") {
				continue
			}
			with := stringMap(step["with"])
			for _, key := range sortedKeys(with) {
				value := fmt.Sprint(with[key])
				if strings.Contains(value, "github.event.workflow_run") {
					violations = append(violations, fmt.Sprintf("job %q step %d checks out with %s=%s resolved from the workflow_run payload", job, i, key, value))
				}
			}
		}
	}
	return violations
}

// stringMap normalises a YAML mapping that decoded into either map[string]any
// (all-string keys) or map[any]any (mixed keys) so the pins can walk jobs and
// steps without caring which one yaml.v3 produced.
func stringMap(v any) map[string]any {
	switch m := v.(type) {
	case map[string]any:
		return m
	case map[any]any:
		out := make(map[string]any, len(m))
		for k, val := range m {
			out[fmt.Sprint(k)] = val
		}
		return out
	default:
		return nil
	}
}

// sortedKeys gives deterministic iteration for failure messages.
func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func mustParseWorkflow(t *testing.T, data string) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(data), &doc); err != nil {
		t.Fatalf("synthetic workflow does not parse as YAML: %v", err)
	}
	return doc
}
