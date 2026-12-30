package oktotest

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestNoWorkflowTriggersOnPullRequestTarget pins the repository's CI trust
// boundary for fork pull requests (red-team surface S04: "a fork PR runs with
// secrets or a write token").
//
// pull_request_target is the one GitHub Actions trigger that runs the workflow
// file from the DEFAULT branch — with the repository's token and secrets in
// scope — for a pull request whose code a fork controls. Every PR-event
// workflow here deliberately uses plain `pull_request` (the fork gets a
// read-only token and no secrets), and the jobs that need more privilege run
// on `workflow_run` behind a same-repository gate instead (see
// notice-autofix.yml and dashboard-render-evidence-comment.yml for the
// pattern, and the comments in greetings.yml, quadlet-gate.yml and
// static-security.yml for the posture in each one's own words).
//
// The posture was enforced only by convention: the mentions of
// pull_request_target across .github/workflows are all comments explaining
// why a workflow does NOT use it, and the only test that pinned a trigger
// policy covered a single file (greetings.yml,
// TestGreetingsWorkflowDelegatesForkPRsToHub). Nothing failed offline when a
// new or edited workflow gained a pull_request_target trigger, which is
// exactly the one-line change that hands a fork PR repository credentials.
//
// This test parses every workflow (comments cannot match) and fails, naming
// the file, if any of them names pull_request_target as a trigger event.
func TestNoWorkflowTriggersOnPullRequestTarget(t *testing.T) {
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
			// No trigger block: the workflow cannot start on its own, so it
			// cannot hand a fork PR anything.
			continue
		}
		if triggerEvents(raw)["pull_request_target"] {
			t.Errorf("%s triggers on pull_request_target: a fork pull request would run "+
				"this workflow with the repository's token and secrets in scope. That is the "+
				"S04 boundary this test pins. Use plain pull_request (fork heads get a "+
				"read-only token), or a workflow_run job gated on a same-repository head, "+
				"as the other PR-event workflows here do", name)
		}
	}
}

// triggerEvents flattens a workflow's `on:` block into the set of event names
// it names. The block may be a bare event string, a list of event strings or
// single-key mappings, or a mapping of event name to its filters.
func triggerEvents(raw any) map[string]bool {
	events := map[string]bool{}
	add := func(name string) {
		if name != "" {
			events[name] = true
		}
	}
	switch block := raw.(type) {
	case string:
		add(block)
	case []any:
		for _, item := range block {
			for name := range triggerEvents(item) {
				add(name)
			}
		}
	case map[string]any:
		for name := range block {
			add(name)
		}
	case map[any]any:
		for name := range block {
			add(fmt.Sprint(name))
		}
	}
	return events
}

// TestTriggerEventsFlattening pins the flattening above against the shapes
// GitHub accepts, so a refactor cannot quietly stop reading one of them.
func TestTriggerEventsFlattening(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  any
		want []string
	}{
		{"bare string", "push", []string{"push"}},
		{"list of strings", []any{"push", "pull_request"}, []string{"push", "pull_request"}},
		{
			"list with a filtered event",
			[]any{"push", map[string]any{"pull_request": map[string]any{"branches": []any{"v6"}}}},
			[]string{"push", "pull_request"},
		},
		{
			"mapping of events to filters",
			map[string]any{"schedule": []any{map[string]any{"cron": "0 1 * * *"}}, "issue_comment": map[string]any{"types": []any{"created"}}},
			[]string{"schedule", "issue_comment"},
		},
		{
			"the trigger this pin exists for",
			map[string]any{"pull_request_target": map[string]any{"branches": []any{"v6"}}},
			[]string{"pull_request_target"},
		},
		{"empty", map[string]any{}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := triggerEvents(tc.raw)
			if len(got) != len(tc.want) {
				t.Fatalf("triggerEvents(%v) = %v, want %v", tc.raw, got, tc.want)
			}
			for _, want := range tc.want {
				if !got[want] {
					t.Errorf("triggerEvents(%v) = %v, missing %q", tc.raw, got, want)
				}
			}
		})
	}
}

// TestTriggerEventsSeesAPullRequestTargetWorkflow proves the pin bites: a
// workflow that names pull_request_target as a trigger must surface it
// through the parse and the flattening, or the pin above is a vacuous pass.
func TestTriggerEventsSeesAPullRequestTargetWorkflow(t *testing.T) {
	hostile := "name: hostile\non:\n  pull_request_target:\n    branches: [v6]\njobs:\n  build:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo hi\n"
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(hostile), &doc); err != nil {
		t.Fatalf("hostile workflow does not parse: %v", err)
	}
	raw, ok := doc["on"]
	if !ok {
		t.Fatal("hostile workflow has no trigger block")
	}
	if !triggerEvents(raw)["pull_request_target"] {
		t.Fatal("a pull_request_target trigger escaped the parse: the pin is vacuous")
	}
}
