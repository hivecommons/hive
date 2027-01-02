package oktotest

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// Red-team surface S04 (workflow and CI trust): the attacker wins if a
// stranger can drive a privileged workflow. issue-reopen-command.yml is an
// issues:write job that ANY GitHub account can start: it triggers on every
// issue_comment.created event, and commenting on a public repository's issues
// requires no access at all. The defense is the authorisation inside the
// job's inline script — the requester must be the issue's own reporter or
// hold admin/maintain/write on the repository — plus the job-level `if` that
// keeps pull-request comments, still-open issues and non-command bodies out
// before the script runs.
//
// The mirror command (/fixed, issue-confirm-fixed.yml) keeps its grammar and
// authorisation in src/scripts/issue-confirm-fixed.sh, pinned by
// test-issue-confirm-fixed.sh, and that script's header says it mirrors
// /reopen. But /reopen kept its authorisation inline in the workflow YAML
// and nothing pinned it: a refactor that dropped or inverted the permission
// case, widened the job's `if`, or moved the token to a longer-lived secret
// would keep every existing test green while any account on the internet
// could reopen closed issues at will — including the fix issues whose closed
// state tells the red-team ratchet a finding is resolved.
//
// TestIssueReopenCommandWorkflowShape pins the trigger, the minimal
// permissions, the `if` gate and the env seam (the comment BODY is never
// interpolated into the script — only logins and the issue number are — so
// comment text cannot become shell). TestIssueReopenCommandAuthorizes...
// drives the extracted script through a stub gh exactly the way
// approve_gates_redteam_test.go drives approve.sh, varying the commenter's
// identity and the collaborator permission the stub serves.

// reopenFakeGH stands in for the gh CLI: it logs every invocation's arguments
// to $GH_STUB_DIR/calls.log, serves the collaborator-permission lookup from
// $GH_STUB_PERMISSION, and fails that lookup when the variable is unset — the
// shape a commenter with no access at all produces (the endpoint 404s).
const reopenFakeGH = `#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "$GH_STUB_DIR/calls.log"
if [ "${1:-}" = "api" ]; then
  case "$*" in
    *collaborators*permission*)
      if [ -n "${GH_STUB_PERMISSION:-}" ]; then
        printf '%s\n' "$GH_STUB_PERMISSION"
        exit 0
      fi
      exit 1
      ;;
    *)
      echo "fake gh: unexpected api call: $*" >&2
      exit 1
      ;;
  esac
fi
exit 0
`

// reopenWorkflow is the parsed shape of issue-reopen-command.yml that both
// tests below assert against, plus the job's inline script.
type reopenWorkflow struct {
	doc    map[string]any
	job    map[string]any
	steps  []any
	script string
}

// loadReopenWorkflow parses .github/workflows/issue-reopen-command.yml and
// fails the test when the file no longer has the single reopen job with an
// inline run script.
func loadReopenWorkflow(t *testing.T) reopenWorkflow {
	t.Helper()
	path := filepath.Join(repoRootFromPackage, ".github", "workflows", "issue-reopen-command.yml")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("cannot read issue-reopen-command.yml: %v", err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatalf("issue-reopen-command.yml does not parse as YAML: %v", err)
	}
	jobs, ok := doc["jobs"].(map[string]any)
	if !ok {
		t.Fatalf("issue-reopen-command.yml has no jobs block")
	}
	job, ok := jobs["reopen"].(map[string]any)
	if !ok {
		t.Fatalf("issue-reopen-command.yml has no `reopen` job")
	}
	steps, ok := job["steps"].([]any)
	if !ok || len(steps) == 0 {
		t.Fatalf("the `reopen` job has no steps: the pin cannot assert anything")
	}
	step, ok := steps[0].(map[string]any)
	if !ok {
		t.Fatalf("the `reopen` job's first step does not parse as a mapping")
	}
	script, ok := step["run"].(string)
	if !ok || strings.TrimSpace(script) == "" {
		t.Fatalf("the `reopen` job's first step has no inline run script")
	}
	return reopenWorkflow{doc: doc, job: job, steps: steps, script: script}
}

// reopenTriggerEvents reads the `on:` block, including the YAML 1.1 shape
// where a bare `on` key parses as boolean true (see workflow_triggers_
// redteam_test.go for the same fallback).
func reopenTriggerEvents(t *testing.T, wf reopenWorkflow, data []byte) map[string]bool {
	t.Helper()
	raw, ok := wf.doc["on"]
	if !ok {
		var loose map[any]any
		if err := yaml.Unmarshal(data, &loose); err == nil {
			raw = loose[true]
		}
	}
	if raw == nil {
		t.Fatalf("issue-reopen-command.yml has no trigger block")
	}
	return triggerEvents(raw)
}

