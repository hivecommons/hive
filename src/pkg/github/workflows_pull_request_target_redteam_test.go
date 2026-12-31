package github

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestNoWorkflowTriggersOnPullRequestTarget is the S04 pin: no workflow in
// this repository may trigger on pull_request_target.
//
// Attacker model (red-team surface S04, workflow and CI trust): a contributor
// opens a pull request from a fork whose diff adds a pull_request_target
// trigger to some workflow. That event runs the DEFAULT branch's copy of the
// workflow in the base repository's context — with a read/write GITHUB_TOKEN
// and every repository secret in reach — while a pull_request_target job that
// checks out the PR head executes fork-controlled code with them. Workflows
// here already run on workflow_run with secrets in reach
// (.github/workflows/notice-autofix.yml and
// .github/workflows/dashboard-render-evidence-comment.yml), so a single
// pull_request_target trigger reintroduced anywhere is one careless checkout
// away from handing a fork author the repository.
//
// Every mention of pull_request_target in .github/workflows is a comment
// explaining why a workflow does NOT use it (see greetings.yml,
// native-queue-policy.yml, notice-autofix.yml and static-security.yml), and
// the written rule is src/docs/podman-ci-runner-map.md's "No secrets, and
// therefore no `pull_request_target`". The same invariant is pinned from
// the oktotest package by workflow_triggers_redteam_test.go (#29058);
// this test is a second, independent scanner in the github package, kept
// as deliberate defense in depth so the invariant survives if either
// copy is refactored away. Where the two differ, this
// one fails closed: a workflow document without an `on:` block, or a
// workflow directory too small to be the real one, is an error rather than
// a pass. Like its sibling it accepts the string in comments, prose and
// job step bodies — YAML parsing strips those — and objects only to the
// event name in an `on:` block, in mapping, sequence or scalar form.
func TestNoWorkflowTriggersOnPullRequestTarget(t *testing.T) {
	_, current, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("repository source path unavailable")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(current), "../../..", ".github/workflows"))
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("read workflow directory: %v", err)
	}
	checked := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || (filepath.Ext(name) != ".yml" && filepath.Ext(name) != ".yaml") {
			continue
		}
		body, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatalf("%s: read: %v", name, err)
		}
		var document map[string]yaml.Node
		if err := yaml.Unmarshal(body, &document); err != nil {
			t.Fatalf("%s: not parseable as a workflow document: %v", name, err)
		}
		// yaml.v3 keeps `on` a string key; the "true" spelling is accepted
		// defensively in case a YAML mode ever resolves it as a boolean.
		onNode, found := document["on"]
		if !found {
			onNode, found = document["true"]
		}
		if !found {
			t.Fatalf("%s: no `on:` trigger block found", name)
		}
		assertTriggerBlockAvoidsPullRequestTarget(t, name, onNode)
		checked++
	}
	if checked == 0 {
		t.Fatal("no workflow files were checked; the workflows directory moved?")
	}
	if checked < 100 {
		t.Fatalf("expected to scan at least 100 workflow files (the repository carried 127 when this pin was written), found %d; if the directory did not move and the shrink is deliberate, lower the floor to match", checked)
	}
}

// assertTriggerBlockAvoidsPullRequestTarget handles the three `on:` forms
// GitHub accepts: a mapping of events to configuration, a sequence of event
// names, and a bare scalar event name.
func assertTriggerBlockAvoidsPullRequestTarget(t *testing.T, name string, node yaml.Node) {
	t.Helper()
	for node.Kind == yaml.DocumentNode || node.Kind == yaml.AliasNode {
		if len(node.Content) == 0 {
			return
		}
		node = *node.Content[0]
	}
	eventNames := make([]string, 0, 8)
	switch node.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(node.Content); i += 2 {
			eventNames = append(eventNames, strings.TrimSpace(node.Content[i].Value))
		}
	case yaml.SequenceNode:
		for _, item := range node.Content {
			eventNames = append(eventNames, strings.TrimSpace(item.Value))
		}
	case yaml.ScalarNode:
		eventNames = append(eventNames, strings.TrimSpace(node.Value))
	default:
		t.Fatalf("%s: unexpected `on:` block shape (yaml kind %v, tag %s)", name, node.Kind, node.Tag)
	}
	for _, event := range eventNames {
		if event == "pull_request_target" {
			t.Errorf("%s: triggers on pull_request_target: the event runs base-branch code with a read/write token and repository secrets for fork PRs; use pull_request (read-only token for forks) or the workflow_run split documented in notice-autofix.yml", name)
		}
	}
}
