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

// pullRequestFleetGateExemptions names the pull_request-reachable jobs whose
// self-hosted-fleet runs-on carries no YAML-level fork-head gate, neither in
// the runs-on expression nor in the job's own condition. Keeping this map
// tiny and justified is the point: an entry is a claim that some other
// trusted mechanism carries the boundary, and a stale entry fails
// TestEveryPullRequestFleetJobGatesTheForkHead.
var pullRequestFleetGateExemptions = map[string]string{
	// The four merge jobs run only when the gate job's decide step set
	// push=true, which it does only for a workflow_dispatch or a long-lived
	// branch ref (LONG_LIVED "v5 mk dd v6 v7" in docker.yml; release-gate/*
	// is forced to false). A pull_request run's ref name is <number>/merge,
	// never long-lived, so fork PR code cannot reach these jobs' fleet
	// runners: the boundary is the decide step, not the YAML.
	"docker.yml:merge":             "fork boundary carried by the gate job's decide step (push=true only on workflow_dispatch or a long-lived branch ref), not by a YAML gate",
	"docker.yml:merge-contributor": "fork boundary carried by the gate job's decide step (push=true only on workflow_dispatch or a long-lived branch ref), not by a YAML gate",
	"docker.yml:merge-hub":         "fork boundary carried by the gate job's decide step (push=true only on workflow_dispatch or a long-lived branch ref), not by a YAML gate",
	"docker.yml:merge-mx":          "fork boundary carried by the gate job's decide step (push=true only on workflow_dispatch or a long-lived branch ref), not by a YAML gate",
}

// TestEveryPullRequestFleetJobGatesTheForkHead pins the repository's runner
// trust boundary for fork pull requests (red-team surface S04: "a fork PR
// runs with secrets or a write token").
//
// TestNoWorkflowTriggersOnPullRequestTarget and
// TestEveryWorkflowRunConsumerGatesTheForkBoundary pin the other halves of
// S04. This one pins where fork PR CODE executes: a plain pull_request event
// hands a fork head a read-only token, so the token is not the boundary here
// — the RUNNER is. Self-hosted fleet runners are shared, persistent machines
// (native-queue-policy.yml: "do not put fork/group policy scripts on a
// privileged self-hosted runner"), which is why every pull_request-reachable
// job that routes to the fleet through vars.HIVE_RUNNER_LABELS or
// vars.HIVE_LIGHT_RUNNER_LABELS gates the
// fork head first: the runs-on expression selects fleet labels only for a
// same-repository head (github.event.pull_request.head.repo.full_name ==
// github.repository, as static-security.yml, native-queue-policy.yml and
// dashboard-render-evidence.yml do) or only off pull_request events, or the
// job's own condition restricts it to events a fork cannot trigger.
//
// Like the sibling pins, this was enforced only by convention (plus
// test_runner_labels_portable.sh, which pins fork PORTABILITY — the hosted
// fallback — not who may reach the fleet): nothing failed offline when a new
// or edited job routed a pull_request trigger to the fleet with no fork-head
// gate, which is the one-line change that puts fork PR code on the fleet's
// runners.
//
// This test parses every workflow (a gate mentioned only in a comment cannot
// match, because only field values are inspected) and fails, naming the file
// and job, when a fleet-routed pull_request job carries none of the gate
// shapes. Spellings are matched as substrings of the parsed expression, so a
// gate in a dead branch of a runs-on expression can still satisfy the pin —
// the pin is a regression tripwire over hand-edited YAML, not a proof.
func TestEveryPullRequestFleetJobGatesTheForkHead(t *testing.T) {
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
	sort.Strings(paths)

	checked := map[string]bool{}
	lightPoolChecked := false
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
		events := triggerEvents(raw)
		if !events["pull_request"] && !events["pull_request_target"] {
			continue
		}

		jobs, ok := doc["jobs"].(map[string]any)
		if !ok {
			continue
		}
		names := make([]string, 0, len(jobs))
		for jobName := range jobs {
			names = append(names, jobName)
		}
		sort.Strings(names)
		for _, jobName := range names {
			job, ok := jobs[jobName].(map[string]any)
			if !ok {
				continue
			}
			// Stringify so every YAML spelling of runs-on (scalar, list,
			// group mapping) is inspected for the fleet indirection; the
			// portability pin in test_runner_labels_portable.sh is what
			// keeps those spellings going through the variable.
			runsOn := fmt.Sprint(job["runs-on"])
			if !routesToSelfHostedFleet(runsOn) {
				continue
			}
			if strings.Contains(runsOn, "HIVE_LIGHT_RUNNER_LABELS") {
				lightPoolChecked = true
			}
			key := name + ":" + jobName
			checked[key] = true
			if reason, exempt := pullRequestFleetGateExemptions[key]; exempt {
				if strings.TrimSpace(reason) == "" {
					t.Errorf("%s is exempted from the pull_request fleet-gate pin with an empty reason: an exemption must say which trusted mechanism carries the boundary", key)
				}
				continue
			}
			jobIf := ""
			if v, ok := job["if"]; ok {
				jobIf = fmt.Sprint(v)
			}
			if hasPullRequestFleetGate(runsOn, jobIf) {
				continue
			}
			t.Errorf("%s: job %q routes to the self-hosted fleet (vars.HIVE_RUNNER_LABELS or vars.HIVE_LIGHT_RUNNER_LABELS) on a "+
				"pull_request trigger with no fork-head gate: fork pull request code would execute on the "+
				"fleet's shared, persistent runners. That is the S04 boundary this test pins. Gate the "+
				"runs-on on github.event.pull_request.head.repo.full_name == github.repository (or "+
				"non-pull_request events), or restrict the job's own condition to events a fork cannot "+
				"trigger, as the other fleet-routed pull_request jobs here do, or carry the boundary in a "+
				"trusted mechanism and add a justified exemption", name, jobName)
		}
	}
	if len(checked) == 0 {
		t.Fatalf("no fleet-routed jobs in pull_request workflows found under %s: the pin cannot assert anything", dir)
	}
	// The light pool routes through its own variable, whose name does not
	// contain the heavy pool's as a substring. A fleet selection narrowed
	// back to HIVE_RUNNER_LABELS alone would silently uninspect every
	// light-routed pull_request job — the exact regression this pin exists
	// to catch would pass when written against the light variable — so
	// refuse to pass without light-pool coverage.
	if !lightPoolChecked {
		t.Fatalf("no pull_request fleet job routed via vars.HIVE_LIGHT_RUNNER_LABELS found under %s: the light pool would be uninspected", dir)
	}
	for key := range pullRequestFleetGateExemptions {
		if !checked[key] {
			t.Errorf("%s is exempted from the pull_request fleet-gate pin but no longer names a fleet-routed job in a pull_request workflow: drop the stale exemption", key)
		}
	}
}