// TestIssueReopenCommandWorkflowShape pins the workflow's privilege boundary:
// comment-triggered, minimal permissions, gated before the script, and no
// code checkout. Every assertion is made on the parsed document, so a
// comment claiming the posture satisfies nothing.
func TestIssueReopenCommandWorkflowShape(t *testing.T) {
	wf := loadReopenWorkflow(t)
	path := filepath.Join(repoRootFromPackage, ".github", "workflows", "issue-reopen-command.yml")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	events := reopenTriggerEvents(t, wf, data)
	if len(events) != 1 || !events["issue_comment"] {
		t.Errorf("issue-reopen-command.yml must trigger on issue_comment only (a stranger can "+
			"fire it by commenting); got %v. Any additional trigger needs this pin revisited", events)
	}

	perms, ok := wf.doc["permissions"].(map[string]any)
	if !ok {
		t.Fatalf("issue-reopen-command.yml has no top-level permissions block")
	}
	got := map[string]string{}
	for k, v := range perms {
		got[fmt.Sprint(k)] = fmt.Sprint(v)
	}
	want := map[string]string{"contents": "read", "issues": "write"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("issue-reopen-command.yml permissions must be exactly %v (a comment-triggered "+
			"job needs issue writes and nothing else); got %v", want, got)
	}
	if _, ok := wf.job["permissions"]; ok {
		t.Errorf("the `reopen` job declares its own permissions block: it must inherit the " +
			"workflow-level contents:read, issues:write set, not widen it at job level")
	}

	// The gate that runs before the script: only closed, non-PR issues, and
	// only bodies that start with the command.
	cond, _ := wf.job["if"].(string)
	for _, part := range []string{
		"github.event.issue.pull_request == null",
		"github.event.issue.state == 'closed'",
		"startsWith(github.event.comment.body, '/reopen')",
	} {
		if !strings.Contains(cond, part) {
			t.Errorf("the `reopen` job's `if` no longer contains %q: pull-request comments, "+
				"open issues or arbitrary bodies must not reach the script (got %q)", part, cond)
		}
	}

	for i, s := range wf.steps {
		step, ok := s.(map[string]any)
		if !ok {
			continue
		}
		if _, ok := step["uses"]; ok {
			t.Errorf("step %d of the `reopen` job uses an action: the job must not check out or "+
				"run repository code — it holds issues:write and answers to strangers", i)
		}
	}

	step, ok := wf.steps[0].(map[string]any)
	if !ok {
		t.Fatalf("the `reopen` job's first step does not parse as a mapping")
	}
	env, ok := step["env"].(map[string]any)
	if !ok {
		t.Fatalf("the `reopen` job's run step has no env block")
	}
	for _, key := range []string{"GH_TOKEN", "REPO", "ISSUE", "ISSUE_AUTHOR", "COMMENTER"} {
		if _, ok := env[key]; !ok {
			t.Errorf("the run step's env no longer sets %s: the script's inputs are pinned by name", key)
		}
	}
	if got := fmt.Sprint(env["GH_TOKEN"]); got != "${{ github.token }}" {
		t.Errorf("GH_TOKEN must be the per-run github.token, not a longer-lived secret; got %q", got)
	}
	for key, v := range env {
		if strings.Contains(fmt.Sprint(v), "comment.body") {
			t.Errorf("env %s interpolates the comment body: untrusted text must not enter the "+
				"script's environment seam (pass logins and numbers, and read the body from the "+
				"event file if it is ever needed)", key)
		}
	}
}

// TestIssueReopenCommandAuthorizesReporterOrCollaborator drives the job's
// inline script through a stub gh, varying who comments and what collaborator
// permission the API serves, and asserts the reopen mutation happens only for
// the issue's reporter or an admin/maintain/write collaborator. The positive
// rows prove the harness can reach the reopen, so the refusals are the
// script's decision and not a broken stub.
func TestIssueReopenCommandAuthorizesReporterOrCollaborator(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skipf("bash not available: %v", err)
	}
	wf := loadReopenWorkflow(t)

	for _, tc := range []struct {
		name       string
		commenter  string
		author     string
		permission string // served by the stub; empty = the lookup fails (no access)
		wantReopen bool
	}{
		{"issue author", "reporter", "reporter", "", true},
		{"write collaborator", "writefriend", "reporter", "write", true},
		{"maintain collaborator", "maintainer", "reporter", "maintain", true},
		{"admin", "adminfriend", "reporter", "admin", true},
		{"read-only stranger", "stranger", "reporter", "read", false},
		{"triage stranger", "stranger", "reporter", "triage", false},
		{"no-access stranger", "stranger", "reporter", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			binDir := filepath.Join(dir, "bin")
			if err := os.Mkdir(binDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(binDir, "gh"), []byte(reopenFakeGH), 0o755); err != nil {
				t.Fatal(err)
			}

			cmd := exec.Command("bash", "-c", wf.script)
			cmd.Env = append(os.Environ(),
				"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
				"GH_STUB_DIR="+dir,
				"GH_STUB_PERMISSION="+tc.permission,
				"GH_TOKEN=stub-token",
				"REPO=acme/widgets",
				"ISSUE=42",
				"ISSUE_AUTHOR="+tc.author,
				"COMMENTER="+tc.commenter,
			)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("the /reopen script must never fail the job; it failed: %v\n%s", err, out)
			}
			log, err := os.ReadFile(filepath.Join(dir, "calls.log"))
			if err != nil {
				t.Fatalf("the script made no gh calls: %v", err)
			}
			reopened := strings.Contains(string(log), "issue reopen 42")
			noticed := strings.Contains(string(log), "issue comment 42")
			if tc.wantReopen {
				if !reopened {
					t.Errorf("commenter %q (%s) must be able to reopen the issue; gh calls:\n%s",
						tc.commenter, tc.name, log)
				}
			} else {
				if reopened {
					t.Errorf("commenter %q with %q access must NOT be able to reopen the issue; gh calls:\n%s",
						tc.commenter, tc.permission, log)
				}
				if !noticed {
					t.Errorf("a refused /reopen must still post the guidance comment; gh calls:\n%s", log)
				}
			}
		})
	}
}