// routesToSelfHostedFleet reports whether a runs-on expression routes the job
// to the self-hosted fleet through either runner-label variable. It follows
// the same both-spellings convention as test_runner_labels_portable.sh
// (HIVE_RUNNER_LABELS or HIVE_LIGHT_RUNNER_LABELS): the light pool's variable
// name does not contain the heavy pool's as a substring, so a selection
// matching only HIVE_RUNNER_LABELS would silently uninspect every job routed
// via vars.HIVE_LIGHT_RUNNER_LABELS.
func routesToSelfHostedFleet(runsOn string) bool {
	return strings.Contains(runsOn, "HIVE_RUNNER_LABELS") ||
		strings.Contains(runsOn, "HIVE_LIGHT_RUNNER_LABELS")
}

// TestPullRequestFleetSelectionCoversLightPool pins the fleet selection
// itself: a pull_request job routed via vars.HIVE_LIGHT_RUNNER_LABELS must be
// selected for inspection and, when gateless, must fail the fork-head
// detector. "HIVE_LIGHT_RUNNER_LABELS" does not contain "HIVE_RUNNER_LABELS"
// as a substring, so the exact regression this file exists to catch — a
// gateless fleet runs-on in a pull_request workflow — would have passed the
// original single-variable selection when written against the light variable.
func TestPullRequestFleetSelectionCoversLightPool(t *testing.T) {
	lightOnly := "${{ fromJSON(vars.HIVE_LIGHT_RUNNER_LABELS || '[\"ubuntu-latest\"]') }}"
	if !routesToSelfHostedFleet(lightOnly) {
		t.Fatal("a runs-on routed via vars.HIVE_LIGHT_RUNNER_LABELS was not selected as fleet-routed: the light pool would be uninspected")
	}
	if hasPullRequestFleetGate(lightOnly, "") {
		t.Fatal("a gateless light-pool runs-on passed the fork-head detector: the pin is vacuous for the light pool")
	}
}

// hasPullRequestFleetGate reports whether a fleet-routed job in a
// pull_request workflow carries a fork-head gate in one of the two places
// this repository spells it: the runs-on expression itself, or the job's own
// condition.
//
// pull_request_target is deliberately not treated as a gate anywhere here:
// no workflow may trigger on it at all (that is
// TestNoWorkflowTriggersOnPullRequestTarget's pin), so within this test's
// scope a condition like github.event_name != 'pull_request' can only be
// evaluating the plain pull_request events this test selects workflows by.
func hasPullRequestFleetGate(runsOn, jobIf string) bool {
	// Gate in the runs-on expression: the fleet labels are selected only for
	// a same-repository head, or only off pull_request events; a fork pull
	// request then falls through to the GitHub-hosted fallback.
	if strings.Contains(runsOn, "head.repo.full_name == github.repository") ||
		strings.Contains(runsOn, "github.event_name != 'pull_request'") {
		return true
	}
	// A condition that names pull_request as an ENABLING event is the
	// opposite of a gate and is rejected before any restricting spelling is
	// recognised, so `event_name == 'push' || event_name == 'pull_request'`
	// cannot satisfy the pin.
	if strings.Contains(jobIf, "github.event_name == 'pull_request'") {
		return false
	}
	// Gate in the job's own condition: the job cannot start on a
	// pull_request event at all, so a fork head cannot reach the fleet. A
	// reusable workflow sees the CALLER's event here, so these spellings
	// protect workflow_call consumers like v2-ci.yml and v2-tests.yml too.
	for _, restricting := range []string{
		"github.event_name != 'pull_request'",
		"github.event_name == 'push'",
		"github.event_name == 'schedule'",
		"github.event_name == 'workflow_dispatch'",
	} {
		if strings.Contains(jobIf, restricting) {
			return true
		}
	}
	return false
}

// TestPullRequestFleetGateDetectorBites proves the pin is not a vacuous pass:
// a gateless fleet runs-on must be rejected, each accepted gate shape must be
// recognised, and a condition that enables pull_request alongside a
// restricting event must not count.
func TestPullRequestFleetGateDetectorBites(t *testing.T) {
	gateless := "${{ fromJSON(vars.HIVE_RUNNER_LABELS || '[\"ubuntu-latest\"]') }}"
	if hasPullRequestFleetGate(gateless, "") {
		t.Fatal("a fleet runs-on with no fork-head gate passed the detector: the pin is vacuous")
	}

	for _, tc := range []struct{ name, runsOn, jobIf string }{
		{
			"same-repository head in runs-on",
			"${{ github.event_name == 'pull_request' && github.event.pull_request.head.repo.full_name == github.repository && fromJSON(vars.HIVE_RUNNER_LABELS || '[\"ubuntu-latest\"]') || 'ubuntu-latest' }}",
			"",
		},
		{
			"non-pull_request events in runs-on",
			"${{ (github.event_name != 'pull_request' || github.event.pull_request.head.repo.full_name == github.repository) && fromJSON(vars.HIVE_RUNNER_LABELS || '[\"ubuntu-latest\"]') || 'ubuntu-latest' }}",
			"",
		},
		{
			"schedule-restricted job condition",
			"",
			"failure() && github.event_name == 'schedule'",
		},
		{
			"push-restricted job condition",
			"",
			"!inputs.integration_candidate && failure() && github.event_name == 'push' && github.ref == 'refs/heads/v2'",
		},
		{
			"non-pull_request job condition",
			"",
			"!inputs.integration_candidate && github.event_name != 'pull_request' && github.ref_name == github.event.repository.default_branch",
		},
	} {
		if !hasPullRequestFleetGate(tc.runsOn, tc.jobIf) {
			t.Errorf("gate shape %q was not recognised: the pin would fail a correctly gated job", tc.name)
		}
	}

	// Enabling pull_request alongside a restricting event is not a gate.
	enabling := "github.event_name == 'push' || github.event_name == 'pull_request'"
	if hasPullRequestFleetGate("", enabling) {
		t.Error("a job condition that enables pull_request was treated as a fork-head gate: it is the opposite")
	}
}
